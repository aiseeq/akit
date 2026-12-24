package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/transcript"
)

func TestDBCodexReferenceGroups(t *testing.T) {
	t.Parallel()
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	e.serve(t, ch)
	for _, tc := range []struct {
		ref   string
		lines []int
	}{
		{"0199aaaa:1-9", []int{1, 2, 3, 4, 5, 6, 7, 8, 9}},
		{"0199aaaa:2..8", []int{2, 3, 4, 5, 6, 7, 8}},
		{"0199aaaa:1,3,4,5,9", []int{1, 3, 4, 5, 9}},
		{"id:0199aaaa:2-8", []int{2, 3, 4, 5, 6, 7, 8}},
		{"0199aaaa-0000-7000-8000-000000000001:2-8", []int{2, 3, 4, 5, 6, 7, 8}},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			prefix := strings.Split(tc.ref, ":")
			id := prefix[0]
			if id == "id" {
				id += ":" + prefix[1]
			}
			var wantOut, wantErr strings.Builder
			wantCode := 0
			for _, line := range tc.lines {
				code, out, errs := runTL(t, e, fmt.Sprintf("%s:%d", id, line))
				wantCode = max(wantCode, code)
				wantOut.WriteString(out)
				wantErr.WriteString(errs)
			}
			ch.rawQueries = nil
			code, out, errs := runTL(t, e, tc.ref)
			wantEvents, missing := splitNotices(t, wantOut.String())
			events, joined := splitNotices(t, out)
			if code != wantCode || events != wantEvents || errs != wantErr.String() {
				t.Errorf("group=(%d,%q,%q), individual=(%d,%q,%q)", code, out, errs, wantCode, wantOut.String(), wantErr.String())
			}
			// The lines without an event are the same ones, named in one notice.
			if len(missing) == 0 || !slices.Equal(slices.Concat(joined...), slices.Concat(missing...)) || len(joined) != 1 {
				t.Errorf("notices of the group name %v, of the lines %v", joined, missing)
			}
			if len(ch.rawQueries) != 1 {
				t.Errorf("raw queries = %d, want 1", len(ch.rawQueries))
			}
		})
	}
}

// splitNotices takes the "no event" notices out of the output of tl; each is given by the lines it names.
func splitNotices(t *testing.T, out string) (events string, notices [][]int) {
	t.Helper()
	var rest strings.Builder
	for line := range strings.Lines(out) {
		notice, ok := strings.CutPrefix(line, "tl: no event at ")
		if !ok {
			rest.WriteString(line)
			continue
		}
		where, _, _ := strings.Cut(notice, " (")
		var lines []int
		for span := range strings.SplitSeq(where[strings.LastIndexByte(where, ':')+1:], ",") {
			first, last, ok := strings.Cut(span, "-")
			if !ok {
				last = first
			}
			from, err1 := strconv.Atoi(first)
			to, err2 := strconv.Atoi(last)
			if err1 != nil || err2 != nil || to < from {
				t.Fatalf("notice %q", line)
			}
			for n := from; n <= to; n++ {
				lines = append(lines, n)
			}
		}
		notices = append(notices, lines)
	}
	return rest.String(), notices
}

// Several transcripts in one call: each has one notice, after its last event, whatever the order of the references.
func TestMissingLinesJoinPerTranscript(t *testing.T) {
	t.Parallel()
	e, paths, _ := dbCorpus(t)
	gap := writeReviewClaude(t, e, "-home-x-gap", dbGapSession,
		`{"type":"queue-operation"}`,
		userRecord("2026-10-25T10:10:01.000Z", "gap event"),
		`{"type":"queue-operation"}`,
		`{"type":"queue-operation"}`)
	e.serve(t, newFakeCH(t, append(paths, gap), nil))
	const tail = " (service record, unparsable line or out of range)\n"
	code, single, _ := runTL(t, e, dbGapSession+":3")
	if want := "tl: no event at " + dbGapSession + ":3" + tail; code != exitNone || single != want {
		t.Fatalf("single reference = %d, %q, want %q", code, single, want)
	}
	if _, prefixed, _ := runTL(t, e, idPrefix+dbGapSession+":3"); prefixed != single {
		t.Errorf("with %s: %q, want %q", idPrefix, prefixed, single)
	}
	_, event, _ := runTL(t, e, dbGapSession+":2")
	code, out, errs := runTL(t, e, dbGapSession+":1-4")
	if want := event + "tl: no event at " + dbGapSession + ":1,3-4" + tail; code != exitNone || out != want || errs != "" {
		t.Errorf("range = %d, %q, %q, want %q", code, out, errs, want)
	}
	_, other, _ := runTL(t, e, "0199aaaa:5")
	_, otherMissing, _ := runTL(t, e, "0199aaaa:1")
	code, out, errs = runTL(t, e, dbGapSession+":1", "0199aaaa:1", dbGapSession+":2-3", "0199aaaa:5")
	if want := event + "tl: no event at " + dbGapSession + ":1,3" + tail + other + otherMissing; code != exitNone || out != want || errs != "" {
		t.Errorf("mixed = %d, %q, %q, want %q", code, out, errs, want)
	}
}

const dbGapSession = "abcdef00-0000-4000-8000-000000000077"

// A longer prefix shared by a worker rollout and a Claude session stays ambiguous: only the worker's full UUID names
// it by its file name, as when its lines are read one by one.
func TestDBCodexReferenceLongPrefixStaysAmbiguous(t *testing.T) {
	t.Parallel()
	e, paths, _ := dbCorpus(t)
	claude := writeReviewClaude(t, e, "-home-x-proj", "0199aaaa-0000-4000-8000-000000000002",
		userRecord("2026-10-25T11:00:00.000Z", "neighbor one"),
		agentRecord("2026-10-25T11:00:01.000Z", "neighbor two"),
		userRecord("2026-10-25T11:00:02.000Z", "neighbor three"),
		agentRecord("2026-10-25T11:00:03.000Z", "neighbor four"))
	ch := newFakeCH(t, append(paths, claude), nil)
	e.serve(t, ch)
	for _, ref := range []string{"0199aaaa-0000:3-4", "id:0199aaaa-0000:3-4"} {
		if code, out, _ := runTL(t, e, ref); code != 2 || out != "" {
			t.Errorf("%s: code %d, stdout %q; want an ambiguous id: code 2, no events", ref, code, out)
		}
	}
	ch.rawQueries = nil
	if code, out, _ := runTL(t, e, "0199aaaa-0000-7000-8000-000000000001:3-4"); code != 0 || strings.Contains(out, "neighbor") {
		t.Errorf("worker full UUID: code %d, stdout %q; want the worker's events", code, out)
	}
	if len(ch.rawQueries) != 1 {
		t.Errorf("worker full UUID: raw queries = %d, want 1", len(ch.rawQueries))
	}
}

// A Codex group answers from the file its lines would each come from, whatever else shares the id: an external
// rollout with the same longer prefix, or a subagent named by the worker's full UUID.
func TestDBCodexReferenceGroupMatchesLines(t *testing.T) {
	t.Parallel()
	const worker = "0199aaaa-0000-7000-8000-000000000001"
	for _, tc := range []struct {
		name string
		add  func(t *testing.T, e env) string
		ids  []string
	}{
		{"external_long_prefix", func(t *testing.T, e env) string {
			root := filepath.Join(e.home, ".codex", "sessions")
			writeWorkFile(t, transcript.CodexRootsFile(e.home), []string{root})
			path := filepath.Join(root, "2026", "10", "25", "rollout-2026-10-25T10-20-00-0199aaaa-0000-4000-8000-000000000003.jsonl")
			rows := extRolloutRows("/work/project", "external marker")
			rows[3] = rows[2]
			writeWorkFile(t, path, rows)
			return path
		}, []string{"0199aaaa-0000", "id:0199aaaa-0000"}},
		{"subagent_full_uuid", func(t *testing.T, e env) string {
			path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", dbOtherSession, "subagents", "agent-"+worker+".jsonl")
			writeWorkFile(t, path, []string{
				userRecord("2026-10-25T11:00:00.000Z", "sub one"), agentRecord("2026-10-25T11:00:01.000Z", "sub two"),
				userRecord("2026-10-25T11:00:02.000Z", "sub three"), agentRecord("2026-10-25T11:00:03.000Z", "sub four")})
			return path
		}, []string{worker, "id:" + worker}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			ch := newFakeCH(t, append(paths, tc.add(t, e)), nil)
			e.serve(t, ch)
			var wantOut, wantErr strings.Builder
			wantCode := 0
			for _, id := range tc.ids {
				wantOut.Reset()
				wantErr.Reset()
				wantCode = 0
				for _, line := range []int{3, 4} {
					code, out, errs := runTL(t, e, fmt.Sprintf("%s:%d", id, line))
					wantCode = max(wantCode, code)
					wantOut.WriteString(out)
					wantErr.WriteString(errs)
				}
				for _, spec := range []string{"3-4", "3..4", "3,4"} {
					ref := id + ":" + spec
					if code, out, errs := runTL(t, e, ref); code != wantCode || out != wantOut.String() || errs != wantErr.String() {
						t.Errorf("%s: group=(%d,%q,%q), lines=(%d,%q,%q)", ref, code, out, errs, wantCode, wantOut.String(), wantErr.String())
					}
				}
			}
		})
	}
}
