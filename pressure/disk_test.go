package pressure

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func socket(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	path := filepath.Join(shortRunDir(t, "ios"), "io-state.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			serve(conn)
		}
	}()
	return path
}

func response(at time.Time, ioFullMS float64) string {
	return fmt.Sprintf(`{"v":1,"at":%q,"5s":{"io_full_ms":%v},"profile": { "mode" : "x" }}`+"\n", at.Format(time.RFC3339Nano), ioFullMS)
}

func TestReadDiskRequestAndLegacyProfile(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	now := time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC)
	var request map[string]json.RawMessage
	path := socket(t, func(conn net.Conn) {
		defer conn.Close()
		_ = json.NewDecoder(bufio.NewReader(conn)).Decode(&request)
		_, _ = conn.Write([]byte(response(now, 480)))
	})
	disk, err := readDisk(context.Background(), path, now)
	if err != nil {
		t.Fatal(err)
	}
	if string(request["v"]) != "1" || string(request["q"]) != `"now"` || len(request) != 2 {
		t.Errorf("запрос now = %s", request)
	}
	if disk.Five.IOFullMS != 480 || !disk.At.Equal(now) {
		t.Errorf("снимок = %+v", disk)
	}
}

func TestReadDiskRequestHasNoKind(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	now := time.Now()
	var request map[string]json.RawMessage
	path := socket(t, func(conn net.Conn) {
		defer conn.Close()
		_ = json.NewDecoder(bufio.NewReader(conn)).Decode(&request)
		_, _ = conn.Write([]byte(response(now, 0)))
	})
	if _, err := readDisk(context.Background(), path, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := request["kind"]; ok {
		t.Errorf("пустой kind попал в запрос: %s", request["kind"])
	}
}

func TestReadDiskFailures(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	now := time.Now()
	cases := []struct {
		name, body string
	}{
		{"version", `{"v":2,"at":"` + now.Format(time.RFC3339Nano) + `"}`},
		{"error", `{"v":1,"error":"failed","at":"` + now.Format(time.RFC3339Nano) + `"}`},
		{"stale", `{"v":1,"at":"` + now.Add(-3*time.Second).Format(time.RFC3339Nano) + `"}`},
		{"invalid JSON", `{`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := socket(t, func(conn net.Conn) {
				defer conn.Close()
				_, _ = conn.Write([]byte(tc.body + "\n"))
			})
			if _, err := readDisk(context.Background(), path, now); !errors.Is(err, ErrIOSourceFailed) {
				t.Errorf("ошибка источника = %v", err)
			}
		})
	}
}

func TestReadDiskMissingDefaultRuntime(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	if _, err := readDisk(context.Background(), diskPath(), time.Now()); !errors.Is(err, ErrNoIOSource) {
		t.Errorf("путь по умолчанию без XDG_RUNTIME_DIR: %v", err)
	}
}

func TestMeterDiskWindowIgnoresKind(t *testing.T) {
	for _, tc := range []struct {
		name string
		ms   float64
		want string
	}{
		{"busy at threshold", 480, IO},
		{"free below threshold", 479, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_RUNTIME_DIR", "")
			m, now := fakeProc(t, map[string]string{
				"stat": stat, "pressure/io": "full avg10=0 avg60=0 avg300=0 total=1\n",
				"pressure/memory": "some avg10=0 avg60=0 avg300=0 total=1\n",
				"vmstat":          "pswpin 1\npswpout 1\n",
			})
			var request map[string]json.RawMessage
			m.disk = socket(t, func(conn net.Conn) {
				defer conn.Close()
				_ = json.NewDecoder(bufio.NewReader(conn)).Decode(&request)
				_, _ = conn.Write([]byte(response(*now, tc.ms)))
			})
			v, err := m.Check(context.Background(), Limits{Runnable: 100, MaxIOFull: 9.6, MaxMemSome: 10}, "worker:x", true)
			if err != nil {
				t.Fatal(err)
			}
			if v.Measure != tc.want || v.Load.IOWindow != 5*time.Second {
				t.Errorf("Check = %+v, ждали меру %q и окно 5s", v, tc.want)
			}
			if tc.ms == 480 && v.Why() != "IO pressure 9.6% of the last 5s is at or above 9.6%" {
				t.Errorf("Why = %q", v.Why())
			}
			if _, exists := request["kind"]; exists {
				t.Errorf("kind попал в запрос now: %s", request["kind"])
			}
		})
	}
}

func TestFreshSwapWindowDependsOnMemoryAndDiskSource(t *testing.T) {
	for _, tc := range []struct {
		name           string
		memSome        float64
		source         bool
		memoryPressure bool
		wantSleep      int
		wantMarker     bool
		stale          bool // not fresh: swapping since the last Check, as the queue polls
	}{
		{"low memory with disk source", 0.3, true, true, 0, true, false},
		{"high memory with disk source", 12, true, true, 1, false, false},
		{"low memory without disk source", 0.3, false, true, 1, false, false},
		{"missing memory pressure with disk source", 0, true, false, 1, false, false},
		// The first Check of a meter waits the window either way; a not-fresh one still measures swapping.
		{"low memory with disk source, not fresh", 0.3, true, true, 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{
				"stat": stat, "pressure/io": "full avg10=0 avg60=0 avg300=0 total=1\n",
				"vmstat": "pswpin 1\npswpout 1\n",
			}
			if tc.memoryPressure {
				files["pressure/memory"] = fmt.Sprintf("some avg10=%g avg60=0 avg300=0 total=1\n", tc.memSome)
			}
			m, now := fakeProc(t, files)
			sleeps := 0
			m.sleep = func(context.Context, time.Duration) error {
				sleeps++
				*now = now.Add(time.Second)
				return nil
			}
			if tc.source {
				at := *now
				m.disk = socket(t, func(conn net.Conn) {
					defer conn.Close()
					_, _ = bufio.NewReader(conn).ReadBytes('\n')
					_, _ = fmt.Fprint(conn, response(at, 0))
				})
			} else {
				m.disk = filepath.Join(shortRunDir(t, "io"), "missing.sock")
			}
			v, err := m.Check(context.Background(), Limits{Runnable: 100, MaxIOFull: 100}, "", !tc.stale)
			if err != nil {
				t.Fatal(err)
			}
			if sleeps != tc.wantSleep || v.Load.SwapUnmeasured != tc.wantMarker {
				t.Errorf("sleep calls = %d, SwapUnmeasured = %t; wanted %d, %t", sleeps, v.Load.SwapUnmeasured, tc.wantSleep, tc.wantMarker)
			}
			if tc.wantMarker && (v.Load.SwapKBs != 0 || v.Load.IOWindow != 5*time.Second || v.Measure != "") {
				t.Errorf("low-pressure verdict and loads = %+v", v)
			}
			if !tc.source && !containsError(v.Skipped, ErrNoIOSource) {
				t.Errorf("missing source was not reported: %+v", v.Skipped)
			}
		})
	}
}

// A fresh Check that skips the swap window still marks where the next Check starts counting,
// so the next one that is not fresh measures since then without waiting.
func TestSkippedWindowMarksBaselineForNextCheck(t *testing.T) {
	m, now := fakeProc(t, map[string]string{
		"stat": stat, "pressure/io": "some avg10=12.34 avg60=0 avg300=0 total=1\nfull avg10=0 avg60=0 avg300=0 total=1000\n",
		"pressure/memory": "some avg10=0.3 avg60=0 avg300=0 total=1\n",
		"vmstat":          "pswpin 10\npswpout 10\n",
	})
	sleeps := 0
	m.sleep = func(context.Context, time.Duration) error {
		sleeps++
		return nil
	}
	m.disk = socket(t, func(conn net.Conn) {
		defer conn.Close()
		_, _ = bufio.NewReader(conn).ReadBytes('\n')
		_, _ = fmt.Fprint(conn, response(*now, 0))
	})
	ioReads := 0
	m.readFile = func(path string) ([]byte, error) {
		if path == filepath.Join(m.procRoot, "pressure", "io") {
			ioReads++
		}
		return os.ReadFile(path)
	}
	limits := Limits{Runnable: 100, MaxIOFull: 100}
	v, err := m.Check(context.Background(), limits, "", true)
	if err != nil {
		t.Fatal(err)
	}
	// IOSome — из того же единственного чтения PSI io, которым отмечается начало следующего замера.
	if sleeps != 0 || !v.Load.SwapUnmeasured || v.Load.IOSome != 12.34 || ioReads != 1 {
		t.Fatalf("first Check: sleeps = %d, SwapUnmeasured = %t, IOSome = %g, PSI io reads = %d", sleeps, v.Load.SwapUnmeasured, v.Load.IOSome, ioReads)
	}
	*now = now.Add(2 * time.Second)
	writeProc(t, m.procRoot, "vmstat", "pswpin 110\npswpout 10\n")
	writeProc(t, m.procRoot, "pressure/io", "some avg10=3.5 avg60=0 avg300=0 total=1\nfull avg10=0 avg60=0 avg300=0 total=21000\n")
	v, err = m.Check(context.Background(), limits, "", false)
	if err != nil {
		t.Fatal(err)
	}
	wantSwap := 100 * float64(os.Getpagesize()) / 1024 / 2
	if sleeps != 0 || v.Load.SwapUnmeasured || v.Load.SwapKBs != wantSwap {
		t.Errorf("second Check: sleeps = %d, SwapUnmeasured = %t, SwapKBs = %g; wanted 0, false, %g", sleeps, v.Load.SwapUnmeasured, v.Load.SwapKBs, wantSwap)
	}
	if v.Load.IOWindow != 2*time.Second || v.Load.IOFull != 1 || v.Load.IOSome != 3.5 {
		t.Errorf("second Check IO: window %s, full %g, some %g; wanted 2s, 1, 3.5", v.Load.IOWindow, v.Load.IOFull, v.Load.IOSome)
	}
	if containsError(v.Skipped, ErrNoVMStat) || containsError(v.Skipped, ErrNoIOPressure) {
		t.Errorf("skipped = %v", v.Skipped)
	}
}

// Without vmstat and IO pressure the Check that skips the window still says what it could not read.
func TestSkippedWindowReportsMissingCounters(t *testing.T) {
	m, now := fakeProc(t, map[string]string{
		"stat": stat, "pressure/memory": "some avg10=0.3 avg60=0 avg300=0 total=1\n",
	})
	m.disk = socket(t, func(conn net.Conn) {
		defer conn.Close()
		_, _ = bufio.NewReader(conn).ReadBytes('\n')
		_, _ = fmt.Fprint(conn, response(*now, 0))
	})
	v, err := m.Check(context.Background(), Limits{Runnable: 100, MaxIOFull: 100}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Load.SwapUnmeasured || !containsError(v.Skipped, ErrNoVMStat) || !containsError(v.Skipped, ErrNoIOPressure) {
		t.Errorf("SwapUnmeasured = %t, skipped = %v", v.Load.SwapUnmeasured, v.Skipped)
	}
}

func TestMeterRequestHasNoKind(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	m, now := fakeProc(t, map[string]string{
		"stat": stat, "pressure/io": "full avg10=0 avg60=0 avg300=0 total=1\n",
		"pressure/memory": "some avg10=0 avg60=0 avg300=0 total=1\n",
		"vmstat":          "pswpin 1\npswpout 1\n",
	})
	var request map[string]json.RawMessage
	m.disk = socket(t, func(conn net.Conn) {
		defer conn.Close()
		_ = json.NewDecoder(bufio.NewReader(conn)).Decode(&request)
		_, _ = conn.Write([]byte(response(*now, 0)))
	})
	_, err := m.Check(context.Background(), Limits{Runnable: 100, MaxIOFull: 9.6}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := request["kind"]; exists {
		t.Errorf("пустой kind попал в запрос: %s", request["kind"])
	}
}

func TestMeterDiskOpenRule(t *testing.T) {
	open := &DiskNow{Open: true, OpenMs: 37}
	limits := Limits{MaxIOFull: 9.6}
	if v := Rule(Load{Disk: open}, limits, nil); v.Measure != IO || v.Why() != "disk freeze in progress for 37 ms" {
		t.Errorf("Open = %+v", v)
	}
	limits.MaxIOFull = 100
	if v := Rule(Load{Disk: open, IOFull: 50}, limits, nil); v.Busy() {
		t.Errorf("проверка выключена, verdict = %+v", v)
	}
}

func TestMeterDiskFallbackWithoutVMStat(t *testing.T) {
	m, _ := fakeProc(t, map[string]string{
		"stat": stat, "pressure/io": "full avg10=0.5 avg60=12.5 avg300=1 total=1\n",
		"pressure/memory": "some avg10=0 avg60=0 avg300=0 total=1\n",
	})
	v, err := m.Check(context.Background(), Limits{Runnable: 100, MaxIOFull: 9.6, SwapWindow: time.Second}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if v.Load.IOFull != 9.6 || v.Load.IOWindow != time.Second || v.Measure != IO || !containsError(v.Skipped, ErrNoIOSource) {
		t.Errorf("fallback без vmstat = %+v", v)
	}
}

func TestMeterMissingSourceSentinelAndFallback(t *testing.T) {
	m, _ := fakeProc(t, map[string]string{
		"stat": stat, "pressure/io": "full avg10=0 avg60=0 avg300=0 total=1\n",
		"pressure/memory": "some avg10=0 avg60=0 avg300=0 total=1\n",
	})
	m.disk = filepath.Join(shortRunDir(t, "missing"), "missing.sock")
	for i := range 2 {
		v, err := m.Check(context.Background(), Limits{Runnable: 100, MaxIOFull: 9.6}, "", true)
		if err != nil {
			t.Fatal(err)
		}
		if !containsError(v.Skipped, ErrNoIOSource) {
			t.Fatalf("Skipped = %v", v.Skipped)
		}
		var sentinel error
		for _, skipped := range v.Skipped {
			if errors.Is(skipped, ErrNoIOSource) {
				sentinel = skipped
				if skipped != ErrNoIOSource {
					t.Errorf("Skipped содержит обёртку: %v", skipped)
				}
			}
		}
		if i == 1 && sentinel != ErrNoIOSource {
			t.Errorf("сентинел второго замера = %v", sentinel)
		}
	}
}

func TestMeterSilentSourceDeadline(t *testing.T) {
	m, _ := fakeProc(t, map[string]string{
		"stat": stat, "pressure/io": "full avg10=0 avg60=0 avg300=0 total=1\n",
		"pressure/memory": "some avg10=0 avg60=0 avg300=0 total=1\n",
	})
	writeProc(t, m.procRoot, "pressure/io", "full avg10=0.5 avg60=12.5 avg300=1 total=1\n")
	m.disk = socket(t, func(conn net.Conn) { defer conn.Close(); _, _ = io.Copy(io.Discard, conn) })
	started := time.Now()
	// Окно свопа подменённый sleep проходит мгновенно и двигает total на 96 мс: откат даёт 9.6% за 1 с.
	v, err := m.Check(context.Background(), Limits{Runnable: 100, MaxIOFull: 9.6, SwapWindow: time.Second}, "", true)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(v.Skipped, ErrIOSourceFailed) || elapsed > 300*time.Millisecond {
		t.Errorf("таймаут: elapsed=%s skipped=%v (нужно само значение ErrIOSourceFailed)", elapsed, v.Skipped)
	}
	if v.Load.Disk != nil || v.Load.IOFull != 9.6 || v.Load.IOWindow != time.Second || v.Measure != IO {
		t.Errorf("откат при молчащем источнике = %+v", v)
	}
}

func TestMeterDiskOpenFromSource(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit float64
		want  string
	}{
		{"freeze busy", 9.6, IO},
		{"disk checks off", 100, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, now := fakeProc(t, map[string]string{
				"stat": stat, "pressure/io": "full avg10=0 avg60=0 avg300=0 total=1\n",
				"pressure/memory": "some avg10=0 avg60=0 avg300=0 total=1\n",
				"vmstat":          "pswpin 1\npswpout 1\n",
			})
			m.disk = socket(t, func(conn net.Conn) {
				defer conn.Close()
				_, _ = bufio.NewReader(conn).ReadBytes('\n')
				_, _ = fmt.Fprintf(conn, `{"v":1,"at":%q,"5s":{"io_full_ms":10},"open":{"open":true,"ms":340}}`+"\n", now.Format(time.RFC3339Nano))
			})
			v, err := m.Check(context.Background(), Limits{Runnable: 100, MaxIOFull: tc.limit}, "", true)
			if err != nil {
				t.Fatal(err)
			}
			if v.Load.Disk == nil || !v.Load.Disk.Open || v.Load.Disk.OpenMs != 340 || v.Measure != tc.want {
				t.Fatalf("Check = %+v, Disk %+v", v, v.Load.Disk)
			}
			if tc.want == IO && v.Why() != "disk freeze in progress for 340 ms" {
				t.Errorf("Why = %q", v.Why())
			}
		})
	}
}

func TestMeterIOErrorsAreCheckErrors(t *testing.T) {
	for _, ioBody := range []string{"full avg10=0 avg60=0 avg300=0 total=bad\n", "full avg10=0 avg60=0 avg300=0\n"} {
		m, _ := fakeProc(t, map[string]string{"stat": stat, "pressure/memory": "some avg10=0\n", "vmstat": "pswpin 1\npswpout 1\n"})
		writeProc(t, m.procRoot, "pressure/io", ioBody)
		m.sleep = func(context.Context, time.Duration) error { return nil }
		if _, err := m.Check(context.Background(), DefaultLimits, "", true); err == nil {
			t.Errorf("битый PSI total %q не вернул ошибку Check", ioBody)
		}
	}
	m, _ := fakeProc(t, map[string]string{"stat": stat, "pressure/memory": "some avg10=0\n", "vmstat": "pswpin 1\npswpout 1\n"})
	if err := os.Mkdir(filepath.Join(m.procRoot, "pressure", "io"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.sleep = func(context.Context, time.Duration) error { return nil }
	if _, err := m.Check(context.Background(), DefaultLimits, "", true); err == nil {
		t.Error("ошибка чтения PSI не вернула ошибку Check")
	}
}

func containsError(errs []error, target error) bool {
	for _, err := range errs {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// Ожидание под потолком io.max: системный io full гасится признанием источника, что в окне ждали
// только упёршиеся в потолок cgroup; заморозка — тем же признанием идущего случая.
func TestMeterDiskCapped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		five    string // поле capped окна 5s; пусто — нет поля (старый источник)
		open    string // объект open; пусто — нет
		want    string
		noCap   bool // в Skipped сентинел «нет признания потолков»
		failed  bool // источник нарушил протокол
		outside float64
	}{
		{"waits under caps only", `{"capped":true,"outside_ms":51,"capped_ms":1400}`, "", "", false, false, 51},
		{"waits outside caps", `{"capped":false,"outside_ms":900,"capped_ms":600}`, "", IO, false, false, 900},
		{"old source counts the system measure", "", "", IO, true, false, 0},
		{"freeze under caps", `{"capped":true,"outside_ms":20,"capped_ms":1400}`, `{"open":true,"ms":800,"capped":true}`, "", false, false, 20},
		{"freeze outside caps", `{"capped":true,"outside_ms":20,"capped_ms":1400}`, `{"open":true,"ms":800,"capped":false}`, IO, false, false, 20},
		{"freeze without its judgement", `{"capped":true,"outside_ms":20,"capped_ms":1400}`, `{"open":true,"ms":800}`, "", false, true, 0},
		{"freeze judged, window not", "", `{"open":true,"ms":800,"capped":true}`, "", false, true, 0},
		{"closed freeze judged, window not", "", `{"open":false,"capped":false}`, "", false, true, 0},
		{"freeze under caps, window outside", `{"capped":false,"outside_ms":900,"capped_ms":600}`, `{"open":true,"ms":800,"capped":true}`, IO, false, false, 900},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, now := fakeProc(t, map[string]string{
				"stat": stat, "pressure/io": "full avg10=0 avg60=0 avg300=0 total=1\n",
				"pressure/memory": "some avg10=0 avg60=0 avg300=0 total=1\n",
				"vmstat":          "pswpin 1\npswpout 1\n",
			})
			five := `"io_full_ms":1500`
			if tc.five != "" {
				five += `,"capped":` + tc.five
			}
			open := ""
			if tc.open != "" {
				open = `,"open":` + tc.open
			}
			m.disk = socket(t, func(conn net.Conn) {
				defer conn.Close()
				_, _ = bufio.NewReader(conn).ReadBytes('\n')
				_, _ = fmt.Fprintf(conn, `{"v":1,"at":%q,"5s":{%s}%s}`+"\n", now.Format(time.RFC3339Nano), five, open)
			})
			v, err := m.Check(context.Background(), Limits{Runnable: 100, MaxIOFull: 9.6}, "", true)
			if err != nil {
				t.Fatal(err)
			}
			if tc.failed {
				if v.Load.Disk != nil || !containsError(v.Skipped, ErrIOSourceFailed) {
					t.Fatalf("нарушение протокола принято: %+v, Disk %+v", v, v.Load.Disk)
				}
				return
			}
			if v.Measure != tc.want || containsError(v.Skipped, ErrNoCapJudgement) != tc.noCap {
				t.Fatalf("Check = %+v, Disk %+v", v, v.Load.Disk)
			}
			if c := v.Load.Disk.Five.Capped; tc.five != "" && (c == nil || c.OutsideMS != tc.outside) {
				t.Errorf("capped = %+v", c)
			}
			// Причина — давление окна, а не признанная под потолком заморозка.
			if tc.want == IO && v.Load.Disk.OpenCapped && !strings.HasPrefix(v.Why(), "IO pressure 30.0% of the last 5s") {
				t.Errorf("Why = %q", v.Why())
			}
		})
	}
}

// runDirTests holds the tests already moved into their own working directory.
var runDirTests sync.Map

// shortRunDir returns a new directory relative to the test's own temporary
// working directory, so a unix socket address in it stays under the path
// limit whatever the length of TMPDIR. The path is valid only in the test
// that got it: a subtest that calls shortRunDir moves to its own directory.
func shortRunDir(t *testing.T, prefix string) string {
	t.Helper()
	if _, moved := runDirTests.LoadOrStore(t, struct{}{}); !moved {
		t.Chdir(t.TempDir())
		t.Cleanup(func() { runDirTests.Delete(t) })
	}
	dir, err := os.MkdirTemp(".", prefix)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
