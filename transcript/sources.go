package transcript

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// EventRetention is the age after which the loader may remove transcript events.
const EventRetention = 90 * 24 * time.Hour

// EventRetentionBoundary is the oldest timestamp for which rows removed by the event TTL may be trusted absent.
// The extra day covers the second precision of toDateTime(ts) in the TTL expression.
func EventRetentionBoundary(now time.Time) time.Time {
	return now.UTC().Add(-EventRetention + 24*time.Hour)
}

// UserWordRoles are the roles of the words of the user: what they typed and what they answered in a question window.
var UserWordRoles = []Role{User, Ask}

// KeptForeverKinds and KeptForeverRoles are the transcript kinds (as the loader stores them: claude, sub, codex,
// codex-ext) and the roles whose events the loader keeps past EventRetention: the words of the user in Claude Code
// transcripts. A subagent transcript has no events of these roles (its brief is a note), so listing it keeps nothing
// more; it makes the rule hold for every Claude Code transcript.
var (
	KeptForeverKinds = []string{"claude", "sub"}
	KeptForeverRoles = UserWordRoles
)

// EventKeptForever tells whether the loader keeps an event of this transcript kind and role past EventRetention.
func EventKeptForever(kind string, role Role) bool {
	return slices.Contains(KeptForeverKinds, kind) && slices.Contains(KeptForeverRoles, role)
}

// Source describes a transcript file and, for a subagent, its parent.
type Source struct {
	Path, ID, ParentID, Description string
	// Agent — what the metadata file of a subagent says of it; zero for other transcripts and for a subagent without
	// the file.
	Agent AgentMeta
}

// AgentMeta — a subagent as its metadata file (agent-<id>.meta.json) gives it: the tool call that started it and the
// agent that made the call (empty — the main session).
type AgentMeta struct {
	Type        string `json:"agentType"`
	ToolUseID   string `json:"toolUseId"`
	ParentAgent string `json:"parentAgentId"`
	Fork        bool   `json:"isFork"`
}

// SubAgentID — the full agent id of a subagent transcript, from its name agent-<id>.jsonl; "" for other files.
func SubAgentID(path string) string {
	base := filepath.Base(path)
	if filepath.Base(filepath.Dir(path)) != "subagents" || !strings.HasPrefix(base, "agent-") {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(base, "agent-"), ".jsonl")
}

// IsRollout reports whether a transcript path uses Codex's rollout filename form.
func IsRollout(path string) bool { return strings.HasPrefix(filepath.Base(path), "rollout-") }

var sourceUUIDTail = newLazyRegexp(`([0-9a-f]{8})-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.jsonl$`)

// NewSource describes a transcript path, extracting its session id when present.
func NewSource(path string) Source {
	if m := sourceUUIDTail.FindStringSubmatch(path); m != nil {
		return Source{Path: path, ID: m[1]}
	}
	return Source{Path: path, ID: path}
}

// WorkerSessions returns the glob root used for worker codex sessions.
func WorkerSessions(home string) string {
	return filepath.Join(home, ".local", "state", "worker", "*", "codex", "sessions")
}

// AllSources lists Claude and optionally worker codex transcripts modified since.
func AllSources(home string, since time.Time, project string, codex, includeSubs bool) ([]Source, error) {
	return AllSourcesWindow(home, since, time.Time{}, project, codex, includeSubs)
}

// SourcePatterns — glob-шаблоны файлов, которые перечисляет AllSources: транскрипты Claude Code, при includeSubs —
// суб-агентов, при codex — rollouts бойцов worker. Тому, кто следит за появлением файлов сам.
func SourcePatterns(home string, codex, includeSubs bool) []string {
	projects := filepath.Join(home, ".claude", "projects")
	out := []string{filepath.Join(projects, "*", "*.jsonl")}
	if includeSubs {
		out = append(out, filepath.Join(projects, "*", "*", "subagents", "agent-*.jsonl"))
	}
	if codex {
		out = append(out, filepath.Join(WorkerSessions(home), "*", "*", "*", "rollout-*.jsonl"))
	}
	return out
}

// AllSourcesWindow lists transcripts modified since, excluding sources that began after until.
func AllSourcesWindow(home string, since, until time.Time, project string, codex, includeSubs bool) ([]Source, error) {
	var paths []string
	for _, pattern := range SourcePatterns(home, codex, includeSubs) {
		more, err := filepath.Glob(pattern)
		if err != nil {
			return nil, fmt.Errorf("list transcripts %s: %w", pattern, err)
		}
		paths = append(paths, more...)
	}
	return SelectSources(paths, since, until, project)
}

// SelectSources makes the choice of AllSourcesWindow among the given paths, for a caller that lists the
// transcript names from another place than the folders: a missing file is left out, the others are checked on
// disk the same way.
func SelectSources(paths []string, since, until time.Time, project string) ([]Source, error) {
	var out []Source
	for _, p := range paths {
		codexSource := strings.Contains(p, string(filepath.Separator)+"codex"+string(filepath.Separator)+"sessions"+string(filepath.Separator)) || IsRollout(p)
		pathMatches := projectPathMatches(p, project)
		if !pathMatches && !codexSource {
			continue
		}
		st, e := os.Stat(p)
		if errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil {
			return nil, fmt.Errorf("transcript %s: %w", p, e)
		}
		if st.ModTime().Before(since) {
			continue
		}
		if sourceStartsAfter(p, until) {
			continue
		}
		if !pathMatches {
			matches, err := codexProjectMatches(p, project)
			if err != nil {
				slog.Warn("skip codex source during project filter", "path", p, "error", err)
				continue
			}
			if !matches {
				continue
			}
		}
		src, e := SourceAt(p)
		if e != nil {
			return nil, e
		}
		out = append(out, src)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func sourceStartsAfter(path string, until time.Time) bool {
	if until.IsZero() {
		return false
	}
	started, known, err := sourceStart(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	// Other read errors leave the start unknown, so the source stays in the list.
	return err == nil && known && started.After(until)
}

func projectPathMatches(path, project string) bool {
	return project == "" || strings.Contains(path, project)
}

// codexProjectMatches checks the session's cwd in its first records, falling back to
// the worker job metadata when older or incomplete rollouts have no cwd.
func codexProjectMatches(path, project string) (bool, error) {
	cwd, err := codexCWD(path)
	if err != nil {
		return false, err
	}
	if cwd == "" {
		cwd, err = workerTree(path)
		if err != nil {
			return false, err
		}
	}
	return strings.Contains(cwd, project), nil
}

func codexCWD(path string) (string, error) {
	return codexMetaField(path, "cwd", func(p codexMetaPayload) string { return p.CWD })
}

// codexMetaPayload — the fields of a session_meta payload read from the head of a rollout.
type codexMetaPayload struct {
	CWD     string `json:"cwd"`
	Account string `json:"creator_account_id"`
}

// codexMeta reads a line of a rollout; one that is no session_meta, or no JSON, has none of the fields.
func codexMeta(line []byte) codexMetaPayload {
	var rec struct {
		Type    string           `json:"type"`
		Payload codexMetaPayload `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "session_meta" {
		return codexMetaPayload{}
	}
	return rec.Payload
}

// codexFirstRecords gives the first records of a rollout to visit until it has enough; what names in errors what is looked
// for. A line too long to read ends them with bufio.ErrTooLong.
func codexFirstRecords(path, what string, visit func(line []byte) (more bool)) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open transcript for %s: %w", what, err)
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 4096), 4<<20)
	for lines := 0; lines < 64 && s.Scan(); lines++ {
		if !visit(s.Bytes()) {
			return nil
		}
	}
	if err := s.Err(); err != nil {
		return fmt.Errorf("read transcript %s: %w", what, err)
	}
	return nil
}

// codexMetaField — the first non-empty field of a session_meta among the first records of a rollout; what names
// the field in errors.
func codexMetaField(path, what string, field func(codexMetaPayload) string) (string, error) {
	var value string
	err := codexFirstRecords(path, what, func(line []byte) bool {
		value = field(codexMeta(line))
		return value == ""
	})
	if err != nil && !errors.Is(err, bufio.ErrTooLong) {
		return "", err
	}
	return value, nil
}

// CodexStart reads when a rollout begins and where: the time of its first record, zero when that has none, and the cwd of
// the first session_meta among the first records, which may come after others; "" when none of them has it. A first record
// that cannot be read is an error, with the cwd all the same.
func CodexStart(path string) (at time.Time, cwd string, err error) {
	records := 0
	var broken error
	err = codexFirstRecords(path, "start", func(line []byte) bool {
		if records++; records == 1 {
			var first struct {
				Stamp time.Time `json:"timestamp"`
			}
			if broken = json.Unmarshal(line, &first); broken == nil {
				at = first.Stamp
			}
		}
		cwd = codexMeta(line).CWD
		return cwd == ""
	})
	switch {
	case broken != nil:
		return time.Time{}, cwd, fmt.Errorf("read the first record of %s: %w", path, broken)
	case err != nil && (records == 0 || !errors.Is(err, bufio.ErrTooLong)):
		return time.Time{}, "", err
	}
	return at, cwd, nil
}

// CodexAccount reads the creator_account_id of the first session_meta among the first records of a rollout, as
// Meta.Account gives it for a rollout that has it there; "" when none of them has it.
func CodexAccount(path string) (string, error) {
	return codexMetaField(path, "account", func(p codexMetaPayload) string { return p.Account })
}

// CodexCWD reads the cwd from the first records of a rollout, when present.
func CodexCWD(path string) (string, error) { return codexCWD(path) }

// CodexProjectCWD returns the rollout cwd, falling back to worker task metadata as source selection does.
func CodexProjectCWD(path string) (string, error) {
	cwd, err := codexCWD(path)
	if err != nil || cwd != "" {
		return cwd, err
	}
	return workerTree(path)
}

func workerTree(path string) (string, error) {
	// .../worker/<job>/codex/sessions/.../rollout-*.jsonl
	workerDir := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path)))))
	if filepath.Base(workerDir) != "codex" {
		return "", nil
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(workerDir), "job.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read worker job metadata: %w", err)
	}
	var job struct {
		Dir string `json:"dir"`
	}
	if err := json.Unmarshal(data, &job); err != nil {
		return "", fmt.Errorf("decode worker job metadata: %w", err)
	}
	return job.Dir, nil
}

// rolloutStamp is the start time codex writes into a rollout file name, in local time.
const rolloutStamp = "2006-01-02T15-04-05"

// sourceStart returns a transcript's start time when it can be read cheaply: from a
// rollout name, or the first timestamp among the first lines of the file. Unknown when
// neither tells, so the caller keeps the source.
func sourceStart(path string) (time.Time, bool, error) {
	if at, ok := rolloutStart(path); ok {
		return at, true, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("open transcript start: %w", err)
	}
	defer f.Close()
	return linesStart(f)
}

// SourceStartLines is how many first lines of a transcript may tell its start.
const SourceStartLines = 64

// StartsAfter is the until choice of SelectSources for a transcript read from another place than its file: head
// gives the first SourceStartLines lines.
func StartsAfter(path string, head io.Reader, until time.Time) bool {
	if until.IsZero() {
		return false
	}
	if at, ok := rolloutStart(path); ok {
		return at.After(until)
	}
	started, known, err := linesStart(head)
	return err == nil && known && started.After(until)
}

// LineStart is the time one of the first SourceStartLines lines gives the start of its transcript: its parseable
// "timestamp".
func LineStart(line []byte) (time.Time, bool) {
	var rec struct {
		Timestamp string `json:"timestamp"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Timestamp == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
	return at, err == nil
}

// RolloutStart is the start time a codex rollout file name gives, in local time.
func RolloutStart(path string) (time.Time, bool) { return rolloutStart(path) }

func rolloutStart(path string) (time.Time, bool) {
	stamp, ok := strings.CutPrefix(filepath.Base(path), "rollout-")
	if !ok || len(stamp) < len(rolloutStamp) {
		return time.Time{}, false
	}
	at, err := time.ParseInLocation(rolloutStamp, stamp[:len(rolloutStamp)], time.Local)
	return at, err == nil
}

func linesStart(r io.Reader) (time.Time, bool, error) {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), 1<<20)
	for lines := 0; lines < SourceStartLines && s.Scan(); lines++ {
		if at, ok := LineStart(s.Bytes()); ok {
			return at, true, nil
		}
	}
	if err := s.Err(); err != nil && !errors.Is(err, bufio.ErrTooLong) {
		return time.Time{}, false, fmt.Errorf("read transcript start: %w", err)
	}
	return time.Time{}, false, nil
}

// AllSourcesWalkOrder lists the same sources in filesystem traversal order.
func AllSourcesWalkOrder(home string, since time.Time, project string, codex, includeSubs bool) ([]Source, error) {
	sources, err := AllSources(home, since, project, codex, includeSubs)
	if err != nil {
		return nil, err
	}
	byPath := make(map[string]Source, len(sources))
	for _, src := range sources {
		byPath[src.Path] = src
	}
	roots := []string{filepath.Join(home, ".claude", "projects")}
	if codex {
		roots = append(roots, filepath.Join(home, ".local", "state", "worker"))
	}
	out := make([]Source, 0, len(sources))
	for _, root := range roots {
		if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("stat transcript root %s: %w", root, err)
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || filepath.Ext(path) != ".jsonl" {
				return nil
			}
			if strings.Contains(root, filepath.Join(".local", "state", "worker")) &&
				(!strings.Contains(path, string(filepath.Separator)+"codex"+string(filepath.Separator)+"sessions"+string(filepath.Separator)) || !IsRollout(path)) {
				return nil
			}
			if src, ok := byPath[path]; ok {
				out = append(out, src)
				delete(byPath, path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walk transcripts under %s: %w", root, err)
		}
	}
	return out, nil
}

// SourceAt identifies a regular or subagent transcript by path.
func SourceAt(path string) (Source, error) {
	if filepath.Base(filepath.Dir(path)) == "subagents" {
		return SubSource(path)
	}
	return NewSource(path), nil
}

// SubSources lists subagent transcripts belonging to a parent transcript.
func SubSources(parent string) ([]Source, error) {
	dir := filepath.Join(strings.TrimSuffix(parent, filepath.Ext(parent)), "subagents")
	paths, err := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
	if err != nil {
		return nil, fmt.Errorf("list subagents for %s: %w", parent, err)
	}
	out := make([]Source, 0, len(paths))
	for _, path := range paths {
		src, e := SubSource(path)
		if e != nil {
			return nil, e
		}
		out = append(out, src)
	}
	return out, nil
}

// SubSource describes a subagent transcript and its parent.
func SubSource(path string) (Source, error) {
	base := filepath.Base(path)
	if !strings.HasPrefix(base, "agent-") {
		return Source{}, fmt.Errorf("invalid subagent transcript name %s", path)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(base, "agent-"), ".jsonl")
	parent := filepath.Base(filepath.Dir(filepath.Dir(path)))
	parentID := NewSource(parent + ".jsonl").ID
	if len(id) == 0 {
		return Source{}, fmt.Errorf("invalid subagent transcript name %s", path)
	}
	src := Source{Path: path, ID: id[:min(8, len(id))], ParentID: parentID}
	data, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".meta.json")
	if err == nil {
		var meta struct {
			Description string `json:"description"`
			AgentMeta
		}
		if json.Unmarshal(data, &meta) == nil {
			src.Description, src.Agent = meta.Description, meta.AgentMeta
		}
	} else if !Absent(err) {
		return Source{}, fmt.Errorf("subagent metadata %s: %w", path, err)
	}
	return src, nil
}
