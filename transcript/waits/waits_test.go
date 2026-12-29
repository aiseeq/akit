package waits

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/aiseeq/akit/v2/price"
	"github.com/aiseeq/akit/v2/transcript"
)

func TestRunning(t *testing.T) {
	for _, tc := range []struct {
		text string
		sid  string
	}{
		{`Process running with session ID 42`, "42"},
		{`{"session_id": 8}`, "8"},
		{`{"chunk_id":"a1","wall_time_seconds":10.0,"session_id":20238,"original_token_count":0,"output":""}`, "20238"},
		{`SESSION id=9`, "9"},
		{`session: 7`, "7"},
		{`session without an id`, ""},
		{`{"exit_code": 0} session_id: 8`, ""},
		{`Process exited with code 1; session_id: 8`, ""},
		{`session_id: x`, ""},
		{`session 8 process exited with code 0`, "8"},
		{`{"session_id":8,"EXIT_CODE":0}`, "8"},
		{`ſession 8`, "8"},
		{`ſeſſion 8`, "8"},
		{`seſsion 8 session 9`, "8"},
		{`session 8 "exit_code"exit_code":0`, ""},
		{"session_id:" + strings.Repeat(" ", 16000) + "x", ""},
		{`no active process`, ""},
	} {
		sid, ok := Running(tc.text)
		if sid != tc.sid || ok != (tc.sid != "") {
			t.Errorf("Running(%q) = (%q, %v), want (%q, %v)", tc.text, sid, ok, tc.sid, tc.sid != "")
		}
	}
}

// Keep these patterns as the behavior oracle from before the scanner optimization.
var previousSessionMark = regexp.MustCompile(`(?i)session[ _]?(?:id)?"?\s*[:= ]\s*(\d+)`)
var previousExited = regexp.MustCompile(`"exit_code"\s*:|Process exited with code`)

func previousRunning(text string) (string, bool) {
	if previousExited.MatchString(text) {
		return "", false
	}
	if m := previousSessionMark.FindStringSubmatch(text); m != nil {
		return m[1], true
	}
	return "", false
}

func TestRunningMatchesPrevious(t *testing.T) {
	cases := []string{
		`session 8 process exited with code 0`,
		`{"session_id":8,"EXIT_CODE":0}`,
		`ſession 8`,
		`ſeſſion 8`,
		`seſsion 8 session 9`,
		`session 8 "exit_code"exit_code":0`,
		`Process exited with code 0 session_id: 8`,
		`{"exit_code": 0} session_id: 8`,
		`session_id: x`,
		string([]byte{'s', 'e', 's', 's', 'i', 'o', 'n', ' ', 0xff, '8'}),
		string([]byte{'"', 'e', 'x', 'i', 't', '_', 'c', 'o', 'd', 'e', 0xff, ':', '"'}),
	}
	for pos, want := range []rune("session") {
		for _, variant := range simpleFoldRunes(want) {
			token := []rune("session 8")
			token[pos] = variant
			cases = append(cases, string(token))
		}
	}
	for _, text := range cases {
		assertRunningMatchesPrevious(t, text)
	}
}

func simpleFoldRunes(want rune) []rune {
	variants := []rune{want}
	for r := unicode.SimpleFold(want); r != want; r = unicode.SimpleFold(r) {
		variants = append(variants, r)
	}
	return variants
}

func assertRunningMatchesPrevious(t *testing.T, text string) {
	t.Helper()
	wantSession, wantOK := previousRunning(text)
	gotSession, gotOK := Running(text)
	if gotSession != wantSession || gotOK != wantOK {
		t.Fatalf("Running(%q) = (%q, %v), previous = (%q, %v)", text, gotSession, gotOK, wantSession, wantOK)
	}
}

func TestRunningMatchesPreviousMillionStructuredStrings(t *testing.T) {
	if testing.Short() {
		t.Skip("million-case regexp differential is skipped in short mode")
	}
	rng := rand.New(rand.NewSource(0x5eed))
	active := 0
	var firstDifference string
	differences := 0
	for range 1_000_000 {
		text := generatedRunningText(rng)
		wantSession, wantOK := previousRunning(text)
		if wantOK {
			active++
		}
		gotSession, gotOK := Running(text)
		if gotSession != wantSession || gotOK != wantOK {
			differences++
			if firstDifference == "" {
				firstDifference = text
			}
		}
	}
	share := float64(active) / 1_000_000
	t.Logf("generated Running=true share: %.2f%% (%d/1000000)", 100*share, active)
	if share < 0.2 {
		t.Fatalf("generated Running=true share %.2f%% is below 20%%", 100*share)
	}
	if differences != 0 {
		t.Fatalf("%d/1000000 generated strings differ; first: %q", differences, firstDifference)
	}
	t.Log("matched previous regexp on 1,000,000 deterministic structured strings")
}

func generatedRunningText(rng *rand.Rand) string {
	separators := []string{"", "_", " "}
	whitespace := []string{"", " ", "  ", "\t", "\n", "\r\n "}
	delimiters := []string{":", "=", " "}
	digits := []string{"0", "8", "42", "12345"}

	marker := foldedWord(rng, "session")
	if rng.Intn(2) == 0 {
		marker += separators[1+rng.Intn(2)] + foldedWord(rng, "id")
	} else {
		marker += separators[rng.Intn(len(separators))]
	}
	quote := ""
	if rng.Intn(2) == 0 {
		quote = `"`
	}
	text := "prefix " + marker + quote + whitespace[rng.Intn(len(whitespace))] + delimiters[rng.Intn(len(delimiters))] + whitespace[rng.Intn(len(whitespace))] + digits[rng.Intn(len(digits))]
	if rng.Intn(2) == 0 {
		text = "noise " + text
	}

	// Select completion markers independently from the active session shape.
	completion := []string{
		`"exit_code":0`,
		`"exit_code" : 0`,
		`Process exited with code 0`,
		`"exit_code"exit_code":0`,
		`"exit_code" "exit_code":0`,
		`"exit_code"`,
		`exit_cod`,
		`process exited with code 0`,
		`"EXIT_CODE":0`,
	}
	count := rng.Intn(4)
	for range count {
		part := completion[rng.Intn(len(completion))]
		position := rng.Intn(3)
		switch position {
		case 0:
			text = part + " " + text
		case 1:
			text += " " + part
		case 2:
			text += part
		}
	}
	return text
}

func foldedWord(rng *rand.Rand, word string) string {
	var out strings.Builder
	for _, r := range word {
		variants := simpleFoldRunes(r)
		out.WriteRune(variants[rng.Intn(len(variants))])
	}
	return out.String()
}

func BenchmarkRunningLongSessionIDSpaces(b *testing.B) {
	text := "session_id" + strings.Repeat(" ", 16000) + "x"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Running(text)
	}
}

func BenchmarkPreviousRunningLongSessionIDSpaces(b *testing.B) {
	text := "session_id" + strings.Repeat(" ", 16000) + "x"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		previousRunning(text)
	}
}

// events — события одного файла по порядку; at — секунды от начала.
type events struct {
	t0    time.Time
	line  int
	evs   []transcript.Event
	calls int
}

func newEvents() *events { return &events{t0: time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)} }

func (s *events) add(e transcript.Event, at int) string {
	s.line++
	e.Line, e.Time = s.line, s.t0.Add(time.Duration(at)*time.Second)
	s.evs = append(s.evs, e)
	return e.CallID
}

// bash — вызов Bash с ответом reply (расход 100 на ответ); bg — run_in_background.
func (s *events) bash(cmd string, at int, reply string, bg bool) string {
	s.calls++
	raw, _ := json.Marshal(map[string]any{"command": cmd, "run_in_background": bg})
	return s.add(transcript.Event{Role: transcript.Cmd, Who: "Bash", Text: cmd, CallID: fmt.Sprintf("c%d", s.calls), Raw: raw,
		Reply: &transcript.Reply{ID: reply, Usage: &price.Usage{Input: 10, CacheRead: 80, CacheWrite: 5, Output: 5}}}, at)
}

func (s *events) tool(who, text string, raw any, at int) string {
	s.calls++
	r, _ := json.Marshal(raw)
	return s.add(transcript.Event{Role: transcript.Cmd, Who: who, Text: text, CallID: fmt.Sprintf("c%d", s.calls), Raw: r}, at)
}

func (s *events) out(id, text string, at int) {
	s.add(transcript.Event{Role: transcript.Out, CallID: id, Text: text}, at)
}

// run — все события через распознаватель и Close.
func (s *events) run() []Wait {
	r := New()
	var got []Wait
	for _, e := range s.evs {
		got = append(got, r.Add(e)...)
	}
	return append(got, r.Close()...)
}

func one(t *testing.T, got []Wait) Wait {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("ждали одно ожидание, %d: %+v", len(got), got)
	}
	return got[0]
}

// Суб-агент ждёт лог по правилу 270 с: два вызова упёрлись в timeout, третий дождался; Edit после — конец.
func TestLoopRepeats(t *testing.T) {
	s := newEvents()
	cmd := `timeout 270 bash -c 'until grep -q "== done" /tmp/x/test.log; do sleep 5; done'; tail -3 /tmp/x/test.log`
	a := s.bash(cmd, 0, "r1", false)
	s.out(a, "", 270)
	b := s.bash(cmd, 275, "r2", false)
	s.out(b, "", 545)
	c := s.bash(cmd, 550, "r3", false)
	s.out(c, "ok", 580)
	s.tool("Edit", "f.go", map[string]string{"file_path": "f.go"}, 600)
	w := one(t, s.run())
	if w.How != Loop || w.Calls != 3 || w.Repeats != 2 || w.Outcome != Done || w.Class != "test" || w.Line != 1 ||
		w.Tokens != 300 || w.End.Sub(w.Start) != 580*time.Second || len(w.CallIDs) != 3 {
		t.Errorf("цикл с повторами: %+v", w)
	}
}

// Последний вызов упёрся в timeout и агент ушёл делать другое — исход timeout.
func TestLoopTimeout(t *testing.T) {
	s := newEvents()
	a := s.bash(`timeout 60 bash -c 'while kill -0 123; do sleep 10; done'`, 0, "r1", false)
	s.out(a, "", 60)
	s.bash("ls", 70, "r2", false)
	if w := one(t, s.run()); w.Outcome != Timeout || w.Calls != 1 {
		t.Errorf("timeout: %+v", w)
	}
}

func TestWfor(t *testing.T) {
	s := newEvents()
	a := s.bash(`cd ~/git/x && wfor --timeout 4m line '^(ok|FAIL)' test.log`, 0, "r1", false)
	s.out(a, "wfor: not yet after 4m0s: line ...", 240)
	b := s.bash(`wfor line '^(ok|FAIL)' test.log`, 241, "r1", false)
	s.out(b, "wfor: done in 12s", 253)
	s.bash("wfor -h", 260, "r2", false) // справка — не ожидание, конец цепочки
	w := one(t, s.run())
	if w.How != Wfor || w.Calls != 2 || w.Outcome != Done || w.Tokens != 100 {
		t.Errorf("wfor в два шага, один ответ — расход один раз: %+v", w)
	}
}

// Не ожидания: цикл в теле heredoc, короткий sleep, ввод в запущенную команду codex.
func TestNotWaits(t *testing.T) {
	s := newEvents()
	s.bash("cat > t.sh <<'EOF'\nwhile true; do sleep 5; done\nEOF\nchmod +x t.sh", 0, "r1", false)
	s.bash("sleep 1 && ls", 1, "r2", false)
	s.bash(`for f in a b; do mv $f ${f/sleep-trees/dream-trees}; done`, 1, "r2", false)
	s.tool("exec", `const r = await tools.write_stdin({session_id:5,chars:"y\n",yield_time_ms:1000})`, "x", 2)
	s.tool("write_stdin", `{"session_id":5,"chars":"q"}`, map[string]any{"session_id": 5, "chars": "q"}, 3)
	if got := s.run(); len(got) != 0 {
		t.Errorf("не ожидания: %+v", got)
	}
}

func TestSleepAndScript(t *testing.T) {
	s := newEvents()
	a := s.bash("sleep 30; date", 0, "r1", false)
	s.out(a, "", 30)
	s.tool("Read", "x", map[string]string{}, 31)
	b := s.bash("~/bin/wait-deploy.sh prod", 40, "r2", false)
	s.out(b, "", 100)
	got := s.run()
	if len(got) != 2 || got[0].How != Sleep || got[0].Outcome != Done || got[1].How != Script || got[1].Class != "deploy" {
		t.Errorf("sleep и скрипт: %+v", got)
	}
}

// Фоновая команда: класс цикла, который ждёт её вывод, — по её команде; цикл в фоне кончается уведомлением.
func TestBackground(t *testing.T) {
	s := newEvents()
	a := s.bash("go test ./...", 0, "r1", true)
	s.out(a, "Command running in background with ID: b123. Output is being written to: /t/tasks/b123.output", 1)
	b := s.bash(`timeout 600 bash -c 'until grep -q EXIT /t/tasks/b123.output; do sleep 15; done'`, 2, "r2", true)
	s.out(b, "Command running in background with ID: b124.", 3)
	note := func(id, status, code string, at int) {
		s.add(transcript.Event{Role: transcript.Note, Who: "task-notification", Text: "<task-notification>\n<task-id>x</task-id>\n<tool-use-id>" +
			id + "</tool-use-id>\n<status>" + status + "</status>\n<summary>Background command completed (exit code " + code + ")</summary>"}, at)
	}
	note(a, "completed", "0", 300)
	note(b, "failed", "124", 602)
	got := s.run()
	if len(got) != 2 {
		t.Fatalf("два фоновых: %+v", got)
	}
	if w := got[0]; w.How != Background || w.Class != "test" || w.Outcome != Done || w.End.Sub(w.Start) != 300*time.Second {
		t.Errorf("фоновая команда: %+v", w)
	}
	if w := got[1]; w.How != Loop || w.Class != "test" || w.Outcome != Timeout {
		t.Errorf("цикл в фоне: %+v", w)
	}
}

// Bash не уложился в таймаут инструмента и ушёл в фон: ожидание длится до уведомления.
func TestMovedToBackground(t *testing.T) {
	s := newEvents()
	a := s.bash(`until [ -s /t/out.json ]; do sleep 20; done`, 0, "r1", false)
	s.out(a, "Command did not complete within its 120s timeout and was moved to the background (ID: b9).", 120)
	s.bash("ls", 121, "r2", false)
	s.add(transcript.Event{Role: transcript.Note, Who: "task-notification", Text: "<tool-use-id>" + a + "</tool-use-id><status>completed</status>"}, 400)
	if w := one(t, s.run()); w.How != Loop || w.Outcome != Done || w.End.Sub(w.Start) != 400*time.Second {
		t.Errorf("ушёл в фон: %+v", w)
	}
}

// codex: команда ушла в сессию, Luna опрашивает её пустыми write_stdin; расход — token_count хода вызова.
func TestCodexStdinPoll(t *testing.T) {
	s := newEvents()
	tokens := func(n int64, at int) {
		s.add(transcript.Event{Role: transcript.Note, Who: "token_count", Tokens: &transcript.Tokens{Last: &transcript.TokenUsage{Total: n}}}, at)
	}
	a := s.tool("exec", "tools/repo/gotest.sh -run TestX ./bot/...", "x", 0)
	tokens(1000, 0)
	s.out(a, "идёт, session 77", 10)
	poll := `const r = await tools.write_stdin({session_id:77,yield_time_ms:30000,max_output_tokens:3000}); text(r.output)`
	for i, at := range []int{11, 42, 73} {
		if i == 1 {
			s.tool("exec", "ps -o pid,etime -p 123", "x", at-1) // проверка между опросами — то же ожидание
		}
		id := s.tool("exec", poll, "x", at)
		tokens(500, at)
		out := "идёт, session 77"
		if i == 2 {
			out = "ok  bot 41s"
		}
		s.out(id, out, at+30)
	}
	// Ячейка exec печатает ответ инструмента JSON: команда идёт — есть session_id и нет exit_code. Опросы двух сессий
	// чередуются, между ними — короткая команда (у неё exit_code): ни команду сессии, ни её ожидание она не меняет.
	j := s.tool("exec", "go list -m all", "x", 100)
	s.out(j, `{"chunk_id":"a1","wall_time_seconds":10.0,"session_id":20238,"original_token_count":0,"output":""}`, 101)
	jpoll := `const r = await tools.write_stdin({session_id:20238,chars:"",yield_time_ms:30000}); text(JSON.stringify(r))`
	for i, at := range []int{102, 133, 164} {
		if i == 1 {
			q := s.tool("exec", "rg -n x a.go", "x", at-1)
			s.out(q, `{"chunk_id":"b5","wall_time_seconds":0.000007,"exit_code":0,"output":"1:x"}`, at-1)
		}
		id := s.tool("exec", jpoll, "x", at)
		out := `{"chunk_id":"c","wall_time_seconds":30.0,"session_id":20238,"original_token_count":0,"output":""}`
		if i == 2 {
			out = `{"chunk_id":"d","wall_time_seconds":3.0,"exit_code":0,"original_token_count":5,"output":"ok"}`
		}
		s.out(id, out, at+30)
	}
	b := s.tool("exec", "go build ./...", "x", 210)
	s.out(b, "Process running with session ID 78", 220)
	c := s.tool("write_stdin", `{"session_id":78}`, map[string]any{"session_id": 78}, 221)
	s.out(c, "Process running with session ID 78", 251)
	s.tool("exec", `const patch = "*** Begin Patch\n*** Update File: a.go"`, "x", 260)
	got := s.run()
	if len(got) != 3 {
		t.Fatalf("три ожидания: %+v", got)
	}
	if w := got[1]; w.How != StdinPoll || w.Calls != 3 || w.Outcome != Done || w.Command != "go list -m all" {
		t.Errorf("опросы через JSON ячейки: %+v", w)
	}
	got[1] = got[2]
	if w := got[0]; w.How != StdinPoll || w.Calls != 3 || w.Outcome != Done || w.Class != "test" || w.Tokens != 1500 ||
		w.Command != "tools/repo/gotest.sh -run TestX ./bot/..." {
		t.Errorf("опросы codex: %+v", w)
	}
	if w := got[1]; w.How != StdinPoll || w.Class != "build" || w.Outcome != None || w.End.Sub(w.Start) != 30*time.Second {
		t.Errorf("правка посреди опросов: %+v", w)
	}
}

func TestSendAndWakeup(t *testing.T) {
	s := newEvents()
	s.tool("SendMessage", "→ main: готово", map[string]string{"to": "uds:/run/user/1000/cc-socks/1.sock"}, 0)
	s.tool("SendMessage", "→ reviewer: вопрос", map[string]string{"to": "reviewer"}, 1)
	w := s.tool("ScheduleWakeup", "1200s", map[string]int{"delaySeconds": 1200}, 2)
	s.out(w, "scheduled", 2)
	s.add(transcript.Event{Role: transcript.Peer, Who: "reviewer", From: "uds:/run/user/1000/cc-socks/2.sock", Text: "ответ"}, 60)
	s.add(transcript.Event{Role: transcript.Peer, Who: "main", From: "uds:/run/user/1000/cc-socks/1.sock", Text: "ок"}, 90)
	got := s.run()
	if len(got) != 3 {
		t.Fatalf("письма и будильник: %+v", got)
	}
	// Письмо reviewer будит будильник раньше, чем пришёл ответ main.
	if got[0].How != Wakeup || got[0].End.Sub(got[0].Start) != 58*time.Second {
		t.Errorf("будильник: %+v", got[0])
	}
	if got[1].How != Send || got[1].Class != "agent" || got[1].End.Sub(got[1].Start) != 59*time.Second {
		t.Errorf("письмо по имени: %+v", got[1])
	}
	if got[2].How != Send || got[2].End.Sub(got[2].Start) != 90*time.Second {
		t.Errorf("письмо по адресу: %+v", got[2])
	}
}

func TestSendQueuedPeerClosesAtDelivery(t *testing.T) {
	s := newEvents()
	s.tool("SendMessage", "→ recipient: hello", map[string]string{"to": "recipient"}, 2)
	s.add(transcript.Event{Role: transcript.Peer, Who: "recipient", From: "recipient", Queued: true}, 1)

	r := New()
	var got []Wait
	for _, ev := range s.evs {
		got = r.Add(ev)
		if ev.Queued {
			break
		}
	}
	w := one(t, got)
	if w.How != Send || w.Outcome != Done || w.End.Before(w.Start) || !w.End.Equal(w.Start) {
		t.Errorf("первый queued-ответ закрывает письмо по времени доставки: %+v", w)
	}
}

func TestWakeupQueuedMessageClosesAtDelivery(t *testing.T) {
	s := newEvents()
	w := s.tool("ScheduleWakeup", "1200s", map[string]int{"delaySeconds": 1200}, 2)
	s.out(w, "scheduled", 2)
	s.add(transcript.Event{Role: transcript.User, Queued: true}, 1)

	r := New()
	var got []Wait
	for _, ev := range s.evs {
		got = r.Add(ev)
		if ev.Queued {
			break
		}
	}
	wait := one(t, got)
	if wait.How != Wakeup || wait.Outcome != Done || wait.End.Before(wait.Start) || !wait.End.Equal(wait.Start) {
		t.Errorf("первое queued-сообщение закрывает пробуждение по времени доставки: %+v", wait)
	}
}

func TestWakeupEarlyUnqueuedEventClosesAtObservedTime(t *testing.T) {
	s := newEvents()
	w := s.tool("ScheduleWakeup", "1200s", map[string]int{"delaySeconds": 1200}, 2)
	s.out(w, "scheduled", 4)
	s.add(transcript.Event{Role: transcript.User}, 1)

	r := New()
	var got []Wait
	for _, ev := range s.evs {
		got = append(got, r.Add(ev)...)
	}
	wait := one(t, got)
	if wait.How != Wakeup || wait.Outcome != Done || !wait.End.Equal(s.evs[1].Time) {
		t.Errorf("обычное раннее событие закрывает ожидание по последней метке: %+v", wait)
	}
}

func TestWakeupQueuedTimestampAfterStartIsPreserved(t *testing.T) {
	s := newEvents()
	w := s.tool("ScheduleWakeup", "1200s", map[string]int{"delaySeconds": 1200}, 2)
	s.out(w, "scheduled", 4)
	s.add(transcript.Event{Role: transcript.User, Queued: true}, 3)

	r := New()
	var got []Wait
	for _, ev := range s.evs {
		got = append(got, r.Add(ev)...)
	}
	wait := one(t, got)
	if wait.How != Wakeup || wait.Outcome != Done || !wait.End.Equal(s.evs[2].Time) {
		t.Errorf("queued-метка после Start остаётся End даже если предыдущее событие позже: %+v", wait)
	}
}

// Open — строка самого раннего незаконченного; после конца — нет; Close отдаёт незаконченные с исходом none.
func TestOpenClose(t *testing.T) {
	s := newEvents()
	s.tool("SendMessage", "→ main", map[string]string{"to": "main"}, 0)
	a := s.bash(`timeout 270 bash -c 'until [ -f /t/x ]; do sleep 5; done'`, 1, "r1", false)
	r := New()
	for _, e := range s.evs {
		r.Add(e)
	}
	if line, ok := r.Open(); !ok || line != 1 {
		t.Errorf("Open: %d %v", line, ok)
	}
	r.Add(transcript.Event{Role: transcript.Out, CallID: a, Line: 3})
	r.Add(transcript.Event{Role: transcript.Peer, Who: "main", Line: 4})
	if line, ok := r.Open(); !ok || line != 2 {
		t.Errorf("цикл без следующего вызова ещё открыт (может прийти повтор): %d %v", line, ok)
	}
	got := r.Close()
	if len(got) != 1 || got[0].How != Loop || got[0].Outcome != Done {
		t.Errorf("Close: %+v", got)
	}
	if _, ok := r.Open(); ok {
		t.Error("после Close открытых нет")
	}
	r.Add(transcript.Event{Role: transcript.Cmd, Who: "Monitor", CallID: "m1", Line: 9})
	if got := r.Close(); len(got) != 1 || got[0].Outcome != None || !got[0].End.IsZero() {
		t.Errorf("без конца — none: %+v", got)
	}
}

func TestClass(t *testing.T) {
	r := New()
	for cmd, want := range map[string]string{
		"go -C tool test ./cmd/farm/...":                      "test",
		"gofmt -w a.go && go -C tool test ./cmd/farm/...":     "test",
		"go -C tool vet ./...":                                "test",
		"/home/user/bin/glint check ./cmd/... ./internal/...": "test",
		"bash /x/fighters/cleanup-dead/accept-luna1.sh":       "test",
		"go -C tool build -o /tmp/farm ./cmd/farm":            "build",
		"graft exec --heavy -- go -C tool test ./...":         "graft",
		"go run ./cmd/testdata-gen":                           "other",
	} {
		if got := r.class(StdinPoll, cmd); got != want {
			t.Errorf("%q: %s, ждали %s", cmd, got, want)
		}
	}
}

// wfor бойца codex дольше 30 с exec_command: его сессию опрашивают пустым write_stdin - одно ожидание wfor.
func TestCodexWforPolled(t *testing.T) {
	s := newEvents()
	a := s.tool("exec", "wfor exit 4242 -t 10m", "x", 0)
	s.out(a, `{"chunk_id":"a","wall_time_seconds":30.0,"session_id":5,"output":""}`, 30)
	poll := `const r = await tools.write_stdin({session_id:5,chars:"",yield_time_ms:30000}); text(JSON.stringify(r))`
	b := s.tool("exec", poll, "x", 31)
	s.out(b, `{"chunk_id":"b","wall_time_seconds":30.0,"session_id":5,"output":""}`, 61)
	c := s.tool("exec", poll, "x", 62)
	s.out(c, `{"chunk_id":"c","wall_time_seconds":9.0,"exit_code":0,"output":"wfor: done in 1m8s: exit 4242"}`, 71)
	got := s.run()
	if len(got) != 1 || got[0].How != Wfor || got[0].Calls != 3 || got[0].Outcome != Done || got[0].End.Sub(got[0].Start) != 71*time.Second {
		t.Errorf("одно ожидание wfor на три вызова: %+v", got)
	}
}

func TestSnapshotAtEveryEventBoundary(t *testing.T) {
	s := newEvents()
	a := s.bash(`timeout 30 bash -c 'while true; do sleep 5; done'`, 0, "r1", false)
	s.out(a, "", 30)
	b := s.bash(`timeout 30 bash -c 'while true; do sleep 5; done'`, 31, "r2", false)
	s.out(b, "", 61)
	s.tool("SendMessage", "→ main: ready", map[string]string{"to": "main"}, 62)
	w := s.tool("ScheduleWakeup", "60s", map[string]int{"delaySeconds": 60}, 63)
	s.out(w, "scheduled", 64)
	s.add(transcript.Event{Role: transcript.Peer, Who: "main", From: "main", Text: "ok"}, 65)
	bg := s.bash("go test ./...", 66, "r3", true)
	s.out(bg, "Command running in background with ID: b7.", 67)
	s.add(transcript.Event{Role: transcript.Note, Who: "task-notification", Text: "<tool-use-id>" + bg + "</tool-use-id><status>completed</status><summary>exit code 0</summary>"}, 68)

	baseline := New()
	var want []Wait
	for _, ev := range s.evs {
		want = append(want, baseline.Add(ev)...)
	}
	want = append(want, baseline.Close()...)
	for cut := 0; cut <= len(s.evs); cut++ {
		t.Run(fmt.Sprintf("cut-%d", cut), func(t *testing.T) {
			r := New()
			var got []Wait
			for _, ev := range s.evs[:cut] {
				got = append(got, r.Add(ev)...)
			}
			beforeOpen := r.OpenStates()
			data, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			restored := New()
			if err := json.Unmarshal(data, restored); err != nil {
				t.Fatal(err)
			}
			if afterOpen := restored.OpenStates(); !reflect.DeepEqual(afterOpen, beforeOpen) {
				t.Fatalf("OpenStates после восстановления = %+v, до = %+v", afterOpen, beforeOpen)
			}
			for _, ev := range s.evs[cut:] {
				got = append(got, restored.Add(ev)...)
			}
			got = append(got, restored.Close()...)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("после восстановления: %+v, один проход: %+v", got, want)
			}
		})
	}
}

func TestSnapshotRejectsInvalidJSON(t *testing.T) {
	for _, data := range []string{
		"{", "{}", `{"version":3,"cur":-1,"wakeup":-1,"tokens_to":-1}`,
		`{"version":0,"cur":-1,"wakeup":-1,"tokens_to":-1}`,
		`{"version":2,"cur":-1,"wakeup":-1,"tokens_to":-1,"unknown":true}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":["c1"]},"unknown":true}],"cur":-1,"wakeup":-1,"tokens_to":-1}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":["c1"]}}],"cur":9,"wakeup":-1,"tokens_to":-1}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":["c1"]}}],"by_call":{"x":1},"cur":-1,"wakeup":-1,"tokens_to":-1}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":["c1"]}}],"cur":-2,"wakeup":-1,"tokens_to":-1}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":["c1"]}}],"cur":1,"wakeup":-1,"tokens_to":-1}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":["c1"]}}],"cur":-1,"wakeup":1,"tokens_to":-1}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":["c1"]}}],"cur":-1,"wakeup":-1,"tokens_to":1}`,
		`{"version":2,"pending":[null],"cur":-1,"wakeup":-1,"tokens_to":-1}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":[]}}],"cur":-1,"wakeup":-1,"tokens_to":-1}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":["c1"]}}],"by_call":{"x":-1},"cur":-1,"wakeup":-1,"tokens_to":-1}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":["c1"]}}],"sends":[-1],"cur":-1,"wakeup":-1,"tokens_to":-1}`,
		`{"version":2,"pending":[{"wait":{"CallIDs":["c1"]}}],"bg":{"x":-1},"cur":-1,"wakeup":-1,"tokens_to":-1}`,
	} {
		t.Run(data, func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("panic вместо ошибки: %v", p)
				}
			}()
			if err := json.Unmarshal([]byte(data), New()); err == nil {
				t.Fatalf("ожидали ошибку для %s", data)
			}
		})
	}
}

func TestSnapshotRequiresEachPrimaryReference(t *testing.T) {
	for _, field := range []string{"cur", "wakeup", "tokens_to"} {
		t.Run(field, func(t *testing.T) {
			data := map[string]any{"version": 2, "cur": -1, "wakeup": -1, "tokens_to": -1}
			delete(data, field)
			encoded, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, New()); err == nil {
				t.Fatalf("снимок без %s принят: %s", field, encoded)
			}
		})
	}
}

func TestSnapshotUnmarshalReplaceAndFailureAreAtomic(t *testing.T) {
	r := New()
	r.Add(transcript.Event{Role: transcript.Cmd, Who: "Monitor", CallID: "m1", Line: 1})
	before, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.UnmarshalJSON([]byte("{")); err == nil {
		t.Fatal("битый JSON принят")
	}
	for _, bad := range []string{`{"version":2,"cur":9,"wakeup":-1,"tokens_to":-1}`} {
		if err := json.Unmarshal([]byte(bad), r); err == nil {
			t.Fatalf("неверный снимок принят: %s", bad)
		}
		after, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("неудачный Unmarshal изменил состояние:\nдо %s\nпосле %s", before, after)
		}
	}
	if err := json.Unmarshal([]byte(`{"version":2,"cur":-1,"wakeup":-1,"tokens_to":-1}`), r); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Open(); ok {
		t.Fatal("успешный Unmarshal не заменил старое состояние")
	}
}

func TestSnapshotRejectsVersion1(t *testing.T) {
	const old = `{"version":1,"cur":-1,"wakeup":-1,"tokens_to":-1}`
	if err := json.Unmarshal([]byte(old), New()); err == nil {
		t.Fatal("снимок версии 1 принят")
	}
}

func TestSnapshotCoversRecognizerAndPendingFields(t *testing.T) {
	fields := func(value any) []string {
		typ := reflect.TypeOf(value)
		out := make([]string, typ.NumField())
		for i := range out {
			out[i] = typ.Field(i).Name
		}
		slices.Sort(out)
		return out
	}
	if got, want := fields(Recognizer{}), []string{"bg", "byCall", "cur", "lastTime", "polls", "prevCmd", "sends", "sessionCmd", "shellText", "tasks", "tokensTo", "wakeup"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("поля Recognizer поменялись: %v", got)
	}
	if got, want := fields(pending{}), []string{"callAt", "codex", "limit", "outSeen", "replies", "session", "to", "w"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("поля pending поменялись: %v", got)
	}
}

// Следом за дождавшимся wfor - цикл и снова wfor: три ожидания, не повтор.
func TestRepeatSameWay(t *testing.T) {
	s := newEvents()
	a := s.bash("wfor exit 12", 0, "", false)
	s.out(a, "wfor: done in 1s: exit 12", 1)
	b := s.bash("until [ -f done ]; do sleep 5; done", 2, "", false)
	s.out(b, "", 30)
	c := s.bash("wfor exit 13", 31, "", false)
	s.out(c, "wfor: done in 1s: exit 13", 32)
	d := s.bash("wfor exit 14", 33, "", false)
	s.out(d, "wfor: done in 1s: exit 14", 34)
	got := s.run()
	var hows []string
	for _, w := range got {
		hows = append(hows, w.How)
	}
	if !slices.Equal(hows, []string{Wfor, Loop, Wfor, Wfor}) {
		t.Errorf("ожидания: %q", hows)
	}
}

func TestEditCommands(t *testing.T) {
	cases := []struct {
		command string
		want    bool
	}{
		{`sudo sed -i 's/a/b/' file`, true},
		{`git log --grep sleep`, false},
		{`echo "sed -i"`, false},
		{"cat <<'EOF'\\nsed -i x f\\nEOF", false},
		{`sed -Ei 's/a/b/' file`, true},
		{`sed -ni.bak p file`, true},
		{`sed --in-place s/a/b/ file`, true},
		{`sed -n s/-i/x/p file`, false},
		{`sed -es/i/x/ file`, false},
		{`perl -0pi -e 's/a/b/' file`, true},
		{`perl -pi.bak -e 's/a/b/' file`, true},
		{`perl -pe 's/a/b/' file`, false},
		{`ruby -pi -e '$_.upcase!' file`, true},
		{`git commit -m done`, true},
		{`git -C /r commit -m done`, true},
		{`git -c user.name=a apply x.patch`, true},
		{`git -C commit log`, false},
		{`git`, false},
		{`gofmt -w a.go`, true},
		{`gofmt -s -w a.go`, true},
		{`gofmt -l .`, false},
		{`graft exec --heavy -- sudo sed -i x f`, true},
		{`sed -i 'unterminated`, false},
		{`*** Begin Patch`, true},
	}
	for _, tt := range cases {
		if got := edit(transcript.Event{Who: "Bash", Text: tt.command}); got != tt.want {
			t.Errorf("edit(%q) = %t, want %t", tt.command, got, tt.want)
		}
	}
	if got := limitOf(`timeout 600 wfor exit 123`); got != 600*time.Second {
		t.Errorf("limitOf() = %s, want 10m0s", got)
	}
}

func TestCommandHow(t *testing.T) {
	cases := map[string]string{
		"wfor file /tmp/x --timeout 10m":                Wfor,
		"until test -f x; do sleep 10; done":            Loop,
		"~/bin/wait-deploy.sh prod":                     Script,
		"worker wait 1023-1636-move-late --timeout 60m": Script,
		"cd ~/git/x && ~/bin/worker wait abc":           Script,
		"timeout 3600 worker wait abc":                  Script,
		"sleep 30":                                      Sleep,
		"sleep 30 & echo started":                       "",
		"(exec sleep 20) & sleep 0.3; kill %1":          "",
		"sleep 2":                                       "",
		"go test ./...":                                 "",
		"worker run task.md":                            "",
		"worker wait task & disown":                     "",
		`echo "worker wait later"`:                      "",
		"cat > f.md <<'X'\nworker wait abc\nwfor file y\nsleep 60\nX\n": "",
	}
	cases[`echo "wfor line x"`] = ""
	cases[`git log --grep sleep`] = ""
	cases[`bash -c 'while true; do sleep 5; done'`] = Loop
	cases[`timeout 600 wfor exit 123`] = Wfor
	cases[`timeout 30 wfor exit-file f`] = Wfor
	cases[`bash -c 'until grep -q "$x"; do sleep 1; done'`] = Loop
	cases[`bash /x/wait-any.sh 50`] = Script
	cases[`source ./wait-ready.sh 5`] = Script
	cases[`source -- /abs/wait.sh`] = Script
	cases[`source -p /opt /abs/wait.sh`] = Script
	cases[`bash -o pipefail /abs/wait.sh`] = Script
	cases[`bash -s /abs/wait.sh`] = ""
	cases[`cat ./wait-ready.sh`] = ""
	cases[`sleep 30 & echo started`] = ""
	cases[`(exec sleep 20) & sleep 0.3; kill %1`] = ""
	cases[`echo a; sh -c 'echo "x'; wfor exit 123`] = Wfor
	for cmd, want := range cases {
		if got := CommandHow(cmd); got != want {
			t.Errorf("CommandHow(%q) = %q, want %q", cmd, got, want)
		}
	}
}

func TestWakeupReplacedBeforeOutputCountsOnce(t *testing.T) {
	for _, n := range []int{2, 3} {
		t.Run(fmt.Sprintf("%d wakeups", n), func(t *testing.T) {
			s := newEvents()
			var ids []string
			for i := range n {
				ids = append(ids, s.tool("ScheduleWakeup", "60s", map[string]int{"delaySeconds": 60}, i))
			}
			s.out(ids[0], "scheduled", n) // a late output of the replaced wakeup changes nothing
			got := s.run()
			if len(got) != n {
				t.Fatalf("waits = %d, want %d: %+v", len(got), n, got)
			}
			for i, w := range got {
				if w.How != Wakeup || len(w.CallIDs) != 1 || w.CallIDs[0] != ids[i] {
					t.Fatalf("wait %d = %s %v, want wakeup %s", i, w.How, w.CallIDs, ids[i])
				}
			}
		})
	}
}
