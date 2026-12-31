package main

import (
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

// A transcript with lines stored without their pictures says so once in a call about it. The answer itself is the
// same, and a search in all transcripts stays silent.
func TestCutLinesNotice(t *testing.T) {
	const notice = "урезанных строк 2: они длиннее 256 МиБ, картинок и вложений (а то и всего текста) в базе нет"
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"session", []string{dbOtherSession, "--role", "all", "--max", "0"}, 1},
		{"line", []string{dbOtherSession + ":2"}, 1},
		{"all", []string{"--all", "--since", "2026-10-25T00:00:00Z", "--until", "2026-10-26T00:00:00Z", "--role", "all", "--max", "0"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			ch := newFakeCH(t, paths, nil)
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			run := func() (string, string) {
				t.Helper()
				var out, stderr bytes.Buffer
				if code := start(tc.args, e.now, &out, &stderr); code != 0 {
					t.Fatalf("exit %d: %s", code, stderr.String())
				}
				return out.String(), stderr.String()
			}
			whole, quiet := run()
			ch.files[1].cutLines = 2
			out, stderr := run()
			if out != whole {
				t.Errorf("the answer changed:\n%s\nwas:\n%s", out, whole)
			}
			if strings.Contains(quiet, "урезанных") || strings.Count(stderr, notice) != tc.want {
				t.Errorf("stderr %q, want the notice %d times; without cut lines %q", stderr, tc.want, quiet)
			}
		})
	}
}

func TestCutLinesNoticeOfWaits(t *testing.T) {
	t.Parallel()
	e, files, _, ch := ownWaits(t)
	for i := range ch.files {
		if ch.files[i].path == files["plain"] {
			ch.files[i].cutLines = 2
		}
	}
	for _, args := range [][]string{{files["plain"], "--wait", waitProgram, "--q", "50"}, {files["plain"], "--wait-all"}} {
		if got := waitAnswer(t, e, args...); !strings.HasPrefix(got, "exit 0") || strings.Count(got, "урезанных строк 2") != 1 {
			t.Errorf("%q: %s", args, got)
		}
	}
}

// tl restore says of each transcript whose content in the database is shorter than what was loaded; with --list too.
func TestRestoreNotice(t *testing.T) {
	t.Parallel()
	e, _, paths, content := restoreCase(t)
	for name, act := range map[string]func(*restorer) error{
		"list":    func(r *restorer) error { return r.list(io.Discard) },
		"restore": func(r *restorer) error { return r.restore(io.Discard) },
	} {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			r := heldSet(t, e, t.TempDir(), paths, content)
			r.stderr = &stderr
			r.main.size = int64(len(content[paths[0]])) + 100
			r.files[0].size = int64(len(content[paths[1]]))
			if err := act(r); err != nil {
				t.Fatal(err)
			}
			if got := stderr.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, paths[0]+": в базе 6 байт из 106:") {
				t.Fatalf("stderr %q, want one notice, of the transcript", got)
			}
		})
	}
}
