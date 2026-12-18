package main

import (
	"fmt"
	"regexp"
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
func blockersGoneSinceWait(body string) (closed []string, unlinked bool) {
	if !strings.Contains(body, " разблокирован — ") {
		return nil, false
	}
	for _, record := range journalLines(body) {
		header := journalRecordHeader(record)
		if waitRecordRE.MatchString(header) {
			closed, unlinked = nil, false
		} else if match := unblockedRecordRE.FindStringSubmatch(header); match == nil {
			continue
		} else if match[2] == "закрыт" {
			closed = append(closed, match[1])
		} else {
			unlinked = true
		}
	}
	return closed, unlinked
}

func taskGoneBlockers(t task) (closed []string, unlinked bool) {
	if t.facts != nil {
		return t.facts.ClosedBlockers, t.facts.Unlinked
	}
	return blockersGoneSinceWait(t.body)
}

// removedBlockersReached tells whether blockers that left the header end the wait.
// A blocker reopened since does not, though its link is not restored, and a blocker
// in an external tracker holds it. A date still ahead does not: whichever comes first wakes.
func removedBlockersReached(t task, project string, index *waitReferenceIndex) (bool, error) {
	closed, unlinked := taskGoneBlockers(t)
	if len(closed) == 0 && !unlinked {
		return false, nil
	}
	for _, ref := range closed {
		refProject, id, ok, err := waitReferenceTargetErrUsing(project, ref, index.resolveProject)
		if err != nil {
			return false, fmt.Errorf("%q: %w", ref, err)
		}
		if !ok {
			continue
		}
		// A reopened ticket is never in the archive.
		linked, ok, err := index.lookupActive(refProject, id)
		if err != nil {
			return false, fmt.Errorf("%q: %w", ref, err)
		}
		if ok && !taskstate.ClosedStatus(linked.status) {
			return false, nil
		}
	}
	for _, ref := range taskBlockedBy(t) {
		transferred, err := transferredBlocker(project, ref, index)
		if err != nil {
			return false, fmt.Errorf("%q: %w", ref, err)
		}
		if transferred {
			return false, nil
		}
	}
	return true, nil
}

func transferredBlocker(project, ref string, index *waitReferenceIndex) (bool, error) {
	if _, ok, err := lookupWaitReferenceErr(project, ref, index); err != nil || ok {
		return false, err
	}
	dir, id, err := referenceLocation(project, ref)
	if err != nil {
		return false, err
	}
	rows, err := readTransferLedger(dir)
	if err != nil {
		return false, err
	}
	_, ok := transferredRecord(rows, id)
	return ok, nil
}
