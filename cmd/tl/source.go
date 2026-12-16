package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/session"
	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcriptdb"
)

type source = transcript.Source

// sinceDefault — окно --all без --since: за неделю транскриптов около 2 ГБ, за всё время — больше 10.
const sinceDefault = 7 * 24 * time.Hour

func resolve(opts options, e env) ([]source, error) {
	return resolveWith(opts, e, func(since time.Time) ([]source, error) {
		sources, err := transcript.AllSourcesWindow(e.home, since, opts.until, opts.project, opts.codex, !opts.noSubagents)
		if err != nil || !opts.codexExt {
			return sources, err
		}
		roots, err := transcript.CodexRoots(e.home)
		if err != nil {
			return nil, err
		}
		ext, err := transcript.CodexRootSources(roots, since, opts.until, opts.project)
		if err != nil {
			return nil, err
		}
		sources = append(sources, ext...)
		sort.Slice(sources, func(i, j int) bool { return sources[i].Path < sources[j].Path })
		return sources, nil
	}, func(arg string) (string, error) { return find(arg, e.home) })
}

// resolveWith is resolve over a listing of the --all window and a find of a named session: the folders or the
// database's list of files give them.
func resolveWith(opts options, e env, window func(since time.Time) ([]source, error), find func(string) (string, error)) ([]source, error) {
	if err := allWithSessionError(opts); err != nil {
		return nil, err
	}
	if opts.all {
		since := opts.since
		if since.IsZero() {
			since = e.now.Add(-sinceDefault)
		}
		sources, err := window(since)
		if err != nil {
			return nil, readError{err}
		}
		return sources, nil
	}
	args := opts.args
	current := len(args) == 0
	if current {
		if e.sessionID == "" {
			return nil, errors.New("no SESSION and not inside a Claude Code session; name one or use --all")
		}
		args = []string{e.sessionID}
	}
	var out []source
	for _, a := range args {
		path, err := find(a)
		if err != nil {
			return nil, err
		}
		if current {
			e.collect.pinCurrent(a, path)
		} else {
			e.collect.pin(a, e.home, path)
		}
		src, err := transcript.SourceAt(path)
		if err != nil {
			return nil, err
		}
		out = append(out, src)
		if opts.subagents {
			subs, err := transcript.SubSources(path)
			if err != nil {
				return nil, err
			}
			out = append(out, subs...)
		}
	}
	return out, nil
}

// find — файл транскрипта по пути, имени живой сессии или id (префиксу id).
func find(arg, home string) (string, error) {
	return findIn(arg, home, func() ([]string, error) { return transcriptPaths(home) })
}

// findIn is find over the transcript names that names lists: the folders, or the database's list of files.
func findIn(arg, home string, names func() ([]string, error)) (string, error) {
	arg = transcript.RefName(arg, home)
	roots := transcript.EventRootsForHome(home)
	if strings.HasSuffix(arg, ".jsonl") || strings.Contains(arg, string(filepath.Separator)) {
		src, _, _, err := transcript.FindEventsInFiles(context.Background(), arg, roots, nil, nil, transcript.EventLookupOptions{})
		if err != nil {
			return "", err
		}
		return src.Path, nil
	}
	if src, _, _, err := transcript.FindEvents(arg, roots, []transcript.Source{}); err == nil {
		return src.Path, nil
	}
	paths, err := names()
	if err != nil {
		return "", err
	}
	candidates := make([]transcriptdb.File, 0, len(paths))
	for _, path := range paths {
		candidates = append(candidates, transcriptdb.File{Path: path})
	}
	src, _, _, err := transcript.FindEventsInFiles(context.Background(), arg, roots, candidates, nil, transcript.EventLookupOptions{})
	if err != nil {
		return "", searchError(arg, home, err)
	}
	return src.Path, nil
}

const idPrefix = "id:"

func sourceFullID(src source) string {
	base := filepath.Base(src.Path)
	if id := transcript.FindSessionID(base); id != "" {
		return id
	}
	if id, ok := strings.CutPrefix(base, "agent-"); ok {
		return strings.TrimSuffix(id, ".jsonl")
	}
	if src.ID != "" && src.ID != src.Path {
		return src.ID
	}
	if id, ok := strings.CutSuffix(base, ".jsonl"); ok {
		return id
	}
	return src.ID
}

// transcriptPaths lists only transcript names in the same roots searched by find. A test counts the listings.
var transcriptPaths = listTranscriptPaths

func listTranscriptPaths(home string) ([]string, error) {
	var paths []string
	for _, pattern := range transcriptPatterns(home) {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, fmt.Errorf("glob transcript names: %w", err)
		}
		paths = append(paths, matches...)
	}
	sort.Strings(paths)
	return paths, nil
}

// transcriptPatterns — the names find and the link ids know: Claude Code sessions, their subagents, worker rollouts.
func transcriptPatterns(home string) []string {
	projects := session.ProjectsDir(home)
	return []string{
		filepath.Join(projects, "*", "*.jsonl"),
		filepath.Join(projects, "*", "*", "subagents", "agent-*.jsonl"),
		filepath.Join(transcript.WorkerSessions(home), "*", "*", "*", "rollout-*.jsonl"),
	}
}

// liveSessionNames returns the names readable now; the error names registry records skipped because they are being written.
func liveSessionNames(home string) (map[string]bool, error) {
	alive, err := session.ForHome(home).Alive()
	names := make(map[string]bool, len(alive))
	for name := range alive {
		names[name] = true
	}
	return names, err
}

// sourceLinkIDs assigns each selected path the shortest prefix unique in find's full search area.
func sourceLinkIDs(sources []source, allPaths []string, home string, liveNames map[string]bool) map[string]string {
	fullIDs := make(map[string]string, len(allPaths)+len(sources))
	searchable := make(map[string]bool, len(allPaths))
	for _, path := range allPaths {
		searchable[path] = true
		fullIDs[path] = sourceFullID(source{Path: path, ID: path})
	}
	for _, src := range sources {
		fullIDs[src.Path] = sourceFullID(src)
	}
	counts := make(map[string]int, len(fullIDs))
	unique := make([]string, 0, len(fullIDs))
	for _, id := range fullIDs {
		if counts[id] == 0 {
			unique = append(unique, id)
		}
		counts[id]++
	}
	sort.Strings(unique)
	ids := make(map[string]string, len(sources))
	for _, src := range sources {
		path, id := src.Path, fullIDs[src.Path]
		base := filepath.Base(path)
		if !searchable[path] {
			ids[path] = tilde(path, home)
			continue
		}
		if src.ID == path && transcript.FindSessionID(base) == "" && !strings.HasPrefix(base, "agent-") {
			ids[path] = tilde(path, home)
			continue
		}
		if counts[id] > 1 {
			ids[path] = tilde(path, home)
			continue
		}
		length := min(8, len(id))
		at := sort.SearchStrings(unique, id)
		common := 0
		if at > 0 {
			common = max(common, commonPrefix(id, unique[at-1]))
		}
		if at+1 < len(unique) {
			common = max(common, commonPrefix(id, unique[at+1]))
		}
		if common >= len(id) {
			ids[path] = tilde(path, home)
			continue
		}
		length = max(length, common+1)
		for length < len(id) && liveNames[id[:length]] {
			length++
		}
		if liveNames[id[:length]] {
			ids[path] = tilde(path, home)
		} else {
			ids[path] = id[:length]
		}
	}
	return ids
}

func commonPrefix(a, b string) int {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	return i
}

type eventRef struct {
	id   string // as given, the "id:" prefix included: find takes it off
	line int
}

// splitRefs accepts either session arguments or event references, never a mixture.
func splitRefs(args []string) ([]eventRef, error) {
	refs := make([]eventRef, 0, len(args))
	matched := 0
	for _, arg := range args {
		parsed, ok, err := parseEventRefs(arg)
		if err != nil {
			return nil, err
		}
		if ok {
			matched++
			refs = append(refs, parsed...)
		}
	}
	if matched == 0 {
		return nil, nil
	}
	if matched != len(args) {
		return nil, errors.New("REF cannot be combined with SESSION")
	}
	return refs, nil
}

func parseEventRefs(arg string) ([]eventRef, bool, error) {
	id, line, ok, err := transcript.ParseEventRef(arg)
	if err != nil || ok {
		if ok {
			return []eventRef{{id: id, line: line}}, true, err
		}
		return nil, false, err
	}
	// id: also prefixes session names. Without a numeric line it is a SESSION; RefName
	// removes the prefix when either backend resolves the name.
	if strings.HasPrefix(arg, idPrefix) && strings.Count(arg, ":") == 1 {
		return nil, false, nil
	}
	colon := strings.LastIndexByte(arg, ':')
	if colon < 1 {
		return nil, false, nil
	}
	id, spec := arg[:colon], arg[colon+1:]
	sep := ","
	if strings.Contains(spec, "..") {
		sep = ".."
	} else if strings.Contains(spec, "-") {
		sep = "-"
	}
	if sep != "," && strings.Contains(spec, ",") {
		return nil, true, fmt.Errorf("ref %s: a range and a list do not mix in one REF; give them as separate REFs", arg)
	}
	parts := strings.Split(spec, sep)
	if len(parts) < 2 || sep != "," && len(parts) != 2 {
		return nil, false, nil
	}
	lines := make([]int, 0, len(parts))
	for _, part := range parts {
		n, parseErr := strconv.Atoi(part)
		if parseErr != nil || n < 1 || n > 999999999 {
			return nil, true, fmt.Errorf("ref %s: line number must be between 1 and 999999999", arg)
		}
		lines = append(lines, n)
	}
	if sep != "," {
		if lines[1] < lines[0] {
			return nil, true, fmt.Errorf("ref %s: range end precedes start", arg)
		}
		if lines[1]-lines[0] > 100000 {
			return nil, true, fmt.Errorf("ref %s: range is too large", arg)
		}
		lines = makeRange(lines[0], lines[1])
	}
	refs := make([]eventRef, len(lines))
	for i, n := range lines {
		refs[i] = eventRef{id: id, line: n}
	}
	return refs, true, nil
}

func makeRange(first, last int) []int {
	lines := make([]int, last-first+1)
	for i := range lines {
		lines[i] = first + i
	}
	return lines
}
