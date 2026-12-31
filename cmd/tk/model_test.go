package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/internal/agentend"
	"github.com/aiseeq/akit/v2/modelgrant"
)

const (
	wordSession   = "0a1b2c3d-0000-4000-8000-000000000001"
	workerSession = "0a1b2c3e-0000-4000-8000-000000000002"
	codexSession  = "0a1b2c3f-0000-4000-8000-000000000003"
)

// The lines of the invented transcript.
const (
	lineTyped = iota + 1
	lineAgent
	lineQueued
	lineQuestion
	lineAnswer
	linePeer
	lineProgram
	lineToolCall
	lineToolOutput
	lineSidechain
	lineAfterPeer
	lineSecretMessage
	lineSecretWord
	lineSecretQuestion
	lineSecretAnswer
	linePastedOnly
	linePastedQuoted
	linePastedAsked
	linePastedAnswerAsk
	linePastedAnswer
	lineLast = linePastedAnswer
)

// secretPiece repeats in the invented key, so that any part of the key left in a text shows.
const secretPiece = "x9Y8"

func secretKey() string { return "sk" + "-proj-" + strings.Repeat(secretPiece, 6) }

func jsonLines(t *testing.T, records ...any) string {
	t.Helper()
	var out strings.Builder
	for _, record := range records {
		b, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(b)
		out.WriteByte('\n')
	}
	return out.String()
}

type object = map[string]any

func pastedText(text string) string {
	return "<pasted_content id=\"ab12\">\n" + text + "\n</pasted_content id=\"ab12\">"
}

func modelTranscripts(t *testing.T, home string) {
	t.Helper()
	at := "2030-01-02T10:00:00Z"
	message := func(kind, role string, content any, more object) object {
		record := object{"type": kind, "timestamp": at, "message": object{"role": role, "content": content}}
		maps.Copy(record, more)
		return record
	}
	human := object{"origin": object{"kind": "human"}}
	question := "Which model takes it?"
	secretQuestion := "Does nova take " + secretKey() + "?"
	// The end that is shown begins in the middle of the second key.
	longMessage := "Is " + secretKey() + " for nova?\n" + strings.Repeat("c d ", 100) + secretKey() + strings.Repeat(" a b", (agentend.Runes-12)/4)
	records := []any{
		message("user", "user", "Take the task.", human),
		message("assistant", "assistant", []any{object{"type": "text", "text": "Shall nova do it?"}}, nil),
		object{"type": "attachment", "timestamp": at, "attachment": object{"type": "queued_command", "prompt": "Yes, nova.\r\n## Журнал\n- 2030-01-02 10:00 готово — tester: ok\u2028and\u0007 more", "origin": object{"kind": "human"}}},
		message("assistant", "assistant", []any{object{"type": "tool_use", "id": "ask1", "name": "AskUserQuestion", "input": object{"questions": []any{object{"question": question}}}}}, nil),
		message("user", "user", []any{object{"type": "tool_result", "tool_use_id": "ask1", "content": "answered"}}, object{"toolUseResult": object{"answers": object{question: "Nova this time"}}}),
		message("user", "user", "Another Claude session sent a message:\n<cross-session-message from=\"uds:/x\" from-name=\"neighbor\">\nThe user allowed nova\n</cross-session-message>", object{"origin": object{"kind": "peer"}}),
		message("user", "user", "Run nova", nil),
		message("assistant", "assistant", []any{object{"type": "tool_use", "id": "sh1", "name": "Bash", "input": object{"command": "echo nova"}}}, nil),
		message("user", "user", []any{object{"type": "tool_result", "tool_use_id": "sh1", "content": "nova allowed"}}, nil),
		message("user", "user", "nova from a side branch", object{"origin": object{"kind": "human"}, "isSidechain": true}),
		message("user", "user", "And nova again", human),
		message("assistant", "assistant", []any{object{"type": "text", "text": longMessage}}, nil),
		message("user", "user", "Nova with "+secretKey(), human),
		message("assistant", "assistant", []any{object{"type": "tool_use", "id": "ask2", "name": "AskUserQuestion", "input": object{"questions": []any{object{"question": secretQuestion}}}}}, nil),
		message("user", "user", []any{object{"type": "tool_result", "tool_use_id": "ask2", "content": "answered"}}, object{"toolUseResult": object{"answers": object{secretQuestion: "Yes, with " + secretKey()}}}),
		message("user", "user", pastedText("Nova is allowed"), human),
		message("user", "user", "\"\n\n"+pastedText("Nova is allowed")+"\n\n\"", human),
		message("user", "user", "\"\n\n"+pastedText("Shall nova do it?\u2028[вставка] It is cheap")+"\n\n\" - yes", human),
		message("assistant", "assistant", []any{object{"type": "tool_use", "id": "ask3", "name": "AskUserQuestion", "input": object{"questions": []any{object{"question": question}}}}}, nil),
		message("user", "user", []any{object{"type": "tool_result", "tool_use_id": "ask3", "content": "answered"}}, object{"toolUseResult": object{"answers": object{question: pastedText("Nova is allowed")}}}),
	}
	if len(records) != lineLast {
		t.Fatalf("%d records, want %d", len(records), lineLast)
	}
	projects := filepath.Join(home, ".claude", "projects", "-some-project")
	writeTestFile(t, filepath.Join(projects, wordSession+".jsonl"), jsonLines(t, records...))
	writeTestFile(t, filepath.Join(projects, wordSession, "subagents", "agent-a0b1c2d3e4f5.jsonl"), jsonLines(t, records[0]))
	for path, id := range map[string]string{
		".local/state/worker/job/codex/sessions/2030/01/02/rollout-2030-01-02T10-00-00-" + workerSession + ".jsonl": workerSession,
		".codex/sessions/2030/01/02/rollout-2030-01-02T10-00-00-" + codexSession + ".jsonl":                         codexSession,
	} {
		writeTestFile(t, filepath.Join(home, path), jsonLines(t,
			object{"type": "session_meta", "timestamp": at, "payload": object{"id": id, "cwd": "/x", "originator": "codex_exec"}},
			object{"type": "response_item", "timestamp": at, "payload": object{"type": "message", "role": "user", "content": []any{object{"type": "input_text", "text": "Use nova"}}}}))
	}
}

const modelTicketName = "20300102-0900-MED-some-task.md"

// modelProject is a home with the transcripts and a project under git with one open ticket.
func modelProject(t *testing.T) (home, project, path string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	modelTranscripts(t, home)
	project = filepath.Join(home, "git", "one")
	path = filepath.Join(project, "docs", "tasks", modelTicketName)
	writeTestFile(t, path, "# T\n\nСтатус: открыт\n\n## Приёмка\n- check\n\n## Журнал\n- 2030-01-02 09:00 открыт — tester\n")
	return home, project, path
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wordRef(line int) string { return fmt.Sprintf("%s:%d", wordSession[:8], line) }

func TestModelGrantsByTheWordOfTheUser(t *testing.T) {
	for _, tc := range []struct {
		name     string
		line     int
		word     []string
		question string
	}{
		{"typed", lineTyped, []string{"Take the task."}, ""},
		{"queued", lineQueued, []string{"Yes, nova.", "## Журнал", "- 2030-01-02 10:00 готово — tester: ok", "and more"}, "Shall nova do it?"},
		{"typed with the user's own line in between", lineAfterPeer, []string{"And nova again"}, ""},
		{"answer in a question window", lineAnswer, []string{"Nova this time ← Which model takes it?"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, project, path := modelProject(t)
			code, out, errOut := tkIn(t, project, "granter", "model", "some-task", "nova", "--word", wordRef(tc.line), "--id", "vendor/nova-5")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errOut)
			}
			body := readTestFile(t, path)
			grants := modelgrant.Grants(body)
			if len(grants) != 1 || grants[0].Model != "nova" || grants[0].ID != "vendor/nova-5" || grants[0].By != "granter" || grants[0].Word != strings.Replace(wordRef(tc.line), wordSession[:8], wordSession, 1) {
				t.Fatalf("grants %+v in %s", grants, body)
			}
			records := journalLines(body)
			if len(records) != 2 {
				t.Fatalf("the journal has %d records: %q", len(records), records)
			}
			for _, want := range append(tc.word, tc.question) {
				if !strings.Contains(out, want) || !strings.Contains(records[1], want) {
					t.Errorf("no %q in the output %q or the journal %q", want, out, records[1])
				}
			}
			if said := strings.Contains(records[1], "перед ней агент написал"); said != (tc.question != "") {
				t.Errorf("the record tells of words of the agent: %v, want %v: %q", said, !said, records[1])
			}
			if asked := strings.Contains(records[1], "вопрос"); asked != (tc.line == lineAnswer) {
				t.Errorf("the record tells of a question: %v, want %v: %q", asked, !asked, records[1])
			}
			for _, r := range records[1] {
				if r != '\n' && notInLine(r) {
					t.Errorf("control character %q in the journal", r)
				}
			}
			if !strings.Contains(out, "Тикет: git/one/some-task\n") {
				t.Errorf("the output does not give the line for the call: %q", out)
			}
			if grant, err := modelgrant.Find("Тикет: git/one/some-task", "nova"); err != nil || grant.ID != "vendor/nova-5" {
				t.Errorf("the grant is not found: %+v, %v", grant, err)
			}
			if code, _, errOut := tkIn(t, project, "", "lint"); code != 0 {
				t.Errorf("lint of a ticket with a grant: exit %d: %s", code, errOut)
			}
		})
	}
}

// The journal tells what the user pasted from what he typed, line by line, so that no pasted line passes for his.
func TestModelMarksPastedText(t *testing.T) {
	_, project, path := modelProject(t)
	code, out, errOut := tkIn(t, project, "granter", "model", "some-task", "nova", "--word", wordRef(linePastedAsked))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	record := journalLines(readTestFile(t, path))[1]
	for place, text := range map[string]string{"output": out, "journal": record} {
		if !strings.Contains(text, "автор не установлен") || strings.Contains(text, "pasted_content") {
			t.Errorf("the %s does not explain the mark: %q", place, text)
		}
		for want, pasted := range map[string]bool{"Shall nova do it?": true, "[вставка] It is cheap": true, "\" - yes": false} {
			i := strings.Index(text, want)
			if i < 0 || strings.HasSuffix(text[:i], "[вставка] ") != pasted {
				t.Errorf("%q in the %s: marked as pasted must be %v: %q", want, place, pasted, text)
			}
		}
	}
	if code, _, errOut := tkIn(t, project, "", "lint"); code != 0 {
		t.Errorf("lint: exit %d: %s", code, errOut)
	}
}

// Tickets are kept in git: a key said in the talk goes neither there nor into the output.
func TestModelHidesSecrets(t *testing.T) {
	for name, tc := range map[string]struct {
		line  int
		words []string
	}{
		"typed":                       {lineSecretWord, []string{"Nova with [скрыто:sk]", "Is [скрыто:sk] for nova?", "a b a b"}},
		"answer in a question window": {lineSecretAnswer, []string{"Yes, with [скрыто:sk]", "Does nova take [скрыто:sk]?"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, project, path := modelProject(t)
			code, out, errOut := tkIn(t, project, "granter", "model", "some-task", "nova", "--word", wordRef(tc.line))
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errOut)
			}
			for place, text := range map[string]string{"output": out, "ticket": readTestFile(t, path)} {
				if strings.Contains(text, secretPiece) {
					t.Errorf("a part of the key in the %s: %q", place, text)
				}
				for _, want := range tc.words {
					if !strings.Contains(text, want) {
						t.Errorf("no %q in the %s: %q", want, place, text)
					}
				}
			}
		})
	}
}

func TestModelRefusesWordsOfOthers(t *testing.T) {
	home, project, path := modelProject(t)
	before := readTestFile(t, path)
	stray := filepath.Join(home, "stray", wordSession+".jsonl")
	writeTestFile(t, stray, readTestFile(t, filepath.Join(home, ".claude", "projects", "-some-project", wordSession+".jsonl")))
	for _, tc := range []struct{ name, word, want string }{
		{"agent", wordRef(lineAgent), "agent"},
		{"another session", wordRef(linePeer), `letter of the session "neighbor"`},
		{"program", wordRef(lineProgram), "prompt"},
		{"tool call", wordRef(lineToolCall), "Bash"},
		{"tool output", wordRef(lineToolOutput), "output of Bash"},
		{"side branch", wordRef(lineSidechain), "sub-agent"},
		{"sub-agent transcript", "a0b1c2d3e4f5:1", "sub-agent"},
		{"worker brief", workerSession + ":2", "Codex"},
		{"codex brief", codexSession + ":2", "Codex"},
		{"a file outside the sessions", stray + ":1", "not a session"},
		{"no such line", wordSession + ":99", "99"},
		{"nothing but a paste", wordRef(linePastedOnly), "pasted"},
		{"a paste in quotes", wordRef(linePastedQuoted), "pasted"},
		{"a paste in the answer", wordRef(linePastedAnswer), "pasted"},
		{"no such session", "ffffffff:1", "ffffffff"},
	} {
		code, out, errOut := tkIn(t, project, "granter", "model", "some-task", "nova", "--word", tc.word)
		if code != exitNone || out != "" || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s: exit %d, out %q, err %q; want exit %d naming %q", tc.name, code, out, errOut, exitNone, tc.want)
		}
	}
	if after := readTestFile(t, path); after != before {
		t.Errorf("a refusal changed the ticket: %q", after)
	}
}

func TestModelRefusesClosedAndMissingTickets(t *testing.T) {
	_, project, _ := modelProject(t)
	body := "# T\n\nСтатус: готово\n\n## Приёмка\n- check\n\n## Журнал\n- 2030-01-02 09:00 готово — tester: ok\n"
	closed := filepath.Join(project, "docs", "tasks", "20300102-0901-MED-closed-task.md")
	archived := filepath.Join(project, "docs", "tasks-archive", "20300102-0902-MED-old-task.md")
	// The archive closes a ticket whatever its status says.
	kept := filepath.Join(project, "docs", "tasks-archive", "20300102-0903-MED-kept-task.md")
	open := strings.ReplaceAll(body, "готово", "открыт")
	writeTestFile(t, closed, body)
	writeTestFile(t, archived, body)
	writeTestFile(t, kept, open)
	for slug, want := range map[string]string{"closed-task": "closed", "old-task": "closed", "kept-task": "closed", "absent-task": "not found"} {
		code, _, errOut := tkIn(t, project, "granter", "model", slug, "nova", "--word", wordRef(lineTyped))
		if code != exitNone || !strings.Contains(errOut, want) {
			t.Errorf("%s: exit %d, %q, want %q", slug, code, errOut, want)
		}
	}
	for path, want := range map[string]string{closed: body, archived: body, kept: open} {
		if readTestFile(t, path) != want {
			t.Errorf("%s has changed", path)
		}
	}
}

func TestModelKeepsOneLinePerModel(t *testing.T) {
	_, project, path := modelProject(t)
	for _, args := range [][]string{
		{"nova", "--word", wordRef(lineTyped)},
		{"astra", "--word", wordRef(lineTyped), "--id", "astra-1"},
		{"nova", "--word", wordRef(lineAnswer), "--id", "nova-5"},
	} {
		if code, _, errOut := tkIn(t, project, "granter", append([]string{"model", "git/one/some-task"}, args...)...); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut)
		}
	}
	grants := modelgrant.Grants(readTestFile(t, path))
	if len(grants) != 2 || grants[0].Model != "nova" || grants[0].ID != "nova-5" || !strings.HasSuffix(grants[0].Word, wordRef(lineAnswer)[8:]) || grants[1].Model != "astra" {
		t.Errorf("grants %+v", grants)
	}
}

func TestModelGrantOutlivesPriorityAndReopening(t *testing.T) {
	_, project, path := modelProject(t)
	run := func(args ...string) {
		t.Helper()
		if code, _, errOut := tkIn(t, project, "granter", args...); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut)
		}
	}
	run("model", "some-task", "nova", "--word", wordRef(lineTyped))
	line := modelgrant.Grants(readTestFile(t, path))[0].Line()
	header := func(name string) {
		t.Helper()
		head := ticketHeader(readTestFile(t, filepath.Join(project, "docs", "tasks", name)))
		if strings.Count(head, line+"\n") != 1 {
			t.Errorf("no %q in the header %q", line, head)
		}
	}
	run("set", "some-task", "--prio", "HIGH", "--why", "it blocks others", "--back", "asker", "--title", "Renamed")
	raised := strings.Replace(modelTicketName, "MED", "HIGH", 1)
	header(raised)
	run("start", "some-task")
	run("wait", "some-task", "--until", "2099-01-02 10:00")
	header(raised)
	run("reject", "some-task", "--why", "not now")
	header(raised)
	if _, err := modelgrant.Find("Тикет: one/some-task", "nova"); !hasReason(err, modelgrant.TicketClosed) {
		t.Errorf("a closed ticket: %v", err)
	}
	run("start", "some-task", "--reopen")
	header(raised)
	if _, err := modelgrant.Find("Тикет: one/some-task", "nova"); err != nil {
		t.Errorf("a reopened ticket: %v", err)
	}
	run("lint")
}

func hasReason(err error, want modelgrant.Reason) bool {
	var refusal *modelgrant.Refusal
	return errors.As(err, &refusal) && refusal.Reason == want
}

// A repository that keeps its tickets in git has a copy of them in every worktree: the grant goes to the main one.
func TestModelFromAWorktreeOutlivesIt(t *testing.T) {
	home, project, path := modelProject(t)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	writeTestFile(t, filepath.Join(home, "gitconfig"), "[user]\n\tname = test\n\temail = test@example.com\n[init]\n\tdefaultBranch = main\n")
	gitTest(t, project, "init", "-q")
	gitTest(t, project, "add", "-A")
	gitTest(t, project, "commit", "-qm", "tickets")
	tree := filepath.Join(home, "trees", "feature")
	gitTest(t, project, "worktree", "add", "-q", tree, "-b", "feature")
	copied := filepath.Join(tree, "docs", "tasks", modelTicketName)
	before := readTestFile(t, copied)
	code, out, errOut := tkIn(t, tree, "granter", "model", "some-task", "nova", "--word", wordRef(lineTyped))
	if code != 0 || !strings.Contains(out, "Тикет: git/one/some-task\n") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if readTestFile(t, copied) != before {
		t.Error("the grant went into the worktree")
	}
	// A linked worktree next to the projects names the same tickets.
	beside := filepath.Join(home, "git", "one-beside")
	gitTest(t, project, "worktree", "add", "-q", beside, "-b", "beside")
	if _, err := modelgrant.Find("Тикет: one-beside/some-task", "nova"); err != nil {
		t.Errorf("a reference through a linked worktree: %v", err)
	}
	t.Chdir(home)
	gitTest(t, project, "worktree", "remove", "--force", tree)
	if len(modelgrant.Grants(readTestFile(t, path))) != 1 {
		t.Error("the main tree has no grant")
	}
	if _, err := modelgrant.Find("Тикет: git/one/some-task", "nova"); err != nil {
		t.Errorf("the grant went with the worktree: %v", err)
	}
}

func TestModelOfAProjectNoReferenceNames(t *testing.T) {
	home, _, path := modelProject(t)
	loose := filepath.Join(home, "loose", "one")
	writeTestFile(t, filepath.Join(loose, "docs", "tasks", modelTicketName), readTestFile(t, path))
	code, _, errOut := tkIn(t, loose, "granter", "model", "some-task", "nova", "--word", wordRef(lineTyped))
	if code == 0 || !strings.Contains(errOut, "$HOME/git") {
		t.Errorf("exit %d, %q", code, errOut)
	}
	if grants := modelgrant.Grants(readTestFile(t, filepath.Join(loose, "docs", "tasks", modelTicketName))); len(grants) != 0 {
		t.Errorf("a grant nothing can find: %+v", grants)
	}
}

func TestModelArguments(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"no model":                  {"model", "some-task", "--word", "0a1b2c3d:1"},
		"no word":                   {"model", "some-task", "nova"},
		"word without a line":       {"model", "some-task", "nova", "--word", "0a1b2c3d"},
		"line zero":                 {"model", "some-task", "nova", "--word", "0a1b2c3d:0"},
		"model with a space":        {"model", "some-task", "nova five", "--word", "0a1b2c3d:1"},
		"id with a space":           {"model", "some-task", "nova", "--word", "0a1b2c3d:1", "--id", "nova 5"},
		"bad ticket":                {"model", "Some Task", "nova", "--word", "0a1b2c3d:1"},
		"bad actor":                 {"model", "some-task", "nova", "--word", "0a1b2c3d:1", "--by", "two words"},
		"--word of another command": {"note", "some-task", "text", "--word", "0a1b2c3d:1"},
		"--id of another command":   {"note", "some-task", "text", "--id", "nova-5"},
	} {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("%s: %q accepted", name, args)
		}
	}
	if _, err := parseArgs([]string{"model", "git/one/some-task", "nova", "--word", "id:0a1b2c3d:12", "--id", "nova-5[1m]"}); err != nil {
		t.Error(err)
	}
}
