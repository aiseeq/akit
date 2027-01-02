package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/clihelp"
	"github.com/aiseeq/akit/v2/pressure"
)

func proc(t *testing.T, running string) string {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())  // файл тихого режима — свой у теста, не настоящий машины
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // и пороги пользователя
	root := t.TempDir()
	files := map[string]string{
		"stat":            "cpu  1\ncpu0 1\ncpu1 1\nprocs_running " + running + "\n",
		"pressure/io":     "full avg10=0 avg60=0.5 avg300=0 total=0\n",
		"pressure/memory": "some avg10=0.38 avg60=0 avg300=0 total=0\n",
		"vmstat":          "pswpin 1\npswpout 1\n",
	}
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestRun(t *testing.T) {
	cases := []struct {
		name, running string
		args          []string
		code          int
		want          string
	}{
		{"свободна", "2", nil, 0, "free; runnable 1 (busy at 2, threads 2)"},
		{"занята по потокам", "3", nil, exitBusy, "busy: runnable 2 is at or above 2; runnable 2"},
		{"свой порог", "3", []string{"--runnable", "5"}, 0, "free; runnable 2 (busy at 5"},
	}
	opts, err := parseArgs([]string{"--proc", proc(t, "2"), "--window=1ms"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var line bytes.Buffer
	if run(context.Background(), opts, &line, &line); !strings.Contains(line.String(), "; memory pressure 0.4% (some avg10, limit 10%); swapping 0 KB/s") {
		t.Errorf("строка без давления памяти: %q", line.String())
	}
	for _, c := range cases {
		opts, err := parseArgs(append([]string{"--proc", proc(t, c.running), "--window=1ms"}, c.args...), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var out, errOut bytes.Buffer
		code := run(context.Background(), opts, &out, &errOut)
		if code != c.code || !strings.HasPrefix(out.String(), c.want) {
			t.Errorf("%s: код %d, вывод %q %q", c.name, code, out.String(), errOut.String())
		}
	}
}

func TestRunNoProc(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	var out bytes.Buffer
	code := run(context.Background(), options{procRoot: t.TempDir()}, &out, &out)
	if code != 0 || !strings.Contains(out.String(), "not checked: no /proc/stat") {
		t.Errorf("без /proc: код %d, %q", code, out.String())
	}
}

func TestLineIOWindow(t *testing.T) {
	limits := pressure.Limits{MaxIOFull: 9.6}
	withSource := line(pressure.Verdict{Load: pressure.Load{IOFull: 9.6, IOWindow: 5 * time.Second, Disk: &pressure.DiskNow{}}}, limits)
	if !strings.Contains(withSource, "of 5s from the disk state source") {
		t.Errorf("строка с источником = %q", withSource)
	}
	fallback := line(pressure.Verdict{Load: pressure.Load{IOFull: 9.6, IOWindow: time.Second, DiskFault: pressure.ErrNoIOSource}, Skipped: []error{pressure.ErrNoIOSource}}, limits)
	if !strings.Contains(fallback, "of 1s") || !strings.Contains(fallback, "no disk state source") {
		t.Errorf("строка fallback = %q", fallback)
	}
}

func TestLineIOUnderCaps(t *testing.T) {
	// Признанное ожидание под потолком — в строке, чтобы агент видел, почему давление IO не судится.
	limits := pressure.Limits{MaxIOFull: 9.6}
	disk := &pressure.DiskNow{Open: true, OpenMs: 800, OpenCapped: true,
		Five: pressure.DiskWindow{Capped: &pressure.DiskCapped{Capped: true, OutsideMS: 51, CappedMS: 1400}}}
	got := line(pressure.Verdict{Load: pressure.Load{IOFull: 30, IOWindow: 5 * time.Second, Disk: disk}}, limits)
	for _, want := range []string{"free; ", "disk freeze for 800 ms under io.max caps, not counted",
		"IO pressure 30.0% of 5s from the disk state source (limit 9.6%) under io.max caps, not counted: waits outside caps 51 ms, at caps 1400 ms"} {
		if !strings.Contains(got, want) {
			t.Errorf("строка = %q, нет %q", got, want)
		}
	}
	disk.Five.Capped.Capped = false
	got = line(pressure.Verdict{Load: pressure.Load{IOFull: 30, IOWindow: 5 * time.Second, Disk: disk}}, limits)
	if !strings.Contains(got, "(limit 9.6%): waits outside caps 51 ms, at caps 1400 ms") || strings.Contains(got, "pressure 30.0% of 5s from the disk state source (limit 9.6%) under") {
		t.Errorf("строка без признания = %q", got)
	}
}

func TestLineWriteback(t *testing.T) {
	// Значение выброса — в строке и у свободной машины, как прочие меры; нет meminfo — пометка.
	free := line(pressure.Rule(pressure.Load{DirtyMB: 12.4, DirtyLimitMB: 64}, pressure.Limits{MaxIOFull: 100}, nil), pressure.Limits{MaxIOFull: 100})
	if !strings.HasPrefix(free, "free;") || !strings.Contains(free, "dirty+writeback 12 MiB (busy at 64)") {
		t.Errorf("свободная = %q", free)
	}
	l := pressure.Limits{MaxIOFull: 100, MaxDirtyMB: 32}
	busy := line(pressure.Rule(pressure.Load{DirtyMB: 40}, l, nil), l)
	if !strings.HasPrefix(busy, "busy: write-out in progress") || !strings.Contains(busy, "(busy at 32)") {
		t.Errorf("занятая = %q", busy)
	}
	other := line(pressure.Rule(pressure.Load{Runnable: 5, Threads: 4, DirtyMB: 40}, l, nil), l)
	if !strings.HasPrefix(other, "busy: runnable") || !strings.Contains(other, "dirty+writeback 40 MiB") {
		t.Errorf("занятая по другой мере = %q; ждали и значение выброса", other)
	}
	noLimit := line(pressure.Rule(pressure.Load{DirtyMB: 40}, pressure.Limits{MaxIOFull: 100}, []error{pressure.ErrNoDirtyLimit}), pressure.Limits{MaxIOFull: 100})
	if strings.Contains(noLimit, "dirty+writeback") || !strings.Contains(noLimit, "not checked: no background write-out threshold") {
		t.Errorf("без порога машины = %q", noLimit)
	}
	none := line(pressure.Rule(pressure.Load{DirtyMB: 40}, l, []error{pressure.ErrNoMemInfo}), l)
	if strings.Contains(none, "dirty+writeback") || !strings.Contains(none, "not checked: no /proc/meminfo") {
		t.Errorf("без meminfo = %q", none)
	}
}

func TestParseArgs(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	if err := os.MkdirAll(filepath.Join(cfg, "akit"), 0o755); err != nil {
		t.Fatal(err)
	}
	limits := filepath.Join(cfg, "akit", "pressure.yaml")
	if err := os.WriteFile(limits, []byte("runnable: 12\nmax_io_full: 50\nmax_dirty_mb: 200\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if opts, err := parseArgs([]string{"--io-full", "20"}, time.Now()); err != nil || opts.limits.Runnable != 12 || opts.limits.MaxIOFull != 20 || opts.limits.MaxDirtyMB != 200 {
		t.Errorf("пороги пользователя под флагами = %+v, %v; ждали runnable 12 из файла, io 20 из флага", opts.limits, err)
	}
	if err := os.WriteFile(limits, []byte("runable: 12\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseArgs(nil, time.Now()); err == nil || !strings.Contains(err.Error(), "runable") {
		t.Errorf("опечатка в ключе = %v; ждали ошибку с ключом", err)
	}
	// Битый файл нужен только замеру: справка и тихий режим работают.
	for _, args := range [][]string{{"-h"}, {"--quiet-off"}, {"--quiet", "5m", "--why", "call"}} {
		if _, err := parseArgs(args, time.Now()); err != nil && !errors.Is(err, errHelp) {
			t.Errorf("parseArgs(%q) с битым файлом = %v", args, err)
		}
	}
	if _, err := parseArgs([]string{"--runnable", "500"}, time.Now()); err == nil {
		t.Error("флаг порога обошёл битый файл")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	opts, err := parseArgs([]string{"--window", "2s", "--runnable=16", "--mem-some", "5.5", "--dirty-mb", "128"}, time.Now())
	if err != nil || opts.limits.SwapWindow != 2*time.Second || opts.limits.Runnable != 16 || opts.limits.MaxMemSome != 5.5 || opts.limits.MaxDirtyMB != 128 {
		t.Errorf("parseArgs = %+v, %v", opts, err)
	}
	// Ошибки постановки тихого режима называют выход: снятие режима и кавычки вокруг --why.
	for args, hint := range map[string]string{"--quiet 0": "--quiet-off", "--quiet 1h --why long reason": "quotes"} {
		if _, err := parseArgs(strings.Fields(args), time.Now()); err == nil || !strings.Contains(err.Error(), hint) {
			t.Errorf("parseArgs(%q) = %v; ждали ошибку с %q", args, err, hint)
		}
	}
	for _, bad := range [][]string{{"--runnable", "0"}, {"--mem-some", "0"}, {"--window"}, {"--nope", "1"}, {"x"}, {"--io-full", "NaN"}, {"--mem-some", "Inf"}, {"--runnable", "nan"}, {"--window", "0"}, {"--window", "-1s"}, {"--dirty-mb", "0"}} {
		if _, err := parseArgs(bad, time.Now()); err == nil {
			t.Errorf("%v — ждали ошибку", bad)
		}
	}
}

func TestHalf(t *testing.T) {
	root := proc(t, "3")
	call := func(args ...string) (int, string) {
		t.Helper()
		opts, err := parseArgs(append([]string{"--proc", root, "--window=1ms"}, args...), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code := run(context.Background(), opts, &out, &out)
		return code, out.String()
	}
	if code, out := call("--half", "1h", "--why", "игра"); code != 0 || !strings.HasPrefix(out, "half mode until ") {
		t.Fatalf("set half: code %d, %q", code, out)
	}
	if code, out := call(); code != exitBusy || !strings.Contains(out, "half until ") || !strings.Contains(out, "игра") {
		t.Errorf("half busy result: code %d, %q", code, out)
	}
	if code, out := call("--half-off"); code != 0 || !strings.HasPrefix(out, "half mode off") {
		t.Errorf("half off: code %d, %q", code, out)
	}
	if code, out := call(); code != exitBusy || !strings.Contains(out, "runnable 2 is at or above 2") {
		t.Errorf("ordinary mode restored: code %d, %q", code, out)
	}
}

func TestQuiet(t *testing.T) {
	root := proc(t, "1")
	call := func(args ...string) (int, string) {
		t.Helper()
		opts, err := parseArgs(append([]string{"--proc", root, "--window=1ms"}, args...), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code := run(context.Background(), opts, &out, &out)
		return code, out.String()
	}
	if code, out := call("--quiet", "1h"); code != 0 || !strings.HasPrefix(out, "quiet mode until ") {
		t.Fatalf("--quiet 1h: код %d, %q", code, out)
	}
	if code, out := call(); code != exitBusy || !strings.HasPrefix(out, "busy: quiet mode until ") || !strings.Contains(out, "runnable 0") {
		t.Errorf("в тихом режиме: код %d, %q", code, out)
	}
	if code, out := call("--ignore-quiet"); code != 0 || !strings.HasPrefix(out, "free; ") || !strings.Contains(out, "; ignored: quiet mode until ") {
		t.Errorf("--ignore-quiet в тихом режиме: код %d, %q", code, out)
	}
	if code, out := call("--quiet-off"); code != 0 || !strings.HasPrefix(out, "quiet mode off") {
		t.Errorf("--quiet-off: код %d, %q", code, out)
	}
	if code, out := call(); code != 0 || !strings.HasPrefix(out, "free; ") {
		t.Errorf("после --quiet-off: код %d, %q", code, out)
	}
	if code, out := call("--ignore-quiet"); code != 0 || strings.Contains(out, "ignored") {
		t.Errorf("--ignore-quiet без тихого режима: код %d, %q", code, out)
	}
}

func TestQuietBySession(t *testing.T) {
	root := proc(t, "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	registry := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(registry, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, "4242.json"), []byte(`{"pid":4242,"name":"planner"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_PID", "4242")
	call := func(args ...string) (int, string) {
		t.Helper()
		opts, err := parseArgs(append([]string{"--proc", root, "--window=1ms"}, args...), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code := run(context.Background(), opts, &out, &out)
		return code, out.String()
	}
	if code, out := call("--quiet", "1h", "--why", "call"); code != 0 {
		t.Fatalf("--quiet 1h --why: код %d, %q", code, out)
	}
	if code, out := call(); code != exitBusy || !strings.Contains(out, " (planner: call); ") {
		t.Errorf("пометка в строке: код %d, %q", code, out)
	}
	t.Setenv("CLAUDE_PID", "4243") // сессии нет в реестре
	if code, out := call("--quiet", "1h"); code != 0 {
		t.Fatalf("--quiet 1h без записи реестра: код %d, %q", code, out)
	}
	if code, out := call(); code != exitBusy || strings.Contains(out, "planner") {
		t.Errorf("без записи реестра: код %d, %q", code, out)
	}
	t.Setenv("CLAUDE_PID", "x")
	if code, out := call("--quiet", "1h"); code != exitUsage || !strings.Contains(out, "CLAUDE_PID") {
		t.Errorf("CLAUDE_PID не число: код %d, %q", code, out)
	}
}

func TestParseQuiet(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.Local)
	opts, err := parseArgs([]string{"--quiet-until", "14:45"}, now)
	if err != nil || !opts.quiet.Equal(now.Add(2*time.Hour+45*time.Minute)) {
		t.Errorf("--quiet-until 14:45 = %v, %v", opts.quiet, err)
	}
	if opts, err = parseArgs([]string{"--quiet=2h"}, now); err != nil || !opts.quiet.Equal(now.Add(2*time.Hour)) {
		t.Errorf("--quiet 2h = %v, %v", opts.quiet, err)
	}
	if opts, err = parseArgs([]string{"--quiet=2h", "--why", " call "}, now); err != nil || opts.why != "call" {
		t.Errorf("--why = %q, %v", opts.why, err)
	}
	if opts, err = parseArgs([]string{"--half-until", "14:45"}, now); err != nil || !opts.half.Equal(now.Add(2*time.Hour+45*time.Minute)) {
		t.Errorf("--half-until 14:45 = %v, %v", opts.half, err)
	}
	january := time.Date(2027, 1, 2, 10, 18, 0, 0, time.UTC)
	if opts, err = parseArgs([]string{"--half-until", "03.01 09:00"}, january); err != nil || !opts.half.Equal(time.Date(2027, 1, 3, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("--half-until 03.01 09:00 = %v, %v", opts.half, err)
	}
	for _, bad := range [][]string{
		{"--quiet-until", "11:00"}, {"--quiet-until", "2h"}, {"--quiet", "0s"}, {"--quiet", "1h", "--quiet-off"},
		{"--half-until", "11:00"}, {"--half-until", "2h"}, {"--half", "0s"}, {"--half", "1h", "--half-off"},
		{"--why", "call"}, {"--quiet", "1h", "--why", " "}, {"--quiet", "1h", "--ignore-quiet"}, {"--quiet-off", "--ignore-quiet"},
		{"--half-off", "--quiet", "1h"}, {"--quiet-off", "--half", "1h"},
	} {
		if _, err := parseArgs(bad, now); err == nil {
			t.Errorf("%v — ждали ошибку", bad)
		}
	}
}

// Неизвестный флаг последним аргументом называется неизвестным, а не флагом без значения.
func TestParseArgsUnknownLastFlag(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for args, want := range map[string]string{"--version": "unknown flag --version", "--runnable": "--runnable needs a value", "--why": "--why needs a value"} {
		if _, err := parseArgs(strings.Fields(args), time.Now()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("parseArgs(%q) = %v; ждали %q", args, err, want)
		}
	}
}

func TestRushSetReplaceOffAndClosedStatus(t *testing.T) {
	if testing.Short() {
		t.Skip("rush replacement check runs in graft test-heavy")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	repoA, repoB := filepath.Join(home, "git", "demo"), filepath.Join(home, "work", "akit")
	for _, repo := range []string{repoA, repoB} {
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("git", "init", "-q", repo)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		tasks := filepath.Join(repo, "docs", "tasks")
		if err := os.MkdirAll(tasks, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tasks, "20261201-1000-HIGH-ARCH-rush-ticket.md"), []byte("# rollout\n\nСтатус: в работе\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Truncate(time.Second)
	set := func(args ...string) (int, string, string) {
		t.Helper()
		opts, err := parseArgs(args, now)
		if err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		code := run(context.Background(), opts, &out, &stderr)
		return code, out.String(), stderr.String()
	}
	if code, out, errOut := set("--rush", "demo", "--ticket", "rush-ticket", "--why", "TEST rollout"); code != 0 || !strings.Contains(out, "rush: demo до закрытия rush-ticket (TEST rollout)") || errOut != "" {
		t.Fatalf("set rush: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, out, errOut := set("--rush", "demo", "--ticket", "rush-ticket", "--branch", "hotfix/*", "--branch=release/1", "--why", "TEST"); code != 0 || out != "rush: demo, только ветки hotfix/* release/1, до закрытия rush-ticket (TEST)\n" || errOut != "" {
		t.Fatalf("set rush of branches: code=%d out=%q err=%q", code, out, errOut)
	}
	if _, out, errOut := set(); !strings.Contains(out, "rush: demo, только ветки hotfix/* release/1, до закрытия rush-ticket (TEST)\n") || errOut != "" {
		t.Fatalf("status of branches: out=%q err=%q", out, errOut)
	}
	statePath, err := pressure.RushPath()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--rush", "akit", "--ticket", "rush-ticket", "--branch", "hotfix/["},
		{"--rush", "akit", "--ticket", "rush-ticket", "--branch", ""},
		{"--branch", "hotfix/*"},
		{"--rush-off", "--branch", "hotfix/*"},
	} {
		if _, err := parseArgsWithCleanup(args, now, io.Discard); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
	if after, err := os.ReadFile(statePath); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("state after rejected arguments = %q, %v; want %q", after, err, before)
	}
	if code, _, errOut := set("--rush", "demo", "--ticket", "rush-ticket"); code != 0 || errOut != "busy: warning: rush was only for branches hotfix/* release/1, now it is for the whole project\n" {
		t.Fatalf("rush widened: code=%d err=%q", code, errOut)
	}
	if code, out, errOut := set("--rush", "akit", "--ticket", "rush-ticket"); code != 0 || !strings.Contains(errOut, "replacing rush for demo ("+repoA+")") || !strings.Contains(out, "rush: akit до закрытия rush-ticket") {
		t.Fatalf("replace rush: code=%d out=%q err=%q", code, out, errOut)
	}
	path, _ := pressure.RushPath()
	got, err := pressure.ReadRush(path)
	wantCommon, _ := pressure.RushCommonDir(repoB)
	if err != nil || got.Project != wantCommon {
		t.Fatalf("stored project = %+v, %v; want common dir %s", got, err, wantCommon)
	}
	if code, out, errOut := set("--rush-off"); code != 0 || !strings.Contains(out, "rush mode off") || errOut != "" {
		t.Fatalf("rush off: code=%d out=%q err=%q", code, out, errOut)
	}
	if err := pressure.ClearRush(path); err != nil {
		t.Fatal(err)
	}
	if _, out, errOut := set(); strings.Contains(out, "rush:") || errOut != "" {
		t.Fatalf("off status: out=%q err=%q", out, errOut)
	}
	if err := pressure.SetRush(path, pressure.Rush{Project: repoA, Ticket: "rush-ticket", TicketStamp: "20261201-1000", Since: now}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoA, "docs", "tasks", "20261201-1000-HIGH-ARCH-rush-ticket.md"), []byte("# rollout\n\nСтатус: готово\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, out, errOut := set(); strings.Contains(out, "rush: снят") || !strings.Contains(errOut, "rush: снят — тикет rush-ticket закрыт") {
		t.Fatalf("closed ticket removal: out=%q err=%q", out, errOut)
	}
	if err := os.WriteFile(filepath.Join(repoA, "docs", "tasks", "20261201-1000-HIGH-ARCH-rush-ticket.md"), []byte("# rollout\n\nСтатус: в работе\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, out, errOut := set(); strings.Contains(out, "rush:") || errOut != "" {
		t.Fatalf("reopened ticket revived removed rush: out=%q err=%q", out, errOut)
	}
	if err := pressure.SetRush(path, pressure.Rush{Project: repoA, Ticket: "rush-ticket", TicketStamp: "20261201-1000", Since: now}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, out, errOut := set(); strings.Contains(out, "rush:") || !strings.Contains(errOut, "warning: cannot read rush mode") {
		t.Fatalf("corrupt status: out=%q err=%q", out, errOut)
	}
}

func TestHelpAndParseErrorRemoveClosedRush(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "repo")
	cmd := exec.Command("git", "init", "-q", project)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	ticketPath := filepath.Join(project, "docs", "tasks", "20261201-1000-HIGH-closed.md")
	if err := os.MkdirAll(filepath.Dir(ticketPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ticketPath, []byte("# closed\n\nСтатус: готово\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	statePath, _ := pressure.RushPath()
	if err := pressure.SetRush(statePath, pressure.Rush{Project: project, Ticket: "closed", TicketStamp: "20261201-1000", Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-h"}, {"--help-json"}, {"--nonsense"}} {
		if err := os.WriteFile(ticketPath, []byte("# closed\n\nСтатус: готово\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		_, parseErr := parseArgsWithCleanup(args, time.Now(), &stderr)
		if parseErr == nil {
			t.Fatalf("parseArgsWithCleanup(%v) succeeded", args)
		}
		if !strings.Contains(stderr.String(), "rush: снят") {
			t.Errorf("args %v did not report closed rush removal: stderr=%q", args, stderr.String())
		}
		if strings.Contains(args[0], "help-json") {
			if err := clihelp.Print(&out, machineHelp); err != nil {
				t.Fatal(err)
			}
			var payload any
			if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
				t.Errorf("--help-json stdout is not JSON: %q: %v", out.String(), err)
			}
			if !strings.Contains(stderr.String(), "rush: снят") {
				t.Errorf("--help-json removal notice missing from stderr: %q", stderr.String())
			}
		}
		state, err := pressure.ReadRush(statePath)
		if err != nil || state.Project != "" {
			t.Fatalf("args %v left closed rush state: %+v, %v", args, state, err)
		}
		if len(args) > 0 && args[0] != "--nonsense" && parseErr == nil {
			t.Fatalf("expected help result for %v", args)
		}
		if err := pressure.SetRush(statePath, pressure.Rush{Project: project, Ticket: "closed", TicketStamp: "20261201-1000", Since: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRushActivationRejectsMissingAndClosedTicketsAndBadNeighbors(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	project := t.TempDir()
	cmd := exec.Command("git", "init", "-q", project)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	tasks := filepath.Join(project, "docs", "tasks")
	if err := os.MkdirAll(tasks, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"20261201-1000-HIGH-ARCH-closed.md": "# closed\n\nСтатус: готово\n",
		"20261201-1100-HIGH-ARCH-open.md":   "# open\n\nСтатус: открыт\n",
	} {
		if err := os.WriteFile(filepath.Join(tasks, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runRush := func(ticket string) (int, string) {
		opts, err := parseArgs([]string{"--rush", project, "--ticket", ticket}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		code := run(context.Background(), opts, &out, &stderr)
		return code, stderr.String()
	}
	if code, stderr := runRush("missing"); code == 0 || !strings.Contains(stderr, "does not exist") {
		t.Fatalf("missing ticket: %d %q", code, stderr)
	}
	if code, stderr := runRush("closed"); code == 0 || !strings.Contains(stderr, "already closed") {
		t.Fatalf("closed ticket: %d %q", code, stderr)
	}
	if err := os.WriteFile(filepath.Join(tasks, "20260230-1200-MED-neighbor.md"), []byte("Статус: открыт"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stderr := runRush("open"); code == 0 || !strings.Contains(stderr, "invalid task filename") {
		t.Fatalf("bad neighbor filename: %d %q", code, stderr)
	}
	if err := os.Remove(filepath.Join(tasks, "20260230-1200-MED-neighbor.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasks, "20261201-1200-MED-neighbor.md"), []byte("Статус: nonsense"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stderr := runRush("open"); code == 0 || !strings.Contains(stderr, "unknown status") {
		t.Fatalf("bad neighbor status: %d %q", code, stderr)
	}
}

func TestRushActivationFromSubdirectoryAndSeparateGitLinkedWorktree(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	base := t.TempDir()
	project := filepath.Join(base, "main-tree")
	gitDir := filepath.Join(base, "git-data", "main.git")
	if err := os.MkdirAll(filepath.Dir(gitDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	runGit(project, "init", "-q", "--separate-git-dir", gitDir)
	runGit(project, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "init")
	mainTasks := filepath.Join(project, "docs", "tasks")
	if err := os.MkdirAll(mainTasks, 0o755); err != nil {
		t.Fatal(err)
	}
	filename := "20261201-1000-HIGH-current.md"
	body := "# current\n\nСтатус: в работе\n"
	if err := os.WriteFile(filepath.Join(mainTasks, filename), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(project, "add", filepath.Join("docs", "tasks", filename))
	runGit(project, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "add rush ticket")
	subdir := filepath.Join(project, "nested", "deep")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(base, "linked-tree")
	runGit(project, "worktree", "add", "-q", "-b", "linked", linked)

	activate := func(from, ticketID string) {
		t.Helper()
		opts, err := parseArgs([]string{"--rush", from, "--ticket", ticketID}, time.Now())
		if err != nil {
			t.Fatalf("parse activation from %s: %v", from, err)
		}
		var out, stderr bytes.Buffer
		if code := run(context.Background(), opts, &out, &stderr); code != 0 || stderr.Len() != 0 {
			t.Fatalf("activate from %s: code=%d out=%q stderr=%q", from, code, out.String(), stderr.String())
		}
		state, active, err := pressure.CurrentRush(time.Now())
		if err != nil || !active || state.Root != project {
			t.Fatalf("CurrentRush after activation from %s = %+v active=%v err=%v; want root %s", from, state, active, err, project)
		}
		for _, dir := range []string{project, subdir, linked} {
			decision, _, err := pressure.InRush(dir, time.Now())
			if err != nil || decision != pressure.RushEligible {
				t.Fatalf("InRush(%s) after activation from %s = %v, %v", dir, from, decision, err)
			}
		}
	}
	activate(subdir, filename)
	activate(linked, "current")
}

func TestRushActivationRejectsSeparateGitLinkedTreeWhenPrimaryIsNotAdjacent(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	mainRoot := filepath.Join(t.TempDir(), "primary-area", "main")
	linkedRoot := filepath.Join(t.TempDir(), "other-area", "linked")
	gitDir := filepath.Join(t.TempDir(), "metadata", "main.git")
	if err := os.MkdirAll(filepath.Dir(mainRoot), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(linkedRoot), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(gitDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mainRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	runGit(mainRoot, "init", "-q", "--separate-git-dir", gitDir)
	runGit(mainRoot, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "init")
	runGit(mainRoot, "worktree", "add", "-q", "-b", "linked", linkedRoot)
	if _, err := parseArgs([]string{"--rush", linkedRoot, "--ticket", "missing"}, time.Now()); err == nil || !strings.Contains(err.Error(), "primary checkout") {
		t.Fatalf("activation from unresolvable linked tree error = %v", err)
	}
}

func TestClosedRushCleanupDoesNotRemoveConcurrentReplacement(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	cmd := exec.Command("git", "init", "-q", project)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	tasks := filepath.Join(project, "docs", "tasks")
	if err := os.MkdirAll(tasks, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, status string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tasks, name), []byte("Статус: "+status+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("20261201-1000-HIGH-ARCH-closed.md", "готово")
	write("20261201-1100-HIGH-ARCH-new.md", "в работе")
	path, _ := pressure.RushPath()
	old := pressure.Rush{Project: project, Ticket: "closed", TicketStamp: "20261201-1000", Since: time.Now()}
	if err := pressure.SetRush(path, old); err != nil {
		t.Fatal(err)
	}
	beforeClearClosedRush = func() {
		beforeClearClosedRush = nil
		if err := pressure.SetRush(path, pressure.Rush{Project: project, Ticket: "new", TicketStamp: "20261201-1100", Since: old.Since.Add(time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { beforeClearClosedRush = nil }()
	var out, stderr bytes.Buffer
	clearClosedRush(time.Now(), &stderr)
	got, err := pressure.ReadRush(path)
	if err != nil || got.Ticket != "new" || strings.Contains(out.String(), "снят") {
		t.Fatalf("replacement cleanup: %+v err=%v out=%q stderr=%q", got, err, out.String(), stderr.String())
	}
}

func TestRushStatusDoesNotSkipBusyMeasurement(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	procRoot := proc(t, "0")
	project := t.TempDir()
	cmd := exec.Command("git", "init", "-q", project)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	tasks := filepath.Join(project, "docs", "tasks")
	if err := os.MkdirAll(tasks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasks, "20261201-1000-HIGH-ARCH-rush-ticket.md"), []byte("# rollout\n\nСтатус: в работе\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rushPath, _ := pressure.RushPath()
	if err := pressure.SetRush(rushPath, pressure.Rush{Project: project, Ticket: "rush-ticket", TicketStamp: "20261201-1000", Since: now, Why: "pilot"}); err != nil {
		t.Fatal(err)
	}
	quietPath, _ := pressure.QuietPath()
	if err := pressure.SetQuiet(quietPath, pressure.QuietNote{Until: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	opts, err := parseArgs(nil, now)
	if err != nil {
		t.Fatal(err)
	}
	opts.procRoot = procRoot
	var out, stderr bytes.Buffer
	currentRushCalls := 0
	currentRush = func(now time.Time) (pressure.Rush, bool, error) {
		currentRushCalls++
		return pressure.CurrentRush(now)
	}
	defer func() { currentRush = pressure.CurrentRush }()
	code := run(context.Background(), opts, &out, &stderr)
	if code != exitBusy || currentRushCalls != 1 || !strings.Contains(out.String(), "rush: "+filepath.Base(project)+" до закрытия rush-ticket (pilot)") || !strings.Contains(out.String(), "quiet mode") {
		t.Fatalf("busy with rush+quiet: code=%d CurrentRush calls=%d out=%q stderr=%q", code, currentRushCalls, out.String(), stderr.String())
	}
}

func TestIgnoreQuietCannotSetOrClearRush(t *testing.T) {
	for _, args := range [][]string{{"--ignore-quiet", "--rush", ".", "--ticket", "test-ticket"}, {"--ignore-quiet", "--rush-off"}} {
		if _, err := parseArgs(args, time.Now()); err == nil {
			t.Errorf("parseArgs(%q) accepted --ignore-quiet with a rush change", args)
		}
	}
}
