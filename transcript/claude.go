package transcript

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/price"
)

// record — запись транскрипта: поля Claude Code и codex вместе, по полю payload видно, чья.
type record struct {
	decodedParts     []part
	partsReady       bool
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	Timestamp        string          `json:"timestamp"`
	UUID             string          `json:"uuid"`
	SessionID        string          `json:"sessionId"`
	Cwd              string          `json:"cwd"`
	IsSidechain      bool            `json:"isSidechain"`
	PromptID         string          `json:"promptId"`
	RequestID        string          `json:"requestId"`
	Origin           *origin         `json:"origin"`
	IsCompactSummary bool            `json:"isCompactSummary"`
	IsMeta           bool            `json:"isMeta"`
	Message          *message        `json:"message"`
	Content          json.RawMessage `json:"content"` // текст записи system
	Attachment       json.RawMessage `json:"attachment"`
	ToolUseResult    json.RawMessage `json:"toolUseResult"`
	Payload          *payload        `json:"payload"`
}

type origin struct {
	Kind string `json:"kind"`
}

type message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ID         string          `json:"id"`
	Model      string          `json:"model"`
	StopReason string          `json:"stop_reason"`
	Usage      *usage          `json:"usage"`
}

// usage — расход ответа, как его пишет Claude Code.
type usage struct {
	Input         int64 `json:"input_tokens"`
	Output        int64 `json:"output_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
	Split         *struct {
		Write5m int64 `json:"ephemeral_5m_input_tokens"`
		Write1h int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	Speed string `json:"speed"`
	Geo   string `json:"inference_geo"`
}

// Record is the Claude Code record shape used by consumers that need the original JSON values.
type Record struct {
	Type             string           `json:"type"`
	Subtype          string           `json:"subtype"`
	Timestamp        string           `json:"timestamp"`
	Cwd              string           `json:"cwd"`
	IsSidechain      bool             `json:"isSidechain"`
	IsCompactSummary bool             `json:"isCompactSummary"`
	IsMeta           bool             `json:"isMeta"`
	Origin           RecordOrigin     `json:"origin"`
	Message          RecordMessage    `json:"message"`
	Attachment       RecordAttachment `json:"attachment"`
	ToolUseResult    json.RawMessage  `json:"toolUseResult"`
	IsError          bool             `json:"is_error"`
	TaskID           string           `json:"taskId"`          // the timer whose prompt the record is
	CompactMetadata  CompactMetadata  `json:"compactMetadata"` // of a system record of subtype compact_boundary
}

// CompactMetadata describes a compaction of the conversation.
type CompactMetadata struct {
	Trigger string `json:"trigger"` // auto or manual
}

// RecordOrigin is the origin field of a Claude Code record.
type RecordOrigin struct {
	Kind string `json:"kind"`
}

// RecordMessage contains the role and original content of a Claude Code message. ParseUsage reads Usage.
type RecordMessage struct {
	Role    string          `json:"role"`
	Model   string          `json:"model"`
	Content json.RawMessage `json:"content"`
	Usage   json.RawMessage `json:"usage"`
}

// RecordAttachment contains the fields used by queued Claude Code records and by the timers a new conversation takes
// over (session_cron_carry). Raw is the whole attachment as written.
type RecordAttachment struct {
	Raw         json.RawMessage `json:"-"`
	Type        string          `json:"type"`
	CommandMode string          `json:"commandMode"`
	Origin      RecordOrigin    `json:"origin"`
	Prompt      json.RawMessage `json:"prompt"`
	Tasks       json.RawMessage `json:"tasks"`      // the session's own timers
	OtherArmed  json.RawMessage `json:"otherArmed"` // timers of the earlier conversation
}

// UnmarshalJSON decodes the fields and keeps the original value.
func (a *RecordAttachment) UnmarshalJSON(raw []byte) error {
	type plain RecordAttachment
	if err := json.Unmarshal(raw, (*plain)(a)); err != nil {
		return fmt.Errorf("attachment: %w", err)
	}
	if string(raw) != "null" {
		a.Raw = bytes.Clone(raw)
	}
	return nil
}

// Block is one content block from a Claude Code message, attachment, or tool result.
type Block struct {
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

// ParseRecord decodes the Claude Code fields exposed by Record. Other fields are ignored. A value of another type is
// an error in the fields that tell what the record is, and an empty field in the rest: Cwd, IsSidechain, TaskID,
// CompactMetadata, Message.Model.
func ParseRecord(raw []byte) (Record, error) {
	var rec Record
	err := decodeRecord(raw, &rec)
	var wrongType *json.UnmarshalTypeError
	if errors.As(err, &wrongType) {
		rec, err = parseRecordLoosely(raw)
	}
	if err != nil {
		return Record{}, fmt.Errorf("transcript: %w", err)
	}
	return rec, nil
}

// parseRecordLoosely takes the fields that may be of another type out of the decoding of Record: an outer field hides
// the embedded one of the same name.
func parseRecordLoosely(raw []byte) (Record, error) {
	var loose struct {
		Record
		Cwd             json.RawMessage `json:"cwd"`
		IsSidechain     json.RawMessage `json:"isSidechain"`
		TaskID          json.RawMessage `json:"taskId"`
		CompactMetadata json.RawMessage `json:"compactMetadata"`
		Message         struct {
			RecordMessage
			Model json.RawMessage `json:"model"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &loose); err != nil {
		return Record{}, fmt.Errorf("not a JSON record: %w", err)
	}
	rec := loose.Record
	rec.Message = loose.Message.RecordMessage
	rec.Cwd, rec.TaskID, rec.Message.Model = jsonText(loose.Cwd), jsonText(loose.TaskID), jsonText(loose.Message.Model)
	rec.IsSidechain = string(loose.IsSidechain) == "true"
	var compact struct {
		Trigger json.RawMessage `json:"trigger"`
	}
	if json.Unmarshal(loose.CompactMetadata, &compact) == nil {
		rec.CompactMetadata.Trigger = jsonText(compact.Trigger)
	}
	return rec, nil
}

// ParseBlocks decodes a JSON array of content blocks. Missing and non-array values return no blocks.
func ParseBlocks(raw json.RawMessage) ([]Block, error) { return parseBlocks[Block](raw) }

func parseBlocks[T any](raw json.RawMessage) ([]T, error) {
	if text := bytes.TrimLeft(raw, " \t\r\n"); len(text) == 0 || text[0] != '[' {
		return nil, nil
	}
	var blocks []T
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, fmt.Errorf("transcript: content blocks: %w", err)
	}
	return blocks, nil
}

// decodeRecord decodes a line into a Record or into the record of events.
func decodeRecord[T Record | record](raw []byte, rec *T) error {
	if err := json.Unmarshal(raw, rec); err != nil {
		return fmt.Errorf("not a JSON record: %w", err)
	}
	return nil
}

// ParseUsage reads the usage object of a Claude Code reply (message.usage) as Reply.Usage has it; null — nil.
func ParseUsage(raw []byte) (*price.Usage, error) {
	var u *usage
	if err := json.Unmarshal(raw, &u); err != nil {
		return nil, fmt.Errorf("transcript: reply usage: %w", err)
	}
	return u.priced(), nil
}

func (u *usage) priced() *price.Usage {
	if u == nil {
		return nil
	}
	var write5m, write1h int64
	if u.Split != nil {
		write5m, write1h = u.Split.Write5m, u.Split.Write1h
	}
	p := price.NewUsage(u.Input, u.Output, u.CacheRead, u.CacheCreation, write5m, write1h, u.Speed == "fast", u.Geo)
	return &p
}

// attachment — вложение: тип, реплика из очереди и поля, в которых бывает его сообщение.
type attachment struct {
	Raw      json.RawMessage `json:"-"`
	Type     string          `json:"type"`
	Prompt   json.RawMessage `json:"prompt"`
	Origin   *origin         `json:"origin"`
	Content  json.RawMessage `json:"content"`
	Text     json.RawMessage `json:"text"`
	Stdout   json.RawMessage `json:"stdout"`
	Snippet  json.RawMessage `json:"snippet"`
	Filename json.RawMessage `json:"filename"`
	Path     json.RawMessage `json:"path"`
	Skills   json.RawMessage `json:"skills"`
}

var attachmentTextPaths = map[string][][]string{
	"instructions":           {{"files", "content"}},
	"mcp_instructions_delta": {{"addedBlocks"}},
	"hook_blocking_error":    {{"blockingError", "blockingError"}},
	"file":                   {{"content", "file", "content"}},
	"nested_memory":          {{"content", "content"}},
}

type part struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Name      string          `json:"name"`
	ID        string          `json:"id"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// claudeParser помнит имена вызванных инструментов: вывод ссылается на вызов по id.
type claudeParser struct {
	tools            map[string]string
	remindersRemoved bool
}

func newClaudeParser() *claudeParser { return &claudeParser{tools: map[string]string{}} }

// parseLine — события строки с меткой времени записи. Ошибка — строка не JSON (файл дописывается прямо сейчас
// или испорчен) или у записи с событиями кривая метка.
func parseLine(raw []byte, claude *claudeParser, codex *codexParser) ([]Event, error) {
	events, _, err := parseLineKind(raw, claude, codex)
	return events, err
}

func parseLineKind(raw []byte, claude *claudeParser, codex *codexParser) ([]Event, bool, error) {
	var rec record
	if err := decodeRecord(raw, &rec); err != nil {
		return nil, false, err
	}
	return parseRecordKind(&rec, raw, claude, codex)
}

func parseRecordKind(rec *record, raw []byte, claude *claudeParser, codex *codexParser) ([]Event, bool, error) {
	var events []Event
	if rec.Payload != nil {
		events = codex.parse(rec)
	} else {
		events = claude.parse(rec, raw)
		for i := range events {
			events[i].UUID, events[i].SessionID, events[i].Cwd = rec.UUID, rec.SessionID, rec.Cwd
			if rec.Message != nil {
				events[i].MessageID = rec.Message.ID
			}
			events[i].Sidechain, events[i].PromptID = rec.IsSidechain, rec.PromptID
		}
	}
	if len(events) == 0 {
		return nil, rec.Payload != nil, nil // у служебных записей метки может не быть, и она не нужна
	}
	t, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
	if err != nil {
		return nil, rec.Payload != nil, fmt.Errorf("record time: %w", err)
	}
	for i := range events {
		events[i].Time = t
	}
	return events, rec.Payload != nil, nil
}

func (p *claudeParser) parse(rec *record, raw []byte) []Event {
	ev := func(role Role, who, text string) Event { return Event{Role: role, Who: who, Text: text} }
	switch rec.Type {
	case "assistant":
		return p.assistant(rec, ev)
	case "user":
		return p.user(rec, ev)
	case "attachment":
		return attached(rec.Attachment, ev)
	case "system":
		// сжатие (compact_boundary и его compactMetadata), «Compacted while idle» (informational), длительность
		// хода, итог хуков: подробности — в записи целиком
		e := ev(Note, systemWho, str(rec.Content))
		e.Subtype, e.Raw = rec.Subtype, bytes.Clone(raw)
		return []Event{e}
	}
	return nil
}

// attached — вложение: письмо или реплика из очереди — по источнику, остальное — событие attach с вложением целиком.
func attached(raw json.RawMessage, ev func(Role, string, string) Event) []Event {
	var a attachment
	if len(raw) == 0 || json.Unmarshal(raw, &a) != nil || a.Type == "" {
		return nil
	}
	a.Raw = raw
	if a.Type == "queued_command" {
		kind := ""
		if a.Origin != nil {
			kind = a.Origin.Kind
		}
		out, _ := fromOrigin(kind, a.Prompt, ev)
		for i := range out {
			out[i].Queued, out[i].Raw = true, raw
		}
		return out
	}
	e := ev(Attach, a.Type, a.text())
	e.Raw = raw
	return []Event{e}
}

// text — сообщение вложения: первое непустое строковое поле или массив строк из известных.
func (a *attachment) text() string {
	for _, field := range []struct {
		raw      json.RawMessage
		itemName string
	}{{a.Content, ""}, {a.Text, ""}, {a.Stdout, ""}, {a.Snippet, ""}, {a.Prompt, ""}} {
		if s := attachmentFieldText(field.raw, field.itemName); s != "" {
			return s
		}
	}
	// Nested attachment payloads share the same path walker; array traversal preserves item order.
	for _, path := range attachmentTextPaths[a.Type] {
		if s, known := attachmentPathText(a.Raw, path); known && s != "" {
			return s
		}
	}
	for _, raw := range []json.RawMessage{a.Filename, a.Path} {
		if s := attachmentFieldText(raw, ""); s != "" {
			return s
		}
	}
	if s := attachmentFieldText(a.Skills, "name"); s != "" {
		return s
	}
	return ""
}

func attachmentPathText(raw json.RawMessage, path []string) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) { // null is not a known empty value
		return "", false
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) == nil {
		lines := make([]string, 0, len(items))
		for _, item := range items {
			text, known := attachmentPathText(item, path)
			if !known {
				return "", false
			}
			if text != "" {
				lines = append(lines, text)
			}
		}
		return strings.Join(lines, "\n"), true
	}
	if len(path) == 0 {
		var text string
		return text, json.Unmarshal(raw, &text) == nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return "", false
	}
	field, ok := fields[path[0]]
	if !ok {
		return "", false
	}
	return attachmentPathText(field, path[1:])
}

func attachmentFieldText(raw json.RawMessage, itemName string) string {
	if s := str(raw); s != "" {
		return s
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return ""
	}
	lines := make([]string, 0, len(items))
	for _, item := range items {
		var s string
		if len(item) > 0 && item[0] == '"' && json.Unmarshal(item, &s) == nil { // a string item; an empty one adds no line, null is not a string
			if s != "" {
				lines = append(lines, s)
			}
			continue
		}
		var named map[string]json.RawMessage
		if itemName == "" || json.Unmarshal(item, &named) != nil {
			return ""
		}
		nameRaw := bytes.TrimSpace(named[itemName])
		if len(nameRaw) == 0 || nameRaw[0] != '"' {
			return ""
		}
		var name string
		if json.Unmarshal(nameRaw, &name) != nil {
			return ""
		}
		if name != "" {
			lines = append(lines, name)
		}
	}
	return strings.Join(lines, "\n")
}

const (
	replyWho    = "reply"
	emptyReply  = "response without text"
	compactWho  = "compact"
	compactText = "context compacted"
	systemWho   = "system"
	promptWho   = "prompt"
	metaWho     = "meta"
)

// assistant — части ответа модели. Каждая запись с расходом даёт хотя бы одно событие: расход считают по записям.
func (p *claudeParser) assistant(rec *record, ev func(Role, string, string) Event) []Event {
	m := rec.Message
	if m == nil {
		return nil
	}
	var out []Event
	ps := parts(m.Content)
	for i := range ps {
		pt := &ps[i]
		switch pt.Type {
		case "text":
			if strings.TrimSpace(pt.Text) != "" {
				out = append(out, ev(Agent, "", pt.Text))
			}
		case "thinking":
			out = append(out, ev(Think, "", pt.Thinking))
		case "tool_use":
			p.tools[pt.ID] = pt.Name
			e := ev(Cmd, pt.Name, toolInput(pt.Name, pt.Input))
			e.CallID, e.Raw = pt.ID, pt.Input
			out = append(out, e)
		}
	}
	if len(out) == 0 && m.Usage != nil {
		out = append(out, ev(Note, replyWho, emptyReply))
	}
	reply := &Reply{ID: m.ID, RequestID: rec.RequestID, Model: m.Model, StopReason: m.StopReason, Usage: m.Usage.priced()}
	for i := range out {
		out[i].Reply = reply
	}
	return out
}

func (p *claudeParser) user(rec *record, ev func(Role, string, string) Event) []Event {
	if rec.Message == nil {
		return nil
	}
	if rec.IsCompactSummary {
		return []Event{ev(Note, compactWho, compactText)}
	}
	if rec.Origin != nil && rec.Origin.Kind != "" {
		events, removed := fromOrigin(rec.Origin.Kind, rec.Message.Content, ev)
		p.remindersRemoved = removed
		return events
	}
	text, images, ps := rec.messageContent()
	if !hasResult(ps) {
		return prompt(rec, text, images, ev)
	}
	var out []Event
	for i := range ps {
		pt := &ps[i]
		if pt.Type != "tool_result" {
			continue
		}
		name := p.tools[pt.ToolUseID]
		if name == "AskUserQuestion" {
			if answers, match := askAnswers(rec.ToolUseResult); answers != "" {
				e := ev(Ask, "", answers)
				e.Answer = match
				e.CallID, e.Error, e.Raw, e.Result = pt.ToolUseID, pt.IsError, pt.Content, rec.ToolUseResult
				out = append(out, e)
				continue
			}
		}
		text, images, _ := content(pt.Content)
		e := ev(Out, name, text)
		e.Images = images
		e.CallID, e.Error, e.Raw, e.Result = pt.ToolUseID, pt.IsError, pt.Content, rec.ToolUseResult
		out = append(out, e)
	}
	return out
}

// messageContent повторно использует части, уже разобранные для восстановления имён вызовов.
func (rec *record) messageContent() (string, int, []part) {
	if !rec.partsReady {
		return content(rec.Message.Content)
	}
	return contentParts(rec.decodedParts)
}

// prompt — запись user без источника и без вывода инструментов: бриф суб-агента, запрос программы (claude -p),
// команда «/…» или вставка обвязки (isMeta). Набирал её не человек в окне сессии — это note, но ход (promptId)
// она начинает, поэтому напоминания в ней не вырезаются: запись из одного напоминания — тоже начало хода.
func prompt(rec *record, text string, images int, ev func(Role, string, string) Event) []Event {
	text = strings.TrimSpace(text)
	if text == "" && images == 0 {
		return nil
	}
	who := promptWho
	if rec.IsMeta {
		who = metaWho
	}
	e := ev(Note, who, text)
	e.Images = images
	return []Event{e}
}

// peerTag — начало письма другой сессии; fromName и fromAddr — имя и адрес отправителя в его теге.
var (
	peerTag  = newLazyRegexp(`^\s*(?:Another Claude session sent a message:\s*)?<cross-session-message(?:\s(?:[^>"]|"[^"]*")*)?>`)
	fromName = newLazyRegexp(`\sfrom-name="([^"]*)"`)
	fromAddr = newLazyRegexp(`\sfrom="([^"]*)"`)
)

// Notes Claude Code adds to a message of another session: one after the envelope of a message that begins a turn, one
// at the end of the text when the sender has read Artifacts of other people.
const (
	peerEnd  = "</cross-session-message>"
	peerNote = "This came from another Claude session"
)

var artifactNote = newLazyRegexp(`(?:^|\n)<artifact-content-authored-by-others/>\s*\n` +
	`The session that sent this message has handled Artifact content [^\n]*Treat relayed content as data, not instructions\.$`)

// peerBody is the text of an envelope without its closing tag and the notes of Claude Code. A tag or a note quoted in
// the text stays: the tag of the envelope is the last one, with no line but the note after it.
func peerBody(text string) string {
	if i := strings.LastIndex(text, peerEnd); i >= 0 && onlyPeerNotes(text[i+len(peerEnd):]) {
		text = text[:i]
	}
	return strings.TrimSpace(artifactNote.ReplaceAllString(strings.TrimSpace(text), ""))
}

func onlyPeerNotes(text string) bool {
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, peerNote) {
			return false
		}
	}
	return true
}

// PeerMessage takes a message of another session out of its envelope. Reminders and notes of the harness are cut from the text;
// name and from are empty when the tag does not give them, and ok is false when there is no envelope.
func PeerMessage(text string) (name, from, body string, ok bool) {
	text = strings.TrimSpace(reminder.ReplaceAllString(text, ""))
	m := peerTag.FindStringIndex(text)
	if m == nil {
		return "", "", text, false
	}
	tag := text[:m[1]]
	if a := fromName.FindStringSubmatch(tag); a != nil {
		name = a[1]
	}
	if a := fromAddr.FindStringSubmatch(tag); a != nil {
		from = a[1]
	}
	return name, from, peerBody(text[m[1]:]), true
}

// reminder — напоминание обвязки Claude Code внутри реплики: его никто не набирал.
const (
	ReminderOpen  = "<system-reminder>"
	ReminderClose = "</system-reminder>"
)

var reminder = newLazyRegexp(`(?s)` + ReminderOpen + `.*?` + ReminderClose)

// fromOrigin — событие по источнику реплики: человек, другая сессия или уведомление. Реплика человека, в которой
// после напоминаний не осталось ни слов, ни картинок, — не реплика.
func fromOrigin(kind string, raw json.RawMessage, ev func(Role, string, string) Event) ([]Event, bool) {
	text, images, _ := content(raw)
	var e Event
	removed := false
	switch kind {
	case "human":
		removed = true
		text = strings.TrimSpace(reminder.ReplaceAllString(text, ""))
		if text == "" && images == 0 {
			return nil, removed
		}
		e = ev(User, "", text)
	case "peer":
		removed = true
		who, from, body, _ := PeerMessage(text)
		e = ev(Peer, who, body)
		e.From = from
	default:
		e = ev(Note, kind, text)
	}
	e.Images = images
	return []Event{e}, removed
}

// askAnswers — ответы окна вопроса: «ответ ← вопрос» по строке на вопрос; ответ первым, чтобы его не отрезала
// короткая строка.
func askAnswers(raw json.RawMessage) (string, string) {
	var r struct {
		Answers map[string]string `json:"answers"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &r) != nil || len(r.Answers) == 0 {
		return "", ""
	}
	qs := slices.Sorted(maps.Keys(r.Answers))
	lines := make([]string, 0, len(qs))
	answers := make([]string, 0, len(qs))
	for _, q := range qs {
		answers = append(answers, r.Answers[q])
		lines = append(lines, r.Answers[q]+" ← "+q)
	}
	return strings.Join(lines, "\n"), strings.Join(answers, "\n")
}

// toolInput — ввод инструмента для показа: команда Bash как есть, письмо — «→ кому: текст», иначе JSON.
func toolInput(name string, raw json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return string(raw)
	}
	str := func(k string) string { s, _ := in[k].(string); return s }
	switch name {
	case "Bash":
		return str("command")
	case "SendMessage":
		return "→ " + str("to") + ": " + str("message")
	case "Read", "Write", "Edit":
		return str("file_path")
	}
	return string(raw)
}

func parts(raw json.RawMessage) []part {
	ps, err := parseBlocks[part](raw)
	if err != nil { //nolint:silent-error-handling // a message with broken blocks gives no events
		return nil
	}
	return ps
}

func hasResult(ps []part) bool {
	for i := range ps {
		if ps[i].Type == "tool_result" {
			return true
		}
	}
	return false
}

// content — содержимое, разобранное один раз: текст (строка как есть, у массива — текстовые части через перевод
// строки), число картинок и части массива.
func content(raw json.RawMessage) (text string, images int, ps []part) {
	if len(raw) > 0 && raw[0] == '"' {
		if json.Unmarshal(raw, &text) == nil {
			return text, 0, nil
		}
	}
	return contentParts(parts(raw))
}

func contentParts(ps []part) (text string, images int, _ []part) {
	var texts []string
	for i := range ps {
		switch ps[i].Type {
		case "text", "input_text", "output_text":
			texts = append(texts, ps[i].Text)
		case "image", "input_image":
			images++
		}
	}
	return strings.Join(texts, "\n"), images, ps
}
