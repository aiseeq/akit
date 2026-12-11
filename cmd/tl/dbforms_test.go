package main

import (
	"io"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/transcript"
)

func TestDBWorktimeLiteralPrefilterAndEpoch(t *testing.T) {
	if got := hayLike([]string{"%", "_"}); got != `%\%%\_%` {
		t.Fatalf("wildcard literal LIKE pattern = %q", got)
	}
	e := fakeHome(t)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
	id := "90000000-0000-4000-8000-000000000101"
	path := filepath.Join(dir, id+".jsonl")
	writeWorkFile(t, path, []string{
		workRecord(t, "user", time.Unix(0, 0), "KEY_100%", ""),
		workRecord(t, "user", e.now.Add(-time.Hour), "KEY_100%", ""),
		workRecord(t, "user", e.now.Add(-55*time.Minute), "яKEY_100%", ""),
		workRecord(t, "agent", e.now.Add(-time.Hour+time.Minute), "finished", ""),
		workRecord(t, "user", e.now.Add(-30*time.Minute), "KEYX100X", ""),
	})
	ch := newFakeCH(t, []string{path}, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendDB
	probeCompare(t, e, "worktime percent and underscore literal", "--all", "--worktime", "--grep", "KEY_100%")
	if !slices.Contains(ch.requests(), "worktime") {
		t.Fatalf("worktime did not query event rows: %v", ch.requests())
	}
}

func TestDBWorktimeActivityQueryProjectsOnlyNeededColumns(t *testing.T) {
	d := &dbPath{opts: options{grep: "KEY"}}
	query, err := d.worktimeQuery([]uint64{1}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query.SQL, "text") || strings.Contains(query.SQL, "images") || strings.Contains(query.SQL, "who") {
		t.Fatalf("activity query reads unused payload: %s", query.SQL)
	}
	if got, want := chArray(query.Params["roles"]), func() []string {
		roles := make([]string, len(worktimeActivityRoleList))
		for i, role := range worktimeActivityRoleList {
			roles[i] = string(role)
		}
		return roles
	}(); !slices.Equal(got, want) {
		t.Fatalf("activity query roles = %v, want shared worktime roles %v", got, want)
	}
	keyQuery, err := d.worktimeQuery([]uint64{1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := chArray(keyQuery.Params["roles"]); !slices.Equal(got, []string{"user", "agent", "cmd", "note", "peer"}) {
		t.Fatalf("key query roles = %v", got)
	}
	if selected, _, _ := strings.Cut(keyQuery.SQL, " FROM events"); strings.Contains(selected, "images") || strings.Contains(selected, "raw") {
		t.Fatalf("key query selects unused payload: %s", selected)
	}
}

func TestDBWorktimeKeyIsMatchedAsGrep(t *testing.T) {
	for _, tc := range []struct {
		key      string
		trigrams []string // of the one literal the index answers
		like     string   // of a literal too short for the index
	}{
		{"TL_BACKEND", []string{"tl_", "l_b", "_ba", "bac", "end"}, ""},
		{"100%", []string{"100", "00%"}, ""},
		{"foo\"bar", []string{"foo", "oo\"", "o\"b", "\"ba", "bar"}, ""},
		{"%_", nil, `%\%\_%`},
		{"İ", nil, ""},
		{"(?-i:FOO)", []string{"foo"}, ""},
	} {
		cond, params, err := worktimeCondition(tc.key)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(cond, "match(concat(who, ' ', text), {grep:String})") ||
			tsvUnescape(params["grep"]) != "(?-s)(?i)"+worktimePattern(tc.key) {
			t.Errorf("%q: the key is not decided by the pattern of the file path: %s %v", tc.key, cond, params)
		}
		if got := chArray(params["hay0_0"]); strings.Contains(cond, "hasAllTokens") != (tc.trigrams != nil) || tc.trigrams != nil && !slices.Equal(got, tc.trigrams) {
			t.Errorf("%q: trigrams %q, want %q: %s", tc.key, got, tc.trigrams, cond)
		}
		if strings.Contains(cond, "hay LIKE") != (tc.like != "") || tc.like != "" && tsvUnescape(params["hay0_0"]) != tc.like {
			t.Errorf("%q: LIKE %q, want %q: %s", tc.key, params["hay0_0"], tc.like, cond)
		}
	}
	if _, _, err := worktimeCondition("("); err == nil {
		t.Error("a key that is no regexp went to the server")
	}
}

func TestDBWorktimeDropsOnlyEpochKey(t *testing.T) {
	e := fakeHome(t)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
	id := "90000000-0000-4000-8000-000000000106"
	path := filepath.Join(dir, id+".jsonl")
	writeWorkFile(t, path, []string{workRecord(t, "user", time.Unix(0, 0), "EPOCH-ONLY", "")})
	ch := newFakeCH(t, []string{path}, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendDB
	code, out, stderr := runTL(t, e, "--all", "--worktime", "--grep", "EPOCH-ONLY")
	if code != exitNone || !strings.Contains(out, "no sessions with matching key") || strings.Contains(stderr, "reading files instead") {
		t.Fatalf("epoch key was not discarded: code=%d output=%q stderr=%q", code, out, stderr)
	}
}

func TestDBWorktimeRestoresStoredImageMarkersOnce(t *testing.T) {
	stored := (transcript.Event{Text: "KEY", Images: 2}).Shown()
	text := trimStoredImageMarkers(stored, 2)
	shown := (transcript.Event{Text: text, Images: 2}).Shown()
	if text != "KEY" || shown != stored {
		t.Fatalf("stored text=%q shown=%q, want text KEY and exactly the stored markers %q", text, shown, stored)
	}
}

func TestDBWorktimeRowDiscardsEpochTimestamp(t *testing.T) {
	result := map[string][]time.Time{}
	byID := map[uint64]source{1: {Path: "session.jsonl"}}
	if err := appendWorktimeRow(result, byID, []string{"1", "0"}); err != nil {
		t.Fatal(err)
	}
	if len(result) != 0 {
		t.Fatalf("epoch timestamp was retained: %v", result)
	}
}

func TestDBFormsUseExplicitRetentionRoles(t *testing.T) {
	worktime := dbFormRetentionOptions(options{worktime: true}).roles
	wantWorktime := roleSet(transcript.User, transcript.Ask, transcript.Peer, transcript.Agent, transcript.Cmd, transcript.Out, transcript.Note)
	if !maps.Equal(worktime, wantWorktime) {
		t.Fatalf("worktime retention roles = %v, want %v", worktime, wantWorktime)
	}
	questions := dbFormRetentionOptions(options{openQuestions: true}).roles
	wantQuestions := roleSet(transcript.Agent, transcript.Cmd, transcript.Out)
	if !maps.Equal(questions, wantQuestions) {
		t.Fatalf("open-questions retention roles = %v, want %v", questions, wantQuestions)
	}
}

func TestDBOpenQuestionsReadsRawCandidatesAndAgentText(t *testing.T) {
	e := fakeHome(t)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
	id := "90000000-0000-4000-8000-000000000102"
	path := filepath.Join(dir, id+".jsonl")
	writeWorkFile(t, path, []string{
		`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"content":[{"type":"text","text":"Would you ship this?"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:01:00Z","message":{"content":[{"type":"tool_use","id":"ask-1","name":"AskUserQuestion","input":{"questions":[{"question":"Which option?"}]}}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:02:00Z","message":{"content":"A"}}`,
		`{"type":"assistant","isSidechain":true,"timestamp":"2026-10-25T10:03:00Z","message":{"content":[{"type":"tool_use","id":"side-ask","name":"AskUserQuestion","input":{"questions":[{"question":"Subagent only?"}]}}]}}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:04:00Z","message":{"content":[{"type":"tool_use","id":"ask-2","name":"AskUserQuestion","input":{"questions":[{"question":"Unanswered question?"}]}}]}}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:05:00Z","message":{"content":[{"type":"tool_use","id":"ask-failed","name":"AskUserQuestion","input":{"questions":[{"question":"Failed call?"}]}}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:06:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"ask-failed","is_error":true,"content":"failed"}]}}`,
	})
	ch := newFakeCH(t, []string{path}, nil)
	if len(ch.files) != 1 || len(ch.files[0].events) == 0 {
		t.Fatalf("agent image fixture was not indexed: %+v", ch.files)
	}
	// The indexed event carries image count separately from text. A trailing newline makes
	// Shown's display marker a separate paragraph, so using Shown would hide the question.
	ch.files[0].events[0].ev.Images = 1
	ch.files[0].events[0].ev.Text = "Would you ship this?\n"
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendDB
	probeCompare(t, e, "open questions raw fields and agent text", filepath.Base(path)[:8], "--open-questions")
	requests := ch.requests()
	if !slices.Contains(requests, "open-questions-events") || !slices.Contains(requests, "open-questions-raw") {
		t.Fatalf("open questions did not query events and candidate raw lines: %v", requests)
	}
	e.backend = backendDB
	code, out, stderr := runTL(t, e, filepath.Base(path)[:8], "--open-questions")
	if code != 0 || strings.Contains(stderr, "reading files instead") || !strings.Contains(out, "Would you ship this?") || !strings.Contains(out, "Which option?") || !strings.Contains(out, "Unanswered question?") || strings.Contains(out, "Subagent only?") || strings.Contains(out, "Failed call?") || strings.Contains(out, "[image]") {
		t.Fatalf("open question edge cases: code=%d agent=%t answered=%t unanswered=%t sidechain=%t failed=%t image=%t", code,
			strings.Contains(out, "Would you ship this?"), strings.Contains(out, "Which option?"), strings.Contains(out, "Unanswered question?"),
			strings.Contains(out, "Subagent only?"), strings.Contains(out, "Failed call?"), strings.Contains(out, "[image]"))
	}
}

func TestDBOpenQuestionsCollectsAgentTextWithoutImageMarker(t *testing.T) {
	const id = uint64(17)
	const path = "/synthetic/session.jsonl"
	raw := []byte(`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"content":[{"type":"text","text":"Ship this?\n"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}}`)
	parsed, err := transcript.NewParser().Parse(raw)
	if err != nil || len(parsed) != 1 {
		t.Fatalf("parse image question: events=%+v err=%v", parsed, err)
	}
	parsed[0].Line = 1
	parsed[0].Time = time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
	parsed[0].Images = 1 // mirror the indexed image count stored alongside events.text
	stored := parsed[0].Shown()
	item, err := openQuestionEvent([]string{"17", "1", "", "agent", "", stored, "1"}, 1, parsed[0].Time.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	wantText := strings.TrimSuffix(stored, "\n[image]")
	if item.Text != wantText {
		t.Fatalf("restored stored text = %q, want image marker removed: %q", item.Text, wantText)
	}
	d := &dbPath{files: map[string]*dbFile{path: {id: id, path: path}}}
	questions, err := d.collectOpenQuestions(
		[]source{{Path: path, ID: path}},
		map[uint64]source{id: {Path: path, ID: path}},
		[]dbQuestionRowEvent{{id: id, ev: item}},
		map[[2]uint64][]transcript.Event{{id, 1}: parsed},
		io.Discard,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(questions) != 1 || questions[0].text != "Ship this?" {
		t.Fatalf("questions from stored image text = %+v (stored=%q)", questions, stored)
	}
}

func TestDBFormsRetentionFallsBackForOldWorktimeWindowAndQuestions(t *testing.T) {
	e := fakeHome(t)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
	old := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	id := "90000000-0000-4000-8000-000000000103"
	path := filepath.Join(dir, id+".jsonl")
	writeWorkFile(t, path, []string{
		workRecord(t, "user", old, "OLD-KEY", ""),
		workRecord(t, "agent", old.Add(time.Minute), "Should we proceed?", ""),
	})
	ch := newFakeCH(t, []string{path}, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	for _, args := range [][]string{
		{"--all", "--since", "2026-01-05", "--worktime", "--grep", "OLD-KEY"},
		{filepath.Base(path)[:8], "--open-questions"},
	} {
		e.backend = backendFiles
		_, filesOut, _ := runTL(t, e, args...)
		e.backend = backendDB
		code, dbOut, dbErr := runTL(t, e, args...)
		e.backend = backendFiles
		if dbOut != filesOut || code != 0 || !strings.Contains(dbErr, "reading files instead") || strings.Contains(dbErr, "данные актуальны") {
			t.Fatalf("old retained window did not use files fallback for %q: code=%d files=%q db=%q stderr=%q", args, code, filesOut, dbOut, dbErr)
		}
	}
}

func TestDBFormsQueryErrorsReadFiles(t *testing.T) {
	e := fakeHome(t)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
	id := "90000000-0000-4000-8000-000000000107"
	path := filepath.Join(dir, id+".jsonl")
	writeWorkFile(t, path, []string{
		workRecord(t, "user", e.now.Add(-time.Hour), "FALLBACK-KEY", ""),
		workRecord(t, "agent", e.now.Add(-time.Hour+time.Minute), "Should we use the file fallback?", ""),
	})
	for _, tc := range []struct {
		name  string
		query string
		args  []string
	}{
		{name: "worktime", query: "worktime", args: []string{"--all", "--worktime", "--grep", "FALLBACK-KEY"}},
		{name: "open questions", query: "open-questions-events", args: []string{filepath.Base(path)[:8], "--open-questions"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := newFakeCH(t, []string{path}, nil)
			ch.fail = map[string]bool{tc.query: true}
			srv := httptest.NewServer(ch)
			defer srv.Close()
			t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
			e.backend = backendFiles
			filesCode, filesOut, _ := runTL(t, e, tc.args...)
			e.backend = backendDB
			dbCode, dbOut, dbErr := runTL(t, e, tc.args...)
			if dbCode != filesCode || dbOut != filesOut || !strings.Contains(dbErr, "reading files instead") {
				t.Fatalf("query error did not fall back: files=(%d,%q), db=(%d,%q,%q)", filesCode, filesOut, dbCode, dbOut, dbErr)
			}
		})
	}
}

func TestDBWorktimeUsesStoredParentAfterParentLeavesDisk(t *testing.T) {
	e := fakeHome(t)
	e.now = time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
	parentID := "90000000-0000-4000-8000-000000000104"
	parentPath := filepath.Join(dir, parentID+".jsonl")
	childPath := filepath.Join(strings.TrimSuffix(parentPath, ".jsonl"), "subagents", "agent-a1b2c3d4e5f6.jsonl")
	start := e.now.Add(-time.Hour)
	writeWorkFile(t, parentPath, []string{workRecord(t, "user", start, "PARENT-KEY", ""), workRecord(t, "agent", start.Add(10*time.Minute), "parent work", "")})
	writeWorkFile(t, childPath, []string{workRecord(t, "agent", start.Add(5*time.Minute), "child work", "")})
	ch := newFakeCH(t, []string{parentPath, childPath}, nil)
	if err := os.Remove(parentPath); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendDB
	code, dbOut, dbErr := runTL(t, e, "--all", "--worktime", "--grep", "PARENT-KEY")
	if code != 0 || dbErr != "" || !strings.Contains(dbOut, "2026-11-10\t") {
		t.Fatalf("stored parent was not used: code=%d output=%q stderr=%q", code, dbOut, dbErr)
	}
	e.backend = backendFiles
	fileCode, fileOut, _ := runTL(t, e, "--all", "--worktime", "--grep", "PARENT-KEY")
	if fileCode == code && fileOut == dbOut {
		t.Fatalf("expected the documented missing-parent difference, both returned code=%d output=%q", code, dbOut)
	}
}

func TestDBWorktimeIncludesSubagentActivityInParentKeyWindow(t *testing.T) {
	e := fakeHome(t)
	e.now = time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
	parentID := "90000000-0000-4000-8000-000000000107"
	parentPath := filepath.Join(dir, parentID+".jsonl")
	childPath := filepath.Join(strings.TrimSuffix(parentPath, ".jsonl"), "subagents", "agent-a1b2c3d4e5f6.jsonl")
	start := e.now.Add(-time.Hour)
	writeWorkFile(t, parentPath, []string{workRecord(t, "user", start, "PARENT-KEY", "")})
	writeWorkFile(t, childPath, []string{
		workRecord(t, "agent", start.Add(time.Minute), "child work", ""),
		workRecord(t, "user", start.Add(11*time.Minute), "child reply", ""),
		workRecord(t, "agent", start.Add(21*time.Minute), "child end", ""),
	})
	ch := newFakeCH(t, []string{parentPath, childPath}, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendDB
	probeCompare(t, e, "parent key window includes subagent activity", "--gap", "15m", "--key-gap", "30m", "--all", "--worktime", "--grep", "PARENT-KEY")
	e.backend = backendDB
	// the parent alone is a minute; the child started in its window works for 20
	if _, out, _ := runWorktime(t, e, "--all", "--worktime", "--grep", "PARENT-KEY"); !strings.Contains(out, "total\t30m\n") {
		t.Fatalf("the activity of the keyless child is lost: %q", out)
	}
}

func TestDBWorktimeSkipsRemovedSubagent(t *testing.T) {
	e := fakeHome(t)
	e.now = time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
	parentID := "90000000-0000-4000-8000-000000000105"
	parentPath := filepath.Join(dir, parentID+".jsonl")
	childPath := filepath.Join(strings.TrimSuffix(parentPath, ".jsonl"), "subagents", "agent-a1b2c3d4e5f6.jsonl")
	start := e.now.Add(-time.Hour)
	writeWorkFile(t, parentPath, []string{workRecord(t, "user", start, "parent activity", "")})
	writeWorkFile(t, childPath, []string{workRecord(t, "agent", start.Add(time.Minute), "KEY-REMOVED", "")})
	ch := newFakeCH(t, []string{parentPath, childPath}, nil)
	if err := os.Remove(childPath); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendDB
	code, out, stderr := runTL(t, e, "--all", "--worktime", "--grep", "KEY-REMOVED")
	if code != exitNone || !strings.Contains(out, "no sessions with matching key") || strings.Contains(stderr, "reading files instead") {
		t.Fatalf("removed subagent affected database worktime: code=%d output=%q stderr=%q", code, out, stderr)
	}
	e.backend = backendFiles
	fileCode, fileOut, _ := runTL(t, e, "--all", "--worktime", "--grep", "KEY-REMOVED")
	if fileCode != code || fileOut != out {
		t.Fatalf("removed subagent DB/files differ: db %d %q, files %d %q", code, out, fileCode, fileOut)
	}
}
