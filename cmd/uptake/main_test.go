package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/shellcmd"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waits"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestLiveUptakeReadsMissingTranscriptFromClickHouse(t *testing.T) {
	if os.Getenv("AKIT_CLICKHOUSE_TEST") != "1" {
		t.Skip("set AKIT_CLICKHOUSE_TEST=1 to run against a local ClickHouse server")
	}
	base := os.Getenv("AKIT_CLICKHOUSE_URL")
	if base == "" {
		base = "http://127.0.0.1:18123"
	}
	db := fmt.Sprintf("uptake_test_%d", time.Now().UnixNano())
	home := filepath.Join(t.TempDir(), "home")
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	path := filepath.Join(home, ".claude", "projects", "synthetic-project", "session.jsonl")
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	writeCalls := func(path, callID string) {
		writeTranscript(t, path, `{"parentUuid":null,"type":"user","timestamp":"`+at.Format(time.RFC3339)+`","message":{"role":"user","content":"run"}}`+"\n"+
			`{"parentUuid":"a","type":"assistant","timestamp":"`+at.Add(time.Second).Format(time.RFC3339)+`","message":{"role":"assistant","content":[{"type":"tool_use","id":"`+callID+`","name":"Bash","input":{"command":"busy"}}]}}`+"\n"+
			`{"parentUuid":"b","type":"user","timestamp":"`+at.Add(2*time.Second).Format(time.RFC3339)+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"`+callID+`","content":"done"}]}}`+"\n"+
			`{"parentUuid":"b","type":"assistant","timestamp":"`+at.Add(3*time.Second).Format(time.RFC3339)+`","message":{"role":"assistant","content":[{"type":"tool_use","id":"example-call","name":"Bash","input":{"command":"sub A B absent.txt"}}]}}`+"\n"+
			`{"parentUuid":"c","type":"user","timestamp":"`+at.Add(4*time.Second).Format(time.RFC3339)+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"example-call","is_error":true,"content":"sub: open absent.txt: no such file or directory; nothing changed"}]}}`)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	writeCalls(path, "call-main")
	subPath := filepath.Join(home, ".claude", "projects", "synthetic-project", "session", "subagents", "agent-0123456789abcdef.jsonl")
	writeCalls(subPath, "call-sub")
	cleanupDB := func() {
		t.Helper()
		resp, err := http.Post(base+"/", "text/plain", strings.NewReader("DROP DATABASE IF EXISTS "+db+" SYNC"))
		if err != nil {
			t.Logf("drop test database: %v", err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode >= http.StatusBadRequest {
			body, _ := io.ReadAll(resp.Body)
			t.Logf("drop test database: %s: %s", resp.Status, body)
		}
	}
	t.Cleanup(cleanupDB)

	bin := filepath.Join(t.TempDir(), "tlfeed")
	if out, err := exec.Command("go", "build", "-o", bin, "../tlfeed").CombinedOutput(); err != nil {
		t.Fatalf("build tlfeed: %v\n%s", err, out)
	}
	state := t.TempDir()
	cmd := exec.Command(bin, "--once", "--url", base, "--db", db, "--home", home, "--state", "")
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+state, "XDG_STATE_HOME="+state)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tlfeed: %v\n%s", err, out)
	}
	t.Setenv("TL_CLICKHOUSE_URL", base)
	t.Setenv("TL_CLICKHOUSE_DB", db)

	since, until := at.Add(-time.Minute), at.Add(time.Minute)
	run := func(label string) (map[string][]byte, string, string) {
		t.Helper()
		out := filepath.Join(t.TempDir(), label)
		u := newRun(since, until, 20261219, out, home)
		client, err := transcriptdb.NewFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		u.transcriptDB = client
		output, err := captureUptakeOutput(t, func() error { return u.runUptake(since, until) })
		if err != nil {
			t.Fatalf("uptake %s: %v", label, err)
		}
		files := map[string][]byte{}
		entries, err := os.ReadDir(out)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			data, err := os.ReadFile(filepath.Join(out, name))
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			files[name] = data
		}
		return files, out, output
	}
	disk, _, _ := run("disk")
	partialPath := filepath.Join(home, ".claude", "projects", "synthetic-project", "partial-session.jsonl")
	writeCalls(partialPath, "call-partial")
	cmd = exec.Command(bin, "--once", "--url", base, "--db", db, "--home", home, "--state", "")
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+state, "XDG_STATE_HOME="+state)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tlfeed partial transcript: %v\n%s", err, out)
	}
	query := "ALTER TABLE " + db + ".files UPDATE ingested=8 WHERE path='" + partialPath + "' SETTINGS mutations_sync=2"
	resp, err := http.Post(base+"/", "text/plain", strings.NewReader(query))
	if err != nil {
		t.Fatalf("mark partial test transcript: %v", err)
	}
	response, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil || resp.StatusCode >= http.StatusBadRequest {
		t.Fatalf("mark partial test transcript: %s: %s (%v)", resp.Status, response, readErr)
	}
	if err := os.Remove(partialPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(subPath); err != nil {
		t.Fatal(err)
	}
	dbFiles, _, output := run("database")
	if got, want := string(dbFiles["counts.tsv"]), string(disk["counts.tsv"]); got != want {
		t.Errorf("database transcript counts differ from disk: got %q, want %q", got, want)
	}
	if !strings.Contains(string(dbFiles["counts.tsv"]), "claude-main\tbusy\tcalls\t1") || !strings.Contains(string(dbFiles["counts.tsv"]), "claude-sub\tbusy\tcalls\t1") {
		t.Errorf("project or subagent grouping was not retained:\n%s", dbFiles["counts.tsv"])
	}
	for name, want := range disk {
		if name == "report.md" {
			continue
		}
		if got := dbFiles[name]; string(got) != string(want) {
			t.Errorf("%s differs between disk and ClickHouse:\n--- disk ---\n%s\n--- ClickHouse ---\n%s", name, want, got)
		}
	}
	if got := string(dbFiles["skipped-transcripts.tsv"]); !strings.Contains(got, partialPath+"\t") || !strings.Contains(got, "loaded in part") {
		t.Errorf("skipped transcript list does not identify the partial file and reason:\n%s", got)
	}
	if !strings.Contains(output, "Пропущено транскриптов из ClickHouse: 1") {
		t.Errorf("output does not report skipped transcript count:\n%s", output)
	}
	if !strings.Contains(output, "\nТранскриптов: 2\n") {
		t.Errorf("the transcript total does not count the restored ones:\n%s", output)
	}
	if !strings.Contains(output, "Транскриптов из ClickHouse: 2") {
		t.Errorf("output does not report restored transcript count:\n%s", output)
	}
	if !strings.Contains(string(dbFiles["report.md"]), "Пропущено записей ClickHouse: 1") || !strings.Contains(string(dbFiles["report.md"]), "[skipped-transcripts.tsv](skipped-transcripts.tsv)") {
		t.Errorf("report.md does not link the skipped-transcript list:\n%s", dbFiles["report.md"])
	}
	if !strings.Contains(string(dbFiles["examples.tsv"]), path+":4") {
		t.Errorf("examples.tsv does not retain the original transcript path:\n%s", dbFiles["examples.tsv"])
	}
	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "akit-uptake-transcript-") {
			t.Errorf("temporary restored transcript remains after report: %s", entry.Name())
		}
	}
}

func captureUptakeOutput(t *testing.T, run func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	runErr := run()
	_ = w.Close()
	os.Stdout = old
	data, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(data), runErr
}

func TestUptakeDatabaseUnavailableFailsWithoutReport(t *testing.T) {
	home := filepath.Join(t.TempDir(), "empty-home")
	client, err := transcriptdb.New("http://127.0.0.1:1", "uptake_test_unreachable")
	if err != nil {
		t.Fatal(err)
	}
	since, until := time.Now().Add(-time.Hour), time.Now()
	out := filepath.Join(t.TempDir(), "report")
	u := newRun(since, until, 20261219, out, home)
	u.transcriptDB = client
	err = u.runUptake(since, until)
	code, message := uptakeErrorResult(err)
	if code != 1 || !strings.Contains(message, "ClickHouse") || !strings.Contains(message, "files") {
		t.Fatalf("database error result = (%d, %q), want a clear ClickHouse files error", code, message)
	}
	if _, err := os.Stat(filepath.Join(out, "report.md")); !os.IsNotExist(err) {
		t.Fatalf("report.md exists after database failure: %v", err)
	}
}

func TestUptakeAllDiskReportsMatchWithEmptyDatabase(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	path := filepath.Join(home, ".claude", "projects", "synthetic-project", "synthetic-session.jsonl")
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	writeTranscript(t, path, `{"parentUuid":null,"type":"user","timestamp":"`+at.Format(time.RFC3339)+`","message":{"role":"user","content":"synthetic"}}`)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	since, until := at.Add(-time.Minute), at.Add(time.Minute)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer server.Close()
	client, err := transcriptdb.New(server.URL, "uptake_test_empty")
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string, db *transcriptdb.Client) (map[string][]byte, string) {
		t.Helper()
		out := filepath.Join(t.TempDir(), name)
		u := newRun(since, until, 20261219, out, home)
		u.transcriptDB = db
		output, err := captureUptakeOutput(t, func() error { return u.runUptake(since, until) })
		if err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(out)
		if err != nil {
			t.Fatal(err)
		}
		files := make(map[string][]byte, len(entries))
		for _, entry := range entries {
			data, err := os.ReadFile(filepath.Join(out, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			files[entry.Name()] = data
		}
		return files, output
	}
	want, diskOutput := run("disk-only", nil)
	got, databaseOutput := run("empty-database", client)
	if !equalReportFiles(want, got) {
		t.Fatalf("all-disk reports changed with an empty database: disk files %v, database files %v", sortedReportNames(want), sortedReportNames(got))
	}
	if strings.Contains(diskOutput, "Транскриптов из ClickHouse:") || strings.Contains(databaseOutput, "Транскриптов из ClickHouse:") {
		t.Fatalf("output should omit database transcript count when none were restored: disk=%q database=%q", diskOutput, databaseOutput)
	}
	if _, ok := got["skipped-transcripts.tsv"]; ok {
		t.Fatal("all-disk report unexpectedly has skipped-transcripts.tsv")
	}
}

func equalReportFiles(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for name, want := range a {
		if string(b[name]) != string(want) {
			return false
		}
	}
	return true
}

func sortedReportNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func TestUptakeDailyServiceDoesNotExpireWhileQueued(t *testing.T) {
	data, err := os.ReadFile("../../contrib/systemd/uptake-daily.service")
	if err != nil {
		t.Fatal(err)
	}
	section := ""
	lastTimeout := ""
	for raw := range strings.SplitSeq(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line
			continue
		}
		if section == "[Service]" {
			if key, value, ok := strings.Cut(line, "="); ok && key == "TimeoutStartSec" {
				lastTimeout = value
			}
		}
	}
	if lastTimeout != "infinity" {
		t.Fatalf("effective TimeoutStartSec in [Service] = %q, want infinity", lastTimeout)
	}
}

func TestParseUptakeArgs(t *testing.T) {
	now := time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC)
	a, err := parseUptakeArgs([]string{"--since", "2026-10-25T11:00:00Z", "--out=/tmp/out", "--releases", "rel.tsv"}, now)
	if err != nil || a.since.Format(time.RFC3339) != "2026-10-25T11:00:00Z" || !a.until.Equal(now) || a.seed != 20261025 || a.out != "/tmp/out" || a.releases != "rel.tsv" {
		t.Fatalf("parsed %+v, err %v", a, err)
	}
	local, err := parseUptakeArgs([]string{"--since", "31.10 03:00", "--until", "1h", "--releases=r.tsv"}, now)
	if err != nil || local.since.Location() != now.Location() || !local.until.Equal(now.Add(-time.Hour)) || local.releases != "r.tsv" {
		t.Fatalf("timearg forms parsed as %+v, err %v", local, err)
	}
	for _, args := range [][]string{{"--since", "bad"}, {"--since", "2026-11-01T02:00:00Z", "--until", "2026-11-01T02:00:00Z"}, {"--releases"}} {
		if _, err := parseUptakeArgs(args, now); err == nil {
			t.Errorf("parseUptakeArgs(%q) unexpectedly succeeded", args)
		}
	}
}

func TestReleasesEmptyValue(t *testing.T) {
	now := time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC)
	for _, args := range [][]string{{"--releases="}, {"--releases", ""}} {
		if _, err := parseUptakeArgs(args, now); err == nil {
			t.Errorf("empty releases value accepted for %q", args)
		}
	}
}

func TestInputFileErrorsExitTwo(t *testing.T) {
	root := t.TempDir()
	labelsPath := filepath.Join(root, "labels.tsv")
	if err := os.WriteFile(labelsPath, []byte("id\tlabel\nunknown\tmaybe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	labelsRun := newRun(time.Time{}, time.Time{}, 1, filepath.Join(root, "out"), root)
	labelsRun.labelsPath = labelsPath
	labelsRun.pairCandidates = []pairCandidate{{id: "known", pair: "prior"}}
	labelsRun.pairCandidateSample = append(labelsRun.pairCandidateSample, labelsRun.pairCandidates[0])
	labelsRun.labels = map[string]string{}
	labelsErr := labelsRun.readPairLabels()
	assertInputFileExitTwo(t, labelsErr, labelsPath+":2:")

	releasesPath := filepath.Join(root, "releases.tsv")
	if err := os.WriteFile(releasesPath, []byte("busy\tnot-a-date\t2026-11-01T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	releasesRun := newRun(time.Time{}, time.Time{}, 1, filepath.Join(root, "out"), root)
	releasesRun.releasesPath = releasesPath
	_, releasesErr := releasesRun.loadReleases()
	assertInputFileExitTwo(t, releasesErr, releasesPath+":1:")
}

func TestInputFileMissingExitTwo(t *testing.T) {
	root := t.TempDir()
	since := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	missing := filepath.Join(root, "missing.tsv")
	for _, tc := range []struct {
		name string
		set  func(u *run)
		path string
	}{
		{"labels-missing", func(u *run) { u.labelsPath = missing }, missing},
		{"releases-missing", func(u *run) { u.releasesPath = missing }, missing},
		// A directory opens but cannot be read as a file.
		{"labels-unreadable", func(u *run) { u.labelsPath = root }, root},
		{"releases-unreadable", func(u *run) { u.releasesPath = root }, root},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newRun(since, until, 1, filepath.Join(t.TempDir(), "out"), filepath.Join(root, "home"))
			tc.set(u)
			assertInputFileExitTwo(t, u.runUptake(since, until), tc.path)
		})
	}
}

func TestLabelsFormatCheckedBeforeScan(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	since := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	session := filepath.Join(home, ".claude", "projects", "demo", "session.jsonl")
	writeTranscript(t, session, `{"parentUuid":null,"type":"user","timestamp":"2026-10-31T12:00:00Z","message":{"role":"user","content":"run"}}`+"\n"+
		`{"parentUuid":"a","type":"assistant","timestamp":"2026-10-31T12:00:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"p1","name":"Bash","input":{"command":"prior synthetic topic"}}]}}`+"\n"+
		`{"parentUuid":"b","type":"user","timestamp":"2026-10-31T12:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"p1","content":"== совпадения: решения"}]}}`)
	if err := os.Chtimes(session, until, until); err != nil {
		t.Fatal(err)
	}
	labels := filepath.Join(root, "labels.tsv")
	if err := os.WriteFile(labels, []byte("id\tverdict\nprior:x\tyes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "out")
	u := newRun(since, until, 1, out, home)
	u.labelsPath = labels
	assertInputFileExitTwo(t, u.runUptake(since, until), labels+":1:")
	// The transcript holds a prior call: a scan would have recorded its session and the call.
	if len(u.sessionEnds) != 0 || len(u.pairCalls) != 0 {
		t.Fatalf("transcripts were read before the labels format was checked: sessions %d, calls %d", len(u.sessionEnds), len(u.pairCalls))
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("output directory created before the labels check: %v", err)
	}
	// The same transcript is scanned when the labels file is well formed.
	if err := os.WriteFile(labels, []byte("id\tlabel\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	u = newRun(since, until, 1, out, home)
	u.labelsPath = labels
	err := u.runUptake(since, until)
	if len(u.sessionEnds) != 1 || len(u.pairCalls) != 1 {
		t.Fatalf("control run did not scan the transcript: sessions %d, calls %d, err %v", len(u.sessionEnds), len(u.pairCalls), err)
	}
}

func assertInputFileExitTwo(t *testing.T, err error, location string) {
	t.Helper()
	if err == nil {
		t.Fatal("invalid input unexpectedly accepted")
	}
	code, message := uptakeErrorResult(err)
	if code != 2 || !strings.Contains(message, location) || !strings.HasSuffix(message, "(uptake -h for usage)") {
		t.Fatalf("input error result = (%d, %q), want code 2, %q and usage hint", code, message, location)
	}
}

func TestWriteTablesContent(t *testing.T) {
	since := time.Date(2026, 10, 25, 11, 0, 0, 0, time.UTC)
	until := time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC)
	u := newRun(since, until, 20261025, t.TempDir(), t.TempDir())
	u.counts["2026-10-25\tclaude-main\tbusy\tcalls"] = 1
	u.counts["2026-10-25\tclaude-main\tsub\tcalls"] = 1
	u.counts["2026-10-25\tclaude-main\ttl\tcalls"] = 1
	u.counts["2026-10-31\tclaude-main\tbusy\tcrash"] = 1
	u.errorStats["busy\tnew"] = &errorStat{calls: 1, fail: 1}
	u.errorStats["sub\tnew"] = &errorStat{calls: 1, fail: 1, repeat: 1}
	u.errorStats["tl\tnew"] = &errorStat{calls: 1}
	u.tlNewEmptyCount = 1
	u.tlNewEmpty = []example{{kind: "errpair-tl-new", ref: "synthetic:1", reason: "no events"}}
	u.tkPairAdd("tk new", true)
	u.editAttempts = []editAttempt{{tool: "sub", agent: "claude-main", file: "a.go", bytes: 20, success: true}}
	u.examples = []example{{kind: "sub-ok", ref: "synthetic:2", agent: "claude-main", command: "sub", output: "ok"}}
	if err := u.writeTables(); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"counts.tsv":   {"busy\tcalls\t1", "busy\tcrash\t1"},
		"examples.tsv": {"sub-ok\tsynthetic:2"},
		"errors.tsv":   {"busy\tnew\t1\t1"},
		"repeats.tsv":  {"sub\tnew\t1\t1"},
		"tk-pair.tsv":  {"tk new\t1\t1"},
		"tl-empty.tsv": {"new\t1\t1\t0"},
		"sub-cost.tsv": {"sub\t1"},
		"report.md":    {"| busy |", "errors.tsv", "repeats.tsv", "tk-pair.tsv", "tl-empty.tsv", "sub-cost.tsv"},
	}
	for name, fragments := range want {
		data, err := os.ReadFile(filepath.Join(u.outputDir, name))
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range fragments {
			if !strings.Contains(string(data), fragment) {
				t.Errorf("%s missing %q:\n%s", name, fragment, data)
			}
		}
	}
}

func TestSyntheticClaudeAndCodexTranscripts(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	since := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	claude := filepath.Join(home, ".claude", "projects", "demo", "session.jsonl")
	codex := filepath.Join(home, ".local", "state", "worker", "sample", "codex", "sessions", "2026", "10", "31", "rollout-synthetic.jsonl")
	writeTranscript(t, claude, `{"parentUuid":null,"type":"user","timestamp":"2026-10-31T12:00:00Z","message":{"role":"user","content":"run"}}`+"\n"+
		`{"parentUuid":"a","type":"assistant","timestamp":"2026-10-31T12:00:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"b1","name":"Bash","input":{"command":"busy"}}]}}`+"\n"+
		`{"parentUuid":"b","type":"user","timestamp":"2026-10-31T12:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"b1","is_error":true,"content":"busy: synthetic failure"}]}}`)
	writeTranscript(t, codex, `{"timestamp":"2026-10-31T13:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"c1","arguments":"{\"cmd\":\"sub 'old' 'new' file.go\"}"}}`+"\n"+
		`{"timestamp":"2026-10-31T13:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c1","output":"sub: expected 1, found 0"}}`)
	for _, path := range []string{claude, codex} {
		if err := os.Chtimes(path, until, until); err != nil {
			t.Fatal(err)
		}
	}
	u := newRun(since, until, 20261025, filepath.Join(root, "out"), home)
	if err := u.runUptake(since, until); err != nil {
		t.Fatal(err)
	}
	checks := map[string][]string{
		"counts.tsv":   {"busy\tcalls\t1", "sub\tcalls\t1"},
		"errors.tsv":   {"busy\tnew", "sub\tnew"},
		"examples.tsv": {"refusal-sub", "sub 'old' 'new' file.go"},
		"repeats.tsv":  {"sub\tnew"},
		"tk-pair.tsv":  {"tk new"},
		"tl-empty.tsv": {"old\t0\t0\t0"},
		"sub-cost.tsv": {"sub\t0"},
		"report.md":    {"| busy |", "| sub |"},
	}
	for name, fragments := range checks {
		data, err := os.ReadFile(filepath.Join(u.outputDir, name))
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range fragments {
			if !strings.Contains(string(data), fragment) {
				t.Errorf("%s missing %q:\n%s", name, fragment, data)
			}
		}
	}
}

func TestSyntheticMutAndPstopCounts(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	since := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	session := filepath.Join(home, ".claude", "projects", "demo", "session.jsonl")
	writeTranscript(t, session, `{"parentUuid":null,"type":"user","timestamp":"2026-10-31T12:00:00Z","message":{"role":"user","content":"run utilities"}}`+"\n"+
		`{"parentUuid":"a","type":"assistant","timestamp":"2026-10-31T12:00:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"m1","name":"Bash","input":{"command":"mut OLD NEW file.go -- -run TestSynthetic"}}]}}`+"\n"+
		`{"parentUuid":"b","type":"user","timestamp":"2026-10-31T12:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"m1","content":"mut: killed"}]}}`+"\n"+
		`{"parentUuid":"c","type":"assistant","timestamp":"2026-10-31T12:00:03Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"p1","name":"Bash","input":{"command":"pstop"}}]}}`+"\n"+
		`{"parentUuid":"d","type":"user","timestamp":"2026-10-31T12:00:04Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"p1","content":"pstop: stopped 0"}]}}`)
	if err := os.Chtimes(session, until, until); err != nil {
		t.Fatal(err)
	}
	u := newRun(since, until, 20261025, filepath.Join(root, "out"), home)
	if err := u.runUptake(since, until); err != nil {
		t.Fatal(err)
	}
	report, err := os.ReadFile(filepath.Join(u.outputDir, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"mut", "pstop"} {
		if !strings.Contains(string(report), "| "+tool+" |") {
			t.Errorf("report does not include utility row %s:\n%s", tool, report)
		}
		if got := u.countToolCalls(tool); got != 1 {
			t.Errorf("%s call count = %d, want 1", tool, got)
		}
	}
}

func writeTranscript(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWebtextHookLogs(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	logsDir := filepath.Join(home, ".claude", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	since := time.Now().In(time.Local).Truncate(24 * time.Hour)
	until := since.Add(48 * time.Hour)
	line := func(at time.Time, msg, suffix string) string {
		return `time="` + at.In(time.Local).Format("2006-01-02 15:04:05") + `" level=INFO msg="` + msg + `" session=synthetic ` + suffix
	}
	rotated := strings.Join([]string{
		line(since.Add(2*time.Hour), "other message", `event=ignored`),
		line(since.Add(3*time.Hour), "webfetch fallback", `opened=true source=wayback`),
		line(since.Add(4*time.Hour), "webfetch fallback", `opened=false source=""`),
		line(since.Add(5*time.Hour), "webfetch fallback skipped", `event=PostToolUseFailure`),
		line(since.Add(-time.Second), "webfetch fallback", `opened=true source=direct`),
	}, "\n")
	current := line(since.Add(26*time.Hour), "webfetch fallback", `opened=true source=direct`)
	if err := os.WriteFile(filepath.Join(logsDir, "chooks.log.1"), []byte(rotated+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "chooks.log"), []byte(current+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := newRun(since, until, 1, filepath.Join(root, "out"), home)
	if err := u.runUptake(since, until); err != nil {
		t.Fatal(err)
	}
	tsv, err := os.ReadFile(filepath.Join(u.outputDir, "webtext-hook.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"day\topened\tsource\tcount",
		since.Format("2006-01-02") + "\ttrue\twayback\t1",
		since.Format("2006-01-02") + "\tfalse\t\t1",
		since.Format("2006-01-02") + "\tskipped\t\t1",
		since.Add(26*time.Hour).Format("2006-01-02") + "\ttrue\tdirect\t1",
	} {
		if !strings.Contains(string(tsv), want) {
			t.Errorf("webtext-hook.tsv missing %q:\n%s", want, tsv)
		}
	}
	report, err := os.ReadFile(filepath.Join(u.outputDir, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"webtext через хук: открыто 2 из 3 отказов WebFetch (direct 1, wayback 1), пропущено 1",
		"лог покрывает окно с " + since.Add(2*time.Hour).Format("2006-01-02 15:04:05") + ", раньше — нет данных",
		"| webtext |",
	} {
		if !strings.Contains(string(report), want) {
			t.Errorf("report.md missing %q:\n%s", want, report)
		}
	}
}

func TestWebtextHookMissingAndUnreadableLogs(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	since := time.Now().In(time.Local).Add(-time.Hour)
	until := since.Add(time.Hour)
	missing := newRun(since, until, 1, filepath.Join(root, "missing-out"), home)
	if err := missing.runUptake(since, until); err != nil {
		t.Fatalf("missing logs: %v", err)
	}
	report, err := os.ReadFile(filepath.Join(missing.outputDir, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(report), "Отсутствуют файлы лога: chooks.log.1, chooks.log") {
		t.Fatalf("missing log note absent:\n%s", report)
	}
	logsDir := filepath.Join(home, ".claude", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(logsDir, "chooks.log.1"), 0o755); err != nil {
		t.Fatal(err)
	}
	bad := newRun(since, until, 1, filepath.Join(root, "bad-out"), home)
	if err := bad.runUptake(since, until); err == nil {
		t.Fatal("unreadable existing log unexpectedly succeeded")
	}
	if _, err := os.Stat(filepath.Join(bad.outputDir, "report.md")); err != nil {
		t.Fatalf("report not written after log read failure: %v", err)
	}
	if len(bad.hookReadErrors) != 1 {
		t.Fatalf("read errors = %v, want one", bad.hookReadErrors)
	}
}

func TestRunClassifiers(t *testing.T) {
	u := newRun(time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), 1, t.TempDir(), t.TempDir())
	for _, tc := range []struct {
		tool, out string
		code      int
		want      string
	}{
		{"sub", "sub: dry run, would make 2 replacements", 0, "dry-run"},
		{"sub", "sub: 1 replacement in 1 file", 0, "success"},
		{"sub", "expected 1, found 2", 1, "mismatch"},
		{"sub", "expected 1, found 0", 1, "not-found"},
		{"sub", "sub: unknown flag", 2, "error"},
		{"tl", "tl: no events", 1, "no-events"},
		{"tl", "tl: 2 event(s)", 0, "events"},
		{"wfor", "wfor: done in 2s", 0, "done"},
		{"wfor", "wfor: not yet after 2s", 1, "not-yet"},
		{"wfor", "wfor: unknown flag", 2, "error"},
	} {
		if got := u.outcome(tc.tool, tc.out, tc.code); got != tc.want {
			t.Errorf("outcome(%q, %q) = %q, want %q", tc.tool, tc.out, got, tc.want)
		}
	}
	if got := u.eventExitCode(transcript.Event{Result: []byte(`{"exitCode":3}`)}); got != 3 {
		t.Errorf("eventExitCode JSON = %d", got)
	}
	if got := u.eventExitCode(transcript.Event{Text: "Process exited with exit code 4"}); got != 4 {
		t.Errorf("eventExitCode text = %d", got)
	}
	if got := u.eventExitCode(transcript.Event{Raw: []byte(`{"is_error":true}`)}); got != 1 {
		t.Errorf("eventExitCode error = %d", got)
	}
	if got := u.findExitCode([]any{map[string]any{"returnCode": float64(7)}}); got != 7 {
		t.Errorf("findExitCode = %d", got)
	}
	if got, ok := u.findIsError([]byte(`{"nested":[{"is_error":false}]}`)); got || !ok {
		t.Errorf("findIsError = (%t,%t)", got, ok)
	}
	if got, ok := u.callFor(transcript.Event{Who: "Bash", Text: "busy"}, true); got != "busy" || !ok {
		t.Errorf("Claude callFor = (%q,%t)", got, ok)
	}
	if _, ok := u.callFor(transcript.Event{Who: "Read"}, true); ok {
		t.Error("Read accepted as Claude shell")
	}
	for who, want := range map[string]bool{"exec": true, "exec_command": true, "shell": true, "shell_command": true, "local_shell": true, "write_stdin": true, "wait": false} {
		if _, ok := u.callFor(transcript.Event{Who: who}, false); ok != want {
			t.Errorf("Codex callFor %s: %t, want %t", who, ok, want)
		}
	}
	for _, tc := range []struct{ in, want string }{{"", ""}, {"Exit code 1\ntl: no events in range", "tl: no events in range"}, {"other output", ""}} {
		got, ok := u.pureNoEventsOutput(tc.in)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("pureNoEventsOutput(%q) = (%q,%t)", tc.in, got, ok)
		}
	}
	if !u.emptySearchOutput(transcript.Event{Error: true}, "Exit code 1") || u.emptySearchOutput(transcript.Event{}, "text") {
		t.Error("emptySearchOutput classification")
	}
	if !u.sameFiles("a.go", "edit a.go") || u.sameFiles("a.go", "b.go") {
		t.Error("sameFiles classification")
	}
	if got := u.ruleFlags("sub -n 2 'old\\n' file.go"); got == "" {
		t.Error("ruleFlags missed flags")
	}
	if !u.valid(time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)) || u.valid(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) {
		t.Error("window boundary")
	}
}

func TestRunAnalysisHelpers(t *testing.T) {
	home := t.TempDir()
	u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), home)
	if !u.decisionSearch(strings.ToLower(filepath.Join(home, ".claude", "decisions.md"))) || u.decisionSearch(filepath.Join(home, ".claude", "other.md")) {
		t.Error("decisionSearch path")
	}
	if path, old, next, err := u.editRaw(transcript.Event{Raw: []byte(`{"file_path":"a.go","old_string":"x","new_string":"y"}`)}); err != nil || path != "a.go" || old != "x" || next != "y" {
		t.Errorf("editRaw = %q %q %q %v", path, old, next, err)
	}
	if _, _, _, err := u.editRaw(transcript.Event{Raw: []byte("{")}); err == nil {
		t.Error("editRaw accepted invalid JSON")
	}
	u.addRepeat("sub", "new")
	u.addError("sub", "new", 1, "sub: expected 1, found 0", false)
	if u.errorStats["sub\tnew"].repeat != 1 {
		t.Error("addRepeat did not count")
	}
	if !u.commandHasTruncator("cat file | head -n 2") || u.commandHasTruncator("cat file") {
		t.Error("commandHasTruncator")
	}
	if !u.hasTranscriptSearch("rg text ~/.claude/projects/session.jsonl") {
		t.Error("hasTranscriptSearch missed transcript search")
	}
	if got := u.waitOutput(waits.Wait{CallIDs: []string{"a", "b"}}, map[string]transcript.Event{"a": {Text: "first"}, "b": {Text: "second"}}); got != "first\nsecond\n" {
		t.Errorf("waitOutput = %q", got)
	}
	if got := u.sampleReason(example{kind: "habit-anchor"}); got == "" {
		t.Error("sampleReason empty")
	}
	if !u.hasExampleRef([]example{{ref: "a.go:1"}}, "a.go:1") || u.hasExampleRef(nil, "a.go:1") {
		t.Error("hasExampleRef")
	}
	if got := u.utilityHabit("uptime"); len(got) == 0 || got[0] != "busy" {
		t.Errorf("utilityHabit = %v", got)
	}
	if got := u.attributeUtility("busy", "busy", "busy: invalid input", 2, 0); got.code != 2 {
		t.Errorf("single-command attribution = %+v", got)
	}
	if got := u.attributeUtility("busy", "busy; echo x", "busy: invalid input", 2, 0); got.code != -1 {
		t.Errorf("attribution after command chain = %+v", got)
	}
	if got := u.toolFault("busy", "busy: invalid input", 2, "busy", 0); got != "call-error" {
		t.Errorf("toolFault = %q", got)
	}
	if got := u.shellWay(shellcmd.Call{Name: "sed", Args: []string{"-i", "file"}, Raw: "sed -i file"}, ""); got != "sed -i" {
		t.Errorf("shellWay = %q", got)
	}
	searchRun := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), home)
	searchEvents := []transcript.Event{{Line: 1, Role: transcript.User}, {Line: 2, Role: transcript.Cmd, Who: "Bash", Text: "grep x ~/.claude/projects/demo.jsonl"}}
	searchCall := &call{ev: transcript.Event{Line: 40}, command: "tl --since yesterday", agent: "claude-main", tool: "tl", output: "tl: no events"}
	searchRun.recordNewEmptyCall(filepath.Join(home, ".claude", "projects", "demo.jsonl"), searchEvents, nil, searchCall)
	if searchRun.tlNewRetries != 1 {
		t.Error("unmatched line did not retain zero-slot retry sampling")
	}
}

func TestUptakeReviewRegressions(t *testing.T) {
	t.Run("akit panic frame", func(t *testing.T) {
		u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), t.TempDir())
		stack := "panic: unexpected\n\tgithub.com/aiseeq/akit/v2/cmd/sub/run.go:12 +0x1"
		if got := u.toolFault("sub", stack, 2, "sub", 0); got != "crash" {
			t.Fatalf("toolFault = %q, want crash", got)
		}
	})
	t.Run("fractional window boundaries", func(t *testing.T) {
		since := time.Date(2026, 10, 31, 23, 0, 0, 500_000_000, time.UTC)
		until := since.Add(time.Hour)
		u := newRun(since, until, 1, t.TempDir(), t.TempDir())
		parsed, err := parseUptakeArgs([]string{"--since", since.Format(time.RFC3339Nano), "--until", until.Format(time.RFC3339Nano)}, until)
		if err != nil || !parsed.since.Equal(since) || !parsed.until.Equal(until) {
			t.Fatalf("fractional flag parse = (%s, %s, %v)", parsed.since, parsed.until, err)
		}
		if u.valid(since.Add(-250 * time.Millisecond)) {
			t.Fatal("event before since accepted")
		}
		if !u.valid(until.Add(-250 * time.Millisecond)) {
			t.Fatal("event before until rejected")
		}
	})
	t.Run("report counters and ending calendar date", func(t *testing.T) {
		// Use local midnight as the boundary: the event 35 hours earlier is the prior date,
		// while the event 23 hours earlier belongs to the ending date.
		loc := time.Local
		until := time.Date(2026, 11, 1, 23, 30, 0, 0, loc)
		since := until.Add(-72 * time.Hour)
		u := newRun(since, until, 1, t.TempDir(), t.TempDir())
		priorDay := until.Add(-35 * time.Hour).Format("2006-01-02")
		endingDay := until.Add(-23 * time.Hour).Format("2006-01-02")
		u.inc(priorDay, "claude-main", "page-shot", "calls", 1)
		u.inc(endingDay, "claude-main", "page-shot", "calls", 1)
		u.inc(endingDay, "claude-main", "busy", "calls", 1)
		u.inc(endingDay, "claude-main", "busy", "crash", 1)
		u.inc(endingDay, "claude-main", "busy", "killed", 2)
		u.errorStats["busy\tnew"] = &errorStat{calls: 2, fail: 2}
		if err := u.writeReport(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(u.outputDir, "report.md"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, want := range []string{"| утилита | 01.11 / окно |", "| page-shot | 1 / 2 | см. «Пары этапа 2» |", "| busy | 1 / 1 | см. «Пары этапа 2» | не замерено | 1/2 | 2 |"} {
			if !strings.Contains(text, want) {
				t.Errorf("report missing %q:\n%s", want, text)
			}
		}
	})
	t.Run("resultless call is unknown", func(t *testing.T) {
		u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), t.TempDir())
		calls := []call{{ev: transcript.Event{CallID: "missing"}, tool: "sub", command: "sub old new f"}}
		u.resolveCallCodes(calls, map[string]transcript.Event{})
		if calls[0].code != -1 || u.callMetric(calls[0].code) != "exit-unknown" {
			t.Fatalf("resultless call code = %d, metric %q", calls[0].code, u.callMetric(calls[0].code))
		}
		calls[0].ev.Time = time.Now()
		calls[0].agent = "claude-main"
		u.recordOneProcessCall("synthetic.jsonl", nil, nil, calls, 0)
		if u.errorStats["sub\tnew"].unknown != 1 {
			t.Fatal("resultless call not recorded as unknown")
		}
		if err := u.writeErrors(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(u.outputDir, "errors.tsv"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "sub\tnew\t1\t0\t0\t1") {
			t.Fatalf("resultless call not written as unknown: %s", data)
		}
		if err := u.writeCounts(); err != nil {
			t.Fatal(err)
		}
		counts, err := os.ReadFile(filepath.Join(u.outputDir, "counts.tsv"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(counts), "sub\texit-unknown\t1") || strings.Contains(string(counts), "sub\texit-0\t1") {
			t.Fatalf("resultless call not counted as unknown: %s", counts)
		}
	})
	t.Run("generic wait reason", func(t *testing.T) {
		u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), t.TempDir())
		got := u.sampleReason(example{kind: "habit-wait", agent: "codex-terra", day: "2020-01-01"})
		if got != "(г) привычка без видимой причины" {
			t.Fatalf("sampleReason = %q", got)
		}
	})
}

func TestUptakeTranscriptReadProblemsAreReported(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	since := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	bad := filepath.Join(home, ".claude", "projects", "demo", "bad.jsonl")
	writeTranscript(t, bad, "not json")
	good := filepath.Join(home, ".claude", "projects", "demo", "good.jsonl")
	writeTranscript(t, good, `{"parentUuid":null,"type":"user","timestamp":"2026-10-31T12:00:00Z","message":{"role":"user","content":"run"}}`+"\n"+
		`{"parentUuid":"a","type":"assistant","timestamp":"2026-10-31T12:00:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"b1","name":"Bash","input":{"command":"busy"}}]}}`+"\n"+
		`{"parentUuid":"b","type":"user","timestamp":"2026-10-31T12:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"b1","content":"busy: available"}]}}`)
	unread := filepath.Join(home, ".claude", "projects", "demo", "unread.jsonl")
	if err := os.MkdirAll(unread, 0o755); err != nil {
		t.Fatal(err)
	}
	u := newRun(since, until, 1, filepath.Join(root, "out"), home)
	u.process(unread)
	oldStdout := os.Stdout
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writePipe
	runErr := u.runUptake(since, until)
	os.Stdout = oldStdout
	if closeErr := writePipe.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	stdout, readErr := io.ReadAll(readPipe)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if closeErr := readPipe.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if runErr == nil || !strings.Contains(runErr.Error(), "1 unread files, 1 damaged lines") {
		t.Fatalf("runUptake error = %v", runErr)
	}
	if !strings.Contains(string(stdout), "Не прочитано файлов: 1; повреждённых строк: 1") {
		t.Fatalf("stdout missing issue counts: %s", stdout)
	}
	report, readErr := os.ReadFile(filepath.Join(u.outputDir, "report.md"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, want := range []string{"Не прочитано файлов: 1; повреждённых строк: 1", bad, unread} {
		if !strings.Contains(string(report), want) {
			t.Errorf("report missing %q:\n%s", want, report)
		}
	}
	counts, readErr := os.ReadFile(filepath.Join(u.outputDir, "counts.tsv"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(counts), "busy\tcalls\t1") {
		t.Fatalf("valid transcript after read errors was not processed: %s", counts)
	}
}

// Чужая строка лога хуков в другом формате — не повреждение; пустой старый файл не прячет покрытие нового;
// повреждённая строка самого хука webtext — ошибка с местом.
func TestWebtextHookForeignLinesAndEmptyRotation(t *testing.T) {
	since := time.Now().In(time.Local).Truncate(24 * time.Hour)
	until := since.Add(48 * time.Hour)
	at := since.Add(-time.Hour).In(time.Local).Format("2006-01-02 15:04:05")
	write := func(current string) (*run, error) {
		root := t.TempDir()
		home := filepath.Join(root, "home")
		logsDir := filepath.Join(home, ".claude", "logs")
		if err := os.MkdirAll(logsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logsDir, "chooks.log.1"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logsDir, "chooks.log"), []byte(current), 0o644); err != nil {
			t.Fatal(err)
		}
		u := newRun(since, until, 1, filepath.Join(root, "out"), home)
		return u, u.runUptake(since, until)
	}
	u, err := write("panic: foreign hook output\n" + `time="` + at + `" level=INFO msg="other" x=1` + "\n")
	if err != nil {
		t.Fatalf("foreign line must not fail the run: %v", err)
	}
	if !u.hookSummary.hasCoverage || u.hookSummary.coverage.Format("2006-01-02 15:04:05") != at {
		t.Errorf("coverage = %v (%v), want %s", u.hookSummary.coverage, u.hookSummary.hasCoverage, at)
	}
	u, err = write(`time="` + at + `" level=INFO msg="webfetch fallback" opened="true` + "\n")
	if err == nil || u.hookBadLines != 1 || !strings.Contains(u.firstHookBad, "chooks.log:1:") {
		t.Errorf("damaged webtext hook line: err=%v bad=%d first=%q", err, u.hookBadLines, u.firstHookBad)
	}
	for _, outcome := range []string{`opened=maybe source=wayback`, `opened=true source=unknown`, `source=direct`} {
		u, err = write(`time="` + at + `" level=INFO msg="webfetch fallback" ` + outcome + "\n")
		if err == nil || u.hookBadLines != 1 {
			t.Errorf("%s: err=%v bad=%d, want a damaged line", outcome, err, u.hookBadLines)
		}
	}
	if _, err = write(`time="` + at + `" level=INFO msg="webfetch fallback statistics" broken` + "\n"); err != nil {
		t.Errorf("another message with the same start must be skipped: %v", err)
	}
	for _, line := range []string{
		`time="` + at + `" level=INFO msg="webfetch fallback`,
		`time="` + at + `" level=INFO msg="webfetch fallback skip`,
		`time="` + at + `" level=INFO msg="webfetch fallback" opened=false source=unknown`,
		`time="` + at + `" level=INFO msg="webfetch fallback"opened=true source=direct`,
		`time="` + at + `" level=INFO msg="webfetch fallback" opened=false`,
	} {
		if u, err = write(line + "\n"); err == nil || u.hookBadLines != 1 {
			t.Errorf("%q: err=%v bad=%d, want a damaged line", line, err, u.hookBadLines)
		}
	}
	later := since.Add(time.Hour).In(time.Local).Format("2006-01-02 15:04:05")
	u, err = write(`time="` + at + `" msg="other" foreign-format` + "\n" + `time="` + later + `" level=INFO msg="other" x=1` + "\n")
	if err != nil || u.hookSummary.coverage.Format("2006-01-02 15:04:05") != at {
		t.Errorf("coverage from a foreign-format first line: err=%v coverage=%v, want %s", err, u.hookSummary.coverage, at)
	}
	long := strings.Repeat("x", 2<<20)
	inWindow := since.Add(time.Hour).In(time.Local).Format("2006-01-02 15:04:05")
	u, err = write(long + "\n" + `time="` + inWindow + `" level=INFO msg="webfetch fallback" opened=true source=direct` + "\n")
	if err != nil || u.hookSummary.opened != 1 {
		t.Errorf("a long foreign line stopped the read: err=%v opened=%d", err, u.hookSummary.opened)
	}
}

func TestUsageNamesEveryFlag(t *testing.T) {
	for _, flag := range []string{"--since", "--until", "--out", "--seed", "--releases", "--labels", "-h, --help"} {
		if !strings.Contains(usage, flag) {
			t.Errorf("usage misses %s", flag)
		}
	}
}

func TestOldSedErrorOwnedOnlyBySingleLastCall(t *testing.T) {
	record := func(cmd string) *errorStat {
		u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), t.TempDir())
		e := transcript.Event{Line: 1, Time: time.Now(), Role: transcript.Cmd, Who: "Bash", Text: cmd, CallID: "call"}
		out := transcript.Event{Text: "synthetic output", Result: []byte(`{"exitCode":1}`)}
		u.scanShellPatterns("synthetic.jsonl", true, nil, 0, e, cmd, "claude-main", map[string]transcript.Event{"call": out}, []transcript.Event{e}, &[]taskWrite{})
		return u.errorStats["sub\tdirect replacements"]
	}
	compound := record("sed -i 's/a/b/' f.go && go test ./...")
	if compound == nil || compound.fail != 0 || compound.unknown != 1 {
		t.Fatalf("compound command: sub/direct replacements = %+v, want unknown", compound)
	}
	single := record("sed -i 's/a/b/' f.go")
	if single == nil || single.fail != 1 || single.unknown != 0 {
		t.Fatalf("single call: sub/direct replacements = %+v, want fail", single)
	}
}

func TestSubHeredocBodyNotDirectEdit(t *testing.T) {
	u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), t.TempDir())
	body := "value.replace(\"a\", \"b\")\npath.write_text(\"x\")\n"
	cmd := "cat > helper.py <<'EOF'\n" + body + "EOF"
	if got := u.habitType(cmd); got == "habit-edit" {
		t.Fatalf("heredoc writer classified as %q", got)
	}
	if u.hasDirectReplace(cmd) || u.shellWays(cmd)[".replace"] {
		t.Fatalf("heredoc body counted as a direct replacement: %v", u.shellWays(cmd))
	}
	py := `python3 -c 'value.replace("a", "b"); path.write_text("x")'`
	if got := u.habitType(py); got != "habit-edit" || !u.hasDirectReplace(py) {
		t.Fatalf("python direct edit = habit %q, ways %v", got, u.shellWays(py))
	}
}

func TestDirectEditInterpreterHeredocScript(t *testing.T) {
	u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), t.TempDir())
	for _, cmd := range []string{
		"python3 - <<'EOF'\nx.replace('a','b'); open(p,'w').write(x)\nEOF",
		"python3 - \"$file\" <<'PY'\nx.replace('a','b'); p.write_text(x)\nPY",
		"python3 <<EOF\nx.replace('a','b'); p.write_text(x)\nEOF",
		"python3 <<'EOF'\nx.replace('a','b'); p.write_text(x)\nEOF",
		`python3 <<< 'x.replace("a","b"); p.write_text(x)'`,
		"node - <<EOF\ns.replace('a','b'); fs.writeFileSync(p,s)\nEOF",
	} {
		if got := u.habitType(cmd); got != "habit-edit" || !u.hasDirectReplace(cmd) || !u.shellWays(cmd)[".replace"] {
			t.Errorf("%q: habit %q, direct=%v ways=%v", cmd, got, u.hasDirectReplace(cmd), u.shellWays(cmd))
		}
	}
	for _, cmd := range []string{
		"cat > x.py <<EOF\nx.replace('a','b'); p.write_text(x)\nEOF",
		"python3 x.py <<EOF\nx.replace('a','b'); p.write_text(x)\nEOF",
	} {
		if u.habitType(cmd) == "habit-edit" || u.hasDirectReplace(cmd) || u.shellWays(cmd)[".replace"] {
			t.Errorf("%q counted heredoc data as a direct edit: habit=%q ways=%v", cmd, u.habitType(cmd), u.shellWays(cmd))
		}
	}
}

func TestSedPerlInPlaceFlagFromArgs(t *testing.T) {
	u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), t.TempDir())
	if got := u.habitType("sed -n 1p '/-item/p' f"); got == "habit-anchor" {
		t.Fatalf("sed script text containing -i classified as %q", got)
	}
	for _, cmd := range []string{"sed -i 's/a/b/' f", "sed -i.bak 's/a/b/' f", "sed --in-place=backup 's/a/b/' f", "sed -Ei 's/a/b/' f", "sed -ni 's/a/b/' f", "perl -pi -e 's/a/b/' f", "perl -i -pe 's/a/b/' f", "perl -pi.bak -e 's/a/b/' f", "perl -i.bak -pe 's/a/b/' f"} {
		if got := u.habitType(cmd); got != "habit-edit" || !u.hasDirectReplace(cmd) {
			t.Errorf("%q: habit %q, direct ways %v", cmd, got, u.shellWays(cmd))
		}
	}
	for _, cmd := range []string{"sed 's/-i/x/' f", "sed -n '/-item/p' f", "perl -ne '/-i/' f"} {
		if got := u.habitType(cmd); got == "habit-edit" || u.hasDirectReplace(cmd) {
			t.Errorf("%q misclassified as direct edit: habit %q, ways %v", cmd, got, u.shellWays(cmd))
		}
	}
}

func TestJqNullInputReadsNothing(t *testing.T) {
	home := t.TempDir()
	u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), home)
	file := filepath.Join(home, ".claude", "projects", "demo", "session.jsonl")
	for _, cmd := range []string{"jq -n '.a' " + file, "jq -cn '{a:1}' " + file, "jq --null-input '.a' " + file} {
		if got := u.habitType(cmd); got == "habit-transcript" || u.hasTranscriptSearch(cmd) {
			t.Errorf("%q classified as transcript search: habit %q ways %v", cmd, got, u.shellWays(cmd))
		}
	}
	for _, cmd := range []string{"jq -n --slurpfile x " + file + " '$x'", "jq -n --rawfile x " + file + " '$x'", "jq -n 'input' " + file, "jq -n 'inputs' " + file} {
		if got := u.habitType(cmd); got != "habit-transcript" || !u.hasTranscriptSearch(cmd) {
			t.Errorf("%q: habit %q, ways %v; want transcript search", cmd, got, u.shellWays(cmd))
		}
	}
}

func TestDirectEditInterpreterVariants(t *testing.T) {
	u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), t.TempDir())
	for _, cmd := range []string{`python -c 'x.replace("a","b"); p.write_text(x)'`, `python3 -c 'x.replace("a","b"); p.write_text(x)'`, `python3.12 -c 'x.replace("a","b"); p.write_text(x)'`, `node -e 'x.replace("a","b"); fs.writeFileSync(p,x)'`, `uv run python3 -c 'x.replace("a","b"); p.write_text(x)'`, `poetry run python3 -c 'x.replace("a","b"); p.write_text(x)'`, `pipx run python3 -c 'x.replace("a","b"); p.write_text(x)'`, `pdm run python3 -c 'x.replace("a","b"); p.write_text(x)'`} {
		if got := u.habitType(cmd); got != "habit-edit" || !u.hasDirectReplace(cmd) {
			calls, _ := shellcmd.Calls(cmd)
			t.Errorf("%q: habit %q, ways %v, calls %#v", cmd, got, u.shellWays(cmd), calls)
		}
	}
	for _, cmd := range []string{"cat > script.py <<'EOF'\nx.replace('a','b'); p.write_text(x)\nEOF", `bash -c 'python3 -c "x.replace(\"a\",\"b\"); p.write_text(x)"'`} {
		if (u.habitType(cmd) == "habit-edit") != strings.HasPrefix(cmd, "bash -c") {
			t.Errorf("%q has unexpected direct edit habit %q", cmd, u.habitType(cmd))
		}
	}
}

func TestTranscriptSearchOnePredicate(t *testing.T) {
	home := t.TempDir()
	u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), home)
	file := filepath.Join(home, ".claude", "projects", "demo", "session.jsonl")
	cmd := "jq -n '.a' " + file
	if got := u.habitType(cmd); got == "habit-transcript" || slices.Contains(u.utilityHabit(cmd), "tl") || u.hasTranscriptSearch(cmd) {
		t.Errorf("%q disagrees across predicates: habit=%q utility=%v search=%v", cmd, got, u.utilityHabit(cmd), u.hasTranscriptSearch(cmd))
	}
	cmd = "jq --arg v -n '.a' " + file
	if got := u.habitType(cmd); got != "habit-transcript" || !slices.Contains(u.utilityHabit(cmd), "tl") || !u.hasTranscriptSearch(cmd) {
		t.Errorf("option value should not act as -n: habit=%q utility=%v search=%v", got, u.utilityHabit(cmd), u.hasTranscriptSearch(cmd))
	}
	cmd = "jq -n --slurpfile x " + file + " '$x'"
	if got := u.habitType(cmd); got != "habit-transcript" || !slices.Contains(u.utilityHabit(cmd), "tl") || !u.hasTranscriptSearch(cmd) {
		t.Errorf("%q disagrees across predicates: habit=%q utility=%v search=%v", cmd, got, u.utilityHabit(cmd), u.hasTranscriptSearch(cmd))
	}
}

func TestJqBuildingJsonlNotTranscriptSearch(t *testing.T) {
	home := t.TempDir()
	u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), home)
	built := filepath.Join(home, ".claude", "projects", "demo", "x.jsonl")
	build := "jq -cn --arg type user --arg message hi '{type:$type, message:$message}' > " + built
	if got := u.habitType(build); got == "habit-transcript" {
		t.Fatalf("building jsonl classified as %q", got)
	}
	read := "jq '.message' " + filepath.Join(home, ".claude", "projects", "demo", "session.jsonl")
	if got := u.habitType(read); got != "habit-transcript" {
		t.Fatalf("reading transcript = %q, want habit-transcript", got)
	}
	if !u.shellWays(read)["jq transcript"] {
		t.Fatal("reading transcript not recorded as jq transcript search")
	}
}
