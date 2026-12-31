package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

func workRecord(t *testing.T, kind string, at time.Time, text, origin string) string {
	t.Helper()
	record := map[string]any{"type": "user", "timestamp": at.Format(time.RFC3339Nano)}
	if origin != "" {
		record["origin"] = map[string]string{"kind": origin}
	}
	var message map[string]any
	switch kind {
	case "user":
		message = map[string]any{"role": "user", "content": text}
	case "agent":
		record["type"] = "assistant"
		message = map[string]any{"role": "assistant", "id": at.Format(time.RFC3339Nano), "content": []any{map[string]any{"type": "text", "text": text}}}
	case "cmd":
		record["type"] = "assistant"
		message = map[string]any{"role": "assistant", "id": at.Format(time.RFC3339Nano), "content": []any{map[string]any{
			"type": "tool_use", "id": "tool-id", "name": "Task", "input": map[string]string{"command": text},
		}}}
	case "out":
		message = map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tool-id", "content": text}}}
	default:
		t.Fatalf("unknown synthetic role %q", kind)
	}
	record["message"] = message
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func workRows(t *testing.T, start, end time.Time, step time.Duration, build func(time.Time) string) []string {
	t.Helper()
	var rows []string
	for at := start; !at.After(end); at = at.Add(step) {
		rows = append(rows, build(at))
	}
	return rows
}

func workHome(t *testing.T) (env, string) {
	t.Helper()
	e := fakeHome(t)
	e.now = time.Date(2026, 11, 10, 14, 0, 0, 0, time.FixedZone("synthetic", 3600))
	dir := filepath.Join(e.home, ".claude", "projects", "-synthetic-worktime")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return e, dir
}

func writeWorkFile(t *testing.T, path string, rows []string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(rows, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

const workParentID = "90000000-0000-4000-8000-000000000009"

func workParentPath(dir string) string { return filepath.Join(dir, workParentID+".jsonl") }

func workChildPath(dir string) string {
	return filepath.Join(dir, workParentID, "subagents", "agent-a1b2c3d4e5f6.jsonl")
}

// runWorktime runs tl with gaps as wide as the synthetic sessions here need.
func runWorktime(t *testing.T, e env, args ...string) (int, string, string) {
	t.Helper()
	return runFixture(t, e, append([]string{"--gap", "15m", "--key-gap", "30m"}, args...)...)
}

func TestActivitySegmentsSplitAtLongGaps(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.Local)
	got := activitySegments([]time.Time{base, base.Add(40 * time.Minute)}, 15*time.Minute)
	if len(got) != 2 || got[0].end.Sub(got[0].start) != time.Minute || got[1].end.Sub(got[1].start) != time.Minute {
		t.Fatalf("segments = %+v", got)
	}
	if got := jiraDuration(2 * time.Minute); got != "15m" {
		t.Fatalf("rounded duration = %q", got)
	}
}

func TestActivityGapBoundaryAndMinimumDuration(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	joined := activitySegments([]time.Time{base, base.Add(15 * time.Minute)}, 15*time.Minute)
	if len(joined) != 1 || joined[0].end.Sub(joined[0].start) != 15*time.Minute {
		t.Fatalf("events exactly at gap boundary = %+v", joined)
	}
	short := activitySegments([]time.Time{base, base.Add(30 * time.Second)}, 15*time.Minute)
	if len(short) != 1 || short[0].end.Sub(short[0].start) != time.Minute {
		t.Fatalf("sub-minute activity = %+v", short)
	}
	if got := jiraDuration(time.Hour); got != "1h" {
		t.Fatalf("whole-hour Jira duration = %q", got)
	}
}

func TestUnionIntervalsDoesNotAddOverlap(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	got := unionIntervals([]interval{{base, base.Add(time.Hour)}, {base.Add(30 * time.Minute), base.Add(90 * time.Minute)},
		{base.Add(35 * time.Minute), base.Add(45 * time.Minute)}, {base.Add(90 * time.Minute), base.Add(2 * time.Hour)}})
	if len(got) != 1 || got[0].end.Sub(got[0].start) != 2*time.Hour {
		t.Fatalf("union = %+v", got)
	}
}

func TestActivityIsClippedToParentWindow(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	got := clipIntervals([]interval{{base.Add(-time.Hour), base.Add(time.Hour)}},
		interval{base, base.Add(30 * time.Minute)})
	if len(got) != 1 || !got[0].start.Equal(base) || got[0].end.Sub(got[0].start) != 30*time.Minute {
		t.Fatalf("clipped intervals = %+v", got)
	}
	if got := clipIntervals([]interval{{base.Add(-time.Hour), base}},
		interval{base.Add(time.Minute), base.Add(30 * time.Minute)}); len(got) != 0 {
		t.Fatalf("disjoint interval was retained: %+v", got)
	}
}

func TestWorktimeUnionsMatchingSessionsAndIgnoresOthers(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	dir := filepath.Join(e.home, ".claude", "projects", "-synthetic-work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(id string, rows []string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(strings.Join(rows, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	row := func(at time.Time, key string) string {
		return `{"type":"user","origin":{"kind":"human"},"timestamp":"` + at.Format(time.RFC3339) + `","message":{"role":"user","content":"` + key + `"}}`
	}
	base := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
	var a, b, other []string
	for minute := 0; minute <= 60; minute += 10 {
		key := "ongoing work"
		if minute%30 == 0 {
			key += " KEY-123"
		}
		a = append(a, row(base.Add(time.Duration(minute)*time.Minute), key))
	}
	for minute := 30; minute <= 90; minute += 10 {
		key := "parallel work"
		if minute%30 == 0 {
			key += " KEY-123"
		}
		b = append(b, row(base.Add(time.Duration(minute)*time.Minute), key))
	}
	other = append(other, row(base.Add(22*time.Hour), "unrelated session activity"), row(base.Add(27*time.Hour), "more unrelated activity"))
	write("10000000-0000-4000-8000-000000000001", a)
	write("20000000-0000-4000-8000-000000000002", b)
	write("30000000-0000-4000-8000-000000000003", other)
	code, out, errOut := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123", "--since", "2026-10-25T09:00:00Z")
	if code != 0 || errOut != "" || !strings.Contains(out, "total\t1h 30m") {
		t.Fatalf("code %d, stderr %q, output:\n%s", code, errOut, out)
	}
}

func TestWorktimeNoMatchingSessionReturnsOne(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	code, out, _ := runWorktime(t, e, "--all", "--worktime", "--grep", "absent-key")
	if code != exitNone || !strings.Contains(out, "no sessions with matching key") {
		t.Fatalf("code %d, output %q", code, out)
	}
}

func TestWorktimeReportsEachLocalDayAcrossMidnight(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("synthetic", 2*60*60)
	t.Cleanup(func() { time.Local = old })
	e := fakeHome(t)
	dir := filepath.Join(e.home, ".claude", "projects", "-synthetic-midnight")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	row := func(at time.Time, text string) string {
		return `{"type":"user","origin":{"kind":"human"},"timestamp":"` + at.Format(time.RFC3339) + `","message":{"role":"user","content":"` + text + `"}}`
	}
	start := time.Date(2026, 10, 5, 23, 55, 0, 0, time.Local)
	content := row(start, "KEY-123 start") + "\n" + row(start.Add(10*time.Minute), "KEY-123 activity") + "\n"
	path := filepath.Join(dir, "40000000-0000-4000-8000-000000000004.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123", "--since", "2026-10-05T00:00:00+02:00", "--until", "2026-10-07T00:00:00+02:00")
	if code != 0 || !strings.Contains(out, "2026-10-05\t15m") || !strings.Contains(out, "2026-10-06\t15m") {
		t.Fatalf("code %d, output:\n%s", code, out)
	}
}

func TestWorktimeHelpMentionsCommandArguments(t *testing.T) {
	t.Parallel()
	if !strings.Contains(usage, "Key mentions in command arguments and probes count as events.") {
		t.Fatal("worktime help does not explain key mentions in command arguments and probes")
	}
}

func TestWorktimeCollidingCodexIDsStayDistinct(t *testing.T) {
	t.Parallel()
	e, _ := workHome(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	workerDir := filepath.Join(e.home, ".local", "state", "worker", "w1", "codex", "sessions", "2026", "11", "10")
	keyed := codexLaunchFixture(t, start, start.Add(25*time.Minute), "KEY-123")
	keyless := codexLaunchFixture(t, start.Add(time.Minute), start.Add(25*time.Minute), "")
	for i, fixture := range []source{keyed, keyless} {
		name := "000000000001"
		if i == 1 {
			name = "000000000002"
		}
		path := filepath.Join(workerDir, "rollout-"+start.Add(time.Duration(i)*time.Minute).Format("2006-01-02T15-04-05")+"-00000000-0000-7000-8000-"+name+".jsonl")
		data, err := os.ReadFile(fixture.Path)
		if err != nil {
			t.Fatal(err)
		}
		writeWorkFile(t, path, strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"))
	}
	code, out, stderr := runWorktime(t, e, "--all", "--codex", "--worktime", "--grep", "KEY-123", "--since", "2026-11-10T00:00:00+01:00")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t30m\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeRegexMatchesDecodedText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, content, pattern string }{
		{"newline", "first line\nKEY-123", "KEY-123"},
		{"tabbed", "item:\tKEY-123", "KEY-123"},
		{"end anchor", "KEY-123", "KEY-123$"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, dir := workHome(t)
			start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
			rows := []string{workRecord(t, "user", start, tc.content, "human"), workRecord(t, "agent", start.Add(10*time.Minute), "work", "")}
			writeWorkFile(t, workParentPath(dir), rows)
			code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", tc.pattern)
			if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t15m\n") {
				t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
			}
		})
	}
}

func TestWorktimeCodexTokenCountSyntheticTextPassesRawPrefilter(t *testing.T) {
	t.Parallel()
	e, _ := workHome(t)
	at := time.Date(2026, 11, 10, 11, 1, 49, 0, time.FixedZone("CET", 3600))
	path := filepath.Join(e.home, ".local", "state", "worker", "synthetic", "codex", "sessions", "2026", "11", "10",
		"rollout-2026-11-10T11-00-00-00000000-0000-4000-8000-000000000001.jsonl")
	rawTokenCount := `{"timestamp":"` + at.Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"primary":{"used_percent":100.0,"window_minutes":10080}}}}`
	rows := []string{
		`{"timestamp":"2026-11-10T10:00:00Z","type":"session_meta","payload":{"id":"synthetic"}}`,
		rawTokenCount,
	}
	writeWorkFile(t, path, rows)

	code, out, stderr := runWorktime(t, e, "--all", "--codex", "--worktime", "--grep", "100%", "--since", "2026-11-10T00:00:00+01:00")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t15m\n") || !strings.Contains(out, "total\t15m\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeSkipsMalformedTranscriptLines(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"partial last line", "string content"} {
		t.Run(name, func(t *testing.T) {
			e, dir := workHome(t)
			start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
			rows := []string{workRecord(t, "user", start, "KEY-123", "human"), workRecord(t, "agent", start.Add(10*time.Minute), "work", "")}
			if name == "partial last line" {
				rows = append(rows, `{"type":"assistant","timestamp":"2026-11-10T09:15:00Z","message":{"role":"assistant"`)
			} else {
				rows = append(rows, `{"type":"assistant","timestamp":"2026-11-10T09:12:00Z","message":{"role":"assistant","content":"plain string"}}`)
			}
			writeWorkFile(t, workParentPath(dir), rows)
			code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
			if code != 0 || !strings.Contains(out, "2026-11-10\t15m\n") || strings.Contains(out, "warning:") {
				t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
			}
			if stderr != "" {
				t.Fatalf("unexpected worktime diagnostic: %q", stderr)
			}
		})
	}
}

func TestWorktimeParentChildIsClippedToSinceUntil(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	parent := []string{workRecord(t, "user", start, "KEY-123", "human"), workRecord(t, "cmd", start.Add(5*time.Minute), "Task", "")}
	writeWorkFile(t, workParentPath(dir), parent)
	child := workRows(t, start.Add(4*time.Minute), start.Add(40*time.Minute), 5*time.Minute,
		func(at time.Time) string { return workRecord(t, "agent", at, "child", "") })
	writeWorkFile(t, workChildPath(dir), child)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123", "--since", "2026-11-10T10:10:00+01:00", "--until", "2026-11-10T10:20:00+01:00")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t15m\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeChildBeforeParentChunkIsExcluded(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	parent := []string{workRecord(t, "user", start.Add(10*time.Minute), "KEY-123", "human"), workRecord(t, "agent", start.Add(15*time.Minute), "parent", "")}
	writeWorkFile(t, workParentPath(dir), parent)
	child := workRows(t, start, start.Add(20*time.Minute), 5*time.Minute,
		func(at time.Time) string { return workRecord(t, "agent", at, "child", "") })
	writeWorkFile(t, workChildPath(dir), child)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t15m\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestChildStartBeforeParentWindowIsNotCounted(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 10, 10, 0, 0, 0, time.Local)
	windows := []interval{{start: base, end: base.Add(time.Minute)}}
	if childStartsInParentWindow(windows, base.Add(-time.Second)) {
		t.Fatal("child started before the parent window was counted")
	}
	if !childStartsInParentWindow(windows, base.Add(2*time.Minute)) || childStartsInParentWindow(windows, base.Add(2*time.Minute+time.Second)) {
		t.Fatal("child start tolerance is not one minute after the window end")
	}
}

func TestParentTranscriptPathUsesProjectDirectoryForShortID(t *testing.T) {
	t.Parallel()
	parentID := "10000000-0000-4000-8000-000000000001"
	parentPath := filepath.Join(t.TempDir(), "project", parentID+".jsonl")
	childPath := filepath.Join(strings.TrimSuffix(parentPath, ".jsonl"), "subagents", "agent-a1b2c3d4e5f6.jsonl")
	child := source{Path: childPath, ParentID: "10000000"}
	got := parentTranscriptPath(child)
	if got != parentPath {
		t.Fatalf("parent path = %q, want same-project path %q", got, parentPath)
	}
}

func TestWorktimeUsesDefaultSevenDayWindow(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	old := time.Date(2026, 11, 2, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	writeWorkFile(t, workParentPath(dir), []string{workRecord(t, "user", old, "KEY-123", "human"), workRecord(t, "agent", old.Add(10*time.Minute), "work", "")})
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
	if code != exitNone || stderr != "" || !strings.Contains(out, "no activity in the selected time window") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeActivityRolesIncludeToolCallsAndCodexResultRoles(t *testing.T) {
	t.Parallel()
	for _, role := range []transcript.Role{transcript.Note, transcript.Out} {
		if !worktimeActivityRoles[role] {
			t.Errorf("isActivityEvent(%q) = false", role)
		}
	}
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	writeWorkFile(t, workParentPath(dir), []string{workRecord(t, "user", start, "KEY-123", "human"), workRecord(t, "cmd", start.Add(10*time.Minute), "echo work", "")})
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t15m\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeMissingParentIDDoesNotUseAdjacentTranscript(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.Local)
	parentID := "10000000-0000-4000-8000-000000000001"
	parentPath := filepath.Join(t.TempDir(), parentID+".jsonl")
	writeWorkFile(t, parentPath, []string{workRecord(t, "user", start, "KEY-123", "human")})
	childPath := filepath.Join(strings.TrimSuffix(parentPath, ".jsonl"), "subagents", "agent-a1b2c3d4e5f6.jsonl")
	writeWorkFile(t, childPath, []string{workRecord(t, "agent", start.Add(time.Minute), "KEY-123 child", "")})
	child := source{Path: childPath, ID: "a1b2c3d4", ParentID: "ffffffff"}
	if got := parentTranscriptPath(child); got != "" {
		t.Fatalf("parent path for unrelated id = %q", got)
	}
}

func TestWorktimeKeyInCommandArgumentsCountsAsMention(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	rows := []string{workRecord(t, "cmd", start, "tl --worktime --grep KEY-123", ""), workRecord(t, "agent", start.Add(10*time.Minute), "work", "")}
	writeWorkFile(t, workParentPath(dir), rows)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t15m\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

// A session that waits for the machine, five minutes a call, works only between the waits.
func TestWorktimeWaitsAreNotWork(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	rows := []string{workRecord(t, "agent", start, "KEY-123 sent to the queue", "")}
	for minute := 0; minute < 120; minute += 6 {
		at := start.Add(time.Duration(minute) * time.Minute)
		rows = append(rows, workRecord(t, "cmd", at, "wfor KEY-123", ""),
			workRecord(t, "out", at.Add(5*time.Minute), "not yet", ""),
			workRecord(t, "agent", at.Add(5*time.Minute+30*time.Second), "still waits", ""))
	}
	writeWorkFile(t, workParentPath(dir), rows)
	code, out, stderr := runFixture(t, e, "--all", "--worktime", "--grep", "KEY-123")
	if code != 0 || stderr != "" || out != "2026-11-10\t30m\ntotal\t30m\n" {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeKeyWindowStartsAtFirstMention(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 9, 0, 0, 0, time.FixedZone("synthetic", 3600))
	rows := workRows(t, start, start.Add(5*time.Hour), 5*time.Minute, func(at time.Time) string {
		if at.Equal(start.Add(time.Hour)) {
			return workRecord(t, "user", at, "KEY-123", "human")
		}
		return workRecord(t, "agent", at, "other task", "")
	})
	writeWorkFile(t, workParentPath(dir), rows)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", `\bKEY-123\b`)
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t30m\n") {
		t.Fatalf("code %d, stderr %q, output:\n%s", code, stderr, out)
	}
}

func TestWorktimeKeyRoles(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	t.Run("peer", func(t *testing.T) {
		e, dir := workHome(t)
		rows := []string{workRecord(t, "user", start, "KEY-123", "peer")}
		rows = append(rows, workRows(t, start.Add(5*time.Minute), start.Add(30*time.Minute), 5*time.Minute,
			func(at time.Time) string { return workRecord(t, "agent", at, "work", "") })...)
		writeWorkFile(t, workParentPath(dir), rows)
		code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
		if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t30m\n") {
			t.Fatalf("code %d, out %q, err %q", code, out, stderr)
		}
	})
	t.Run("prompt in subagent brief", func(t *testing.T) {
		e, dir := workHome(t)
		parent := workRows(t, start, start.Add(time.Hour), 5*time.Minute,
			func(at time.Time) string { return workRecord(t, "agent", at, "parent", "") })
		writeWorkFile(t, workParentPath(dir), parent)
		rows := []string{workRecord(t, "user", start.Add(10*time.Minute), "KEY-123 brief", "")}
		rows = append(rows, workRows(t, start.Add(15*time.Minute), start.Add(40*time.Minute), 5*time.Minute,
			func(at time.Time) string { return workRecord(t, "agent", at, "child work", "") })...)
		writeWorkFile(t, workChildPath(dir), rows)
		code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
		if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t30m\n") {
			t.Fatalf("code %d, out %q, err %q", code, out, stderr)
		}
	})
	t.Run("tool output is not a match", func(t *testing.T) {
		e, dir := workHome(t)
		rows := workRows(t, start.Add(-2*time.Hour), start.Add(2*time.Hour), 5*time.Minute,
			func(at time.Time) string { return workRecord(t, "agent", at, "unrelated", "") })
		rows = append(rows, workRecord(t, "cmd", start.Add(2*time.Hour+time.Minute), "ls files", ""),
			workRecord(t, "out", start.Add(2*time.Hour+2*time.Minute), "KEY-123.txt", ""))
		writeWorkFile(t, workParentPath(dir), rows)
		code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
		if code != exitNone || !strings.Contains(out, "no sessions with matching key") || stderr != "" {
			t.Fatalf("code %d, out %q, err %q", code, out, stderr)
		}
	})
}

func TestWorktimeParentWaitsForChild(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	parent := []string{workRecord(t, "user", start, "KEY-123", "human"),
		workRecord(t, "cmd", start.Add(time.Minute), "Task", ""),
		workRecord(t, "out", start.Add(41*time.Minute), "done", ""),
		workRecord(t, "agent", start.Add(42*time.Minute), "finished", "")}
	writeWorkFile(t, workParentPath(dir), parent)
	child := workRows(t, start.Add(time.Minute+58*time.Millisecond), start.Add(55*time.Minute), 5*time.Minute,
		func(at time.Time) string { return workRecord(t, "agent", at, "child work", "") })
	writeWorkFile(t, workChildPath(dir), child)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t1h\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeKeyGapDoesNotCarryActivityFromPreviousDay(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	prev := time.Date(2026, 11, 9, 22, 0, 0, 0, time.FixedZone("synthetic", 3600))
	today := time.Date(2026, 11, 10, 9, 0, 0, 0, time.FixedZone("synthetic", 3600))
	rows := []string{workRecord(t, "user", prev, "KEY-123", "human")}
	rows = append(rows, workRows(t, today, today.Add(2*time.Hour), 5*time.Minute,
		func(at time.Time) string { return workRecord(t, "agent", at, "continuing", "") })...)
	writeWorkFile(t, workParentPath(dir), rows)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", `\bKEY-123\b`, "--since", "2026-11-10T10:00:00+01:00")
	if code != exitNone || stderr != "" || !strings.Contains(out, "no activity in the selected time window") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeFindsKeyBeforeSinceAndClipsItsChunk(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 9, 40, 0, 0, time.FixedZone("synthetic", 3600))
	rows := workRows(t, start, start.Add(40*time.Minute), 5*time.Minute, func(at time.Time) string {
		if at.Equal(start) {
			return workRecord(t, "user", at, "KEY-123", "human")
		}
		return workRecord(t, "agent", at, "work", "")
	})
	writeWorkFile(t, workParentPath(dir), rows)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123", "--since", "2026-11-10T10:00:00+01:00")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t15m\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeClipsActivityAtUntil(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 9, 0, 0, 0, time.FixedZone("synthetic", 3600))
	rows := workRows(t, start, start.Add(2*time.Hour), 5*time.Minute, func(at time.Time) string {
		if at.Equal(start) {
			return workRecord(t, "user", at, "KEY-123", "human")
		}
		return workRecord(t, "agent", at, "work", "")
	})
	writeWorkFile(t, workParentPath(dir), rows)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123", "--until", "2026-11-10T10:00:00+01:00")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t30m\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeDayRowsAreRoundedAndSummed(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 9, 0, 0, 0, time.Local)
	rows := []string{workRecord(t, "user", start, "KEY-123", "human"),
		workRecord(t, "user", start.Add(2*time.Hour), "KEY-123", "human"),
		workRecord(t, "user", start.Add(4*time.Hour), "KEY-123", "human"),
		workRecord(t, "user", start.Add(14*time.Hour+55*time.Minute), "KEY-123", "human"),
		workRecord(t, "user", start.Add(15*time.Hour+5*time.Minute), "KEY-123", "human")}
	writeWorkFile(t, workParentPath(dir), rows)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
	want := "2026-11-10\t15m\n2026-11-11\t15m\ntotal\t30m\n"
	if code != 0 || stderr != "" || out != want {
		t.Fatalf("code %d, output %q, stderr %q; want %q", code, out, stderr, want)
	}
}

func TestWorktimeMissingParentWarnsAndKeepsChild(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	rows := workRows(t, start, start.Add(30*time.Minute), 5*time.Minute,
		func(at time.Time) string { return workRecord(t, "agent", at, "KEY-123 child", "") })
	writeWorkFile(t, workChildPath(dir), rows)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
	if code != 0 || !strings.Contains(out, "2026-11-10\t30m\n") || !strings.Contains(stderr, "warning: parent transcript") || strings.Contains(out, "warning:") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeRejectsOtherOutputFlagsAndUnboundGap(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, args := range [][]string{
		{"--worktime", "--grep", "KEY-123"},
		{"--all", "--worktime"},
		{"--all", "--gap", "15m"},
		{"--all", "--key-gap", "30m"},
		{"--all", "--worktime", "--grep", "KEY-123", "--gap", "bad"},
		{"--all", "--worktime", "--grep", "KEY-123", "--gap", "0s"},
		{"--all", "--worktime", "--grep", "KEY-123", "--raw", "x"},
		{"--all", "--worktime", "--grep", "KEY-123", "--max", "1"},
		{"--all", "--worktime", "--grep", "KEY-123", "--width", "1"},
		{"--all", "--worktime", "--grep", "KEY-123", "--role", "all"},
		{"--all", "--worktime", "--grep", "KEY-123", "-C", "2"},
		{"--all", "--worktime", "--grep", "KEY-123", "--usage"},
		{"--all", "--worktime", "--grep", "KEY-123", "--wait", "x"},
	} {
		if _, err := parseArgs(args, now); err == nil {
			t.Errorf("parseArgs(%q) accepted", args)
		}
	}
	if opts, err := parseArgs([]string{"--all", "--worktime", "--grep", "-C"}, now); err != nil || opts.context != 0 {
		t.Fatalf("grep value that resembles a flag: opts=%+v, err=%v", opts, err)
	}
	if _, err := parseArgs([]string{"--all", "--key-gap", "30m"}, now); err == nil || !strings.Contains(err.Error(), "works with --worktime") {
		t.Fatalf("--key-gap without --worktime error = %v", err)
	}
	defaults, err := parseArgs([]string{"--all", "--worktime", "--grep", "KEY-123"}, now)
	if err != nil || defaults.gap != 3*time.Minute || defaults.keyGap != 15*time.Minute {
		t.Fatalf("default --gap = %s, --key-gap = %s, err %v; want 3m, 15m", defaults.gap, defaults.keyGap, err)
	}
	if _, err := parseArgs([]string{"--all", "--worktime", "--grep", "KEY-123", "--key-gap", "30m"}, now); err != nil {
		t.Fatalf("--key-gap with --worktime rejected: %v", err)
	}
	if _, err := parseArgs([]string{"--all", "--worktime", "--grep", "KEY-123", "--key-gap", "bad"}, now); err == nil {
		t.Fatal("invalid --key-gap accepted")
	}
	if _, err := parseArgs([]string{"--all", "--worktime", "--grep", "KEY-123", "--key-gap", "0s"}, now); err == nil {
		t.Fatal("zero --key-gap accepted")
	}
	if _, err := parseArgs([]string{"--all", "--worktime", "--grep", "KEY-123", "--gap", "15m"}, now); err != nil {
		t.Fatalf("explicit default gap rejected with --worktime: %v", err)
	}
}

func TestWorktimeComboErrorsAreSpecific(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		opts options
		want string
	}{
		{options{worktime: true, all: true, grep: "KEY-123", usage: true}, "--worktime and --usage"},
		{options{worktime: true, all: true, grep: "KEY-123", waitProg: "cmd"}, "--worktime and --wait"},
	} {
		err := checkWorktimeCombos(tc.opts)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("checkWorktimeCombos(%+v) = %v, want error containing %q", tc.opts, err, tc.want)
		}
	}
}

func TestWorktimeGapParsingReportsInvalidDuration(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"--gap", "--key-gap"} {
		var opts options
		err := setFlag(&opts, flag, "invalid", time.Now())
		if err == nil || !strings.Contains(err.Error(), flag+":") || !strings.Contains(err.Error(), "invalid duration") {
			t.Errorf("setFlag invalid %s = %v, want a duration parse error", flag, err)
		}
	}
}

func TestKeyWindowsGiveSingleMatchMinimumMinute(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.Local)
	got := keyWindows(sourceActivity{keyTimes: []time.Time{base}, events: []time.Time{base}}, 30*time.Minute)
	if len(got) != 1 || !got[0].end.Equal(base.Add(time.Minute)) {
		t.Fatalf("single-match key window = %+v, want one minute", got)
	}
}

func TestKeyWindowsIncludeActivityAtExactKeyGapBoundary(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.Local)
	activity := sourceActivity{keyTimes: []time.Time{base}, events: []time.Time{base, base.Add(30 * time.Minute), base.Add(30*time.Minute + time.Second)}}
	got := keyWindows(activity, 30*time.Minute)
	if len(got) != 1 || !got[0].start.Equal(base) || !got[0].end.Equal(base.Add(30*time.Minute)) {
		t.Fatalf("key windows = %+v, want inclusive 30m edge", got)
	}
}

func TestKeyMatchesAtExactKeyGapStayInOneChunk(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.Local)
	activity := sourceActivity{keyTimes: []time.Time{base, base.Add(30 * time.Minute)},
		events: []time.Time{base, base.Add(30 * time.Minute), base.Add(time.Hour)}}
	got := keyWindows(activity, 30*time.Minute)
	if len(got) != 1 || !got[0].end.Equal(base.Add(time.Hour)) {
		t.Fatalf("key windows = %+v, want one chunk including exact key-gap edge", got)
	}
}

func TestWorktimeKeyGapSplitsContinuousSession(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.Local)
	rows := workRows(t, start, start.Add(8*time.Hour+30*time.Minute), 5*time.Minute, func(at time.Time) string {
		if at.Equal(start) || at.Equal(start.Add(8*time.Hour)) {
			return workRecord(t, "user", at, "KEY-123", "human")
		}
		return workRecord(t, "agent", at, "other ticket", "")
	})
	writeWorkFile(t, workParentPath(dir), rows)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t1h\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeChildCountsOnlyWhenStartedInsideKeyChunk(t *testing.T) {
	t.Parallel()
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
	parent := workRows(t, start, start.Add(30*time.Minute), 5*time.Minute, func(at time.Time) string {
		if at.Equal(start) {
			return workRecord(t, "user", at, "KEY-123", "human")
		}
		return workRecord(t, "agent", at, "work", "")
	})
	writeWorkFile(t, workParentPath(dir), parent)
	inside := workRows(t, start.Add(20*time.Minute), start.Add(80*time.Minute), 5*time.Minute,
		func(at time.Time) string { return workRecord(t, "agent", at, "inside work", "") })
	outside := workRows(t, start.Add(time.Hour), start.Add(2*time.Hour), 5*time.Minute,
		func(at time.Time) string { return workRecord(t, "agent", at, "outside work", "") })
	writeWorkFile(t, workChildPath(dir), inside)
	writeWorkFile(t, filepath.Join(dir, workParentID, "subagents", "agent-b2c3d4e5f6a7b8c.jsonl"), outside)
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
	if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t1h 30m\n") {
		t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
	}
}

func TestWorktimeCodexRolloutRequiresOwnKey(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.Local)
	parentPath := filepath.Join(t.TempDir(), "parent.jsonl")
	writeWorkFile(t, parentPath, workRows(t, start, start.Add(30*time.Minute), 5*time.Minute, func(at time.Time) string {
		if at.Equal(start) {
			return workRecord(t, "user", at, "KEY-123", "human")
		}
		return workRecord(t, "agent", at, "parent work", "")
	}))
	keyless := codexLaunchFixture(t, start.Add(20*time.Minute), start.Add(80*time.Minute), "")
	keyed := codexLaunchFixture(t, start.Add(2*time.Hour), start.Add(3*time.Hour), "brief KEY-123")
	e, _ := workHome(t)
	probeServe(t, &e, []string{parentPath, keyless.Path, keyed.Path}, nil)
	code, out, errs := runTL(t, e, "--all", "--codex-ext", "--worktime", "--grep", "KEY-123", "--gap", "15m", "--key-gap", "30m")
	if code != 0 || !strings.Contains(out, "total\t1h\n") {
		t.Fatalf("parent and keyed rollout: exit=%d stdout=%q stderr=%q", code, out, errs)
	}
}

func codexLaunchFixture(t *testing.T, launch, end time.Time, prompt string) source {
	t.Helper()
	stamp := launch.In(time.Local).Format("2006-01-02T15-04-05")
	path := filepath.Join(t.TempDir(), "rollout-"+stamp+"-00000000-0000-4000-8000-000000000001.jsonl")
	rows := []string{`{"timestamp":"` + launch.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"synthetic"}}`}
	if prompt != "" {
		rows = append(rows, `{"timestamp":"`+launch.Format(time.RFC3339Nano)+`","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"`+prompt+`"}]}}`)
	}
	for at := launch.Add(5 * time.Minute); !at.After(end); at = at.Add(5 * time.Minute) {
		rows = append(rows, `{"timestamp":"`+at.Format(time.RFC3339Nano)+`","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"worker work"}]}}`)
	}
	if err := os.WriteFile(path, []byte(strings.Join(rows, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return source{Path: path, ID: "codex" + launch.Format("150405")}
}

func TestWorktimeBareKeyUsesWordBoundaries(t *testing.T) {
	t.Parallel()
	t.Run("longer key does not match", func(t *testing.T) {
		e, dir := workHome(t)
		start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
		rows := []string{workRecord(t, "user", start, "KEY-123", "human"), workRecord(t, "agent", start.Add(20*time.Minute), "work", "")}
		writeWorkFile(t, workParentPath(dir), rows)
		code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-12")
		if code != exitNone || stderr != "" || !strings.Contains(out, "no sessions with matching key") {
			t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
		}
		code, out, stderr = runFixture(t, e, "--all", "--grep", "KEY-12")
		if code != 0 || stderr != "" || !strings.Contains(out, "KEY-123") {
			t.Fatalf("plain grep changed: code %d, output %q, stderr %q", code, out, stderr)
		}
	})
	t.Run("parenthesized literal matches", func(t *testing.T) {
		e, dir := workHome(t)
		start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.FixedZone("synthetic", 3600))
		rows := []string{workRecord(t, "user", start, "please work on (KEY-12)", "human"), workRecord(t, "agent", start.Add(20*time.Minute), "work", "")}
		writeWorkFile(t, workParentPath(dir), rows)
		code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-12")
		if code != 0 || stderr != "" || !strings.Contains(out, "2026-11-10\t15m\n") {
			t.Fatalf("code %d, output %q, stderr %q", code, out, stderr)
		}
	})
}

func TestWorktimeBareKeyMatchesWholeWordInAnyScript(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile("(?i)" + worktimePattern("ключ-7"))
	for text, want := range map[string]bool{"сделал ключ-7 сегодня": true, "(КЛЮЧ-7)": true, "ключ-7": true, "ключ-70": false, "суперключ-7": false, "KEY ключ-7_x": false} {
		if got := re.MatchString(text); got != want {
			t.Errorf("match %q = %v; want %v", text, got, want)
		}
	}
}

func TestWorkweekTotalIsWallTimeOfPeriodInEightByFiveHours(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 11, 10, 22, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		name  string
		spans []interval
		want  string
	}{
		// 7h wall / 4.2 = 1h40m, rounded up to 1h45m.
		{"one span", []interval{{day, day.Add(7 * time.Hour)}}, "total\t1h 45m\n"},
		// 4h12m wall across midnight and two spans / 4.2 = exactly 1h: the period is summed, not the days.
		{"two spans", []interval{{day, day.Add(2 * time.Hour)}, {day.Add(3 * time.Hour), day.Add(5*time.Hour + 12*time.Minute)}}, "total\t1h\n"},
		// overlap is counted once: 0..2h and 1h..4h12m make 4h12m.
		{"overlap", []interval{{day, day.Add(2 * time.Hour)}, {day.Add(time.Hour), day.Add(4*time.Hour + 12*time.Minute)}}, "total\t1h\n"},
		{"one minute", []interval{{day, day.Add(time.Minute)}}, "total\t15m\n"},
		// 63m of wall time is exactly one 15m step; a nanosecond more starts the next one.
		{"one step", []interval{{day, day.Add(63 * time.Minute)}}, "total\t15m\n"},
		{"one step and a nanosecond", []interval{{day, day.Add(63*time.Minute + 1)}}, "total\t30m\n"},
		// eight years of activity: no overflow.
		{"eight years", []interval{{day, day.Add(8 * 365 * 24 * time.Hour)}}, "total\t16685h 45m\n"},
	} {
		var out strings.Builder
		if code := writeWorktimeOutput(tc.spans, true, true, &out); code != 0 || out.String() != tc.want {
			t.Errorf("%s: code %d, output %q; want %q", tc.name, code, out.String(), tc.want)
		}
	}
}

func TestWorkweekFlagGoesThroughCommandLine(t *testing.T) {
	t.Parallel()
	now := time.Now()
	if _, err := parseArgs([]string{"--all", "--workweek"}, now); err == nil || !strings.Contains(err.Error(), "works with --worktime") {
		t.Fatalf("--workweek without --worktime error = %v", err)
	}
	e, dir := workHome(t)
	start := time.Date(2026, 11, 10, 9, 0, 0, 0, time.FixedZone("synthetic", 3600))
	rows := []string{workRecord(t, "user", start, "KEY-123", "human"),
		workRecord(t, "user", start.Add(14*time.Minute), "KEY-123", "human")}
	writeWorkFile(t, workParentPath(dir), rows)
	code, days, stderr := runWorktime(t, e, "--all", "--worktime", "--grep", "KEY-123")
	if code != 0 || stderr != "" || !strings.Contains(days, "total\t") {
		t.Fatalf("day rows: code %d, output %q, stderr %q", code, days, stderr)
	}
	code, out, stderr := runWorktime(t, e, "--all", "--worktime", "--workweek", "--grep", "KEY-123")
	if code != 0 || stderr != "" || out != "total\t15m\n" {
		t.Fatalf("workweek: code %d, output %q, stderr %q; want one total line of 15m", code, out, stderr)
	}
}

func TestWorkweekHelpDescribesConversion(t *testing.T) {
	t.Parallel()
	if !strings.Contains(usage, "--workweek") || !strings.Contains(usage, "40/168") {
		t.Fatal("tl -h does not describe --workweek and its 40/168 conversion")
	}
}
