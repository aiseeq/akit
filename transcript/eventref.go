package transcript

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

var eventReference = newLazyRegexp(`^(.+):([1-9][0-9]{0,8})$`)

// ErrLiveSessionNotInCandidates means a resolved live transcript path is outside the authoritative candidate set.
var ErrLiveSessionNotInCandidates = errors.New("live session transcript is not in the candidate set")

// ErrNonRegularTranscript means an event reference names a non-regular filesystem entry.
var ErrNonRegularTranscript = errors.New("transcript is not a regular file")

// ErrEventQuery marks a failure while reading an event row from the database.
var ErrEventQuery = errors.New("event query failed")

// ErrTranscriptIDNotInDatabase means a reference does not match a loaded transcript.
var ErrTranscriptIDNotInDatabase = errors.New("no transcript with this id in the database")

// ErrNoLiveSessionOrTranscript means a name matches neither a live session nor a transcript.
var ErrNoLiveSessionOrTranscript = errors.New("no live session with this name and no transcript with this id")

// EventRoots names the transcript directories searched for event references.
type EventRoots struct {
	Home                 string
	Claude               string
	Worker               string
	Codex                []string
	codexErr             error
	CompactAmbiguous     bool
	DatabaseSemantics    bool
	RequireLiveCandidate bool
	databaseOnly         bool
}

// EventDBReader reads event rows stored for a transcript file.
type EventDBReader interface {
	EachTSV(context.Context, transcriptdb.Query, func([]string) error) error
}

// EventLookupOptions controls lookup behavior that may differ between callers.
type EventLookupOptions struct {
	RequirePathOnDisk bool
	DatabaseOnly      bool // use stored events and metadata with no transcript reads from disk
}

// EventRootsForHome returns the Claude, worker and Codex roots used to find transcripts under home.
func EventRootsForHome(home string) EventRoots {
	codex, err := CodexRoots(home)
	return EventRoots{Home: home, Claude: filepath.Join(home, ".claude", "projects"), Worker: WorkerSessions(home), Codex: codex, codexErr: err}
}

// ParseEventRef parses SESSION:N or id:SESSION:N. ok is false when arg is not an event reference.
func ParseEventRef(arg string) (id string, line int, ok bool, err error) {
	m := eventReference.FindStringSubmatch(arg)
	if m == nil {
		return "", 0, false, nil
	}
	id = m[1]
	if id == "id:" {
		return "", 0, true, fmt.Errorf("ref %s: empty id", arg)
	}
	line, err = strconv.Atoi(m[2])
	if err != nil {
		return "", 0, true, fmt.Errorf("ref %s: %w", arg, err)
	}
	return id, line, true, nil
}

// FindEvents resolves a transcript path, session name or ID prefix, optionally followed by a line number, and
// returns events on that line. If candidates is provided, it supplies the searchable transcript set (for example,
// files listed by the database); otherwise roots are searched. Read parses the full transcript so tool names and
// AskUserQuestion answers retain their surrounding context.
func FindEvents(ref string, roots EventRoots, candidates ...[]Source) (Source, int, []Event, error) {
	source, line, err := ResolveEventRef(ref, roots, candidates...)
	if err != nil {
		return Source{}, 0, nil, err
	}
	var events []Event
	if line == 0 {
		return source, 0, nil, nil
	}
	_, err = Read(source.Path, nil, func(ev Event) {
		if ev.Line == line {
			events = append(events, ev)
		}
	})
	if err != nil {
		return Source{}, 0, nil, err
	}
	return source, line, events, nil
}

// FindEventsInFiles resolves an event reference against a supplied transcript file list. If a selected file has
// rotated off disk, client supplies its stored events when the requested line is in the events table.
func FindEventsInFiles(ctx context.Context, ref string, roots EventRoots, files []transcriptdb.File, client EventDBReader, options EventLookupOptions) (Source, int, []Event, error) {
	if files == nil && client == nil && !options.DatabaseOnly { //nolint:nil-slice // An explicit empty list excludes all disk candidates.
		return FindEvents(ref, roots)
	}
	source, line, roots, candidates, err := resolveEventInFiles(ref, roots, files, options)
	if err != nil {
		return Source{}, 0, nil, err
	}
	if line == 0 {
		return source, 0, nil, nil
	}
	if events, found, err := findEventDBEvents(ctx, ref, roots, files, client, candidates, source, line); found || err != nil {
		return source, line, events, err
	}
	_, _, events, err := FindEvents(ref, roots, candidates...)
	if err != nil {
		return Source{}, 0, nil, err
	}
	return source, line, events, nil
}

// ResolveEventInFiles is the transcript FindEventsInFiles would read ref from, and the line, without reading it.
func ResolveEventInFiles(ref string, roots EventRoots, files []transcriptdb.File, options EventLookupOptions) (Source, int, error) {
	source, line, _, _, err := resolveEventInFiles(ref, roots, files, options)
	return source, line, err
}

func resolveEventInFiles(ref string, roots EventRoots, files []transcriptdb.File, options EventLookupOptions) (Source, int, EventRoots, [][]Source, error) {
	if options.DatabaseOnly {
		roots.databaseOnly = true
		roots.DatabaseSemantics = true
		roots.RequireLiveCandidate = true
	}
	paths, current, rotated := eventFileCandidates(files)
	candidates := [][]Source{current, rotated}
	if eventRefNamesPath(ref) {
		candidates = [][]Source{paths}
	} else if _, _, ok, err := ParseEventRef(ref); ok && err == nil {
		var external []Source
		for i := range files {
			if file := &files[i]; file.Kind == transcriptdb.KindCodexExt {
				external = append(external, Source{Path: file.Path, ID: file.Session, ParentID: file.Parent, Description: file.Description})
			}
		}
		candidates = append(candidates, external)
	}
	if options.RequirePathOnDisk && eventRefNamesPath(ref) {
		if err := requireEventPathOnDisk(eventRefPath(ref), roots.Home); err != nil {
			return Source{}, 0, roots, nil, err
		}
	}
	source, line, resolveErr := ResolveEventRef(ref, roots, candidates...)
	if resolveErr != nil {
		return Source{}, 0, roots, nil, resolveErr
	}
	if options.RequirePathOnDisk {
		if err := requireEventPathOnDisk(source.Path, roots.Home); err != nil {
			return Source{}, 0, roots, nil, err
		}
	}
	return source, line, roots, candidates, nil
}

func requireEventPathOnDisk(name, home string) error {
	if strings.HasPrefix(name, "~/") && home != "" {
		name = filepath.Join(home, name[2:])
	}
	if _, err := os.Stat(name); err != nil {
		return fmt.Errorf("transcript %s: %w", name, err)
	}
	return nil
}

func findEventDBEvents(ctx context.Context, ref string, roots EventRoots, files []transcriptdb.File, client EventDBReader, candidates [][]Source, source Source, line int) ([]Event, bool, error) {
	var file *transcriptdb.File
	for i := range files {
		if files[i].Path == source.Path {
			file = &files[i]
			break
		}
	}
	lineLimit := uint64(0)
	if file != nil {
		lineLimit = uint64(file.Lines)
		if lineLimit == 0 {
			lineLimit = uint64(file.EvLines)
		}
		if roots.databaseOnly {
			lineLimit = min(lineLimit, uint64(file.EvLines))
		}
	}
	if client != nil && file != nil && file.ID != 0 && uint64(line) <= lineLimit {
		if transcriptdb.IsCodexKind(file.Kind) {
			var events []Event
			var err error
			if roots.databaseOnly {
				events, err = rawEventsFromDBWithLineLimit(ctx, client, file.ID, line, file.Lines)
			} else {
				events, err = rawEventsFromDB(ctx, client, file.ID, line, file.Lines)
			}
			if err != nil {
				return nil, true, fmt.Errorf("%w: %w", ErrEventQuery, err)
			}
			return events, true, nil
		}
		byLine, err := EventsAtLinesFromDB(ctx, client, file.ID, []int{line})
		if err != nil {
			return nil, true, fmt.Errorf("%w: %w", ErrEventQuery, err)
		}
		return byLine[line], true, nil
	}
	if roots.databaseOnly {
		if file == nil || file.ID == 0 || client == nil {
			return nil, true, fmt.Errorf("%w: no stored rows for %s", ErrEventQuery, source.Path)
		}
		return nil, true, fmt.Errorf("%w: line %d is beyond the loaded event boundary (%d)", ErrEventQuery, line, lineLimit)
	}
	_, _, events, err := FindEvents(ref, roots, candidates...)
	if err != nil {
		return nil, true, err
	}
	return events, true, nil
}

// EventsAtLinesFromDB reads only the requested raw lines for one transcript file.
func EventsAtLinesFromDB(ctx context.Context, client EventDBReader, fileID uint64, lines []int) (map[int][]Event, error) {
	requested := make(map[uint32]bool, len(lines))
	ordered := make([]uint32, 0, len(lines))
	for _, line := range lines {
		if line < 1 || uint64(line) > uint64(^uint32(0)) {
			return nil, fmt.Errorf("raw: invalid line %d", line)
		}
		n := uint32(line)
		if !requested[n] {
			requested[n] = true
			ordered = append(ordered, n)
		}
	}
	out := make(map[int][]Event, len(ordered))
	if len(ordered) == 0 {
		return out, nil
	}
	query := transcriptdb.Query{Name: "raw", SQL: "SELECT line, raw FROM raw WHERE file_id = {file:UInt64} AND line IN {lines:Array(UInt32)} ORDER BY line", Params: map[string]string{
		"file":  strconv.FormatUint(fileID, 10),
		"lines": transcriptdb.ArrayParam(ordered, func(line uint32) string { return strconv.FormatUint(uint64(line), 10) }),
	}}
	found := make(map[uint32]bool, len(ordered))
	err := client.EachTSV(ctx, query, func(row []string) error {
		if len(row) != 2 {
			return fmt.Errorf("raw: %d fields in a row, want 2", len(row))
		}
		n, err := strconv.ParseUint(row[0], 10, 32)
		if err != nil {
			return fmt.Errorf("raw: line number: %w", err)
		}
		line := uint32(n)
		if !requested[line] {
			return fmt.Errorf("raw: unexpected line %d for file %d", line, fileID)
		}
		if found[line] {
			return fmt.Errorf("raw: duplicate line %d for file %d", line, fileID)
		}
		found[line] = true
		_, err = ReadReader("database raw", strings.NewReader(row[1]+"\n"), nil, func(ev Event) {
			ev.Line = int(line)
			if ev.Role == Out {
				if text, answer := askAnswers(ev.Result); text != "" {
					ev.Role, ev.Text, ev.Answer = Ask, text, answer
				}
			}
			out[int(line)] = append(out[int(line)], ev)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, line := range ordered {
		if !found[line] {
			return nil, fmt.Errorf("raw: missing line %d for file %d", line, fileID)
		}
	}
	return out, nil
}

func eventRefNamesPath(ref string) bool {
	name := eventRefPath(ref)
	return strings.HasSuffix(name, ".jsonl") || strings.ContainsRune(name, filepath.Separator)
}

func eventRefPath(ref string) string {
	name := ref
	if id, _, ok, err := ParseEventRef(ref); ok && err == nil {
		name = id
	}
	return name
}

func eventFileCandidates(files []transcriptdb.File) ([]Source, []Source, []Source) {
	current := make([]Source, 0, len(files))
	rotated := make([]Source, 0)
	paths := make([]Source, 0, len(files))
	for i := range files {
		file := &files[i]
		source := Source{Path: file.Path, ID: file.Session, ParentID: file.Parent, Description: file.Description}
		paths = append(paths, source)
		if file.Kind == transcriptdb.KindCodexExt {
			continue
		}
		if _, err := os.Stat(file.Path); !errors.Is(err, os.ErrNotExist) {
			current = append(current, source)
		} else {
			rotated = append(rotated, source)
		}
	}
	return paths, current, rotated
}

func rawEventsFromDB(ctx context.Context, client EventDBReader, fileID uint64, line int, totalLines uint32) ([]Event, error) {
	return rawEventsFromDBReadHookLimit(ctx, client, fileID, line, totalLines, nil, false)
}

func rawEventsFromDBWithLineLimit(ctx context.Context, client EventDBReader, fileID uint64, line int, totalLines uint32) ([]Event, error) {
	return rawEventsFromDBReadHookLimit(ctx, client, fileID, line, totalLines, nil, true)
}

func rawEventsFromDBWithReadHook(ctx context.Context, client EventDBReader, fileID uint64, line int, totalLines uint32, partialRead func()) ([]Event, error) {
	return rawEventsFromDBReadHookLimit(ctx, client, fileID, line, totalLines, partialRead, false)
}

func rawEventsFromDBReadHookLimit(ctx context.Context, client EventDBReader, fileID uint64, line int, totalLines uint32, partialRead func(), bounded bool) ([]Event, error) {
	byLine, err := rawEventsAtLinesFromDB(ctx, client, fileID, []int{line}, totalLines, partialRead, bounded)
	return byLine[line], err
}

// CodexEventsAtLinesFromDB parses a rollout once, retaining the context preceding each requested line.
func CodexEventsAtLinesFromDB(ctx context.Context, client EventDBReader, fileID uint64, lines []int, totalLines uint32, bounded bool) (map[int][]Event, error) {
	return rawEventsAtLinesFromDB(ctx, client, fileID, lines, totalLines, nil, bounded)
}

func rawEventsAtLinesFromDB(ctx context.Context, client EventDBReader, fileID uint64, lines []int, totalLines uint32, partialRead func(), bounded bool) (map[int][]Event, error) {
	requested := make(map[int]bool, len(lines))
	line := 0
	for _, n := range lines {
		if n < 1 {
			return nil, fmt.Errorf("raw: invalid line %d", n)
		}
		requested[n] = true
		line = max(line, n)
	}
	if line == 0 {
		return map[int][]Event{}, nil
	}
	pr, pw := io.Pipe()
	writerDone := make(chan rawRowsResult, 1)
	var targetFound bool
	reader := &rawLinePipeReader{reader: bufio.NewReaderSize(pr, 64<<10), pipe: pr, target: line, found: &targetFound, partialRead: partialRead}
	cancelCloseErr := make(chan error, 1)
	cancelDone := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		defer close(cancelDone)
		if err := pw.CloseWithError(ctx.Err()); err != nil {
			cancelCloseErr <- err
		}
	})
	go func() {
		writerDone <- writeRawRows(ctx, client, pw, fileID, line, totalLines, bounded)
	}()
	byLine := make(map[int][]Event, len(requested))
	_, readErr := ReadReader("database raw", reader, nil, func(ev Event) {
		if requested[ev.Line] {
			byLine[ev.Line] = append(byLine[ev.Line], ev)
		}
		if ev.Line == line {
			targetFound = true
		}
	})
	_ = pr.Close()
	result := <-writerDone
	if !stopCancel() {
		<-cancelDone
	}
	select {
	case err := <-cancelCloseErr:
		if !errors.Is(err, io.ErrClosedPipe) {
			result.err = errors.Join(result.err, err)
		}
	default:
	}
	for n := range requested {
		if _, err := rawEventResult(byLine[n], readErr, result, n, totalLines, reader.line, fileID); err != nil {
			return nil, err
		}
	}
	return byLine, nil
}

type rawRowsResult struct {
	rows int
	err  error
}

func writeRawRows(ctx context.Context, client EventDBReader, pw *io.PipeWriter, fileID uint64, line int, totalLines uint32, bounded bool) rawRowsResult {
	sql := "SELECT line, raw FROM raw WHERE file_id = {file:UInt64}"
	params := map[string]string{"file": strconv.FormatUint(fileID, 10)}
	if bounded {
		sql += " AND line <= {max_line:UInt32}"
		params["max_line"] = strconv.FormatUint(uint64(totalLines), 10)
	}
	query := transcriptdb.Query{Name: "raw", SQL: sql + " ORDER BY line", Params: params}
	expected := 1
	rows := 0
	err := client.EachTSV(ctx, query, func(row []string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(row) != 2 {
			return fmt.Errorf("raw: %d fields in a row, want 2", len(row))
		}
		rowLine, err := strconv.Atoi(row[0])
		if err != nil {
			return fmt.Errorf("raw: line number: %w", err)
		}
		if rowLine != expected {
			return fmt.Errorf("raw: missing line %d for file %d (found line %d)", expected, fileID, rowLine)
		}
		expected++
		rows++
		if _, err := io.WriteString(pw, row[1]+"\n"); err != nil {
			if errors.Is(err, io.ErrClosedPipe) {
				return errRawStreamStopped
			}
			return err
		}
		return nil
	})
	stopped := errors.Is(err, errRawStreamStopped)
	if stopped {
		err = nil
	}
	if err == nil && !stopped && totalLines > 0 && uint64(expected-1) < uint64(totalLines) {
		err = fmt.Errorf("raw: missing line %d for file %d (file has %d lines)", expected, fileID, totalLines)
	}
	if err == nil && rows == 0 {
		err = fmt.Errorf("raw: no rows for file %d (requested line %d)", fileID, line)
	}
	if err != nil {
		if closeErr := pw.CloseWithError(err); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	} else if closeErr := pw.Close(); closeErr != nil {
		err = closeErr
	}
	return rawRowsResult{rows: rows, err: err}
}

func rawEventResult(events []Event, readErr error, rows rawRowsResult, line int, totalLines uint32, lastReadLine int, fileID uint64) ([]Event, error) {
	followingLineRead := lastReadLine > line
	completeEvent := len(events) > 0 && followingLineRead
	if readErr != nil && !completeEvent {
		return nil, fmt.Errorf("raw: read transcript: %w", readErr)
	}
	if rows.err != nil && !completeEvent {
		return nil, rows.err
	}
	if totalLines > 0 && uint64(rows.rows) < uint64(totalLines) && !completeEvent {
		return nil, fmt.Errorf("raw: missing line %d for file %d (file has %d lines)", rows.rows+1, fileID, totalLines)
	}
	if len(events) == 0 && rows.rows < line {
		return nil, fmt.Errorf("raw: no event for requested line %d in file %d", line, fileID)
	}
	return events, nil
}

var errRawStreamStopped = errors.New("raw stream stopped after requested event")

// rawLinePipeReader preserves line boundaries so the parser can emit an event before the next row is read.
type rawLinePipeReader struct {
	reader      *bufio.Reader
	pipe        *io.PipeReader
	target      int
	line        int
	found       *bool
	pending     []byte
	lineEnd     bool
	partialRead func()
}

func (r *rawLinePipeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.pending) == 0 {
		part, err := r.reader.ReadSlice('\n')
		if err == bufio.ErrBufferFull && r.line == 1 && r.partialRead != nil {
			partialRead := r.partialRead
			r.partialRead = nil
			partialRead()
		}
		if len(part) > 0 {
			r.pending = part
			r.lineEnd = part[len(part)-1] == '\n'
		} else {
			return 0, err
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	if len(r.pending) == 0 && r.lineEnd {
		r.line++
		r.lineEnd = false
		if *r.found && r.line > r.target {
			_ = r.pipe.Close()
		}
	}
	return n, nil
}

// CodexEventMessageKinds reports whether a Codex event_msg contains a user or agent message.
func CodexEventMessageKinds(raw string) (user, agent bool) {
	var rec struct {
		Type    string `json:"type"`
		Payload struct {
			Type string `json:"type"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(raw), &rec) != nil || rec.Type != "event_msg" {
		return false, false
	}
	return rec.Payload.Type == "user_message", rec.Payload.Type == "agent_message"
}

// ResolveEventRef resolves a transcript reference without reading its contents.
func ResolveEventRef(ref string, roots EventRoots, candidates ...[]Source) (Source, int, error) {
	id, line, ok, err := ParseEventRef(ref)
	if err != nil {
		return Source{}, 0, err
	}
	if !ok {
		id = ref
	} else {
		// The documented id: prefix belongs to the session portion of a reference. Strip it once;
		// keeping this out of bare session lookup preserves rejection of a repeated id: prefix.
		id = strings.TrimPrefix(id, "id:")
	}
	source, err := findEventSource(id, roots, candidates...)
	if err != nil {
		return Source{}, 0, err
	}
	return source, line, nil
}

func findEventSource(id string, roots EventRoots, candidates ...[]Source) (Source, error) {
	if strings.HasPrefix(id, "~/") && roots.Home != "" {
		id = filepath.Join(roots.Home, id[2:])
	}
	if strings.HasSuffix(id, ".jsonl") || strings.ContainsRune(id, filepath.Separator) {
		return findEventPath(id, roots, candidates)
	}
	if roots.DatabaseSemantics && sessionIDPrefix(id) {
		for _, group := range candidates {
			if matches := matchingEventSources(group, id); len(matches) > 0 {
				return chooseEventSource(id, matches, roots, nil)
			}
		}
	}
	path, ok, aliveErr, err := liveSessionPath(id, roots, candidates)
	if err != nil {
		return Source{}, err
	}
	if ok {
		return findLiveEventSource(id, path, roots, candidates)
	}
	return findEventID(id, roots, aliveErr, candidates)
}

func sessionIDPrefix(id string) bool {
	if len(id) < 6 {
		return false
	}
	for i := range id {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && c != '-' {
			return false
		}
	}
	return true
}

func findEventPath(path string, roots EventRoots, candidates [][]Source) (Source, error) {
	info, err := os.Stat(path)
	if err != nil {
		if roots.DatabaseSemantics && errors.Is(err, os.ErrNotExist) {
			if candidate, found := candidateByPath(path, candidates); found {
				return candidate, nil
			}
		}
		return Source{}, fmt.Errorf("transcript %s: %w", path, err)
	}
	if roots.DatabaseSemantics && !info.Mode().IsRegular() {
		return Source{}, fmt.Errorf("%w: %s", ErrNonRegularTranscript, path)
	}
	if !roots.DatabaseSemantics {
		return SourceAt(path)
	}
	if candidate, found := candidateByPath(path, candidates); found {
		return candidate, nil
	}
	return Source{}, fmt.Errorf("transcript %s is not in the database", path)
}

func findLiveEventSource(id, path string, roots EventRoots, candidates [][]Source) (Source, error) {
	if !roots.RequireLiveCandidate {
		return SourceAt(path)
	}
	if candidate, found := candidateByPath(path, candidates); found {
		return candidate, nil
	}
	return Source{}, fmt.Errorf("%q: %w", id, ErrLiveSessionNotInCandidates)
}

func findEventID(id string, roots EventRoots, aliveErr error, candidates [][]Source) (Source, error) {
	if len(id) < 6 || strings.ContainsAny(id, "*?[") {
		if roots.DatabaseSemantics {
			return Source{}, fmt.Errorf("%q: session id must be at least 6 characters", id)
		}
		return Source{}, fmt.Errorf("%q: not a live session name, and too short for a session id (6+ chars); find sessions with --grep or --all --project", id)
	}
	var sources []Source
	if len(candidates) != 0 {
		return findCandidateEventID(id, roots, aliveErr, candidates)
	}
	paths, pathErr := eventTranscriptPaths(id, roots)
	if pathErr != nil {
		return Source{}, pathErr
	}
	for _, path := range paths {
		sources = append(sources, NewSource(path))
	}
	matches := matchingEventSources(sources, id)
	return chooseEventSource(id, matches, roots, aliveErr)
}

func findCandidateEventID(id string, roots EventRoots, aliveErr error, candidates [][]Source) (Source, error) {
	for _, group := range candidates {
		matches := matchingEventSources(group, id)
		if len(matches) > 0 {
			return chooseEventSource(id, matches, roots, aliveErr)
		}
	}
	return noEventSource(id, roots, true, aliveErr)
}

func candidateByPath(path string, groups [][]Source) (Source, bool) {
	for _, group := range groups {
		for _, candidate := range group {
			if candidate.Path == path {
				return candidate, true
			}
		}
	}
	return Source{}, false
}

func matchingEventSources(sources []Source, id string) []Source {
	var matches []Source
	for _, source := range sources {
		if sourceMatchesID(source, id) {
			matches = append(matches, source)
		}
	}
	return matches
}

func chooseEventSource(id string, matches []Source, roots EventRoots, aliveErr error) (Source, error) {
	switch len(matches) {
	case 0:
		return noEventSource(id, roots, false, aliveErr)
	case 1:
		if matches[0].ID == matches[0].Path && !roots.databaseOnly {
			return SourceAt(matches[0].Path)
		}
		return matches[0], nil
	}
	return Source{}, ambiguousEventSource(id, matches, roots.Home, roots.CompactAmbiguous)
}

func noEventSource(id string, roots EventRoots, supplied bool, aliveErr error) (Source, error) {
	if !supplied && roots.codexErr != nil {
		return Source{}, roots.codexErr
	}
	if aliveErr != nil {
		return Source{}, fmt.Errorf("%q: no transcript with this id; live sessions read with error: %w", id, aliveErr)
	}
	if roots.DatabaseSemantics {
		return Source{}, fmt.Errorf("%q: %w", id, ErrTranscriptIDNotInDatabase)
	}
	return Source{}, fmt.Errorf("%q: %w; find sessions with --grep or --all --project", id, ErrNoLiveSessionOrTranscript)
}

func sourceMatchesID(source Source, id string) bool {
	if source.ID != "" && source.ID != source.Path && strings.HasPrefix(source.ID, id) {
		return true
	}
	return strings.HasPrefix(eventSourceID(source), id)
}

func liveSessionPath(id string, roots EventRoots, candidates [][]Source) (string, bool, error, error) {
	if roots.Home == "" {
		return "", false, nil, nil
	}
	alive, aliveErr := session.ForHome(roots.Home).Alive()
	if in, ok := alive[id]; ok {
		projects := session.ProjectsDir(roots.Home)
		if roots.databaseOnly {
			path, err := indexedLivePath(projects, in.SessionID, candidates)
			if err != nil {
				return "", false, aliveErr, fmt.Errorf("session %s: %w", id, err)
			}
			return path, true, aliveErr, nil
		}
		t, err := session.Describe(projects, in.SessionID)
		if err != nil {
			return "", false, aliveErr, fmt.Errorf("session %s: %w", id, err)
		}
		return t.Path, true, aliveErr, nil
	}
	return "", false, aliveErr, nil
}

// indexedLivePath applies the live session's newest-copy rule only to indexed
// paths. Equal modification times keep the lexically first project.
func indexedLivePath(projects, id string, candidates [][]Source) (string, error) {
	var path string
	var newest int64
	for _, group := range candidates {
		for _, src := range group {
			if filepath.Base(src.Path) != id+".jsonl" || filepath.Dir(filepath.Dir(src.Path)) != projects {
				continue
			}
			info, err := os.Stat(src.Path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", fmt.Errorf("stat indexed live transcript: %w", err)
			}
			if mt := info.ModTime().UnixNano(); path == "" || mt > newest || mt == newest && src.Path < path {
				path, newest = src.Path, mt
			}
		}
	}
	if path == "" {
		// No visible path is a lookup failure for this REF. A resolved path
		// missing from the candidate set is handled by findLiveEventSource.
		return "", fmt.Errorf("transcript %s is missing or not loaded in the database: %w", id, os.ErrNotExist)
	}
	return path, nil
}

func eventTranscriptPaths(id string, roots EventRoots) ([]string, error) {
	primary := []string{}
	if roots.Claude != "" {
		primary = append(primary,
			filepath.Join(roots.Claude, "*", "*.jsonl"),
			filepath.Join(roots.Claude, "*", "*", "subagents", "agent-*.jsonl"))
	}
	if roots.Worker != "" {
		primary = append(primary, filepath.Join(roots.Worker, "*", "*", "*", "rollout-*.jsonl"))
	}
	paths, err := eventPathsForPatterns(id, primary)
	if err != nil || len(matchingEventSources(pathSources(paths), id)) > 0 {
		return paths, err
	}
	codex := []string{}
	for _, root := range roots.Codex {
		codex = append(codex, CodexRolloutPattern(root))
	}
	return eventPathsForPatterns(id, codex)
}

func pathSources(paths []string) []Source {
	sources := make([]Source, 0, len(paths))
	for _, path := range paths {
		sources = append(sources, NewSource(path))
	}
	return sources
}

func eventPathsForPatterns(id string, patterns []string) ([]string, error) {
	var paths []string
	seen := make(map[string]bool)
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, fmt.Errorf("find %s: %w", id, err)
		}
		for _, path := range matches {
			if !seen[path] {
				seen[path] = true
				paths = append(paths, path)
			}
		}
	}
	sort.Strings(paths)
	return paths, nil
}

func ambiguousEventSource(id string, matches []Source, home string, compact bool) error {
	if len(matches) > 1 && compact {
		return fmt.Errorf("%q is ambiguous: matches %d transcripts; give more of the id", id, len(matches))
	}
	// Path order, as the file listing gives it: every reader shows the same first candidates.
	matches = slices.Clone(matches)
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].Path < matches[j].Path })
	const maxCandidates = 10
	shown := matches[:min(len(matches), maxCandidates)]
	candidates := make([]string, len(shown))
	counts := make(map[string]int, len(matches))
	for _, source := range matches {
		counts[eventSourceID(source)]++
	}
	for i, source := range shown {
		candidates[i] = eventSourceID(source)
		if counts[candidates[i]] > 1 {
			candidates[i] = source.Path
			if tail, ok := strings.CutPrefix(source.Path, home+string(filepath.Separator)); ok {
				candidates[i] = filepath.Join("~", tail)
			}
		}
	}
	if len(matches) > len(shown) {
		candidates = append(candidates, fmt.Sprintf("… ещё %d", len(matches)-len(shown)))
	}
	return fmt.Errorf("%q is ambiguous: matches %d transcripts (%s); give more of the id", id, len(matches), strings.Join(candidates, ", "))
}

func eventSourceID(source Source) string {
	base := filepath.Base(source.Path)
	if id := FindSessionID(base); id != "" {
		return id
	}
	if id, ok := strings.CutPrefix(base, "agent-"); ok {
		return strings.TrimSuffix(id, ".jsonl")
	}
	if source.ID != "" && source.ID != source.Path {
		return source.ID
	}
	return strings.TrimSuffix(base, ".jsonl")
}

// FindSessionID returns the leftmost lowercase UUID embedded in a transcript name.
func FindSessionID(s string) string {
	const n = 36
	for i := 0; i+n <= len(s); i++ {
		if uuidAt(s[i : i+n]) {
			return s[i : i+n]
		}
	}
	return ""
}

func uuidAt(s string) bool {
	for j := range len(s) {
		c := s[j]
		if j == 8 || j == 13 || j == 18 || j == 23 {
			if c != '-' {
				return false
			}
		} else if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
