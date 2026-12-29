// Package taskstate contains the task filename and status rules shared with rush readers.
package taskstate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/ticketref"
)

var taskFileRE = newLazyRegexp(`^([0-9]{8})-([0-9]{4})-([A-Z]+)-(?:(DO|HUNT|ARCH)-)?([a-z0-9]+(?:-[a-z0-9]+)*)\.md$`)
var renamedRE = newLazyRegexp(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} переименован — \S+: (\S+) → (\S+)$`)

// ErrInvalidFilename reports that a name does not follow tk's task filename format.
var ErrInvalidFilename = errors.New("invalid task filename")

// ErrInvalidTaskDate indicates that a task filename has an impossible date or time.
var ErrInvalidTaskDate = fmt.Errorf("%w: invalid task date", ErrInvalidFilename)

const leapFebruaryDays = 29

// Ticket is a task file and the immutable creation stamp encoded in its name.
type Ticket struct {
	Path   string
	Slug   string
	Stamp  string
	Status string
}

// ClosedStatus reports whether a task status is terminal.
func ClosedStatus(status string) bool {
	return status == "готово" || status == "отклонён"
}

// ValidStatus reports whether status is supported by tk.
func ValidStatus(status string) bool {
	switch status {
	case "открыт", "в работе", "ждёт", "на проверке", "готово", "отклонён":
		return true
	default:
		return false
	}
}

// FilenameParts splits a task filename into the whole name, date, time, priority, difficulty ("" if
// there is none) and slug. It returns nil for another name and does not check that the date exists.
func FilenameParts(name string) []string {
	return taskFileRE.FindStringSubmatch(name)
}

// ParseFilename returns a validated creation stamp and current slug from a tk filename.
func ParseFilename(name string) (stamp, slug string, err error) {
	m := FilenameParts(name)
	if m == nil {
		return "", "", ErrInvalidFilename
	}
	stamp = m[1] + "-" + m[2]
	year, yearErr := strconv.Atoi(m[1][:4])
	month, monthErr := strconv.Atoi(m[1][4:6])
	day, dayErr := strconv.Atoi(m[1][6:8])
	hour, hourErr := strconv.Atoi(m[2][:2])
	minute, minuteErr := strconv.Atoi(m[2][2:4])
	if yearErr != nil {
		return "", "", fmt.Errorf("parse task year: %w", yearErr)
	}
	if monthErr != nil {
		return "", "", fmt.Errorf("parse task month: %w", monthErr)
	}
	if dayErr != nil {
		return "", "", fmt.Errorf("parse task day: %w", dayErr)
	}
	if hourErr != nil {
		return "", "", fmt.Errorf("parse task hour: %w", hourErr)
	}
	if minuteErr != nil {
		return "", "", fmt.Errorf("parse task minute: %w", minuteErr)
	}
	daysInMonth := 31
	switch month {
	case 2:
		daysInMonth = 28
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			daysInMonth = leapFebruaryDays
		}
	case 4, 6, 9, 11:
		daysInMonth = 30
	}
	if month < 1 || month > 12 || day < 1 || day > daysInMonth || hour > 23 || minute > 59 {
		return "", "", ErrInvalidTaskDate
	}
	return stamp, m[5], nil
}

// FindWithArchive follows the lookup behavior used by busy when enabling rush.
// Old slugs are intentionally not interpreted as aliases; tk's historical id
// matching remains filename and exact journal filename matching only.
func FindWithArchive(project, id string) (Ticket, error) {
	dir := filepath.Join(project, "docs", "tasks")
	t, err := Find(dir, id)
	if err != os.ErrNotExist {
		return t, err
	}
	info, statErr := os.Lstat(dir)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return Ticket{}, fmt.Errorf("inspect task directory %s: %w", dir, statErr)
	}
	if statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		if _, err := os.Stat(dir); err != nil {
			return Ticket{}, fmt.Errorf("resolve task directory %s: %w", dir, err)
		}
	}
	archive, err := ticketref.ArchiveDir(project)
	if err != nil {
		return Ticket{}, fmt.Errorf("inspect task directory %s: %w", dir, err)
	}
	t, err = Find(archive, id)
	if err == nil && !ClosedStatus(t.Status) {
		t.Status = "готово"
	}
	return t, err
}

// Find scans a task directory using tk's current id matching rules.
func Find(dir, id string) (Ticket, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return Ticket{}, os.ErrNotExist
	}
	if err != nil {
		return Ticket{}, fmt.Errorf("read task directory %s: %w", dir, err)
	}
	var matches []Ticket
	for _, entry := range entries {
		stamp, slug, parseErr := ParseFilename(entry.Name())
		if entry.IsDir() {
			continue
		}
		if errors.Is(parseErr, ErrInvalidTaskDate) {
			return Ticket{}, fmt.Errorf("invalid task filename %s: %w", entry.Name(), parseErr)
		}
		if errors.Is(parseErr, ErrInvalidFilename) {
			continue
		}
		if parseErr != nil {
			return Ticket{}, fmt.Errorf("parse task filename %s: %w", entry.Name(), parseErr)
		}
		path := filepath.Join(dir, entry.Name())
		body, err := os.ReadFile(path)
		if err != nil {
			return Ticket{}, fmt.Errorf("read task %s: %w", path, err)
		}
		if _, err := Status(string(body)); err != nil {
			return Ticket{}, fmt.Errorf("%s: %w", path, err)
		}
		if !MatchesID(entry.Name(), slug, id, historyFilenames(string(body))) {
			continue
		}
		status, err := Status(string(body))
		if err != nil {
			return Ticket{}, fmt.Errorf("%s: %w", path, err)
		}
		matches = append(matches, Ticket{Path: path, Slug: slug, Stamp: stamp, Status: status})
	}
	if len(matches) == 0 {
		return Ticket{}, os.ErrNotExist
	}
	if len(matches) > 1 {
		return Ticket{}, fmt.Errorf("task id %q is not unique", id)
	}
	return matches[0], nil
}

// MatchesID applies tk show ID matching to a filename and the names its rename journal records as former ones.
func MatchesID(filename, slug, id string, renamedFrom []string) bool {
	base := filepath.Base(filename)
	if slug == id || base == id || strings.TrimSuffix(base, ".md") == id {
		return true
	}
	for _, old := range renamedFrom {
		if old == id || strings.TrimSuffix(old, ".md") == id {
			return true
		}
	}
	return false
}

// FindByCreationStamp resolves a rush ticket without reading unrelated task files.
// The immutable filename stamp is primary; the saved slug must match the file or its
// rename journal, also when a single file has that stamp.
func FindByCreationStamp(project, stamp, savedSlug string) (Ticket, error) {
	if _, err := time.Parse("20060102-1504", stamp); err != nil {
		return Ticket{}, fmt.Errorf("invalid ticket creation stamp %q: %w", stamp, err)
	}
	dirs, err := taskDirs(project)
	if err != nil {
		return Ticket{}, err
	}
	key := stampKey{project: project, stamp: stamp, slug: savedSlug}
	before := statDirs(dirs)
	if path, ok := rememberedStamp(key, before); ok {
		candidate, err := readStampCandidate(path, stamp)
		if err == nil {
			return resolveStampCandidates([]stampCandidate{candidate}, stamp, savedSlug)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return Ticket{}, err
		}
	}
	candidates, err := readStampCandidates(dirs, stamp)
	if err != nil {
		return Ticket{}, err
	}
	if len(candidates) == 1 {
		rememberStamp(key, candidates[0].ticket.Path, before)
	}
	return resolveStampCandidates(candidates, stamp, savedSlug)
}

func resolveStampCandidates(candidates []stampCandidate, stamp, savedSlug string) (Ticket, error) {
	if len(candidates) == 0 {
		return Ticket{}, fmt.Errorf("ticket %s (%s): %w", savedSlug, stamp, os.ErrNotExist)
	}
	if len(candidates) == 1 {
		candidate := candidates[0]
		if candidate.ticket.Slug != savedSlug && !HistoryHasSlug(candidate.body, savedSlug) {
			return Ticket{}, fmt.Errorf("ticket %s (%s) not found: %w", savedSlug, stamp, os.ErrNotExist)
		}
		return candidate.ticket, nil
	}
	return disambiguateStampCandidates(candidates, stamp, savedSlug)
}

type stampCandidate struct {
	ticket Ticket
	body   string
}

func readStampCandidates(dirs []string, stamp string) ([]stampCandidate, error) {
	var candidates []stampCandidate
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read task directory %s: %w", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), stamp+"-") || !strings.HasSuffix(entry.Name(), ".md") {
				continue
			}
			candidate, err := readStampCandidate(filepath.Join(dir, entry.Name()), stamp)
			if errors.Is(err, ErrInvalidFilename) {
				continue
			}
			if err != nil {
				return nil, err
			}
			candidates = append(candidates, candidate)
		}
	}
	return candidates, nil
}

// readStampCandidate returns ErrInvalidFilename for a file that is no task of this stamp.
func readStampCandidate(path, stamp string) (stampCandidate, error) {
	name := filepath.Base(path)
	fileStamp, slug, err := ParseFilename(name)
	if errors.Is(err, ErrInvalidTaskDate) {
		return stampCandidate{}, fmt.Errorf("invalid task filename %s: %w", name, err)
	}
	if err != nil {
		return stampCandidate{}, fmt.Errorf("parse task filename %s: %w", name, err)
	}
	if fileStamp != stamp {
		return stampCandidate{}, fmt.Errorf("task %s has another stamp: %w", name, ErrInvalidFilename)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return stampCandidate{}, fmt.Errorf("read task %s: %w", path, err)
	}
	status, err := Status(string(body))
	if err != nil {
		return stampCandidate{}, fmt.Errorf("%s: %w", path, err)
	}
	return stampCandidate{ticket: Ticket{Path: path, Slug: slug, Stamp: stamp, Status: status}, body: string(body)}, nil
}

func disambiguateStampCandidates(candidates []stampCandidate, stamp, savedSlug string) (Ticket, error) {
	var matches []Ticket
	for _, candidate := range candidates {
		if candidate.ticket.Slug == savedSlug || HistoryHasSlug(candidate.body, savedSlug) {
			matches = append(matches, candidate.ticket)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return Ticket{}, fmt.Errorf("ticket creation stamp %s is ambiguous for slug %q", stamp, savedSlug)
}

func taskDirs(project string) ([]string, error) {
	active := filepath.Join(project, "docs", "tasks")
	info, err := os.Lstat(active)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect task directory %s: %w", active, err)
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		if _, statErr := os.Stat(active); statErr != nil {
			return nil, fmt.Errorf("resolve task directory %s: %w", active, statErr)
		}
	}
	archive, err := ticketref.ArchiveDir(project)
	if err != nil {
		return nil, fmt.Errorf("inspect task directory %s: %w", active, err)
	}
	return []string{active, archive}, nil
}

// HistoryHasSlug reports whether a rename journal records this slug in a former filename.
func HistoryHasSlug(body, slug string) bool {
	for _, name := range historyFilenames(body) {
		if _, oldSlug, err := ParseFilename(filepath.Base(name)); err == nil && oldSlug == slug {
			return true
		}
	}
	return false
}

// RenamedFrom returns the former filename of a task from a journal line that records a rename.
func RenamedFrom(line string) (string, bool) {
	m := renamedRE.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func historyFilenames(body string) []string {
	var names []string
	inJournal := false
	for line, code := range Lines(body) {
		if IsHeading(line) && !code {
			inJournal = line == "## Журнал"
			continue
		}
		if !inJournal || !strings.HasPrefix(line, "- ") || !strings.Contains(line, " переименован — ") {
			continue
		}
		if old, ok := RenamedFrom(line); ok {
			names = append(names, old)
		}
	}
	return names
}

// Status extracts and validates a task status. A task without a status line predates tk and is open: hiding
// unfinished work is worse than a longer list.
func Status(body string) (string, error) {
	_, value, ok := StatusLine(body)
	if !ok {
		return "открыт", nil
	}
	if !ValidStatus(value) {
		return "", fmt.Errorf("unknown status %q", value)
	}
	return value, nil
}

// Header cuts a task before its first "## " section. The fields of a task are the lines above it; a line of the same
// form in a section quotes or describes a field.
func Header(body string) (head, rest string) {
	at := 0
	for line, code := range Lines(body) {
		if IsHeading(line) && !code {
			if at == 0 {
				return "", body
			}
			return body[:at-1], body[at-1:]
		}
		at += len(line) + 1
	}
	return body, ""
}

// StatusLine finds the status in the header: the index of its line among the lines of body and its value.
func StatusLine(body string) (index int, value string, ok bool) {
	head, _ := Header(body)
	for line := range strings.SplitSeq(head, "\n") {
		if value, ok := strings.CutPrefix(line, "Статус:"); ok {
			return index, strings.TrimSpace(value), true
		}
		index++
	}
	return 0, "", false
}
