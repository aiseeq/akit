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
	"github.com/aiseeq/akit/v2/sessionname"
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

// The marks a check leaves in the journal; each is followed by a hash in brackets: markFix by the one of all the check
// has seen, so any edit of it lifts the mark, the others by the one of the statement.
const (
	markPublish   = "проверка: публиковать"
	markQuestion  = "проверка: вопрос"
	markFix       = "проверка: исправить"
	markUnchecked = "не проверена"
	markDespite   = "решено вопреки"
)

// uncheckedTries is how many failed checks of one statement let a start through without another call.
const uncheckedTries = 2

// interruptedCheck is the reason of a check whose answer nobody stayed for. The check has not failed: its command may go
// on, and the same request, which tk start makes too, gets the answer.
const interruptedCheck = "прервано"

// previousDraftAge is how long a returned draft counts as the previous version of the next one of the same name: a later
// one may be another task.
const previousDraftAge = 24 * time.Hour

// keptDraftAge is how long an abandoned draft is kept.
const keptDraftAge = 30 * 24 * time.Hour

const defaultDraftTimeout = 5 * time.Minute

var draftMarkRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} note — ` + draftActor + `: (` +
	strings.Join([]string{markPublish, markQuestion, markFix, markUnchecked, markDespite}, "|") + `) \[([0-9a-f]+)\]`)

// questionAnswerRE is a note that answers the questions asked before it.
var questionAnswerRE = regexp.MustCompile(`(?i)^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} note — \S+: [*_ ]*ответ[*_ ]*:`)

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
	rest, ok := strings.CutPrefix(path, "~")
	if !ok || rest != "" && rest[0] != '/' {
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
	hash                 string // of the statement, see draftHash
	seen                 string // of all the check gets
	empty                bool
	folder               string
	root                 string // of the project, may be empty
	taskDir              string
	// file keeps the text of a new ticket for its author; written is what this run has put or read there.
	file, written string
}

func newDraft(dir, main, slug, body string) draft {
	folder := realFolder(dir)
	d := draft{project: draftProject(folder, main), slug: slug, title: title(body), why: headerValue(body, whyPrefix),
		hash: draftHash(body), empty: emptyStatement(body), folder: folder, root: main, taskDir: dir}
	var parts []string
	for _, section := range draftSections(body) {
		parts = append(parts, section.heading+"\n"+strings.Join(section.lines, "\n")+"\n")
	}
	d.sections = strings.Join(parts, "\n")
	d.seen = shortHash(d.title + "\n" + d.text())
	return d
}

func (d draft) text() string {
	if d.why == "" {
		return d.sections
	}
	return whyPrefix + d.why + "\n\n" + d.sections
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
	var statement strings.Builder
	fmt.Fprintf(&statement, "%s\n", title(body))
	for _, section := range draftSections(body) {
		if section.heading != "## План" {
			fmt.Fprintf(&statement, "%s\n%s\n", section.heading, strings.Join(section.lines, "\n"))
		}
	}
	return shortHash(statement.String())
}

func shortHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%x", sum[:6])
}

// emptyStatement: an author may word the heading of the work a little differently.
func emptyStatement(body string) bool {
	return !slices.ContainsFunc(draftSections(body), func(section ticketSection) bool {
		heading := strings.ToLower(section.heading)
		return heading == "## сделать" || strings.HasPrefix(heading, "## что сделать")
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
func (a draftAnswer) note(d draft) string {
	if a.failure != "" {
		return markUnchecked + " [" + d.hash + "]: " + a.failure
	}
	hash := d.hash
	if a.returned() {
		hash = d.seen
	}
	mark := map[string]string{verdictPublish: markPublish, verdictQuestion: markQuestion, verdictFix: markFix, verdictFixQuestion: markFix}[a.Verdict]
	head := mark + " [" + hash + "]"
	if summary := oneLine(a.Summary); summary != "" {
		head += " — " + summary
	}
	return strings.Join(slices.Concat([]string{head}, a.lines(false), a.lines(true)), "\n")
}

// checkNoteLine is a note of the check for the journal. The words of the check may quote a journal record that pins a
// plan item, and that would break the plan of this ticket.
func checkNoteLine(stamp, note string) string {
	return journalNoteLine(stamp, draftActor, strings.ReplaceAll(note, "обязательный пункт", "обязательный «пункт»"))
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
	case err == nil || stdout != nil: // with an error: the command is done, and a process it has left holds the output
		answer, err = parseDraftAnswer(stdout)
		if err != nil {
			answer = draftAnswer{failure: "непонятный ответ проверяющего: " + oneLine(err.Error())}
		}
	case ctx.Err() != nil:
		answer = draftAnswer{failure: interruptedCheck, interrupted: true}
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

func (m draftMark) interrupted() bool {
	return m.kind == markUnchecked && strings.HasSuffix(m.record, "]: "+interruptedCheck)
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

// lastMark is the latest mark of a draft and the number of the failed checks of its statement.
func lastMark(body string, d draft) (last draftMark, failures int) {
	for _, mark := range draftMarks(body) {
		hash := d.hash
		if mark.kind == markFix {
			hash = d.seen
		}
		if mark.hash != hash {
			continue
		}
		last = mark
		if mark.kind == markUnchecked && !mark.interrupted() {
			failures++
		}
	}
	return last, failures
}

// openQuestions are the questions no note has answered. A verdict that lets the draft through replaces those before it:
// the check has seen the text they were about; a returned draft only adds its own.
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
			mark := draftMark{kind: m[1], record: record}
			if mark.passed() {
				open = nil
			}
			if mark.kind != markUnchecked {
				open = addNew(open, mark.remarks(questionLine))
			}
		}
	}
	return open
}

func addNew(lines, more []string) []string {
	return append(lines, slices.DeleteFunc(more, func(line string) bool { return slices.Contains(lines, line) })...)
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

// despiteNote is the note of a decision against the check; asked are the open questions, which the ticket takes along.
// authors cannot overrule the check themselves.
func despiteNote(d draft, o options, asked []string, errout io.Writer, authors ...string) (string, int) {
	name, _, _ := strings.Cut(o.despite, ":")
	if slices.ContainsFunc(authors, func(author string) bool { return strings.EqualFold(author, name) }) {
		fmt.Fprintf(errout, "tk: --despite: %s — сам автор; спор решает мастер проекта, а если автор он — админ\n", name)
		return "", exitNone
	}
	return strings.Join(slices.Concat([]string{markDespite + " [" + d.hash + "] " + o.despite}, asked), "\n"), 0
}

// decidesForSelf refuses the one who starts the work and names himself, unless he is the master of the project or the
// admin: the session that keeps the folder of the project's folder.
func decidesForSelf(d draft, o options, errout io.Writer) bool {
	name, _, _ := strings.Cut(o.despite, ":")
	if !strings.EqualFold(name, session()) && !strings.EqualFold(name, o.by) {
		return true
	}
	deciders := projectDeciders(d, errout)
	if slices.ContainsFunc(deciders, func(decider string) bool { return strings.EqualFold(name, decider) }) {
		return true
	}
	fmt.Fprintf(errout, "tk: --despite: %s сам начинает работу; спор решает %s или админ\n", name, deciders[0])
	return false
}

// projectDeciders are the master of the project and the admin.
func projectDeciders(d draft, errout io.Writer) []string {
	if d.root == "" {
		return []string{sessionname.Folder(d.project)}
	}
	files, err := readFrozenFiles()
	root := d.root
	if err == nil {
		root, err = normalizedRoot(d.root)
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: имя мастера взято по папке проекта: %v\n", err)
		return []string{sessionname.Folder(filepath.Base(d.root))}
	}
	master, err := files.matchedMaster(root)
	var admin string
	if err == nil {
		admin, err = files.masterName(filepath.Dir(root))
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: имя мастера взято по папке проекта: %v\n", err)
		return []string{master}
	}
	if admin == "" {
		return []string{master}
	}
	return []string{master, admin}
}

func logDespite(d draft, o options, errout io.Writer) {
	logCheck(checkRow{Project: d.project, Slug: d.slug, Stage: stageOf(o.cmd), Verdict: verdictDespite, Despite: o.despite}, errout)
}

func refuseDespite(o options, errout io.Writer) int {
	fmt.Fprintf(errout, "tk: --despite принимается после ответа «исправить» на этот же черновик; повтори tk %s без него\n", o.command())
	return exitNone
}

// returnedDraft is a draft the check sent back: its text and remarks go to the next check of the same ticket.
type returnedDraft struct {
	At   time.Time `json:"at"`
	Hash string    `json:"hash"` // draft.seen
	// Open are the questions of this check and of those before it: they go to the ticket with a decision against the check.
	Open []string `json:"open,omitempty"`
	previousDraft
}

// draftPath is where the drafts of the session for one ticket are kept, without the ending: .json is the returned
// version, .HASH.md a text for the author. Several agents of the session can write a ticket of one name: a text of its
// own has a file of its own.
func draftPath(d draft) (string, error) {
	dir, err := stateDir("drafts")
	if err != nil {
		return "", err
	}
	owner := session()
	name := fmt.Sprintf("%s-%s-%s-%s", d.project, shortHash(d.folder + "\n" + owner)[:8], owner, d.slug)
	return filepath.Join(dir, name), nil
}

// useDraftFile takes the kept draft that --text has named as the file of this run, so that an edit does not leave a
// copy at each check.
func (d *draft) useDraftFile(o options) error {
	if o.textPath == "" {
		return nil
	}
	dir, err := stateDir("drafts")
	if err != nil {
		return err
	}
	path, err := filepath.Abs(o.textPath)
	if err != nil {
		return fmt.Errorf("find the draft file: %w", err)
	}
	if filepath.Dir(path) == dir {
		d.file, d.written = path, o.text
	}
	return nil
}

// save puts the text into its file; a file that is there has this text or a newer edit of the author.
func (d *draft) save() error {
	if d.file == "" {
		path, err := draftPath(*d)
		if err != nil {
			return err
		}
		d.written = "# " + d.title + "\n\n" + d.sections
		d.file = path + "." + shortHash(d.written)[:8] + ".md"
	}
	_, err := os.Stat(d.file)
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	d.written = "# " + d.title + "\n\n" + d.sections
	return writeTask(d.file, d.written)
}

// removeOldDrafts drops what nobody came back for; kept is the draft of this run.
func removeOldDrafts(kept string, errout io.Writer) {
	dir := filepath.Dir(kept)
	entries, err := os.ReadDir(dir)
	for _, entry := range entries {
		info, ierr := entry.Info()
		if ierr == nil && entry.Name() != filepath.Base(kept) && time.Since(info.ModTime()) > keptDraftAge {
			ierr = os.Remove(filepath.Join(dir, entry.Name()))
		}
		if ierr != nil && !errors.Is(ierr, os.ErrNotExist) { // another tk may have removed it
			err = errors.Join(err, ierr)
		}
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: старые черновики не убраны: %v\n", err)
	}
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

// saveReturned keeps a returned draft for the next check of the ticket.
func saveReturned(d draft, answer draftAnswer, open []string, errout io.Writer) {
	data, err := json.Marshal(returnedDraft{At: time.Now(), Hash: d.seen, Open: addNew(open, answer.lines(true)),
		previousDraft: previousDraft{Draft: d.text(), Remarks: answer.Remarks}})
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

// dropDraft removes the files of a draft that has become a ticket; note is what the check has left of it. After a failed
// check the returned version stays: the next check of the ticket needs its remarks. A text changed since this run read
// it stays too: it is in no ticket.
func dropDraft(d draft, note string, errout io.Writer) {
	path, err := draftPath(d)
	if err == nil && !strings.HasPrefix(note, markUnchecked) {
		err = errors.Join(removeFile(path+".json"), removeFile(remarksFile(path)))
	}
	if d.file != "" {
		data, rerr := os.ReadFile(d.file)
		switch {
		case rerr == nil && unixLines(string(data)) == d.written:
			err = errors.Join(err, removeFile(d.file))
		case rerr == nil:
			fmt.Fprintf(errout, "tk: черновик %s изменён после проверки и оставлен: в тикете прежний текст\n", d.file)
		case !errors.Is(rerr, os.ErrNotExist):
			err = errors.Join(err, rerr)
		}
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: черновик не убран: %v\n", err)
	}
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// deadline tells how long the check may take: a caller with a shorter limit of its own cuts it off.
func (j *draftJudge) deadline() string {
	return fmt.Sprintf("ответ идёт до %s, не обрывай его раньше", j.timeout)
}

// consult asks the check with the version it has returned before, records the answer among the checks and keeps a
// returned draft for the next one.
func (j *draftJudge) consult(ctx context.Context, d draft, cmd string, errout io.Writer) draftAnswer {
	returned, ok, err := readReturned(d)
	if err != nil {
		fmt.Fprintf(errout, "tk: прошлые замечания проверяющему не переданы: %v\n", err)
	}
	var previous *previousDraft
	if ok && time.Since(returned.At) <= previousDraftAge {
		previous = &returned.previousDraft
	} else {
		returned.Open = nil
	}
	answer := j.ask(ctx, d, previous)
	logCheck(answerRow(d, cmd, answer), errout)
	if answer.failure != "" {
		fmt.Fprintf(errout, "tk: черновик не проверен: %s\n", answer.failure)
	}
	if answer.returned() {
		saveReturned(d, answer, returned.Open, errout)
	}
	return answer
}

// holdSignals gives a context that ends when tk is told to stop: the ticket is still written then. A signal tk was
// started to ignore, as under nohup, stays ignored.
func holdSignals() (context.Context, context.CancelFunc) {
	signals := slices.DeleteFunc([]os.Signal{os.Interrupt, syscall.SIGHUP}, signal.Ignored)
	return signal.NotifyContext(context.Background(), append(signals, syscall.SIGTERM)...)
}

// createWithDraftCheck checks the draft of tk new between the cheap refusals and the locked write of create, which tells
// the name of the ticket it has made, also when only its links have failed; none — a signal became a note.
func createWithDraftCheck(dir, main string, o options, out, errout io.Writer, create func(options) (string, int)) int {
	judge := draftJudgeFor(dir, errout)
	// Without a session, as from a timer, nobody reads a refusal: tk start checks such a ticket.
	if judge == nil || session() == "" || time.Now().Before(judge.since) {
		return runUnchecked(o, errout, func(o options) int {
			_, code := create(o)
			return code
		})
	}
	body, _, err := newTicketBody(o, time.Now())
	if err != nil {
		return fail(errout, err)
	}
	d := newDraft(dir, main, o.id, body)
	if err := d.useDraftFile(o); err != nil {
		fmt.Fprintf(errout, "tk: %v\n", err) // the draft goes on without the file
	}
	if o.despite != "" {
		return createDespite(d, o, errout, create)
	}
	if o.journal || d.empty || o.prio == "CRIT" {
		slug, code := create(o)
		if slug != "" && !o.journal && !d.empty {
			d.slug, o.id = slug, slug // a signal takes the name that is free at the write
			judge.checkLate(d, o, errout)
		}
		return code
	}
	// Held until the ticket is written: an interrupted check still leaves the ticket.
	ctx, stop := holdSignals()
	defer stop()
	// The draft is on disk before the call: a killed tk does not lose a text that came on standard input.
	if err := d.save(); err != nil {
		answer := draftAnswer{failure: "черновик не сохранён: " + oneLine(err.Error())}
		fmt.Fprintf(errout, "tk: черновик не проверен: %s\n", answer.failure)
		logCheck(answerRow(d, o.cmd, answer), errout)
		o.draftNote = answer.note(d)
		_, code := create(o)
		return code
	}
	removeOldDrafts(d.file, errout)
	// The class of a signal may have got its ticket since the first look.
	if answered, code := signalOpen(dir, &o, out, errout); answered {
		return code
	}
	if code, repeated := judge.repeatNew(dir, main, d, o, out, errout); repeated {
		return code
	}
	if code := refuseTakenNameLocked(dir, o, errout); code != 0 {
		fmt.Fprintf(errout, "tk: черновик остался в %s\n", d.file)
		return code
	}
	fmt.Fprintf(errout, "tk: черновик на время проверки — %s; %s\n", d.file, judge.deadline())
	answer := judge.consult(ctx, d, o.cmd, errout)
	if answer.returned() {
		// Or during the check: no draft is needed then.
		if answered, code := signalOpen(dir, &o, out, errout); answered {
			return code
		}
		return returnDraft(d, o, answer, errout)
	}
	printRemarks(answer, errout)
	o.draftNote = answer.note(d)
	slug, code := createFromDraft(d, o, errout, create)
	if answer.interrupted && slug != "" {
		fmt.Fprintf(errout, "tk: %s создан, ожидание проверки прервано: итог отдаст tk start %[1]s\n", slug)
	}
	return code
}

// repeatNew gives a repeated tk new the verdict its first run did not stay for: that run has left the ticket.
func (j *draftJudge) repeatNew(dir, main string, d draft, o options, out, errout io.Writer) (code int, repeated bool) {
	if o.signal != "" {
		return 0, false
	}
	release, err := lockForCommand(dir, o.cmd)
	if err != nil {
		return fail(errout, err), true
	}
	t, err := find(dir, o.id)
	release()
	if errors.Is(err, os.ErrNotExist) {
		return 0, false
	}
	if err != nil {
		return reportFindError(err, o, errout), true
	}
	last, _ := lastMark(t.body, d)
	if t.slug != d.slug || t.status != "открыт" || draftHash(t.body) != d.hash || !last.interrupted() {
		return 0, false
	}
	o.cmd = "start" // what the messages tell to repeat after an edit of the ticket
	if code := j.pass(t, newDraft(dir, main, t.slug, t.body), o, errout); code != 0 {
		return code, true
	}
	fmt.Fprintln(out, t.path)
	return 0, true
}

// returnDraft leaves the draft and the remarks to its author.
func returnDraft(d draft, o options, answer draftAnswer, errout io.Writer) int {
	// Another run with the same text could have removed the named file meanwhile.
	if err := d.save(); err != nil {
		fmt.Fprintf(errout, "tk: черновик не сохранён: %v\n", err)
	}
	name := d.slug
	if o.signal != "" {
		name = o.signal
	}
	fmt.Fprintf(errout, "tk: черновик возвращён на правку, тикет не создан: %s\n", oneLine(answer.Summary))
	fmt.Fprintf(errout, "tk: поправь %s и повтори tk %s %s --text %[1]s с остальными флагами; заголовок меняет --title\n", d.file, o.command(), name)
	printDisagreement(errout)
	lines := slices.Concat(answer.lines(false), answer.lines(true))
	path, err := keepRemarks(d, lines)
	if err != nil {
		fmt.Fprintf(errout, "tk: замечания не записаны в файл: %v\n", err)
		path = "выше"
	}
	printRefusalRemarks(lines, path, errout)
	return exitDraft
}

func refuseTakenNameLocked(dir string, o options, errout io.Writer) int {
	if o.signal != "" {
		return 0 // create finds a free name, or the ticket for the note
	}
	release, err := lockForCommand(dir, "new")
	if err != nil {
		return fail(errout, err)
	}
	defer release()
	return refuseTakenName(dir, o.id, errout)
}

// printRemarks shows the remarks of a check that has let the work go.
func printRemarks(answer draftAnswer, errout io.Writer) {
	if fixes := answer.lines(false); len(fixes) > 0 {
		fmt.Fprintf(errout, "tk: замечания к постановке, работу не останавливают: %s\n", oneLine(answer.Summary))
		printLines(errout, fixes)
	}
}

// remarksFile is where the remarks to a returned draft are kept as text; path is of draftPath.
func remarksFile(path string) string { return path + ".remarks.txt" }

func keepRemarks(d draft, lines []string) (string, error) {
	path, err := draftPath(d)
	if err != nil {
		return "", err
	}
	path = remarksFile(path)
	return path, writeTask(path, strings.Join(lines, "\n\n")+"\n")
}

// printRefusalRemarks ends the output of a refusal: authors often read only the end of it, and a remark they have not
// seen costs one more check. The last line counts the remarks and names the place that has them whole.
func printRefusalRemarks(lines []string, where string, errout io.Writer) {
	printLines(errout, lines)
	fmt.Fprintf(errout, "tk: замечаний: %d, целиком — %s; прочти все до правки\n", len(lines), where)
}

func printDisagreement(errout io.Writer) {
	fmt.Fprintln(errout, "tk: не согласен — решает мастер проекта, а если автор он сам — админ; решение передай той же командой с --despite \"ИМЯ: причина\"")
}

func createDespite(d draft, o options, errout io.Writer, create func(options) (string, int)) int {
	returned, ok, err := readReturned(d)
	if err != nil {
		return fail(errout, err)
	}
	if !ok || returned.Hash != d.seen {
		return refuseDespite(o, errout)
	}
	note, code := despiteNote(d, o, returned.Open, errout, o.by, session())
	if code != 0 {
		return code
	}
	o.draftNote = note
	slug, code := createFromDraft(d, o, errout, create)
	if slug != "" {
		logDespite(d, o, errout)
	}
	return code
}

// createFromDraft creates the ticket and tells its name. A name taken during the check leaves the draft, also when the
// other tk new had the same text and has removed it.
func createFromDraft(d draft, o options, errout io.Writer, create func(options) (string, int)) (string, int) {
	slug, code := create(o)
	if slug != "" || code == 0 {
		dropDraft(d, o.draftNote, errout)
	}
	if slug != "" {
		printOpenQuestions(slug, journal("", checkNoteLine(timeStamp(), o.draftNote)), errout)
	}
	if slug == "" && code != 0 {
		if err := d.save(); err != nil {
			fmt.Fprintf(errout, "tk: черновик не сохранён: %v\n", err)
		} else {
			fmt.Fprintf(errout, "tk: черновик остался в %s\n", d.file)
		}
	}
	return slug, code
}

// checkLate checks a CRIT ticket that has already gone to work: the answer stops nothing and goes to the journal.
func (j *draftJudge) checkLate(d draft, o options, errout io.Writer) {
	ctx, stop := holdSignals()
	defer stop()
	fmt.Fprintln(errout, "tk: CRIT не ждёт проверки постановки: работай, итог допишу в журнал")
	answer := j.consult(ctx, d, o.cmd, errout)
	_, err := mutateTask(d.taskDir, o.id, func(current task) (string, error) {
		// tk new and tk start of one CRIT ticket can check it at the same time: one verdict is enough.
		if last, _ := lastMark(current.body, d); last.passed() {
			return current.body, nil
		}
		return journal(current.body, checkNoteLine(timeStamp(), answer.note(d))), nil
	})
	if err != nil {
		fmt.Fprintf(errout, "tk: итог проверки не записан в журнал: %v\n", err)
	}
	printRemarks(answer, errout)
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
		return reportFindError(err, o, errout)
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
	o.hintFacts = nil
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
	last, failures := lastMark(t.body, d)
	if o.cmd == "transfer" {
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
	last, failures := lastMark(t.body, d)
	if o.despite != "" {
		if last.kind != markFix {
			return refuseDespite(o, errout)
		}
		// The caller may be the master who decides on a ticket of another; only an unknown opener makes him the author.
		authors := []string{opener(t.body)}
		if authors[0] == "" {
			authors = []string{o.by, session()}
		}
		if o.cmd == "start" && !decidesForSelf(d, o, errout) {
			return exitNone
		}
		note, code := despiteNote(d, o, openQuestions(t.body), errout, authors...)
		if code != 0 {
			return code
		}
		if code = j.record(d, o, note, errout); code == 0 {
			logDespite(d, o, errout)
		}
		return code
	}
	switch {
	case last.kind == markFix:
		return printReturned(t.slug, o, last.record, errout)
	case d.empty:
		fmt.Fprintf(errout, "tk: %s: раздел «Что сделать» пуст: заполни, потом tk %s %s\n", t.slug, o.cmd, t.slug)
		return exitDraft
	case last.passed() || failures >= uncheckedTries:
		return 0
	}
	ctx, stop := holdSignals()
	defer stop()
	fmt.Fprintf(errout, "tk: %s: идёт проверка постановки, %s\n", t.slug, j.deadline())
	answer := j.consult(ctx, d, o.cmd, errout)
	note := answer.note(d)
	if code := j.record(d, o, note, errout); code != 0 {
		return code
	}
	if answer.returned() {
		return printReturned(t.slug, o, note, errout)
	}
	printRemarks(answer, errout)
	if answer.interrupted {
		fmt.Fprintf(errout, "tk: ожидание прервано, %s на месте: повтори tk %s %[1]s, итог проверки придёт тогда\n", t.slug, o.cmd)
		return exitNone
	}
	return 0
}

// record writes the check's note when the ticket still has the statement it is about.
func (j *draftJudge) record(d draft, o options, note string, errout io.Writer) int {
	_, err := mutateTask(d.taskDir, o.id, func(current task) (string, error) {
		if draftHash(current.body) != d.hash {
			return "", errDraftChanged
		}
		return journal(current.body, checkNoteLine(timeStamp(), note)), nil
	})
	if errors.Is(err, errDraftChanged) {
		fmt.Fprintf(errout, "tk: %s: %v\n", d.slug, err)
		return exitNone
	}
	if err != nil {
		return fail(errout, err)
	}
	if !strings.HasPrefix(note, markFix) {
		dropDraft(d, note, errout)
	}
	return 0
}

// refuseOpenQuestions keeps a ticket from a transfer that would lose its questions with the journal.
func refuseOpenQuestions(t task, errout io.Writer) int {
	slug, questions := t.slug, openQuestions(t.body)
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
	fmt.Fprintf(errout, "tk: поправь постановку: tk set %[1]s --text FILE, заголовок — tk set %[1]s --title TEXT, потом tk %[2]s %[1]s; или откажись: tk reject %[1]s --why TEXT\n", slug, o.cmd)
	printDisagreement(errout)
	printRefusalRemarks(draftMark{record: record}.remarks(""), "tk show "+slug+" --section Журнал", errout)
	return exitDraft
}
