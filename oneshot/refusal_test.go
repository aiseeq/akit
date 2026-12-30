package oneshot

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/price"
	"github.com/aiseeq/akit/v2/proc"
)

func TestEffort(t *testing.T) {
	for in, want := range map[string]string{"": "high", " High ": "high", "XHIGH": "xhigh", "high": "high"} {
		if got, err := Effort(in); err != nil || got != want {
			t.Errorf("Effort(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for in, ok := range map[string]bool{"high": true, "xhigh": true, "": false, " High ": false, "High": false, "medium": false, "max": false} {
		if err := CheckEffort(in); (err == nil) != ok {
			t.Errorf("CheckEffort(%q) = %v", in, err)
		}
	}
}

func TestCodexRefusalIsTyped(t *testing.T) {
	message := strings.Repeat("a", 400) + " usage limit reached"
	turn := `{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":800,"output_tokens":50}}` + "\n"
	stdout := turn + `{"type":"error","message":"Reconnecting... 1/5"}
{"type":"turn.failed","error":{"message":"` + message + `"}}
{"type":"item.completed","item":{"type":"agent_message","text":"→ turn.completed"}}`
	usage := price.Usage{Input: 200, CacheRead: 800, Output: 50}
	ask := func() (Result, *Refusal, error) {
		res, err := Ask(context.Background(), Request{Model: "sol", Input: "x", Approved: approved(t)})
		var refusal *Refusal
		if !errors.As(err, &refusal) {
			t.Fatalf("err %v is not a refusal", err)
		}
		return res, refusal, err
	}

	fakeCLI(t, "codex", stdout)
	res, refusal, err := ask()
	if refusal.CLI != "codex" || refusal.Message != message || refusal.Err != nil || res.Usage != usage || res.Text != "" {
		t.Errorf("code 0: %+v, usage %+v, text %q", refusal, res.Usage, res.Text)
	}
	if text := err.Error(); len(text) > 400 || !strings.Contains(text, "usage limit reached") {
		t.Errorf("code 0: text %q", text)
	}

	fakeFailing(t, "codex", stdout, "")
	res, refusal, err = ask()
	var exit *exec.ExitError
	if refusal.Message != message || !errors.As(refusal.Err, &exit) || !errors.As(err, &exit) || res.Usage != usage {
		t.Errorf("code 1: %+v, usage %+v", refusal, res.Usage)
	}

	fakeCLI(t, "codex", `{"type":"error","message":"no credits"}`)
	if _, refusal, _ = ask(); refusal.Message != "no credits" {
		t.Errorf("only an error event: %+v", refusal)
	}
}

func TestCodexTurnAfterAFailedOneIsTheAnswer(t *testing.T) {
	fakeCLI(t, "codex", `{"type":"turn.failed","error":{"message":"overloaded"}}
{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}
{"type":"turn.completed","usage":{}}`)
	if res, err := Ask(context.Background(), Request{Model: "sol", Input: "x", Approved: approved(t)}); err != nil || res.Text != "ok" {
		t.Errorf("%q, %v", res.Text, err)
	}
}

// An error before a turn that succeeded is not the reason of a later failure.
func TestCodexErrorBeforeASuccessfulTurnIsNoRefusal(t *testing.T) {
	fakeFailing(t, "codex", `{"type":"error","message":"out of credits"}
{"type":"turn.failed","error":{"message":"out of credits"}}
{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}
{"type":"turn.completed","usage":{}}`, "disk error")
	_, err := Ask(context.Background(), Request{Model: "sol", Input: "x", Approved: approved(t)})
	var refusal *Refusal
	if errors.As(err, &refusal) || err == nil || strings.Contains(err.Error(), "credits") || !strings.Contains(err.Error(), "disk error") {
		t.Errorf("err %v", err)
	}
}

// codex that dies while it reconnects leaves only error events: nothing has refused the request.
func TestCodexThatDiedReconnectingIsNoRefusal(t *testing.T) {
	const lost = "Reconnecting... waiting for network (Connection failed: error sending request)"
	cli := script(t, `echo '{"type":"turn.started"}'; echo '{"type":"error","message":"`+lost+`"}'; echo "out of memory" >&2; kill -KILL $$`)
	_, err := Ask(context.Background(), Request{Model: "sol", CLI: cli, Input: "x", Approved: approved(t)})
	if err == nil || !strings.Contains(err.Error(), lost) || !strings.Contains(err.Error(), "out of memory") {
		t.Fatalf("err %v, want the event and stderr in it", err)
	}
	if refusal, ok := errors.AsType[*Refusal](err); ok {
		t.Errorf("a refusal %q", refusal.Message)
	}
}

func TestClaudeRefusalIsTyped(t *testing.T) {
	message := strings.Repeat("b", 400) + " limit"
	out := `{"type":"result","is_error":true,"result":"` + message + `","usage":{"input_tokens":3}}`
	for name, fail := range map[string]bool{"code 0": false, "code 1": true} {
		if fail {
			fakeFailing(t, "claude", out, "noise")
		} else {
			fakeCLI(t, "claude", out)
		}
		res, err := Ask(context.Background(), Request{Model: "opus", Input: "x", Approved: approved(t)})
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.CLI != "claude" || refusal.Message != message || (refusal.Err != nil) != fail || res.Usage.Input != 3 {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
	fakeFailing(t, "claude", "", "not logged in")
	_, err := Ask(context.Background(), Request{Model: "opus", Input: "x", Approved: approved(t)})
	var refusal *Refusal
	if errors.As(err, &refusal) || err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Errorf("only stderr: %v", err)
	}
}

// A call that was cut by its deadline is not a refusal of the model, whatever codex wrote before.
func TestTimeoutIsNotARefusal(t *testing.T) {
	cli := script(t, "echo '{\"type\":\"error\",\"message\":\"Reconnecting... 1/5\"}'\nsleep 10")
	_, err := Ask(context.Background(), Request{Model: "sol", CLI: cli, Input: "x", Timeout: 200 * time.Millisecond, Approved: approved(t)})
	var refusal *Refusal
	if errors.As(err, &refusal) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "Reconnecting") {
		t.Errorf("err %v", err)
	}
}

// script writes an executable that is in no PATH.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cli")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCancelStopsTheDescendants(t *testing.T) {
	t.Run("own group", func(t *testing.T) { cancelStopsTheDescendants(t, false) })
	t.Run("same group", func(t *testing.T) { cancelStopsTheDescendants(t, true) })
}

func cancelStopsTheDescendants(t *testing.T, sameGroup bool) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pid")
	cli := script(t, "sleep 60 >/dev/null 2>&1 &\necho $! > "+pidFile+".new\nmv "+pidFile+".new "+pidFile+"\nwait")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	req := Request{Model: "opus", CLI: cli, Input: "x", SameGroup: sameGroup, Approved: approved(t)}
	go func() { _, err := Ask(ctx, req); done <- err }()
	var pid int
	wait(t, "the child started", func() bool {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
		return err == nil
	})
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	wait(t, "the grandchild is gone", func() bool { return gone(pid) })
}

// gone tells a process that has ended, a zombie too.
func gone(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) || bytes.Contains(stat, []byte(") Z "))
}

// The group decides whether Ctrl-C of the terminal reaches the CLI.
func TestGroupOfTheCLI(t *testing.T) {
	for _, same := range []bool{false, true} {
		out := filepath.Join(t.TempDir(), "group")
		cli := script(t, "echo $$ $(cut -d' ' -f5 /proc/$$/stat) > "+out+"\necho '{\"result\":\"ok\"}'")
		if _, err := Ask(context.Background(), Request{Model: "opus", CLI: cli, Input: "x", SameGroup: same, Approved: approved(t)}); err != nil {
			t.Fatal(err)
		}
		pid, group, _ := strings.Cut(strings.TrimSpace(read(t, out)), " ")
		want := pid
		if same {
			want = strconv.Itoa(syscall.Getpgrp())
		}
		if group != want {
			t.Errorf("SameGroup %v: the CLI %s is in the group %s, want %s", same, pid, group, want)
		}
	}
}

// The group is the caller's own here: the cancellation must stop the CLI and nothing else in it.
func TestCancelInTheSameGroupStopsOnlyTheCLI(t *testing.T) {
	neighbour := exec.Command("sleep", "60")
	if err := neighbour.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if gone(neighbour.Process.Pid) {
			t.Error("a neighbour in the group is gone")
		}
		if _, err := proc.StopCmd(neighbour, 0, syscall.SIGKILL); err != nil {
			t.Errorf("stop the neighbour: %v", err)
		}
		_ = neighbour.Wait()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan *exec.Cmd, 1)
	req := Request{Model: "opus", CLI: script(t, "exec sleep 60"), Input: "x", SameGroup: true, Approved: approved(t),
		Run: func(cmd *exec.Cmd) error {
			if err := cmd.Start(); err != nil {
				return err
			}
			started <- cmd
			return cmd.Wait()
		}}
	done := make(chan error, 1)
	go func() { _, err := Ask(ctx, req); done <- err }()
	cmd := <-started
	if group, err := syscall.Getpgid(cmd.Process.Pid); err != nil || group != syscall.Getpgrp() {
		t.Errorf("the CLI is in the group %d, %v; want the caller's %d", group, err, syscall.Getpgrp())
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the cancellation did not stop the CLI")
	}
}

// claude may exit with an error and an answer without is_error: its text is then the only reason there is.
func TestClaudeFailureKeepsTheTextOfItsJSON(t *testing.T) {
	for out, want := range map[string]string{
		`{"result":"Claude AI usage limit reached"}`:                                     "usage limit",
		`{"result":"","errors":["out of budget"]}`:                                       "out of budget",
		`{"result":"token sk-ant-api03-` + strings.Repeat("Ab1", 31) + `-AAAAAAAA bad"}`: "bad",
	} {
		fakeFailing(t, "claude", out, "")
		_, err := Ask(context.Background(), Request{Model: "opus", Input: "x", Approved: approved(t)})
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "Ab1Ab1") {
			t.Errorf("%s: err %v, want %q in it", out, err, want)
		}
		if refusal, ok := errors.AsType[*Refusal](err); ok {
			t.Errorf("a refusal %q without is_error", refusal.Message)
		}
	}
}

type writer func([]byte) (int, error)

func (w writer) Write(p []byte) (int, error) { return w(p) }

// The text may be an answer, and callers log the error: only a failure of claude itself puts it there.
func TestAnswerStaysOutOfOtherErrors(t *testing.T) {
	const answer = `{"type":"result","result":"the whole answer","usage":{"input_tokens":3}}`
	slow := script(t, "echo '"+answer+"'; exec sleep 60")
	quick := script(t, "echo '"+answer+"'")
	for name, req := range map[string]Request{
		"deadline":   {CLI: slow, Timeout: 300 * time.Millisecond},
		"Run failed": {CLI: quick, Run: func(cmd *exec.Cmd) error { return errors.Join(cmd.Run(), errors.New("no record")) }},
		// Another process of the caller failed, not claude.
		"Run's own child": {CLI: quick, Run: func(cmd *exec.Cmd) error { return errors.Join(cmd.Run(), exec.Command("false").Run()) }},
		"Stream's child":  {CLI: quick, Stream: writer(func([]byte) (int, error) { return 0, exec.Command("false").Run() })},
		"broken shape":    {CLI: script(t, `echo '{"result":"the whole answer","usage":{"input_tokens":"3"}}'; exit 1`)},
		"killed":          {CLI: script(t, "echo '"+answer+"'; kill -KILL $$")},
	} {
		req.Model, req.Input, req.Approved = "opus", "x", approved(t)
		if _, err := Ask(context.Background(), req); err == nil || strings.Contains(err.Error(), "whole answer") {
			t.Errorf("%s: err %v", name, err)
		}
	}
}

func wait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no sign that " + what)
		}
	}
}

func TestEnvAndCLIOfTheCaller(t *testing.T) {
	t.Setenv("OF_THE_PROCESS", "1")
	fakeCLI(t, "codex", `{"type":"item.completed","item":{"type":"agent_message","text":"from PATH"}}`)
	out := filepath.Join(t.TempDir(), "env")
	cli := script(t, "env > "+out+`
echo '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}'`)
	res, err := Ask(context.Background(), Request{Model: "sol", CLI: cli, Input: "x", CodexHome: "/chosen", Approved: approved(t),
		Env: []string{"PATH=" + os.Getenv("PATH"), "OF_THE_CALLER=2", "CODEX_HOME=/other", "CLAUDECODE=1", "CLAUDE_PID=7"}})
	if err != nil || res.Text != "ok" {
		t.Fatalf("%q, %v", res.Text, err)
	}
	for name, want := range map[string][]string{"OF_THE_PROCESS": nil, "OF_THE_CALLER": {"2"}, "CODEX_HOME": {"/chosen"}, "CLAUDECODE": nil, "CLAUDE_PID": nil} {
		if got := envValue(t, out, name); !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestStream(t *testing.T) {
	var stream bytes.Buffer
	events := `{"type":"system","subtype":"init"}
{"type":"assistant","message":{"content":[{"type":"text","text":"{\"type\":\"result\"}"}]}}
{"type":"result","is_error":false,"result":"answer","usage":{"input_tokens":3,"output_tokens":4}}
{"type":"system","subtype":"end"}`
	dir := fakeCLI(t, "claude", events)
	res, err := Ask(context.Background(), Request{Model: "opus", Input: "x", Stream: &stream, Approved: approved(t)})
	if err != nil || res.Text != "answer" || res.Usage.Input != 3 || res.Usage.Output != 4 {
		t.Errorf("claude: %+v, %v", res, err)
	}
	if stream.String() != events+"\n" {
		t.Errorf("claude stream: %q", stream.String())
	}
	if args := read(t, dir+"/args"); !strings.Contains(args, "--output-format\nstream-json\n--verbose\n") {
		t.Errorf("args: %s", args)
	}

	stream.Reset()
	answer := `{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}`
	fakeCLI(t, "codex", answer)
	if res, err := Ask(context.Background(), Request{Model: "sol", Input: "x", Stream: &stream, Approved: approved(t)}); err != nil || res.Text != "ok" || stream.String() != answer+"\n" {
		t.Errorf("codex: %+v, %v, stream %q", res, err, stream.String())
	}
}

// A call that waited for background work writes a result for each part: the answer and the usage are in all of them.
func TestStreamOfSeveralResults(t *testing.T) {
	const first = `{"type":"result","is_error":false,"result":"answer","usage":{"input_tokens":74,"output_tokens":18348,"cache_creation_input_tokens":5,"cache_read_input_tokens":7}}` + "\n"
	ask := func(last string) (Result, error) {
		fakeCLI(t, "claude", first+last)
		return Ask(context.Background(), Request{Model: "opus", Input: "x", Stream: io.Discard, Approved: approved(t)})
	}
	want := price.Usage{Input: 80, Output: 18882, CacheWrite: 15, CacheRead: 27}
	const usage = `"usage":{"input_tokens":6,"output_tokens":534,"cache_creation_input_tokens":10,"cache_read_input_tokens":20}}`
	if res, err := ask(`{"type":"result","is_error":false,"result":"done",` + usage); err != nil || res.Text != "answer\n\ndone" || res.Usage != want {
		t.Errorf("%+v, %v", res, err)
	}
	res, err := ask(`{"type":"result","is_error":true,"result":"limit",` + usage)
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Message != "limit" || res.Usage != want {
		t.Errorf("refused at the end: %+v, %v", res, err)
	}
	fakeCLI(t, "claude", `{"type":"system"}`)
	if _, err := Ask(context.Background(), Request{Model: "opus", Input: "x", Stream: io.Discard, Approved: approved(t)}); err == nil {
		t.Error("a stream without a result is no error")
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

// The deadline only bounds a broken test: the call ends by the error of the writer.
func TestStreamErrorStopsTheCall(t *testing.T) {
	broken := errors.New("broken pipe of the reader")
	cli := script(t, "echo '{\"type\":\"error\",\"message\":\"Reconnecting... 1/5\"}'\nsleep 60")
	_, err := Ask(context.Background(), Request{Model: "sol", CLI: cli, Input: "x", Timeout: 20 * time.Second, Stream: failingWriter{broken}, Approved: approved(t)})
	var refusal *Refusal
	if !errors.Is(err, broken) || errors.As(err, &refusal) || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err %v", err)
	}
}

// The answer of the model does not hide that the caller did not get the stderr, whatever the exit code.
func TestStderrErrorIsNotARefusal(t *testing.T) {
	broken := errors.New("no space left")
	for _, code := range []string{"0", "1"} {
		cli := script(t, `echo "bwrap: no such file" >&2; echo '{"type":"result","is_error":true,"result":"limit"}'; exit `+code)
		for name, stream := range map[string]io.Writer{"alone": nil, "beside Stream": io.Discard} {
			_, err := Ask(context.Background(), Request{Model: "opus", CLI: cli, Input: "x", Stream: stream, Stderr: failingWriter{broken}, Approved: approved(t)})
			var refusal *Refusal
			if !errors.Is(err, broken) || errors.As(err, &refusal) || !strings.Contains(err.Error(), "write to Stderr") {
				t.Errorf("%s, code %s: err %v", name, code, err)
			}
		}
	}
}

func TestRunAndStderrOfTheCaller(t *testing.T) {
	fakeFailing(t, "codex", "", "bwrap: no such file")
	var stderr bytes.Buffer
	group := 0
	_, err := Ask(context.Background(), Request{Model: "sol", Input: "x", Stderr: &stderr, Approved: approved(t), Run: func(cmd *exec.Cmd) error {
		if err := cmd.Start(); err != nil {
			return err
		}
		var groupErr error
		if group, groupErr = syscall.Getpgid(cmd.Process.Pid); groupErr != nil || group != cmd.Process.Pid {
			t.Errorf("group %d of process %d, %v", group, cmd.Process.Pid, groupErr)
		}
		return cmd.Wait()
	}})
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !strings.Contains(err.Error(), "bwrap: no such file") {
		t.Errorf("err %v", err)
	}
	if group == 0 || !strings.Contains(stderr.String(), "bwrap: no such file") {
		t.Errorf("group %d, stderr %q", group, stderr.String())
	}
}

func TestCodexEvents(t *testing.T) {
	long := strings.Repeat("x", 32<<20)
	input := `{"type":"thread.started","thread_id":"t1"}
not json
{"type":"unheard.of","timestamp":"2026-12-01T10:00:00Z"}
{"type":"item.started","item":{"type":"command_execution"}}
{"type":"item.completed","item":{"type":"agent_message","text":"` + long + `"}}
{"type":"item.completed","item":{"type":"error","message":"bad config"}}
{"type":"error","message":{"not":"text"},"reason":"max_output_tokens"}
{"type":"event_msg","payload":{"type":"token_count","usage":{"input_tokens":9}}}
42
{"type":"turn.failed","error":{"message":"→ turn.completed"}}
{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":5,"reasoning_output_tokens":2,"max_output_tokens":7}}`
	limit := int64(7)
	want := []CodexEvent{
		{Type: "thread.started", ThreadID: "t1"},
		{Type: "unheard.of", Timestamp: "2026-12-01T10:00:00Z"},
		{Type: "item.started", Item: CodexItem{Type: "command_execution"}},
		{Type: "item.completed", Item: CodexItem{Type: "agent_message", Text: long}},
		{Type: "item.completed", Item: CodexItem{Type: "error", Message: "bad config"}},
		{Type: "error", Reason: "max_output_tokens"},
		{Type: "event_msg", Payload: CodexPayload{Type: "token_count", Usage: CodexUsage{Input: 9}}},
		{Type: "turn.failed", Error: CodexError{Message: "→ turn.completed"}},
		{Type: "turn.completed", Usage: CodexUsage{Input: 10, CachedInput: 4, Output: 5, Reasoning: 2, MaxOutput: &limit}},
	}
	var got []CodexEvent
	for e, err := range CodexEvents(strings.NewReader(input)) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, e)
	}
	if len(got) != len(want) {
		t.Fatalf("%d events, want %d", len(got), len(want))
	}
	for i := range want {
		if m := got[i].Usage.MaxOutput; m != nil && want[i].Usage.MaxOutput != nil && *m == *want[i].Usage.MaxOutput {
			got[i].Usage.MaxOutput = want[i].Usage.MaxOutput
		}
		if got[i] != want[i] {
			t.Errorf("event %d of type %s differs", i, want[i].Type)
		}
	}
	if u := want[8].Usage.Price(); u != (price.Usage{Input: 6, CacheRead: 4, Output: 5}) {
		t.Errorf("price usage %+v", u)
	}
	for e := range CodexEvents(strings.NewReader(input)) {
		if e.Type != "thread.started" {
			t.Errorf("read on after the consumer stopped: %s", e.Type)
		}
		break
	}
}

// The caller logs the error: a key that the CLI printed is hidden in it, also where the cut to the tail falls inside the key.
func TestErrorHidesAKeyOfTheCLI(t *testing.T) {
	const tail = "Zk83mQpT5vRw2LxB"
	key := "sk-" + "ant-" + "api03-7Hq9sD4fGj6K" + tail
	turnFailed := func(m string) string { return `{"type":"turn.failed","error":{"message":"` + m + `"}}` }
	result := func(m string) string { return `{"type":"result","is_error":true,"result":"` + m + `"}` }
	sources := []struct {
		name, model, cli string
		stdout           func(string) string // nil: the text goes to stderr
		fail             bool
	}{
		{"claude stderr", "opus", "claude", nil, true},
		{"codex stderr", "sol", "codex", nil, true},
		{"codex turn.failed, code 0", "sol", "codex", turnFailed, false},
		{"codex turn.failed, code 1", "sol", "codex", turnFailed, true},
		{"claude result, code 0", "opus", "claude", result, false},
		{"claude result, code 1", "opus", "claude", result, true},
	}
	messages := map[string]string{
		"whole":      "Invalid key: " + key,
		"on the cut": "Invalid key: " + key + " " + strings.Repeat("x", 299-len(tail)),
	}
	for _, src := range sources {
		for where, message := range messages {
			t.Run(src.name+", "+where, func(t *testing.T) {
				stdout, stderr := "", message
				if src.stdout != nil {
					stdout, stderr = src.stdout(message), ""
				}
				if src.fail {
					fakeFailing(t, src.cli, stdout, stderr)
				} else {
					fakeCLI(t, src.cli, stdout)
				}
				_, err := Ask(context.Background(), Request{Model: src.model, Input: "x", Approved: approved(t)})
				if err == nil {
					t.Fatal("no error")
				}
				if text := err.Error(); strings.Contains(text, tail) || !strings.Contains(text, message[len(message)-4:]) && where == "on the cut" {
					t.Errorf("error %q", text)
				}
				var refusal *Refusal
				if isRefusal := errors.As(err, &refusal); isRefusal != (src.stdout != nil) || isRefusal && refusal.Message != message {
					t.Errorf("refusal %+v, want the message in full", refusal)
				}
			})
		}
	}
}
