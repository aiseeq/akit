package proc

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func statFixture() []byte {
	fields := []string{"S", "12", "13", "14", "15", "16", "17", "18", "19", "20", "21", "22", "23", "-24", "-25", "26", "27", "28", "29", "30"}
	for len(fields) < 49 {
		fields = append(fields, fmt.Sprint(len(fields)+1))
	}
	return []byte("42 (a name (with parens)) " + strings.Join(fields, " ") + "\n")
}

func TestScanStatFieldsAndAllocations(t *testing.T) {
	data := statFixture()
	visit := func(r StatRecord) {
		if string(r.Comm) != "a name (with parens)" || r.Ppid != 12 || r.TTY != 15 || r.Flags != 17 || r.MajFlt != 20 || r.UTime != 22 || r.CUTime != -24 || string(r.Start) != "30" || r.StartCode != 24 || r.EnvStart != 48 || r.EnvEnd != 49 {
			t.Errorf("record: %+v", r)
		}
	}
	if err := ScanStat(data, visit); err != nil {
		t.Fatal(err)
	}
	if n := testing.AllocsPerRun(1000, func() { _ = ScanStat(data, visit) }); n != 0 {
		t.Fatalf("stat allocations = %v", n)
	}
	parsed, err := ParseStatBytes(data)
	if err != nil || parsed.MajFlt != 20 || parsed.UTime != 22 || parsed.EnvEnd != 49 {
		t.Fatalf("parsed = %+v, %v", parsed, err)
	}
}

func TestEachKeyedAllocationAndValidation(t *testing.T) {
	data := []byte("low 1\nhigh -2\n")
	visit := func([]byte, int64) {}
	if n := testing.AllocsPerRun(1000, func() { _ = EachKeyed(data, visit) }); n != 0 {
		t.Fatalf("keyed allocations = %v", n)
	}
	if err := EachKeyed([]byte("broken\n"), visit); err == nil {
		t.Fatal("malformed keyed row accepted")
	}
}

func TestParseKeyedClearsDestination(t *testing.T) {
	dst := map[string]int64{"stale": 9, "low": 99}
	got, err := ParseKeyed([]byte("low 1\nhigh -2\n"), dst)
	if err != nil || got["low"] != 1 || got["high"] != -2 || len(got) != 2 || got["stale"] != 0 {
		t.Fatalf("parsed = %v, %v", got, err)
	}
	if _, ok := got["stale"]; ok {
		t.Fatalf("stale key remains in destination: %v", got)
	}
}

func TestReadCgroupProcsSkipsVanishedChildren(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "cgroup.procs"), "1\n")
	write(t, filepath.Join(root, "gone", "cgroup.procs"), "2\n")
	readDir := func(path string) ([]os.DirEntry, error) {
		if filepath.Base(path) == "gone" {
			return nil, syscall.ENODEV
		}
		return os.ReadDir(path)
	}
	readFile := func(path string) ([]byte, error) {
		if strings.HasSuffix(path, filepath.Join("lost", "cgroup.procs")) {
			return nil, fs.ErrNotExist
		}
		return os.ReadFile(path)
	}
	write(t, filepath.Join(root, "lost", "cgroup.procs"), "3\n")
	got, err := readCgroupProcsWith(root, readDir, readFile)
	if err != nil || fmt.Sprint(got) != "[1]" {
		t.Fatalf("PIDs = %v, %v", got, err)
	}
	if _, err := readCgroupProcsWith(filepath.Join(root, "absent"), readDir, readFile); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("root error = %v", err)
	}
	readFile = func(string) ([]byte, error) { return nil, syscall.ENODEV }
	if _, err := readCgroupProcsWith(root, readDir, readFile); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("vanished root error = %v", err)
	}
	readFile = func(string) ([]byte, error) { return nil, syscall.EACCES }
	if _, err := readCgroupProcsWith(root, readDir, readFile); !errors.Is(err, syscall.EACCES) {
		t.Fatalf("other error = %v", err)
	}
}

func TestUnescapeUnitTruncation(t *testing.T) {
	for input, want := range map[string]string{
		`worker-1112-0123-\xd0\xbf\xd1\x80\xd1\`:   "worker-1112-0123-пр",
		`worker-1112-0123-\xd0\xbf\xd1\x80\xd1\x`:  "worker-1112-0123-пр",
		`worker-1112-0123-\xd0\xbf\xd1\x80\xd1\x8`: "worker-1112-0123-пр",
		`worker-1112-0123-\xd0\xbf\xd1`:            "worker-1112-0123-п",
		`worker-1112-0123-\xd0\xbf\x2`:             "worker-1112-0123-п",
		`worker-1112-0123-ab\`:                     "worker-1112-0123-ab",
		`a\zz`:                                     `a\zz`,
	} {
		if got := UnescapeUnit(input); got != want {
			t.Errorf("UnescapeUnit(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestGoneErrors(t *testing.T) {
	for _, err := range []error{syscall.ESRCH, fmt.Errorf("wrapped: %w", syscall.ESRCH), fs.ErrNotExist, fmt.Errorf("wrapped: %w", fs.ErrNotExist)} {
		if !Gone(err) {
			t.Errorf("Gone(%v) = false", err)
		}
	}
	if Gone(syscall.EPERM) || Gone(errors.New("other error")) {
		t.Fatal("Gone accepted a non-disappearance error")
	}
}

func TestScopeNameCompactSession(t *testing.T) {
	for _, unit := range []string{"agent-foo-12-c4.scope", "agent-foo-12.scope"} {
		name, pid, ok := ScopeName(unit)
		if !ok || name != "foo" || pid != 12 {
			t.Errorf("ScopeName(%q) = %q, %d, %v", unit, name, pid, ok)
		}
	}
	name, pid, ok := SessionScope("/agents.slice/agent-foo-12-c4.scope")
	if !ok || name != "foo" || pid != 12 {
		t.Errorf("SessionScope = %q, %d, %v", name, pid, ok)
	}
}

func TestParseUnitNames(t *testing.T) {
	cases := map[string]UnitInfo{
		"agent-foo-12.scope":                         {Kind: UnitAgentSession, Name: "foo", PID: 12},
		"agent-foo-12-r3.scope":                      {Kind: UnitAgentSession, Name: "foo", PID: 12},
		"agent-foo-12-c4.scope":                      {Kind: UnitAgentSession, Name: "foo", PID: 12},
		"agent-foo.scope":                            {},
		"worker-settle.service":                      {},
		"worker-prune.service":                       {},
		"worker-job-1002.service":                    {Kind: UnitWorker, TaskID: "1002"},
		`worker-job-foo\x2dbar.service`:              {Kind: UnitWorker, TaskID: "foo-bar"},
		"worker-round-1002-4.service":                {Kind: UnitWorker, TaskID: "1002", Round: 4},
		"worker-1002-4.service":                      {Kind: UnitWorker, TaskID: "1002-4", AlternateTaskID: "1002", Round: 4},
		"worker-io-2230260.scope":                    {Kind: UnitWorkerIO, PID: 2230260},
		"graft-heavy-312.scope":                      {Kind: UnitGraftHeavy, PID: 312},
		"worker-tree.0123456789abcdef.scope":         {Kind: UnitPCWorker, Name: "tree"},
		"worker-tree.0123456789ABCDEF.scope":         {},
		"worker-tree.0123456789abcdef-command.scope": {Kind: UnitPCWorker, Name: "tree"},
	}
	for input, want := range cases {
		if got := ParseUnitName(input); got != want {
			t.Errorf("ParseUnitName(%q) = %+v, want %+v", input, got, want)
		}
	}
}
