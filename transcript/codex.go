package transcript

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type payload struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Name      string          `json:"name"`
	Content   json.RawMessage `json:"content"`
	Input     json.RawMessage `json:"input"`
	Arguments json.RawMessage `json:"arguments"`
	Action    json.RawMessage `json:"action"` // local_shell_call
	CallID    string          `json:"call_id"`
	Output    json.RawMessage `json:"output"`
	// session_meta и turn_context
	ID               string `json:"id"`
	Cwd              string `json:"cwd"`
	Originator       string `json:"originator"`
	CreatorAccountID string `json:"creator_account_id"`
	Model            string `json:"model"`
	// event_msg: user_message, agent_message, token_count
	Message       string            `json:"message"`
	Images        []json.RawMessage `json:"images"`
	LocalImages   []json.RawMessage `json:"local_images"`
	Info          *tokenInfo        `json:"info"`
	RateLimits    *rateLimits       `json:"rate_limits"`
	Item          *codexCommandItem `json:"item"`
	StartedAtMS   int64             `json:"started_at_ms"`
	CompletedAtMS int64             `json:"completed_at_ms"`
}

// CodexOriginatorIsUser reports whether a Codex session was started in its interactive terminal.
func CodexOriginatorIsUser(originator string) bool { return originator == "codex-tui" }

// CodexOriginator picks who ran a Codex session: the first originator that is not empty in its session_meta records, in the
// order of the lines. It is empty until one is found; a value saved earlier goes on from there.
type CodexOriginator string

// Add takes the next record: its type and the originator of its payload. It reports whether the originator is known: later
// records do not change it.
func (o *CodexOriginator) Add(recordType, originator string) bool {
	if *o == "" && recordType == "session_meta" {
		*o = CodexOriginator(originator)
	}
	return *o != ""
}

// CodexCommandResult — завершение одной команды оболочки из item_completed.
type CodexCommandResult struct {
	Line               int
	Started, Completed time.Time
	Command            string
	ExitCode           int
	Output             string
}

// CodexCommandResults читает завершённые вызовы оболочки из rollout codex.
func CodexCommandResults(path string) ([]CodexCommandResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open transcript: %w", err)
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	marker := []byte(`"CommandExecution"`)
	var results []CodexCommandResult
	for n := 1; ; n++ {
		line, err := readLineView(r)
		if bytes.Contains(line, marker) {
			if result, ok := parseCodexCommandResult(line, n); ok {
				results = append(results, result)
			}
		}
		if errors.Is(err, io.EOF) {
			return results, nil
		}
		if err != nil {
			return nil, fmt.Errorf("scan transcript: %w", err)
		}
	}
}

type codexCommandItem struct {
	Type     string   `json:"type"`
	Command  []string `json:"command"`
	ExitCode *int     `json:"exit_code"`
}

type codexCommandItemWithOutput struct {
	codexCommandItem
	Output string `json:"aggregated_output"`
}

type codexCommandRecordWithOutput struct {
	Type    string `json:"type"`
	Payload struct {
		Type          string                      `json:"type"`
		Item          *codexCommandItemWithOutput `json:"item"`
		StartedAtMS   int64                       `json:"started_at_ms"`
		CompletedAtMS int64                       `json:"completed_at_ms"`
	} `json:"payload"`
}

func parseCodexCommandResult(raw []byte, line int) (CodexCommandResult, bool) {
	var rec codexCommandRecordWithOutput
	if json.Unmarshal(raw, &rec) != nil {
		return CodexCommandResult{}, false
	}
	if rec.Type != "event_msg" || rec.Payload.Type != "item_completed" || rec.Payload.Item == nil {
		return CodexCommandResult{}, false
	}
	return commandResult(line, rec.Payload.StartedAtMS, rec.Payload.CompletedAtMS, rec.Payload.Item.codexCommandItem, rec.Payload.Item.Output)
}

func codexCommandResultFromPayload(recType string, pl *payload, line int) (CodexCommandResult, bool) {
	if recType != "event_msg" || pl == nil || pl.Type != "item_completed" || pl.Item == nil {
		return CodexCommandResult{}, false
	}
	return commandResult(line, pl.StartedAtMS, pl.CompletedAtMS, *pl.Item, "")
}

func commandResult(line int, started, completed int64, it codexCommandItem, output string) (CodexCommandResult, bool) {
	if it.Type != "CommandExecution" || len(it.Command) == 0 || it.ExitCode == nil || *it.ExitCode < 0 {
		return CodexCommandResult{}, false
	}
	return CodexCommandResult{Line: line, Started: time.UnixMilli(started), Completed: time.UnixMilli(completed), Command: it.Command[len(it.Command)-1], ExitCode: *it.ExitCode, Output: output}, true
}

type tokenInfo struct {
	Total         tokenUsage  `json:"total_token_usage"`
	Last          *tokenUsage `json:"last_token_usage"`
	ContextWindow int64       `json:"model_context_window"`
}

type tokenUsage struct {
	Input           int64 `json:"input_tokens"`
	CachedInput     int64 `json:"cached_input_tokens"`
	CacheWrite      int64 `json:"cache_write_input_tokens"`
	Output          int64 `json:"output_tokens"`
	ReasoningOutput int64 `json:"reasoning_output_tokens"`
	Total           int64 `json:"total_tokens"`
}

func (u tokenUsage) usage() TokenUsage {
	return TokenUsage{Input: u.Input, CachedInput: u.CachedInput, CacheWrite: u.CacheWrite, Output: u.Output,
		ReasoningOutput: u.ReasoningOutput, Total: u.Total}
}

type rateLimits struct {
	Primary   *rateWindow `json:"primary"`
	Secondary *rateWindow `json:"secondary"`
	PlanType  string      `json:"plan_type"`
}

type rateWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int64   `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"`
}

func (w *rateWindow) window() *RateWindow {
	if w == nil {
		return nil
	}
	return &RateWindow{UsedPercent: w.UsedPercent, WindowMinutes: w.WindowMinutes, ResetsAt: w.ResetsAt}
}

// codexParser помнит имена вызовов по call_id (вывод ссылается на вызов), сессию из session_meta (её id и папку
// получают события, папку меняет turn_context), модель хода и учётку последнего session_meta. eventUser и
// eventAgent — в файле есть события user_message и agent_message: реплики и текст агента берутся из них, а не из
// response_item. named — session_meta уже дал сессию, а событий после него ещё не было.
type codexParser struct {
	tools                        map[string]string
	session, cwd, account, model string
	originator                   CodexOriginator
	// firstAccount — учётка первого session_meta для Meta.Account; account — последнего, для Tokens.Account.
	firstAccount          string
	eventUser, eventAgent bool
	named                 bool
	opened                bool // there was a session_meta
	// total — total_tokens of the last token_count with info: a report that repeats it is not a new call.
	total int64
}

func newCodexParser() *codexParser { return &codexParser{tools: map[string]string{}} }

// Обвязка codex подкладывает в начало беседы инструкции и окружение сообщениями пользователя — это не реплики;
// <turn_aborted> — её же вставка после прерванного хода.
var codexInjected = []string{"<environment_context>", "# AGENTS.md instructions", "<user_instructions>",
	"<permissions instructions>", "<turn_aborted>"}

func (p *codexParser) parse(rec *record) []Event {
	events := p.events(rec)
	if len(events) > 0 {
		p.named = false
	}
	for i := range events {
		events[i].SessionID, events[i].Cwd = p.session, p.cwd
	}
	return events
}

func (p *codexParser) events(rec *record) []Event {
	pl := rec.Payload
	ev := func(role Role, who, text string) []Event {
		if strings.TrimSpace(text) == "" {
			return nil
		}
		return []Event{{Role: role, Who: who, Text: text}}
	}
	switch rec.Type {
	case "session_meta":
		p.opened = true
		// rollout суб-агента повторяет сразу за своим session_meta родительский: это не новая сессия. session_meta
		// после событий — новая: копия rollout фермы (*.rollout.jsonl) начинает им срез следующей сессии, а
		// бывает, что он идёт после первых token_count (49 из 1997 rollout за 31 день по замеру).
		if pl.ID != "" && !p.named {
			p.session, p.named = pl.ID, true
			if pl.Cwd != "" {
				p.cwd = pl.Cwd
			}
		}
		p.originator.Add(rec.Type, pl.Originator)
		if pl.CreatorAccountID != "" {
			p.account = pl.CreatorAccountID
			if p.firstAccount == "" {
				p.firstAccount = pl.CreatorAccountID
			}
		}
		return nil
	case "turn_context":
		if pl.Cwd != "" {
			p.cwd = pl.Cwd
		}
		if pl.Model != "" {
			p.model = pl.Model
		}
		return nil
	case "compacted":
		return []Event{{Role: Note, Who: compactWho, Text: compactText}}
	case "event_msg":
		return p.eventMsg(pl, ev)
	}
	if rec.Type != "response_item" {
		return nil
	}
	return p.responseItem(pl, ev)
}

// localShell names the tool of a local_shell_call.
const localShell = "local_shell"

// responseItem — сообщения беседы (если файл не пишет их событиями), вызовы и их вывод.
func (p *codexParser) responseItem(pl *payload, ev func(Role, string, string) []Event) []Event {
	switch pl.Type {
	case "message":
		text, images, _ := content(pl.Content)
		withImages := func(es []Event) []Event {
			for i := range es {
				es[i].Images = images
			}
			return es
		}
		switch pl.Role {
		case "assistant":
			if p.eventAgent {
				return nil
			}
			return withImages(ev(Agent, "", text))
		case "user":
			if p.eventUser {
				return nil
			}
			for _, pre := range codexInjected {
				if strings.HasPrefix(strings.TrimSpace(text), pre) {
					return nil
				}
			}
			return withImages(ev(User, "", text))
		}
	case "custom_tool_call":
		p.tools[pl.CallID] = pl.Name
		var out []Event
		for _, c := range execCommands(str(pl.Input)) {
			out = append(out, ev(Cmd, pl.Name, c)...)
		}
		return call(out, pl.CallID, pl.Input)
	case "function_call":
		p.tools[pl.CallID] = pl.Name
		args := str(pl.Arguments)
		cmd := argsCommand(args)
		if strings.TrimSpace(cmd) == "" {
			cmd = args // a blank command does not hide a call that has arguments
		}
		return call(ev(Cmd, pl.Name, cmd), pl.CallID, argsJSON(args, pl.Arguments))
	case "local_shell_call":
		// The record has no tool name. Codex pairs the output by id when the call has no call_id.
		id := cmp.Or(pl.CallID, pl.ID)
		p.tools[id] = localShell
		// A call without a command is a call too: its output has a pair.
		return call([]Event{{Role: Cmd, Who: localShell, Text: argsCommand(string(pl.Action))}}, id, pl.Action)
	case "custom_tool_call_output", "function_call_output":
		return p.output(pl)
	default:
		// The output of a known call is its output under any type name.
		if _, known := p.tools[pl.CallID]; known && strings.HasSuffix(pl.Type, "_output") {
			return p.output(pl)
		}
	}
	return nil
}

func (p *codexParser) output(pl *payload) []Event {
	text, failed := outputText(pl.Output)
	// Вывод есть и пустой: exec с пустым выводом после шапки «Script completed» — тоже вывод вызова.
	return []Event{{Role: Out, Who: p.tools[pl.CallID], Text: text, CallID: pl.CallID, Raw: pl.Output, Error: failed}}
}

// eventMsg — события event_msg: реплики и текст агента (когда файл их пишет) и расход.
func (p *codexParser) eventMsg(pl *payload, ev func(Role, string, string) []Event) []Event {
	switch pl.Type {
	case "user_message":
		if !p.eventUser {
			return nil
		}
		images := len(pl.Images) + len(pl.LocalImages)
		if strings.TrimSpace(pl.Message) == "" && images > 0 {
			return []Event{{Role: User, Images: images}}
		}
		out := ev(User, "", pl.Message)
		for i := range out {
			out[i].Images = images
		}
		return out
	case "agent_message":
		if !p.eventAgent {
			return nil
		}
		return ev(Agent, "", pl.Message)
	case "token_count":
		if pl.Info == nil && pl.RateLimits == nil {
			return nil
		}
		t := &Tokens{Model: p.model, Account: p.account}
		if pl.Info != nil {
			t.Total, t.ContextWindow = pl.Info.Total.usage(), pl.Info.ContextWindow
			t.Repeat = t.Total.Total == p.total
			p.total = t.Total.Total
			if pl.Info.Last != nil {
				last := pl.Info.Last.usage()
				t.Last = &last
			}
		}
		if l := pl.RateLimits; l != nil {
			t.Limits = &RateLimits{Primary: l.Primary.window(), Secondary: l.Secondary.window(), PlanType: l.PlanType}
		}
		return []Event{{Role: Note, Who: "token_count", Text: t.String(), Tokens: t}}
	}
	return nil
}

const (
	tokenTotalFormat = "tokens total %d"
	tokenLastFormat  = ", last %d"
	tokenLimitFormat = "; limit %.0f%% of %d min"
)

// String — расход строкой для показа.
func (t *Tokens) String() string {
	s := fmt.Sprintf(tokenTotalFormat, t.Total.Total)
	if t.Last != nil {
		s += fmt.Sprintf(tokenLastFormat, t.Last.Total)
	}
	if t.Limits != nil && t.Limits.Primary != nil {
		s += fmt.Sprintf(tokenLimitFormat, t.Limits.Primary.UsedPercent, t.Limits.Primary.WindowMinutes)
	}
	return s
}

// call — id вызова и сырой JSON у событий вызова или вывода.
func call(events []Event, id string, raw json.RawMessage) []Event {
	for i := range events {
		events[i].CallID, events[i].Raw = id, raw
	}
	return events
}

// str — JSON-строка поля записи; не строка — пусто.
func str(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// argsJSON — аргументы function_call: сами аргументы, если это JSON, иначе поле записи как есть (JSON-строка).
func argsJSON(args string, field json.RawMessage) json.RawMessage {
	if json.Valid([]byte(args)) {
		return json.RawMessage(args)
	}
	return field
}

// cmdField — поле cmd в коде вызова exec (codex зовёт exec_command из JS): строка в двойных, одинарных или
// обратных кавычках.
var cmdField = newLazyRegexp(`\bcmd\s*:\s*("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|` + "`(?:[^`\\\\]|\\\\.)*`" + `)`)

// execCommands достаёт команды из JS-кода вызова exec, по событию на команду; не нашлось ни одной непустой
// (exec_command({cmd:""}) — 4 из 67796 вызовов за 10 дней по замеру) — код как есть: вызов не пропадает.
// Строка в двойных кавычках — JSON-строка, в одинарных и обратных — как написана, без кавычек.
func execCommands(code string) []string {
	var cmds []string
	for _, m := range cmdField.FindAllStringSubmatch(code, -1) {
		s := m[1]
		if s[0] != '"' || json.Unmarshal([]byte(s), &s) != nil {
			s = s[1 : len(s)-1]
		}
		if strings.TrimSpace(s) != "" {
			cmds = append(cmds, s)
		}
	}
	if len(cmds) == 0 {
		return []string{code}
	}
	return cmds
}

// argsCommand — команда из аргументов function_call (старый вид: exec_command, shell): первое непустое поле; оба
// пусты или null — пустая команда, ни одного поля не разобрать — аргументы как есть.
func argsCommand(args string) string {
	var a struct {
		Cmd     json.RawMessage `json:"cmd"`
		Command json.RawMessage `json:"command"`
	}
	if json.Unmarshal([]byte(args), &a) != nil {
		return args
	}
	cmd := args
	for _, raw := range []json.RawMessage{a.Cmd, a.Command} {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			var list []string
			if json.Unmarshal(raw, &list) != nil {
				continue
			}
			s = strings.Join(list, " ")
		}
		if cmd = s; strings.TrimSpace(cmd) != "" {
			break
		}
	}
	return cmd
}

// execHeader — шапка, которую exec codex ставит перед выводом команды.
var execHeader = newLazyRegexp(`^Script (?:completed|failed)[^\n]*\n(?:Wall time [^\n]*\n)?(?:Output:\n)?\n?`)

// outputText — вывод вызова: строка, массив input_text или {"output": "…"}; шапка exec срезается. Failed —
// exec сообщил в шапке, что скрипт упал.
func outputText(raw json.RawMessage) (text string, failed bool) {
	if t, images, _ := content(raw); t != "" || images > 0 {
		return execHeader.ReplaceAllString(t, ""), strings.HasPrefix(t, "Script failed")
	}
	var o struct {
		Output string `json:"output"`
	}
	if json.Unmarshal(raw, &o) == nil && o.Output != "" {
		return o.Output, false
	}
	return string(raw), false
}
