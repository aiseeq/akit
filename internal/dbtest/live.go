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

// ServerEnv names the server of a live test, which writes to it. Only internal/livetest sets it, to a server of its own:
// no other tool reads it, so an address left in a shell for one of them never points a test at the database of the machine.
const ServerEnv = "AKIT_LIVETEST_SERVER"

// Live returns the address of the server a live test works with; without ServerEnv the test is skipped. The task test-live
// chooses the tests by name, so one with another name fails wherever it runs.
func Live(t testing.TB) string {
	t.Helper()
	if !strings.HasPrefix(t.Name(), "TestLive") {
		t.Fatalf("%s needs a server and is not named TestLive...: test-live would leave it out", t.Name())
	}
	base := os.Getenv(ServerEnv)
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
	t.Cleanup(func() { l.query(t, "DROP DATABASE IF EXISTS "+l.DB+" SYNC") })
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

// RunForTools loads the transcripts once and leaves the state file of the loader where the tools look for it: by it they
// tell that the database is fresh and read it.
func (l *Loader) RunForTools(t testing.TB) {
	t.Helper()
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("TL_BACKEND", "db")
	l.Run(t, "--once", "--state", filepath.Join(state, "akit", "tlfeed", "state.json"))
}

// CheckQueries fails the test unless the server has given rows to every one of these queries of the tool in the database of
// l, and when it has refused any query of the tool there. The key is the name of a query, the value a piece of its SQL that
// tells it from another query of the same name, or "".
func (l *Loader) CheckQueries(t testing.TB, tool string, queries map[string]string) {
	t.Helper()
	l.query(t, "SYSTEM FLUSH LOGS")
	of := " FROM system.query_log WHERE current_database = '" + l.DB + "' AND type != 'QueryStart' AND startsWith(log_comment, '" + tool + ":')"
	if refused := l.query(t, "SELECT DISTINCT log_comment, exception"+of+" AND type != 'QueryFinish'"); refused != "" {
		t.Errorf("the server refused:\n%s", refused)
	}
	for name, piece := range queries {
		if l.query(t, "SELECT count()"+of+" AND type = 'QueryFinish' AND result_rows > 0 AND log_comment = '"+tool+":"+name+"' AND position(query, '"+piece+"') > 0") == "0\n" {
			t.Errorf("the server gave no rows to %s:%s", tool, name)
		}
	}
}

// query runs one statement on the server and returns what it answers.
func (l *Loader) query(t testing.TB, sql string) string {
	t.Helper()
	client := http.Client{Timeout: time.Minute}
	resp, err := client.Post(l.base+"/", "text/plain", strings.NewReader(sql))
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	defer resp.Body.Close()
	const most = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, most))
	if err != nil || resp.StatusCode != http.StatusOK || len(body) == most {
		t.Fatalf("%s: %s, %d bytes: %.4096s %v", sql, resp.Status, len(body), body, err)
	}
	return string(body)
}

// LoadSamples loads the transcripts claude.jsonl and codex.jsonl of the folder samples into a new database, each with a
// line of 200 KB added, and returns the paths they were loaded from. Each is there twice: whole, which is read from the
// database, and with a last line that has no end yet, which Open reads from disk. The whole rollout is one of a worker.
func LoadSamples(t testing.TB, base, samples string) []string {
	t.Helper()
	home := t.TempDir()
	claude, day := filepath.Join(home, ".claude", "projects", "synthetic-project"), filepath.Join("sessions", "2026", "10", "25")
	var paths []string
	for _, f := range []struct{ sample, path, tail string }{
		{"claude.jsonl", filepath.Join(claude, "11111111-2222-4333-8444-555555555555.jsonl"), ""},
		{"claude.jsonl", filepath.Join(claude, "11111111-2222-4333-8444-666666666666.jsonl"), `{"type":"no`},
		{"codex.jsonl", filepath.Join(home, ".local", "state", "worker", "synthetic-task", "codex", day, "rollout-2026-10-25T10-47-55-01a172ac-0000-7000-8000-000000000001.jsonl"), ""},
		{"codex.jsonl", filepath.Join(home, ".codex", day, "rollout-2026-10-25T10-47-55-01a172ac-0000-7000-8000-000000000002.jsonl"), `{"type":"no`},
	} {
		data, err := os.ReadFile(filepath.Join(samples, f.sample))
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, `{"type":"note","text":"`+strings.Repeat("слово\\n", 200<<10/12)+"\"}\n"+f.tail...)
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, f.path)
	}
	NewLoader(t, base, home).Run(t, "--once")
	return paths
}
