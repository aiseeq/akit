package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/replycache"
)

// launchRecorder stubs the repeat command of the launcher and records what it was asked to run.
type launchRecorder struct {
	mu    sync.Mutex
	calls [][]string
}

func (r *launchRecorder) install(t *testing.T) {
	t.Helper()
	old := shadowCommand
	shadowCommand = func(ctx context.Context, program string, args ...string) *exec.Cmd {
		r.mu.Lock()
		r.calls = append(r.calls, append([]string{program}, args...))
		r.mu.Unlock()
		return exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	}
	t.Cleanup(func() { shadowCommand = old })
}

func (r *launchRecorder) runs() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// stubShadowReadSize makes every repeat weigh size bytes.
func stubShadowReadSize(t *testing.T, size int64) {
	t.Helper()
	old := shadowReadSize
	shadowReadSize = func(shadowSpec, string) (int64, error) { return size, nil }
	t.Cleanup(func() { shadowReadSize = old })
}

// fakeGraftOnPath puts an executable graft first on PATH and returns its path.
func fakeGraftOnPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	graft := filepath.Join(dir, "graft")
	if err := os.WriteFile(graft, []byte("#!/bin/sh\n: > \"$(dirname \"$0\")/ran\"\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
	return graft
}

func launchSpec(t *testing.T, slots string, args ...string) (string, shadowSpec) {
	t.Helper()
	spec := shadowSpec{Args: args, Primary: backendDB, Now: time.Now(), Started: time.Now(),
		Journal: filepath.Join(filepath.Dir(slots), "journal.jsonl"), Slots: slots}
	if err := os.MkdirAll(slots, 0o700); err != nil {
		t.Fatal(err)
	}
	path, err := writeSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	return path, spec
}

// at is a clock stopped at t.
func at(t time.Time) func() time.Time { return func() time.Time { return t } }

// slotsLog is the log of the launcher of the spec at specPath: errors.log beside it, in the slots.
func slotsLog(specPath string) string { return filepath.Join(filepath.Dir(specPath), shadowLogName) }

// stderrToFile sends what the process writes to stderr to a file until the test ends and returns how to read it.
func stderrToFile(t *testing.T) func() string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = f
	t.Cleanup(func() {
		os.Stderr = old
		f.Close()
	})
	return func() string {
		data, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
}

// lightRun is the command of a light repeat of exe: at the lowest CPU and disk priority.
func lightRun(t *testing.T, exe string) []string {
	t.Helper()
	if runtime.GOOS != "linux" {
		return []string{exe}
	}
	nice, err := exec.LookPath("nice")
	if err != nil {
		t.Skip(err)
	}
	ionice, err := exec.LookPath("ionice")
	if err != nil {
		t.Skip(err)
	}
	return []string{nice, "-n", "19", ionice, "-c", "3", exe}
}

func TestShadowLauncherRunsLightRepeatWithoutQueue(t *testing.T) {
	fakeGraftOnPath(t)
	stubShadowReadSize(t, heavyThreshold-1)
	var rec launchRecorder
	rec.install(t)
	dir := t.TempDir()
	specPath, _ := launchSpec(t, filepath.Join(dir, "slots"), "--all", "--grep", "x")
	if err := runShadowLauncher(specPath, slotsLog(specPath), backendDB); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rec.runs(), lightRun(t, exe); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("light repeat ran %q, want %q: tl itself without the queue at the lowest priority", got, want)
	}
}

func TestShadowLauncherRunsRepeatItCannotWeighAsLight(t *testing.T) {
	graft := fakeGraftOnPath(t)
	old := shadowReadSize
	shadowReadSize = func(shadowSpec, string) (int64, error) { return 0, errors.New("no such session") }
	t.Cleanup(func() { shadowReadSize = old })
	stderr := stderrToFile(t)
	var rec launchRecorder
	rec.install(t)
	specPath, _ := launchSpec(t, filepath.Join(t.TempDir(), "slots"), "--all", "--grep", "x")
	if err := runShadowLauncher(specPath, slotsLog(specPath), backendDB); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rec.runs(), lightRun(t, exe); len(got) != 1 || !slices.Equal(got[0], want) || got[0][0] == graft {
		t.Fatalf("repeat that could not be weighed ran %q, want the light run %q", got, want)
	}
	if !strings.Contains(stderr(), "weigh the repeat: no such session; run without the queue") {
		t.Fatalf("weighing error not logged: %q", stderr())
	}
}

func TestShadowLauncherQueuesHeavyRepeat(t *testing.T) {
	graft := fakeGraftOnPath(t)
	stubShadowReadSize(t, heavyThreshold)
	var rec launchRecorder
	rec.install(t)
	dir := t.TempDir()
	specPath, _ := launchSpec(t, filepath.Join(dir, "slots"), "--all", "--grep", "x")
	if err := runShadowLauncher(specPath, slotsLog(specPath), backendDB); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{graft, "exec", "--heavy", "--local", "--", exe}
	if got := rec.runs(); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("heavy repeat ran %q, want %q", got, want)
	}
}

func TestHeavyShadowOfOneFormRunsOnceAnHour(t *testing.T) {
	fakeGraftOnPath(t)
	stubShadowReadSize(t, heavyThreshold)
	var rec launchRecorder
	rec.install(t)
	dir := t.TempDir()
	slots := filepath.Join(dir, "slots")
	launch := func(args ...string) string {
		t.Helper()
		specPath, _ := launchSpec(t, slots, args...)
		if err := runShadowLauncher(specPath, slotsLog(specPath), backendDB); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(specPath); !os.IsNotExist(err) {
			t.Fatalf("spec of %q left behind: %v", args, err)
		}
		return specPath
	}
	launch("--all", "--since", "7d", "--grep", "x")
	// the same form with another window, the window given inline or not at all
	launch("--all", "--since", "2026-12-01", "--until", "2026-12-02 10:00", "--grep", "x")
	launch("--all", "--since=3d", "--grep", "x")
	launch("--all", "--grep", "x")
	// another pattern, the flags in another order
	launch("--grep", "y", "--since", "1h", "--all")
	if got := len(rec.runs()); got != 1 {
		t.Fatalf("heavy repeats of one form within the hour = %d, want 1", got)
	}
	launch("--all", "--role", "user", "--grep", "x")
	if got := len(rec.runs()); got != 2 {
		t.Fatalf("a heavy repeat of another form did not run: %d runs", got)
	}
	marks, err := filepath.Glob(filepath.Join(slots, "heavy-*"))
	if err != nil || len(marks) != 2 {
		t.Fatalf("heavy marks %q, err=%v", marks, err)
	}
	if temps, _ := filepath.Glob(filepath.Join(slots, ".heavy-*")); len(temps) != 0 {
		t.Fatalf("mark written through temp files left %q", temps)
	}
	// an hour later the form runs again
	sum := shadowHeavyMark(slots, []string{"--all", "--grep", "x"})
	if err := os.WriteFile(sum, []byte(time.Now().Add(-shadowHeavyEvery-time.Minute).Format(time.RFC3339Nano)), 0o600); err != nil {
		t.Fatal(err)
	}
	launch("--all", "--since", "24h", "--grep", "x")
	if got := len(rec.runs()); got != 3 {
		t.Fatalf("heavy repeat after an hour did not run: %d runs", got)
	}
	data, err := os.ReadFile(sum)
	if err != nil {
		t.Fatal(err)
	}
	if last, err := time.Parse(time.RFC3339Nano, string(data)); err != nil || time.Since(last) > time.Minute {
		t.Fatalf("mark after the run = %q, err=%v", data, err)
	}
}

func TestLightShadowIsNotLimitedByTheHour(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold-1)
	var rec launchRecorder
	rec.install(t)
	dir := t.TempDir()
	slots := filepath.Join(dir, "slots")
	for range 3 {
		specPath, _ := launchSpec(t, slots, "--all", "--grep", "x")
		if err := runShadowLauncher(specPath, slotsLog(specPath), backendDB); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(rec.runs()); got != 3 {
		t.Fatalf("light repeats = %d, want 3", got)
	}
	if marks, _ := filepath.Glob(filepath.Join(slots, "heavy-*")); len(marks) != 0 {
		t.Fatalf("light repeats left heavy marks %q", marks)
	}
}

func TestClaimHeavyShadowPrunesOldMarksOfOtherForms(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := shadowHeavyMark(dir, []string{"--project", "old"})
	if err := os.WriteFile(old, []byte(now.Add(-2*shadowHeavyEvery).Format(time.RFC3339Nano)), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := now.Add(-2 * shadowHeavyEvery)
	if err := os.Chtimes(old, stale, stale); err != nil {
		t.Fatal(err)
	}
	fresh := shadowHeavyMark(dir, []string{"--project", "fresh"})
	if err := os.WriteFile(fresh, []byte(now.Format(time.RFC3339Nano)), 0o600); err != nil {
		t.Fatal(err)
	}
	if due, err := claimHeavyShadow(dir, []string{"--project", "new"}, at(now)); err != nil || !due {
		t.Fatalf("claim = %v, %v", due, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("mark older than the hour kept: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("mark within the hour removed: %v", err)
	}
	if due, err := claimHeavyShadow(dir, []string{"--project", "fresh"}, at(now.Add(time.Minute))); err != nil || due {
		t.Fatalf("claim of a form marked a minute ago = %v, %v", due, err)
	}
}

func TestHeavyShadowSkipIsLogged(t *testing.T) {
	fakeGraftOnPath(t)
	stubShadowReadSize(t, heavyThreshold)
	var rec launchRecorder
	rec.install(t)
	slots := filepath.Join(t.TempDir(), "slots")
	args := []string{"--all", "--grep", "x"}
	if due, err := claimHeavyShadow(slots, args, time.Now); err != nil || !due {
		t.Fatalf("claim = %v, %v", due, err)
	}
	stderr := stderrToFile(t)
	specPath, _ := launchSpec(t, slots, "--all", "--grep", "y")
	if err := runShadowLauncher(specPath, slotsLog(specPath), backendDB); err != nil {
		t.Fatal(err)
	}
	if got := rec.runs(); len(got) != 0 {
		t.Fatalf("heavy repeat ran within the hour: %q", got)
	}
	form := strings.TrimPrefix(filepath.Base(shadowHeavyMark(slots, args)), "heavy-")
	if got := stderr(); !strings.Contains(got, "heavy repeat of form "+form+" skipped: one ran within 1h0m0s") {
		t.Fatalf("skip within the hour not logged: %q", got)
	}
}

func TestShadowHeavyFormIsTheKindOfCall(t *testing.T) {
	base := shadowHeavyForm([]string{"--all", "--grep", "x"})
	for _, args := range [][]string{
		{"--all", "--since", "7d", "--grep", "x"},
		{"--since", "2026-12-01", "--all", "--until", "2026-12-02", "--grep", "x"},
		{"--all", "--since=24h", "--until=12:00", "--grep", "x"},
		{"--all", "--grep", "another pattern"},
		{"--all", "--grep=y"},
		{"--grep", "y", "--all"},
		{"--grep", "--since", "--all"},
		{"--all", "--grep", "x", "--grep", "z"},
	} {
		if got := shadowHeavyForm(args); got != base {
			t.Errorf("form of %q = %q, want %q", args, got, base)
		}
	}
	for _, args := range [][]string{
		{"--all", "--grep", "x", "--role", "user"},
		{"--all", "--codex", "--grep", "x"},
		{"--grep", "x"},
		{"--all", "--raw", "x"},
		{"--all", "--grep", "x", "--max", "0"},
		{"abc12345", "--grep", "x"},
	} {
		if got := shadowHeavyForm(args); got == base {
			t.Errorf("form of %q is the same as of --all --grep x", args)
		}
	}
}

func TestShadowReadSizeWeighsTheRepeatAsAdmission(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	t.Setenv("HOME", e.home)
	unsetEnv(t, "CLAUDE_CODE_SESSION_ID")
	size := func(path string) int64 {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	main, other, sub := paths[0], paths[1], paths[2]
	now := time.Now()
	for _, tc := range []struct {
		args    []string
		want    int64
		wantErr bool
	}{
		{[]string{sessionID[:8] + ":3"}, size(main), false},
		{[]string{sessionID[:8] + ":3", dbOtherSession[:8] + ":4"}, size(main) + size(other), false},
		{[]string{dbOtherSession[:8], "--grep", "needle"}, size(other), false},
		{[]string{dbOtherSession[:8], "--subagents"}, size(other) + size(sub), false},
		{[]string{"--all", "--grep", "needle"}, size(main) + size(other) + size(sub), false},
		{[]string{"--all", "--no-subagents"}, size(main) + size(other), false},
		// sources that cannot be named are read by nobody
		{[]string{"0f0f0f0f:1"}, 0, true},
		{[]string{"0f0f0f0f"}, 0, true},
		{[]string{"--all", "--bogus-flag"}, 0, true},
		{[]string{"--all", "--grep", "("}, 0, true},
	} {
		spec := shadowSpec{Args: tc.args, Now: now, Cutoff: now}
		got, err := shadowReadSize(spec, e.home)
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("shadowReadSize(%q) = %d, %v; want %d, error %t", tc.args, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestShadowChildDoesNotQueueItselfAgain(t *testing.T) {
	graft := fakeGraftOnPath(t)
	unsetEnv(t, "GRAFT_THREADS")
	t.Setenv(shadowChildEnv, "/nonexistent/spec.json")
	oldThreshold := heavyThreshold
	heavyThreshold = 1
	t.Cleanup(func() { heavyThreshold = oldThreshold })
	var stdout, stderr bytes.Buffer
	code, done, err := admitRead(func() int64 { return 1 << 30 }, nil, []string{"--all"}, &stdout, &stderr)
	if code != 0 || done || err != nil {
		t.Fatalf("admitRead in a shadow repeat = (%d, %t, %v), want it to read here; stderr %q", code, done, err, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(graft), "ran")); !os.IsNotExist(err) {
		t.Fatalf("a shadow repeat went to the queue again: %v", err)
	}
}

func TestShadowReferenceWeighDoesNotReadTranscript(t *testing.T) {
	e := reviewHome(t)
	id := "abcdef12-0000-4000-8000-000000000001"
	path := filepath.Join(e.home, ".claude", "projects", "synthetic", id+".jsonl")
	writeWorkFile(t, path, []string{"not a transcript record"})
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := shadowReadSize(shadowSpec{Args: []string{"abcdef12:1"}, Now: e.now}, e.home)
	if err != nil {
		t.Fatalf("weighing reference read the transcript: %v", err)
	}
	if got != info.Size() {
		t.Fatalf("shadowReadSize = %d, want file size %d", got, info.Size())
	}

	codexRoot := filepath.Join(e.home, "external-codex", "sessions")
	writeWorkFile(t, transcript.CodexRootsFile(e.home), []string{codexRoot})
	codexID := "1234abcd-0000-4000-8000-000000000002"
	codexPath := filepath.Join(codexRoot, "2026", "11", "14", "rollout-2026-11-14T08-00-00-"+codexID+".jsonl")
	writeWorkFile(t, codexPath, []string{"not a transcript record either"})
	codexInfo, err := os.Stat(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err = shadowReadSize(shadowSpec{Args: []string{"1234abcd:1"}, Now: e.now}, e.home)
	if err != nil {
		t.Fatalf("weighing Codex reference read the transcript: %v", err)
	}
	if got != codexInfo.Size() {
		t.Fatalf("Codex shadowReadSize = %d, want file size %d", got, codexInfo.Size())
	}
}

func TestShadowLauncherRemovesSpecOfRepeatThatNeverStarted(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold-1)
	old := shadowCommand
	shadowCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		// graft that could not start the repeat: the spec is not read
		return exec.CommandContext(ctx, "/bin/sh", "-c", "echo 'graft: exec: start /proc/self/exe: chdir /gone: no such file or directory' >&2; exit 127")
	}
	t.Cleanup(func() { shadowCommand = old })
	dir := t.TempDir()
	specPath, _ := launchSpec(t, filepath.Join(dir, "slots"), "--all")
	err := runShadowLauncher(specPath, slotsLog(specPath), backendDB)
	if err == nil || !strings.Contains(err.Error(), "127") {
		t.Fatalf("launcher error = %v, want the exit of the repeat", err)
	}
	if _, err := os.Stat(specPath); !os.IsNotExist(err) {
		t.Fatalf("spec of a repeat that never started left behind: %v", err)
	}
}

func TestShadowReadSizeSkipsWhatTheReplyCacheHolds(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	t.Setenv("HOME", e.home)
	now := time.Now()
	opts, err := parseArgs([]string{"--all", "--role", "user"}, now)
	if err != nil {
		t.Fatal(err)
	}
	e.now = now
	sources, err := resolve(opts, e)
	if err != nil {
		t.Fatal(err)
	}
	opts.replyCache = replycache.New()
	if _, err := scan(sources, opts, e.home); err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, path := range paths[:3] {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	cached, err := shadowReadSize(shadowSpec{Args: []string{"--all", "--role", "user"}, Now: now, Cutoff: now}, e.home)
	if err != nil || cached != 0 {
		t.Fatalf("weight of a repeat the reply cache answers = %d, %v; want 0", cached, err)
	}
	read, err := shadowReadSize(shadowSpec{Args: []string{"--all", "--role", "user,agent"}, Now: now, Cutoff: now}, e.home)
	if err != nil || read != total {
		t.Fatalf("weight of a repeat past the reply cache = %d, %v; want %d", read, err, total)
	}
}

func TestShadowReadSizeKeepsToTheCutoff(t *testing.T) {
	e, _, _ := dbCorpus(t)
	t.Setenv("HOME", e.home)
	now := time.Now()
	// the answer was compared up to a moment before every transcript of the corpus began
	cutoff := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	got, err := shadowReadSize(shadowSpec{Args: []string{"--all", "--since", "2026-09-01"}, Now: now, Cutoff: cutoff}, e.home)
	if err != nil || got != 0 {
		t.Fatalf("weight of a repeat bounded before its transcripts = %d, %v; want 0", got, err)
	}
}

func TestHeavyShadowMarkFromTheFutureDoesNotHoldBack(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	args := []string{"--all", "--grep", "x"}
	if err := os.WriteFile(shadowHeavyMark(dir, args), []byte(now.Add(10*time.Minute).Format(time.RFC3339Nano)), 0o600); err != nil {
		t.Fatal(err)
	}
	if due, err := claimHeavyShadow(dir, args, at(now)); err != nil || !due {
		t.Fatalf("claim after a mark from the future = %v, %v; want due", due, err)
	}
}

func TestShadowLauncherTouchesOnlySpecsOfItsSlots(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold-1)
	var rec launchRecorder
	rec.install(t)
	dir := t.TempDir()
	specPath, _ := launchSpec(t, filepath.Join(dir, "slots"), "--all")
	other := filepath.Join(dir, "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	notSpec := filepath.Join(dir, "slots", "notes.json")
	if err := os.WriteFile(notSpec, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ spec, log string }{
		{specPath, filepath.Join(other, shadowLogName)},
		{notSpec, slotsLog(specPath)},
		{specPath, ""},
	} {
		if err := runShadowLauncher(c.spec, c.log, backendDB); err == nil {
			t.Errorf("launcher of %s with log %q ran it", c.spec, c.log)
		}
	}
	for _, path := range []string{specPath, notSpec} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s removed by a launcher it does not belong to: %v", path, err)
		}
	}
	if got := rec.runs(); len(got) != 0 {
		t.Fatalf("a foreign spec ran %q", got)
	}
}

func TestShadowLauncherWarnsAboutRepeatOutsideTheQueue(t *testing.T) {
	oldWarnAfter := shadowRepeatWarnAfter
	shadowRepeatWarnAfter = 20 * time.Millisecond
	t.Cleanup(func() { shadowRepeatWarnAfter = oldWarnAfter })
	old := shadowCommand
	shadowCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		// a repeat that says nothing: no graft line tells it started
		return exec.CommandContext(ctx, "/bin/sh", "-c", "PATH=/usr/bin:/bin exec sleep 0.3")
	}
	t.Cleanup(func() { shadowCommand = old })
	for _, primary := range []string{backendFiles, backendDB} {
		t.Run(primary, func(t *testing.T) {
			stubShadowReadSize(t, heavyThreshold) // a database primary: heavy, and no graft to queue it
			t.Setenv("PATH", t.TempDir())
			specPath, _ := launchSpec(t, filepath.Join(t.TempDir(), "slots"), "--all")
			if err := runShadowLauncher(specPath, slotsLog(specPath), primary); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(slotsLog(specPath)); err != nil || !strings.Contains(string(data), "still running") {
				t.Fatalf("no warning about a long repeat run past the queue: %q, %v", data, err)
			}
		})
	}
}

// graft names a queued run by the folder it starts in; the repeat starts in its slots, so the queue does not count it
// as a run of whatever job made the call.
func TestHeavyShadowStartsGraftInItsSlots(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nd=$(dirname \"$0\")\npwd -P > \"$d/cwd\"\nenv | grep -E '^GIT_(DIR|WORK_TREE)=' > \"$d/git\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "graft"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	stubShadowReadSize(t, heavyThreshold)
	caller := t.TempDir()
	t.Chdir(caller)
	t.Setenv("GIT_DIR", filepath.Join(caller, ".git"))
	t.Setenv("GIT_WORK_TREE", caller)
	slots := filepath.Join(t.TempDir(), shadowSlotsDirName)
	specPath, _ := launchSpec(t, slots, "--all", "--grep", "x")
	if err := runShadowLauncher(specPath, slotsLog(specPath), backendDB); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(bin, "cwd"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(slots)
	if err != nil {
		t.Fatal(err)
	}
	if dir := strings.TrimSpace(string(got)); dir != want {
		t.Fatalf("graft of the heavy repeat started in %s, want the slots %s", dir, want)
	}
	if gitEnv, err := os.ReadFile(filepath.Join(bin, "git")); err != nil || len(gitEnv) != 0 {
		t.Fatalf("graft of the heavy repeat got the caller's repository: %q, %v", gitEnv, err)
	}
}

// The call keeps its folder in the spec: the repeat starts elsewhere and goes back to it.
func TestStartShadowKeepsTheCallersFolder(t *testing.T) {
	caller := t.TempDir()
	t.Chdir(caller)
	var got shadowSpec
	old := shadowSpawner
	shadowSpawner = func(specPath, _, _ string) error {
		data, err := os.ReadFile(specPath)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &got)
	}
	t.Cleanup(func() { shadowSpawner = old })
	if err := startShadow(shadowSpec{Slots: filepath.Join(t.TempDir(), "slots")}, "form"); err != nil {
		t.Fatal(err)
	}
	if got.Dir != caller {
		t.Fatalf("spec keeps folder %q, want the caller's %q", got.Dir, caller)
	}
}
