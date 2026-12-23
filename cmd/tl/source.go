package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/transcript"
)

type source = transcript.Source

// sinceDefault — окно --all без --since: за неделю транскриптов около 2 ГБ, за всё время — больше 10.
const sinceDefault = 7 * 24 * time.Hour

const idPrefix = "id:"

// linkLength is the length of the id in a link unless another id starts the same.
const linkLength = 8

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

// liveSessionNames returns the names readable now; the error names registry records skipped because they are being written.
func liveSessionNames(home string) (map[string]bool, error) {
	alive, err := session.ForHome(home).Alive()
	names := make(map[string]bool, len(alive))
	for name := range alive {
		names[name] = true
	}
	return names, err
}

// sourceLinkIDs assigns each of sources the shortest prefix of its id that is unique in find's full search area:
// paths, which has at least every name whose id starts as one of theirs, and selected, the transcripts of the call. A
// source in neither, a parent that is no transcript of the database, gets its path and counts against no id.
func sourceLinkIDs(sources, selected []source, paths []string, home string, liveNames map[string]bool) map[string]string {
	fullIDs := make(map[string]string, len(paths)+len(selected))
	searchable := make(map[string]bool, len(paths))
	for _, path := range paths {
		searchable[path] = true
		fullIDs[path] = sourceFullID(source{Path: path, ID: path})
	}
	for _, src := range selected {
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
		length := min(linkLength, len(id))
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
	id   string // as given, the "id:" prefix included: resolution takes it off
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
