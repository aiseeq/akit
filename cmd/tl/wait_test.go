package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/waitrec"
)

func writeWaitTranscript(t *testing.T, e env, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func claudeWaitRows(specs []struct {
	command string
	delay   int
	bg      bool
	output  bool
}) string {
	var rows []string
	base := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
	sec := 0
	for i, s := range specs {
		id := fmt.Sprintf("call%d", i)
		input := fmt.Sprintf(`{"command":%q,"run_in_background":%t}`, s.command, s.bg)
		rows = append(rows, fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"Bash","input":%s}]}}`, base.Add(time.Duration(sec)*time.Second).Format(time.RFC3339), id, input))
		sec += s.delay
		if s.output {
			result := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"ok"}]}}`, base.Add(time.Duration(sec)*time.Second).Format(time.RFC3339), id)
			rows = append(rows, result)
		}
	}
	return strings.Join(rows, "\n") + "\n"
}

func TestWaitClaudePercentilesAndFiltering(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	specs := make([]struct {
		command string
		delay   int
		bg      bool
		output  bool
	}, 0, 25)
	for i := 1; i <= 20; i++ {
		specs = append(specs, struct {
			command string
			delay   int
			bg      bool
			output  bool
		}{command: "tk done task | head", delay: i, output: true})
	}
	specs = append(specs,
		struct {
			command string
			delay   int
			bg      bool
			output  bool
		}{command: "tk done task && other", delay: 1, output: true},
		struct {
			command string
			delay   int
			bg      bool
			output  bool
		}{command: "tk done task", delay: 1, bg: true, output: true},
		struct {
			command string
			delay   int
			bg      bool
			output  bool
		}{command: "tk done task", delay: 1, output: false},
	)
	path := writeWaitTranscript(t, e, "wait-claude.jsonl", claudeWaitRows(specs))
	code, out, errOut := runTL(t, e, "--wait", "tk done", "--q", "50", path)
	if code != 0 || out != "10000\n" || !strings.Contains(errOut, "20 wait event(s)") {
		t.Errorf("q50 code=%d out=%q stderr=%q", code, out, errOut)
	}
	code, out, errOut = runTL(t, e, "--wait=tk done", "--q=95", path)
	if code != 0 || out != "19000\n" {
		t.Errorf("q95 code=%d out=%q stderr=%q", code, out, errOut)
	}
	code, out, errOut = runTL(t, e, "--wait", "tk note", "--q", "95", path)
	if code != 3 || out != "" || !strings.Contains(errOut, "0 wait event") {
		t.Errorf("SUB code=%d out=%q stderr=%q", code, out, errOut)
	}
}

func TestWaitLegacyCanSelectWrapperProgram(t *testing.T) {
	if !matchedWaitCommand("head -n 1", "head", "") {
		t.Fatal("--wait wrapper program matching changed")
	}
}

func TestWaitCallsInLoopsAreNotCounted(t *testing.T) {
	command := "for r in a b c; do glint rules; done"
	calls, invalid := parseWaitCalls(command)
	if matchedWaitCallData(calls, invalid, "glint", "rules") {
		t.Fatal("--wait counted glint rules in a loop")
	}
	if program, sub, ok := waitCallDataIdentity(calls, invalid, "", ""); ok && program == "glint" && sub == "rules" {
		t.Fatal("--wait-all counted glint rules in a loop")
	}
	for _, command := range []string{"glint rules | grep x", `echo "$(glint rules)"`} {
		calls, invalid := parseWaitCalls(command)
		if !matchedWaitCallData(calls, invalid, "glint", "rules") {
			t.Errorf("--wait did not count %q", command)
		}
		if program, sub, ok := waitCallDataIdentity(calls, invalid, "", ""); !ok || program != "glint" || sub != "rules" {
			t.Errorf("--wait-all identity(%q) = %q %q %v", command, program, sub, ok)
		}
	}
	calls, invalid = parseWaitCalls("glint rules; for f in a b; do echo $f; done")
	if !matchedWaitCallData(calls, invalid, "glint", "rules") {
		t.Fatal("--wait discarded glint rules before a loop")
	}
	if program, sub, ok := waitCallDataIdentity(calls, invalid, "", ""); !ok || program != "glint" || sub != "rules" {
		t.Fatalf("--wait-all identity before a loop = %q %q %v", program, sub, ok)
	}
	calls, invalid = parseWaitCalls("glint rules; for x in a b; do glint other; done")
	if !matchedWaitCallData(calls, invalid, "glint", "rules") {
		t.Fatal("--wait discarded glint rules because a different glint command is in a loop")
	}
	if program, sub, ok := waitCallDataIdentity(calls, invalid, "", ""); !ok || program != "glint" || sub != "rules" {
		t.Fatalf("--wait-all identity with a different loop command = %q %q %v", program, sub, ok)
	}
	calls, invalid = parseWaitCalls("glint rules; for x in a b; do glint rules; done")
	if matchedWaitCallData(calls, invalid, "glint", "rules") {
		t.Fatal("--wait counted glint rules both inside and outside a loop")
	}
	if program, sub, ok := waitCallDataIdentity(calls, invalid, "", ""); ok {
		t.Fatalf("--wait-all counted mixed loop/non-loop glint rules as %q %q", program, sub)
	}

	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	specs := []struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{
		{command: "for r in a b c; do glint rules; done", delay: 1, output: true},
		{command: "glint rules; for f in a b; do echo $f; done", delay: 1, output: true},
		{command: "glint rules; for x in a b; do glint other; done", delay: 1, output: true},
		{command: "glint rules; for x in a b; do glint rules; done", delay: 1, output: true},
	}
	for range 10 {
		specs = append(specs,
			struct {
				command string
				delay   int
				bg      bool
				output  bool
			}{command: "glint rules | grep x", delay: 1, output: true},
			struct {
				command string
				delay   int
				bg      bool
				output  bool
			}{command: `echo "$(glint rules)"`, delay: 1, output: true},
		)
	}
	path := writeWaitTranscript(t, e, "loop-wait.jsonl", claudeWaitRows(specs))
	code, out, errOut := runTL(t, e, "--wait", "glint rules", "--q", "95", path)
	if code != 0 || out != "1000\n" || !strings.Contains(errOut, "22 wait event(s)") {
		t.Errorf("--wait code=%d out=%q stderr=%q; want 22 non-loop program events", code, out, errOut)
	}
	code, out, errOut = runTL(t, e, "--wait-all", path)
	want := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC).Local().Format(time.DateOnly) + "\tglint\trules\t22\t22000\t1000\t1000"
	if code != 0 || !strings.Contains(out, want) {
		t.Errorf("--wait-all code=%d out=%q stderr=%q; want row %q", code, out, errOut, want)
	}
}

// A program named only in a heredoc body or in a quoted argument is data, not a call: the wait goes to the program
// that reads it, on the path that parses each command as it reads the lines and on the one that parses a command
// only when its call needs it, with the command taken from a Codex completion as for a rollout.
func TestWaitDoesNotCountHeredocBodyOrQuotedProgramText(t *testing.T) {
	at := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
	for _, command := range []string{
		"python3 - <<'PY'\np='source.go'\ns=open(p).read().replace('{\"ambiguous-only\",', '{\"background\",[]string{\"glint rules & glint rules\"}},\\n  {\"ambiguous-only\",')\nopen(p,'w').write(s)\nPY",
		"python3 -c 'glint rules'",
	} {
		records := []waitrec.Record{
			{Role: transcript.Cmd, CallID: "a", Line: 1, Time: at, Who: "exec_command", Command: command},
			{Role: transcript.Out, CallID: "a", Line: 3, Time: at.Add(time.Second)},
		}
		results := []transcript.CodexCommandResult{{Line: 2, Started: at, Completed: at.Add(200 * time.Millisecond), Command: command}}
		for _, parse := range []func(string) ([]cachedShellCall, bool){parseWaitCalls, nil} {
			all := newWaitTracker(options{waitAll: true})
			glint := newWaitTracker(options{waitProg: "glint", waitSub: "rules"})
			for _, tracker := range []*waitTracker{all, glint} {
				tracker.parse = parseWaitCalls
				for _, event := range waitEventsOf(records, results, parse) {
					tracker.cachedEvent(event)
				}
			}
			want := []waitSample{{At: at, Program: "python3", Sub: "-", Duration: 200 * time.Millisecond}}
			if !slices.Equal(all.waitRows, want) || len(glint.waits) != 0 {
				t.Errorf("parse at read %v, %q: --wait-all rows %+v, want %+v; --wait glint rules waits %v, want none",
					parse != nil, command, all.waitRows, want, glint.waits)
			}
		}
	}
}

func TestWaitAllUsesFirstWrapperWhenCommandHasNoProgram(t *testing.T) {
	for _, command := range []string{"head -n 1 f", "cat f | head"} {
		calls, invalid := parseWaitCalls(command)
		program, _, ok := waitCallDataIdentity(calls, invalid, "", "")
		if !ok || program != strings.Fields(command)[0] {
			t.Errorf("identity(%q) = %q, %v; want first program", command, program, ok)
		}
	}
	calls, invalid := parseWaitCalls("head -n 1 f | head -n 1")
	program, _, ok := waitCallDataIdentity(calls, invalid, "", "")
	if ok || matchedWaitCallData(calls, invalid, "head", "") {
		t.Errorf("repeated wrapper selected as %q (ok=%v), but --wait head rejects it", program, ok)
	}
}

func TestWaitAllCLIWindowIncludesCompletionAfterUntil(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	path := writeWaitTranscript(t, e, "midnight.jsonl", strings.Join([]string{
		`{"type":"assistant","timestamp":"2026-10-25T23:59:59Z","message":{"id":"m","content":[{"type":"tool_use","id":"cross","name":"Bash","input":{"command":"alpha build"}}]}}`,
		`{"type":"user","timestamp":"2026-10-26T00:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"cross","content":"ok"}]}}`,
	}, "\n")+"\n")
	code, out, errOut := runTL(t, e, "--wait-all", "--since", "2026-10-25T00:00:00Z", "--until", "2026-10-26T00:00:00Z", path)
	start, _ := time.Parse(time.RFC3339, "2026-10-25T23:59:59Z")
	want := start.Local().Format(time.DateOnly) + "\talpha\tbuild\t1\t3000\t3000\t3000"
	if code != 0 || !strings.Contains(out, want) || strings.Contains(errOut, "read "+path) {
		t.Fatalf("windowed midnight wait-all = (%d, %q, %q), want start-day 3000ms row", code, out, errOut)
	}
}

func TestWaitAllCLIWindowIncludesCodexSessionPollAfterUntil(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	rows := []string{
		`{"timestamp":"2026-10-25T23:59:10Z","type":"response_item","payload":{"type":"function_call","call_id":"a","name":"exec_command","arguments":"{\"cmd\":\"alpha build\"}"}}`,
		`{"timestamp":"2026-10-25T23:59:40Z","type":"response_item","payload":{"type":"function_call_output","call_id":"a","output":"Process running with session ID 4242\nOutput:\nrunning"}}`,
		`{"timestamp":"2026-10-26T00:00:01Z","type":"response_item","payload":{"type":"function_call","call_id":"b","name":"write_stdin","arguments":"{\"session_id\":4242,\"chars\":\"\"}"}}`,
		`{"timestamp":"2026-10-26T00:00:10Z","type":"response_item","payload":{"type":"function_call_output","call_id":"b","output":"Process exited with code 0\nOutput:\ndone"}}`,
	}
	path := writeWaitTranscript(t, e, "rollout-cross.jsonl", strings.Join(rows, "\n")+"\n")
	code, out, errOut := runTL(t, e, "--wait-all", "--since", "2026-10-25T00:00:00Z", "--until", "2026-10-26T00:00:00Z", path)
	start, _ := time.Parse(time.RFC3339, "2026-10-25T23:59:10Z")
	want := start.Local().Format(time.DateOnly) + "\talpha\tbuild\t1\t60000\t60000\t60000"
	if code != 0 || !strings.Contains(out, want) || strings.Contains(errOut, "read "+path) {
		t.Fatalf("windowed codex wait-all = (%d, %q, %q), want start-day 60000ms row", code, out, errOut)
	}
}

func TestWaitAllWindowDoesNotAssignReusedCodexSessionToEarlierCall(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	rows := []string{
		`{"timestamp":"2026-10-25T23:59:10Z","type":"response_item","payload":{"type":"function_call","call_id":"a","name":"exec_command","arguments":"{\"cmd\":\"alpha build\"}"}}`,
		`{"timestamp":"2026-10-25T23:59:40Z","type":"response_item","payload":{"type":"function_call_output","call_id":"a","output":"Process running with session ID 4242\\nOutput:\\nrunning"}}`,
		`{"timestamp":"2026-10-26T00:00:01Z","type":"response_item","payload":{"type":"function_call","call_id":"b","name":"exec_command","arguments":"{\"cmd\":\"beta build\"}"}}`,
		`{"timestamp":"2026-10-26T00:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"b","output":"Process running with session ID 4242\\nOutput:\\nrunning"}}`,
		`{"timestamp":"2026-10-26T00:00:03Z","type":"response_item","payload":{"type":"function_call","call_id":"c","name":"write_stdin","arguments":"{\"session_id\":4242,\"chars\":\"\"}"}}`,
		`{"timestamp":"2026-10-26T00:00:10Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"Process exited with code 0\\nOutput:\\ndone"}}`,
	}
	path := writeWaitTranscript(t, e, "rollout-reused.jsonl", strings.Join(rows, "\n")+"\n")
	code, out, errOut := runTL(t, e, "--wait-all", "--since", "2026-10-25T00:00:00Z", "--until", "2026-10-26T00:00:00Z", path)
	if code != 0 || out != "" || strings.Contains(errOut, "read "+path) {
		t.Fatalf("reused session window = (%d, %q, %q), want no alpha row", code, out, errOut)
	}
}

func TestWaitAllWindowMatchesDayRowsFromUnwindowedMixedTranscripts(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	claude := writeWaitTranscript(t, e, "claude.jsonl", claudeWaitRows([]struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{{command: "claude-task run", delay: 1, output: true}}))
	codexRows := []string{
		`{"timestamp":"2026-10-25T23:59:10Z","type":"response_item","payload":{"type":"function_call","call_id":"a","name":"exec_command","arguments":"{\"cmd\":\"alpha build\"}"}}`,
		`{"timestamp":"2026-10-25T23:59:40Z","type":"response_item","payload":{"type":"function_call_output","call_id":"a","output":"Process running with session ID 4242\\nOutput:\\nrunning"}}`,
		`{"timestamp":"2026-10-26T00:00:01Z","type":"response_item","payload":{"type":"function_call","call_id":"b","name":"exec_command","arguments":"{\"cmd\":\"beta build\"}"}}`,
		`{"timestamp":"2026-10-26T00:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"b","output":"Process running with session ID 4242\\nOutput:\\nrunning"}}`,
		`{"timestamp":"2026-10-26T00:00:03Z","type":"response_item","payload":{"type":"function_call","call_id":"c","name":"write_stdin","arguments":"{\"session_id\":4242,\"chars\":\"\"}"}}`,
		`{"timestamp":"2026-10-26T00:00:10Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"Process exited with code 0\\nOutput:\\ndone"}}`,
		`{"timestamp":"2026-10-26T23:59:50Z","type":"response_item","payload":{"type":"function_call","call_id":"d","name":"exec_command","arguments":"{\"cmd\":\"gamma test\"}"}}`,
		`{"timestamp":"2026-10-27T00:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"d","output":"done"}}`,
	}
	codex := writeWaitTranscript(t, e, "rollout-mixed.jsonl", strings.Join(codexRows, "\n")+"\n")
	allCode, allOut, allErr := runTL(t, e, "--wait-all", claude, codex)
	if allCode != 0 || strings.Contains(allErr, "read "+claude) || strings.Contains(allErr, "read "+codex) {
		t.Fatalf("unwindowed mixed wait-all = (%d, %q, %q)", allCode, allOut, allErr)
	}
	for _, day := range []string{"2026-10-25", "2026-10-26", "2026-10-27"} {
		var want []string
		for line := range strings.SplitSeq(strings.TrimSpace(allOut), "\n") {
			if strings.HasPrefix(line, day+"\t") {
				want = append(want, line)
			}
		}
		code, got, errOut := runTL(t, e, "--wait-all", "--since", localMidnight(day), "--until", localMidnight(nextDate(day)), claude, codex)
		if code != 0 || strings.Contains(errOut, "read "+claude) || strings.Contains(errOut, "read "+codex) || strings.TrimSpace(got) != strings.Join(want, "\n") {
			t.Errorf("window %s = (%d, %q, %q), unwindowed day rows = %q", day, code, got, errOut, strings.Join(want, "\n"))
		}
	}
}

func nextDate(day string) string {
	date, err := time.Parse(time.DateOnly, day)
	if err != nil {
		panic(err)
	}
	return date.AddDate(0, 0, 1).Format(time.DateOnly)
}

func localMidnight(day string) string {
	date, err := time.Parse(time.DateOnly, day)
	if err != nil {
		panic(err)
	}
	return time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.Local).Format(time.RFC3339)
}

func TestWaitAllCLIReadErrorKeepsReadableRowsAndWaitExitCode(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	var specs []struct {
		command string
		delay   int
		bg      bool
		output  bool
	}
	for i := 1; i <= 20; i++ {
		specs = append(specs, struct {
			command string
			delay   int
			bg      bool
			output  bool
		}{command: "alpha build", delay: i, output: true})
	}
	good := writeWaitTranscript(t, e, "good.jsonl", claudeWaitRows(specs))
	bad := filepath.Join(t.TempDir(), "bad.jsonl")
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	waitCode, waitOut, _ := runTL(t, e, "--wait", "alpha", "--q", "95", good, bad)
	allCode, allOut, allErr := runTL(t, e, "--wait-all", good, bad)
	if waitCode != 0 || waitOut != "19000\n" {
		t.Fatalf("baseline --wait = (%d, %q), want 0/19000", waitCode, waitOut)
	}
	if allCode != waitCode || !strings.Contains(allOut, "\talpha\tbuild\t20\t210000\t19000\t20000\n") {
		t.Fatalf("partial --wait-all = (%d, %q), want readable rows and code %d", allCode, allOut, waitCode)
	}
	if lines := strings.Split(strings.TrimSpace(allErr), "\n"); len(lines) != 1 || !strings.Contains(allErr, bad) || !strings.Contains(allErr, "read") {
		t.Fatalf("--wait-all error diagnostic = %q, want one line with path and cause", allErr)
	}
}

func TestWaitAllRepeatedWrapperUsesUnclassifiedRow(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	specs := make([]struct {
		command string
		delay   int
		bg      bool
		output  bool
	}, 20)
	for i := range specs {
		specs[i] = struct {
			command string
			delay   int
			bg      bool
			output  bool
		}{command: "head -n 1 f | head -n 1", delay: 1, output: true}
	}
	path := writeWaitTranscript(t, e, "wrappers.jsonl", claudeWaitRows(specs))
	waitCode, waitOut, _ := runTL(t, e, "--wait", "head", "--q", "95", path)
	allCode, allOut, errOut := runTL(t, e, "--wait-all", path)
	if waitCode != 3 || waitOut != "" {
		t.Fatalf("--wait head = (%d, %q), want no samples", waitCode, waitOut)
	}
	if allCode != 0 || !strings.Contains(allOut, "\t-\t-\t20\t20000\t1000\t1000\n") || strings.Contains(allOut, "\thead\t") {
		t.Fatalf("repeated-wrapper wait-all = (%d, %q, %q), want unclassified row", allCode, allOut, errOut)
	}
}

type waitAllTestSpec struct {
	id, command string
	delay       time.Duration
	bg, refused bool
}

func TestWaitAllPropertyAndDailyTSV(t *testing.T) {
	base := time.Date(2026, 10, 25, 23, 59, 50, 0, time.Local)
	specs := []waitAllTestSpec{
		{"a", "alpha build x | head", 2 * time.Second, false, false},
		{"b", "beta ./path", 3 * time.Second, false, false}, // path is not a bare subcommand
		{"c", "alpha test", 4 * time.Second, false, false},
		{"d", "beta test | grep ok", 5 * time.Second, false, false},
		{"e", "alpha build", 6 * time.Second, false, false},
		{"f", "beta run", 7 * time.Second, false, false},
		{"g", "alpha build", 8 * time.Second, true, false},               // background
		{"h", "beta run", 9 * time.Second, false, true},                  // refusal
		{"i", "alpha build && beta run", 10 * time.Second, false, false}, // two programs
		{"j", "head -n 1 f", 11 * time.Second, false, false},
		{"k", "head -n 1 f | head -n 1", 12 * time.Second, false, false},
	}
	all := newWaitTracker(options{waitAll: true})
	for _, s := range specs {
		at := base
		for _, prior := range specs {
			if prior.id == s.id {
				break
			}
			at = at.Add(prior.delay)
		}
		raw := []byte(nil)
		if s.refused {
			raw = []byte(`{"error":"permission denied by user"}`)
		}
		all.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Cmd, CallID: s.id, Time: at, Who: "Bash", Command: s.command, BG: s.bg}})
		all.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Out, CallID: s.id, Time: at.Add(s.delay), ErrText: string(raw)}})
	}
	groups := map[string][]time.Duration{}
	byProgramDay := map[string][]time.Duration{}
	for _, row := range all.waitRows {
		day := row.At.In(time.Local).Format(time.DateOnly)
		groups[day+"\x00"+row.Program+"\x00"+row.Sub] = append(groups[day+"\x00"+row.Program+"\x00"+row.Sub], row.Duration)
		byProgramDay[day+"\x00"+row.Program] = append(byProgramDay[day+"\x00"+row.Program], row.Duration)
	}
	for _, key := range []string{"alpha\x00build", "alpha\x00test", "beta\x00test"} {
		program, sub, _ := strings.Cut(key, "\x00")
		for day, want := range groups {
			fields := strings.Split(day, "\x00")
			if len(fields) != 3 || fields[1]+"\x00"+fields[2] != key {
				continue
			}
			got := runWaitTrackerForSpecs(base, specs, program, sub, fields[0])
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%s %s: --wait=%v, wait-all=%v", fields[0], key, got, want)
			}
		}
	}
	for key, want := range byProgramDay {
		day, program, _ := strings.Cut(key, "\x00")
		if program == "-" {
			continue
		}
		got := runWaitTrackerForSpecs(base, specs, program, "", day)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s %s: --wait=%v, wait-all=%v", day, program, got, want)
		}
	}
	if len(all.waitRows) != 8 {
		t.Fatalf("wait-all samples = %d, want 8: %+v", len(all.waitRows), all.waitRows)
	}
	// The calls span local midnight; the rows include one-event groups and sort by day/program/subcommand.
	var out strings.Builder
	reportWaitAll(result{waitRows: all.waitRows}, &out)
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if strings.Split(line, "\t")[2] != waitAllProgramTotal {
			lines = append(lines, line)
		}
	}
	if len(lines) != len(groups) {
		t.Fatalf("daily lines = %q; groups=%d", out.String(), len(groups))
	}
	if !strings.HasPrefix(lines[0], base.Format(time.DateOnly)+"\talpha\tbuild\t") {
		t.Errorf("first TSV row = %q", lines[0])
	}
	if !strings.Contains(out.String(), "\tbeta\t-\t1\t") {
		t.Errorf("path subcommand not normalized: %q", out.String())
	}
	var percentileRows []waitSample
	for i := 1; i <= 20; i++ {
		percentileRows = append(percentileRows, waitSample{At: base, Program: "rank", Sub: "run", Duration: time.Duration(i) * time.Millisecond})
	}
	out.Reset()
	reportWaitAll(result{waitRows: percentileRows}, &out)
	if !strings.Contains(out.String(), "\t20\t210\t19\t20\n") {
		t.Errorf("p95 did not use --wait nearest-rank: %q", out.String())
	}
}

func TestWaitAllKeepsMidnightCrossingOnStartDay(t *testing.T) {
	start := time.Date(2026, 10, 25, 23, 59, 59, 0, time.Local)
	tracker := newWaitTracker(options{waitAll: true})
	tracker.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Cmd, CallID: "cross", Time: start, Command: "alpha build"}})
	tracker.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Out, CallID: "cross", Time: start.Add(3 * time.Second)}})
	if len(tracker.waitRows) != 1 || tracker.waitRows[0].At.In(time.Local).Format(time.DateOnly) != start.Format(time.DateOnly) {
		t.Fatalf("midnight wait rows = %+v; want one row on start day %s", tracker.waitRows, start.Format(time.DateOnly))
	}
}

func TestWaitAllReadErrorMatchesWait(t *testing.T) {
	e := fakeHome(t)
	path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "unreadable.jsonl")
	if err := os.Mkdir(path, 0o755); err != nil { // a directory at the transcript path reliably fails to read, including as root
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--wait", "alpha"}, {"--wait-all"}} {
		opts, err := parseArgs(append(args, path), e.now)
		if err != nil {
			t.Fatal(err)
		}
		res, err := scan([]source{{Path: path}}, opts, e.home)
		if err != nil || len(res.errs) != 1 {
			t.Fatalf("scan %v: errs=%v, err=%v; want one unreadable transcript", args, res.errs, err)
		}
	}
	waitCode, waitOut, _ := runTL(t, e, "--wait", "alpha", path)
	allCode, allOut, allErr := runTL(t, e, "--wait-all", path)
	if allCode != waitCode || allOut != waitOut {
		t.Fatalf("--wait-all read error = (%d, %q), --wait = (%d, %q)", allCode, allOut, waitCode, waitOut)
	}
	if lines := strings.Split(strings.TrimSpace(allErr), "\n"); len(lines) != 1 || !strings.Contains(allErr, path) || !strings.Contains(allErr, "read") {
		t.Fatalf("read error diagnostic = %q, want one line with path and cause", allErr)
	}
}

func runWaitTrackerForSpecs(base time.Time, specs []waitAllTestSpec, program, sub, day string) []time.Duration {
	filtered := newWaitTracker(options{waitProg: program, waitSub: sub})
	for i, s := range specs {
		at := base
		for j := range i {
			at = at.Add(specs[j].delay)
		}
		if at.In(time.Local).Format(time.DateOnly) != day {
			continue
		}
		raw := []byte(nil)
		if s.refused {
			raw = []byte(`{"error":"permission denied by user"}`)
		}
		filtered.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Cmd, CallID: s.id, Time: at, Who: "Bash", Command: s.command, BG: s.bg}})
		filtered.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Out, CallID: s.id, Time: at.Add(s.delay), ErrText: string(raw)}})
	}
	return filtered.waits
}

func TestWaitStartsAfterEarlierSerialCallInSameMessage(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	rows := []string{
		waitRow("assistant", 0, `"id":"a","name":"Bash","input":{"command":"tk done one"}`, "m", ""),
		waitRow("user", 23, `"tool_use_id":"a","content":"ok"`, "", ""),
		waitRow("assistant", 23, `"id":"b","name":"Bash","input":{"command":"tk done two"}`, "m", ""),
		waitRow("user", 39, `"tool_use_id":"b","content":"ok"`, "", ""),
		waitRow("assistant", 39, `"id":"c","name":"Bash","input":{"command":"tk done three"}`, "m", ""),
		waitRow("user", 54, `"tool_use_id":"c","content":"ok"`, "", ""),
		waitRow("assistant", 54, `"id":"d","name":"Bash","input":{"command":"tk done four"}`, "m", ""),
		waitRow("user", 67, `"tool_use_id":"d","content":"ok"`, "", ""),
	}
	path := writeWaitTranscript(t, e, "sequential.jsonl", strings.Join(rows, "\n")+"\n")
	roles := map[transcript.Role]bool{transcript.Cmd: true, transcript.Out: true}
	_, waits, _, _, err := (&filter{opts: options{waitProg: "tk", waitSub: "done", roles: roles}}).file(source{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{23 * time.Second, 16 * time.Second, 15 * time.Second, 13 * time.Second}
	if fmt.Sprint(waits) != fmt.Sprint(want) {
		var events []string
		_, readErr := transcript.Read(path, nil, func(ev transcript.Event) {
			events = append(events, fmt.Sprintf("%s %s %s %s %s", ev.Role, ev.Who, ev.CallID, ev.MessageID, ev.Text))
		})
		t.Fatalf("waits = %v, want %v; events=%v readErr=%v", waits, want, events, readErr)
	}
}

func TestWaitSerialExcludesReadFromMessageChain(t *testing.T) {
	tracker := newWaitTracker(options{})
	tracker.eventCall(cachedWaitEvent{Record: waitrec.Record{
		Role: transcript.Cmd, CallID: "read", MessageID: "message", Who: "Read", Command: "tk done read",
	}})
	tracker.eventCall(cachedWaitEvent{Record: waitrec.Record{
		Role: transcript.Cmd, CallID: "next", MessageID: "message", Who: "Bash", Command: "tk done next",
	}})

	chain := tracker.messages["message"]
	if len(chain) != 1 || chain[0].command != "tk done next" {
		t.Fatalf("message chain = %#v, want only the sequential Bash call", chain)
	}
}

func waitRow(kind string, second int, part, messageID, _ string) string {
	timestamp := time.Date(2026, 10, 25, 10, 0, second, 0, time.UTC).Format(time.RFC3339)
	if kind == "assistant" {
		return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":%q,"content":[{"type":"tool_use",%s}]}}`, timestamp, messageID, part)
	}
	return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":[{"type":"tool_result",%s}]}}`, timestamp, part)
}

func TestWaitParallelReadIndependentMessagesAndFirstResult(t *testing.T) {
	e := fakeHome(t)
	rows := []string{
		waitRow("assistant", 0, `"id":"read","name":"Read","input":{"file_path":"x"}`, "m1", ""),
		waitRow("assistant", 1, `"id":"bash","name":"Bash","input":{"command":"tk done bash"}`, "m1", ""),
		waitRow("assistant", 2, `"id":"other","name":"Bash","input":{"command":"tk done other"}`, "m2", ""),
		waitRow("user", 3, `"tool_use_id":"read","content":"data"`, "", ""),
		waitRow("user", 11, `"tool_use_id":"bash","content":"ok"`, "", ""),
		waitRow("user", 12, `"tool_use_id":"other","content":"ok"`, "", ""),
		waitRow("assistant", 13, `"id":"repeat","name":"Bash","input":{"command":"tk done repeated"}`, "m3", ""),
		waitRow("user", 17, `"tool_use_id":"repeat","content":"first"`, "", ""),
		waitRow("user", 30, `"tool_use_id":"repeat","content":"duplicate"`, "", ""),
	}
	waits := readWaits(t, e, "parallel.jsonl", rows)
	want := []time.Duration{10 * time.Second, 10 * time.Second, 4 * time.Second}
	if fmt.Sprint(waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
}

func TestWaitExcludesBackgroundPermissionRefusalAndSidechainPredecessor(t *testing.T) {
	e := fakeHome(t)
	rows := []string{
		`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"id":"m","content":[{"type":"tool_use","id":"bg","name":"Bash","input":{"command":"tk done background","run_in_background":true}}]}}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"id":"m","content":[{"type":"tool_use","id":"denied","name":"Bash","input":{"command":"tk done denied"}}]}}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"id":"m","content":[{"type":"tool_use","id":"hook","name":"Bash","input":{"command":"tk done hook"}}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"bg","content":"started"}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:03Z","message":{"content":[{"type":"tool_result","tool_use_id":"denied","is_error":true,"content":"User doesn't want to proceed with this tool use"}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:04Z","message":{"content":[{"type":"tool_result","tool_use_id":"hook","is_error":true,"content":"PreToolUse:Bash hook error"}]}}`,
		`{"type":"assistant","isSidechain":true,"timestamp":"2026-10-25T10:00:00Z","message":{"id":"shared","content":[{"type":"tool_use","id":"sub","name":"Bash","input":{"command":"tk done sidechain"}}]}}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"id":"shared","content":[{"type":"tool_use","id":"parent","name":"Bash","input":{"command":"tk done parent"}}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:08Z","message":{"content":[{"type":"tool_result","tool_use_id":"sub","content":"ok"}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:10Z","message":{"content":[{"type":"tool_result","tool_use_id":"parent","content":"ok"}]}}`,
	}
	waits := readWaits(t, e, "excluded.jsonl", rows)
	if fmt.Sprint(waits) != fmt.Sprint([]time.Duration{8 * time.Second, 10 * time.Second}) {
		t.Fatalf("waits = %v, want [8s 10s]", waits)
	}
}

func TestWaitPreToolUseHookErrorIsRefusal(t *testing.T) {
	start := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
	denied := newWaitTracker(options{waitProg: "tk", waitSub: "done"})
	denied.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Cmd, CallID: "hook", Time: start, Command: "tk done hook", Who: "Bash"}})
	denied.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Out, CallID: "hook", Time: start.Add(30 * time.Second), ErrText: `{"content":"PreToolUse:Bash hook error"}`}})
	if len(denied.waits) != 0 {
		t.Fatalf("PreToolUse refusal produced waits %v", denied.waits)
	}
	allowed := newWaitTracker(options{waitProg: "tk", waitSub: "done"})
	allowed.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Cmd, CallID: "ok", Time: start, Command: "tk done hook", Who: "Bash"}})
	allowed.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Out, CallID: "ok", Time: start.Add(2 * time.Second)}})
	if fmt.Sprint(allowed.waits) != fmt.Sprint([]time.Duration{2 * time.Second}) {
		t.Fatalf("ordinary output waits = %v", allowed.waits)
	}
}

func TestWaitPermissionHookDeniedPhrase(t *testing.T) {
	if !permissionRefusal([]byte(`{"content":"hook denied this command"}`)) {
		t.Fatal("hook denied output was not recognized as a refusal")
	}
	if permissionRefusal([]byte(`{"content":"command completed normally"}`)) {
		t.Fatal("ordinary tool output was recognized as a refusal")
	}
}

func readWaits(t *testing.T, e env, name string, rows []string) []time.Duration {
	t.Helper()
	path := writeWaitTranscript(t, e, name, strings.Join(rows, "\n")+"\n")
	roles := map[transcript.Role]bool{transcript.Cmd: true, transcript.Out: true}
	_, waits, _, _, err := (&filter{opts: options{waitProg: "tk", waitSub: "done", roles: roles}}).file(source{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return waits
}

func TestWaitCacheColdWarmChangedAndCodeFingerprint(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	spec := []struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{{"tk done one", 1, false, true}, {"tk done two", 2, false, true}, {"tk done three", 3, false, true}}
	path := writeWaitTranscript(t, e, "cache.jsonl", claudeWaitRows(spec))
	args := []string{"--wait", "tk done", "--q", "50", path}
	code, cold, coldErr := runTL(t, e, args...)
	if code != 0 || cold != "2000\n" || !strings.Contains(coldErr, "3 wait event(s)") {
		t.Fatalf("cold = (%d, %q, %q)", code, cold, coldErr)
	}
	code, warm, warmErr := runTL(t, e, args...)
	if code != 0 || warm != cold || !strings.Contains(warmErr, "3 wait event(s)") {
		t.Fatalf("warm = (%d, %q, %q), cold %q", code, warm, warmErr, cold)
	}
	cache := newWaitCache(io.Discard)
	if !cache.valid(path) {
		t.Fatal("cold call did not save a usable entry")
	}
	oldKey, err := cache.key(path)
	if err != nil {
		t.Fatal(err)
	}
	oldKey.Version--
	cache.saveRecord(oldKey, nil)
	if cache.valid(path) {
		t.Fatal("cache entry from the previous wait rule version was accepted")
	}
	otherCode := &waitCache{dir: cache.dir, code: "different-code"}
	if otherCode.valid(path) {
		t.Fatal("entry from another code fingerprint was accepted")
	}
	// Ключ ловит каждое поле отдельно. Тот же размер, другой mtime: задержки 1, 5, 6 вместо 1, 2, 3 —
	// строки той же длины, p50 сдвигается с 2 до 5 с.
	sameSize := []struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{{"tk done one", 1, false, true}, {"tk done two", 5, false, true}, {"tk done three", 6, false, true}}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(claudeWaitRows(sameSize)), 0o644); err != nil {
		t.Fatal(err)
	}
	stamp := before.ModTime().Add(time.Hour)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || after.Size() != before.Size() {
		t.Fatalf("same-size rewrite changed the size: %v", err)
	}
	if code, out, errOut := runTL(t, e, args...); code != 0 || out != "5000\n" || !strings.Contains(errOut, "3 wait event(s)") {
		t.Fatalf("same size, new mtime = (%d, %q, %q)", code, out, errOut)
	}
	withMore := append(spec, struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{"tk done four", 4, false, true}, struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{"tk done five", 5, false, true})
	if err := os.WriteFile(path, []byte(claudeWaitRows(withMore)), 0o644); err != nil {
		t.Fatal(err)
	}
	// Другой размер, тот же mtime: дописанные вызовы сдвигают p50 с 5 до 3 с.
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	code, changed, changedErr := runTL(t, e, args...)
	if code != 0 || changed != "3000\n" || !strings.Contains(changedErr, "5 wait event(s)") || !cache.valid(path) {
		t.Fatalf("changed = (%d, %q, %q)", code, changed, changedErr)
	}
}

func TestWaitCacheSkipsTranscriptChangedDuringRead(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	spec := []struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{{"tk done one", 1, false, true}, {"tk done two", 2, false, true}, {"tk done three", 3, false, true}}
	more := append(spec, struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{"tk done four", 4, false, true}, struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{"tk done five", 5, false, true})
	path := writeWaitTranscript(t, e, "live.jsonl", claudeWaitRows(spec))
	appended := false
	afterWaitRead = func(read string) {
		if read == path && !appended {
			appended = true
			if err := os.WriteFile(path, []byte(claudeWaitRows(more)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() { afterWaitRead = func(string) {} })
	args := []string{"--wait", "tk done", "--q", "50", path}
	// Первый вызов прочёл три вызова, файл тем временем дописан до пяти: его ответ — по прочитанному,
	// а запись не сохраняется, и второй вызов читает файл заново.
	if code, out, errOut := runTL(t, e, args...); code != 0 || out != "2000\n" || !strings.Contains(errOut, "3 wait event(s)") {
		t.Fatalf("during append = (%d, %q, %q)", code, out, errOut)
	}
	if code, out, errOut := runTL(t, e, args...); code != 0 || out != "3000\n" || !strings.Contains(errOut, "5 wait event(s)") {
		t.Fatalf("after append = (%d, %q, %q), want 3000 from a fresh read", code, out, errOut)
	}
}

func TestWaitCacheCorruptionAndWindowSemantics(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	specs := []struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{
		{"tk done one", 1, false, true}, {"busy two", 2, false, true},
		{"tk done three", 3, false, true}, {"tk done four", 4, false, true},
	}
	path := writeWaitTranscript(t, e, "window.jsonl", claudeWaitRows(specs))
	queries := [][]string{
		{"--wait", "tk done", "--since", "10:00:02", "--until", "10:00:08", "--q", "50", path},
		{"--wait", "busy", "--since", "10:00:02", "--until", "10:00:08", "--q", "50", path},
		{"--wait", "tk done", "--since", "10:00:00", "--until", "10:00:01", "--q", "50", path},
	}
	missLine := regexp.MustCompile(`(?m)^tl: wait cache: \d+ of \d+ transcript\(s\) read without cache.*\n`)
	for i, args := range queries {
		codeCold, outCold, errCold := runTL(t, e, args...)
		codeWarm, outWarm, errWarm := runTL(t, e, args...)
		if codeCold != codeWarm || outCold != outWarm || missLine.ReplaceAllString(errCold, "") != errWarm {
			t.Errorf("query %q cold=(%d,%q,%q) warm=(%d,%q,%q)", args, codeCold, outCold, errCold, codeWarm, outWarm, errWarm)
		}
		if i == 0 && !missLine.MatchString(errCold) {
			t.Errorf("first cold call does not report the cache miss: %q", errCold)
		}
	}
	cache := newWaitCache(io.Discard)
	record := cache.recordPath(path)
	if err := os.WriteFile(record, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runTL(t, e, queries[0]...)
	if code != 3 || strings.Contains(errOut, "unavailable") || !missLine.MatchString(errOut) {
		t.Fatalf("corrupt entry result = (%d, %q)", code, errOut)
	}
	if !cache.valid(path) {
		t.Fatal("corrupt entry was not replaced")
	}
	cachePath := cache.recordPath(path)
	data, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := os.WriteFile(cachePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	// Заголовок цел, события испорчены: допуск запись примет, но чтение событий даст промах и перечтёт транскрипт.
	// Запрос — с ответом (tk done 1, 3, 4 с): пустой список событий вместо промаха ответ бы изменил.
	full := []string{"--wait", "tk done", "--q", "50", path}
	wantCode, wantOut, wantErr := runTL(t, e, full...)
	if wantCode != 0 || wantOut != "3000\n" {
		t.Fatalf("full window = (%d, %q, %q), want 3000", wantCode, wantOut, wantErr)
	}
	if _, _, err := cache.load(path, true); err != nil {
		t.Fatalf("damaged payload was not rewritten: %v", err)
	}
	if err := os.WriteFile(cachePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cache.load(path, true); !errors.Is(err, errWaitCacheDecode) {
		t.Fatalf("damaged payload decoded: %v", err)
	}
	code, out, errOut := runTL(t, e, full...)
	if code != wantCode || out != wantOut || errOut != wantErr {
		t.Fatalf("damaged payload result = (%d, %q, %q), want (%d, %q, %q)", code, out, errOut, wantCode, wantOut, wantErr)
	}
	if _, state, err := cache.load(path, true); err != nil || state != waitCacheHit {
		t.Fatalf("damaged payload was not replaced: %v", err)
	}
}

func TestWaitCachePreservesRepeatedCallIDSemantics(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	duplicate := strings.Join([]string{
		`{"type":"assistant","timestamp":"2026-10-25T09:59:58Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"same","name":"Bash","input":{"command":"tk done duplicate"}}]}}`,
		`{"type":"assistant","timestamp":"2026-10-25T09:59:59Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"same","name":"Bash","input":{"command":"tk done duplicate"}}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"same","content":"ok"}]}}`,
	}, "\n")
	specs := []struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{{"tk done one", 1, false, true}, {"tk done two", 2, false, true}, {"tk done three", 3, false, true}}
	path := writeWaitTranscript(t, e, "repeat.jsonl", duplicate+"\n"+claudeWaitRows(specs))
	args := []string{"--wait", "tk done", "--q", "50", path}
	codeCold, cold, errCold := runTL(t, e, args...)
	codeWarm, warm, errWarm := runTL(t, e, args...)
	if codeCold != 0 || codeWarm != codeCold || cold != "2000\n" || warm != cold || (!strings.Contains(errCold, "3 wait event(s)") || !strings.Contains(errWarm, "3 wait event(s)")) {
		t.Fatalf("cold=(%d,%q,%q) warm=(%d,%q,%q)", codeCold, cold, errCold, codeWarm, warm, errWarm)
	}
}

// codexWaitRows — rollout codex с n вызовами `tk done`, каждый ждёт вывода 1 с.
func codexWaitRows(n int) string {
	rows := []string{`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"synthetic"}}`}
	for i := 1; i <= n; i++ {
		rows = append(rows, fmt.Sprintf(`{"timestamp":"2026-10-25T10:00:%02dZ","type":"response_item","payload":{"type":"function_call","call_id":"c%d","name":"exec_command","arguments":%q}}`, i, i, `{"cmd":"tk done item | head"}`))
		rows = append(rows, fmt.Sprintf(`{"timestamp":"2026-10-25T10:00:%02dZ","type":"response_item","payload":{"type":"function_call_output","call_id":"c%d","output":"ok"}}`, i+1, i))
	}
	return strings.Join(rows, "\n") + "\n"
}

func TestWaitCodexAndInsufficientData(t *testing.T) {
	e := fakeHome(t)
	for _, tc := range []struct {
		events int
		q      string
		code   int
		out    string
		errOut string
	}{
		{events: 2, q: "50", code: 3, errOut: "2 wait event(s); --q 50 needs at least 3"},
		{events: 3, q: "50", code: 0, out: "1000\n"},
		{events: 3, q: "51", code: 3, errOut: "3 wait event(s); --q 51 needs at least 20"},
		{events: 3, q: "95", code: 3, errOut: "3 wait event(s); --q 95 needs at least 20"},
		{events: 19, q: "50", code: 0, out: "1000\n"},
		{events: 19, q: "95", code: 3, errOut: "19 wait event(s); --q 95 needs at least 20"},
		{events: 20, q: "95", code: 0, out: "1000\n"},
	} {
		path := writeWaitTranscript(t, e, fmt.Sprintf("rollout-synthetic-%d.jsonl", tc.events), codexWaitRows(tc.events))
		code, out, errOut := runTL(t, e, "--wait", "tk done", "--q", tc.q, path)
		if code != tc.code || out != tc.out || !strings.Contains(errOut, tc.errOut) {
			t.Errorf("events=%d q=%s: code=%d out=%q stderr=%q", tc.events, tc.q, code, out, errOut)
		}
	}
}

func TestWaitCodexUsesCompletedCommand(t *testing.T) {
	e := fakeHome(t)
	rows := []string{`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"synthetic"}}`}
	for i := 1; i <= 3; i++ {
		rows = append(rows,
			fmt.Sprintf(`{"timestamp":"2026-10-25T10:00:%02dZ","type":"response_item","payload":{"type":"custom_tool_call","call_id":"c%d","name":"exec","input":%q}}`, i, i, `exec_command({cmd:"sub -F - <<'EOF'\n"+spec+"\nEOF\nbash tests/run.sh"})`),
			fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","started_at_ms":1792922402000,"completed_at_ms":1792922405000,"item":{"type":"CommandExecution","command":["/bin/bash","-lc","sub -F - <<'EOF'\nvalue\nEOF\nbash tests/run.sh"],"exit_code":0,"aggregated_output":"ok"}}}`),
			fmt.Sprintf(`{"timestamp":"2026-10-25T10:00:%02dZ","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c%d","output":"ok"}}`, i+5, i),
		)
	}
	path := writeWaitTranscript(t, e, "rollout-completed.jsonl", strings.Join(rows, "\n")+"\n")
	code, out, stderr := runTL(t, e, "--wait", "sub", "--q", "50", path)
	if code != 3 || !strings.Contains(stderr, "0 wait event(s)") || out != "" {
		t.Fatalf("concatenated command counted as clean sub: (%d, %q, %q)", code, out, stderr)
	}
	code, out, stderr = runTL(t, e, "--wait", "sub", "--q", "50", path)
	if code != 3 || !strings.Contains(stderr, "0 wait event(s)") || out != "" {
		t.Fatalf("cached concatenated command counted as clean sub: (%d, %q, %q)", code, out, stderr)
	}
}

func TestWaitCodexUsesItemCompletionTime(t *testing.T) {
	e := fakeHome(t)
	base := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
	rows := []string{`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"synthetic"}}`}
	for i := 1; i <= 3; i++ {
		call := base.Add(time.Duration(i) * time.Second)
		started, completed := call.Add(time.Second).UnixMilli(), call.Add(5*time.Second).UnixMilli()
		rows = append(rows,
			fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call","call_id":"c%d","name":"exec","input":%q}}`, call.Format(time.RFC3339), i, `exec_command({cmd:"tk done item"})`),
			fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","command":["/bin/bash","-lc","tk done item"],"exit_code":0,"aggregated_output":"ok"}}}`, started, completed),
			fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c%d","output":"ok"}}`, call.Add(8*time.Second).Format(time.RFC3339), i),
		)
	}
	path := writeWaitTranscript(t, e, "rollout-completion-time.jsonl", strings.Join(rows, "\n")+"\n")
	code, out, stderr := runTL(t, e, "--wait", "tk done", "--q", "50", path)
	if code != 0 || out != "5000\n" || !strings.Contains(stderr, "3 wait event(s)") {
		t.Fatalf("completion-time wait = (%d, %q, %q), want 5000ms", code, out, stderr)
	}
	code, out, stderr = runTL(t, e, "--wait", "tk done", "--q", "50", path)
	if code != 0 || out != "5000\n" || !strings.Contains(stderr, "3 wait event(s)") {
		t.Fatalf("cached completion-time wait = (%d, %q, %q), want 5000ms", code, out, stderr)
	}
}

// noEnds — ends of a command no clock gives: none, microseconds, seconds.
var noEnds = []int64{0, 1792922405000000, 1792922405}

func TestWaitCodexZeroCompletionUsesOutputTime(t *testing.T) {
	for _, end := range noEnds {
		t.Run(strconv.FormatInt(end, 10), func(t *testing.T) {
			e := fakeHome(t)
			base := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
			rows := []string{
				`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"synthetic"}}`,
			}
			for i := 1; i <= 3; i++ {
				call := base.Add(time.Duration(i) * time.Second)
				started := call.Add(time.Second).UnixMilli()
				rows = append(rows,
					fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call","call_id":"c%d","name":"exec","input":%q}}`, call.Format(time.RFC3339), i, `exec_command({cmd:"tk done zero"})`),
					fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","command":["/bin/bash","-lc","tk done zero"],"exit_code":0,"aggregated_output":"ok"}}}`, started, end),
					fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c%d","output":"ok"}}`, call.Add(5*time.Second).Format(time.RFC3339), i),
				)
			}
			path := writeWaitTranscript(t, e, "rollout-zero-completion.jsonl", strings.Join(rows, "\n")+"\n")
			code, out, stderr := runTL(t, e, "--wait", "tk done", "--q", "50", path)
			if code != 0 || out != "5000\n" || !strings.Contains(stderr, "3 wait event(s)") {
				t.Fatalf("zero completion wait = (%d, %q, %q), want output-time 5000ms", code, out, stderr)
			}
		})
	}
}

func TestWaitCodexZeroCompletionDoesNotStealNextSameCommand(t *testing.T) {
	for _, end := range noEnds {
		t.Run(strconv.FormatInt(end, 10), func(t *testing.T) {
			e := fakeHome(t)
			rows := []string{`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"synthetic"}}`}
			for i := range 3 {
				a := time.Date(2026, 10, 25, 10, i, 1, 0, time.UTC)
				b := a.Add(5500 * time.Millisecond)
				rows = append(rows,
					fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"a%d","name":"exec_command","arguments":"{\"cmd\":\"tk done x\"}"}}`, a.Format(time.RFC3339Nano), i),
					fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","command":["/bin/bash","-lc","tk done x"],"exit_code":0}}}`, a.UnixMilli(), end),
					fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call_output","call_id":"a%d","output":"ok"}}`, a.Add(5*time.Second).Format(time.RFC3339Nano), i),
					fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"b%d","name":"exec_command","arguments":"{\"cmd\":\"tk done x\"}"}}`, b.Format(time.RFC3339Nano), i),
					fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","command":["/bin/bash","-lc","tk done x"],"exit_code":0}}}`, b.UnixMilli(), b.Add(20*time.Second).UnixMilli()),
				)
			}
			path := writeWaitTranscript(t, e, "rollout-zero-steal.jsonl", strings.Join(rows, "\n")+"\n")
			code, out, stderr := runTL(t, e, "--wait", "tk done", "--q", "50", path)
			if code != 0 || out != "5000\n" || !strings.Contains(stderr, "3 wait event(s)") {
				t.Fatalf("zero completion matching = (%d, %q, %q), want 5000ms from each output", code, out, stderr)
			}
		})
	}
}

func TestReportWaitOutputWithoutCache(t *testing.T) {
	var stdout, stderr strings.Builder
	code := reportWaitOutput(result{}, nil, options{q: 50}, &stdout, &stderr)
	if code != 3 || !strings.Contains(stderr.String(), "0 wait event(s)") {
		t.Fatalf("report without cache = (%d, %q, %q), want insufficient-events report", code, stdout.String(), stderr.String())
	}
}

func TestWaitCodexMatchesCommandResultsByText(t *testing.T) {
	e := fakeHome(t)
	base := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
	rows := []string{`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"synthetic"}}`}
	addCall := func(id, code string, at time.Time) {
		rows = append(rows, fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call","call_id":%q,"name":"exec","input":%q}}`, at.Format(time.RFC3339), id, code))
	}
	addOutput := func(id string, at time.Time) {
		rows = append(rows, fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":%q,"output":"ok"}}`, at.Format(time.RFC3339), id))
	}
	addDone := func(command string, started, completed time.Time) {
		rows = append(rows, fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","command":["/bin/bash","-lc",%q],"exit_code":0,"aggregated_output":"ok"}}}`, started.UnixMilli(), completed.UnixMilli(), command))
	}
	addCall("many", `const a = await tools.exec_command({cmd:"tk done alpha"}); const b = await tools.exec_command({cmd:"tk done beta"});`, base)
	addCall("patch", `await tools.apply_patch("patch body");`, base.Add(time.Second))
	addOutput("many", base.Add(2*time.Second))
	addCall("late", `await tools.exec_command({cmd:"tk done delayed"});`, base.Add(3*time.Second))
	addOutput("late", base.Add(4*time.Second))
	addCall("next", `await tools.exec_command({cmd:"tk done next"});`, base.Add(5*time.Second))
	addOutput("next", base.Add(6*time.Second))
	addDone("tk done delayed", base.Add(3*time.Second), base.Add(10*time.Second))
	addDone("tk done next", base.Add(5*time.Second), base.Add(9*time.Second))
	addDone("tk done alpha", base, base.Add(time.Second))
	addDone("tk done beta", base, base.Add(2*time.Second))
	path := writeWaitTranscript(t, e, "rollout-result-matching.jsonl", strings.Join(rows, "\n")+"\n")
	_, waits, _, _, err := (&filter{opts: options{waitProg: "tk", waitSub: "done", roles: map[transcript.Role]bool{transcript.Cmd: true, transcript.Out: true}}}).file(source{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{7 * time.Second, 4 * time.Second}
	if fmt.Sprint(waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
}

func TestWaitCodexDoesNotMatchResultToLaterCall(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	event := codexWaitCall{line: 8, call: "later", text: "tk done same", at: base, out: base.Add(time.Second)}
	result := transcript.CodexCommandResult{Line: 7, Started: base, Command: "tk done same", Completed: base.Add(time.Second)}
	matcher := matchCodexWaitResults([]codexWaitCall{event}, []transcript.CodexCommandResult{result})
	if len(matcher.byEvent) != 0 {
		t.Fatalf("result at line %d matched later call at line %d", result.Line, event.line)
	}
}

func TestWaitCodexRejectsStartAfterOutputAllowance(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	call := codexWaitCall{line: 2, call: "failed-before-exec", text: "tl 0a1b2c3d:350", at: base, out: base.Add(time.Second)}
	result := transcript.CodexCommandResult{Line: 50, Started: base.Add(2500 * time.Millisecond), Completed: base.Add(time.Hour), Command: call.text}
	matcher := matchCodexWaitResults([]codexWaitCall{call}, []transcript.CodexCommandResult{result})
	if len(matcher.byEvent) != 0 {
		t.Fatalf("completion started after the call window matched: %+v", matcher.byEvent)
	}
}

func TestWaitCodexRejectsStartBeforeCallAllowance(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	call := codexWaitCall{line: 2, call: "not-started-yet", text: "tl result", at: base, out: base.Add(time.Second)}
	result := transcript.CodexCommandResult{Line: 4, Started: base.Add(-2500 * time.Millisecond), Completed: base, Command: call.text}
	matcher := matchCodexWaitResults([]codexWaitCall{call}, []transcript.CodexCommandResult{result})
	if len(matcher.byEvent) != 0 {
		t.Fatalf("completion started before the call allowance matched: %+v", matcher.byEvent)
	}
}

func TestWaitCodexRejectsMissingCallStartTime(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	call := codexWaitCall{line: 2, call: "missing-start", text: "tl result", out: base}
	result := transcript.CodexCommandResult{Line: 4, Started: base, Completed: base.Add(time.Second), Command: call.text}
	matcher := matchCodexWaitResults([]codexWaitCall{call}, []transcript.CodexCommandResult{result})
	if len(matcher.byEvent) != 0 {
		t.Fatalf("result matched a call with no start time: %+v", matcher.byEvent)
	}
}

func TestWaitCodexUsesFullCommandPrefixWithinOverlappingWindows(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	calls := []codexWaitCall{
		{line: 2, call: "alpha", text: "tk done alpha", at: base, out: base.Add(10 * time.Second)},
		{line: 4, call: "beta", text: "tk done beta", at: base.Add(time.Second), out: base.Add(11 * time.Second)},
	}
	results := []transcript.CodexCommandResult{
		{Line: 6, Started: base.Add(2 * time.Second), Completed: base.Add(3 * time.Second), Command: "tk done alpha"},
		{Line: 8, Started: base.Add(4 * time.Second), Completed: base.Add(5 * time.Second), Command: "tk done beta"},
	}
	matcher := matchCodexWaitResults(calls, results)
	for _, call := range calls {
		got := matcher.byEvent[codexWaitEventKey{line: call.line, call: call.call, text: call.text}]
		if len(got) != 1 || got[0].command != call.text {
			t.Fatalf("call %q got results %+v", call.call, got)
		}
	}
}

func TestWaitCodexSplitsCommandWordOnTab(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	call := codexWaitCall{line: 2, call: "tab", text: "tk", at: base, out: base.Add(time.Second)}
	result := transcript.CodexCommandResult{Line: 4, Started: base, Completed: base.Add(time.Second), Command: "tk\tdone arg"}
	matcher := matchCodexWaitResults([]codexWaitCall{call}, []transcript.CodexCommandResult{result})
	if len(matcher.byEvent[codexWaitEventKey{line: call.line, call: call.call, text: call.text}]) != 1 {
		t.Fatal("tab-separated command word did not match")
	}
}

func TestWaitCodexTakeConsumesRepeatedResultsInOrder(t *testing.T) {
	key := codexWaitEventKey{line: 2, call: "same", text: "tk run"}
	matcher := codexWaitMatcher{next: map[codexWaitEventKey]int{}, byEvent: map[codexWaitEventKey][]codexWaitResult{
		key: {{command: "first"}, {command: "second"}},
	}}
	for _, want := range []string{"first", "second"} {
		got, ok := matcher.take(key)
		if !ok || got.command != want {
			t.Fatalf("take = (%+v, %t), want %q", got, ok, want)
		}
	}
	if _, ok := matcher.take(key); ok {
		t.Fatal("take returned a result after consuming the list")
	}
}

func TestWaitCodexDoesNotReplaceOutputWithZeroCompletionTime(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	call := codexWaitCall{line: 2, call: "zero-end", text: "tl result", at: base, out: base.Add(time.Second)}
	result := transcript.CodexCommandResult{Line: 4, Started: base, Command: call.text}
	matcher := matchCodexWaitResults([]codexWaitCall{call}, []transcript.CodexCommandResult{result})
	out := cachedWaitEvent{Record: waitrec.Record{Role: transcript.Out, CallID: call.call, Time: base.Add(2 * time.Second)}}
	matcher.applyCached(&out)
	if !out.Time.Equal(base.Add(2 * time.Second)) {
		t.Fatalf("output time = %v, was replaced with zero completion time", out.Time)
	}
}

func TestWaitCodexRequiresCommandStartInsideCallWindow(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	old := codexWaitCall{line: 3, call: "old", text: "tl 0a1b2c3d:350 0a1b2c3d:706", at: base, out: base.Add(2 * time.Hour)}
	newer := codexWaitCall{line: 8, call: "new", text: "tl 0a1b2c3d:350", at: base.Add(90 * time.Minute), out: base.Add(91 * time.Minute)}
	result := transcript.CodexCommandResult{Line: 12, Started: base.Add(30 * time.Minute), Completed: base.Add(90*time.Minute + 800*time.Millisecond), Command: "tl 0a1b2c3d:350 0a1b2c3d:706"}
	matcher := matchCodexWaitResults([]codexWaitCall{old, newer}, []transcript.CodexCommandResult{result})
	if got := len(matcher.byEvent[codexWaitEventKey{line: newer.line, call: newer.call, text: newer.text}]); got != 0 {
		t.Fatalf("late concatenated result was assigned to newer call: %d results", got)
	}
	if got := len(matcher.byEvent[codexWaitEventKey{line: old.line, call: old.call, text: old.text}]); got != 1 {
		t.Fatalf("late result was not kept with its actual call: %d results", got)
	}
}

func TestWaitCodexRejectsCompletionStartedBeforeCall(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	call := codexWaitCall{line: 5, call: "retry", text: "tl 0a1b2c3d:350", at: base.Add(time.Hour), out: base.Add(time.Hour + time.Second)}
	result := transcript.CodexCommandResult{Line: 10, Started: base, Completed: base.Add(time.Second), Command: call.text}
	matcher := matchCodexWaitResults([]codexWaitCall{call}, []transcript.CodexCommandResult{result})
	if len(matcher.byEvent) != 0 {
		t.Fatalf("completion from before call matched: %v", matcher.byEvent)
	}
}

func TestWaitCodexNormalizesQuotedCommandText(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	call := codexWaitCall{line: 2, call: "quoted", text: "  tl 'quoted arg'\\n--flag  ", at: base, out: base.Add(time.Second)}
	result := transcript.CodexCommandResult{Line: 4, Started: base, Completed: base.Add(time.Second), Command: "tl 'quoted arg'\n--flag"}
	matcher := matchCodexWaitResults([]codexWaitCall{call}, []transcript.CodexCommandResult{result})
	if len(matcher.byEvent[codexWaitEventKey{line: call.line, call: call.call, text: call.text}]) != 1 {
		t.Fatal("trimmed command with escaped newline was not matched")
	}
}

func TestWaitCodexChoosesLatestEligibleCallAndRemovesIt(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	cmd := "tl"
	calls := []codexWaitCall{
		{line: 2, call: "first", text: cmd, at: base, out: base.Add(3 * time.Second)},
		{line: 4, call: "second", text: cmd, at: base.Add(time.Second), out: base.Add(4 * time.Second)},
	}
	results := []transcript.CodexCommandResult{
		{Line: 6, Started: base.Add(1500 * time.Millisecond), Completed: base.Add(2 * time.Second), Command: "tl alpha"},
		{Line: 8, Started: base.Add(3500 * time.Millisecond), Completed: base.Add(4 * time.Second), Command: "tl beta"},
	}
	matcher := matchCodexWaitResults(calls, results)
	first := matcher.byEvent[codexWaitEventKey{line: calls[0].line, call: calls[0].call, text: calls[0].text}]
	second := matcher.byEvent[codexWaitEventKey{line: calls[1].line, call: calls[1].call, text: calls[1].text}]
	if len(first) != 1 || !first[0].end.Equal(results[1].Completed) || len(second) != 1 || !second[0].end.Equal(results[0].Completed) {
		t.Fatalf("latest eligible assignment: first=%+v second=%+v", first, second)
	}
}

func TestWaitCodexBreaksSameLineCandidateTieByOrder(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	first := codexWaitCall{line: 2, call: "first", text: "tl tie", at: base, out: base.Add(time.Second)}
	last := codexWaitCall{line: 2, call: "last", text: "tl tie", at: base, out: base.Add(time.Second)}
	result := transcript.CodexCommandResult{Line: 4, Started: base, Completed: base.Add(time.Second), Command: "tl tie"}
	matcher := matchCodexWaitResults([]codexWaitCall{first, last}, []transcript.CodexCommandResult{result})
	if len(matcher.byEvent[codexWaitEventKey{line: last.line, call: last.call, text: last.text}]) != 1 || len(matcher.byEvent[codexWaitEventKey{line: first.line, call: first.call, text: first.text}]) != 0 {
		t.Fatalf("same-line result did not go to the last candidate: %+v", matcher.byEvent)
	}
}

func TestWaitCodexDoesNotIndexAmbiguousOrEmptyCallIDs(t *testing.T) {
	base := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	cmd := "tl same"
	calls := []codexWaitCall{
		{line: 2, call: "parallel", text: cmd, at: base, out: base.Add(time.Second)},
		{line: 3, call: "parallel", text: cmd, at: base, out: base.Add(time.Second)},
		{line: 4, call: "", text: cmd, at: base, out: base.Add(time.Second)},
	}
	results := []transcript.CodexCommandResult{
		{Line: 5, Started: base, Completed: base.Add(time.Second), Command: cmd},
		{Line: 6, Started: base, Completed: base.Add(time.Second), Command: cmd},
		{Line: 7, Started: base, Completed: base.Add(time.Second), Command: cmd},
	}
	matcher := matchCodexWaitResults(calls, results)
	if _, ok := matcher.byCall["parallel"]; ok {
		t.Fatal("multiple completions for a call ID were indexed")
	}
	if _, ok := matcher.byCall[""]; ok {
		t.Fatal("empty call ID was indexed")
	}
}

func TestWaitIgnoresNonShellAndMultipleCodexCommands(t *testing.T) {
	e := fakeHome(t)
	grep := strings.Join([]string{
		`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"grep1","name":"Grep","input":{"pattern":"sub"}}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"grep1","content":"match"}]}}`,
	}, "\n") + "\n"
	grepPath := writeWaitTranscript(t, e, "wait-grep.jsonl", grep)
	code, out, errOut := runTL(t, e, "--wait", "sub", grepPath)
	if code != 3 || out != "" || !strings.Contains(errOut, "0 wait event") {
		t.Errorf("Grep code=%d out=%q stderr=%q", code, out, errOut)
	}

	codeText := `const a = await tools.exec_command({cmd:"tk done one"}); const b = await tools.exec_command({cmd:"tk done two"});`
	codex := strings.Join([]string{
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"synthetic"}}`,
		fmt.Sprintf(`{"timestamp":"2026-10-25T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"exec1","name":"exec","input":%q}}`, codeText),
		`{"timestamp":"2026-10-25T10:00:03Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"exec1","output":"ok"}}`,
	}, "\n") + "\n"
	codexPath := writeWaitTranscript(t, e, "rollout-multiple.jsonl", codex)
	code, out, errOut = runTL(t, e, "--wait", "tk done", codexPath)
	if code != 3 || out != "" || !strings.Contains(errOut, "0 wait event") {
		t.Errorf("multiple commands code=%d out=%q stderr=%q", code, out, errOut)
	}
}

func TestWaitUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"--wait", "tk", "--usage"}, {"--wait", "tk", "--role", "cmd"},
		{"--wait", "tk", "--max", "5"}, {"--q", "50"},
		{"--wait", "tk", "--q", "100"}, {"--wait", "a b c"},
		{"--wait-all", "--wait", "tk"}, {"--wait-all", "--q", "95"}, {"--wait-all", "--grep", "x"},
	} {
		if _, err := parseArgs(args, fakeHome(t).now); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
}

// В памяти трекера — только текущее сообщение: следующее модель пишет, получив все результаты прошлого.
// Вызов без результата не держит своё сообщение после появления следующего.
func TestWaitTrackerKeepsOnlyCurrentMessage(t *testing.T) {
	tr := newWaitTracker(options{waitProg: "worker", waitSub: "run"})
	at := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
	for i, id := range []string{"c1", "c2"} {
		tr.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Cmd, CallID: id, Time: at, Line: i + 1, MessageID: "m1", Who: "Bash", Command: "worker run x"}})
	}
	tr.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Out, CallID: "c1", Time: at.Add(10 * time.Second), Line: 3}})
	tr.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Out, CallID: "c2", Time: at.Add(25 * time.Second), Line: 4}})
	if len(tr.waits) != 2 || tr.waits[1] != 15*time.Second {
		t.Errorf("waits %v, want [10s 15s]", tr.waits)
	}
	tr.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Cmd, CallID: "c3", Time: at.Add(30 * time.Second), Line: 5, MessageID: "m2", Who: "Bash", Command: "worker run y"}})
	if len(tr.messages) != 1 || len(tr.messages["m2"]) != 1 {
		t.Errorf("messages after the next one: %v", tr.messages)
	}
	// Подагент (sidechain) со своим сообщением не сбрасывает сообщение родителя.
	tr.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Cmd, CallID: "s1", Time: at.Add(31 * time.Second), Line: 6, MessageID: "sub", Who: "Bash", Command: "ls", Sidechain: true}})
	if len(tr.messages["m2"]) != 1 {
		t.Errorf("sidechain message dropped the parent one: %v", tr.messages)
	}
}

// Последовательный инструмент без команды (Edit) — предшественник; порядок — по появлению, не по номеру строки.
func TestWaitStartAfterEditAndSameLine(t *testing.T) {
	tr := newWaitTracker(options{waitProg: "worker", waitSub: "run"})
	at := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
	tr.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Cmd, CallID: "e1", Time: at, Line: 7, MessageID: "m1", Who: "Edit"}})
	tr.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Cmd, CallID: "c1", Time: at, Line: 7, MessageID: "m1", Who: "Bash", Command: "worker run x"}})
	tr.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Out, CallID: "e1", Time: at.Add(4 * time.Second), Line: 8}})
	tr.eventCall(cachedWaitEvent{Record: waitrec.Record{Role: transcript.Out, CallID: "c1", Time: at.Add(19 * time.Second), Line: 9}})
	if len(tr.waits) != 1 || tr.waits[0] != 15*time.Second {
		t.Errorf("waits %v, want [15s]: Edit of the same message and line comes first", tr.waits)
	}
}

// A tracker given unparsed events parses a command only for a call that needs it, the command its completion ran, and
// finds what it finds in the events parsed at once.
func TestWaitParsesCommandsOfTheCallsThatNeedThem(t *testing.T) {
	at := func(sec int) time.Time { return time.Date(2026, 10, 25, 10, 0, sec, 0, time.UTC) }
	cmd := func(id, command string, sec int, bg bool) waitrec.Record {
		return waitrec.Record{Role: transcript.Cmd, CallID: id, Line: sec, Time: at(sec), Who: "exec_command", Command: command, BG: bg}
	}
	out := func(id string, sec int) waitrec.Record {
		return waitrec.Record{Role: transcript.Out, CallID: id, Line: sec, Time: at(sec)}
	}
	records := []waitrec.Record{
		cmd("a", "alpha build", 1, false), out("a", 3),
		cmd("b", "beta run", 4, true), out("b", 6), // background: no wait
		cmd("c", "gamma x", 7, false),             // no output yet
		cmd("d", "delta", 8, false), out("d", 12), // its completion ran more
		cmd("e", "alpha build", 13, false), out("e", 14),
	}
	results := []transcript.CodexCommandResult{{Line: 11, Started: at(8), Completed: at(11), Command: "delta run --x"}}
	track := func(events []cachedWaitEvent, parse func(string) ([]cachedShellCall, bool)) []waitSample {
		tracker := newWaitTracker(options{waitAll: true})
		tracker.parse = parse
		for _, event := range events {
			tracker.cachedEvent(event)
		}
		return tracker.waitRows
	}
	var parsed []string
	got := track(waitEventsOf(records, results, nil), func(command string) ([]cachedShellCall, bool) {
		parsed = append(parsed, command)
		return parseWaitCalls(command)
	})
	if want := []string{"alpha build", "delta run --x", "alpha build"}; !slices.Equal(parsed, want) {
		t.Errorf("parsed %q, want %q", parsed, want)
	}
	want := track(waitEventsOf(records, results, parseWaitCalls), nil)
	if fmt.Sprint(got) != fmt.Sprint(want) || len(got) != 3 || got[1].Program != "delta" || got[1].Sub != "run" {
		t.Errorf("waits %+v, parsed at once %+v", got, want)
	}
}

// A command its parser marks invalid is no wait, whatever calls come with the mark: as the calls of the events or
// parsed when the call needs them, for --wait-all and for --wait. A command the shell parser cannot read gives
// no wait either way.
func TestWaitInvalidCommandIsNoWait(t *testing.T) {
	at := func(sec int) time.Time { return time.Date(2026, 10, 25, 10, 0, sec, 0, time.UTC) }
	records := func(command string) []waitrec.Record {
		return []waitrec.Record{
			{Role: transcript.Cmd, CallID: "a", Line: 1, Time: at(1), Who: "exec_command", Command: command},
			{Role: transcript.Out, CallID: "a", Line: 2, Time: at(4)},
		}
	}
	waits := func(opts options, command string, parse func(string) ([]cachedShellCall, bool), lazy bool) int {
		tracker := newWaitTracker(opts)
		events := waitEventsOf(records(command), nil, parse)
		if lazy {
			tracker.parse, events = parse, waitEventsOf(records(command), nil, nil)
		}
		for _, event := range events {
			tracker.cachedEvent(event)
		}
		return len(tracker.waits) + len(tracker.waitRows)
	}
	program := []cachedShellCall{{Name: "alpha", Arg0: "run", HasArg: true}}
	wrappers := []cachedShellCall{{Name: "echo", Arg0: "x", HasArg: true}, {Name: "cat"}}
	for _, tc := range []struct {
		name  string
		opts  options
		calls []cachedShellCall
	}{
		{"all, program", options{waitAll: true}, program},
		{"all, wrappers", options{waitAll: true}, wrappers},
		{"program", options{waitProg: "alpha"}, program},
		{"program and sub", options{waitProg: "alpha", waitSub: "run"}, program},
	} {
		for _, invalid := range []bool{false, true} {
			parse := func(string) ([]cachedShellCall, bool) { return tc.calls, invalid }
			want := 1
			if invalid {
				want = 0
			}
			for _, lazy := range []bool{false, true} {
				if got := waits(tc.opts, "alpha run", parse, lazy); got != want {
					t.Errorf("%s, invalid %v, parsed when needed %v: %d waits, want %d", tc.name, invalid, lazy, got, want)
				}
			}
		}
	}
	for command, want := range map[string]int{"alpha run": 1, `alpha run "unclosed`: 0} {
		for _, opts := range []options{{waitAll: true}, {waitProg: "alpha"}} {
			for _, lazy := range []bool{false, true} {
				if got := waits(opts, command, parseWaitCalls, lazy); got != want {
					t.Errorf("%q, %+v, parsed when needed %v: %d waits, want %d", command, opts, lazy, got, want)
				}
			}
		}
	}
}

// jq and a recursive grep read files on their own: their time is not that of the program beside them.
func TestWaitAllProgramBesideOneThatReadsFiles(t *testing.T) {
	for _, tc := range []struct{ command, program string }{
		{"glint rules | grep -c x", "glint"},
		{"cat f | cut -c1-9; date; J=f; jq -r .a $J | tail | cut -c1-9; glint rules | grep -c x", ""},
		{"jq .a f; glint rules", ""},
		{"jq --arg a b .a f; glint rules", ""},
		{"jq -f prog f; glint rules", ""},
		{"jq .a f --args x; glint rules", ""},
		{"jq .a -- -f; glint rules", ""},
		{"jq -- .a f; glint rules", ""},
		{"glint rules | jq --slurpfile x f .a", ""},
		{"glint rules | jq --rawfile x f .a", ""},
		{"jq --argjson a 1 .a f; glint rules", ""},
		{"grep -rn x .; glint rules", ""},
		{"grep -nr x .; glint rules", ""},
		{"grep -R x .; glint rules", ""},
		{"grep --recursive x .; glint rules", ""},
		{"grep --dereference-recursive x .; glint rules", ""},
		// they read what is given to them
		{"glint rules | jq .a", "glint"},
		{"glint rules | jq -r --arg a b --argjson c 1 .a", "glint"},
		{"glint rules | jq -L lib --indent 2 .a", "glint"},
		{"glint rules | jq -rL lib .a", "glint"},
		{"glint rules | jq --library-path lib .a", "glint"},
		{"glint rules | jq -r -- .a", "glint"},
		{"glint rules | jq -f prog", "glint"},
		{"jq -n .a f; glint rules", "glint"},
		{"jq --null-input .a f; glint rules", "glint"},
		{"jq .a --args f; glint rules", "glint"},
		{"jq .a --jsonargs 1; glint rules", "glint"},
		{"jq .a --args=f; glint rules", "glint"},
		{"jq -nr .a f; glint rules", "glint"},
		{"jq -n .a -- f; glint rules", "glint"},
		{"jq -n inputs f; glint rules", ""},
		{"jq -n '[inputs.a]' f; glint rules", ""},
		{"jq -nf prog f; glint rules", ""},
		{"jq -Ljson .a f; glint rules", ""},
		{"jq -s . - f; glint rules", ""},
		{"jq . - -; glint rules", "glint"},
		{"jq --arg x --args . f --args y; glint rules", ""},
		{"jq --args -s . f; glint rules", "glint"},
		{"jq . --args f --slurpfile x g; glint rules", ""},
		{"jq -L json .a f; glint rules", ""},
		{"glint rules | jq -n --slurpfile x f '$x'", ""},
		{"glint rules | jq .a --args b --rawfile x f", ""},
		{"jq .a --args b -- f; glint rules", "glint"},
		{"jq .a f --jsonargs 1; glint rules", ""},
		{"glint rules | jq . -- -", "glint"},
		{"glint rules | jq . -", "glint"},
		{"glint rules | grep --regexp -r", "glint"},
		{"glint rules | grep --regexp=-r", "glint"},
		{"glint rules | grep --max-count 1 x", "glint"},
		{"grep --max-count 1 -r x; glint rules", ""},
		{"glint rules | grep -ier", "glint"},
		{"grep -ie x -r; glint rules", ""},
		{"glint rules | grep -v --color=never error", "glint"},
		{"glint rules | grep -eerror", "glint"},
		{"glint rules | grep -ve -r", "glint"},
		{"glint rules | grep -v -- -r", "glint"},
		{"glint rules | grep -m 1 -r", ""},
		{"glint rules > out; grep -n error out; tail -3 out", "glint"},
		// alone
		{"cd /x && jq .a f", "jq"},
		{"jq .a f | head", "jq"},
		{"cd /x && grep -r x . | sort", "grep"},
	} {
		calls, invalid := parseWaitCalls(tc.command)
		program, _, ok := waitCallDataIdentity(calls, invalid, "", "")
		if !ok {
			program = "" // no row: the command has two programs
		}
		if program != tc.program {
			t.Errorf("%s: %s, want %s", tc.command, program, tc.program)
		}
	}
	for command, want := range map[string]bool{"cat f; head f": true, "jq .a f | head": true, "jq .a f; grep -r x .": false, "jq .a f; glint rules": false} {
		if got := newWaitTracker(options{waitAll: true}).matches(&waitCall{command: command}); got != want {
			t.Errorf("%s is counted: %t", command, got)
		}
	}
	// one call in a loop and out of it: whose time it is cannot be told
	tracker := newWaitTracker(options{waitAll: true})
	tracker.recordLoopExclusion(&waitCall{command: "for f in a b; do jq .a $f; done; jq .a f"})
	if len(tracker.waitRows) != 1 || !tracker.waitRows[0].Excluded {
		t.Errorf("rows of the loop: %v", tracker.waitRows)
	}
	for program, want := range map[string]bool{"jq": true, "glint": false} {
		if got := matchedWaitCommand("jq .a f; "+program+" x", program, ""); got {
			t.Errorf("--wait %s takes a command of two programs", program)
		}
		if got := matchedWaitCommand("jq .a f | head", program, ""); got != want {
			t.Errorf("--wait %s of jq alone: %t", program, got)
		}
	}
}
