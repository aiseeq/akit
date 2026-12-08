package transcript

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/aiseeq/akit/session"
)

var eventReference = regexp.MustCompile(`^(.+):([1-9][0-9]{0,8})$`)

// ErrLiveSessionNotInCandidates means a live session is missing from an authoritative candidate set.
var ErrLiveSessionNotInCandidates = errors.New("live session transcript is not in the candidate set")

// ErrNonRegularTranscript means an event reference names a non-regular filesystem entry.
var ErrNonRegularTranscript = errors.New("transcript is not a regular file")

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
	path, ok, aliveErr, err := liveSessionPath(id, roots)
	if err != nil {
		return Source{}, err
	}
	if ok {
		return findLiveEventSource(id, path, roots, candidates)
	}
	return findEventID(id, roots, aliveErr, candidates)
}

func findEventPath(path string, roots EventRoots, candidates [][]Source) (Source, error) {
	info, err := os.Stat(path)
	if err != nil {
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
		if matches[0].ID == matches[0].Path {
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
		return Source{}, fmt.Errorf("%q: no transcript with this id in the database", id)
	}
	return Source{}, fmt.Errorf("%q: no live session with this name and no transcript with this id; find sessions with --grep or --all --project", id)
}

func sourceMatchesID(source Source, id string) bool {
	if source.ID != "" && source.ID != source.Path && strings.HasPrefix(source.ID, id) {
		return true
	}
	return strings.HasPrefix(eventSourceID(source), id)
}

func liveSessionPath(id string, roots EventRoots) (string, bool, error, error) {
	if roots.Home == "" {
		return "", false, nil, nil
	}
	alive, aliveErr := session.ForHome(roots.Home).Alive()
	if in, ok := alive[id]; ok {
		t, err := session.Describe(filepath.Join(roots.Home, ".claude", "projects"), in.SessionID)
		if err != nil {
			return "", false, aliveErr, fmt.Errorf("session %s: %w", id, err)
		}
		return t.Path, true, aliveErr, nil
	}
	return "", false, aliveErr, nil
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
