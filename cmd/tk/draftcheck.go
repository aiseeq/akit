package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/taskstate"
)

// The draft check asks an outside command whether a ticket is worth doing as written, before the ticket is created,
// started or transferred. The command answers for tens of seconds, so the task folder is never locked meanwhile: what
// was checked is recorded with a hash of the statement, and the locked write compares the hash again.

// draftActor signs the check's notes in the journal.
const draftActor = "tk"

// The answers of the check command.
const (
	verdictPublish     = "publish"
	verdictFix         = "fix"
	verdictQuestion    = "question"
	verdictFixQuestion = "fix+question"
)

// The marks a check leaves in the journal; each is followed by the hash of the statement in brackets.
const (
	markPublish   = "проверка: публиковать"
	markQuestion  = "проверка: вопрос"
	markFix       = "проверка: исправить"
	markUnchecked = "не проверена"
	markDespite   = "решено вопреки"
)

// uncheckedTries is how many failed checks of one statement let a start through without another call.
const uncheckedTries = 2

// previousDraftAge is how long a returned draft counts as the previous version of a tk new of the same name: a later
// one may be another task.
const previousDraftAge = 24 * time.Hour

const defaultDraftTimeout = 5 * time.Minute

var draftMarkRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} note — ` + draftActor + `: (` +
	strings.Join([]string{markPublish, markQuestion, markFix, markUnchecked, markDespite}, "|") + `) \[([0-9a-f]+)\]`)

// questionAnswerRE is a note that answers the questions asked before it.
var questionAnswerRE = regexp.MustCompile(`(?i)^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} note — \S+: ответ(?:$|[^\p{L}])`)

var startedRecordRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} в работе — `)

var reviewRecordRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} на проверке — `)

// questionLine and fixLine begin the lines of remarks; questions are found in the journal by the first.
const (
	questionLine = "вопрос "
	fixLine      = "исправить: "
)

var errDraftChanged = errors.New("постановка изменилась, повтори")

type draftJudge struct {
	command, roots []string
	since          time.Time
	timeout        time.Duration
}

func draftConfigPath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("find the config directory: %w", err)
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "akit", "draft-check.json"), nil
}

// loadDraftJudge reads the settings of the check; nil without an error means that this machine has none.
func loadDraftJudge() (*draftJudge, error) {
	path, err := draftConfigPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read draft check settings: %w", err)
	}
	var raw struct {
		Command []string  `json:"command"`
		Roots   []string  `json:"roots"`
		Since   time.Time `json:"since"`
		Timeout string    `json:"timeout"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	judge := &draftJudge{command: raw.Command, roots: raw.Roots, since: raw.Since, timeout: defaultDraftTimeout}
	if raw.Timeout != "" {
		if judge.timeout, err = time.ParseDuration(raw.Timeout); err != nil {
			return nil, fmt.Errorf("%s: timeout: %w", path, err)
		}
	}
	if len(raw.Command) == 0 || raw.Command[0] == "" || len(raw.Roots) == 0 || raw.Since.IsZero() || judge.timeout <= 0 {
		return nil, fmt.Errorf("%s: needs command, roots, since and a positive timeout", path)
	}
	for _, values := range [][]string{judge.command, judge.roots} {
		for i := range values {
			if values[i], err = expandHome(values[i]); err != nil {
				return nil, err
			}
		}
	}
	return judge, nil
}

func expandHome(path string) (string, error) {
	rest, ok := strings.CutPrefix(path, "~/")
	if !ok {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("determine home directory: %w", err)
	}
	return filepath.Join(home, rest), nil
}

// draftJudgeFor is the check that covers tickets of dir, nil when none does. Broken settings do not stop the work:
// their roots are unknown, so nothing is checked and nothing is marked.
func draftJudgeFor(dir string, errout io.Writer) *draftJudge {
	judge, err := loadDraftJudge()
	if err != nil {
		fmt.Fprintf(errout, "tk: черновик не проверяется, настройка проверки испорчена: %v\n", err)
		return nil
	}
	if judge == nil || !judge.covers(dir) {
		return nil
	}
	return judge
}

func (j *draftJudge) covers(dir string) bool {
	resolved := realFolder(dir)
	return slices.ContainsFunc(j.roots, func(root string) bool {
		rel, err := filepath.Rel(realFolder(root), resolved)
		return err == nil && filepath.IsLocal(rel)
	})
}

// realFolder is the path without links; the part that does not exist yet, as docs/tasks before the first ticket, stays.
func realFolder(dir string) string {
	resolved, err := normalizedRoot(dir)
	if err == nil {
		return resolved
	}
	parent := filepath.Dir(dir)
	if parent == dir {
		return dir
	}
	return filepath.Join(realFolder(parent), filepath.Base(dir))
}

// draftProject names the project by the folder its tickets are really in: docs/tasks can lead to a shared store.
// Tickets kept in the repository itself take its name, the same from every worktree.
func draftProject(folder, main string) string {
	if filepath.Base(folder) != "tasks" || filepath.Base(filepath.Dir(folder)) != "docs" {
		return filepath.Base(folder)
	}
	if main != "" {
		return filepath.Base(main)
	}
	return filepath.Base(filepath.Dir(filepath.Dir(folder)))
}

// draft is what the check judges: the statement of a ticket without its header and journal.
type draft struct {
	project, slug, title string
	why, sections        string
	hash                 string
	empty                bool
	folder               string
	taskDir              string
}

func newDraft(dir, main, slug, body string) draft {
	folder := realFolder(dir)
	d := draft{project: draftProject(folder, main), slug: slug, title: title(body), why: headerValue(body, "Причина: "),
		hash: draftHash(body), empty: emptyStatement(body), folder: folder, taskDir: dir}
	var parts []string
	for _, section := range draftSections(body) {
		parts = append(parts, section.heading+"\n"+strings.Join(section.lines, "\n")+"\n")
	}
	d.sections = strings.Join(parts, "\n")
	return d
}

func (d draft) text() string {
	if d.why == "" {
		return d.sections
	}
	return "Причина: " + d.why + "\n\n" + d.sections
}

// draftSections are the filled sections but the journal, in one spelling: blank lines and old names of sections, which
// tk set rewrites on its own, make no other statement.
func draftSections(body string) []ticketSection {
	var sections []ticketSection
	for _, section := range parseTicketBody(body).sections {
		name := normalizeSectionName(section.heading)
		lines := trimBlankEdges(section.lines)
		if name == "## Журнал" || len(lines) == 0 {
			continue
		}
		sections = append(sections, ticketSection{heading: name, lines: lines})
	}
	return sections
}

// draftHash tells one statement from another. The plan is left out: the executor adds to it during the work.
func draftHash(body string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n", title(body))
	for _, section := range draftSections(body) {
		if section.heading != "## План" {
			fmt.Fprintf(h, "%s\n%s\n", section.heading, strings.Join(section.lines, "\n"))
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:6])
}

func emptyStatement(body string) bool {
	return !slices.ContainsFunc(draftSections(body), func(section ticketSection) bool {
		return section.heading == "## Что сделать"
	})
}

type draftRemark struct {
	Kind           string   `json:"kind"`
	Reason         string   `json:"reason"`
	Place          string   `json:"place"`
	Text           string   `json:"text"`
	Source         string   `json:"source"`
	Replacement    string   `json:"replacement"`
	Options        []string `json:"options"`
	Recommendation string   `json:"recommendation"`
	To             string   `json:"to"`
	Blocks         string   `json:"blocks"`
}

func (r *draftRemark) question() bool { return r.Kind == "question" }

// line is the remark as one line of the journal and of stderr.
func (r *draftRemark) line() string {
	parts := []string{r.Text}
	add := func(name, value string) {
		if value = oneLine(value); value != "" {
			parts = append(parts, name+": "+value)
		}
	}
	if r.question() {
		add("варианты", strings.Join(r.Options, " | "))
		add("рекомендация", r.Recommendation)
		head := questionLine + askWhom(r.To)
		if blocks := oneLine(r.Blocks); blocks != "" {
			head += ", ждёт ответа: " + blocks
		}
		return oneLine(head + ": " + strings.Join(parts, "; "))
	}
	add("место", r.Place)
	add("причина", r.Reason)
	add("источник", r.Source)
	add("замена", r.Replacement)
	return oneLine(fixLine + strings.Join(parts, "; "))
}

// askWhom is where the author takes a question: the master of the project sees a question to the user first.
func askWhom(to string) string {
	switch to {
	case "user":
		return "мастеру проекта (решит сам или спросит пользователя)"
	case "mgmt":
		return "мастеру проекта (спросит руководство)"
	case "admin":
		return "админу"
	default:
		return "мастеру проекта"
	}
}

func oneLine(value string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if notInLine(r) {
			return ' '
		}
		return r
	}, value)), " ")
}

type draftAnswer struct {
	Verdict string        `json:"verdict"`
	Summary string        `json:"summary"`
	Remarks []draftRemark `json:"remarks"`
	Model   string        `json:"model"`

	failure     string // why there is no answer
	interrupted bool
	seconds     float64
}

func (a draftAnswer) returned() bool {
	return a.Verdict == verdictFix || a.Verdict == verdictFixQuestion
}

func (a draftAnswer) lines(question bool) []string {
	var lines []string
	for i := range a.Remarks {
		if remark := &a.Remarks[i]; remark.question() == question {
			lines = append(lines, remark.line())
		}
	}
	return lines
}

// note is the answer for the journal.
func (a draftAnswer) note(hash string) string {
	if a.failure != "" {
		return markUnchecked + " [" + hash + "]: " + a.failure
	}
	mark := map[string]string{verdictPublish: markPublish, verdictQuestion: markQuestion, verdictFix: markFix, verdictFixQuestion: markFix}[a.Verdict]
	head := mark + " [" + hash + "]"
	if summary := oneLine(a.Summary); summary != "" {
		head += " — " + summary
	}
	return strings.Join(slices.Concat([]string{head}, a.lines(false), a.lines(true)), "\n")
}

type previousDraft struct {
	Draft   string        `json:"draft"`
	Remarks []draftRemark `json:"remarks"`
}

// ask runs the check command. It always gives an answer: a failure, a timeout or an interrupted call is one with the
// reason why the draft stays unchecked.
func (j *draftJudge) ask(ctx context.Context, d draft, previous *previousDraft) draftAnswer {
	request, err := json.Marshal(struct {
		Project  string         `json:"project"`
		Slug     string         `json:"slug"`
		Title    string         `json:"title"`
		Text     string         `json:"text"`
		Previous *previousDraft `json:"previous,omitempty"`
	}{d.project, d.slug, d.title, d.text(), previous})
	if err != nil {
		return draftAnswer{failure: oneLine(err.Error())}
	}
	limited, cancel := context.WithTimeout(ctx, j.timeout)
	defer cancel()
	started := time.Now()
	cmd, stdout, _, err := runContextCommand(limited, j.command[0], j.command[1:], request)
	if cmd.Process != nil {
		// What the command left behind in its group goes too; an empty group is no failure.
		_, _ = proc.StopChildGroup(cmd, 0, syscall.SIGKILL) //nolint:ignored-error // The answer is in: a leftover process does not change it.
	}
	answer := draftAnswer{}
	switch {
	case err == nil:
		answer, err = parseDraftAnswer(stdout)
		if err != nil {
			answer = draftAnswer{failure: "непонятный ответ проверяющего: " + oneLine(err.Error())}
		}
	case ctx.Err() != nil:
		answer = draftAnswer{failure: "прервано", interrupted: true}
	case errors.Is(limited.Err(), context.DeadlineExceeded):
		answer.failure = fmt.Sprintf("нет ответа за %s", j.timeout)
	default:
		answer.failure = "сбой проверяющего: " + oneLine(err.Error())
	}
	answer.seconds = time.Since(started).Seconds()
	return answer
}

func parseDraftAnswer(data []byte) (draftAnswer, error) {
	var answer draftAnswer
	if err := json.Unmarshal(data, &answer); err != nil {
		return answer, fmt.Errorf("invalid JSON: %w", err)
	}
	// A returned draft without a remark leaves nothing to fix, a question without a text nothing to ask.
	fixes, questions := len(answer.lines(false)) > 0, len(answer.lines(true)) > 0
	switch answer.Verdict {
	case verdictPublish:
	case verdictFix:
		if !fixes {
			return answer, errors.New("fix without a remark")
		}
	case verdictQuestion:
		if !questions {
			return answer, errors.New("question without a question")
		}
	case verdictFixQuestion:
		if !fixes || !questions {
			return answer, errors.New("fix+question without both remarks")
		}
	default:
		return answer, fmt.Errorf("unknown verdict %q", answer.Verdict)
	}
	return answer, nil
}

// draftMark is a record of a check in the journal.
type draftMark struct{ kind, hash, record string }

func draftMarks(body string) []draftMark {
	if !strings.Contains(body, " note — "+draftActor+": ") {
		return nil
	}
	var marks []draftMark
	for _, record := range journalLines(body) {
		if m := draftMarkRE.FindStringSubmatch(record); m != nil {
			marks = append(marks, draftMark{kind: m[1], hash: m[2], record: record})
		}
	}
	return marks
}

func (m draftMark) passed() bool {
	return m.kind == markPublish || m.kind == markQuestion || m.kind == markDespite
}

// remarks are the lines of the record that begin with prefix; "" takes all but the first line.
func (m draftMark) remarks(prefix string) []string {
	var lines []string
	for i, line := range strings.Split(m.record, "\n") {
		if line = strings.TrimSpace(line); i > 0 && strings.HasPrefix(line, prefix) {
			lines = append(lines, line)
		}
	}
	return lines
}

// lastMark is the latest mark of a statement and the number of its failed checks.
func lastMark(body, hash string) (last draftMark, failures int) {
	for _, mark := range draftMarks(body) {
		if mark.hash != hash {
			continue
		}
		last = mark
		if mark.kind == markUnchecked {
			failures++
		}
	}
	return last, failures
}

// openQuestions are the questions of the latest verdict that no note has answered since.
func openQuestions(body string) []string {
	if !strings.Contains(body, " note — "+draftActor+": ") {
		return nil
	}
	var open []string
	for _, record := range journalLines(body) {
		if questionAnswerRE.MatchString(journalRecordHeader(record)) {
			open = nil
			continue
		}
		if m := draftMarkRE.FindStringSubmatch(record); m != nil {
			if mark := (draftMark{kind: m[1], record: record}); mark.passed() {
				open = mark.remarks(questionLine)
			}
		}
	}
	return open
}

func printOpenQuestions(slug, body string, errout io.Writer) {
	printQuestions(slug, openQuestions(body), errout)
}

func printQuestions(slug string, questions []string, errout io.Writer) {
	if len(questions) == 0 {
		return
	}
	fmt.Fprintln(errout, "tk: вопросы по постановке — эти пункты не делай до ответа, остальное в работу:")
	printLines(errout, questions)
	fmt.Fprintf(errout, "tk: ответ запиши: tk note %s \"ответ: …\"\n", slug)
}

func printLines(w io.Writer, lines []string) {
	for _, line := range lines {
		fmt.Fprintln(w, "  "+line)
	}
}

func refuseChangedDraft(t task, o options, errout io.Writer) int {
	if o.draftHash == "" || draftHash(t.body) == o.draftHash {
		return 0
	}
	fmt.Fprintf(errout, "tk: %s: %v\n", t.slug, errDraftChanged)
	return exitNone
}

// validateDraftFlags checks the flags of the draft check.
func validateDraftFlags(o *options) error {
	if o.since != 0 && o.cmd != "checks" {
		return errors.New("--since: flag only for checks")
	}
	if o.despite == "" {
		return nil
	}
	if o.cmd != "new" && o.cmd != "start" && o.cmd != "transfer" {
		return errors.New("--despite: flag only for new, start, or transfer")
	}
	name, why, _ := strings.Cut(o.despite, ":")
	name, why = strings.TrimSpace(name), strings.TrimSpace(why)
	if !nameRE.MatchString(name) || why == "" {
		return errors.New("--despite needs 'NAME: WHY': who decided to go on and why")
	}
	o.despite = name + ": " + why
	return nil
}

// decideDespite is the note of a decision against the check; asked are the questions of the returned draft, which the
// ticket takes along. authors cannot overrule the check themselves.
func decideDespite(d draft, o options, asked []string, errout io.Writer, authors ...string) (string, int) {
	name, _, _ := strings.Cut(o.despite, ":")
	if slices.ContainsFunc(authors, func(author string) bool { return strings.EqualFold(author, name) }) {
		fmt.Fprintf(errout, "tk: --despite: %s — сам автор; спор решает мастер проекта, а если автор он — админ\n", name)
		return "", exitNone
	}
	logCheck(checkRow{Project: d.project, Slug: d.slug, Stage: stageOf(o.cmd), Verdict: verdictDespite, Despite: o.despite}, errout)
	return strings.Join(slices.Concat([]string{markDespite + " [" + d.hash + "] " + o.despite}, asked), "\n"), 0
}

func refuseDespite(o options, errout io.Writer) int {
	fmt.Fprintf(errout, "tk: --despite принимается после ответа «исправить» на этот же черновик; повтори tk %s без него\n", o.cmd)
	return exitNone
}

// returnedDraft is a draft the check sent back: its text and remarks go to the next check of the same ticket.
type returnedDraft struct {
	At   time.Time `json:"at"`
	Hash string    `json:"hash"`
	previousDraft
}

// draftPath is where the draft is kept, without the extension: .md is for the author, .json is the returned version.
func draftPath(d draft) (string, error) {
	dir, err := stateDir("drafts")
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(d.folder))
	return filepath.Join(dir, fmt.Sprintf("%s-%x-%s", d.project, sum[:4], d.slug)), nil
}

func saveDraft(d draft, errout io.Writer) string {
	path, err := draftPath(d)
	if err == nil {
		path += ".md"
		err = writeTask(path, "# "+d.title+"\n\n"+d.sections)
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: черновик не сохранён: %v\n", err)
		return ""
	}
	return path
}

// readReturned reads the returned version of a draft; ok is false when the check has not returned it.
func readReturned(d draft) (returned returnedDraft, ok bool, err error) {
	path, err := draftPath(d)
	if err != nil {
		return returned, false, err
	}
	data, err := os.ReadFile(path + ".json")
	if errors.Is(err, os.ErrNotExist) {
		return returned, false, nil
	}
	if err != nil {
		return returned, false, fmt.Errorf("read the returned draft: %w", err)
	}
	if err := json.Unmarshal(data, &returned); err != nil {
		return returned, false, fmt.Errorf("read the returned draft %s: %w", path+".json", err)
	}
	return returned, true, nil
}

// previousVersion is what the next check of the draft is given; without it the check still works. A version older than
// maxAge does not count, zero takes any.
func previousVersion(d draft, maxAge time.Duration, errout io.Writer) *previousDraft {
	returned, ok, err := readReturned(d)
	if err != nil {
		fmt.Fprintf(errout, "tk: прошлые замечания проверяющему не переданы: %v\n", err)
	}
	if !ok || maxAge > 0 && time.Since(returned.At) > maxAge {
		return nil
	}
	return &returned.previousDraft
}

func saveReturned(d draft, answer draftAnswer, errout io.Writer) {
	data, err := json.Marshal(returnedDraft{At: time.Now(), Hash: d.hash, previousDraft: previousDraft{Draft: d.text(), Remarks: answer.Remarks}})
	if err == nil {
		var path string
		if path, err = draftPath(d); err == nil {
			err = writeTask(path+".json", string(data)+"\n")
		}
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: замечания не сохранены для повторной проверки: %v\n", err)
	}
}

// dropDraft removes both files of a draft that has become a ticket.
func dropDraft(d draft, errout io.Writer) {
	path, err := draftPath(d)
	if err == nil {
		for _, ext := range []string{".md", ".json"} {
			if rerr := os.Remove(path + ext); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				err = errors.Join(err, rerr)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: черновик не убран: %v\n", err)
	}
}

// consult asks the check, records the answer among the checks and keeps a returned draft for the next one.
func (j *draftJudge) consult(ctx context.Context, d draft, cmd string, previous *previousDraft, errout io.Writer) draftAnswer {
	answer := j.ask(ctx, d, previous)
	logCheck(answerRow(d, cmd, answer), errout)
	if answer.failure != "" {
		fmt.Fprintf(errout, "tk: черновик не проверен: %s\n", answer.failure)
	}
	return answer
}

// createWithDraftCheck checks the draft of tk new between the cheap refusals and the locked write of create.
func createWithDraftCheck(dir, main string, o options, errout io.Writer, create func(options) int) int {
	judge := draftJudgeFor(dir, errout)
	// Without a session, as from a timer, nobody reads a refusal: tk start checks such a ticket.
	if judge == nil || session() == "" || time.Now().Before(judge.since) {
		if o.despite != "" {
			return refuseDespite(o, errout)
		}
		return create(o)
	}
	body, _, err := newTicketBody(o, time.Now())
	if err != nil {
		return fail(errout, err)
	}
	if code := refuseTakenName(dir, o.id, errout); code != 0 {
		return code
	}
	d := newDraft(dir, main, o.id, body)
	if o.despite != "" {
		return createDespite(d, o, errout, create)
	}
	if o.journal || d.empty {
		return create(o)
	}
	if o.prio == "CRIT" {
		code := create(o)
		if code == 0 {
			judge.checkLate(d, o, errout)
		}
		return code
	}
	previous := previousVersion(d, previousDraftAge, errout)
	// The draft is on disk before the call: a killed tk does not lose a text that came on standard input.
	path := saveDraft(d, errout)
	// Held until the ticket is written: an interrupted check still leaves the ticket.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	answer := judge.consult(ctx, d, o.cmd, previous, errout)
	if answer.returned() {
		saveReturned(d, answer, errout)
		fmt.Fprintf(errout, "tk: черновик возвращён на правку, тикет не создан: %s\n", oneLine(answer.Summary))
		printLines(errout, slices.Concat(answer.lines(false), answer.lines(true)))
		if path != "" {
			fmt.Fprintf(errout, "tk: поправь %s и повтори tk new %s --text %[1]s с остальными флагами\n", path, d.slug)
		}
		printDisagreement(errout)
		return exitDraft
	}
	o.draftNote = answer.note(d.hash)
	code := createFromDraft(d, o, errout, create)
	if code == 0 {
		printQuestions(d.slug, answer.lines(true), errout)
	}
	return code
}

func printDisagreement(errout io.Writer) {
	fmt.Fprintln(errout, "tk: не согласен — решает мастер проекта, а если автор он сам — админ; решение передай той же командой с --despite \"ИМЯ: причина\"")
}

func createDespite(d draft, o options, errout io.Writer, create func(options) int) int {
	returned, ok, err := readReturned(d)
	if err != nil {
		return fail(errout, err)
	}
	if !ok || returned.Hash != d.hash {
		return refuseDespite(o, errout)
	}
	note, code := decideDespite(d, o, draftAnswer{Remarks: returned.Remarks}.lines(true), errout, o.by, session())
	if code != 0 {
		return code
	}
	o.draftNote = note
	if code = createFromDraft(d, o, errout, create); code == 0 {
		printOpenQuestions(d.slug, journal("", journalNoteLine(timeStamp(), draftActor, note)), errout)
	}
	return code
}

// createFromDraft creates the ticket. A name taken during the check leaves the draft: the other tk new has removed it.
func createFromDraft(d draft, o options, errout io.Writer, create func(options) int) int {
	code := create(o)
	if code == 0 {
		dropDraft(d, errout)
	} else if path := saveDraft(d, errout); path != "" {
		fmt.Fprintf(errout, "tk: черновик остался в %s\n", path)
	}
	return code
}

// checkLate checks a CRIT ticket that has already gone to work: the answer stops nothing and goes to the journal.
func (j *draftJudge) checkLate(d draft, o options, errout io.Writer) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintln(errout, "tk: CRIT не ждёт проверки постановки: работай, итог допишу в журнал")
	answer := j.consult(ctx, d, o.cmd, nil, errout)
	_, err := mutateTask(d.taskDir, o.id, func(current task) (string, error) {
		// tk new and tk start of one CRIT ticket can check it at the same time: one verdict is enough.
		if last, _ := lastMark(current.body, d.hash); last.passed() {
			return current.body, nil
		}
		return journal(current.body, journalNoteLine(timeStamp(), draftActor, answer.note(d.hash))), nil
	})
	if err != nil {
		fmt.Fprintf(errout, "tk: итог проверки не записан в журнал: %v\n", err)
	}
	if fixes := answer.lines(false); len(fixes) > 0 {
		fmt.Fprintf(errout, "tk: замечания к постановке, работу не останавливают: %s\n", oneLine(answer.Summary))
		printLines(errout, fixes)
	}
	printQuestions(d.slug, answer.lines(true), errout)
}

// runWithDraftCheck checks the statement before tk start and tk transfer, with the task folder unlocked.
func runWithDraftCheck(dir string, o options, errout io.Writer, run func(options) int) int {
	if o.cmd != "start" && o.cmd != "transfer" {
		return run(o)
	}
	judge := draftJudgeFor(dir, errout)
	if judge == nil || session() == "" {
		return runUnchecked(o, errout, run)
	}
	release, err := lockForCommand(dir, o.cmd)
	if err != nil {
		return fail(errout, err)
	}
	t, err := find(dir, o.id)
	release()
	if errors.Is(err, os.ErrNotExist) {
		return runUnchecked(o, errout, run) // the command reports it, a transfer looks into its ledger
	}
	if err != nil {
		return reportFindError(err, o.id, errout)
	}
	if !judge.concerns(t, o) {
		return runUnchecked(o, errout, run)
	}
	if code := refuseBeforeCheck(&t, o, errout); code != 0 {
		return code
	}
	main := o.mainRoot
	if main == "" {
		main = o.baseRoot
	}
	d := newDraft(dir, main, t.slug, t.body)
	if normalizePrio(t.prio) == "CRIT" && o.prio == "" || o.prio == "CRIT" {
		return judge.runCritical(t, d, o, errout, run)
	}
	code := judge.pass(t, d, o, errout)
	if code != 0 {
		return code
	}
	o.draftHash = d.hash
	return run(o)
}

func runUnchecked(o options, errout io.Writer, run func(options) int) int {
	if o.despite != "" {
		return refuseDespite(o, errout)
	}
	return run(o)
}

// concerns tells whether the statement needs a verdict. A start asks only for new work: a ticket once in work goes on
// whatever has become of its statement. A transfer makes a new task elsewhere, so the age of the ticket is no excuse.
func (j *draftJudge) concerns(t task, o options) bool {
	if isJournal(t) {
		return false
	}
	if o.cmd == "transfer" {
		return !taskstate.ClosedStatus(t.status)
	}
	return !t.created.Before(j.since) && t.status != "в работе" && !hasRecord(t.body, startedRecordRE)
}

func hasRecord(body string, re *regexp.Regexp) bool {
	return slices.ContainsFunc(journalLines(body), re.MatchString)
}

// refuseBeforeCheck makes the refusals of tk start that need no check; the locked command repeats them. What they
// print on the way to a consent waits for that second time.
func refuseBeforeCheck(t *task, o options, errout io.Writer) int {
	if o.cmd != "start" {
		return 0
	}
	var said bytes.Buffer
	code := func() int {
		if code, handled := guardClosedTransition(*t, o, &said); handled {
			return code
		}
		if code := refuseFrozenStart(o, &said); code != 0 {
			return code
		}
		linked := o
		linked.baseRoot = taskProject(t.path)
		if code := validatePriorityFloor(*t, linked, &said); code != 0 {
			return code
		}
		if _, err := transitionPath(t, o); err != nil {
			return fail(&said, err)
		}
		return 0
	}()
	if code != 0 {
		_, _ = said.WriteTo(errout)
	}
	return code
}

// runCritical lets a CRIT ticket go first and checks it after.
func (j *draftJudge) runCritical(t task, d draft, o options, errout io.Writer, run func(options) int) int {
	last, failures := lastMark(t.body, d.hash)
	if o.cmd == "transfer" {
		if code := refuseOpenQuestions(t.slug, openQuestions(t.body), errout); code != 0 {
			return code
		}
		code := runUnchecked(o, errout, run)
		if code == 0 && !last.passed() {
			logCheck(checkRow{Project: d.project, Slug: d.slug, Stage: stageOf(o.cmd), Verdict: verdictUnchecked, Reason: "перенос CRIT"}, errout)
		}
		return code
	}
	code := runUnchecked(o, errout, run)
	if code != 0 {
		return code
	}
	if last.kind == markFix {
		fmt.Fprintln(errout, "tk: замечания к постановке, работу не останавливают:")
		printLines(errout, last.remarks(""))
	} else if !last.passed() && failures < uncheckedTries && !d.empty {
		j.checkLate(d, o, errout)
	}
	return 0
}

// pass decides whether a start or a transfer may go on: 0 lets it.
func (j *draftJudge) pass(t task, d draft, o options, errout io.Writer) int {
	last, failures := lastMark(t.body, d.hash)
	if o.despite != "" {
		if last.kind != markFix {
			return refuseDespite(o, errout)
		}
		note, code := decideDespite(d, o, last.remarks(questionLine), errout, o.by, session(), opener(t.body))
		if code != 0 {
			return code
		}
		return j.record(d, o, note, errout)
	}
	switch {
	case last.kind == markFix:
		return printReturned(t.slug, o, last.record, errout)
	case d.empty:
		fmt.Fprintf(errout, "tk: %s: раздел «Что сделать» пуст: заполни, потом tk %s %s\n", t.slug, o.cmd, t.slug)
		return exitDraft
	case last.passed():
		if o.cmd == "transfer" {
			return refuseOpenQuestions(t.slug, openQuestions(t.body), errout)
		}
		return 0
	case failures >= uncheckedTries:
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	answer := j.consult(ctx, d, o.cmd, previousVersion(d, 0, errout), errout)
	if answer.returned() {
		saveReturned(d, answer, errout)
	}
	note := answer.note(d.hash)
	if code := j.record(d, o, note, errout); code != 0 {
		return code
	}
	if answer.returned() {
		return printReturned(t.slug, o, note, errout)
	}
	if o.cmd == "transfer" {
		if answer.interrupted {
			fmt.Fprintf(errout, "tk: перенос %s прерван, тикет на месте\n", t.slug)
			return exitNone
		}
		return refuseOpenQuestions(t.slug, answer.lines(true), errout)
	}
	return 0
}

// record writes the check's note when the ticket still has the statement it is about.
func (j *draftJudge) record(d draft, o options, note string, errout io.Writer) int {
	_, err := mutateTask(d.taskDir, o.id, func(current task) (string, error) {
		if draftHash(current.body) != d.hash {
			return "", errDraftChanged
		}
		return journal(current.body, journalNoteLine(timeStamp(), draftActor, note)), nil
	})
	if errors.Is(err, errDraftChanged) {
		fmt.Fprintf(errout, "tk: %s: %v\n", d.slug, err)
		return exitNone
	}
	if err != nil {
		return fail(errout, err)
	}
	if !strings.HasPrefix(note, markFix) {
		dropDraft(d, errout)
	}
	return 0
}

// refuseOpenQuestions keeps a ticket from a transfer that would lose its questions with the journal.
func refuseOpenQuestions(slug string, questions []string, errout io.Writer) int {
	if len(questions) == 0 {
		return 0
	}
	fmt.Fprintf(errout, "tk: %s не перенесён: на вопросы по постановке нет ответа\n", slug)
	printLines(errout, questions)
	fmt.Fprintf(errout, "tk: ответ внеси в постановку или запиши: tk note %s \"ответ: …\", потом повтори перенос\n", slug)
	return exitNone
}

func printReturned(slug string, o options, record string, errout io.Writer) int {
	head, _, _ := strings.Cut(record, "\n")
	_, summary, _ := strings.Cut(head, "] — ")
	fmt.Fprintf(errout, "tk: %s возвращён на правку: %s\n", slug, summary)
	printLines(errout, draftMark{record: record}.remarks(""))
	fmt.Fprintf(errout, "tk: поправь постановку: tk set %s --text FILE, потом tk %s %s; или откажись: tk reject %s --why TEXT\n", slug, o.cmd, slug, slug)
	printDisagreement(errout)
	return exitDraft
}
