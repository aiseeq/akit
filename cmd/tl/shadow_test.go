package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/internal/buildcode"
	"github.com/aiseeq/akit/internal/dbtest"
	"github.com/aiseeq/akit/transcript"
)

// shadowPidsEnv names a file the repeat started from a test adds its pid to: what the call started is seen.
const shadowPidsEnv = "TL_TEST_SHADOW_PIDS"

// TestMain dispatches detached shadow repeats and helper children before running tests.
func TestMain(m *testing.M) {
	// Сборка go test кода кэшей не несёт; свой на каждый запуск — запись прежнего запуска не читается.
	code := "test-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	buildcode.Wait, buildcode.Reply = code, code
	if spec := os.Getenv("TL_SHADOW_LAUNCH"); spec != "" {
		data, err := os.ReadFile(spec)
		if err != nil {
			os.Exit(exitUsage)
		}
		var shadow shadowSpec
		if err := json.Unmarshal(data, &shadow); err != nil || !holdShadowSlots(shadow) {
			os.Exit(exitUsage)
		}
		if path := os.Getenv(shadowPidsEnv); path != "" {
			if f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600); err == nil {
				_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
				_ = f.Close()
			}
		}
		if os.Getenv("TL_SHADOW_PRIMARY") == backendDB {
			_ = os.Setenv("TL_BACKEND", backendFiles)
		}
		_ = os.Setenv("TL_SHADOW_SLOTS_HELD", "1")
		err = runShadowChild(spec)
		releaseHeldSlots()
		if err != nil {
			os.Exit(exitUsage)
		}
		os.Exit(0)
	}
	if spec := os.Getenv(shadowChildEnv); spec != "" {
		if path := os.Getenv(shadowPidsEnv); path != "" {
			if f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600); err == nil {
				_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
				_ = f.Close()
			}
		}
		if err := runShadowChild(spec); err != nil {
			os.Exit(exitUsage)
		}
		os.Exit(0)
	}
	if os.Getenv("TL_TEST_FALLBACK_CHILD_HELPER") == "1" {
		os.Exit(start(os.Args[1:], time.Now(), os.Stdout, os.Stderr))
	}
	dbtest.Main(m)
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("no %s in 30 s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// shadowCallEnv sets up the environment of a call that answers through backend and repeats every answer: a fresh
// database state of its own and the database at serverURL.
func shadowCallEnv(t *testing.T, e env, serverURL, backend string) {
	t.Helper()
	stateHome := t.TempDir()
	statePath := filepath.Join(stateHome, "akit", "tlfeed", "state.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	stateData, err := json.Marshal(dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: e.home})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, stateData, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("HOME", e.home)
	t.Setenv("TL_CLICKHOUSE_URL", serverURL)
	t.Setenv("TL_BACKEND", backend)
	t.Setenv("TL_SHADOW_RATE", "1")
}

func reverseShadowFromStart(t *testing.T, e env, serverURL string, args []string) shadowRecord {
	t.Helper()
	keepMask(t)
	shadowCallEnv(t, e, serverURL, backendDB)
	var rec shadowRecord
	runs := 0
	old := shadowSpawner
	shadowSpawner = func(specPath, _, _ string) error {
		data, err := os.ReadFile(specPath)
		if err != nil {
			return err
		}
		var spec shadowSpec
		if err := json.Unmarshal(data, &spec); err != nil {
			return err
		}
		if err := removeSpec(specPath); err != nil {
			return err
		}
		rec = shadowRepeat(spec, e.home)
		runs++
		return nil
	}
	t.Cleanup(func() { shadowSpawner = old })
	if code := start(args, e.now, io.Discard, io.Discard); code != 0 {
		t.Fatalf("primary database code=%d", code)
	}
	if runs != 1 {
		t.Fatalf("reverse repeats=%d, want 1", runs)
	}
	return rec
}

func countOf(list []string, name string) int {
	n := 0
	for _, s := range list {
		if s == name {
			n++
		}
	}
	return n
}

func TestShadowCutoffUsesCallTime(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	if got := shadowCutoff(options{}, now); !got.Equal(now) {
		t.Fatalf("default cutoff %v, want call time %v", got, now)
	}
	opts := options{until: now.Add(time.Hour)}
	if got := shadowCutoff(opts, now); !got.Equal(now) {
		t.Fatalf("future --until cutoff %v, want %v", got, now)
	}
	opts.until = now.Add(-time.Second)
	want := opts.until
	if got := shadowCutoff(opts, now); !got.Equal(want) {
		t.Fatalf("earlier --until cutoff %v, want %v", got, want)
	}
}

func TestShadowBoundsUntilAndLoadedLines(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	opts := boundShadowOptions(options{}, now)
	if !opts.until.Equal(now) {
		t.Fatalf("shadow until %v, want call moment %v", opts.until, now)
	}
	opts.until = now.Add(-time.Minute)
	if got := boundShadowOptions(opts, now); !got.until.Equal(now.Add(-time.Minute)) {
		t.Fatalf("explicit earlier until moved: %v", got.until)
	}
	got := filterShadowLines([]string{"/p/a.jsonl:2", "/p/a.jsonl:3"}, map[string]int{"/p/a.jsonl": 2})
	if len(got) != 1 || got[0] != "/p/a.jsonl:2" {
		t.Fatalf("shadow line cap = %v", got)
	}
}

func TestShadowAnswerKeysStopAtCallTime(t *testing.T) {
	cutoff := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	path := "/p/session.jsonl"
	a := &answer{res: &result{hits: []hit{
		{src: source{Path: path}, ev: transcript.Event{Line: 1, Time: cutoff.Add(-time.Second)}},
		{src: source{Path: path}, ev: transcript.Event{Line: 2, Time: cutoff.Add(time.Second)}},
	}}}
	got := answerKeysWithin(a, options{}, cutoff, nil)
	if len(got) != 1 || got[0] != path+":1" {
		t.Fatalf("shadow keys through call time = %v", got)
	}
}

func TestTLShadowREFWithUntilKeepsKeys(t *testing.T) {
	keepMask(t)
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	cutoff := time.Date(2020, 10, 25, 10, 0, 0, 0, time.UTC)
	e.now = cutoff.Add(time.Hour)
	t.Setenv("HOME", e.home)
	t.Setenv("TL_BACKEND", backendFiles)
	t.Setenv("TL_SHADOW_RATE", "1")
	journal := filepath.Join(t.TempDir(), "shadow.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	previousSpawner := shadowSpawner
	shadowSpawner = func(specPath, _, _ string) error {
		go func() { _ = runShadowChild(specPath) }()
		return nil
	}
	t.Cleanup(func() { shadowSpawner = previousSpawner })

	if len(ch.files[0].events) == 0 {
		t.Fatal("fixture has no REF events")
	}
	ref := ch.files[0].events[0].ev.Line
	args := []string{sessionID[:8] + ":" + strconv.Itoa(ref), "--until", cutoff.Format(time.RFC3339)}
	if code := start(args, e.now, io.Discard, io.Discard); code != 0 {
		t.Fatalf("tl REF invocation exit = %d", code)
	}
	waitFor(t, "REF shadow journal", func() bool { return countLines(t, journal) == 1 })
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	var rec shadowRecord
	if err := json.Unmarshal(bytes.TrimSpace(data), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Error != "" || rec.FilesKeys != 1 || rec.DBKeys != 1 || rec.Diff != 0 {
		t.Fatalf("tl REF --until shadow record = %+v, want one key on both paths and no diff", rec)
	}
}

func TestShadowDropsFileKeysPastStoredLines(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	main := paths[0]
	cutoff := time.Now()
	keys := make([]string, 0, len(ch.files[0].events)+1)
	for _, event := range ch.files[0].events {
		keys = append(keys, main+":"+strconv.Itoa(event.ev.Line))
	}
	keys = append(keys, main+":999999")
	spec := shadowSpec{Args: []string{"--role", "all", "--max", "0", main}, Now: cutoff,
		Cutoff: cutoff, Keys: keys}
	rec := shadowRepeat(spec, e.home)
	if rec.Error != "" || rec.Diff != 0 || rec.DBKeys != len(keys)-1 {
		t.Fatalf("shadow repeat = %+v", rec)
	}
}

func TestShadowRepeatsDBThroughFilesWithLineCaps(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	t.Setenv("HOME", e.home)
	main := paths[0]
	args := []string{"--since", "2026-10-01", "--role", "all", main}
	now := time.Now()
	opts, err := parseArgs(args, now)
	if err != nil {
		t.Fatal(err)
	}
	sources, err := resolve(opts, e)
	if err != nil {
		t.Fatal(err)
	}
	res, err := scan(sources, opts, e.home)
	if err != nil {
		t.Fatal(err)
	}
	keys := answerKeys(&answer{res: &res}, opts)
	cutoff := now.Add(time.Minute)
	limits := map[string]int{main: 100000}
	spec := shadowSpec{Args: args, Now: now, Cutoff: cutoff, Keys: keys, Primary: backendDB,
		Limits: limits, PrimaryCode: 0}
	rec := shadowRepeat(spec, e.home)
	if rec.Error != "" || rec.Primary != backendDB || rec.Diff != 0 || rec.FilesKeys != rec.DBKeys || rec.DBS != round3(spec.PrimaryS) || rec.DBCode != spec.PrimaryCode {
		t.Fatalf("database primary repeat: %+v", rec)
	}
	firstLine := 0
	for _, key := range keys {
		_, raw, ok := strings.Cut(key, ":")
		line, parseErr := strconv.Atoi(raw)
		if ok && parseErr == nil && (firstLine == 0 || line < firstLine) {
			firstLine = line
		}
	}
	lateLimits := map[string]int{main: firstLine}
	spec.Keys = filterShadowLines(keys, lateLimits)
	spec.Limits = lateLimits
	rec = shadowRepeat(spec, e.home)
	if rec.Error != "" || rec.Diff != 0 {
		t.Fatalf("event loaded after database answer: %+v", rec)
	}
	// The primary database missed one event inside its captured line boundary.
	spec.Keys = append([]string(nil), keys[1:]...)
	spec.Limits = map[string]int{main: 100000}
	rec = shadowRepeat(spec, e.home)
	if rec.Error != "" || rec.Diff != 1 || len(rec.OnlyFiles) != 1 {
		t.Fatalf("line capped repeat: %+v", rec)
	}
}

func TestShadowAnswerKeysApplyLineCapsToRefs(t *testing.T) {
	opts := options{}
	files := &answer{refs: []hit{{src: source{Path: "/p/a.jsonl"}, ev: transcript.Event{Line: 20}}}}
	db := &answer{refs: []hit{{src: source{Path: "/p/a.jsonl"}, ev: transcript.Event{Line: 20}}}}
	limits := map[string]int{"/p/a.jsonl": 19}
	fileKeys := answerKeysWithin(files, opts, time.Time{}, limits)
	dbKeys := answerKeysWithin(db, opts, time.Time{}, limits)
	diff, onlyFiles, onlyDB := keyDiff(fileKeys, dbKeys)
	if len(fileKeys) != 0 || len(dbKeys) != 0 || diff != 0 || len(onlyFiles) != 0 || len(onlyDB) != 0 {
		t.Fatalf("REF beyond captured line limit: files=%v db=%v", fileKeys, dbKeys)
	}
}

func TestPickShadowSkipsContextForms(t *testing.T) {
	t.Setenv("TL_SHADOW_RATE", "1")
	opts := options{context: 1}
	if pick, err := pickShadow(opts, backendDB); err != nil || pick {
		t.Fatalf("pickShadow(context) = %v, %v; want false, nil", pick, err)
	}
}

func TestDatabaseShadowDropsFilesMissingFromDatabaseLimits(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	loaded := []string{paths[0], paths[2], paths[3]}
	ch := newFakeCH(t, loaded, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	rec := reverseShadowFromStart(t, e, srv.URL, []string{"--all", "--max", "0"})
	if rec.Error != "" || rec.Diff != 0 || len(rec.OnlyFiles) != 0 {
		t.Fatalf("unloaded transcript should not count as a mismatch: %+v", rec)
	}
}

func TestDatabaseShadowREFPastCapturedLineLimitIsIgnored(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	refPath := paths[1]
	ch := newFakeCH(t, paths, map[string]int{refPath: 1})
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ref := sourceFullID(source{Path: refPath, ID: refPath})[:8] + ":20"
	rec := reverseShadowFromStart(t, e, srv.URL, []string{ref})
	if rec.Error != "" || rec.Diff != 0 || len(rec.OnlyDB) != 0 {
		t.Fatalf("REF beyond captured line limit should be ignored: %+v", rec)
	}
}

func TestUsageIsExcludedFromShadowSelection(t *testing.T) {
	t.Setenv("TL_SHADOW_RATE", "1")
	opts, err := parseArgs([]string{"--all", "--usage"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if picked, err := pickShadow(opts, backendDB); err != nil || picked {
		t.Fatalf("usage shadow selection = %v, %v", picked, err)
	}
}

func TestExpectedRetentionFallbackIsMarked(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	e := env{home: t.TempDir(), fallback: &fallbackState{reason: "requested data may predate retained events"}}
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	if !journalFallback(options{originalArgs: []string{"--all"}}, e, 0, time.Second, io.Discard) {
		t.Fatal("fallback was not journaled")
	}
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	var rec shadowRecord
	if err := json.Unmarshal(bytes.TrimSpace(data), &rec); err != nil {
		t.Fatal(err)
	}
	if !rec.Expected {
		t.Fatalf("retention fallback not marked expected: %+v", rec)
	}
}

func TestGraftServiceLinesAreFiltered(t *testing.T) {
	for _, line := range []string{
		"graft: exec: heavy, on this machine: GRAFT_HEAVY=local (--local)\n",
		"graft: exec: waiting for the heavy queue\n",
		"graft: exec: load is above the limit, waiting\n",
		"graft: exec: heavy, admitted after 214.228s\n",
		"graft: exec: moved from /scope/a to /scope/b\n",
		"graft: exec: heavy, moved from /scope/a to /scope/b\n",
		"graft: exec: runnable 6, starting after 17s\n",
	} {
		if !graftServiceLine(line) {
			t.Errorf("graft service line passed through: %q", line)
		}
	}
	if graftServiceLine("graft: exec failed\n") {
		t.Fatal("graft error line was filtered")
	}
}

func TestShadowLauncherPrunesOldResultLocks(t *testing.T) {
	dir := t.TempDir()
	slots := filepath.Join(dir, "slots")
	if err := os.MkdirAll(slots, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(slots, "result-old.lock")
	recent := filepath.Join(slots, "result-recent.lock")
	other := filepath.Join(slots, "other-old.lock")
	directory := filepath.Join(slots, "result-directory.lock")
	for _, path := range []string{old, recent, other} {
		if err := os.WriteFile(path, []byte("done"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(old, now.Add(-25*time.Hour), now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(recent, now.Add(-23*time.Hour), now.Add(-23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(other, now.Add(-25*time.Hour), now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(directory, now.Add(-25*time.Hour), now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "ran")
	oldCommand := shadowCommand
	shadowCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", "echo ran > \"$1\"", "sh", marker)
	}
	t.Cleanup(func() { shadowCommand = oldCommand })
	spec := shadowSpec{Args: []string{"--all"}, Slots: slots}
	specPath, err := writeSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := runShadowLauncher(specPath, filepath.Join(slots, shadowLogName), backendFiles); err != nil {
		t.Fatalf("run shadow launcher: %v", err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("old result marker still exists: %v", err)
	}
	for _, path := range []string{recent, other, directory, marker} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected file %s to remain: %v", filepath.Base(path), err)
		}
	}
}

func TestShadowLauncherContinuesWhenResultPruneFails(t *testing.T) {
	dir := t.TempDir()
	slots := filepath.Join(dir, "slots")
	if err := os.MkdirAll(slots, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(slots, "result-stale.lock")
	if err := os.WriteFile(stale, []byte("done"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	spec := shadowSpec{Args: []string{"--all"}, Slots: slots}
	for _, path := range []string{
		filepath.Join(slots, "form-"+formSlot(spec.Args)+"-0.lock"),
		filepath.Join(slots, "all-0.lock"),
		filepath.Join(slots, shadowLogName),
	} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	specPath, err := writeSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(slots, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(slots, 0o700) })
	marker := filepath.Join(dir, "ran")
	oldCommand := shadowCommand
	shadowCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		if err := os.Chmod(slots, 0o700); err != nil {
			t.Errorf("restore slots permissions: %v", err)
		}
		return exec.CommandContext(ctx, "/bin/sh", "-c", "echo ran > \"$1\"", "sh", marker)
	}
	t.Cleanup(func() { shadowCommand = oldCommand })
	if err := runShadowLauncher(specPath, filepath.Join(slots, shadowLogName), backendFiles); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("run shadow launcher after prune error = %v, want the prune error", err)
	}
	for _, path := range []string{stale, marker} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected path %s to remain: %v", filepath.Base(path), err)
		}
	}
}

func TestShadowLauncherWarnsAfterGraftAdmissionAndWaits(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold) // the queue path
	oldWarnAfter, oldCommand := shadowRepeatWarnAfter, shadowCommand
	shadowRepeatWarnAfter = 50 * time.Millisecond
	dir := t.TempDir()
	routingMarker := filepath.Join(dir, "routing")
	queueMarker := filepath.Join(dir, "queue")
	admittedMarker := filepath.Join(dir, "admitted")
	marker := filepath.Join(dir, "finished")
	shadowCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", "echo 'graft: exec: heavy, on this machine: GRAFT_HEAVY=local (--local)' >&2; : >\"$1\"; sleep .10s; echo 'graft: exec: waiting for the heavy queue' >&2; : >\"$2\"; sleep .10s; echo 'graft: exec: heavy, admitted after 200ms' >&2; : >\"$3\"; sleep .10s; echo done >\"$4\"", "sh", routingMarker, queueMarker, admittedMarker, marker)
	}
	t.Cleanup(func() { shadowRepeatWarnAfter, shadowCommand = oldWarnAfter, oldCommand })
	spec := shadowSpec{Args: []string{"--all"}, Primary: backendDB, Started: time.Now().Add(-time.Hour), Journal: filepath.Join(dir, "journal.jsonl"), Slots: filepath.Join(dir, "slots")}
	if err := os.MkdirAll(spec.Slots, 0o700); err != nil {
		t.Fatal(err)
	}
	specPath, err := writeSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(spec.Slots, shadowLogName)
	done := make(chan error, 1)
	go func() { done <- runShadowLauncher(specPath, logPath, backendDB) }()
	readLog := func() string {
		got, _ := os.ReadFile(logPath)
		return string(got)
	}
	waitForFile := func(path string) {
		t.Helper()
		deadline := time.After(time.Second)
		for {
			if _, err := os.Stat(path); err == nil {
				return
			}
			select {
			case <-deadline:
				t.Fatalf("command did not reach stage %s", path)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	waitForLog := func(contains string) {
		t.Helper()
		deadline := time.After(time.Second)
		for !strings.Contains(readLog(), contains) {
			select {
			case <-deadline:
				t.Fatalf("log did not contain %q: %q", contains, readLog())
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	waitForFile(routingMarker)
	if got := readLog(); strings.Contains(got, "on this machine") {
		t.Fatalf("graft routing line reached errors.log: %q", got)
	}
	waitForFile(queueMarker)
	if got := readLog(); strings.Contains(got, "still running") {
		t.Fatalf("routing notice or queue wait started warning timer: %q", got)
	}
	waitForFile(admittedMarker)
	if got := readLog(); strings.Contains(got, "still running") {
		t.Fatalf("queue wait started warning timer: %q", got)
	}
	waitForLog("still running")
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("long queue or warning stopped the repeat: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("shadow launcher did not finish")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("repeat did not reach its final step: %v", err)
	}
	if got, err := os.ReadFile(logPath); err != nil || !strings.Contains(string(got), "still running") || !strings.Contains(string(got), "waiting") {
		t.Fatalf("long-repeat warning = %q, err=%v", got, err)
	}
	if got := countLines(t, spec.Journal); got != 0 {
		t.Fatalf("warning produced a timeout record: %d", got)
	}
}

func TestShadowRepeatIgnoresPrimaryStartAge(t *testing.T) {
	oldWarnAfter, oldRun := shadowRepeatWarnAfter, shadowRunFiles
	shadowRepeatWarnAfter = time.Second
	shadowRunFiles = func(_ options, _ env, _ io.Writer, _ io.Writer) int { return 0 }
	t.Cleanup(func() { shadowRepeatWarnAfter, shadowRunFiles = oldWarnAfter, oldRun })
	spec := shadowSpec{Args: []string{"--all"}, Primary: backendDB, Started: time.Now().Add(-time.Hour)}
	rec := shadowRepeat(spec, t.TempDir())
	if rec.Error != "" || rec.Diff != 0 {
		t.Fatalf("old primary start incorrectly consumed repeat window: %+v", rec)
	}
}

func TestShadowFilesRepeatRunsPastOldTimeout(t *testing.T) {
	oldWarnAfter, oldRun := shadowRepeatWarnAfter, shadowRunFiles
	shadowRepeatWarnAfter = 20 * time.Millisecond
	blocked := make(chan struct{})
	shadowRunFiles = func(opts options, e env, stdout, stderr io.Writer) int {
		<-blocked
		return 0
	}
	unlock := time.AfterFunc(250*time.Millisecond, func() { close(blocked) })
	t.Cleanup(func() {
		unlock.Stop()
		shadowRepeatWarnAfter, shadowRunFiles = oldWarnAfter, oldRun
	})
	spec := shadowSpec{Args: []string{"--all"}, Primary: backendDB, Started: time.Now()}
	rec := shadowRepeat(spec, t.TempDir())
	if rec.Diff != 0 || rec.Error != "" {
		t.Fatalf("repeat stopped after old timeout: %+v", rec)
	}
}

func TestShadowLauncherHoldsSlotsThroughWarningAndCompletion(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold) // the queue path
	oldWarnAfter, oldCommand := shadowRepeatWarnAfter, shadowCommand
	shadowRepeatWarnAfter = 20 * time.Millisecond
	marker := filepath.Join(t.TempDir(), "backend")
	shadowCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", `echo 'graft: exec: heavy, admitted after 0s' >&2; printf '%s' "$TL_BACKEND" > "$1"; exec sleep 0.12`, "sh", marker)
	}
	t.Cleanup(func() { shadowRepeatWarnAfter, shadowCommand = oldWarnAfter, oldCommand })
	dir := t.TempDir()
	spec := shadowSpec{Args: []string{"--all"}, Primary: backendDB, Started: time.Now(), Journal: filepath.Join(dir, "journal.jsonl"),
		Slots: filepath.Join(dir, "slots")}
	if err := os.MkdirAll(spec.Slots, 0o700); err != nil {
		t.Fatal(err)
	}
	heldMu.Lock()
	heldBefore := len(heldSlots)
	heldMu.Unlock()
	specPath, err := writeSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runShadowLauncher(specPath, slotsLog(specPath), backendDB) }()
	waitFor(t, "shadow repeat slot", func() bool {
		heldMu.Lock()
		held := len(heldSlots) > heldBefore
		heldMu.Unlock()
		got, err := os.ReadFile(marker)
		return held && err == nil && string(got) == backendFiles
	})
	if got, err := os.ReadFile(marker); err != nil || string(got) != backendFiles {
		t.Fatalf("reverse repeat backend = %q, err=%v", got, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if free, err := slotFree(spec.Slots, "all", shadowAll); err != nil || !free {
		t.Fatalf("slot after completed repeat: free=%v err=%v", free, err)
	}
	data, err := os.ReadFile(slotsLog(specPath))
	if err != nil || !strings.Contains(string(data), "still running") {
		t.Fatalf("long-repeat warning = %q, err=%v", data, err)
	}
}

func TestFirstShadowFormIsSelectedAtTinyRate(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("TL_SHADOW_RATE", "0.0001")
	opts := options{originalArgs: []string{"--role", "user", "session-a"}}
	old := shadowRandomFloat
	shadowRandomFloat = func() float64 { return 0.5 }
	t.Cleanup(func() { shadowRandomFloat = old })
	if pick, err := pickShadow(opts, backendDB); err != nil || !pick {
		t.Fatalf("first form pick = %v, %v", pick, err)
	}
	if pick, err := pickShadow(opts, backendDB); err != nil || pick {
		t.Fatalf("second form pick = %v, %v", pick, err)
	}
}

func TestDBUnselectedDoesNotCollectOrQueryShadowFiles(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("HOME", e.home)
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("TL_BACKEND", backendDB)
	t.Setenv("TL_SHADOW_RATE", "0")
	args := []string{"--all", "--max", "0"}
	opts, err := parseArgs(args, e.now)
	if err != nil {
		t.Fatal(err)
	}
	e.backend = backendDB
	prepareShadow(opts, &e, io.Discard)
	if e.collect != nil || e.shadowPicked {
		t.Fatalf("unselected call has shadow collector: collect=%v picked=%v", e.collect, e.shadowPicked)
	}
	if _, ok, err := runOutputDB(opts, e, nil, io.Discard, io.Discard); err != nil || !ok {
		t.Fatal("database did not answer synthetic call")
	}
	if got := countOf(ch.requests(), "shadow_files"); got != 0 {
		t.Fatalf("unselected call queried shadow_files %d times; requests=%v", got, ch.requests())
	}
}

func TestDatabaseAnswerStartsCappedReverseShadow(t *testing.T) {
	keepMask(t)
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	gate := make(chan struct{})
	ch.gate = gate
	ch.gateName = "events"
	ch.eventStarted = make(chan struct{}, 1)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("HOME", e.home)
	stateHome := filepath.Join(dir, "state")
	t.Setenv("XDG_STATE_HOME", stateHome)
	statePath := filepath.Join(stateHome, "akit", "tlfeed", "state.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	stateData, _ := json.Marshal(dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: e.home})
	if err := os.WriteFile(statePath, stateData, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("TL_BACKEND", backendDB)
	t.Setenv("TL_SHADOW_RATE", "1")
	journal := filepath.Join(dir, "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	loadedPath := paths[0]
	appendWhenEventQueryArrives := make(chan error, 1)
	go func() {
		select {
		case <-ch.eventStarted:
		case <-time.After(10 * time.Second):
			appendWhenEventQueryArrives <- errors.New("database did not reach events query")
			close(gate)
			return
		}
		f, err := os.OpenFile(loadedPath, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			_, err = fmt.Fprintln(f, userRecord(e.now.Add(-time.Second).Format(time.RFC3339Nano), "appended while db answers"))
			err = errors.Join(err, f.Close())
		}
		appendWhenEventQueryArrives <- err
		close(gate)
	}()
	oldSpawner := shadowSpawner
	shadowSpawner = func(specPath, _, _ string) error {
		go func() { _ = runShadowChild(specPath) }()
		return nil
	}
	t.Cleanup(func() { shadowSpawner = oldSpawner })
	var stdout, stderr bytes.Buffer
	started := time.Now()
	code := start([]string{"--all", "--max", "0"}, e.now, &stdout, &stderr)
	t.Logf("synthetic database call through completed output: %s", time.Since(started))
	if err := <-appendWhenEventQueryArrives; err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("primary database call code=%d stderr=%s", code, stderr.String())
	}
	waitFor(t, "reverse shadow journal", func() bool { return countLines(t, journal) == 1 })
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	var rec shadowRecord
	if err := json.Unmarshal(bytes.TrimSpace(data), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Primary != backendDB || rec.Diff != 0 || rec.Error != "" {
		t.Fatalf("database reverse shadow record: %+v", rec)
	}
	if countOf(ch.requests(), "shadow_files") != 0 {
		t.Fatalf("database answer issued shadow_files query: %v", ch.requests())
	}
}

func TestFallbackJournalFromStartAtZeroRate(t *testing.T) {
	keepMask(t)
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	ch.fail = map[string]bool{"events": true}
	srv := httptest.NewServer(ch)
	defer srv.Close()
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("HOME", e.home)
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("TL_BACKEND", backendDB)
	t.Setenv("TL_SHADOW_RATE", "0")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	var stderr bytes.Buffer
	start([]string{"--all", "--max", "0"}, e.now, io.Discard, &stderr)
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	var rec shadowRecord
	if err := json.Unmarshal(bytes.TrimSpace(data), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Primary != backendDB || rec.Fallback == "" || rec.Diff != -1 || rec.FilesCode == exitUsage {
		t.Fatalf("fallback record: %+v", rec)
	}
}

func TestFallbackChildDoesNotDuplicateJournalOrWarning(t *testing.T) {
	keepMask(t)
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	ch.fail = map[string]bool{"events": true}
	srv := httptest.NewServer(ch)
	defer srv.Close()
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("HOME", e.home)
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("TL_BACKEND", backendDB)
	t.Setenv("TL_FALLBACK_CHILD", "1")
	t.Setenv("TL_SHADOW_RATE", "0")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	var stderr bytes.Buffer
	start([]string{"--all", "--max", "0"}, e.now, io.Discard, &stderr)
	if countLines(t, journal) != 0 {
		t.Fatal("admission fallback child wrote a duplicate journal row")
	}
	if strings.Contains(stderr.String(), "tl: ") {
		t.Fatalf("admission fallback child repeated warning: %s", stderr.String())
	}
	if got := len(ch.requests()); got != 0 {
		t.Fatalf("admission fallback child queried the database %d times", got)
	}
}

func TestSeenFormsLockWaitsWithoutStderrNoise(t *testing.T) {
	keepMask(t)
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("HOME", e.home)
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("TL_BACKEND", backendDB)
	t.Setenv("TL_SHADOW_RATE", "1")
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	statePath := filepath.Join(state, "akit", "tlfeed", "state.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	stateData, err := json.Marshal(dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: e.home})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, stateData, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(state, "akit", shadowSlotsDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	release, err := takeSlot(filepath.Join(dir, "seen-forms.lock"))
	if err != nil || release == nil {
		t.Fatalf("hold seen-forms lock: %v", err)
	}
	started := make(chan struct{}, 1)
	contended := make(chan struct{}, 1)
	oldContended := shadowLockContended
	shadowLockContended = func() {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case contended <- struct{}{}:
		default:
		}
	}
	t.Cleanup(func() { shadowLockContended = oldContended })
	oldSpawner := shadowSpawner
	shadowSpawner = func(string, string, string) error { return nil }
	t.Cleanup(func() { shadowSpawner = oldSpawner })
	own, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	oldStderr := os.Stderr
	os.Stderr = own
	t.Cleanup(func() { os.Stderr = oldStderr })
	type result struct {
		code   int
		stdout string
		stderr string
	}
	done := make(chan result, 1)
	go func() {
		var stdout, stderr bytes.Buffer
		code := start([]string{"--all", "--max", "0"}, e.now, &stdout, &stderr)
		done <- result{code: code, stdout: stdout.String(), stderr: stderr.String()}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("ordinary invocation did not start waiting for the occupied seen-forms lock")
	}
	select {
	case <-contended:
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("ordinary invocation did not report lock contention to the test")
	}
	release()
	select {
	case got := <-done:
		if got.code != 0 || got.stdout == "" {
			t.Fatalf("ordinary invocation after releasing lock = (%d,%q,%q)", got.code, got.stdout, got.stderr)
		}
		freshness := "tl: данные актуальны на " + freshnessIn(got.stderr) + "\n"
		if strings.ReplaceAll(got.stderr, freshness, "") != "" {
			t.Fatalf("ordinary invocation wrote lock noise to stderr: %q", got.stderr)
		}
		if noise, err := os.ReadFile(own.Name()); err != nil || len(noise) > 0 {
			t.Fatalf("ordinary invocation wrote lock noise to the stderr of the process: %q, %v", noise, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ordinary invocation did not resume after releasing the lock")
	}
}

func TestSeenFormsLockTimeoutSkipsSilently(t *testing.T) {
	keepMask(t)
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("HOME", e.home)
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("TL_BACKEND", backendDB)
	t.Setenv("TL_SHADOW_RATE", "1")
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	statePath := filepath.Join(stateHome, "akit", "tlfeed", "state.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	stateData, err := json.Marshal(dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: e.home})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, stateData, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(stateHome, "akit", shadowSlotsDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	release, err := takeSlot(filepath.Join(dir, "seen-forms.lock"))
	if err != nil || release == nil {
		t.Fatalf("hold seen-forms lock: %v", err)
	}
	defer release()
	releaseTimer := time.AfterFunc(3*time.Second, release)
	defer releaseTimer.Stop()
	oldSpawner := shadowSpawner
	shadowSpawner = func(string, string, string) error { return nil }
	t.Cleanup(func() { shadowSpawner = oldSpawner })
	startedAt := time.Now()
	var stdout, stderr bytes.Buffer
	code := start([]string{"--all", "--max", "0"}, e.now, &stdout, &stderr)
	if code != 0 || stdout.Len() == 0 {
		t.Fatalf("invocation with contended seen-forms lock = (%d,%q,%q)", code, stdout.String(), stderr.String())
	}
	if elapsed := time.Since(startedAt); elapsed < 900*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("seen-forms lock timeout after %s, want about 1s", elapsed)
	}
	freshness := "tl: данные актуальны на " + freshnessIn(stderr.String()) + "\n"
	if strings.ReplaceAll(stderr.String(), freshness, "") != "" {
		t.Fatalf("contended seen-forms lock wrote to stderr: %q", stderr.String())
	}
}

func TestRunShadowChildUsesLauncherHeldSlots(t *testing.T) {
	keepMask(t)
	dir := t.TempDir()
	spec := shadowSpec{Args: []string{"--unknown-shadow-test-flag"}, Primary: backendDB,
		Journal: filepath.Join(dir, "journal.jsonl"), Slots: filepath.Join(dir, "slots")}
	if err := os.MkdirAll(spec.Slots, 0o700); err != nil {
		t.Fatal(err)
	}
	specPath, err := writeSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, slot := range []struct {
		prefix string
		count  int
	}{{"form-" + formSlot(spec.Args), shadowPerForm}, {"all", shadowAll}} {
		for range slot.count {
			held, err := holdSlot(spec.Slots, slot.prefix, slot.count)
			if err != nil {
				t.Fatalf("hold launcher slot: %v", err)
			}
			if !held {
				break
			}
		}
	}
	defer releaseHeldSlots()
	t.Setenv("TL_SHADOW_SLOTS_HELD", "1")
	if err := runShadowChild(specPath); err != nil {
		t.Fatal(err)
	}
	if got := countLines(t, spec.Journal); got != 1 {
		t.Fatalf("repeat with inherited slots wrote %d rows, want 1", got)
	}
}

func TestAdmissionFallbackWritesOneJournalRowAndWarning(t *testing.T) {
	keepMask(t)
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	ch.fail = map[string]bool{"events": true}
	srv := httptest.NewServer(ch)
	defer srv.Close()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	graft := filepath.Join(bin, "graft")
	if err := os.WriteFile(graft, []byte("#!/bin/sh\nshift 4\nTL_TEST_FALLBACK_CHILD_HELPER=1 GRAFT_THREADS=1 exec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldThreshold := heavyThreshold
	heavyThreshold = 0
	t.Cleanup(func() { heavyThreshold = oldThreshold })
	oldThreads, hadThreads := os.LookupEnv("GRAFT_THREADS")
	if err := os.Unsetenv("GRAFT_THREADS"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if hadThreads {
			_ = os.Setenv("GRAFT_THREADS", oldThreads)
		} else {
			_ = os.Unsetenv("GRAFT_THREADS")
		}
	})
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HOME", e.home)
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("TL_BACKEND", backendDB)
	t.Setenv("TL_SHADOW_RATE", "1")
	journal := filepath.Join(dir, "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	var stderr bytes.Buffer
	code := start([]string{"--all", "--max", "0"}, e.now, io.Discard, &stderr)
	if code != 0 {
		t.Fatalf("admission fallback code=%d stderr=%s", code, stderr.String())
	}
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(data), "\n"); count != 1 {
		t.Fatalf("admission fallback journal has %d rows: %s", count, data)
	}
	if got := strings.Count(stderr.String(), "synthetic query failure"); got != 1 {
		t.Fatalf("database fallback warning repeated %d times: %s", got, stderr.String())
	}
	settle, tick := time.NewTimer(300*time.Millisecond), time.NewTicker(10*time.Millisecond)
	defer settle.Stop()
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if count := countLines(t, journal); count != 1 {
				t.Fatalf("fallback admission wrote %d journal rows after child shadows settled, want 1", count)
			}
		case <-settle.C:
			return
		}
	}
}

func TestAdmissionFilesParentKeepsDirectShadow(t *testing.T) {
	keepMask(t)
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	dir := t.TempDir()
	stateHome := filepath.Join(dir, "state")
	statePath := filepath.Join(stateHome, "akit", "tlfeed", "state.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	stateData, err := json.Marshal(dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: e.home})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, stateData, 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	graft := filepath.Join(bin, "graft")
	if err := os.WriteFile(graft, []byte("#!/bin/sh\nshift 4\nTL_TEST_FALLBACK_CHILD_HELPER=1 GRAFT_THREADS=1 exec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldThreshold := heavyThreshold
	heavyThreshold = 0
	t.Cleanup(func() { heavyThreshold = oldThreshold })
	unsetEnv(t, "GRAFT_THREADS")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", e.home)
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("TL_BACKEND", backendFiles)
	t.Setenv("TL_SHADOW_RATE", "1")
	journal := filepath.Join(dir, "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	var stderr bytes.Buffer
	if code := start([]string{"--all", "--max", "0"}, e.now, io.Discard, &stderr); code != 0 {
		t.Fatalf("files admission code=%d stderr=%s", code, stderr.String())
	}
	waitFor(t, "files-parent shadow journal row", func() bool { return countLines(t, journal) == 1 })
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	var rec shadowRecord
	if err := json.Unmarshal(bytes.TrimSpace(data), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Primary != backendFiles || rec.Diff != 0 {
		t.Fatalf("admission child shadow record = %+v, want files primary and equal output", rec)
	}
}

func TestNoLoaderDoesNotWriteFallbackJournal(t *testing.T) {
	keepMask(t)
	e, _, _ := dbCorpus(t)
	state := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akit", "tlfeed", "state.json")
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("HOME", e.home)
	t.Setenv("TL_BACKEND", "")
	t.Setenv("TL_CLICKHOUSE_URL", "http://127.0.0.1:1")
	t.Setenv("TL_SHADOW_RATE", "0")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	start([]string{"--all"}, e.now, io.Discard, io.Discard)
	if countLines(t, journal) != 0 {
		t.Fatal("NoLoader call wrote a fallback journal row")
	}
}

func TestShadowRepeatUsesCallTimeForFileKeys(t *testing.T) {
	keepMask(t)
	previousSpawner := shadowSpawner
	shadowSpawner = func(specPath, _, _ string) error {
		go func() { _ = runShadowChild(specPath) }()
		return nil
	}
	t.Cleanup(func() { shadowSpawner = previousSpawner })
	e, paths, unloaded := dbCorpus(t)
	e.backend = backendFiles
	e.shadowPicked = true
	cutoff := e.now
	file, err := os.OpenFile(paths[0], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	marker := "synthetic cutoff marker"
	_, writeErr := fmt.Fprintln(file, userRecord(cutoff.Add(-time.Second).Format(time.RFC3339Nano), marker))
	if writeErr == nil {
		_, writeErr = fmt.Fprintln(file, userRecord(cutoff.Add(time.Second).Format(time.RFC3339Nano), marker))
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	e.now = cutoff
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("HOME", e.home)
	t.Setenv("TL_BACKEND", backendFiles)
	journal := filepath.Join(t.TempDir(), "shadow.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	statePath := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akit", "tlfeed", "state.json")
	stateData, _ := json.Marshal(dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: e.home})
	if err := os.WriteFile(statePath, stateData, 0o600); err != nil {
		t.Fatal(err)
	}

	args := []string{paths[0], "--grep", marker, "--role", "all"}
	opts, err := parseArgs(args, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	e.now = cutoff
	var answerHits []hit
	for _, event := range ch.files[0].events {
		if strings.Contains(event.ev.Shown(), marker) {
			answerHits = append(answerHits, hit{src: source{Path: paths[0]}, ev: event.ev})
		}
	}
	if len(answerHits) != 2 {
		t.Fatalf("synthetic marker events = %d, want two", len(answerHits))
	}
	a := &answer{filled: true, res: &result{hits: answerHits}}
	shadowAfter(a, opts, e, 0, time.Second, io.Discard)
	waitFor(t, "shadow cutoff journal", func() bool { return countLines(t, journal) == 1 })
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	var rec shadowRecord
	if err := json.Unmarshal(bytes.TrimSpace(data), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Error != "" || rec.Diff != 0 || rec.FilesKeys != rec.DBKeys {
		t.Fatalf("shadow cutoff record = %+v", rec)
	}
}

// The shadow repeats a call answered from files through the database after the answer: the call does not wait
// for it, the repeat writes one journal line with no differences, and no more repeats of one form run at once
// than shadowPerForm — the call does not even start another.
func TestShadowRepeatsThroughDB(t *testing.T) {
	keepMask(t)
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	gate := make(chan struct{})
	ch.gate = gate
	srv := httptest.NewServer(ch)
	defer srv.Close()
	opened := false
	open := func() {
		if !opened {
			opened = true
			close(gate)
		}
	}
	defer open()
	dir := t.TempDir()
	journal, pids := filepath.Join(dir, "shadow.jsonl"), filepath.Join(dir, "pids")
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("HOME", e.home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	statePath := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akit", "tlfeed", "state.json")
	stateData, _ := json.Marshal(dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: e.home})
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, stateData, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	t.Setenv("TL_SHADOW_RATE", "1")
	t.Setenv("TL_BACKEND", backendFiles)
	t.Setenv(shadowPidsEnv, pids)
	args := []string{"--all", "--role", "all", "--grep", "sub", "--max", "0"}
	call := func() string {
		t.Helper()
		done := make(chan string, 1)
		go func() {
			var out, errOut bytes.Buffer
			code := start(args, e.now, &out, &errOut)
			done <- strings.Join([]string{out.String(), errOut.String(), strconv.Itoa(code)}, "\x00")
		}()
		select {
		case got := <-done:
			return got
		case <-time.After(20 * time.Second):
			t.Fatal("the call waits for its repeat through the database")
			return ""
		}
	}
	first := call()
	if !strings.Contains(first, "sub") || strings.Contains(first, "shadow:") {
		t.Fatalf("answer %q", first)
	}
	// the repeat waits at the gate; the call has returned
	waitFor(t, "repeat", func() bool { return countOf(ch.requests(), "files") == 1 })
	if n := countLines(t, journal); n != 0 {
		t.Fatalf("%d journal lines before the repeat got its answer", n)
	}
	call()
	waitFor(t, "second repeat", func() bool { return countOf(ch.requests(), "files") == 2 })
	before := shadowStarts.Load()
	call()
	call()
	if n := shadowStarts.Load() - before; n != 0 {
		t.Errorf("%d repeats started with %d of the form running", n, shadowPerForm)
	}
	open()
	waitFor(t, "journal lines", func() bool { return countLines(t, journal) >= 2 })
	if n := countLines(t, pids); n != 2 {
		t.Errorf("%d repeats ran, want 2", n)
	}
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d journal lines, want 2:\n%s", len(lines), data)
	}
	for _, l := range lines {
		var rec shadowRecord
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		if rec.Diff != 0 || rec.Error != "" || rec.FilesKeys == 0 || rec.DBKeys != rec.FilesKeys || !slices.Equal(rec.Args, args) {
			t.Errorf("record %s", l)
		}
		if !strings.Contains(l, `"diff":0`) {
			t.Errorf("no diff field: %s", l)
		}
	}
}

// Keys appended after the call began are not a difference; others are, counted with their repeats.
func TestShadowKeyDiff(t *testing.T) {
	n, onlyA, onlyB := keyDiff([]string{"/p/a.jsonl:1", "/p/a.jsonl:2", "/p/a.jsonl:2"}, []string{"/p/a.jsonl:2", "/p/a.jsonl:3"})
	if n != 3 || len(onlyA) != 2 || len(onlyB) != 1 || onlyB[0] != "a:3" {
		t.Errorf("%d %q %q", n, onlyA, onlyB)
	}
	opts := options{}
	at := time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC)
	res := &result{hits: []hit{{src: source{Path: "/p/a.jsonl"}}, {src: source{Path: "/p/a.jsonl"}}}}
	res.hits[0].ev.Time, res.hits[0].ev.Line = at, 1
	res.hits[1].ev.Time, res.hits[1].ev.Line = at.Add(time.Minute), 2
	if keys := answerKeys(&answer{res: res}, opts); !slices.Equal(keys, []string{"/p/a.jsonl:1", "/p/a.jsonl:2"}) {
		t.Errorf("keys %q", keys)
	}
}

func TestShadowKeysUseStoredLineLimits(t *testing.T) {
	got := filterShadowLines([]string{"/p/a.jsonl:1", "/p/a.jsonl:2", "/p/a.jsonl:3", "/p/gone.jsonl:1"},
		map[string]int{"/p/a.jsonl": 2})
	want := []string{"/p/a.jsonl:1", "/p/a.jsonl:2"}
	if !slices.Equal(got, want) {
		t.Fatalf("line-limited shadow keys %q, want %q", got, want)
	}
}

// A slot holdSlot took stays held for the life of the process, through garbage collection: the lock is the open
// file's, and a file nothing refers to is closed by the collector.
func TestHoldSlotSurvivesGC(t *testing.T) {
	dir := t.TempDir()
	held, err := holdSlot(dir, "form", 1)
	if err != nil || !held {
		t.Fatalf("holdSlot %v %v", held, err)
	}
	t.Cleanup(func() {
		heldMu.Lock()
		defer heldMu.Unlock()
		for _, release := range heldSlots {
			release()
		}
		heldSlots = nil
	})
	// the collector closes a dropped file from its finalizer goroutine: give it a few turns
	for range 20 {
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
		if free, err := slotFree(dir, "form", 1); err != nil || free {
			t.Fatalf("after GC the held slot is free %v (%v)", free, err)
		}
	}
	if held, err := holdSlot(dir, "form", 1); err != nil || held {
		t.Errorf("a second hold of the only slot %v %v", held, err)
	}
}

// The shadow repeats through the database only what files answered: a call answered by the database (the default)
// is not compared with itself.
func TestPickShadowForBothBackends(t *testing.T) {
	t.Setenv("TL_SHADOW_RATE", "1")
	opts, err := parseArgs([]string{"--all", "--grep", "x"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if pick, err := pickShadow(opts, backendFiles); err != nil || !pick {
		t.Fatalf("files at rate 1: pick=%t err=%v", pick, err)
	}
	if pick, err := pickShadow(opts, backendDB); err != nil || !pick {
		t.Fatalf("database: pick=%t err=%v", pick, err)
	}
}

func TestPickShadowSkipsAggregateForms(t *testing.T) {
	t.Setenv("TL_SHADOW_RATE", "1")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, args := range [][]string{
		{"--all", "--grep", "KEY", "--worktime"},
		{"abcd1234", "--open-questions"},
	} {
		opts, err := parseArgs(args, time.Now())
		if err != nil {
			t.Fatalf("parse %q: %v", args, err)
		}
		if picked, err := pickShadow(opts, backendFiles); err != nil || picked {
			t.Errorf("aggregate form must be excluded from files shadow for %q = %t, %v", args, picked, err)
		}
		if picked, err := pickShadow(opts, backendDB); err != nil || picked {
			t.Errorf("aggregate form must be excluded from database shadow for %q = %t, %v", args, picked, err)
		}
	}
}

func TestFailedFilesAnswerDoesNotStartShadow(t *testing.T) {
	t.Setenv("TL_SHADOW_RATE", "1")
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	args := []string{"deadbeef-nonexistent"}
	opts, err := parseArgs(args, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	old := shadowSpawner
	starts := 0
	shadowSpawner = func(string, string, string) error { starts++; return nil }
	t.Cleanup(func() { shadowSpawner = old })
	e := env{home: t.TempDir(), now: time.Now(), backend: backendFiles, shadowPicked: true}
	statePath := filepath.Join(stateHome, "akit", "tlfeed", "state.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	stateData, _ := json.Marshal(dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: e.home})
	if err := os.WriteFile(statePath, stateData, 0o600); err != nil {
		t.Fatal(err)
	}
	shadowAfter(&answer{filled: false}, opts, e, exitUsage, time.Second, io.Discard)
	if starts != 0 {
		t.Fatalf("failed files call started %d repeats", starts)
	}
}

func TestShadowFormSkipsFlagValues(t *testing.T) {
	if got, want := shadowForm([]string{"--grep", "needle", "--role", "user", "session"}), "--grep\x00--role\x001"; got != want {
		t.Fatalf("shadow form %q, want %q", got, want)
	}
}

// The queued repeat starts in the slots; relative paths of the call are the caller's, so the repeat reads and writes
// them there.
func TestShadowChildGoesBackToTheCallersFolder(t *testing.T) {
	keepMask(t)
	caller, dir := t.TempDir(), t.TempDir()
	spec := shadowSpec{Args: []string{"--unknown-shadow-test-flag"}, Primary: backendDB,
		Journal: "journal.jsonl", Slots: filepath.Join(dir, "slots"), Dir: caller}
	if err := os.MkdirAll(spec.Slots, 0o700); err != nil {
		t.Fatal(err)
	}
	specPath, err := writeSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(spec.Slots)
	t.Setenv("TL_SHADOW_SLOTS_HELD", "")
	if err := runShadowChild(specPath); err != nil {
		t.Fatal(err)
	}
	if got := countLines(t, filepath.Join(caller, spec.Journal)); got != 1 {
		t.Fatalf("repeat wrote %d rows to the caller's journal, want 1", got)
	}
}

// A caller's folder gone by the time the repeat runs does not drop the repeat.
func TestShadowChildRunsWhenTheCallersFolderIsGone(t *testing.T) {
	keepMask(t)
	dir := t.TempDir()
	spec := shadowSpec{Args: []string{"--unknown-shadow-test-flag"}, Primary: backendDB,
		Journal: filepath.Join(dir, "journal.jsonl"), Slots: filepath.Join(dir, "slots"), Dir: filepath.Join(dir, "gone")}
	if err := os.MkdirAll(spec.Slots, 0o700); err != nil {
		t.Fatal(err)
	}
	specPath, err := writeSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(spec.Slots)
	t.Setenv("TL_SHADOW_SLOTS_HELD", "")
	if err := runShadowChild(specPath); err != nil {
		t.Fatal(err)
	}
	if got := countLines(t, spec.Journal); got != 1 {
		t.Fatalf("repeat without the caller's folder wrote %d rows, want 1", got)
	}
}
