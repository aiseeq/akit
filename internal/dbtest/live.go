package dbtest

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Live returns the address of the server a live test works with; without AKIT_CLICKHOUSE_URL the test is skipped. No
// address is taken by default: the usual one belongs to the database of the machine. The task test-live chooses the tests
// by name, so one with another name fails wherever it runs.
func Live(t testing.TB) string {
	t.Helper()
	if !strings.HasPrefix(t.Name(), "TestLive") {
		t.Fatalf("%s needs a server and is not named TestLive...: test-live would leave it out", t.Name())
	}
	base := os.Getenv("AKIT_CLICKHOUSE_URL")
	if base == "" {
		t.Skip("needs a ClickHouse server for tests: graft test-live (go run ./internal/livetest) starts one")
	}
	return base
}

// Loader is the tlfeed of this tree with a database of its own on the server of a live test, dropped after the test.
type Loader struct {
	DB                   string
	base, bin, home, run string
}

// NewLoader builds tlfeed for the transcripts under home and points the tools that read a database at the new one, which
// is empty until Run.
func NewLoader(t testing.TB, base, home string) *Loader {
	t.Helper()
	l := &Loader{DB: fmt.Sprintf("live_test_%08x", rand.Uint32()), base: base, bin: BuildTlfeed(t), home: home, run: t.TempDir()}
	t.Cleanup(func() {
		client := http.Client{Timeout: time.Minute}
		resp, err := client.Post(base+"/", "text/plain", strings.NewReader("DROP DATABASE IF EXISTS "+l.DB+" SYNC"))
		if err != nil {
			t.Errorf("drop %s: %v", l.DB, err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
			t.Errorf("drop %s: %s %s %v", l.DB, resp.Status, body, err)
		}
	})
	t.Setenv("TL_CLICKHOUSE_URL", base)
	t.Setenv("TL_CLICKHOUSE_DB", l.DB)
	return l
}

// Run runs tlfeed with the arguments of its mode to its end.
func (l *Loader) Run(t testing.TB, mode ...string) {
	t.Helper()
	cmd := exec.Command(l.bin, append([]string{"--url", l.base, "--db", l.DB, "--home", l.home, "--state", ""}, mode...)...)
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+l.run, "XDG_STATE_HOME="+l.run)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tlfeed %q: %v\n%s", mode, err, out)
	}
}

// LoadSamples loads the transcripts claude.jsonl and codex.jsonl of the folder samples into a new database, each with a
// line of 200 KB added and a last one that has no end yet, and returns the paths they were loaded from.
func LoadSamples(t testing.TB, base, samples string) []string {
	t.Helper()
	home := t.TempDir()
	paths := []string{
		filepath.Join(home, ".claude", "projects", "synthetic-project", "11111111-2222-4333-8444-555555555555.jsonl"),
		filepath.Join(home, ".codex", "sessions", "2026", "10", "25", "rollout-2026-10-25T10-47-55-01a172ac-0000-7000-8000-000000000001.jsonl"),
	}
	for i, name := range []string{"claude.jsonl", "codex.jsonl"} {
		data, err := os.ReadFile(filepath.Join(samples, name))
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, `{"type":"note","text":"`+strings.Repeat("слово\\n", 200<<10/12)+"\"}\n"+`{"type":"no`...)
		if err := os.MkdirAll(filepath.Dir(paths[i]), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths[i], data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	NewLoader(t, base, home).Run(t, "--once")
	return paths
}
