package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/session"
)

const (
	tracedParent = "11111111-2222-3333-4444-555555555555"
	tracedFork   = "aaaaaaaa-2222-3333-4444-555555555555"
)

// tracesHome is a home with a temporary directory of its own.
type tracesHome struct {
	t         *testing.T
	home, tmp string
}

func newTracesHome(t *testing.T) *tracesHome {
	t.Helper()
	h := &tracesHome{t: t, home: t.TempDir()}
	h.tmp = filepath.Join(h.home, "tmp", "claude-"+strconv.Itoa(os.Getuid()))
	t.Setenv("HOME", h.home)
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("CLAUDE_CODE_TMPDIR", filepath.Dir(h.tmp))
	h.dir(session.ProjectsDir(h.home))
	return h
}

func (h *tracesHome) dir(path string) string {
	h.t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		h.t.Fatal(err)
	}
	return path
}

func (h *tracesHome) file(path, text string) {
	h.t.Helper()
	h.dir(filepath.Dir(path))
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *tracesHome) numbered(id string) string {
	return filepath.Join(h.tmp, "s", session.ScratchpadNumber(id))
}

func (h *tracesHome) transcript(id, folder string) {
	h.file(filepath.Join(session.ProjectsDir(h.home), "-p", id+".jsonl"), `{"scratchpadDirectory":"`+folder+`/scratchpad"}`+"\n")
}

func (h *tracesHome) record(pid int, id, start string) {
	h.file(filepath.Join(h.home, ".claude", "sessions", strconv.Itoa(pid)+".json"),
		fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%q}`, pid, id, start))
}

// live makes the session one of this process.
func (h *tracesHome) live(id string) {
	h.t.Helper()
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		h.t.Fatal(err)
	}
	h.record(os.Getpid(), id, stat.Start)
}

func (h *tracesHome) traces(code int, args ...string) tracesReport {
	h.t.Helper()
	var stdout, stderr bytes.Buffer
	if got := start(append([]string{"traces"}, args...), time.Now(), &stdout, &stderr); got != code {
		h.t.Fatalf("exit %d, want %d: %s", got, code, stderr.String())
	}
	var report tracesReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		h.t.Fatalf("%v in %s", err, stdout.String())
	}
	if (code != 0) != (len(report.Errors) > 0) || strings.Contains(stdout.String(), "null") {
		h.t.Fatalf("exit %d with %s", code, stdout.String())
	}
	return report
}

// tracedFolders are the folders of the only session asked for: path, + when it is removable, the others.
func tracedFolders(report *tracesReport) []string {
	var out []string
	for _, folder := range report.Sessions[0].Folders {
		var line strings.Builder
		line.WriteString(folder.Path)
		if folder.Removable {
			line.WriteString(" +")
		}
		for _, other := range folder.Others {
			line.WriteString(" " + other.Why + ":" + other.Session)
		}
		out = append(out, line.String())
	}
	return out
}

func wantFolders(t *testing.T, report *tracesReport, want ...string) {
	t.Helper()
	if got := tracedFolders(report); !slices.Equal(got, want) {
		t.Errorf("folders:\n %s\nwant:\n %s", strings.Join(got, "\n "), strings.Join(want, "\n "))
	}
}

func TestTracesFoldersOfBothLayouts(t *testing.T) {
	h := newTracesHome(t)
	numbered := h.dir(h.numbered(tracedParent))
	older := h.dir(filepath.Join(h.tmp, "-p", tracedParent))
	h.dir(h.numbered(tracedFork))
	report := h.traces(0, strings.ToUpper(tracedParent)) // the transcript is gone already
	wantFolders(t, &report, numbered+" +", older+" +")
	if report.Sessions[0].Transcript || report.Sessions[0].ID != tracedParent {
		t.Errorf("session = %+v", report.Sessions[0])
	}
	h.transcript(tracedParent, numbered)
	report = h.traces(0, tracedParent)
	wantFolders(t, &report, numbered+" +", older+" +")
	if !report.Sessions[0].Transcript {
		t.Error("the transcript is not seen")
	}
}

func TestTracesFolderOfAnotherDirectory(t *testing.T) {
	h := newTracesHome(t)
	given := h.dir(filepath.Join(h.home, "given", filepath.Base(h.tmp), "s", session.ScratchpadNumber(tracedParent)))
	report := h.traces(0, tracedParent)
	wantFolders(t, &report)
	report = h.traces(0, "--tmp", filepath.Join(h.home, "given"), tracedParent)
	wantFolders(t, &report, given+" +")
}

func TestTracesLiveForkInTheFolderOfItsParent(t *testing.T) {
	h := newTracesHome(t)
	folder := h.dir(h.numbered(tracedParent))
	h.transcript(tracedParent, folder)
	h.transcript(tracedFork, folder)
	h.live(tracedFork)
	for range 2 { // the second time from what the first has kept
		report := h.traces(0, tracedParent)
		wantFolders(t, &report, folder+" works-here:"+tracedFork)
	}
	report := h.traces(0, tracedFork)
	wantFolders(t, &report, folder+" owner:"+tracedParent)

	kept, err := os.ReadFile(filepath.Join(h.home, ".local", "state", "akit", "named-scratchpads.json"))
	if err != nil || !strings.Contains(string(kept), tracedFork+".jsonl") || strings.Contains(string(kept), tracedParent+".jsonl") {
		t.Errorf("kept = %s, %v; want the transcript of the live session only", kept, err)
	}

	h.file(filepath.Join(h.home, ".local", "state", "akit", "named-scratchpads.json"), "{") // broken: all is read again
	report = h.traces(0, tracedParent)
	wantFolders(t, &report, folder+" works-here:"+tracedFork)

	h.record(os.Getpid(), tracedFork, "1") // the PID went to another process
	report = h.traces(0, tracedParent)
	wantFolders(t, &report, folder+" +")
	h.record(os.Getpid(), tracedFork, "") // may be alive
	report = h.traces(0, tracedParent)
	wantFolders(t, &report, folder+" works-here:"+tracedFork)
	h.record(os.Getpid(), "", "") // whose it is nobody knows
	report = h.traces(exitRead, tracedParent)
	wantFolders(t, &report, folder)
}

func TestTracesTwoSessionsWithOneNumber(t *testing.T) {
	h := newTracesHome(t)
	const first, second = "00000000-0000-4000-8000-00000007472a", "00000000-0000-4000-8000-00000010360e" // found by trying
	if session.ScratchpadNumber(first) != session.ScratchpadNumber(second) {
		t.Fatal("the numbers differ")
	}
	folder := h.dir(h.numbered(first))
	h.transcript(second, folder)
	report := h.traces(0, first)
	wantFolders(t, &report, folder+" same-number:"+second)
	if err := os.Remove(filepath.Join(session.ProjectsDir(h.home), "-p", second+".jsonl")); err != nil {
		t.Fatal(err)
	}
	h.live(second) // it has just started and has no transcript
	report = h.traces(0, first)
	wantFolders(t, &report, folder+" same-number:"+second+" works-here:"+second)
}

func TestTracesRegistry(t *testing.T) {
	h := newTracesHome(t)
	h.live(tracedFork)
	h.record(1, tracedParent, "1") // the PID is of another process
	report := h.traces(0)
	want := []tracedRecord{{tracedParent, 1, "dead"}, {tracedFork, os.Getpid(), "alive"}}
	if !slices.Equal(report.Registry, want) {
		t.Errorf("registry = %+v, want %+v", report.Registry, want)
	}
	h.file(filepath.Join(h.home, ".claude", "sessions", "2.json"), "{")
	folder := h.dir(h.numbered(tracedParent))
	report = h.traces(exitRead, tracedParent)
	wantFolders(t, &report, folder)
	if !strings.Contains(report.Errors[0], "2.json") {
		t.Errorf("errors = %q", report.Errors)
	}
}

func TestTracesCodexFolders(t *testing.T) {
	h := newTracesHome(t)
	worker := h.dir(filepath.Join(h.home, ".local", "state", "worker", "task", "codex", "sessions"))
	h.dir(filepath.Join(h.home, ".codex", "sessions")) // not in the list
	listed := h.dir(filepath.Join(h.home, "runs", "a", "codex", "sessions"))
	list := filepath.Join(h.home, ".config", "akit", "codex-roots")
	h.file(list, "~/runs/*/codex/sessions\n~/none/sessions\n")
	if report := h.traces(0); !slices.Equal(report.CodexFolders, []string{worker, listed}) {
		t.Errorf("codex folders = %q", report.CodexFolders)
	}
	h.file(list, "~/runs/*/codex/sessions\nruns/sessions\n")
	if report := h.traces(exitRead); !slices.Equal(report.CodexFolders, []string{worker, listed}) || !strings.Contains(report.Errors[0], "line 2") {
		t.Errorf("codex folders = %q, errors %q", report.CodexFolders, report.Errors)
	}
}

func TestTracesUsage(t *testing.T) {
	h := newTracesHome(t)
	for _, args := range [][]string{{"1a2b3c4d"}, {"--tmp"}, {"--tmp", "relative"}, {"--json"}} {
		var stdout, stderr bytes.Buffer
		if got := start(append([]string{"traces"}, args...), time.Now(), &stdout, &stderr); got != exitUsage || stdout.Len() > 0 {
			t.Errorf("traces %q: exit %d, %s", args, got, stdout.String())
		}
	}
	if err := os.RemoveAll(session.ProjectsDir(h.home)); err != nil {
		t.Fatal(err)
	}
	h.traces(exitRead, tracedParent) // a wrong home is no empty answer
}

func (h *tracesHome) link(target, path string) {
	h.t.Helper()
	h.dir(filepath.Dir(path))
	if err := os.Symlink(target, path); err != nil {
		h.t.Fatal(err)
	}
}

func TestTracesSymbolicLinksDoNotHideALiveSession(t *testing.T) {
	t.Run("on the way to the folder", func(t *testing.T) {
		h := newTracesHome(t)
		storage := filepath.Join(h.home, "storage")
		folder := h.dir(filepath.Join(storage, session.ScratchpadNumber(tracedParent)))
		h.link(storage, filepath.Join(h.tmp, "s"))
		h.transcript(tracedFork, h.numbered(tracedParent))
		h.live(tracedFork)
		report := h.traces(0, tracedParent)
		wantFolders(t, &report, folder+" works-here:"+tracedFork)
	})
	t.Run("to the folder of another session", func(t *testing.T) {
		h := newTracesHome(t)
		folder := h.dir(h.numbered(tracedFork))
		h.link(folder, h.numbered(tracedParent))
		h.live(tracedFork)
		report := h.traces(0, tracedParent)
		wantFolders(t, &report, folder+" owner:"+tracedFork+" works-here:"+tracedFork)
	})
	t.Run("from the folder of another session", func(t *testing.T) {
		h := newTracesHome(t)
		folder := h.dir(h.numbered(tracedParent))
		h.link(folder, h.numbered(tracedFork))
		h.live(tracedFork)
		report := h.traces(0, tracedParent)
		wantFolders(t, &report, folder+" works-here:"+tracedFork)
	})
	t.Run("to a folder inside", func(t *testing.T) {
		h := newTracesHome(t)
		folder := h.dir(h.numbered(tracedParent))
		inside := h.dir(filepath.Join(folder, "tmp", filepath.Base(h.tmp), "s", session.ScratchpadNumber(tracedFork)))
		h.transcript(tracedFork, inside)
		h.live(tracedFork)
		report := h.traces(0, tracedParent)
		wantFolders(t, &report, folder+" works-here:"+tracedFork)
	})
	t.Run("to a project of the older layout", func(t *testing.T) {
		h := newTracesHome(t)
		folder := h.dir(filepath.Join(h.home, "storage", tracedParent))
		h.link(filepath.Dir(folder), filepath.Join(h.tmp, "-p"))
		report := h.traces(0, tracedParent)
		wantFolders(t, &report, folder+" +")
	})
	t.Run("to the folder of a session with the same number", func(t *testing.T) {
		h := newTracesHome(t)
		const first, second = "00000000-0000-4000-8000-00000007472a", "00000000-0000-4000-8000-00000010360e"
		folder := h.dir(h.numbered(first))
		h.link(h.dir(filepath.Join(h.home, "moved")), filepath.Join(session.ProjectsDir(h.home), "-p", second))
		report := h.traces(0, first)
		wantFolders(t, &report, folder+" same-number:"+second)
	})
	t.Run("to a folder of the user", func(t *testing.T) {
		h := newTracesHome(t)
		work := h.dir(filepath.Join(h.home, "work"))
		h.link(work, h.numbered(tracedParent))
		h.transcript(tracedParent, h.numbered(tracedParent))
		report := h.traces(0, tracedParent)
		wantFolders(t, &report, work)
	})
	t.Run("to the project and the transcript", func(t *testing.T) {
		h := newTracesHome(t)
		folder := h.dir(h.numbered(tracedParent))
		h.live(tracedFork)
		h.transcript(tracedFork, folder)
		project := filepath.Join(session.ProjectsDir(h.home), "-p")
		moved := filepath.Join(h.home, "moved")
		if err := os.Rename(project, moved); err != nil {
			t.Fatal(err)
		}
		h.link(moved, project)
		report := h.traces(0, tracedParent)
		wantFolders(t, &report, folder+" works-here:"+tracedFork)

		transcript := filepath.Join(moved, tracedFork+".jsonl")
		if err := os.Rename(transcript, filepath.Join(h.home, "agent")); err != nil {
			t.Fatal(err)
		}
		h.link(filepath.Join(h.home, "agent"), filepath.Join(moved, tracedFork, "subagents", "agent-1.jsonl"))
		report = h.traces(0, tracedParent)
		wantFolders(t, &report, folder+" works-here:"+tracedFork)
	})
}

func TestTracesAFileIsNoFolder(t *testing.T) {
	h := newTracesHome(t)
	h.file(h.numbered(tracedParent), "")
	h.transcript(tracedParent, h.numbered(tracedParent))
	report := h.traces(0, tracedParent)
	wantFolders(t, &report)
}

func TestTracesOneNumberOfSessionsWithoutTranscripts(t *testing.T) {
	h := newTracesHome(t)
	const first, second = "00000000-0000-4000-8000-00000007472a", "00000000-0000-4000-8000-00000010360e"
	folder := h.dir(h.numbered(first))
	report := h.traces(0, first, second)
	wantFolders(t, &report, folder+" same-number:"+second)
	h.record(1, second, "1") // dead
	report = h.traces(0, first)
	wantFolders(t, &report, folder+" same-number:"+second)
}

func TestTracesTellsOfWhatItCannotTrust(t *testing.T) {
	h := newTracesHome(t)
	folder := h.dir(h.numbered(tracedParent))
	h.traces(0, tracedParent)
	if err := os.Chmod(filepath.Join(h.home, ".local", "state", "akit", "named-scratchpads.json"), 0); err != nil {
		t.Fatal(err)
	}
	report := h.traces(exitRead, tracedParent)
	wantFolders(t, &report, folder)
	report = h.traces(0, tracedParent) // replaced by the call before
	wantFolders(t, &report, folder+" +")

	t.Setenv("CLAUDE_CODE_TMPDIR", "tmp")
	h.traces(exitRead, tracedParent)
}
