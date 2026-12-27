package waits

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Task describes a background task started by the current session process.
type Task struct {
	ID          string    `json:"id"`
	Tool        string    `json:"tool,omitempty"`
	Description string    `json:"description,omitempty"`
	Agent       bool      `json:"agent,omitempty"`
	OutputPath  string    `json:"output_path,omitempty"`
	Expires     time.Time `json:"expires,omitzero"`
	Closed      bool      `json:"closed,omitempty"`
}

type taskCall struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	TaskID      string    `json:"task_id,omitempty"`
	At          time.Time `json:"at"`
}

// Tasks tracks background tasks across complete transcript lines. Its JSON representation
// can be saved between reads; since is the start of the current process.
type Tasks struct {
	Version int                 `json:"version"`
	Since   time.Time           `json:"since"`
	Calls   map[string]taskCall `json:"calls"`
	Items   map[string]Task     `json:"items"`
	Closed  map[string]bool     `json:"closed"`
	Noticed map[string][]string `json:"noticed,omitempty"` // sums of the notices taken of what may be resumed, the last ones
}

// NewTasks initializes a tracker for a process started at since.
func NewTasks(since time.Time) *Tasks {
	return &Tasks{Version: 1, Since: since, Calls: map[string]taskCall{}, Items: map[string]Task{}, Closed: map[string]bool{}, Noticed: map[string][]string{}}
}

// UnmarshalJSON rejects invalid or incompatible saved state.
func (s *Tasks) UnmarshalJSON(data []byte) error {
	type state Tasks
	var st state
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("decode tasks snapshot: %w", err)
	}
	if st.Version != 1 || st.Calls == nil || st.Items == nil || st.Closed == nil {
		return errors.New("invalid tasks snapshot")
	}
	for id, closed := range st.Closed {
		if id == "" || !closed {
			return errors.New("invalid closed task in snapshot")
		}
	}
	for id, task := range st.Items {
		if id == "" || task.ID != id || task.Closed != st.Closed[id] {
			return errors.New("invalid task in snapshot")
		}
	}
	for id, call := range st.Calls {
		if id == "" || call.Name == "" {
			return errors.New("invalid call in snapshot")
		}
	}
	if st.Noticed == nil {
		st.Noticed = map[string][]string{}
	}
	*s = Tasks(st)
	return nil
}

var taskNotice = regexp.MustCompile(`(?s)<task-notification>(.*?)</task-notification>`)
var taskID = regexp.MustCompile(`<task-id>([^<]+)</task-id>`)
var taskStatus = regexp.MustCompile(`<status>([^<]+)</status>`)
var taskSummary = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
var monitorEvent = regexp.MustCompile(`(?s)<event>.*</event>`) // what a monitored command printed
var monitorStart = regexp.MustCompile(`Monitor started \(task ([A-Za-z0-9_-]+)(?:, expires in (\d+[smh](?: \d+[smh])*))?`)
var taskEndMarker = regexp.MustCompile(`(?m)^\[(?:exited with code -?\d+|killed)[^\]\n]*\]\s*$`)

type taskBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

// FeedLine consumes one complete JSON transcript record, including queue operations.
func (s *Tasks) FeedLine(line []byte) error {
	if s.Version != 1 || s.Calls == nil || s.Items == nil || s.Closed == nil {
		return errors.New("uninitialized tasks tracker")
	}
	line = cutBlobs(line)
	if !bytes.Contains(line, []byte(`"tool_use"`)) && !bytes.Contains(line, []byte(`"tool_result"`)) && !bytes.Contains(line, []byte("task-notification")) {
		return nil
	}
	var rec struct {
		Type      string    `json:"type"`
		Operation string    `json:"operation"`
		Timestamp time.Time `json:"timestamp"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Result     json.RawMessage `json:"toolUseResult"`
		Content    json.RawMessage `json:"content"`
		Attachment json.RawMessage `json:"attachment"`
	}
	if err := json.Unmarshal(line, &rec); err != nil {
		return fmt.Errorf("decode task record: %w", err)
	}
	switch rec.Type {
	case "user":
		s.noticeMessage(rec.Message.Content, false)
	case "attachment":
		var attachment struct {
			CommandMode string          `json:"commandMode"`
			Prompt      json.RawMessage `json:"prompt"`
			Content     json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(rec.Attachment, &attachment); err == nil && attachment.CommandMode == "task-notification" {
			s.noticeMessage(attachment.Prompt, false)
			s.noticeMessage(attachment.Content, false)
		}
	case "queue-operation":
		s.noticeMessage(rec.Content, rec.Operation == "enqueue")
	}
	if rec.Timestamp.Before(s.Since) || (rec.Type != "assistant" && rec.Type != "user") {
		return nil
	}
	var blocks []taskBlock
	if len(rec.Message.Content) == 0 || rec.Message.Content[0] != '[' {
		return nil
	}
	if err := json.Unmarshal(rec.Message.Content, &blocks); err != nil {
		return fmt.Errorf("decode task blocks: %w", err)
	}
	return s.consumeTaskBlocks(rec.Type, rec.Timestamp, rec.Result, blocks)
}

const (
	blobMin  = 4096 // a string value of base64 at least this long is a picture or a file
	blobKept = 64   // more than shortTaskDescription shows
)

// cutBlobs returns the JSON record with every long string value of base64 alone cut to its beginning. The
// pictures are nearly all of a big transcript, and decoding goes over each of them several times. Nothing the
// tracker takes is lost: a notice has "<" in it, an answer of a tool has spaces, a description keeps its beginning.
func cutBlobs(line []byte) []byte {
	if len(line) < blobMin {
		return line
	}
	var out []byte
	copied := 0
	for i := bytes.IndexByte(line, '"'); i >= 0; {
		size := bytes.IndexByte(line[i+1:], '"')
		if size < 0 {
			break
		}
		if size >= blobMin && (i == 0 || line[i-1] != '\\') && onlyBase64(line[i+1:i+1+size]) {
			out = append(out, line[copied:i+1+blobKept]...)
			copied = i + 1 + size
		}
		i += 1 + size
	}
	if copied == 0 {
		return line
	}
	return append(out, line[copied:]...)
}

var base64Digit = func() (digit [256]bool) {
	for _, c := range []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=") {
		digit[c] = true
	}
	return digit
}()

func onlyBase64(text []byte) bool {
	for _, c := range text {
		if !base64Digit[c] {
			return false
		}
	}
	return true
}

func (s *Tasks) consumeTaskBlocks(recordType string, at time.Time, result json.RawMessage, blocks []taskBlock) error {
	for _, b := range blocks {
		if recordType == "assistant" && b.Type == "tool_use" && b.ID != "" {
			call := taskCall{Name: b.Name, At: at}
			switch b.Name {
			case "Bash", "Agent", "Task", "Workflow", "Monitor", "TaskStop", "SendMessage":
				input, err := taskFields(b.Input)
				if err != nil {
					return fmt.Errorf("decode task input: %w", err)
				}
				call.Description = shortTaskDescription(cmp.Or(input.text("description"), input.text("prompt"), input.text("command"), input.text("summary")))
				call.TaskID = input.text("task_id")
			}
			s.Calls[b.ID] = call
		}
		if recordType != "user" || b.Type != "tool_result" {
			continue
		}
		call, ok := s.Calls[b.ToolUseID]
		if !ok {
			continue
		}
		delete(s.Calls, b.ToolUseID)
		if err := s.consumeTaskResult(call, b, result); err != nil {
			return fmt.Errorf("process task result: %w", err)
		}
	}
	return nil
}

func (s *Tasks) consumeTaskResult(call taskCall, b taskBlock, result json.RawMessage) error {
	res, err := taskFields(result)
	if err != nil {
		return fmt.Errorf("decode task result: %w", err)
	}
	description := call.Description
	add := func(id string, agent bool, output string) {
		if id != "" {
			s.Items[id] = Task{ID: id, Tool: call.Name, Description: description, Agent: agent, OutputPath: output}
			if s.Closed[id] {
				s.compact(id)
			}
		}
	}
	add(res.text("backgroundTaskId"), call.Name == "Workflow", res.text("backgroundOutputPath"))
	if res.flag("isAsync") {
		add(res.text("agentId"), true, "")
	}
	if resumed := res.text("resumedAgentId"); resumed != "" {
		// the answer names an agent that had ended when the message came, so a notice before it is of the run before
		delete(s.Closed, resumed)
		old, ok := s.Items[resumed]
		if ok {
			old.Closed = false
			old.Agent = true
			old.Expires = time.Time{}
			old.OutputPath = ""
			s.Items[old.ID] = old
		} else {
			add(resumed, true, "")
		}
	}
	var content string
	if len(b.Content) > 0 && b.Content[0] == '"' {
		if err := json.Unmarshal(b.Content, &content); err != nil {
			return fmt.Errorf("decode task result content: %w", err)
		}
	}
	if call.Name == "Monitor" {
		return s.monitorTask(call, res, content)
	}
	if call.Name == "TaskStop" {
		s.stopTask(call.TaskID, res, content)
	}
	return nil
}

func (s *Tasks) monitorTask(call taskCall, res taskObject, content string) error {
	m := monitorStart.FindStringSubmatch(content)
	if m == nil {
		return nil
	}
	item := Task{ID: m[1], Tool: call.Name, Description: call.Description}
	if ms := res.number("timeoutMs"); ms > 0 && !res.flag("persistent") {
		item.Expires = call.At.Add(time.Duration(ms) * time.Millisecond)
	} else if m[2] != "" {
		ttl, err := time.ParseDuration(strings.ReplaceAll(m[2], " ", ""))
		if err != nil {
			return fmt.Errorf("decode monitor duration: %w", err)
		}
		item.Expires = call.At.Add(ttl)
	}
	s.Items[item.ID] = item
	if s.Closed[item.ID] {
		s.compact(item.ID)
	}
	return nil
}

func (s *Tasks) stopTask(id string, res taskObject, content string) {
	stopped := id != "" && (content == "<tool_use_error>No task found with ID: "+id+"</tool_use_error>" || strings.HasPrefix(content, "<tool_use_error>Task "+id+" is not running (status: "))
	if res.text("task_id") != "" && strings.Contains(res.text("message"), "Successfully") {
		id = res.text("task_id")
		stopped = true
	}
	if stopped {
		s.close(id, true)
	}
}

type taskObject map[string]json.RawMessage

func taskFields(raw json.RawMessage) (taskObject, error) {
	fields := taskObject{}
	if len(raw) == 0 || raw[0] != '{' {
		return fields, nil
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("decode task fields: %w", err)
	}
	return fields, nil
}

func (o taskObject) text(key string) string {
	var value string
	if json.Unmarshal(o[key], &value) == nil {
		return value
	}
	return ""
}

func (o taskObject) number(key string) int64 {
	var value int64
	if json.Unmarshal(o[key], &value) == nil {
		return value
	}
	return 0
}

func (o taskObject) flag(key string) bool {
	var value bool
	return json.Unmarshal(o[key], &value) == nil && value
}

func shortTaskDescription(text string) string {
	count := 0
	for i := range text {
		if count == 60 {
			return text[:i] + "…"
		}
		count++
	}
	return text
}

// noticeMessage takes the notices of a message; fresh ones are put in the queue just now and repeat none.
func (s *Tasks) noticeMessage(raw json.RawMessage, fresh bool) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		s.notices(text, fresh)
		return
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		for _, block := range blocks {
			if block.Type == "text" {
				s.notices(block.Text, fresh)
			}
		}
	}
}

func (s *Tasks) compact(id string) {
	if item, ok := s.Items[id]; ok {
		item.Closed = true
		item.OutputPath = ""
		item.Expires = time.Time{}
		if !item.Agent {
			item.Tool, item.Description = "", ""
		}
		s.Items[id] = item
	}
}

func (s *Tasks) close(id string, closed bool) {
	if closed {
		s.Closed[id] = true
		s.compact(id)
		return
	}
	delete(s.Closed, id)
	if item, ok := s.Items[id]; ok {
		item.Closed = false
		s.Items[id] = item
	}
}

// noticesKept is how many notices of one task are remembered: a repeat comes soon after the notice itself.
const noticesKept = 8

// repeated tells whether the notice of the task was taken before, and remembers it. The transcript has a notice when it
// is queued, when it leaves the queue and when the session reads it: an agent resumed in between runs on. A task that is
// no agent cannot be resumed, so a repeat changes nothing for it.
func (s *Tasks) repeated(id, notice string, fresh bool) bool {
	if item, ok := s.Items[id]; ok && !item.Agent {
		return false
	}
	hash := sha256.Sum256([]byte(notice))
	sum := hex.EncodeToString(hash[:8])
	seen := s.Noticed[id]
	if slices.Contains(seen, sum) {
		return !fresh
	}
	s.Noticed[id] = append(seen[max(0, len(seen)+1-noticesKept):len(seen):len(seen)], sum)
	return false
}

func (s *Tasks) notices(text string, fresh bool) {
	for _, n := range taskNotice.FindAllStringSubmatch(text, -1) {
		chunk := n[1]
		id := taskID.FindStringSubmatch(chunk)
		if id == nil || s.repeated(id[1], chunk, fresh) {
			continue
		}
		summary := taskSummary.FindStringSubmatch(chunk)
		if summary != nil && strings.Contains(summary[1], "is waiting on its own background work") {
			s.close(id[1], false)
			continue
		}
		status := taskStatus.FindStringSubmatch(monitorEvent.ReplaceAllString(chunk, ""))
		if strings.Contains(chunk, "[Monitor expired after") || (status != nil && status[1] != "running") {
			s.close(id[1], true)
		}
	}
}

// Active returns the currently running tasks, sorted by ID. A missing output file is
// treated as finished; an empty output path gives no evidence of completion.
func (s *Tasks) Active(now time.Time) ([]Task, error) {
	var active []Task
	for _, task := range s.Items {
		if task.Closed || (!task.Expires.IsZero() && !now.Before(task.Expires)) {
			continue
		}
		if task.OutputPath != "" {
			done, err := taskOutputEnded(task.OutputPath)
			if err != nil {
				return nil, fmt.Errorf("read task output: %w", err)
			}
			if done {
				continue
			}
		}
		active = append(active, task)
	}
	slices.SortFunc(active, func(a, b Task) int { return strings.Compare(a.ID, b.ID) })
	return active, nil
}

// taskOutputEnded looks for the mark Claude Code leaves in the output file at the end of a task. The mark need not be the
// last line: a killed command may still print something after it. So a running task that has just printed the end of
// another task's output file is taken for finished until it prints more.
func taskOutputEnded(path string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("open task output: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("stat task output: %w", err)
	}
	if _, err = f.Seek(max(st.Size()-1024, 0), io.SeekStart); err != nil {
		return false, fmt.Errorf("seek task output: %w", err)
	}
	tail, err := io.ReadAll(f)
	if err != nil {
		return false, fmt.Errorf("read task output: %w", err)
	}
	return taskEndMarker.Match(tail), nil
}
