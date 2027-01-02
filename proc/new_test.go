//go:build linux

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

func TestScanStatNumbers(t *testing.T) {
	line := func(index int, field string) []byte {
		head, fields, _ := strings.Cut(string(statFixture()), ") S")
		words := strings.Fields("S" + fields)
		words[index] = field
		return []byte(head + ") " + strings.Join(words, " ") + "\n")
	}
	for _, test := range []struct {
		index int
		field string
		err   string
	}{
		{11, "18446744073709551615", ""},
		{11, "0000000000000000000000007", ""},
		{11, "18446744073709551616", "stat: utime"},
		{11, "99999999999999999999", "stat: utime"},
		{11, "-1", "stat: utime"},
		{11, "1x", "stat: utime"},
		{11, "1:", "stat: utime"},
		{13, "-9223372036854775808", ""},
		{13, "9223372036854775807", ""},
		{13, "9223372036854775808", "stat: cutime"},
		{13, "-9223372036854775809", "stat: cutime"},
		{13, "-", "stat: cutime"},
		{5, "x", ""}, // tpgid is not read
		{48, "x", "stat: env_end"},
	} {
		text := ""
		if err := ScanStat(line(test.index, test.field), func(StatRecord) {}); err != nil {
			text = err.Error()
		}
		if text != test.err {
			t.Errorf("field %d %q: error %q, want %q", test.index, test.field, text, test.err)
		}
	}
	two := []byte("1 (a) S x 1 1 y 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1\n")
	if err := ScanStat(two, func(StatRecord) {}); err == nil || err.Error() != "stat: ppid" {
		t.Errorf("the first bad field: %v", err)
	}
	if err := ScanStat([]byte("1 (a) "), func(StatRecord) {}); err == nil || err.Error() != "stat: fields 0, need 20" {
		t.Errorf("no fields: %v", err)
	}
	old := []byte("1 (a) S 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 7 77\n")
	if err := ScanStat(old, func(r StatRecord) {
		if string(r.Start) != "77" || r.StartCode != 0 || r.EnvStart != 0 || r.EnvEnd != 0 {
			t.Errorf("a line that ends with the start time: %+v", r)
		}
	}); err != nil {
		t.Error(err)
	}
	if err := ScanStat([]byte("1 (a) S x 1\t1 \n"), func(StatRecord) {}); err == nil || err.Error() != "stat: fields 4, need 20" {
		t.Errorf("a short line: %v", err)
	}
}

func BenchmarkScanStat(b *testing.B) {
	data := statFixture()
	b.ReportAllocs()
	for b.Loop() {
		if err := ScanStat(data, func(StatRecord) {}); err != nil {
			b.Fatal(err)
		}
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
