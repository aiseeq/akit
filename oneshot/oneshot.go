// Package oneshot — разовый вызов одобренной модели через её CLI: текст на вход, последний ответ и расход на выход.
// opus — `claude -p` без инструментов, настроек и MCP; sol и luna — `codex exec` без пользовательского конфига,
// правил, доков проекта и инструментов, в песочнице только для чтения. Подписки те же, что у агентов.
package oneshot

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/models"
	"github.com/aiseeq/akit/v2/price"
	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/secretmask"
)

// Request — что и какой модели отдать.
type Request struct {
	// Model — имя из списка одобренных (opus, sol, luna); id для CLI берётся оттуда же.
	Model string
	// Effort — усилие рассуждения: high или xhigh; пусто — high. Другое — ошибка: умолчание CLI
	// бывает ниже high, и ни пустое поле, ни незнакомое значение не должны его включать.
	Effort string
	// System — системный промпт; у codex — файлом model_instructions_file вместо встроенных инструкций.
	System string
	// Schema — JSON Schema ответа строкой: у claude --json-schema, у codex --output-schema; пусто — свободный текст.
	Schema string
	// Input — текст запроса, уходит на stdin.
	Input string
	// Dir — папка запуска; пусто — новая пустая временная, без CLAUDE.md и AGENTS.md, после вызова удаляется.
	Dir string
	// Timeout — потолок вызова; 0 — только ctx.
	Timeout time.Duration
	// Env — окружение вместо окружения процесса («ИМЯ=значение»), например запроса хука; nil — окружение процесса.
	// Признаки сессии-родителя из него убираются.
	Env []string
	// CLI — путь к исполняемому файлу claude или codex; пусто — поиск по PATH процесса, не по Env.
	CLI string
	// Stream — куда писать stdout CLI по мере появления; claude при этом пишет события stream-json. nil — никуда.
	// Ошибка записи обрывает вызов, и Ask возвращает её.
	Stream io.Writer
	// Stderr — куда писать stderr CLI по мере появления; причина сбоя из него остаётся и в ошибке. nil — никуда.
	// Ошибка записи — как у Stream. Пишут в них одновременно: общий получатель должен это выдерживать.
	Stderr io.Writer
	// Run запускает готовую команду и ждёт её конца, как cmd.Run: вызывающий может записать процесс у себя до ожидания.
	// Команда — лидер своей группы процессов, с SameGroup — в группе вызывающего; менять её поля нельзя. nil — cmd.Run.
	Run func(cmd *exec.Cmd) error
	// SameGroup оставляет CLI в группе процессов вызывающего: Ctrl-C в терминале доходит и до CLI, даже если вызывающий
	// вышел, не отменив ctx. Отмена ctx и срок останавливают CLI с его потомками, остальных в группе не трогают. false —
	// своя группа, и останавливается она целиком.
	SameGroup bool
	// Approved — файл одобренных моделей; пусто — models.ApprovedPath.
	Approved string
	// CodexHome — абсолютный путь, CODEX_HOME дочернего codex: так вызывающий выбирает учётку; пусто — окружение
	// процесса. С моделью claude — ошибка: у неё нет такой настройки, и вызов ушёл бы не туда, куда просили.
	CodexHome string
}

// Result — ответ модели.
type Result struct {
	Text string
	// ID — id модели из списка одобренных: по нему price.Cost считает цену.
	ID string
	// Usage — токены вызова: Input без кэша, CacheRead — из кэша, CacheWrite — запись в кэш (только у claude).
	Usage price.Usage
}

// Refusal — отказ модели или её CLI, названный в stdout: кредиты, квота, темп, вход, запрос.
type Refusal struct {
	CLI     string // claude или codex
	Message string // полный текст отказа, секреты в нём не скрыты: в журнал пишут Error()
	Err     error  // ошибка выхода CLI; nil — код 0
	why     string // причина для Error, уже сокращённая
}

func (e *Refusal) Error() string {
	why := e.why
	if why == "" {
		why = short(e.Message)
	}
	if e.Err != nil {
		return cliError(e.CLI, e.Err, why).Error()
	}
	return "oneshot: " + e.CLI + " failed: " + why
}

func (e *Refusal) Unwrap() error { return e.Err }

// Ask отдаёт запрос модели и ждёт её последний ответ. Отказ, названный в stdout, — *Refusal, с расходом в Result.
// Ошибка CLI при ненулевом коде несёт текст отказа, если он есть, иначе хвост stderr; у codex при одних событиях
// error — и то и другое, и это не *Refusal: ход оборвался, а не получил отказ. Отмена ctx
// и срок убивают CLI вместе с потомками; о группе процессов — Request.SameGroup.
func Ask(ctx context.Context, req Request) (Result, error) {
	path := req.Approved
	if path == "" {
		var err error
		if path, err = models.ApprovedPath(); err != nil {
			return Result{}, fmt.Errorf("oneshot: %w", err)
		}
	}
	approved, err := models.ReadApproved(path)
	if err != nil {
		return Result{}, fmt.Errorf("oneshot: %w", err)
	}
	model, found, err := models.FindApprovedByName(path, approved, req.Model)
	if err != nil {
		return Result{}, fmt.Errorf("oneshot: %w", err)
	}
	if !found {
		return Result{}, fmt.Errorf("oneshot: model %q is not in %s", req.Model, path)
	}
	id := model.ID
	if req.Effort, err = Effort(req.Effort); err != nil {
		return Result{}, err
	}
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	ctx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	if req.Stream != nil {
		req.Stream = &stream{name: "Stream", to: req.Stream, abort: abort}
	}
	if req.Stderr != nil {
		req.Stderr = &stream{name: "Stderr", to: req.Stderr, abort: abort}
	}
	tmp, err := os.MkdirTemp("", "oneshot-") // файлы вызова (инструкции, схема) и папка запуска по умолчанию
	if err != nil {
		return Result{}, fmt.Errorf("oneshot: %w", err)
	}
	defer os.RemoveAll(tmp)
	if req.Dir == "" {
		req.Dir = tmp
	}
	res := Result{ID: id}
	if req.Model == "opus" {
		if req.CodexHome != "" {
			return Result{}, fmt.Errorf("oneshot: CodexHome is set for model %q, which does not run on codex", req.Model)
		}
		res.Text, res.Usage, err = askClaude(ctx, req, id)
	} else {
		res.Text, res.Usage, err = askCodex(ctx, req, id, tmp)
	}
	return res, err
}

// Effort приводит усилие к виду для CLI: пусто — high, регистр и пробелы по краям не важны. Допустимы high и xhigh.
// Ниже high и выше xhigh — ошибка, незнакомое значение — тоже: CLI мог бы заменить его своим умолчанием.
func Effort(e string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(e))
	if v == "" {
		return "high", nil
	}
	return v, CheckEffort(v)
}

// CheckEffort принимает только точные high и xhigh: для значений, которые человек записал в настройку.
func CheckEffort(e string) error {
	switch e {
	case "high", "xhigh":
		return nil
	case "none", "minimal", "low", "medium":
		return fmt.Errorf("oneshot: effort %q is below high, allowed high, xhigh", e)
	default:
		return fmt.Errorf("oneshot: effort %q is not allowed, allowed high, xhigh", e)
	}
}

func askClaude(ctx context.Context, req Request, id string) (string, price.Usage, error) {
	args := []string{"-p", "--model", id, "--tools", "", "--setting-sources", "", "--strict-mcp-config",
		"--no-session-persistence", "--disable-slash-commands"}
	if req.Stream != nil {
		args = append(args, "--output-format", "stream-json", "--verbose")
	} else {
		args = append(args, "--output-format", "json")
	}
	if req.System != "" {
		args = append(args, "--system-prompt", req.System)
	}
	if req.Effort != "" {
		args = append(args, "--effort", req.Effort)
	}
	if req.Schema != "" {
		args = append(args, "--json-schema", req.Schema)
	}
	got, err := run(ctx, req, "claude", args)
	var r claudeOutput
	var parseErr error
	if req.Stream != nil {
		r, parseErr = mergeResults(got.stdout)
	} else {
		parseErr = json.Unmarshal(got.stdout, &r)
	}
	u := price.NewUsage(r.Usage.Input, r.Usage.Output, r.Usage.CacheRead, r.Usage.CacheWrite, 0, 0, false, "")
	if err != nil {
		// Отказ («исчерпан бюджет») claude пишет в JSON на stdout с кодом 1, stderr при этом пуст.
		if why := r.reason(); r.IsError && why != "" && ctx.Err() == nil {
			return "", u, &Refusal{CLI: "claude", Message: why, Err: err}
		}
		// Без is_error тот же текст может быть и готовым ответом, а ошибку пишут в журнал: он идёт в неё, только когда CLI
		// сам вышел с ненулевым кодом, а не при сроке, отмене или сбое вызывающего.
		var why string
		if got.failed && parseErr == nil {
			why = short(r.reason())
		}
		return "", u, cliError("claude", err, reasons(short(got.stderr), why, plainOutput(got.stdout)))
	}
	if parseErr != nil {
		return "", price.Usage{}, fmt.Errorf("oneshot: claude output is not JSON: %w", parseErr)
	}
	if r.IsError {
		return "", u, &Refusal{CLI: "claude", Message: r.reason()}
	}
	if len(r.StructuredOutput) > 0 && string(r.StructuredOutput) != "null" {
		return string(r.StructuredOutput), u, nil
	}
	return r.Result, u, nil
}

// mergeResults — итог потока stream-json. Строка result — тот же объект, что пишет `--output-format json`. Их бывает
// несколько: вызов, который ушёл ждать фоновую работу, пишет result на каждом отрезке, со своим текстом и расходом.
// Тексты и расход складываются, остальное — из последней строки.
func mergeResults(out []byte) (claudeOutput, error) {
	var all claudeOutput
	var texts []string
	found := false
	for line := range bytes.Lines(out) {
		var e struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &e) != nil || e.Type != "result" {
			continue
		}
		var r claudeOutput
		if err := json.Unmarshal(line, &r); err != nil {
			return all, fmt.Errorf("result event: %w", err)
		}
		found = true
		if strings.TrimSpace(r.Result) != "" {
			texts = append(texts, r.Result)
		}
		r.Usage.Input += all.Usage.Input
		r.Usage.Output += all.Usage.Output
		r.Usage.CacheRead += all.Usage.CacheRead
		r.Usage.CacheWrite += all.Usage.CacheWrite
		all = r
	}
	if !found {
		return all, errors.New("no result event in the stream")
	}
	if !all.IsError { // причина отказа — только текст последней строки
		all.Result = strings.Join(texts, "\n\n")
	}
	return all, nil
}

// claudeOutput — ответ `claude -p --output-format json`, нужные поля.
type claudeOutput struct {
	Result string `json:"result"`
	// Errors — причины отказа; result при этом бывает пуст. Форма поля не описана, видели список строк: сырой JSON,
	// чтобы другая форма не отняла готовый ответ.
	Errors json.RawMessage `json:"errors"`
	// StructuredOutput — ответ по --json-schema.
	StructuredOutput json.RawMessage `json:"structured_output"`
	IsError          bool            `json:"is_error"`
	Usage            struct {
		Input      int64 `json:"input_tokens"`
		CacheWrite int64 `json:"cache_creation_input_tokens"`
		CacheRead  int64 `json:"cache_read_input_tokens"`
		Output     int64 `json:"output_tokens"`
	} `json:"usage"`
}

// reason — текст отказа: result и errors, без пустых; errors другой формы — как есть.
func (r claudeOutput) reason() string {
	all := []string{r.Result}
	var list []string
	if err := json.Unmarshal(r.Errors, &list); err == nil {
		all = append(all, list...)
	} else if len(r.Errors) > 0 {
		all = append(all, string(r.Errors))
	}
	return strings.Join(slices.DeleteFunc(all, func(s string) bool { return s == "" }), "; ")
}

// codexOff — возможности codex, которые разовому ответу не нужны: без них ответ без вызова инструментов, а вход
// меньше вдвое (замер на gpt-6-luna: 12,8K входа с инструментами и инструкциями во входе, 6,0K без).
var codexOff = []string{"apps", "browser_use", "browser_use_external", "computer_use", "image_generation",
	"multi_agent", "plugins", "skill_search", "shell_tool", "unified_exec", "view_image", "goals", "sleep_tool",
	"collaboration_modes", "tool_suggest", "in_app_browser", "mentions_v2", "hooks", "steer"}

func askCodex(ctx context.Context, req Request, id, tmp string) (string, price.Usage, error) {
	args := []string{"exec", "--json", "--skip-git-repo-check", "--ephemeral", "--ignore-user-config",
		"--ignore-rules", "--sandbox", "read-only", "-m", id, "-c", `web_search="disabled"`,
		"-c", "project_doc_max_bytes=0"}
	for _, f := range codexOff {
		args = append(args, "--disable", f)
	}
	if req.Effort != "" {
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", req.Effort))
	}
	if req.System != "" {
		p := filepath.Join(tmp, "instructions.md")
		if err := os.WriteFile(p, []byte(req.System), 0o600); err != nil {
			return "", price.Usage{}, fmt.Errorf("oneshot: %w", err)
		}
		args = append(args, "-c", fmt.Sprintf("model_instructions_file=%q", p))
	}
	if req.Schema != "" {
		p := filepath.Join(tmp, "schema.json")
		if err := os.WriteFile(p, []byte(req.Schema), 0o600); err != nil {
			return "", price.Usage{}, fmt.Errorf("oneshot: %w", err)
		}
		args = append(args, "--output-schema", p)
	}
	got, err := run(ctx, req, "codex", append(args, "-"))
	events, parseErr := parseCodex(got.stdout)
	if err != nil {
		why := reasons(events.exitReason(got.stderr, parseErr), plainOutput(got.stdout))
		// Отказ codex всегда закрывает событием turn.failed. Без него процесс оборвался сам, а события error —
		// переподключения перед этим.
		if refusal := events.refusal(); len(events.failed) > 0 && refusal != "" && ctx.Err() == nil {
			return "", events.usage, &Refusal{CLI: "codex", Message: refusal, Err: err, why: why}
		}
		return "", events.usage, cliError("codex", err, why)
	}
	return events.answer(parseErr)
}

// codexEvents — что вынесено из событий codex одного вызова.
type codexEvents struct {
	msg    string // последнее сообщение агента
	usage  price.Usage
	failed []string // turn.failed — ход не удался; удачный ход после него отказ снимает
	errs   []string // error — и переподключения, после которых ответ бывает; удачный ход снимает и их
}

// reasons — тексты отказа из событий: сначала error, в конце turn.failed, потому что short оставляет хвост. Отказ
// codex пишет обоими событиями с одним текстом: повтор подряд убирается.
func (e codexEvents) reasons() []string {
	all := slices.DeleteFunc(slices.Concat(e.errs, e.failed), func(s string) bool { return s == "" })
	return slices.Compact(all)
}

// refusal — полный текст отказа: turn.failed, а без него события error.
func (e codexEvents) refusal() string {
	if n := len(e.failed); n > 0 && e.failed[n-1] != "" {
		return e.failed[n-1]
	}
	return strings.Join(e.reasons(), "; ")
}

// exitReason — причина ненулевого кода. Отказ («кончились кредиты») codex пишет событием в stdout, stderr при этом
// пуст. Текст turn.failed называет причину сам; одни события error могут быть переподключениями, и тогда причина
// в stderr, поэтому он остаётся. Части сокращаются порознь: длинный stderr не вытесняет текст событий.
func (e codexEvents) exitReason(stderr string, parseErr error) string {
	var why []string
	if events := strings.Join(e.reasons(), "; "); events != "" {
		why = append(why, short(events))
	}
	if strings.Join(e.failed, "") == "" && stderr != "" {
		why = append(why, short(stderr))
	}
	if parseErr != nil {
		why = append(why, parseErr.Error())
	}
	return strings.Join(why, "; ")
}

// parseCodex сводит события вызова.
func parseCodex(out []byte) (codexEvents, error) {
	var ev codexEvents
	for e, err := range CodexEvents(bytes.NewReader(out)) {
		if err != nil {
			return ev, err
		}
		switch e.Type {
		case "item.completed":
			if IsCodexAnswer(e) {
				ev.msg = e.Item.Text
			}
		case "turn.completed":
			u := e.Usage.Price()
			ev.usage.Input += u.Input
			ev.usage.CacheRead += u.CacheRead
			ev.usage.Output += u.Output
			ev.failed, ev.errs = nil, nil
		case "turn.failed":
			ev.failed = append(ev.failed, e.Error.Message)
		case "error":
			ev.errs = append(ev.errs, e.Message)
		}
	}
	return ev, nil
}

// answer — ответ вызова с кодом 0: последнее сообщение агента и расход, или отказ из событий.
func (e codexEvents) answer(parseErr error) (string, price.Usage, error) {
	if len(e.failed) > 0 || e.msg == "" && len(e.errs) > 0 {
		return "", e.usage, &Refusal{CLI: "codex", Message: e.refusal(), why: e.exitReason("", parseErr)}
	}
	if parseErr != nil {
		return "", e.usage, parseErr
	}
	if e.msg == "" {
		return "", e.usage, errors.New("oneshot: codex gave no agent message")
	}
	return e.msg, e.usage, nil
}

// CleanEnv is source without the marks of a parent Claude Code session: a nested claude would take its session name and
// CLAUDE_PID for its own.
func CleanEnv(source []string) []string {
	out := make([]string, 0, len(source)+1)
	for _, kv := range source {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "CLAUDE_CODE_SESSION_NAME", "CLAUDE_PID", "CLAUDE_CODE_SESSION_ID", "CLAUDECODE":
			continue
		}
		out = append(out, kv)
	}
	return out
}

// output — что оставил CLI.
type output struct {
	stdout []byte
	stderr string
	failed bool // ошибка вызова — ненулевой код самого CLI, а не срок, сигнал, сбой записи или процесс, который запустил Run
}

// run запускает CLI запроса и отдаёт stdout и stderr и при сбое: причина бывает в любом из них.
func run(ctx context.Context, req Request, name string, args []string) (output, error) {
	cmd := exec.CommandContext(ctx, cmp.Or(req.CLI, name), args...)
	cmd.Args[0] = name
	cmd.Dir = req.Dir
	source := req.Env
	if source == nil {
		source = os.Environ()
	}
	cmd.Env = CleanEnv(source)
	if req.CodexHome != "" {
		cmd.Env = append(cmd.Env, "CODEX_HOME="+req.CodexHome) // при повторе имени верх берёт последнее
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: !req.SameGroup}
	if err := proc.CancelByStop(cmd, 0, syscall.SIGKILL); err != nil {
		return output{}, fmt.Errorf("prepare the stop: %w", err)
	}
	// Потомок вне группы мог бы держать stdout: без WaitDelay вызов ждал бы его.
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = strings.NewReader(req.Input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if req.Stream != nil {
		cmd.Stdout = io.MultiWriter(&stdout, req.Stream)
	}
	if req.Stderr != nil {
		cmd.Stderr = io.MultiWriter(&stderr, req.Stderr)
	}
	var err error
	if req.Run != nil {
		err = req.Run(cmd)
	} else {
		err = cmd.Run()
	}
	if err != nil && ctx.Err() != nil {
		err = ctx.Err() // срыв по сроку важнее кода, с которым убитый CLI вышел
		if broken := (*streamError)(nil); errors.As(context.Cause(ctx), &broken) {
			err = broken
		}
	}
	exit, ok := errors.AsType[*exec.ExitError](err)
	failed := ok && exit.ProcessState == cmd.ProcessState && exit.ExitCode() > 0
	return output{stdout.Bytes(), strings.TrimSpace(stderr.String()), failed}, err
}

// stream пишет в Request.Stream или Request.Stderr и обрывает вызов на ошибке записи: сам CLI о ней не узнает, пока не напишет ещё.
type stream struct {
	name  string
	to    io.Writer
	abort context.CancelCauseFunc
}

func (s *stream) Write(p []byte) (int, error) {
	n, err := s.to.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		err = &streamError{s.name, err}
		s.abort(err)
	}
	return n, err
}

type streamError struct {
	name string
	err  error
}

func (e *streamError) Error() string { return "write to " + e.name + ": " + e.err.Error() }
func (e *streamError) Unwrap() error { return e.err }

// cliError — сбой запуска CLI с его причиной, уже сокращённой вызывающим.
func cliError(name string, err error, why string) error {
	return fmt.Errorf("oneshot: %s: %w: %s", name, err, why)
}

// reasons — непустые части причины одной строкой.
func reasons(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "; ")
}

// plainOutput — строки stdout не в JSON: ими CLI называет сбой, до событий которого не дошёл. Причина стоит первой, поэтому
// длинный текст сокращается с конца.
func plainOutput(out []byte) string {
	var plain []string
	for line := range strings.Lines(string(out)) {
		if line = strings.TrimSpace(line); line != "" && !json.Valid([]byte(line)) {
			plain = append(plain, line)
		}
	}
	text, _ := secretmask.Mask(strings.Join(plain, "\n"))
	if r := []rune(text); len(r) > shortRunes {
		return string(r[:shortRunes]) + "…"
	}
	return text
}

const shortRunes = 300

// short — хвост сообщения CLI не длиннее shortRunes рун, без секретов: ошибку вызывающий пишет в журнал. Маска идёт до среза:
// остаток ключа, разрезанного срезом, она бы не узнала.
func short(s string) string {
	s, _ = secretmask.Mask(s)
	r := []rune(s)
	if len(r) <= shortRunes {
		return s
	}
	return "…" + string(r[len(r)-shortRunes:])
}
