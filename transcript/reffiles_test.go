package transcript

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// refDB is a database that answers every query with rows and keeps the parameters of the queries.
func refDB(t *testing.T, rows ...string) (client *transcriptdb.Client, queries *[]string) {
	t.Helper()
	queries = new([]string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		q := r.URL.Query()
		*queries = append(*queries, q.Get("param_find_id_0")+"|"+q.Get("param_find_paths")+"|"+string(body))
		_, _ = fmt.Fprintln(w, strings.Join(rows, "\n"))
	}))
	t.Cleanup(srv.Close)
	client, err := transcriptdb.New(srv.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	return client, queries
}

func writeLiveSession(t *testing.T, home, name, id string) {
	t.Helper()
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(session.Info{Pid: os.Getpid(), SessionID: id, ProcStart: stat.Start, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", os.Getpid())), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRefFilesAsksForTheFilesOfTheReference(t *testing.T) {
	base := t.TempDir()
	home, store := filepath.Join(base, "home"), filepath.Join(base, "store")
	for _, dir := range []string{filepath.Join(home, ".claude"), filepath.Join(store, "p")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(store, filepath.Join(home, ".claude", "projects")); err != nil {
		t.Fatal(err)
	}
	real, stored := filepath.Join(store, "p", "a.jsonl"), filepath.Join(home, ".claude", "projects", "p", "a.jsonl")
	if err := os.WriteFile(real, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const live = "0199aaaa-0000-7000-8000-000000000001"
	writeLiveSession(t, home, "live-name", live)
	for _, tc := range []struct{ name, ref, id, path string }{
		{"id and line", "id:abcdef12:7", "abcdef12", ""},
		{"id", "abcdef", "abcdef", ""},
		{"short id", "abcde", "", ""},
		{"live session", "live-name", live, ""},
		{"line of a live session", "live-name:12", live, ""},
		{"stored path", stored, "", stored},
		{"path the store resolves to", real, "", stored},
		{"path with ..", filepath.Dir(stored) + "/../p/a.jsonl", "", stored},
		{"path from home", "~/.claude/projects/p/a.jsonl", "", stored},
		{"path and line", real + ":3", "", stored},
		{"path out of the store", "/none/b.jsonl", "", "/none/b.jsonl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, queries := refDB(t)
			if _, err := RefFiles(t.Context(), client, home, tc.ref); err != nil {
				t.Fatal(err)
			}
			if tc.id == "" && tc.path == "" {
				if len(*queries) > 0 {
					t.Fatalf("a reference to no file asks the database: %q", *queries)
				}
				return
			}
			if len(*queries) != 1 {
				t.Fatalf("queries = %q, want one", *queries)
			}
			q := strings.SplitN((*queries)[0], "|", 3)
			path := ""
			if tc.path != "" {
				path = transcriptdb.Strings([]string{tc.path})
			}
			if q[0] != tc.id || q[1] != path {
				t.Errorf("asks for id %q, path %q; want %q, %q", q[0], q[1], tc.id, path)
			}
			cond := "path IN {find_paths:Array(String)}"
			if tc.id != "" {
				cond = "(kind != 'codex-ext' AND (startsWith(session, {find_id_0:String}) OR position(path, {find_id_0:String}) > 0))"
			}
			if !strings.Contains(q[2], "WHERE "+cond+" SETTINGS") {
				t.Errorf("the query has no condition %q: %s", cond, q[2])
			}
		})
	}
}

func TestRefFilesGivesTheLastLoadedRowOfAPath(t *testing.T) {
	client, _ := refDB(t,
		`{"file_id":1,"path":"/s/a.jsonl","loaded_ms":10}`, `{"file_id":2,"path":"/s/a.jsonl","loaded_ms":20}`,
		`{"file_id":3,"path":"/s/b.jsonl","loaded_ms":20}`, `{"file_id":4,"path":"/s/b.jsonl","loaded_ms":10}`)
	files, err := RefFiles(t.Context(), client, t.TempDir(), "abcdef12")
	if err != nil {
		t.Fatal(err)
	}
	var ids []uint64
	for _, f := range files {
		ids = append(ids, f.ID)
	}
	if !slices.Equal(ids, []uint64{2, 3}) {
		t.Errorf("files = %v, want 2 and 3", ids)
	}
}

func TestRefFilesComeWithAnErrorOfTheRegistry(t *testing.T) {
	home := t.TempDir()
	writeLiveSession(t, home, "live-name", "0199aaaa-0000-7000-8000-000000000001")
	if err := os.WriteFile(filepath.Join(home, ".claude", "sessions", "1.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	client, queries := refDB(t, `{"file_id":1,"path":"/s/a.jsonl"}`)
	files, err := RefFiles(t.Context(), client, home, "live-name")
	if len(files) != 1 || len(*queries) != 1 || !strings.HasPrefix((*queries)[0], "0199aaaa-") {
		t.Errorf("files = %v, queries = %q", files, *queries)
	}
	if err == nil || !strings.Contains(err.Error(), "read live session names") {
		t.Errorf("error = %v, want the registry's", err)
	}
	if _, err := RefFiles(t.Context(), client, home, "abc"); err == nil {
		t.Error("the registry's error is lost for a reference to no file")
	}
}
