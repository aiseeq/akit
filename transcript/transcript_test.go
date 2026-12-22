package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode"
)

func TestParseRecord(t *testing.T) {
	raw := []byte(`{"type":"user","subtype":"s","timestamp":"not-a-date","isCompactSummary":true,"isMeta":true,"origin":{"kind":"human"},"message":{"role":"user","content":[{"type":"text","text":"hello"}],"usage":42},"attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"human"},"prompt":[{"type":"text","text":"queued"}]},"toolUseResult":{"stdout":"ok"},"is_error":true}`)
	rec, err := ParseRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Type != "user" || rec.Subtype != "s" || rec.Timestamp != "not-a-date" || !rec.IsCompactSummary || !rec.IsMeta || rec.Origin.Kind != "human" || rec.Message.Role != "user" || string(rec.Message.Content) != `[{"type":"text","text":"hello"}]` || rec.Attachment.Type != "queued_command" || rec.Attachment.CommandMode != "prompt" || rec.Attachment.Origin.Kind != "human" || string(rec.Attachment.Prompt) != `[{"type":"text","text":"queued"}]` || string(rec.ToolUseResult) != `{"stdout":"ok"}` || !rec.IsError {
		t.Fatalf("record: %+v", rec)
	}
	for _, raw := range []string{`{"type":"user"}`, `{"timestamp":null}`, `{"message":{"usage":42}}`} {
		if _, err := ParseRecord([]byte(raw)); err != nil {
			t.Errorf("ParseRecord(%s): %v", raw, err)
		}
	}
	for _, raw := range []string{`no-json`, `{"timestamp":"cut`, `{"timestamp":42}`, `{"type":"user","timestamp":42}`, `{"message":{"role":42}}`, `{"origin":{"kind":42}}`, `{"attachment":{"type":42}}`, `{"attachment":{"commandMode":42}}`, `{"is_error":42}`} {
		if rec, err := ParseRecord([]byte(raw)); err == nil || !reflect.DeepEqual(rec, Record{}) {
			t.Errorf("ParseRecord(%s) = %+v, %v, want an empty record and an error", raw, rec, err)
		}
	}
}

// A field that does not tell what the record is may be of any type: the record is read without it.
func TestParseRecordFieldOfAnotherType(t *testing.T) {
	const line = `{"type":"user","origin":{"kind":"human"},"cwd":"/p","isSidechain":true,"taskId":"t1","compactMetadata":{"trigger":"auto"},"message":{"role":"user","model":"m","content":"hello"}}`
	whole, err := ParseRecord([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	for from, c := range map[string]struct {
		to    string
		empty func(*Record)
	}{
		`"cwd":"/p"`:           {`"cwd":123`, func(r *Record) { r.Cwd = "" }},
		`"isSidechain":true`:   {`"isSidechain":"yes"`, func(r *Record) { r.IsSidechain = false }},
		`"taskId":"t1"`:        {`"taskId":1`, func(r *Record) { r.TaskID = "" }},
		`{"trigger":"auto"}`:   {`"auto"`, func(r *Record) { r.CompactMetadata = CompactMetadata{} }},
		`"trigger":"auto"`:     {`"trigger":1`, func(r *Record) { r.CompactMetadata = CompactMetadata{} }},
		`"model":"m"`:          {`"model":{}`, func(r *Record) { r.Message.Model = "" }},
		`"role":"user"`:        {`"role":1`, nil},
		`"origin":{"kind":"hu`: {`"cwd":1,"origin":{"kind":7,"x":"hu`, nil},
	} {
		if !strings.Contains(line, from) {
			t.Fatalf("the line has no %s", from)
		}
		got, err := ParseRecord([]byte(strings.Replace(line, from, c.to, 1)))
		if c.empty == nil {
			if err == nil {
				t.Errorf("%s: no error", c.to)
			}
			continue
		}
		want := whole
		c.empty(&want)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v; want %+v", c.to, got, err, want)
		}
	}
}

func TestParseRecordSessionFields(t *testing.T) {
	const attachment = `{"type":"session_cron_carry", "tasks":[{"id":"a"}],"otherArmed":[{"id":"b"}],"other":1}`
	rec, err := ParseRecord([]byte(`{"type":"assistant","cwd":"/p","isSidechain":true,"taskId":"t1","compactMetadata":{"trigger":"auto","preTokens":5},` +
		`"message":{"role":"assistant","model":"m","usage":{"input_tokens":3,"output_tokens":4}},"attachment":` + attachment + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if rec.Cwd != "/p" || !rec.IsSidechain || rec.TaskID != "t1" || rec.CompactMetadata.Trigger != "auto" || rec.Message.Model != "m" {
		t.Errorf("record: %+v", rec)
	}
	if a := rec.Attachment; string(a.Raw) != attachment || string(a.Tasks) != `[{"id":"a"}]` || string(a.OtherArmed) != `[{"id":"b"}]` {
		t.Errorf("attachment: raw %s, tasks %s, otherArmed %s", a.Raw, a.Tasks, a.OtherArmed)
	}
	if usage, err := ParseUsage(rec.Message.Usage); err != nil || usage == nil || usage.Input != 3 || usage.Output != 4 {
		t.Errorf("usage: %+v, %v", usage, err)
	}
	for _, raw := range []string{`{"type":"user"}`, `{"type":"user","attachment":null}`} {
		if rec, err := ParseRecord([]byte(raw)); err != nil || rec.Attachment.Raw != nil || rec.Message.Usage != nil {
			t.Errorf("ParseRecord(%s) = %+v, %v", raw, rec, err)
		}
	}
}

func TestParseBlocks(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`"text"`), json.RawMessage(`{}`), json.RawMessage(`null`)} {
		got, err := ParseBlocks(raw)
		if err != nil || len(got) != 0 {
			t.Errorf("ParseBlocks(%s) = %v, %v", raw, got, err)
		}
	}
	content := json.RawMessage(`[{"type":"tool_use","text":"t","id":"i","tool_use_id":"u","name":"n","path":"p","file_path":"f","filename":"fn","input":{"x":1},"content":[1],"is_error":true}]`)
	blocks, err := ParseBlocks(content)
	if err != nil || len(blocks) != 1 {
		t.Fatalf("blocks: %v, %v", blocks, err)
	}
	b := blocks[0]
	if b.Type != "tool_use" || b.Text != "t" || b.ID != "i" || b.ToolUseID != "u" || b.Name != "n" || b.Path != "p" || b.FilePath != "f" || b.Filename != "fn" || string(b.Input) != `{"x":1}` || string(b.Content) != `[1]` || !b.IsError {
		t.Fatalf("block: %+v", b)
	}
	if got, err := ParseBlocks(json.RawMessage(" \t\r\n[{\"text\":\"a\"}]")); err != nil || len(got) != 1 || got[0].Text != "a" {
		t.Errorf("blocks after white space: %v, %v", got, err)
	}
	if _, err := ParseBlocks(json.RawMessage(`[{"text":42}]`)); err == nil {
		t.Error("invalid block type succeeded unexpectedly")
	}
	if _, err := ParseBlocks(json.RawMessage(`[{"path":42}]`)); err == nil {
		t.Error("invalid path type succeeded unexpectedly")
	}
	rec, err := ParseRecord([]byte(`{"attachment":{"prompt":[{"text":"prompt"}]},"message":{"content":[{"type":"tool_result","content":[{"text":"result"}]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	prompt, err := ParseBlocks(rec.Attachment.Prompt)
	if err != nil || len(prompt) != 1 || prompt[0].Text != "prompt" {
		t.Errorf("prompt blocks: %v, %v", prompt, err)
	}
	message, err := ParseBlocks(rec.Message.Content)
	if err != nil || len(message) != 1 {
		t.Fatalf("message blocks: %v, %v", message, err)
	}
	result, err := ParseBlocks(message[0].Content)
	if err != nil || len(result) != 1 || result[0].Text != "result" {
		t.Errorf("tool result blocks: %v, %v", result, err)
	}
}

type plainRecord struct {
	Type             string `json:"type"`
	Subtype          string `json:"subtype"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	IsMeta           bool   `json:"isMeta"`
	Timestamp        string `json:"timestamp"`
	Message          struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Origin struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	Attachment struct {
		Type        string `json:"type"`
		CommandMode string `json:"commandMode"`
		Origin      struct {
			Kind string `json:"kind"`
		} `json:"origin"`
		Prompt json.RawMessage `json:"prompt"`
	} `json:"attachment"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	IsError       bool            `json:"is_error"`
}

type plainBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	ToolUseID string          `json:"tool_use_id"`
	Name      string          `json:"name"`
	Path      string          `json:"path"`
	FilePath  string          `json:"file_path"`
	Filename  string          `json:"filename"`
	Input     json.RawMessage `json:"input"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func benchmarkRecordWithBlocks() []byte {
	return []byte(`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"` + strings.Repeat("x", 1<<20) + `"}]}}`)
}

func BenchmarkDecodeRecordWithBlocks(b *testing.B) {
	raw := benchmarkRecordWithBlocks()
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.Run("akit", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			rec, err := ParseRecord(raw)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := ParseBlocks(rec.Message.Content); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("event-types-two-unmarshal", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			var rec record
			if err := json.Unmarshal(raw, &rec); err != nil {
				b.Fatal(err)
			}
			var blocks []part
			if err := json.Unmarshal(rec.Message.Content, &blocks); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("plain-two-unmarshal", func(b *testing.B) {
		b.ResetTimer()
		for range b.N {
			var rec plainRecord
			if err := json.Unmarshal(raw, &rec); err != nil {
				b.Fatal(err)
			}
			var blocks []plainBlock
			if err := json.Unmarshal(rec.Message.Content, &blocks); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestPayloadAllCases(t *testing.T) {
	for _, r := range "payloadidtype" {
		for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
			if folded > unicode.MaxASCII {
				t.Fatalf("payload: не-ASCII вариант %U", folded)
			}
		}
	}
	for mask := range 1 << 7 {
		key := []byte("payload")
		for i := range key {
			if mask&(1<<i) != 0 {
				key[i] -= 'a' - 'A'
			}
		}
		raw := append([]byte(`{"`), key...)
		raw = append(raw, []byte(`":{}}`)...)
		if !containsPayload(raw) {
			t.Fatalf("не найден %q", raw)
		}
	}
}

func TestToolNamesZeroValue(t *testing.T) {
	var names ToolNames
	names.AddPossible("example")
	if !names.Any(func(name string) bool { return name == "example" }) {
		t.Fatal("нулевое значение не сохранило имя")
	}
}

// readAll — события файла строками «строка роль who: текст».
func readAll(t *testing.T, path string, keep func([]byte) bool) ([]string, Meta) {
	t.Helper()
	var got []string
	meta, err := Read(path, keep, func(ev Event) {
		who := ""
		if ev.Who != "" {
			who = ev.Who + ": "
		}
		got = append(got, fmt.Sprintf("%d %s %s%s", ev.Line, ev.Role, who, ev.Shown()))
	})
	if err != nil {
		t.Fatal(err)
	}
	return got, meta
}

func TestReadClaude(t *testing.T) {
	got, meta := readAll(t, "testdata/claude.jsonl", nil)
	if meta.Name != "main" {
		t.Errorf("name %q", meta.Name)
	}
	want := []string{
		"3 user привет, сделай sub",
		"4 agent Делаю.",
		"4 cmd Bash: go test ./...",
		"5 out Bash: ok  akit/edit",
		"6 cmd AskUserQuestion: {\"questions\":[]}",
		"7 ask sub (Recommended) ← Какое имя?",
		"8 peer reviewer: имя — sub",
		"9 user и ещё вопрос",
		"10 note task-notification: <task-notification>done</task-notification>",
		"11 note compact: context compacted",
		"12 user смотри скрин\n[image]",
		"14 cmd SendMessage: → main: готово",
	}
	if strings.Join(got, "\n|") != strings.Join(want, "\n|") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Поля записи, боковая ветка, картинки отдельно от слов, напоминания обвязки вырезаны.
func TestReadClaudeRecordFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := []string{
		`{"type":"user","origin":{"kind":"human"},"uuid":"u1","sessionId":"s1","cwd":"/w/a","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":[{"type":"text","text":"глянь<system-reminder>\nобвязка\n</system-reminder>"},{"type":"image","source":{}}]}}`,
		`{"type":"user","origin":{"kind":"human"},"uuid":"u2","timestamp":"2026-10-25T10:00:01Z","message":{"role":"user","content":"<system-reminder>только обвязка</system-reminder>"}}`,
		`{"type":"assistant","uuid":"u3","cwd":"/w/b","isSidechain":true,"timestamp":"2026-10-25T10:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"раз"},{"type":"text","text":"два"}]}}`,
		`{"type":"user","origin":{"kind":"peer"},"timestamp":"2026-10-25T10:00:03Z","message":{"role":"user","content":"<cross-session-message from=\"x\" from-name=\"main\">\nделай\n</cross-session-message>\n<system-reminder>r</system-reminder>"}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var evs []Event
	if _, err := Read(path, nil, func(ev Event) { evs = append(evs, ev) }); err != nil {
		t.Fatal(err)
	}
	if len(evs) != 4 {
		t.Fatalf("ждали 4 события (реплика из одной обвязки — не реплика), %d: %+v", len(evs), evs)
	}
	if e := evs[0]; e.Text != "глянь" || e.Images != 1 || e.UUID != "u1" || e.SessionID != "s1" || e.Cwd != "/w/a" || e.Sidechain {
		t.Errorf("реплика: %+v", e)
	}
	if e := evs[0]; e.Shown() != "глянь\n[image]" {
		t.Errorf("показ: %q", e.Shown())
	}
	if a, b := evs[1], evs[2]; a.Text != "раз" || b.Text != "два" || a.UUID != "u3" || b.UUID != "u3" || a.Line != b.Line || !a.Sidechain || a.Cwd != "/w/b" {
		t.Errorf("части ответа — одна запись: %+v %+v", a, b)
	}
	if e := evs[3]; e.Role != Peer || e.Who != "main" || e.From != "x" || e.Text != "делай" {
		t.Errorf("письмо: %+v", e)
	}
}

func TestReadCodex(t *testing.T) {
	got, _ := readAll(t, "testdata/codex.jsonl", nil)
	want := []string{
		"3 user Бриф: добавь тест",
		"4 cmd exec: sub 'a' 'b' f.go",
		"5 out exec: sub: 1 replacement in 1 file: f.go 1 (line 3)\n",
		"6 cmd exec_command: go test ./...",
		"7 out exec_command: ok",
		"9 agent Готово.",
		"10 note compact: context compacted",
	}
	if strings.Join(got, "\n|") != strings.Join(want, "\n|") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestReadKeepFilter(t *testing.T) {
	got, meta := readAll(t, "testdata/claude.jsonl", func(raw []byte) bool { return bytes.Contains(raw, []byte("sub")) })
	if meta.Name != "main" {
		t.Errorf("name lost with a raw filter: %q", meta.Name)
	}
	if len(got) != 3 || !strings.HasPrefix(got[0], "3 user") || !strings.HasPrefix(got[2], "8 peer") {
		t.Errorf("events: %q", got)
	}
}

func TestShort(t *testing.T) {
	if got := Short("  a\n  b  c ", 0); got != "a ⏎ b c" {
		t.Errorf("got %q", got)
	}
	if got := Short("абвгд", 3); got != "абв…(+2)" {
		t.Errorf("got %q", got)
	}
}

func TestReadBadLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	data := `{"type":"user","timestamp":"2026-10-25T10:00:00Z","origin":{"kind":"human"},"message":{"role":"user","content":"раз"}}
{"type":"user","timestamp":"кривая","origin":{"kind":"human"},"message":{"role":"user","content":"два"}}
{"type":"progress"}
{"type":"user","timestamp":"2026-10-25T10:0`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	got, meta := readAll(t, path, nil)
	if len(got) != 1 || got[0] != "1 user раз" || meta.Bad != 2 {
		t.Errorf("events %q, bad %d", got, meta.Bad)
	}
}

// events — события файла из строк lines.
func events(t *testing.T, lines ...string) ([]Event, Meta) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var evs []Event
	meta, err := Read(path, nil, func(ev Event) { evs = append(evs, ev) })
	if err != nil {
		t.Fatal(err)
	}
	return evs, meta
}

// Расход ответа, рассуждение, id вызова и ошибка вывода, вложение, ход и бриф.
func TestReadClaudeReplyAndCalls(t *testing.T) {
	evs, _ := events(t,
		`{"type":"user","promptId":"p1","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"Ты суб-агент: сделай X"}}`,
		`{"type":"assistant","requestId":"r1","timestamp":"2026-10-25T10:00:01Z","message":{"id":"m1","model":"claude-test-opus","content":[{"type":"thinking","thinking":"","signature":"s"}],"usage":{"input_tokens":5,"output_tokens":1,"cache_read_input_tokens":7,"cache_creation_input_tokens":3,"cache_creation":{"ephemeral_5m_input_tokens":1,"ephemeral_1h_input_tokens":2},"speed":"fast","inference_geo":"us"}}}`,
		`{"type":"assistant","requestId":"r1","timestamp":"2026-10-25T10:00:02Z","message":{"id":"m1","model":"claude-test-opus","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"Skill","input":{"skill":"sleep"}}],"usage":{"input_tokens":5,"output_tokens":9}}}`,
		`{"type":"user","promptId":"p1","timestamp":"2026-10-25T10:00:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":[{"type":"text","text":"нет скилла"}]}]}}`,
		`{"type":"attachment","timestamp":"2026-10-25T10:00:04Z","attachment":{"type":"hook_success","hookEvent":"PostToolUse","stdout":"ок","toolUseID":"t1"}}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:00:05Z","message":{"id":"m2","model":"claude-test-opus","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}`,
		`{"type":"user","isMeta":true,"promptId":"p2","timestamp":"2026-10-25T10:00:06Z","message":{"role":"user","content":"Stop hook feedback: дальше"}}`,
	)
	got := make([]string, 0, len(evs))
	for _, e := range evs {
		got = append(got, fmt.Sprintf("%d %s %s %s", e.Line, e.Role, e.Who, e.Text))
	}
	want := []string{"1 note prompt Ты суб-агент: сделай X", "2 think  ", "3 cmd Skill {\"skill\":\"sleep\"}",
		"4 out Skill нет скилла", "5 attach hook_success ок", "6 note reply response without text", "7 note meta Stop hook feedback: дальше"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("события:\n%s\nждали:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if evs[0].PromptID != "p1" || evs[6].PromptID != "p2" {
		t.Errorf("ход: %q %q", evs[0].PromptID, evs[6].PromptID)
	}
	r := evs[1].Reply
	if r == nil || r.ID != "m1" || r.RequestID != "r1" || r.Model != "claude-test-opus" || r.Usage == nil {
		t.Fatalf("ответ: %+v", r)
	}
	if u := *r.Usage; u.Input != 5 || u.Output != 1 || u.CacheRead != 7 || u.CacheWrite != 3 || u.Write5m != 1 || u.Write1h != 2 || !u.Fast || u.Geo != "us" {
		t.Errorf("расход: %+v", u)
	}
	if c := evs[2]; c.CallID != "t1" || string(c.Raw) != `{"skill":"sleep"}` || c.Reply.StopReason != "tool_use" || c.Reply.Usage.Output != 9 {
		t.Errorf("вызов: %+v %+v", c, c.Reply)
	}
	if o := evs[3]; o.CallID != "t1" || !o.Error || o.Reply != nil || !strings.Contains(string(o.Raw), "нет скилла") {
		t.Errorf("вывод: %+v", o)
	}
	if a := evs[4]; !strings.Contains(string(a.Raw), `"hookEvent":"PostToolUse"`) {
		t.Errorf("вложение: %s", a.Raw)
	}
	if evs[5].Reply == nil || evs[5].Reply.ID != "m2" {
		t.Errorf("ответ без частей потерян: %+v", evs[5])
	}
}

// Сессия из session_meta, папка из turn_context, id вызова, ошибка exec, команды во всех кавычках.
func TestReadCodexSession(t *testing.T) {
	evs, meta := events(t,
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"c1","cwd":"/w/a","originator":"codex-tui"}}`,
		`{"timestamp":"2026-10-25T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"деплой"}]}}`,
		`{"timestamp":"2026-10-25T10:00:02Z","type":"turn_context","payload":{"cwd":"/w/b"}}`,
		"{\"timestamp\":\"2026-10-25T10:00:03Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"custom_tool_call\",\"name\":\"exec\",\"call_id\":\"k1\",\"input\":\"await exec_command({cmd: 'ls -a'}); await exec_command({cmd: `echo \\\"$X\\\"`}); exec_command({cmd: \\\"pwd\\\"})\"}}",
		`{"timestamp":"2026-10-25T10:00:04Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"k1","output":[{"type":"input_text","text":"Script failed\nWall time 0.1 s\nOutput:\nboom"}]}}`,
	)
	if meta.Originator != "codex-tui" {
		t.Errorf("originator %q", meta.Originator)
	}
	got := make([]string, 0, len(evs))
	for _, e := range evs {
		got = append(got, fmt.Sprintf("%s %s %s %s %s %v", e.Role, e.SessionID, e.Cwd, e.CallID, e.Text, e.Error))
	}
	want := []string{"user c1 /w/a  деплой false", "cmd c1 /w/b k1 ls -a false", `cmd c1 /w/b k1 echo "$X" false`,
		"cmd c1 /w/b k1 pwd false", "out c1 /w/b k1 boom true"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("события:\n%s\nждали:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var code string
	if json.Unmarshal(evs[1].Raw, &code) != nil || !strings.HasPrefix(code, "await exec_command") {
		t.Errorf("ввод exec: %s", evs[1].Raw)
	}
}

// Записи system, toolUseResult у out и ask, реплика из очереди.
func TestReadClaudeSystemResultQueued(t *testing.T) {
	evs, _ := events(t,
		`{"type":"system","subtype":"compact_boundary","timestamp":"2026-10-25T10:00:00Z","content":"Conversation compacted","compactMetadata":{"durationMs":4200}}`,
		`{"type":"system","subtype":"informational","timestamp":"2026-10-25T10:00:01Z","content":"Compacted while idle, before the prompt cache expired"}`,
		`{"type":"system","subtype":"turn_duration","timestamp":"2026-10-25T10:00:02Z","durationMs":900}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:00:03Z","message":{"id":"m1","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}},{"type":"tool_use","id":"t2","name":"AskUserQuestion","input":{}}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:04Z","toolUseResult":{"stdout":"a","persistedOutputPath":"/p/1.txt","persistedOutputSize":12},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a"}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:05Z","toolUseResult":{"answers":{"Куда?":"туда"}},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","is_error":true,"content":"answered"}]}}`,
		`{"type":"attachment","timestamp":"2026-10-25T10:00:06Z","attachment":{"type":"queued_command","prompt":"и ещё","origin":{"kind":"human"},"commandMode":"prompt"}}`,
	)
	got := make([]string, 0, len(evs))
	for _, e := range evs {
		got = append(got, fmt.Sprintf("%s %s %s %s", e.Role, e.Who, e.Subtype, e.Text))
	}
	want := []string{"note system compact_boundary Conversation compacted",
		"note system informational Compacted while idle, before the prompt cache expired", "note system turn_duration ",
		"cmd Bash  ls", "cmd AskUserQuestion  {}", "out Bash  a", "ask   туда ← Куда?", "user   и ещё"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("события:\n%s\nждали:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var meta struct {
		CompactMetadata struct{ DurationMs int64 } `json:"compactMetadata"`
	}
	if json.Unmarshal(evs[0].Raw, &meta) != nil || meta.CompactMetadata.DurationMs != 4200 {
		t.Errorf("запись system целиком: %s", evs[0].Raw)
	}
	if o := evs[5]; !strings.Contains(string(o.Result), `"persistedOutputPath":"/p/1.txt"`) {
		t.Errorf("toolUseResult у out: %s", o.Result)
	}
	if a := evs[6]; !a.Error || string(a.Raw) != `"answered"` || !strings.Contains(string(a.Result), "туда") {
		t.Errorf("ask: error %v raw %s result %s", a.Error, a.Raw, a.Result)
	}
	if q := evs[7]; !q.Queued || !strings.Contains(string(q.Raw), `"commandMode":"prompt"`) {
		t.Errorf("из очереди: %v %s", q.Queued, q.Raw)
	}
	if evs[3].Queued || evs[3].Result != nil {
		t.Error("признаки у чужих событий")
	}
}

// TUI: реплики и текст агента — из event_msg, response_item с ними — нет; расход token_count; сессия — первая.
func TestReadCodexEvents(t *testing.T) {
	evs, meta := events(t,
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"child","cwd":"/w","originator":"codex_exec","creator_account_id":"acc1"}}`,
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"parent","cwd":"/p","originator":"codex-tui","creator_account_id":"acc2"}}`,
		`{"timestamp":"2026-10-25T10:00:01Z","type":"turn_context","payload":{"cwd":"/w","model":"gpt-test-model"}}`,
		`{"timestamp":"2026-10-25T10:00:02.001Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"посмотри"},{"type":"input_image","image_url":"data:"}]}}`,
		`{"timestamp":"2026-10-25T10:00:02Z","type":"event_msg","payload":{"type":"user_message","message":"посмотри","images":[],"local_images":["/x.png"]}}`,
		`{"timestamp":"2026-10-25T10:00:03Z","type":"event_msg","payload":{"type":"agent_message","message":"смотрю"}}`,
		`{"timestamp":"2026-10-25T10:00:03.001Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"смотрю"}]}}`,
		`{"timestamp":"2026-10-25T10:00:04Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<turn_aborted>\nThe user interrupted"}]}}`,
		`{"timestamp":"2026-10-25T10:00:05Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":null}}`,
		`{"timestamp":"2026-10-25T10:00:06Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":60,"output_tokens":7,"reasoning_output_tokens":3,"total_tokens":107},"last_token_usage":{"input_tokens":50,"total_tokens":52},"model_context_window":258400},"rate_limits":{"primary":{"used_percent":31,"window_minutes":10080,"resets_at":1793082766},"secondary":null,"plan_type":"prolite"}}}`,
	)
	if meta.Originator != "codex_exec" || meta.Account != "acc1" {
		t.Errorf("meta %+v", meta)
	}
	got := make([]string, 0, len(evs))
	for _, e := range evs {
		got = append(got, fmt.Sprintf("%s %s %s %s %d", e.Role, e.SessionID, e.Time.Format("05.000"), e.Text, e.Images))
	}
	want := []string{"user child 02.000 посмотри 1", "agent child 03.000 смотрю 0",
		"note child 06.000 tokens total 107, last 52; limit 31% of 10080 min 0"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("события:\n%s\nждали:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	tk := evs[2].Tokens
	if tk == nil || tk.Model != "gpt-test-model" || tk.Total.CachedInput != 60 || tk.Total.ReasoningOutput != 3 ||
		tk.ContextWindow != 258400 || tk.Limits.PlanType != "prolite" || tk.Limits.Primary.ResetsAt != 1793082766 ||
		tk.Limits.Secondary != nil {
		t.Errorf("расход: %+v %+v", tk, tk.Limits)
	}
}

// exec без событий user_message и agent_message: реплики и текст агента — из response_item.
func TestReadCodexExecMessages(t *testing.T) {
	evs, _ := events(t,
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"c1","originator":"codex_exec"}}`,
		`{"timestamp":"2026-10-25T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"бриф: agent_message"}]}}`,
		`{"timestamp":"2026-10-25T10:00:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"готово"}]}}`,
	)
	if len(evs) != 2 || evs[0].Text != "бриф: agent_message" || evs[1].Role != Agent {
		t.Errorf("события %+v", evs)
	}
}

func TestWithoutResults(t *testing.T) {
	evs, _ := events(t,
		`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"id":"m1","content":[{"type":"text","text":"пишу \"type\":\"tool_result\""}],"usage":{"output_tokens":1}}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"x"}]}}`,
	)
	if len(evs) != 2 {
		t.Fatalf("без отсева %d событий", len(evs))
	}
	path := filepath.Join(t.TempDir(), "s.jsonl")
	data := `{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"id":"m1","content":[{"type":"text","text":"пишу \"type\":\"tool_result\""}],"usage":{"output_tokens":1}}}
{"type":"user","timestamp":"2026-10-25T10:00:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"x"}]}}
`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	got, _ := readAll(t, path, WithoutResults)
	if len(got) != 1 || !strings.HasPrefix(got[0], "1 agent") {
		t.Errorf("отсев: %q", got)
	}
}

// Parser по строкам: тот же разбор, что у Read, имя инструмента помнится между вызовами.
func TestParser(t *testing.T) {
	p := NewParser()
	lines := []string{
		`{"type":"agent-name","agentName":"main"}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:00Z","origin":{"kind":"human"},"message":{"role":"user","content":"сделай<system-reminder>шум</system-reminder>"}}`,
		`{"type":"assistant","timestamp":"2026-10-25T10:00:01Z","message":{"id":"m1","content":[{"type":"text","text":"Куда?"},{"type":"tool_use","id":"t2","name":"AskUserQuestion","input":{}}]}}`,
		`{"type":"user","timestamp":"2026-10-25T10:00:02Z","toolUseResult":{"answers":{"Куда?":"туда"}},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"answered"}]}}`,
	}
	var got []string
	for _, l := range lines {
		evs, err := p.Parse([]byte(l))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs {
			got = append(got, fmt.Sprintf("%d %s %s", e.Line, e.Role, e.Text))
		}
	}
	want := []string{"0 user сделай", "0 agent Куда?", "0 cmd {}", "0 ask туда ← Куда?"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("события:\n%s\nждали:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if _, err := p.Parse([]byte(`{"type":"user","timest`)); err == nil {
		t.Error("truncated JSON succeeded unexpectedly")
	}
	for _, raw := range []string{
		`{"type":"user","message":{"role":"user","content":"text"}}`,
		`{"type":"user","timestamp":"bad","message":{"role":"user","content":"text"}}`,
	} {
		if _, err := p.Parse([]byte(raw)); err == nil {
			t.Errorf("Parse(%s) succeeded without a valid timestamp", raw)
		}
	}
}

// Parser preserves the record field types independently of the public decoder.
func TestParserRecordFieldValidation(t *testing.T) {
	p := NewParser()
	for _, raw := range []string{
		`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"usage":42}}`,
	} {
		if _, err := p.Parse([]byte(raw)); err == nil {
			t.Errorf("Parse(%s) succeeded unexpectedly", raw)
		}
	}
	if _, err := p.Parse([]byte(`{"type":"progress","is_error":42}`)); err != nil {
		t.Errorf("top-level is_error: %v", err)
	}
	evs, err := p.Parse([]byte(`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"ok"},{"type":"text","text":42}]}}`))
	if err != nil || len(evs) != 0 {
		t.Errorf("a message with a broken block: events=%+v err=%v, want neither", evs, err)
	}
	evs, err = p.Parse([]byte(`{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":[{"type":"tool_result","content":"ok","path":42}]}}`))
	if err != nil || len(evs) != 1 || evs[0].Role != Out || evs[0].Text != "ok" {
		t.Errorf("block path should remain ignored: events=%+v err=%v", evs, err)
	}
}

// Копия rollout фермы: session_meta после событий — новая сессия; учётка расхода — последнего session_meta;
// last_token_usage нет — Last nil; пустой вывод exec — тоже событие out.
func TestReadCodexSlices(t *testing.T) {
	tc := func(ts string, total int, last string) string {
		return `{"timestamp":"2026-10-25T10:00:0` + ts + `Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":` +
			fmt.Sprint(total) + `}` + last + `}}}`
	}
	evs, meta := events(t,
		tc("0", 10, `,"last_token_usage":{"total_tokens":0}`),
		`{"timestamp":"2026-10-25T10:00:01Z","type":"session_meta","payload":{"id":"s1","cwd":"/a","creator_account_id":"acc1"}}`,
		`{"timestamp":"2026-10-25T10:00:01Z","type":"session_meta","payload":{"id":"parent","cwd":"/p","creator_account_id":"acc1"}}`,
		`{"timestamp":"2026-10-25T10:00:02Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"true"}}`,
		`{"timestamp":"2026-10-25T10:00:03Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":"Script completed\nWall time 0.1s\nOutput:\n"}}`,
		tc("4", 20, ""),
		`{"timestamp":"2026-10-25T10:00:05Z","type":"session_meta","payload":{"id":"s2","cwd":"/b","creator_account_id":"acc2"}}`,
		tc("6", 5, `,"last_token_usage":{"total_tokens":5}`),
	)
	if meta.Account != "acc1" {
		t.Errorf("Meta.Account %q, want the first", meta.Account)
	}
	got := make([]string, 0, len(evs))
	for _, e := range evs {
		acc := ""
		if e.Tokens != nil {
			acc = e.Tokens.Account
		}
		got = append(got, fmt.Sprintf("%s %s %s %s %q", e.Role, e.SessionID, e.Cwd, acc, e.Text))
	}
	want := []string{`note    "tokens total 10, last 0"`, `cmd s1 /a  "true"`, `out s1 /a  ""`,
		`note s1 /a acc1 "tokens total 20"`, `note s2 /b acc2 "tokens total 5, last 5"`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("события:\n%s\nждали:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if evs[0].Tokens.Last == nil || evs[3].Tokens.Last != nil {
		t.Error("Last: нули и отсутствие не различаются")
	}
}

// exec_command с пустой командой (так пишут бойцы codex): событие cmd с кодом вызова как есть, вывод — к нему.
func TestCodexPayloadParsingEdges(t *testing.T) {
	tests := []struct {
		name string
		fn   func() string
		want string
	}{
		{name: "args JSON object", fn: func() string { return string(argsJSON(`{"cmd":"echo"}`, json.RawMessage(`"fallback"`))) }, want: `{"cmd":"echo"}`},
		{name: "args malformed fallback", fn: func() string { return string(argsJSON(`not json`, json.RawMessage(`"record"`))) }, want: `"record"`},
		{name: "args empty fallback", fn: func() string { return string(argsJSON("", nil)) }, want: ""},
		{name: "command string", fn: func() string { return argsCommand(`{"cmd":"echo hi"}`) }, want: "echo hi"},
		{name: "command array", fn: func() string { return argsCommand(`{"cmd":["echo","hi"]}`) }, want: "echo hi"},
		{name: "alternate command array", fn: func() string { return argsCommand(`{"cmd":false,"command":["git","status"]}`) }, want: "git status"},
		{name: "null command", fn: func() string { return argsCommand(`{"cmd":null,"command":["ls"]}`) }, want: "ls"},
		{name: "blank command before another", fn: func() string { return argsCommand(`{"cmd":" ","command":"ls"}`) }, want: "ls"},
		{name: "blank command array", fn: func() string { return argsCommand(`{"cmd":[""],"workdir":"/x"}`) }, want: ""},
		{name: "malformed command fallback", fn: func() string { return argsCommand(`{`) }, want: "{"},
		{name: "empty output object fallback", fn: func() string {
			got, failed := outputText(json.RawMessage(`{"output":""}`))
			return fmt.Sprintf("%s|%t", got, failed)
		}, want: `{"output":""}|false`},
		{name: "wrong output type fallback", fn: func() string {
			got, failed := outputText(json.RawMessage(`{"output":7}`))
			return fmt.Sprintf("%s|%t", got, failed)
		}, want: `{"output":7}|false`},
		{name: "failed output text", fn: func() string {
			got, failed := outputText(json.RawMessage(`[{"type":"input_text","text":"Script failed with code 2\\nOutput:\\nno"}]`))
			return fmt.Sprintf("%s|%t", got, failed)
		}, want: `Script failed with code 2\nOutput:\nno|true`},
		{name: "empty raw output", fn: func() string { got, failed := outputText(nil); return fmt.Sprintf("%s|%t", got, failed) }, want: "|false"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.fn(); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReadCodexEmptyCmd(t *testing.T) {
	evs, _ := events(t,
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"s1"}}`,
		`{"timestamp":"2026-10-25T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"c1","name":"exec","input":"const r=await tools.exec_command({cmd:\"\",workdir:\"/w\"});text(r.output)\n"}}`,
		`{"timestamp":"2026-10-25T10:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"Script completed\nWall time 0.1 seconds\nOutput:\n"}]}}`,
		`{"timestamp":"2026-10-25T10:00:03Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"c2","name":"exec","input":"await tools.exec_command({cmd:\"\"}); await tools.exec_command({cmd:\"ls\"})"}}`,
	)
	got := make([]string, 0, len(evs))
	for _, e := range evs {
		got = append(got, fmt.Sprintf("%s %s %s %q", e.Role, e.Who, e.CallID, e.Text))
	}
	want := []string{`cmd exec c1 "const r=await tools.exec_command({cmd:\"\",workdir:\"/w\"});text(r.output)\n"`,
		`out exec c1 ""`, `cmd exec c2 "ls"`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("события:\n%s\nждали:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A token_count whose total repeats the previous report (the first one: zero) is a repeat, not a call: it has no price
// usage. A report without info does not move the remembered total.
func TestCodexRepeatedTotalIsNotACall(t *testing.T) {
	tc := func(ts string, total int) string {
		return `{"timestamp":"2026-10-25T10:00:0` + ts + `Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":` +
			fmt.Sprint(total) + `,"total_tokens":` + fmt.Sprint(total) + `},"last_token_usage":{"input_tokens":7,"total_tokens":7}}}}`
	}
	limitsOnly := `{"timestamp":"2026-10-25T10:00:03Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"primary":{"used_percent":1}}}}`
	evs, _ := events(t, tc("0", 0), tc("1", 7), tc("2", 7), limitsOnly, tc("4", 7), tc("5", 14))
	var got []string
	for _, e := range evs {
		got = append(got, fmt.Sprintf("%v/%v", e.Tokens.Repeat, e.Tokens.PriceUsage() != nil))
	}
	want := []string{"true/false", "false/true", "true/false", "false/false", "true/false", "false/true"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("repeat/priced %v, want %v", got, want)
	}
}

// Follow, пропустивший строки (SkipThrough), помнит итог последнего token_count: повтор сразу после пропуска — тоже не вызов.
func TestCodexRepeatAfterSkipIsNotACall(t *testing.T) {
	tc := func(ts string, total int) string {
		return `{"timestamp":"2026-10-25T10:00:0` + ts + `Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":` +
			fmt.Sprint(total) + `,"total_tokens":` + fmt.Sprint(total) + `},"last_token_usage":{"input_tokens":7,"total_tokens":7}}}}`
	}
	meta := `{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"0199abcd-0000-7000-8000-000000000001","cwd":"/synthetic"}}`
	data := []byte(strings.Join([]string{meta, tc("1", 7), tc("2", 14), tc("3", 14), tc("4", 21)}, "\n") + "\n")
	f := NewFollow()
	if err := f.Prescan(data); err != nil {
		t.Fatal(err)
	}
	if err := f.SkipThrough(3); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := f.Feed(data, func(e Event) {
		if e.Tokens != nil {
			got = append(got, fmt.Sprintf("%d:%v", e.Line, e.Tokens.Repeat))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if want := "[4:true 5:false]"; fmt.Sprint(got) != want {
		t.Fatalf("line:repeat after skip %v, want %s", got, want)
	}
}

// A call whose command is blank gives an event with the code or the arguments as they are: a call with input is never
// lost, so a check that reads events sees it.
func TestBlankCommandGivesEvent(t *testing.T) {
	for _, c := range []struct{ payload, want string }{
		{`{"type":"custom_tool_call","call_id":"c","name":"exec","input":"exec_command({cmd:\" \"}); readFile(\"/x\")"}`, `exec_command({cmd:" "}); readFile("/x")`},
		{`{"type":"custom_tool_call","call_id":"c","name":"exec","input":"exec_command({cmd:'\\t'}); exec_command({cmd:\"\\n\"}); exec_command({cmd:\"ls\"})"}`, `\t|ls`},
		{`{"type":"function_call","call_id":"c","name":"exec_command","arguments":"{\"cmd\":\"\",\"workdir\":\"/x\"}"}`, `{"cmd":"","workdir":"/x"}`},
		{`{"type":"function_call","call_id":"c","name":"exec_command","arguments":"{\"cmd\":\"\\n\",\"workdir\":\"/x\"}"}`, `{"cmd":"\n","workdir":"/x"}`},
		{`{"type":"function_call","call_id":"c","name":"shell","arguments":"{\"cmd\":null,\"command\":[\"ls\"]}"}`, "ls"},
		{`{"type":"function_call","call_id":"c","name":"shell","arguments":"{\"command\":[\"\"],\"workdir\":\"/x\"}"}`, `{"command":[""],"workdir":"/x"}`},
		{`{"type":"function_call","call_id":"c","name":"shell","arguments":"{\"command\":[],\"workdir\":\"/x\"}"}`, `{"command":[],"workdir":"/x"}`},
		{`{"type":"function_call","call_id":"c","name":"shell","arguments":"{\"command\":\" \",\"workdir\":\"/x\"}"}`, `{"command":" ","workdir":"/x"}`},
	} {
		evs, _ := events(t, `{"timestamp":"2026-10-25T10:00:03Z","type":"response_item","payload":`+c.payload+`}`)
		var got []string
		for _, e := range evs {
			if e.Role == Cmd {
				got = append(got, e.Text)
			}
		}
		if strings.Join(got, "|") != c.want {
			t.Errorf("%s: events %q, want %q", c.payload, got, c.want)
		}
	}
}

// A local_shell_call gives its command and is the tool of its output on every way to read; several commands of one
// custom_tool_call are several events of one call with one output.
func TestReadCodexCalls(t *testing.T) {
	item := func(payload string) string {
		return `{"timestamp":"2026-10-25T10:00:00Z","type":"response_item","payload":` + payload + `}`
	}
	input := strings.Join([]string{
		`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"s1"}}`,
		item(`{"type":"local_shell_call","call_id":"a","id":"x","status":"completed","action":{"type":"exec","command":["bash","-lc","go test"],"timeout_ms":1000}}`),
		item(`{"type":"function_call_output","call_id":"a","output":"ok"}`),
		item(`{"type":"local_shell_call","id":"b","status":"completed","action":{"type":"exec","command":["ls"]}}`),
		item(`{"type":"shell_output","call_id":"b","output":"f"}`),
		item(`{"type":"shell_output","call_id":"unknown","output":"of no call"}`),
		item(`{"type":"custom_tool_call","name":"exec","call_id":"c","input":"await exec_command({cmd:\"one\"}); await exec_command({cmd:\"two\"})"}`),
		item(`{"type":"custom_tool_call_output","call_id":"c","output":"1 2"}`),
		item(`{"type":"local_shell_call","call_id":"d","action":{"type":"exec","command":[]}}`),
		item(`{"type":"function_call_output","call_id":"d","output":"none"}`),
	}, "\n") + "\n"
	want := []string{
		`cmd local_shell a "bash -lc go test"`, `out local_shell a "ok"`,
		`cmd local_shell b "ls"`, `out local_shell b "f"`,
		`cmd exec c "one"`, `cmd exec c "two"`, `out exec c "1 2"`,
		`cmd local_shell d ""`, `out local_shell d "none"`,
	}
	var evs []Event
	add := func(e Event) { evs = append(evs, e) }
	check := func(way string, err error, want []string) {
		t.Helper()
		got := make([]string, 0, len(evs))
		for _, e := range evs {
			got = append(got, fmt.Sprintf("%s %s %s %q", e.Role, e.Who, e.CallID, e.Text))
		}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %v, events\n%s\nwant\n%s", way, err, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	_, err := ReadReader("r", strings.NewReader(input), nil, add)
	check("ReadReader", err, want)
	if !strings.Contains(string(evs[0].Raw), `"timeout_ms":1000`) || !bytes.Equal(evs[4].Raw, evs[5].Raw) {
		t.Errorf("raw calls: %s, %s, %s", evs[0].Raw, evs[4].Raw, evs[5].Raw)
	}
	evs = nil
	_, err = ReadReaderCalls("r", strings.NewReader(input), add, nil)
	check("ReadReaderCalls", err, want)
	evs = nil
	p := NewParser()
	for line := range strings.Lines(input) {
		got, err := p.Parse([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, got...)
	}
	check("Parse", nil, want)
	// the filter drops the calls: their outputs keep the name of the tool, and the filter is given it
	evs = nil
	named := false
	_, err = ReadReaderWithTools("r", strings.NewReader(input), func(raw []byte, names ToolNames) bool {
		named = named || names.Any(func(name string) bool { return name == localShell })
		return bytes.Contains(raw, []byte(`_output"`))
	}, add)
	check("ReadReaderWithTools", err, []string{want[1], want[3], want[6], want[8]})
	if !named {
		t.Error("the filter was not given local_shell")
	}
	// the filter learns the name from a kept call without a command
	named = false
	_, err = ReadReaderWithTools("r", strings.NewReader(item(`{"type":"local_shell_call","call_id":"d","action":{"command":[]}}`)+"\n{}\n"), func(_ []byte, names ToolNames) bool {
		named = named || names.Any(func(name string) bool { return name == localShell })
		return true
	}, add)
	if err != nil || !named {
		t.Errorf("a call without a command: %v, the filter was given local_shell: %v", err, named)
	}
}
