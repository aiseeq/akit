package main

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/aiseeq/akit/v2/taskstate"
)

// A ticket that loses a blocker gets a record of a kind no note has: the link itself
// is gone by then, and a wait on it alone has nothing else to end it.
func closedBlockerRecord(by, ref string) string {
	return fmt.Sprintf("- %s разблокирован — %s — %s: закрыт", timeStamp(), by, ref)
}

func unlinkedRecord(by, ref string) string {
	return fmt.Sprintf("- %s разблокирован — %s — %s: связь снята", timeStamp(), by, ref)
}

var (
	unblockedRecordRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} разблокирован — \S+ — (\S+): (закрыт|связь снята)$`)
	waitRecordRE      = regexp.MustCompile(`^- \S+ \S+ ждёт(?: |$)`)
)

// blockersGoneSinceWait goes by the order of the records: their minutes do not
// tell a wait from a close in the same minute.
func blockersGoneSinceWait(body string) (closed, unlinked []string) {
	if !strings.Contains(body, " разблокирован — ") {
		return nil, nil
	}
	for _, record := range journalLines(body) {
		header := journalRecordHeader(record)
		if waitRecordRE.MatchString(header) {
			closed, unlinked = nil, nil
		} else if match := unblockedRecordRE.FindStringSubmatch(header); match == nil {
			continue
		} else if match[2] == "закрыт" {
			closed = append(closed, match[1])
		} else {
			unlinked = append(unlinked, match[1])
		}
	}
	return closed, unlinked
}

func taskGoneBlockers(t task) (closed, unlinked []string) {
	if t.facts != nil {
		return t.facts.ClosedBlockers, t.facts.Unlinked
	}
	return blockersGoneSinceWait(t.body)
}

// removedBlockerTriggers names the blockers that left the header when that ends the wait.
// A blocker reopened since does not, though its link is not restored, and a blocker
// in an external tracker holds it. A date still ahead does not: whichever comes first wakes.
// held says that such a blocker still holds the wait, whatever else its text names.
// It leaves out the tickets that named holds by path and adds its own there.
func removedBlockerTriggers(t task, project string, index *waitReferenceIndex, named map[string]bool) (triggers []string, held bool, err error) {
	closed, unlinked := taskGoneBlockers(t)
	keys := slices.Clone(closed) // the path of a ticket, or its name when the queue no longer holds it
	for i, ref := range closed {
		refProject, id, ok, err := waitReferenceTargetErrUsing(project, ref, index.resolveProject)
		if err != nil {
			return nil, false, fmt.Errorf("%q: %w", ref, err)
		}
		if !ok {
			continue
		}
		// A reopened ticket is never in the archive.
		linked, ok, err := index.lookupActive(refProject, id)
		if err != nil {
			return nil, false, fmt.Errorf("%q: %w", ref, err)
		}
		if ok && !taskstate.ClosedStatus(linked.status) {
			return nil, true, nil
		}
		if ok {
			keys[i] = linked.path
		}
	}
	for _, ref := range taskBlockedBy(t) {
		transferred, err := transferredBlocker(project, ref, index)
		if err != nil {
			return nil, false, fmt.Errorf("%q: %w", ref, err)
		}
		if transferred {
			return nil, true, nil
		}
	}
	for i, ref := range closed {
		if key := keys[i]; !named[key] {
			named[key] = true
			triggers = append(triggers, "закрыт "+ref)
		}
	}
	for _, ref := range unlinked {
		if trigger := "снята связь с " + ref; !slices.Contains(triggers, trigger) {
			triggers = append(triggers, trigger)
		}
	}
	return triggers, false, nil
}

func transferredBlocker(project, ref string, index *waitReferenceIndex) (bool, error) {
	if _, ok, err := lookupWaitReferenceErr(project, ref, index); err != nil || ok {
		return false, err
	}
	// By the rules of the lookup above: what it does not take for a ticket was not moved either.
	refProject, id, ok, err := waitReferenceTargetErrUsing(project, ref, index.resolveProject)
	if err != nil || !ok {
		return false, err
	}
	rows, err := readTransferLedger(filepath.Join(refProject, "docs", "tasks"))
	if err != nil {
		return false, err
	}
	_, moved := transferredRecord(rows, id)
	return moved, nil
}
