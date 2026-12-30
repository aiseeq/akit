// tk — учёт задач в docs/tasks репозитория.
// Коды выхода: 0 — успех, 1 — задача не найдена или действие отклонено, 2 — ошибка вызова или ввода-вывода,
// 5 — черновик возвращён на правку.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aiseeq/akit/v2/gitroot"
	"github.com/aiseeq/akit/v2/internal/cliout"
	"github.com/aiseeq/akit/v2/modelgrant"
	"github.com/aiseeq/akit/v2/pressure"
	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/queuegate"
	"github.com/aiseeq/akit/v2/shellcmd"
	"github.com/aiseeq/akit/v2/taskroots"
	"github.com/aiseeq/akit/v2/taskstate"
	"github.com/aiseeq/akit/v2/ticketref"
	"github.com/aiseeq/akit/v2/timearg"
	"mvdan.cc/sh/v3/syntax"
)

const usage = `tk — track repository tasks in docs/tasks.

Usage:
  tk new SLUG [--prio CRIT|HIGH|MED|MEDIUM|LOW] [--diff DO|HUNT|ARCH] [--why TEXT] [--to PROJECT] [--back SESSION] [--title TEXT] [--by NAME] [--journal] [--text FILE|-] [--blocks ID] [--despite 'NAME: WHY']
  tk set ID [--prio P] [--diff D] [--why TEXT] [--title TEXT] [--back NAME] [--by NAME] [--journal] [--text FILE|-] [--blocks ID] [--unblocks ID]
  tk set JIRA-123 --unblocks ID
  tk signal CLASS --note TEXT [--by NAME] [--to PROJECT] [--text FILE|- --title TEXT [--prio P] [--diff D] [--why TEXT] [--back NAME] [--despite 'NAME: WHY']]
  tk ls [--all] [--status STATUS] [--slug PREFIX] [--root DIR] [--by NAME] [--due] [--json]
  tk model ID MODEL --word SESSION:LINE [--id MODEL_ID] [--by NAME]   let the work on this ticket run on a model outside the approved list
  tk note ID TEXT [--by NAME]
  tk note ID --text FILE|- [--by NAME]
  tk plan ID --add 'NAME: COMMAND' [--required] [--by NAME]
  tk plan ID --repin 'NAME: COMMAND' [--why TEXT] [--by NAME]
  tk skip ID NAME [--why TEXT] [--by NAME]
  tk unskip ID NAME [--why TEXT] [--by NAME]   return a skipped plan item; its command stays as added
  tk check ID [--timeout D]
  tk lint [--root DIR]
  tk start ID [--by NAME] [--prio P] [--diff D] [--why TEXT] [--take] [--reopen] [--despite 'NAME: WHY']
  tk next [--by NAME] [--json]
  tk external --json   the project's whole task source, no gates and no local tickets
  tk guide             краткая справка по зависимостям и ожиданию
  tk transfer ID --estimate TIME [--parent KEY] [--by NAME] [--despite 'NAME: WHY']
  tk wait ID --until TEXT [--by NAME]
  tk review ID [--by NAME] [--note TEXT]
  tk done ID [--check TEXT] [--by NAME] [--doer NAME] [--glint-debt SLUG] [--no-gate TEXT] [--timeout D]   ends with the next ticket, as tk next chooses it for the executor; archives the tickets of its project closed over 35 days ago
  tk reject ID [--why TEXT] [--by NAME]   archives as tk done does
  tk release ID [--why TEXT] [--by NAME]
  tk show ID [--json] [--section NAME ... | --tail N | --head]
  tk archive [--older DURATION] [--root DIR]
  tk checks [--since DURATION] [--json]   what the draft checks answered and which tickets went without one

Flags:
  --prio P       new/set/start: CRIT, HIGH, MED, MEDIUM, or LOW (new default MED)
  --diff D       new/set/start: difficulty DO, HUNT, or ARCH
  --why TEXT     new: record a reason for CRIT/HIGH; set/start: record one when promoting to CRIT/HIGH; reject/release: reason
  --to PROJECT   new: create in PROJECT/docs/tasks; absolute path or project name; PROJECT/docs means PROJECT
  --journal      new/set: mark the ticket as a journal entry, hidden from next unless a wait is due
  --estimate T   transfer: time estimate of the new item (required) in weeks, days, hours, and minutes: 2h, "1d 4h"
  --parent KEY   transfer: parent item key passed to the transfer command
  --blocks ID    new/set: ticket this ticket blocks (repeatable)
  --unblocks ID  set: remove the relation from this blocker to ID (repeatable)
  --back NAME    new: requesting session; set: replace requester
  --title TEXT   new: ticket title (default: slug); set: replace title
  --by NAME      actor name (default: current session); done: checker (fresh sub-agent or worker, e.g. worker-<id>); release: actor; ls: show tickets assigned to NAME
  --text FILE|-  signal: the sections of a new ticket; new/set: fill or replace ticket sections, the header of a copied ticket is left out;
                 note: read note text from FILE or standard input with -
  --section NAME show: print only named sections (repeatable)
  --tail N       show: header, sections, and last N journal entries; 0 prints all
  --head         show: header and status only
  --all          ls: include closed tickets

  --due          ls: show waits whose deadline passed or whose date is missing
  --json         ls: output JSON array with can_take, actors, and next_rank; next_rank uses --by or project master; show: ticket and journal JSON; next: top ticket JSON; checks: the counts as JSON
  --status S     ls: show only status S
  --slug PREFIX  ls: show only slugs starting with PREFIX (case-insensitive)
  --root DIR     ls/lint/archive: scan DIR and its first-level repositories
  ID of another project: git/ID, work/ID, NAME/ID, git/NAME/ID or work/NAME/ID.
  TK_NO_PARSE_CACHE=1 disables the ls parse cache.
  --note TEXT    review: add a review note to the journal; signal: what an open ticket gets (required, may have several lines)
  --check TEXT   done: describe independent verification (a missing check is reported)
  --doer NAME    done: specify the executor of an older ticket
  --glint-debt S done: link medium and low findings to an open ticket; .glint-baseline reports new findings.
                 A high or critical one needs an open ticket of its own: the refusal prints the line for its text
                 (not its journal); a ticket covers one finding, the ticket being closed none
                 done runs the plan, then graft gate when the project has .graft.yaml,
                 then glint -s low, in the worktree tk is called from (another project's ticket: in that
                 project). A red gate keeps the ticket open: stderr names
                 the failure and its output, $XDG_STATE_HOME/tk/gate/PROJECT-HASH-SLUG.log; the journal gets
                 "graft gate: fail". Ctrl+C or SIGTERM stops the gate's whole process group. The gate does not
                 run again for code that has passed: the last full gate of graft merge, install, release,
                 deploy, gate or an earlier done on this code was green, and nothing but docs/tasks and
                 docs/tasks-archive differs.
                 The done line gets the check that counted, or "graft gate: ok" and its time.
  --no-gate TEXT done: skip graft gate, only for a ticket without code edits (a question, an analysis);
                 TEXT is required and journaled as "гейт пропущен: TEXT".
  --why TEXT     reject/release/skip/unskip/repin: record the reason (a missing reason is reported)
  --despite TEXT new/start/transfer: 'NAME: WHY', go on with a draft the check returned; NAME is who decided so (the
                 project's master or the admin), not the author; who starts the work himself
                 is refused too, unless he is one of the two.
                 Taken only after the check returned this very draft
  --since D      checks: only the last D (default 7d; supports Go durations and d)
  --take         start: take a ticket assigned to another session
  --reopen       start: explicitly reopen a closed ticket
  --add TEXT     plan: add a named command to the ticket plan (required)
  --required     plan: the item cannot be skipped (tk skip refuses, exit 2), dropped from the plan or given another command; command syntax is checked with bash -n
  --repin TEXT   plan: replace a required command from another session; current and previous executors and pin authors are refused; the session and old/new commands are journaled
  --word REF     model: the line of a session's transcript, SESSION:LINE as tl prints it, where the user allows the model.
                 The line must be the user's own: typed, queued or an answer in a question window. The words of an
                 agent, a letter of another session, tool output, a sub-agent and a Codex transcript are refused.
                 So is a line with nothing but text the user pasted; beside typed words the journal marks it «[вставка]».
                 Whether the words allow this model tk does not judge: it prints them and the end of the agent's
                 message before them and journals both, secrets hidden. The grant is the header line «Модель: …» of an open
                 ticket in the main tree; a second grant of the same model replaces it. Then the text of the call names
                 the ticket in one line of its own, «Тикет: PROJECT/SLUG», which tk model prints; in a quote or a code
                 block it does not count
  --id ID        model: the model id for the provider, for callers that need more than the name
  --until TEXT   wait: time or condition to wait for (required)
  --older D      archive: closed tickets older than D (default 14d; supports Go durations and d)
  --timeout D    check, done: warn when each plan command has run this long, done: also graft gate (default 8m); keep waiting
                 Ctrl+C stops the current command and tk check/done.

Draft check: with $XDG_CONFIG_HOME/akit/draft-check.json {"command": [...], "roots": [...], "since": "RFC3339",
"timeout": "5m"} the command judges the draft of tk new, tk start and tk transfer called from a session, in ticket
folders under roots; tk guide tells the rules. The file is absent: nothing is checked.

show wraps lines longer than 150 characters at spaces (continuation indented
by two more spaces, ` + "```" + ` blocks as is); the ticket file keeps them whole.

Statuses: открыт, в работе, ждёт, на проверке, готово, отклонён.
Exit: 0 success, 1 not found or declined, 2 usage or I/O error, 5 the draft is returned for rework.
`
const (
	exitNone  = 1
	exitUsage = 2
	exitDraft = 5
	dirMode   = 0755
	fileMode  = 0644
)

var slugPrefixRE = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*-?$`)
var nameRE = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}._:@-]*$`)
var planNameRE = regexp.MustCompile(`^[a-z0-9-]+$`)

const mandatoryWhySince = "20261104-0000" // с этого штампа причина обязательна
const noVerification = "без проверки"

// planSkipRE — строка журнала, которую пишет tk skip (и прежняя форма без автора), целиком с начала:
// «пропущен:» внутри заметки или причины другого пункта пропуском не считается.
var planSkipRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} (?:план — \S+: )?пропущен: ([a-z0-9-]+) — (.*)$`)

// planUnskipRE — строка журнала tk unskip: пропуск пункта снят, пункт снова исполняется.
var planUnskipRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} план — \S+: возвращён: ([a-z0-9-]+) — (.*)$`)

// planAddRE — строка журнала tk plan --add; «обязательный» — с --required, тогда после имени — команда пункта.
var planAddRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} план — (\S+): добавлен (обязательный )?пункт ([a-z0-9-]+)(?:: (.+))?$`)
var planRepinRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} план — (\S+): перезакреплён обязательный пункт ([a-z0-9-]+): (.+) → (.+) — (.+)$`)

// journalActorRE takes the time and the author of a journal record: the name after the first « — », ended by «: »,
// « — » or the line end; tk done by another checker adds « (session S)», the session that wrote it.
var journalActorRE = regexp.MustCompile(`^- (\d{4}-\d{2}-\d{2} \d{2}:\d{2}) [^—]+? — (\S+?)(?: \(session (\S+)\))?(?:: | — |$)`)

var executorHistoryRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} (?:в работе|на проверке) — (\S+)(?:$| — )`)

// requiredMentionRE — запись «обязательный» где угодно в тексте, без привязки к строке: сверка с целыми строками
// журнала ловит запись, спрятанную склейкой или невидимым символом.
var requiredMentionRE = regexp.MustCompile(`план — \S+: (?:добавлен|перезакреплён) обязательный пункт ([a-z0-9-]+)`)

var errHelp = errors.New("help")
var errHelpJSON = errors.New("help-json")
var session = currentSession

// planTimeout — срок, после которого tk сообщает, что пункт плана идёт долго; ожидание продолжается.
var planTimeout = 8 * time.Minute

type options struct {
	cmd, id, prio, diff, title, by, note, check, doer, why, status, slug, root, until, text, glintDebt, baseRoot, mainRoot, add, repin, item, to, back, parent, estimate string
	timeNow                                                                                                                                                              time.Time
	all, due, json, required, take, reopen, journal, head, tailSet                                                                                                       bool
	older, timeout                                                                                                                                                       time.Duration
	tail                                                                                                                                                                 int
	sections, blocks, unblocks                                                                                                                                           []string
	hintFacts                                                                                                                                                            *timeHintFacts
	// noGate is the reason of tk done --no-gate; noGateSet tells an empty reason from an absent flag.
	noGate    string
	noGateSet bool
	since     time.Duration
	// despite is «NAME: WHY» of --despite; draftNote is the check's note for the journal of a new ticket; draftHash is
	// the statement a start or a transfer was let through with.
	despite, draftNote, draftHash string
	textPath                      string // the file of --text, whose content o.text becomes
	signal, signalNote            string // tk signal: the class of the ticket and the note for an open one
	model, modelID, word          string // of tk model
}

// planLimit — предел пункта плана: --timeout или умолчание.
func (o options) planLimit() time.Duration {
	if o.timeout > 0 {
		return o.timeout
	}
	return planTimeout
}

type task struct {
	path, slug, status, prio, diff, title, body string
	created, changed                            time.Time
	facts                                       *taskFacts
	waitIndex                                   *waitReferenceIndex
	// statusErr: the strict status parse failed and the status was taken leniently.
	statusErr bool
}

type taskFacts struct {
	Back, Why, Executor, Opener, Waits string            `json:",omitempty"`
	NoCheck, Journal                   bool              `json:",omitempty"`
	Checker, Check, CheckerSession     string            `json:",omitempty"`
	Plan                               []planJSON        `json:",omitempty"`
	Blocks, BlockedBy                  []string          `json:",omitempty"`
	Actors                             map[string]string `json:",omitempty"`
	RenamedFrom                        []string          `json:",omitempty"`
	ClosedBlockers                     []string          `json:",omitempty"` // blockers the journal records as closed since the last wait
	Unlinked                           []string          `json:",omitempty"` // blockers whose link the journal records as taken off since the last wait
	WaitedStamp, ClosedStamp           string            `json:",omitempty"` // the latest records of a wait and of a close
}

func factsFromBody(body string) *taskFacts {
	checker, check, checkerSession := completion(body)
	closedBlockers, unlinked := blockersGoneSinceWait(body)
	waited, closed := waitAndCloseStamps(body)
	return &taskFacts{
		Back: headerValue(body, requesterPrefix), Why: headerValue(body, whyPrefix),
		Executor: executor(body), Opener: opener(body), Waits: waiting(body),
		NoCheck: noCheck(body), Journal: journalFromBody(body),
		Checker: checker, Check: check, CheckerSession: checkerSession,
		Plan: planItems(body), Blocks: headerLinks(body, blocksPrefix),
		BlockedBy: headerLinks(body, blockedPrefix), Actors: journalActors(body), RenamedFrom: renamedFrom(body),
		ClosedBlockers: closedBlockers, Unlinked: unlinked,
		WaitedStamp: waited, ClosedStamp: closed,
	}
}

func renamedFrom(body string) []string {
	if !strings.Contains(body, " переименован — ") {
		return nil
	}
	var names []string
	for _, record := range journalLines(body) {
		if old, ok := taskstate.RenamedFrom(journalRecordHeader(record)); ok {
			names = append(names, old)
		}
	}
	return names
}

func journalFromBody(body string) bool {
	return headerValue(body, kindPrefix) == "журнал"
}

func factsForTask(t task) *taskFacts {
	if t.facts != nil {
		return t.facts
	}
	return factsFromBody(t.body)
}

func main() {
	if err := proc.BecomeChildSubreaper(); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		fmt.Fprintf(os.Stderr, "tk: enable child subreaper: %v\n", err)
		os.Exit(exitUsage)
	}
	cliout.Run("tk", exitUsage, func(stdout io.Writer) int { return runMain(os.Args[1:], time.Now(), stdout, os.Stderr) })
}

func runMain(args []string, now time.Time, out, errout io.Writer) int {
	args = commandAliases(args)
	o, e := parseArgs(args)
	if errors.Is(e, errHelp) {
		fmt.Fprint(out, helpText(args))
		return 0
	}
	if errors.Is(e, errHelpJSON) {
		if err := json.NewEncoder(out).Encode(struct {
			Tool string `json:"tool"`
			Help string `json:"help"`
		}{Tool: "tk", Help: usage}); err != nil {
			fmt.Fprintf(errout, "tk: print machine help: %v\n", err)
			return exitUsage
		}
		return 0
	}
	if e != nil {
		fmt.Fprintf(errout, "tk: %v\n%s", e, usageHint(args))
		return exitUsage
	}
	o.timeNow = now
	o.hintFacts = &timeHintFacts{}
	code := run(o, out, errout)
	if code == 0 {
		if hint := formatTimeHint(*o.hintFacts); hint != "" {
			fmt.Fprintln(errout, hint)
		}
	}
	return code
}

func recordAdvice(o options, advice string) {
	if o.hintFacts != nil {
		if o.hintFacts.advice != "" {
			o.hintFacts.advice += "; "
		}
		o.hintFacts.advice += advice
	}
}
func parseArgs(a []string) (options, error) {
	if len(a) == 0 {
		return options{}, errors.New("need a command")
	}
	for _, v := range a {
		if v == "--help-json" {
			return options{}, errHelpJSON
		}
		if v == "-h" || v == "--help" {
			return options{}, errHelp
		}
	}
	o := options{cmd: a[0], older: 14 * 24 * time.Hour}
	pos, err := parseOptions(a[1:], &o)
	if err != nil {
		return o, err
	}
	if o.timeout != 0 && o.cmd != "check" && o.cmd != "done" {
		return o, errors.New("--timeout is a flag of tk check and tk done")
	}

	if o.required && (o.cmd != "plan" || o.repin != "") {
		return o, errors.New("--required is a flag of tk plan --add")
	}
	if o.noGateSet && (strings.TrimSpace(o.noGate) == "" || o.cmd != "done") {
		return o, errors.New(noGateUsage)
	}
	if err := validateCommand(&o, pos); err != nil {
		return o, err
	}
	if err := validateOneLine(o); err != nil {
		return o, err
	}
	return o, nil
}

// validateOneLine — текст для строки журнала или заголовка должен быть однострочным.
func validateOneLine(o options) error {
	for _, f := range []struct{ flag, value string }{{"note", o.note}, {"--title", o.title}, {"--check", o.check}, {"--no-gate", o.noGate}, {"--why", o.why}, {"--back", o.back}, {"--until", o.until}, {"--add", o.add}, {"--repin", o.repin}, {"--despite", o.despite}} {
		if strings.ContainsFunc(f.value, notInLine) {
			return fmt.Errorf("%s must be one line", f.flag)
		}
	}
	return nil
}

type timeHintFacts struct {
	field, value, suspect, kind string
	advice                      string
	marked, header              bool
	deadline                    time.Time
	hasDeadline                 bool
}

func formatTimeHint(facts timeHintFacts) string {
	var hints []string
	if facts.advice != "" {
		hints = append(hints, facts.advice)
	}
	if facts.suspect == "" {
		return strings.Join(hints, "; ")
	}
	if facts.field == "--until" {
		mark := "строка журнала записана без пометки"
		if facts.marked {
			mark = "строка журнала дополнена пометкой «[время требует проверки]»"
		}
		deadline := "срок не распознан, tk ls --due покажет ожидание как требующее даты"
		if facts.hasDeadline {
			deadline = "срок распознан: " + facts.deadline.Format(time.RFC3339)
		}
		hints = append(hints, fmt.Sprintf("tk: «%s» в %s %s; %s, %s", facts.suspect, facts.field, facts.kind, mark, deadline))
		return strings.Join(hints, "; ")
	}
	if facts.header {
		hints = append(hints, fmt.Sprintf("tk: «%s» в %s %s; значение «Причина:» записано без пометки", facts.suspect, facts.field, facts.kind))
		return strings.Join(hints, "; ")
	}
	if facts.marked {
		hints = append(hints, fmt.Sprintf("tk: «%s» в %s %s; строка журнала дополнена пометкой «[время требует проверки]». Время записи — её метка, точное время можно взять из date", facts.suspect, facts.field, facts.kind))
	}
	return strings.Join(hints, "; ")
}

func journalTimeCandidate(o options, value string) (string, string) {
	if suspect, ok := timearg.GuessedTime(value); ok {
		return suspect, "похоже на угаданное время"
	}
	if suspect := futureApproxTime(value, o.by, o.timeNow); suspect != "" {
		return suspect, "похоже на время позже метки записи"
	}
	return "", ""
}

func recordTimeHint(o options, fact timeHintFacts) {
	if o.hintFacts != nil {
		*o.hintFacts = timeHintFacts{
			field: fact.field, value: fact.value, suspect: fact.suspect, kind: fact.kind, marked: fact.marked, header: fact.header,
			advice: o.hintFacts.advice, deadline: o.hintFacts.deadline, hasDeadline: o.hintFacts.hasDeadline,
		}
	}
}

func markedJournalText(o options, value string) string {
	return markedJournalTextFor(o, "note", value)
}

func markJournalText(o options, field, value string) (string, timeHintFacts) {
	suspect, kind := journalTimeCandidate(o, value)
	if suspect == "" {
		return value, timeHintFacts{}
	}
	fact := timeHintFacts{field: field, value: value, suspect: suspect, kind: kind, marked: true}
	return value + " [время требует проверки]", fact
}

func markedJournalTextFor(o options, field, value string) string {
	marked, fact := markJournalText(o, field, value)
	if fact.suspect != "" {
		recordTimeHint(o, fact)
	}
	return marked
}

func recordUnmarkedHeader(o options, value string) {
	suspect, kind := journalTimeCandidate(o, value)
	if suspect != "" {
		recordTimeHint(o, timeHintFacts{field: "--why", value: value, suspect: suspect, kind: kind, header: true})
	}
}

func markUntilText(value string) (string, timeHintFacts) {
	suspect, marked := timearg.GuessedTime(value)
	if !marked {
		suspect, marked = timearg.DatedGuessedTime(value)
	}
	if suspect == "" {
		suspect, _ = timearg.GuessedClock(value)
	}
	if suspect == "" {
		return value, timeHintFacts{}
	}
	fact := timeHintFacts{field: "--until", value: value, suspect: suspect, kind: "похоже на угаданное время", marked: marked}
	if marked {
		return value + " [время требует проверки]", fact
	}
	return value, fact
}

func markedGuessedTime(o options, value string) string {
	marked, fact := markUntilText(value)
	if fact.suspect != "" {
		recordTimeHint(o, fact)
	}
	return marked
}

func futureApproxTime(value, author string, now time.Time) string {
	if word, rest, ok := strings.Cut(strings.TrimLeft(value, " "), " "); ok && namesAuthor(strings.TrimRight(word, ",:"), author) {
		if suspect := futureApproxTime(rest, "", now); suspect != "" {
			return suspect
		}
	}
	found := approxTime.FindAllStringSubmatchIndex(value, -1)
	if ix := timearg.LeadingClockMatch(value); ix != nil && !timeRange.MatchString(strings.TrimLeft(timearg.NormalizeSpaces(value[ix[1]:]), " ")) {
		found = append(found, ix)
	}
	for _, ix := range found {
		if end := ix[1]; end < len(value) && value[end] >= '0' && value[end] <= '9' {
			continue
		}
		if futureTime("text", value, ix, now) != nil {
			return strings.TrimSpace(value[ix[0]:ix[1]])
		}
	}
	for _, ix := range timeOfFact.FindAllStringSubmatchIndex(value, -1) {
		after := value[ix[1]:]
		if day := dayAfterTime.FindStringSubmatch(after); day != nil && day[1] != now.Format("02.01") ||
			after != "" && after[0] >= '0' && after[0] <= '9' || timeRange.MatchString(strings.TrimLeft(timearg.NormalizeSpaces(after), " ")) {
			continue
		}
		// later than 15 minutes is a plan, not the time of a fact; futureTime lets one minute pass
		if futureTime("text", value, ix, now) != nil && futureTime("text", value, ix, now.Add(14*time.Minute)) == nil {
			return strings.TrimLeftFunc(value[ix[0]:ix[1]], func(r rune) bool { return !unicode.IsLetter(r) })
		}
	}
	return ""
}

// namesAuthor: слово называет автора заметки.
func namesAuthor(word, author string) bool {
	return author != "" && (strings.EqualFold(word, author) || author == "lead" && strings.EqualFold(word, "лид"))
}

// futureTime проверяет одно найденное время: группы ix — дата, час, минута.
func futureTime(flag, value string, ix []int, now time.Time) error {
	m := make([]string, 4)
	for g := range m {
		if ix[2*g] >= 0 {
			m[g] = value[ix[2*g]:ix[2*g+1]]
		}
	}
	if m[1] != "" && m[1] != now.Format("02.01") && m[1] != now.Format("2006-01-02") {
		return nil // время другого дня
	}
	h, err := strconv.Atoi(m[2])
	if err != nil {
		return fmt.Errorf("%s: hour %q: %w", flag, m[2], err)
	}
	mi, err := strconv.Atoi(m[3])
	if err != nil {
		return fmt.Errorf("%s: minute %q: %w", flag, m[3], err)
	}
	// По часам на стене, не по длительности: в день перевода часов сутки не 24 часа.
	const minutesPerHour, minutesPerDay = 60, 24 * 60
	ahead := ((h*minutesPerHour+mi-now.Hour()*minutesPerHour-now.Minute())%minutesPerDay + minutesPerDay) % minutesPerDay
	if ahead > 1 && ahead < minutesPerDay/2 {
		return fmt.Errorf("%s: %q is later than the entry time %s; the time of the entry is its journal stamp, write the exact time from date or drop it", flag, strings.TrimSpace(value[ix[0]:ix[1]]), now.Format("15:04"))
	}
	return nil
}

// approxTime — «~ЧЧ:ММ», приблизительное время в тексте, с датой перед ним, если она есть («31.10 ~03:00»).
var approxTime = regexp.MustCompile(`(?:(\d\d\.\d\d|\d{4}-\d\d-\d\d)\s+)?~\s?([01]\d|2[0-3]):([0-5]\d)`)

// timeOfFact — «на ЧЧ:ММ», время, на которое верен факт; в кавычках — чужие слова.
var timeOfFact = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}«"„])на\s+(?:(\d\d\.\d\d|\d{4}-\d\d-\d\d)\s+)?([01]\d|2[0-3]):([0-5]\d)`)

// dayAfterTime — дата после времени: «на 13:10 CET 08.12».
var dayAfterTime = regexp.MustCompile(`^\s*(?:[A-Z]{3,4}\s+)?(\d\d\.\d\d)(?:\D|$)`)

// timeRange — продолжение промежутка после времени: «-18:00», « – 18:00».
var timeRange = regexp.MustCompile(`^[-–—]\s*([01]?\d|2[0-3]):[0-5]\d(?:$|\D)`)
var waitClockRange = regexp.MustCompile(`^-([0-9]{1,2}):([0-9]{2})`)
var ambiguousRangeHour = regexp.MustCompile(`^-[0-9]{1,2}(?:$|[^0-9:]|:(?:$|[^0-9]))`)

func parseMultiValueOption(args []string, i *int, v string, o *options) error {
	if *i+1 == len(args) || strings.HasPrefix(args[*i+1], "--") || strings.TrimSpace(args[*i+1]) == "" {
		return fmt.Errorf("%s needs a value", v)
	}
	*i++
	switch v {
	case "--blocks":
		o.blocks = append(o.blocks, args[*i])
	case "--unblocks":
		o.unblocks = append(o.unblocks, args[*i])
	case "--section":
		o.sections = append(o.sections, args[*i])
	}
	return nil
}

func parseTailOption(args []string, i *int, o *options) error {
	if o.tailSet || *i+1 == len(args) {
		return errors.New("--tail needs one non-negative line count")
	}
	(*i)++
	n, err := strconv.Atoi(args[*i])
	if err != nil || n < 0 {
		return errors.New("--tail needs one non-negative line count")
	}
	o.tail, o.tailSet = n, true
	return nil
}

// parseNoGateOption reads --no-gate TEXT; an empty TEXT is caught after parsing, with the command known.
func parseNoGateOption(args []string, i *int, o *options) error {
	if o.noGateSet || *i+1 == len(args) || strings.HasPrefix(args[*i+1], "--") {
		return errors.New(noGateUsage)
	}
	(*i)++
	o.noGate, o.noGateSet = args[*i], true
	return nil
}

// ownParsers — options with their own value rules.
var ownParsers = map[string]func([]string, *int, *options) error{"--tail": parseTailOption, "--no-gate": parseNoGateOption, "--estimate": parseEstimateOption, "--since": parseSinceOption, "--older": parseDurationOption, "--timeout": parseDurationOption}

func parseDurationOption(args []string, i *int, o *options) error {
	name := args[*i]
	if *i+1 == len(args) {
		return fmt.Errorf("%s needs a value", name)
	}
	*i++
	d, err := duration(args[*i])
	switch {
	case err != nil:
		return err
	case name == "--older":
		o.older = d
	case d <= 0:
		return errors.New("--timeout must be positive")
	default:
		o.timeout = d
	}
	return nil
}

func parseOptions(args []string, o *options) ([]string, error) {
	values := map[string]*string{"--prio": &o.prio, "--diff": &o.diff, "--to": &o.to, "--back": &o.back, "--title": &o.title, "--by": &o.by, "--note": &o.note, "--check": &o.check, "--doer": &o.doer, "--why": &o.why, "--status": &o.status, "--slug": &o.slug, "--root": &o.root, "--until": &o.until, "--text": &o.text, "--glint-debt": &o.glintDebt, "--add": &o.add, "--repin": &o.repin, "--parent": &o.parent, "--despite": &o.despite, "--word": &o.word, "--id": &o.modelID}
	flags := map[string]func(){"--all": func() { o.all = true }, "--due": func() { o.due = true }, "--json": func() { o.json = true }, "--required": func() { o.required = true }, "--take": func() { o.take = true }, "--reopen": func() { o.reopen = true }, "--journal": func() { o.journal = true }, "--head": func() { o.head = true }}
	var pos []string
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		v := args[i]
		if v == "--blocks" || v == "--unblocks" || v == "--section" {
			if err := parseMultiValueOption(args, &i, v, o); err != nil {
				return nil, err
			}
			continue
		}
		if set, ok := flags[v]; ok {
			set()
			continue
		}
		if parse, ok := ownParsers[v]; ok {
			if err := parse(args, &i, o); err != nil {
				return nil, err
			}
			continue
		}
		if p, ok := values[v]; ok {
			if seen[v] || i+1 == len(args) || strings.HasPrefix(args[i+1], "--") {
				return nil, fmt.Errorf("%s needs one value", v)
			}
			seen[v] = true
			i++
			*p = args[i]
			continue
		}
		if strings.HasPrefix(v, "-") {
			return nil, fmt.Errorf("unknown flag %s", v)
		}
		pos = append(pos, v)
	}
	return pos, nil
}

func validateCommand(o *options, pos []string) error {
	switch o.cmd {
	case "signal":
		return validateSignal(o, pos)
	}
	if err := validateCommandFlags(o); err != nil {
		return err
	}
	switch o.cmd {
	case "plan":
		return validatePlanCommand(o, pos)
	case "skip", "unskip":
		return validateSkipCommand(o, pos)
	case "check":
		return validateCheckCommand(o, pos)
	case "note":
		return validateNoteCommand(o, pos)
	case "transfer":
		return validateTransfer(o, pos)
	case "model":
		return validateModel(o, pos)
	default:
		return validateSimpleCommand(o, pos)
	}
}

func validateCommandFlags(o *options) error {
	checks := []func(*options) error{validateTakeFlag, validateReopenFlag, validateDestinationFlags, validateJournalFlag, validateTextFlag, validatePriorityFlags, validateWhyFlag, validateJSONFlag, validateDraftFlags, validateModelFlags}
	for _, check := range checks {
		if err := check(o); err != nil {
			return err
		}
	}
	if (len(o.blocks) > 0 && o.cmd != "new" && o.cmd != "set") || (len(o.unblocks) > 0 && o.cmd != "set") {
		return errors.New("--blocks is for new/set; --unblocks is for set")
	}
	return nil
}

func validateTakeFlag(o *options) error {
	if o.take && o.cmd != "start" {
		return errors.New("--take: flag only for start")
	}
	return nil
}

func validateReopenFlag(o *options) error {
	if o.reopen && o.cmd != "start" {
		return errors.New("--reopen: flag only for start")
	}
	return nil
}

func validateDestinationFlags(o *options) error {
	if o.to != "" && o.cmd != "new" {
		return errors.New("--to: flag only for new")
	}
	if o.back != "" && o.cmd != "new" && o.cmd != "set" {
		return errors.New("--back: flag only for new or set")
	}
	if o.title != "" && o.cmd != "new" && o.cmd != "set" {
		return errors.New("--title: flag only for new or set")
	}
	return nil
}

func validateTextFlag(o *options) error {
	if o.text != "" && o.cmd != "new" && o.cmd != "set" && o.cmd != "note" {
		return errors.New("--text: flag only for new, set, or note")
	}
	return nil
}

func validateJournalFlag(o *options) error {
	if o.journal && o.cmd != "new" && o.cmd != "set" {
		return errors.New("--journal: flag only for new or set")
	}
	if o.parent != "" && o.cmd != "transfer" {
		return errors.New("--parent: flag only for transfer")
	}
	if o.estimate != "" && o.cmd != "transfer" {
		return errors.New("--estimate: flag only for transfer")
	}
	return nil
}

func validatePriorityFlags(o *options) error {
	if (o.prio != "" || o.diff != "") && o.cmd != "new" && o.cmd != "set" && o.cmd != "start" {
		return errors.New("--prio/--diff: flag only for new, set, or start")
	}
	return nil
}

func validateWhyFlag(o *options) error {
	if o.why == "" || o.cmd == "new" || o.cmd == "set" || o.cmd == "start" || o.cmd == "reject" || o.cmd == "release" || o.cmd == "skip" || o.cmd == "unskip" || o.cmd == "plan" && o.repin != "" {
		return nil
	}
	return errors.New("--why: flag only for new, set, start, reject, release, skip, unskip, or plan --repin")
}

func validateShowFlags(o *options) error {
	if (len(o.sections) > 0 || o.tailSet || o.head) && o.cmd != "show" {
		return errors.New("--section/--tail/--head: flag only for show")
	}
	if o.cmd != "show" {
		return nil
	}
	if (o.head && (o.tailSet || len(o.sections) > 0)) || (o.tailSet && len(o.sections) > 0) {
		return errors.New("show accepts only one of --head, --tail, or --section")
	}
	if o.json && (o.head || o.tailSet || len(o.sections) > 0) {
		return errors.New("--json cannot be combined with --head, --tail, or --section")
	}
	return nil
}

func validateJSONFlag(o *options) error {
	if err := validateShowFlags(o); err != nil {
		return err
	}
	if o.json && o.cmd != "ls" && o.cmd != "show" && o.cmd != "next" && o.cmd != "external" && o.cmd != "checks" {
		return errors.New("--json: flag only for ls, show, next, external, or checks")
	}
	return nil
}

func validateNoteCommand(o *options, pos []string) error {
	if o.text != "" && len(pos) > 1 {
		return errors.New("note accepts either TEXT or --text FILE|-; use one form")
	}
	if o.text == "" && len(pos) != 2 {
		return errors.New("note needs a ticket ID and text")
	}
	if o.text != "" && len(pos) != 1 {
		return errors.New("note needs a ticket ID and text (TEXT or --text FILE|-)")
	}
	if !ticketref.Valid(pos[0]) {
		return errors.New("ID is the ticket slug (e.g. graft-hooks) or its file name")
	}
	o.id = pos[0]
	if o.text == "" {
		o.note = pos[1]
		if strings.TrimSpace(o.note) == "" {
			return errors.New("note text must not be empty")
		}
	}
	return validateActorFlag(o)
}

var estimatePattern = regexp.MustCompile(`^[1-9][0-9]*[wdhm]( [1-9][0-9]*[wdhm])*$`)

func parseEstimateOption(args []string, i *int, o *options) error {
	if o.estimate != "" || *i+1 == len(args) {
		return errors.New("--estimate needs one value")
	}
	*i++
	if !estimatePattern.MatchString(args[*i]) {
		return fmt.Errorf("--estimate takes a time such as 2h or \"1d 4h\"; got %q", args[*i])
	}
	o.estimate = args[*i]
	return nil
}

func validateTransfer(o *options, pos []string) error {
	if len(pos) != 1 || !ticketref.ValidID(pos[0]) {
		return errors.New("transfer needs a ticket ID")
	}
	if o.estimate == "" {
		return errors.New("transfer needs --estimate with the time estimate of the new item, such as 2h or \"1d 4h\"")
	}
	o.id = pos[0]
	return validateActorFlag(o)
}

func validateSimpleCommand(o *options, pos []string) error {
	if o.cmd == "wait" {
		var err error
		if pos, err = joinWaitText(o, pos); err != nil {
			return err
		}
	}
	if len(pos) > 1 {
		return errors.New("too many arguments")
	}
	if len(pos) == 1 {
		o.id = pos[0]
	}
	switch o.cmd {
	case "guide", "checks":
		if len(pos) != 0 {
			return fmt.Errorf("%s takes no arguments", o.cmd)
		}
		return nil
	case "new":
		return validateNew(o, pos)
	case "ls":
		return validateList(o, pos)
	case "start", "wait", "review", "done", "reject", "release", "show", "set":
		return validateTicketAction(o, pos)
	case "next":
		if len(pos) != 0 {
			return errors.New("next takes no id")
		}
		return validateActorFlag(o)
	case "external":
		if len(pos) != 0 {
			return errors.New("external takes no id")
		}
		if !o.json {
			return errors.New("external: --json is required")
		}
		return nil
	case "lint":
		if len(pos) > 0 {
			return errors.New("lint takes no id")
		}
		return nil
	case "archive":
		if len(pos) > 0 {
			return errors.New("archive takes no id")
		}
		return nil
	default:
		return fmt.Errorf("unknown command %q", o.cmd)
	}
}

func validatePlanCommand(o *options, pos []string) error {
	if len(pos) != 1 || !ticketref.Valid(pos[0]) {
		return errors.New("plan needs a ticket ID")
	}
	o.id = pos[0]
	if (o.add == "") == (o.repin == "") {
		return errors.New("plan requires exactly one of --add or --repin")
	}
	value := o.add
	if o.repin != "" {
		value = o.repin
	}
	if _, _, err := splitPlanItem(value); err != nil {
		return err
	}
	return validateActorFlag(o)
}

func validateSkipCommand(o *options, pos []string) error {
	if len(pos) != 2 || !ticketref.Valid(pos[0]) {
		return fmt.Errorf("%s needs a ticket ID and plan name", o.cmd)
	}
	o.id, o.item = pos[0], pos[1]
	if !planNameRE.MatchString(o.item) {
		return fmt.Errorf("%s needs a valid plan name", o.cmd)
	}
	return validateActorFlag(o)
}

func validateCheckCommand(o *options, pos []string) error {
	if len(pos) != 1 || !ticketref.ValidID(pos[0]) {
		return errors.New("check needs a ticket ID")
	}
	o.id = pos[0]
	return nil
}

func validateActorFlag(o *options) error {
	if o.by != "" && !nameRE.MatchString(o.by) {
		return errors.New("--by must be a name without spaces; use --by NAME")
	}
	return nil
}

func validateNew(o *options, pos []string) error {
	if len(pos) != 1 || !ticketref.ValidSlug(o.id) {
		return errors.New("new needs a lowercase slug")
	}
	if o.prio == "" {
		o.prio = "MED"
	}
	o.prio = normalizePrio(o.prio)
	if !validPrio(o.prio) {
		return errors.New("--prio must be CRIT, HIGH, MED, MEDIUM, or LOW")
	}
	if !validDiff(o.diff) {
		return errors.New("--diff must be DO, HUNT, or ARCH")
	}
	if o.by != "" && !nameRE.MatchString(o.by) {
		return errors.New("--by must be a name without spaces; use --by NAME")
	}
	if o.back != "" && !nameRE.MatchString(o.back) {
		return errors.New("--back must be a name without spaces; use --back NAME")
	}
	return nil
}

func validateList(o *options, pos []string) error {
	if len(pos) > 0 {
		return errors.New("ls takes no id")
	}
	if o.status != "" && !taskstate.ValidStatus(o.status) {
		return fmt.Errorf("unknown status %q", o.status)
	}
	if o.by != "" && !nameRE.MatchString(o.by) {
		return errors.New("--by must be a name without spaces; use --by NAME")
	}
	if o.slug != "" && !slugPrefixRE.MatchString(strings.ToLower(o.slug)) {
		return errors.New("--slug must be a lowercase slug prefix")
	}
	return nil
}

func validateTicketAction(o *options, pos []string) error {
	valid := ticketref.Valid(o.id)
	jiraUnblock := o.cmd == "set" && jiraKeyRE.MatchString(o.id) && len(o.unblocks) > 0
	if jiraUnblock {
		valid = true
		if o.prio != "" || o.diff != "" || o.why != "" || o.title != "" || o.back != "" || o.text != "" || o.journal || len(o.blocks) > 0 {
			return errors.New("a Jira key can only be used with --unblocks")
		}
	}
	if len(pos) != 1 || !valid {
		return errors.New("ID is the ticket slug (e.g. graft-hooks) or its file name")
	}
	if err := validateActionIdentity(o); err != nil {
		return err
	}
	return validateActionOptions(o)
}

func validateActionIdentity(o *options) error {
	if o.by != "" && !nameRE.MatchString(o.by) {
		return errors.New("--by must be a name without spaces; use --by NAME")
	}
	if o.back != "" && !nameRE.MatchString(o.back) {
		return errors.New("--back must be a name without spaces; use --back NAME")
	}
	if o.title != "" && strings.TrimSpace(o.title) == "" {
		return errors.New("--title must not be empty")
	}
	if o.doer != "" && !nameRE.MatchString(o.doer) {
		return errors.New("--doer must be a name without spaces; use --doer NAME")
	}
	if o.glintDebt != "" && (!ticketref.ValidSlug(o.glintDebt) || o.cmd != "done") {
		return errors.New("--glint-debt needs a ticket slug and is only valid for done")
	}

	if o.cmd == "wait" && o.until == "" {
		return errors.New("wait requires --until")
	}
	return nil
}

func validateActionOptions(o *options) error {
	if o.cmd == "set" || o.cmd == "start" {
		if err := validatePriorityOptions(o); err != nil {
			return err
		}
	}

	return nil
}

func validatePriorityOptions(o *options) error {
	if o.prio != "" {
		o.prio = normalizePrio(o.prio)
		if !validPrio(o.prio) {
			return errors.New("--prio must be CRIT, HIGH, MED, MEDIUM, or LOW")
		}
	}
	if !validDiff(o.diff) {
		return errors.New("--diff must be DO, HUNT, or ARCH")
	}
	if o.cmd == "set" && o.prio == "" && o.diff == "" && o.why == "" && o.title == "" && o.back == "" && o.text == "" && !o.journal && len(o.blocks) == 0 && len(o.unblocks) == 0 {
		return errors.New("set needs a field to change")
	}
	return nil
}
func normalizePrio(p string) string {
	if p == "MEDIUM" {
		return "MED"
	}
	return p
}
func validPrio(p string) bool { return p == "CRIT" || p == "HIGH" || p == "MED" || p == "LOW" }

func requiresWhyForPromotion(oldPrio, newPrio string) bool {
	newPrio = normalizePrio(newPrio)
	if newPrio != "CRIT" && newPrio != "HIGH" {
		return false
	}
	return prioRank(newPrio) < prioRank(oldPrio)
}

func prioRank(prio string) int {
	switch normalizePrio(prio) {
	case "CRIT":
		return 0
	case "HIGH":
		return 1
	case "MED":
		return 2
	default:
		return 3
	}
}
func validDiff(d string) bool { return d == "" || d == "DO" || d == "HUNT" || d == "ARCH" }
func duration(s string) (time.Duration, error) {
	if before, ok := strings.CutSuffix(s, "d"); ok {
		n, e := strconv.ParseFloat(before, 64)
		if e != nil || n < 0 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(n * float64(24*time.Hour)), nil
	}
	d, e := time.ParseDuration(s)
	if e != nil || d < 0 {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return d, nil
}

// runWithoutTickets runs the commands that need neither a session nor a ticket folder.
func runWithoutTickets(o options, out, errout io.Writer) (int, bool) {
	switch o.cmd {
	case "guide":
		fmt.Fprint(out, guideText)
		return 0, true
	case "checks":
		return printChecks(o, out, errout), true
	default:
		return 0, false
	}
}

func run(o options, out, errout io.Writer) int {
	if code, handled := runWithoutTickets(o, out, errout); handled {
		return code
	}
	if code := prepareActor(&o, errout); code != 0 {
		return code
	}
	if code := readTicketText(&o, errout); code != 0 {
		return code
	}
	if (o.cmd == "ls" || o.cmd == "lint" || o.cmd == "archive") && o.root != "" {
		return runRootScan(o, out, errout)
	}
	caller, err := enterReferredProject(&o)
	if err != nil {
		return fail(errout, err)
	}
	root, dir, main, found, err := resolveTaskBase()
	if err != nil {
		return fail(errout, err)
	}
	if o.cmd == "external" {
		return externalAtBase(root, main, found, out, errout)
	}
	if !found && o.cmd != "new" {
		fmt.Fprintln(errout, "tk: no docs/tasks here or above up to $HOME")
		return exitNone
	}
	if !found {
		root, err = os.Getwd()
		if err != nil {
			return fail(errout, fmt.Errorf("get current directory: %w", err))
		}
		dir = filepath.Join(root, "docs/tasks")
	}
	// Дерево кода (glint, команды плана) остаётся текущим, а тикеты, которые
	// основное дерево не отслеживает, общие для всех его worktree.
	o.baseRoot = root
	o.mainRoot = main
	if caller != "" {
		if tree, err := treeOfSameRepository(caller, root); err != nil {
			return fail(errout, err)
		} else if tree != "" {
			o.baseRoot = tree
		}
	}
	if shared, err := sharedTaskRoot(root, main); err != nil {
		return fail(errout, err)
	} else if shared != "" {
		root, dir = shared, filepath.Join(shared, "docs/tasks")
	}
	return runAtBase(root, dir, o, out, errout)
}

// enterReferredProject goes to the project of a full reference in o.id and leaves the ticket's ID there; caller is
// where done was called from, empty otherwise. show reads a ticket of another repository by its path, the archive too.
func enterReferredProject(o *options) (caller string, err error) {
	if !strings.Contains(o.id, "/") || o.cmd == "show" && strings.Count(o.id, "/") >= 2 {
		return "", nil
	}
	if o.cmd == "done" {
		if caller, err = os.Getwd(); err != nil {
			return "", fmt.Errorf("get current directory: %w", err)
		}
	}
	o.id, err = enterProject(o.id)
	return caller, err
}

// treeOfSameRepository returns the worktree dir is in when it belongs to the repository of root, a bare one too;
// otherwise it is empty. A full reference to the caller's own project names the ticket, not the code: the work under
// check is in the worktree the command was called from.
func treeOfSameRepository(dir, root string) (string, error) {
	common, err := pressure.RushCommonDir(dir)
	if errors.Is(err, pressure.ErrNotRepository) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if own, err := pressure.RushCommonDir(root); errors.Is(err, pressure.ErrNotRepository) || err == nil && own != common {
		return "", nil
	} else if err != nil {
		return "", err
	}
	b, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("git worktree of %s: %w", dir, err)
	}
	return strings.TrimSuffix(string(b), "\n"), nil
}

// enterProject goes to the project a ticket reference names and returns the ticket's ID: the command is the one given
// there, but for the file of --text, read before from where the caller is.
func enterProject(ref string) (string, error) {
	project, id, err := ticketref.Resolve(ref)
	if err != nil {
		return "", err
	}
	return id, os.Chdir(project)
}

const guideText = `Зависимости
  tk new A --blocks B или tk set A --blocks B — A блокирует B;
  tk set A --unblocks B снимает связь A → B. Флаги можно повторять.
  После tk transfer связь снимается так: tk set ABC-123 --unblocks B.
  Условие ожидания считается наступившим, если закрытие явно указанного тикета записано позже записи «ждёт».
  Ссылка: slug в этом проекте; home/slug, git/slug или work/slug — корневые задачи;
  ИМЯ/slug (проект с таким именем в git или work), git/ИМЯ/slug или work/ИМЯ/slug.
  Если A ниже B по приоритету, связь поднимет A до уровня B; B не меняется.
  tk ls помечает заблокированный тикет и показывает команду снятия для Jira;
  tk show показывает свою сторону связи
  у каждого тикета: «Блокирует» или «Заблокирован». В tk next блокеры влияют
  на порядок только внутри группы приоритета; заблокированные задачи остаются
  в выдаче, и задача с более высоким приоритетом может идти первой.

Ожидание
  tk check и tk done ждут выполнения пунктов плана без верхнего предела.
  --timeout задаёт срок предупреждения в stderr; команда продолжает работу. Если команда зависла,
  нажмите Ctrl+C: tk остановит её группу процессов и завершит текущий check/done.
  tk done в проекте с .graft.yaml после плана запускает graft gate, затем glint —
  в том рабочем дереве, откуда вызван; по тикету другого проекта — в том проекте.
  Уже проверенный код гейт второй раз не проходит: tk done засчитывает любой зелёный гейт graft
  (merge, install, release, deploy, gate, прошлый tk done), если его коммит отличается от HEAD
  только файлами docs/tasks и docs/tasks-archive, а более поздний гейт того же кода не упал. Коммит берётся из журнала
  graft, трёх его последних файлов. Коммит с кодом после гейта, незакоммиченная правка и новый
  файл — гейт идёт.
  Очередь машины — не ошибка: tk done ждёт гейт так же без предела
  и коротко повторяет в stderr строку graft о том, чего тот ждёт, когда меняется суть ожидания.
  Ctrl+C или SIGTERM останавливает всю группу процессов гейта. Красный гейт оставляет тикет
  открытым: в stderr итог и файл с выводом гейта $XDG_STATE_HOME/tk/gate/ПРОЕКТ-ХЕШ-SLUG.log,
  в журнале — запись «graft gate: fail». Строка «готово» получает засчитанную проверку
  («graft gate: зачтён graft merge, КОММИТ, ВРЕМЯ») или «graft gate: ok» и время гейта.
  Пропустить гейт на непроверенном коде можно только явно и только
  у тикета без правки кода (вопрос, разбор): tk done ID --no-gate TEXT, причина обязательна,
  в журнал пишется «гейт пропущен: TEXT».
  tk wait ID --until "ГГГГ-ММ-ДД ЧЧ:ММ: чего ждём" переводит задачу в «ждёт».
  Другие формы даты: ДД.ММ[ ЧЧ:ММ[:СС]] и ГГГГ-ММ-ДД[ ЧЧ:ММ[:СС]];
  прошедший день в ДД.ММ переносится на следующий год. ISO с T принимается
  со смещением или без него; T можно писать и после ДД.ММ. RFC3339 принимается
  с целыми секундами; дробные секунды дают ошибку. Без зоны время местное;
  Z, UTC и GMT задают UTC, CET —
  +01:00, CEST — +02:00. Числовые смещения до ±14:00 слитно допускают +Ч,
  +ЧЧ, +ЧЧММ, +Ч:ММ и +ЧЧ:ММ; через пробел — +ЧЧ, +ЧЧММ, +Ч:ММ и +ЧЧ:ММ.
  Например, 07:30+3 означает +03:00. UTC/GMT со смещением пишутся слитно;
  пробел перед смещением после UTC/GMT даёт ошибку. Неизвестный слитный
  суффикс и неподдерживаемая прописная аббревиатура зоны дают ошибку.
  После пробела +Ч без минут — текст; строчные и смешанные слова и обычные
  слова со слэшем тоже остаются текстом. Зоны можно обрамлять (), [], кавычками
  или «ёлочками».
  Слитный диапазон ЧЧ:ММ-ЧЧ:ММ, например 10:00-11:00, читается по правилам
  его начала; всё до и после него обрабатывается как у одиночного времени.
  Зона или смещение у конца диапазона относится ко всему диапазону.
  Слитное тире после времени (10:00–11:00, 10:00—11:00) даёт ошибку;
  тире через пробелы (10:00 - 11:00) остаётся текстом после времени.
  Слитное -12 без минут неоднозначно: укажите смещение -05:00 или
  диапазон 10:00-12:00.
  «МСК» и «мск» в любом регистре дают ошибку. Ошибку также дают имена зон из
  областей Africa, America, Antarctica, Arctic, Asia, Atlantic, Australia,
  Europe, Indian, Pacific, Etc, US, Canada, Mexico, Brazil и Chile.
  Нераспознанное время, невозможная дата и относительное «2h» не принимаются
  новым tk wait. Старые ожидания без срока видны в tk ls --due с пометкой
  «требует даты». Когда срок наступил или закрыт названный тикет/блокер,
  tk next выдаёт задачу и называет, что сработало: срок или закрытый тикет.
  Остальной текст условия tk не проверяет. tk ls --due показывает ожидания
  с наступившим сроком.
  tk done и tk reject блокера и tk set --unblocks убирают связь у ждущей задачи.
  Без открытых блокеров задача сразу попадает в tk next, даже если срок впереди.
  Другой открытый блокер, в том числе перенесённый, держит её дальше; блокер,
  открытый заново, — до закрытия или --unblocks, а если его потом перенесли, —
  до tk set КЛЮЧ --unblocks.
  tk start ID снимает ожидание; закрытый тикет требует явного tk start ID --reopen.
  Переоткрытие записывается в журнал; остальные переходы по закрытому тикету отказывают.

Архив
  tk done и tk reject уводят в архив тикеты своего проекта, закрытые больше 35 дней назад:
  docs/tasks-archive, а где docs/tasks — ссылка на хранилище, папка archive внутри него. Перенос
  закоммить вместе с закрытием; если docs/tasks — обычная папка в .gitignore, впиши туда
  и docs/tasks-archive.
  Ссылки на тикет находят его и там, читает его tk show git/ИМЯ/slug, а корневой открой по пути
  из ответа tk show. Тикет, чьё имя в архиве уже занято, остаётся на месте, stderr его называет.

Проверка черновика
  Идёт, когда есть настройка ~/.config/akit/draft-check.json, а tk вызван из сессии: команда
  из настройки читает постановку и отвечает «публиковать», «исправить» или «вопрос».
  Журналы, пустые заготовки и папки тикетов вне корней настройки не проверяются.
  Исправить: tk new не создаёт тикет, tk start его не начинает, tk transfer не переносит; код выхода 5,
  в stderr — замечания. Черновик tk new лежит в $XDG_STATE_HOME/tk/drafts 30 дней, путь назван в ответе:
  поправь этот файл и повтори команду с --text ФАЙЛ; заголовок меняет --title. Файл, изменённый во время проверки, остаётся.
  У готового тикета выходов три: tk set ID --text FILE, tk reject ID --why TEXT, --despite.
  Не согласен — решает мастер проекта, а если автор он сам — админ; его решение передаёт
  --despite "ИМЯ: причина", и только после ответа «исправить» на этот же черновик. Кто сам начинает работу
  (tk start), себя назвать не может, если он не мастер проекта. Правка любого раздела,
  заголовка или причины снимает «исправить»: черновик проверят заново.
  Вопрос: тикет создан, вопрос записан в журнал. Отнеси его, кому сказано; пункты, которые его ждут,
  не делай до ответа. Ответ — tk note ID "ответ: …", с двоеточием, на все вопросы сразу; без него tk start повторяет вопрос,
  а tk transfer отказывает.
  tk start проверяет тикет без пометки о проверке и тот, чью постановку с тех пор изменили (План и журнал
  не в счёт); начатую работу не останавливает. CRIT не ждёт: итог дописывается в журнал.
  Проверяющий не ответил или вызов прервали — работа идёт, в журнале пометка «не проверена» с причиной.
  tk checks — сколько черновиков проверено, с каким ответом и что вышло без проверки.
`

// externalAtBase needs no ticket folder: a project without docs/tasks can have
// a source. Worktrees read it for the main tree, as tk next does.
func externalAtBase(root, main string, found bool, out, errout io.Writer) int {
	project := root
	if main != "" {
		project = main
	}
	if !found {
		cwd, err := os.Getwd()
		if err != nil {
			return fail(errout, fmt.Errorf("get current directory: %w", err))
		}
		project = cwd
	}
	return listExternal(project, out, errout)
}

func runRootScan(o options, out, errout io.Writer) int {
	if o.cmd == "ls" {
		return list("", o, out, errout)
	}
	if o.cmd == "lint" {
		return lint("", o.root, out, errout)
	}
	return archive("", "", o, out, errout)
}

func runAtBase(root, dir string, o options, out, errout io.Writer) int {
	if o.baseRoot == "" {
		o.baseRoot = root
	}
	if code, handled := runBaseCommand(root, dir, o, out, errout); handled {
		return code
	}
	return runWithDraftCheck(dir, o, errout, func(o options) int { return runLockedCommand(root, dir, o, out, errout) })
}

func runBaseCommand(root, dir string, o options, out, errout io.Writer) (int, bool) {
	switch o.cmd {
	case "guide":
		fmt.Fprint(out, guideText)
		return 0, true
	case "new":
		return createAtBase(root, dir, o, out, errout), true
	case "ls":
		return list(root, o, out, errout), true
	case "lint":
		return lint(root, "", out, errout), true
	case "archive":
		return archive(root, dir, o, out, errout), true
	case "next":
		return nextTask(root, o.mainRoot, dir, o, out, errout), true
	case "model":
		return grantModel(root, o, out, errout), true
	default:
		return 0, false
	}
}

func createAtBase(root, dir string, o options, out, errout io.Writer) int {
	main := o.mainRoot
	if o.to != "" {
		target, err := destinationProject(o.to)
		if err != nil {
			return fail(errout, err)
		}
		if root, main, err = gitroot.MainProject(filepath.Clean(target)); err != nil {
			return fail(errout, err)
		}
		dir = filepath.Join(root, "docs/tasks")
	} else if main != "" && o.baseRoot != "" {
		shared, err := sharedTaskRoot(o.baseRoot, main)
		if err != nil {
			return fail(errout, err)
		}
		if shared != "" {
			root, dir = shared, filepath.Join(shared, "docs/tasks")
		}
	}
	project, err := createProject(root, main, o, errout)
	if err != nil {
		return fail(errout, err)
	}
	if project != root {
		if root, main, err = gitroot.MainProject(project); err != nil {
			return fail(errout, err)
		}
		dir = filepath.Join(root, "docs/tasks")
		o.to = project // the path from here is not the path from the project: print it whole
	}
	if code := validateNewBlockTargets(root, main, o, errout); code != 0 {
		return code
	}
	if answered, code := signalOpen(dir, &o, out, errout); answered {
		return code
	}
	if err := prepareTaskDirectory(root, main); err != nil {
		return fail(errout, err)
	}
	// Said before the check: a returned draft goes to the author without these fields.
	if body, _, err := newTicketBody(o, time.Now()); err == nil {
		warnUnwrittenFields(o.text, errout, body)
	}
	return createWithDraftCheck(dir, main, o, out, errout, func(o options) (string, int) { return createAtBaseTask(root, dir, main, o, out, errout) })
}

func createProject(root, main string, o options, errout io.Writer) (string, error) {
	if o.to != "" {
		return projectForNew(o.to, root, errout)
	}
	if main != "" && main != root { // a linked worktree: its folder name says nothing of the project
		return root, nil
	}
	return newTicketProject(root, errout)
}

func validateNewBlockTargets(root, main string, o options, errout io.Writer) int {
	for _, ref := range o.blocks {
		probe := o
		probe.baseRoot = root
		probe.mainRoot = main
		target, err := resolveBlockTarget(probe, ref)
		if err != nil {
			return fail(errout, err)
		}
		if taskstate.ClosedStatus(target.status) {
			return fail(errout, fmt.Errorf("target %s is closed", ref))
		}
		target.ref, err = ticketRef(root, target.root, target.id)
		if err != nil {
			return fail(errout, err)
		}
		if _, err = ticketRef(target.root, root, o.id); err != nil {
			return fail(errout, err)
		}
	}
	return 0
}

// createAtBaseTask tells the name of the ticket it has made: there is one also when only its links have failed.
func createAtBaseTask(root, dir, main string, o options, out, errout io.Writer) (slug string, code int) {
	blocks := o.blocks
	o.blocks = nil
	if len(blocks) == 0 {
		return create(root, dir, o, out, errout)
	}
	// The name and the hint wait for the links: a link can raise the new ticket and rename it.
	var createdErr bytes.Buffer
	if slug, code = create(root, dir, o, io.Discard, &createdErr); code != 0 {
		_, _ = createdErr.WriteTo(errout)
		return slug, code
	}
	t, err := find(dir, o.id)
	if err != nil {
		return slug, fail(errout, err)
	}
	o.blocks = blocks
	o.baseRoot = root
	o.mainRoot = main
	return slug, finishCreateAtBase(root, dir, t, o, out, errout, blocks)
}

func finishCreateAtBase(root, dir string, t task, o options, out, errout io.Writer, blocks []string) int {
	var relationOutput bytes.Buffer
	code := attachBlocks(t, o, &relationOutput, errout, blocks)
	fresh, err := readTaskLocked(dir, o.id)
	if err != nil {
		return fail(errout, err)
	}
	createdPath := relative(root, fresh.path)
	if o.to != "" {
		createdPath, err = filepath.Abs(fresh.path)
		if err != nil {
			return fail(errout, err)
		}
	}
	fmt.Fprintln(out, createdPath)
	if code == 0 {
		fmt.Fprintln(errout, hintAfterNew(o, createdPath, fresh.body))
	}
	_, _ = relationOutput.WriteTo(out)
	return code
}

func destinationProject(name string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("determine destination project: %w", err)
	}
	target := name
	if !filepath.IsAbs(target) {
		gitPath, workPath := filepath.Join(home, "git", name), filepath.Join(home, "work", name)
		gi, ge := os.Stat(gitPath)
		wi, we := os.Stat(workPath)
		if ge != nil && !errors.Is(ge, os.ErrNotExist) {
			return "", fmt.Errorf("inspect project %s: %w", gitPath, ge)
		}
		if we != nil && !errors.Is(we, os.ErrNotExist) {
			return "", fmt.Errorf("inspect project %s: %w", workPath, we)
		}
		gok, wok := ge == nil && gi.IsDir(), we == nil && wi.IsDir()
		if gok && wok {
			return "", fmt.Errorf("project %q exists in both %s and %s; pass an absolute path", name, gitPath, workPath)
		}
		if !gok && !wok {
			return "", fmt.Errorf("project %q not found at %s or %s", name, gitPath, workPath)
		}
		if wok {
			target = workPath
		} else {
			target = gitPath
		}
	}
	info, err := os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("project %q does not exist", name)
	}
	if err != nil {
		return "", fmt.Errorf("inspect project %q: %w", name, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("project %q is not a directory", name)
	}
	return target, nil
}

func runLockedCommand(root, dir string, o options, out, errout io.Writer) int {
	if o.cmd == "set" && jiraKeyRE.MatchString(o.id) {
		return unblockTransferredKey(o, o.id, out, errout)
	}
	if o.cmd == "show" && strings.Contains(o.id, "/") {
		taskDir, t, err := findReferenceLocked(root, o.id)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(errout, "tk: task %q not found in %s%s\n", o.id, taskDir, elsewhereHint(ownProject(o), o.id))
				return exitNone
			}
			return reportFindError(err, o, errout)
		}
		return showTask(root, t, o, out, errout)
	}
	release, err := lockForCommand(dir, o.cmd)
	if err != nil {
		return fail(errout, err)
	}
	if o.cmd == "transfer" {
		return runTransferCommand(root, dir, o, out, errout, release)
	}
	t, err := find(dir, o.id)
	if err != nil {
		release()
		return reportFindError(err, o, errout)
	}
	if o.cmd == "set" || o.cmd == "start" {
		var code int
		t, release, code = prepareSetOrStart(dir, t, o, errout, release)
		if code != 0 {
			return code
		}
	}
	// With new links the name is printed last known: a link can raise and rename the ticket.
	namesLater := o.cmd == "set" && len(o.blocks) > 0
	commandOut, relationOut := out, out
	var relations bytes.Buffer
	if namesLater {
		commandOut, relationOut = io.Discard, &relations
	}
	code := runFoundTask(root, t, o, commandOut, errout)
	release()
	return finishLockedCommand(code, dir, t, o, out, errout, relationOut, &relations, namesLater)
}

func prepareSetOrStart(dir string, t task, o options, errout io.Writer, release func()) (task, func(), int) {
	release()
	blockOptions := o
	blockOptions.baseRoot = taskProject(t.path)
	if len(o.blocks) > 0 {
		if _, code := validateBlockAttachments(t, blockOptions, o.blocks, errout); code != 0 {
			return task{}, nil, code
		}
	}
	for _, ref := range o.unblocks {
		if _, _, _, _, err := resolveBlockLocation(blockOptions, ref); err != nil {
			return task{}, nil, fail(errout, err)
		}
	}
	locked, err := lockForCommand(dir, o.cmd)
	if err != nil {
		return task{}, nil, fail(errout, err)
	}
	t, err = find(dir, o.id)
	if err != nil {
		locked()
		return task{}, nil, reportFindError(err, o, errout)
	}
	// A priority raise writes the blocked ticket before waiting here, so one lock at a time is enough.
	if code := validatePriorityFloor(t, blockOptions, errout); code != 0 {
		locked()
		return task{}, nil, code
	}
	return t, locked, 0
}

func finishLockedCommand(code int, dir string, t task, o options, out, errout, relationOut io.Writer, relations *bytes.Buffer, namesLater bool) int {
	if code == 0 && (o.cmd == "set" || o.cmd == "start") {
		code = finishSetOrStart(dir, t, o, out, errout, relationOut, relations, namesLater)
	}
	if code == 0 && (o.cmd == "done" || o.cmd == "reject") {
		code = closeBlockRelations(t, o, out, errout, code)
		archiveOld(dir, out, errout)
	}
	if code == 0 && (o.cmd == "done" || o.cmd == "review") {
		logUncheckedWork(t, o, errout)
	}
	if o.cmd == "done" && code == 0 {
		hintNext(t, dir, o, out, errout)
	}
	return code
}

func runTransferCommand(root, dir string, o options, out, errout io.Writer, release func()) int {
	before, findErr := find(dir, o.id)
	if findErr != nil && !errors.Is(findErr, os.ErrNotExist) {
		release()
		return reportFindError(findErr, o, errout)
	}
	if errors.Is(findErr, os.ErrNotExist) {
		release()
		code := transferTask(root, dir, o, out, errout)
		if code == 0 {
			finishTransferRelations(dir, o.id, task{}, o, errout)
		}
		return code
	}
	code := transferTask(root, dir, o, out, errout)
	release()
	if code == 0 {
		finishTransferRelations(dir, strings.TrimSuffix(filepath.Base(before.path), ".md"), before, o, errout)
	}
	return code
}

func finishSetOrStart(dir string, t task, o options, out, errout, relationOut io.Writer, relations *bytes.Buffer, namesLater bool) int {
	current, err := readTaskLocked(dir, t.slug)
	if err != nil {
		return fail(errout, err)
	}
	code := 0
	if len(o.blocks) > 0 {
		blockOptions := o
		blockOptions.baseRoot = taskProject(current.path)
		code = attachBlocks(current, blockOptions, relationOut, errout, o.blocks)
		if code == 0 {
			current, err = readTaskLocked(dir, t.slug)
			if err != nil {
				return fail(errout, err)
			}
		}
	}
	if code == 0 && len(o.unblocks) > 0 {
		blockOptions := o
		blockOptions.baseRoot = taskProject(current.path)
		code = removeBlocks(current, blockOptions, errout, o.unblocks)
		if code == 0 {
			current, err = readTaskLocked(dir, t.slug)
			if err != nil {
				return fail(errout, err)
			}
		}
	}
	if code == 0 && o.prio != "" {
		code = propagatePriority(current.path, o, relationOut, errout)
		if code == 0 {
			current, err = readTaskLocked(dir, t.slug)
			if err != nil {
				return fail(errout, err)
			}
		}
	}
	if code == 0 && o.prio != "" {
		refreshed, err := readTaskLocked(dir, t.slug)
		if err != nil {
			return fail(errout, err)
		}
		lowered := o
		lowered.prio = refreshed.prio
		loweredTicket := t
		loweredTicket.body = refreshed.body
		notePriorityLowered(loweredTicket, lowered, errout)
	}
	if namesLater {
		final, err := readTaskLocked(dir, t.slug)
		if err != nil {
			return fail(errout, err)
		}
		fmt.Fprintln(out, filepath.Base(final.path))
		_, _ = relations.WriteTo(out)
	}
	return code
}

func reportFindError(err error, o options, errout io.Writer) int {
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(errout, "tk: task %q not found%s\n", o.id, elsewhereHint(ownProject(o), o.id))
		return exitNone
	}
	fmt.Fprintln(errout, "tk:", err)
	return exitUsage
}

func runFoundTask(root string, t task, o options, out, errout io.Writer) int {
	switch o.cmd {
	case "show":
		return showTask(root, t, o, out, errout)
	case "check":
		return checkPlanWithWriters(o.baseRoot, t, o.planLimit(), out, errout)
	case "plan":
		if o.repin != "" {
			return repinPlanItem(t, o, out, errout)
		}
		return addPlanItem(t, o, out, errout)
	case "skip":
		return skipPlanItem(t, o, out, errout)
	case "unskip":
		return unskipPlanItem(t, o, out, errout)
	case "note":
		return addNote(t, o, out, errout)
	default:
		return transition(t, o, out, errout)
	}
}

func showTask(root string, t task, o options, out, errout io.Writer) int {
	if o.json {
		return showJSON(root, t, out, errout)
	}
	body := t.body
	largeDefault := len(body) > maxFullShowBytes && !o.tailSet && !o.head && len(o.sections) == 0
	if len(o.sections) > 0 {
		selected, err := showSections(body, o.sections)
		if err != nil {
			fmt.Fprintln(errout, "tk:", err)
			return exitNone
		}
		body = selected
	} else if o.head {
		body = ticketHeader(body)
	} else if o.tailSet || largeDefault {
		body = showTail(body, func() int {
			if largeDefault {
				return defaultShowJournalEntries
			}
			return o.tail
		}())
	}
	fmt.Fprintf(out, "%s\n%s", relative(root, t.path), wrapLines(body, showWidth))
	if !strings.HasSuffix(body, "\n") {
		fmt.Fprintln(out)
	}
	if largeDefault {
		n := len(journalLines(t.body))
		if n > defaultShowJournalEntries {
			ref := t.slug
			if strings.Contains(o.id, "/") {
				// A ticket of another repository is reached only by its qualified ID; a repository name may need quoting.
				ref = shellcmd.Quote(o.id)
			}
			fmt.Fprintf(out, "… ещё %d записей журнала: tk show %s --tail 0\n", n-defaultShowJournalEntries, ref)
		}
	}
	return 0
}

// Full ticket output is capped by size; the short view keeps a useful journal tail.
const (
	maxFullShowBytes          = 20 * 1024
	defaultShowJournalEntries = 30
)

// ticketSection stores one heading and the ordered lines until the next heading.
type ticketSection struct {
	heading string
	lines   []string
}

type ticketDocument struct {
	header   string
	sections []ticketSection
}

// The fields tk writes in the header, each a line with its value.
const (
	statusPrefix    = "Статус: "
	executorPrefix  = "Исполнитель: "
	whyPrefix       = "Причина: "
	requesterPrefix = "Заказчик: "
	kindPrefix      = "Вид: "
	waitingPrefix   = "Ждёт: "
	blockedPrefix   = "Заблокирован: "
	blocksPrefix    = "Блокирует: "
)

var headerPrefixes = []string{statusPrefix, executorPrefix, whyPrefix, requesterPrefix, kindPrefix, waitingPrefix, blockedPrefix, blocksPrefix, modelgrant.HeaderPrefix}

// ticketLines are the lines of a ticket and, for each, whether it is the heading of a section.
func ticketLines(body string) (lines []string, headings []bool) {
	for line, code := range taskstate.Lines(body) {
		lines = append(lines, line)
		headings = append(headings, !code && taskstate.IsHeading(line))
	}
	return lines, headings
}

func parseTicketBody(body string) ticketDocument {
	lines, headings := ticketLines(body)
	doc := ticketDocument{}
	end := len(lines)
	for i, heading := range slices.Backward(headings) {
		if heading {
			doc.sections = append(doc.sections, ticketSection{heading: lines[i], lines: slices.Clone(lines[i+1 : end])})
			end = i
		}
	}
	slices.Reverse(doc.sections)
	doc.header = strings.Join(lines[:end], "\n")
	return doc
}

func renderTicketDocument(doc ticketDocument) string {
	parts := make([]string, 0, len(doc.sections)+1)
	if doc.header != "" || len(doc.sections) == 0 {
		parts = append(parts, doc.header)
	}
	for _, section := range doc.sections {
		part := section.heading
		if len(section.lines) > 0 {
			part += "\n" + strings.Join(section.lines, "\n")
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "\n")
}

func ticketHeader(body string) string {
	doc := parseTicketBody(body)
	if len(doc.sections) == 0 {
		return body
	}
	return doc.header + "\n"
}

func normalizeSectionName(name string) string {
	name = strings.TrimSpace(name)
	if !strings.HasPrefix(name, "## ") {
		name = "## " + name
	}
	for _, from := range slices.Sorted(maps.Keys(sectionAliases)) {
		if strings.EqualFold(name, from) {
			return sectionAliases[from]
		}
	}
	return name
}

func sectionNameKey(name string) string {
	return strings.ToLower(normalizeSectionName(name))
}

func showSections(body string, requested []string) (string, error) {
	doc := parseTicketBody(body)
	available := make([]string, 0, len(doc.sections))
	present := map[string]bool{}
	for _, section := range doc.sections {
		key := sectionNameKey(section.heading)
		if !present[key] {
			present[key] = true
			available = append(available, strings.TrimPrefix(section.heading, "## "))
		}
	}
	wanted := map[string]bool{}
	for _, name := range requested {
		wanted[sectionNameKey(name)] = true
	}
	for _, name := range requested {
		if !present[sectionNameKey(name)] {
			list := strings.Join(available, ", ")
			if list == "" {
				list = "(none)"
			}
			return "", fmt.Errorf("section %q not found; available sections: %s", strings.TrimPrefix(normalizeSectionName(name), "## "), list)
		}
	}
	selected := make([]ticketSection, 0, len(requested))
	for _, section := range doc.sections {
		if wanted[sectionNameKey(section.heading)] {
			selected = append(selected, section)
		}
	}
	return renderTicketDocument(ticketDocument{sections: selected}), nil
}

func showTail(body string, n int) string {
	doc := parseTicketBody(body)
	var journalLines []string
	journalFound := false
	if n == 0 {
		journalLines, journalFound = allJournalLines(doc)
	} else {
		records := journalRecords(doc)
		if n < len(records) {
			records = records[len(records)-n:]
		}
		for _, record := range records {
			journalLines = append(journalLines, record...)
		}
		_, journalFound = allJournalLines(doc)
	}
	selected := make([]ticketSection, 0, len(doc.sections))
	journalAdded := false
	for _, section := range doc.sections {
		if section.heading == "## Журнал" {
			if !journalAdded && journalFound {
				selected = append(selected, ticketSection{heading: "## Журнал", lines: journalLines})
				journalAdded = true
			}
			continue
		}
		selected = append(selected, section)
	}
	doc.sections = selected
	return renderTicketDocument(doc)
}

func replaceExistingTicketSections(body, text string) (string, error) {
	input := parseTicketBody(text)
	if len(input.sections) == 0 {
		return "", errors.New("--text has no ticket sections")
	}
	replacements, _ := parseTicketSections(text, body)
	if len(replacements) == 0 {
		return "", errors.New("--text has no ticket sections")
	}
	if acceptance, ok := replacements["## Приёмка"]; ok && len(trimBlankEdges(acceptance)) == 0 {
		return "", errors.New("--text cannot clear the Приёмка section")
	}
	doc := parseTicketBody(body)
	seen := map[string]bool{}
	sections := doc.sections
	doc.sections = nil
	for _, section := range sections {
		name := normalizeSectionName(section.heading)
		if replacement, ok := replacements[name]; ok {
			if seen[name] {
				continue // the text for a heading that stands twice is one
			}
			section = ticketSection{heading: name, lines: append(trimBlankEdges(replacement), "")}
			seen[name] = true
		}
		doc.sections = append(doc.sections, section)
	}
	var names []string
	for _, section := range input.sections {
		names = append(names, normalizeSectionName(section.heading))
	}
	// The text above the first heading is of the work, and a deep fence there can hide a heading from input.
	for _, name := range append(names, slices.Sorted(maps.Keys(replacements))...) {
		if replacement, ok := replacements[name]; ok && !seen[name] {
			insertTicketSection(&doc, ticketSection{heading: name, lines: append(trimBlankEdges(replacement), "")})
			seen[name] = true
		}
	}
	updated := renderTicketDocument(doc)
	if err := checkSectionsRead(updated, text, sectionTexts(doc.sections)); err != nil {
		return "", err
	}
	return updated, nil
}

// sectionTexts joins the lines of the sections of one name.
func sectionTexts(sections []ticketSection) map[string][]string {
	texts := map[string][]string{}
	for _, section := range sections {
		name := normalizeSectionName(section.heading)
		texts[name] = append(texts[name], section.lines...)
	}
	return texts
}

// checkSectionsRead refuses a ticket whose sections would not read as they were written: a code block that is not closed
// and a block of another section are read as one, with the heading between them inside.
func checkSectionsRead(body, text string, written map[string][]string) error {
	read := sectionTexts(parseTicketBody(body).sections)
	for _, name := range slices.Sorted(maps.Keys(written)) {
		if slices.Equal(trimBlankEdges(read[name]), trimBlankEdges(written[name])) {
			continue
		}
		where := "a code block of the ticket"
		if fence, _, open := taskstate.OpenBlock(text); open {
			where = fmt.Sprintf("the code block of line %d, or another one,", fence)
		}
		return fmt.Errorf("--text: %s is not closed and changes the section %q: close the block", where, strings.TrimPrefix(name, "## "))
	}
	return nil
}

// ticketSectionOrder — место раздела в порядке шаблона; -1 — раздел не из шаблона.
func ticketSectionOrder(name string) int {
	return slices.Index(standardTicketSections, normalizeSectionName(name))
}

func insertTicketSection(doc *ticketDocument, section ticketSection) {
	rank := ticketSectionOrder(section.heading)
	at := len(doc.sections)
	for i, existing := range doc.sections {
		if rank >= 0 {
			if existingRank := ticketSectionOrder(existing.heading); existingRank > rank {
				at = i
				break
			}
			if existing.heading == "## Журнал" {
				at = i
				break
			}
		} else if existing.heading == "## План" || existing.heading == "## Журнал" {
			at = i
			break
		}
	}
	doc.sections = append(doc.sections, ticketSection{})
	copy(doc.sections[at+1:], doc.sections[at:])
	doc.sections[at] = section
}

// sharedTaskRoot возвращает основное дерево main, если tk запущен из другого
// его worktree и в основном дереве docs/tasks — симлинк на хранилище или
// игнорируется: тогда тикеты лежат там одни на все ветки. Иначе — пусто, тикеты
// в текущем дереве.
func sharedTaskRoot(root, main string) (string, error) {
	if main == "" || main == root {
		return "", nil
	}
	// Каталог .git бывает и bare-репо (рабочего дерева у него нет): тогда тикеты в worktree.
	bare, err := gitroot.Bare(main)
	if err != nil {
		return "", err
	}
	if bare {
		return "", nil
	}
	if info, lerr := os.Lstat(filepath.Join(main, "docs/tasks")); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		return main, nil
	}
	err = exec.Command("git", "-C", main, "check-ignore", "-q", "--no-index", "docs/tasks/").Run()
	if err == nil {
		return main, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return "", fmt.Errorf("git check-ignore in %s: %w", main, err)
}

// resolveTaskBase возвращает корень дерева кода, папку тикетов в нём и основное
// дерево репо — родитель общего каталога .git, одно и то же из любого worktree;
// вне git и у репо без основного дерева (bare) — пусто.
func resolveTaskBase() (string, string, string, bool, error) {
	b, err := exec.Command("git", "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir").Output()
	if err == nil {
		lines, parseErr := gitroot.ParseRevParsePaths(string(b), 2)
		if parseErr != nil {
			return "", "", "", false, fmt.Errorf("git rev-parse: want toplevel and common dir, got %q", b)
		}
		root, main := lines[0], gitroot.MainFromCommon(lines[1])
		return root, filepath.Join(root, "docs/tasks"), main, true, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", "", false, fmt.Errorf("get current directory: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", "", false, fmt.Errorf("get home directory: %w", err)
	}
	cwd, err = filepath.Abs(cwd)
	if err != nil {
		return "", "", "", false, fmt.Errorf("resolve current directory: %w", err)
	}
	home, err = filepath.Abs(home)
	if err != nil {
		return "", "", "", false, fmt.Errorf("resolve home directory: %w", err)
	}
	for candidate := cwd; ; candidate = filepath.Dir(candidate) {
		if _, err := os.Stat(filepath.Join(candidate, "docs/tasks")); err == nil {
			past, err := readsPastNested(candidate)
			if err != nil {
				return "", "", "", false, err
			}
			if !past {
				return candidate, filepath.Join(candidate, "docs/tasks"), "", true, nil
			}
		}
		if candidate == home || candidate == filepath.Dir(candidate) {
			break
		}
	}
	if _, err := os.Stat(filepath.Join(home, "docs/tasks")); err == nil {
		return home, filepath.Join(home, "docs/tasks"), "", true, nil
	}
	return cwd, filepath.Join(cwd, "docs/tasks"), "", false, nil
}
func prepareActor(o *options, errout io.Writer) int {
	if o.cmd == "ls" || o.cmd == "archive" || o.cmd == "show" || o.cmd == "lint" || o.cmd == "check" || o.cmd == "external" {
		return 0
	}
	if o.by == "" {
		o.by = session()
	}
	if o.by == "" {
		fmt.Fprintln(errout, "tk: cannot determine session; pass --by NAME")
		return exitUsage
	}
	if !nameRE.MatchString(o.by) {
		fmt.Fprintln(errout, "tk: --by must be a name without spaces; pass --by NAME")
		return exitUsage
	}
	return 0
}

func readTicketText(o *options, errout io.Writer) int {
	if (o.cmd != "new" && o.cmd != "set" && o.cmd != "note") || o.text == "" {
		return 0
	}
	var b []byte
	var err error
	if o.text == "-" {
		b, err = io.ReadAll(os.Stdin)
	} else {
		o.textPath = o.text
		b, err = os.ReadFile(o.text)
	}
	if err != nil {
		return fail(errout, err)
	}
	o.text = unixLines(string(b))
	if o.cmd == "set" && strings.TrimSpace(o.text) == "" {
		return fail(errout, errors.New("--text has no ticket sections"))
	}
	if o.cmd != "note" {
		if fence, heading, open := taskstate.OpenBlock(o.text); heading > 0 {
			name := strings.TrimPrefix(strings.Split(o.text, "\n")[heading-1], "## ")
			if open {
				return fail(errout, fmt.Errorf("--text: the code block of line %d, or another one, is not closed and takes in the heading %q of line %d: close the block; one that quotes a block needs a longer fence", fence, name, heading))
			}
			fmt.Fprintf(errout, "tk: раздел %q стоит внутри блока кода, строка %d\n", name, heading)
		}
	} else {
		if o.text, err = noteLines(o.text); err != nil {
			return fail(errout, err)
		}
		o.note = o.text
	}
	return 0
}

// noteLines checks the text of a note, which may have several lines, and takes off the blank ones at its ends.
func noteLines(text string) (string, error) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if !utf8.ValidString(line) || strings.ContainsFunc(line, notInLine) {
			return "", fmt.Errorf("note text line %d contains a forbidden character", i+1)
		}
	}
	if text = strings.Join(trimBlankEdges(lines), "\n"); text == "" {
		return "", errors.New("note text must not be empty")
	}
	return text, nil
}

func unixLines(text string) string { return strings.ReplaceAll(text, "\r\n", "\n") }

func currentSession() string {
	b, e := os.ReadFile("/proc/self/cgroup")
	if e != nil {
		return ""
	}
	n, _, ok := proc.SessionScope(proc.ParseCgroup(string(b)))
	if ok {
		return n
	}
	return ""
}
func relative(root, p string) string {
	r, e := filepath.Rel(root, p)
	if e != nil {
		return p
	}
	return filepath.ToSlash(r)
}

// create tells the name of the ticket it has made: tk signal takes a free one of its class, or none when its note went
// to an open ticket.
func create(root, dir string, o options, out, errout io.Writer) (slug string, code int) {
	if e := os.MkdirAll(dir, dirMode); e != nil {
		return "", fail(errout, e)
	}
	release, e := lockTasks(dir)
	if e != nil {
		return "", fail(errout, e)
	}
	defer release()
	if o.signal != "" { // again, now under the lock the ticket is written with
		if answered, code := answerSignal(dir, &o, out, errout); answered {
			return "", code
		}
	} else if code := refuseTakenName(dir, o.id, errout); code != 0 {
		return "", code
	}
	now := time.Now()
	body, missingWhy, e := newTicketBody(o, now)
	if e != nil {
		return "", fail(errout, e)
	}
	name := now.Format("20060102-1504") + "-" + o.prio + "-"
	if o.diff != "" {
		name += o.diff + "-"
	}
	p := filepath.Join(dir, name+o.id+".md")
	if e = writeTask(p, body); e != nil {
		return "", fail(errout, e)
	}
	if missingWhy {
		recordAdvice(o, "tk: приоритет "+o.prio+" создан без причины; добавь причину через tk set "+o.id+" --why TEXT")
	}
	recordUnmarkedHeader(o, o.why)
	if o.signal != "" {
		return o.id, printSignal(out, errout, signalCreated, &task{slug: o.id, path: p})
	}
	createdPath := relative(root, p)
	if o.to != "" {
		createdPath, e = filepath.Abs(p)
		if e != nil {
			return o.id, fail(errout, e)
		}
	}
	fmt.Fprintln(out, createdPath)
	fmt.Fprintln(errout, hintAfterNew(o, createdPath, body))
	return o.id, 0
}

func refuseTakenName(dir, id string, errout io.Writer) int {
	ts, e := load(dir)
	if e != nil {
		return fail(errout, e)
	}
	if nameTaken(ts, id) {
		fmt.Fprintf(errout, "tk: task %q already exists\n", id)
		return exitNone
	}
	return 0
}

func nameTaken(tasks []task, id string) bool {
	for i := range tasks {
		if matchesID(tasks[i], id) {
			return true
		}
	}
	return false
}

// newTicketBody is the text of a ticket tk new writes; missingWhy tells that its priority needs a reason.
func newTicketBody(o options, now time.Time) (body string, missingWhy bool, err error) {
	title := o.title
	if title == "" {
		title = o.id
	}
	// Исполнителя ставит start: автор тикета часто его же и проверяет.
	meta := ""
	if o.why != "" {
		meta += whyPrefix + o.why + "\n"
	}
	if o.back != "" {
		meta += requesterPrefix + o.back + "\n"
	}
	if o.journal {
		meta += kindPrefix + "журнал\n"
	}
	body = fmt.Sprintf("# %s\n\nСтатус: открыт\n%s\n## Что сделать\n\n## Приёмка\n\n## Журнал\n- %s открыт — %s\n",
		title, meta, now.Format("2006-01-02 15:04"), o.by)
	missingWhy = requiresWhyForPromotion("LOW", o.prio) && strings.TrimSpace(o.why) == ""
	if missingWhy {
		body = journal(body, "- "+now.Format("2006-01-02 15:04")+" note — "+o.by+": без причины")
	}
	if o.text != "" {
		sections, _ := parseTicketSections(o.text, body)
		sections["## Журнал"], _ = allJournalLines(parseTicketBody(body))
		body = fillTicket(body, o.text)
		err = checkSectionsRead(body, o.text, sections)
	}
	err = cmp.Or(err, validatePlanSection(body)) // before the note of the check: the author does not answer for its words
	if o.draftNote != "" {
		body = journal(body, checkNoteLine(now.Format("2006-01-02 15:04"), o.draftNote))
	}
	return body, missingWhy, err
}

// hintAfterNew and hintAfterStart name the next step on stderr: stdout of tk new
// is the ticket path, and scripts read it.
func hintAfterNew(o options, path, body string) string {
	fill := fillHint(body, path)
	switch {
	case o.journal:
		return "дальше: записи — tk note " + o.id + " TEXT"
	case o.to != "" && fill != "":
		return "дальше: " + fill
	case o.to != "":
		return "дальше: тикет в очереди проекта, его возьмёт исполнитель"
	case fill != "":
		return "дальше: " + fill + ", затем tk start " + o.id
	default:
		return "дальше: tk start " + o.id
	}
}

func hintAfterStart(t task, body, path string) string {
	hint := "дальше: "
	if fill := fillHint(body, path); fill != "" {
		hint += fill + "; "
	}
	return hint + "по ходу tk note " + t.slug + " TEXT; закончил — независимая проверка, затем tk done " + t.slug + " --check TEXT"
}

// fillHint names the sections tk new left empty, or nothing when both are filled.
func fillHint(body, path string) string {
	var empty []string
	if section, ok := sectionBody(body, "## Что сделать"); ok && strings.TrimSpace(section) == "" {
		empty = append(empty, "«Что сделать»")
	}
	if noCheck(body) {
		empty = append(empty, "«Приёмка»")
	}
	if len(empty) == 0 {
		return ""
	}
	return "заполни " + strings.Join(empty, " и ") + " в " + path
}

func prepareTaskDirectory(target, knownMain string) error {
	main := knownMain
	if main == "" {
		var err error
		main, err = gitroot.MainRoot(target)
		if err != nil || main == "" {
			return err
		}
	}
	_, applicable, pathErr := taskSourcePath(main)
	if pathErr != nil {
		return pathErr
	}
	if !applicable {
		return nil
	}
	tasksRoot := filepath.Dir(main)
	docsTasks := filepath.Join(main, "docs/tasks")
	ready, err := existingTaskDirectory(docsTasks)
	if err != nil || ready {
		return err
	}
	store := filepath.Join(tasksRoot, "tasks")
	storeInfo, err := os.Stat(store)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("ticket store %s is missing", store)
	}
	if err != nil {
		return fmt.Errorf("inspect ticket store %s: %w", store, err)
	}
	if !storeInfo.IsDir() {
		return fmt.Errorf("ticket store %s is not a directory", store)
	}
	if err := os.Remove(docsTasks); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove empty directory %s: %w", docsTasks, err)
	}
	project := filepath.Base(main)
	if err := os.MkdirAll(filepath.Join(tasksRoot, "tasks", project), dirMode); err != nil {
		return fmt.Errorf("create ticket store for %s: %w", project, err)
	}
	if err := os.MkdirAll(filepath.Join(main, "docs"), dirMode); err != nil {
		return fmt.Errorf("create docs directory: %w", err)
	}
	link := "../../tasks/" + project
	if err := installTaskLink(docsTasks, link); err != nil {
		return err
	}
	return ensureTaskExclude(main)
}

func existingTaskDirectory(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if _, err = os.Stat(path); err != nil {
			target, readErr := os.Readlink(path)
			if readErr != nil {
				return false, fmt.Errorf("read link %s: %w", path, readErr)
			}
			if errors.Is(err, os.ErrNotExist) {
				return false, fmt.Errorf("%s points to missing target %s", path, target)
			}
			return false, fmt.Errorf("inspect link target %s from %s: %w", target, path, err)
		}
		return true, nil
	}
	if !info.IsDir() {
		return true, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return len(entries) > 0, nil
}

func installTaskLink(path, target string) error {
	err := os.Symlink(target, path)
	if err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create symlink %s: %w", path, err)
	}
	got, err := os.Readlink(path)
	if err != nil {
		return fmt.Errorf("inspect concurrent symlink %s: %w", path, err)
	}
	if got != target {
		return fmt.Errorf("%s already points to %s, expected %s", path, got, target)
	}
	return nil
}

func ensureTaskExclude(main string) error {
	check := exec.Command("git", "-C", main, "check-ignore", "-q", "--no-index", "docs/tasks")
	err := check.Run()
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return fmt.Errorf("git check-ignore in %s: %w", main, err)
	}
	path := filepath.Join(main, ".git/info/exclude")
	if err = os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return fmt.Errorf("create exclude directory: %w", err)
	}
	content, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	if len(content) > 0 && content[len(content)-1] != '\n' {
		if _, err = file.Write([]byte("\n")); err != nil {
			file.Close()
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	if _, err = file.Write([]byte("/docs/tasks\n")); err != nil {
		file.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err = file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}
func fail(w io.Writer, e error) int { fmt.Fprintf(w, "tk: %v\n", e); return exitUsage }
func loadCachedTasks(dir string) ([]task, error) {
	if value := os.Getenv("TK_NO_PARSE_CACHE"); value != "" {
		disabled, err := strconv.ParseBool(value)
		if err != nil { //nolint:silent-error-handling // An invalid optional switch disables caching by falling back to ordinary parsing.
			return loadTasks(dir, true)
		}
		if disabled {
			return loadTasks(dir, true)
		}
	}
	cachePath, _, err := parseCachePathFor(dir, dir)
	if err != nil { //nolint:silent-error-handling // An unavailable optional cache path leaves ordinary ticket parsing available.
		return loadTasks(dir, true)
	}
	binary, err := parseCacheBinaryIdentity()
	if err != nil { //nolint:silent-error-handling // An unavailable executable identity disables only the optional cache.
		return loadTasks(dir, true)
	}
	cache, previous := readParseCacheEntries(cachePath, binary)
	_ = maintainParseCache(cachePath, parseCacheNow()) //nolint:ignored-error // Cache upkeep is optional: its failure does not change the answer of the command.
	seen := make(map[string]bool)
	tasks, err := readFolder(dir, func(entries []os.DirEntry) ([]task, error) {
		clear(seen)
		var tasks []task
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			cached, err := loadCachedTaskFromEntries(path, true, cache)
			if err != nil {
				return nil, err
			}
			key, err := filepath.Abs(path)
			if err != nil {
				return nil, fmt.Errorf("resolve ticket cache key: %w", err)
			}
			seen[key] = true
			tasks = append(tasks, cached)
		}
		return tasks, nil
	})
	if err != nil {
		return nil, err
	}
	absDir, err := filepath.Abs(dir)
	if err != nil { //nolint:silent-error-handling // Ticket data is complete; only stale-entry pruning needs an absolute directory.
		return tasks, nil
	}
	prefix := absDir + string(os.PathSeparator)
	for key := range cache {
		if strings.HasPrefix(key, prefix) && !seen[key] {
			delete(cache, key)
		}
	}
	if err := writeParseCacheEntries(cachePath, binary, cache, previous); err != nil { // Cache writes are optional; preserve the list result on failure.
		return tasks, nil
	}
	return tasks, nil
}

func load(dir string) ([]task, error) {
	return loadTasks(dir, false)
}

func loadTasks(dir string, tolerateUnknownStatus bool) ([]task, error) {
	return readFolder(dir, func(entries []os.DirEntry) ([]task, error) {
		return parseTasks(dir, entries, tolerateUnknownStatus)
	})
}

const folderReads = 20

// readFolder gives read the tickets of a folder. Readers do not take its lock, so another tk may rename or archive a
// ticket after the listing: it would be missing or fail to open. While the names change, the folder is read again.
func readFolder(dir string, read func([]os.DirEntry) ([]task, error)) ([]task, error) {
	entries, err := ticketEntries(dir)
	for left := folderReads; ; left-- {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		tasks, readErr := read(entries)
		before := entries
		entries, err = ticketEntries(dir)
		same := err == nil && slices.EqualFunc(before, entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
		if !same && left > 1 {
			continue
		}
		if errors.Is(readErr, os.ErrNotExist) {
			return nil, errors.New(readErr.Error()) // a link to nothing: callers take ErrNotExist for "no such ticket"
		}
		return tasks, readErr
	}
}

func ticketEntries(dir string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	return slices.DeleteFunc(entries, func(entry os.DirEntry) bool {
		_, ok := parseTaskName(entry.Name())
		return !ok || entry.IsDir()
	}), err
}

func parseTasks(dir string, entries []os.DirEntry, tolerateUnknownStatus bool) ([]task, error) {
	var ts []task
	for _, en := range entries {
		p := filepath.Join(dir, en.Name())
		b, e := os.ReadFile(p)
		if e != nil {
			return nil, e
		}
		info, e := en.Info()
		if e != nil {
			return nil, e
		}
		t, e := parseTaskFile(p, string(b), info, tolerateUnknownStatus)
		if e != nil {
			return nil, e
		}
		ts = append(ts, t)
	}
	return ts, nil
}

func title(s string) string {
	title, _ := taskstate.Title(s)
	return cmp.Or(title, "(no title)")
}

// lineValue returns the rest of the first line starting with prefix, or "" when there is none.
func lineValue(s, prefix string) string {
	for l := range strings.SplitSeq(s, "\n") {
		if after, ok := strings.CutPrefix(l, prefix); ok {
			return after
		}
	}
	return ""
}
func lastChange(s string, mtime time.Time) time.Time {
	var changed time.Time
	if parsed, err := time.ParseInLocation(journalStampLayout, lastChangeStamp(s), time.Local); err == nil { // no stamp — no record of a change
		changed = parsed
	}
	if changed.IsZero() {
		return mtime
	}
	return changed
}
func find(dir, id string) (task, error) {
	if parseCacheBeforeLinkedFind != nil {
		parseCacheBeforeLinkedFind()
	}
	ts, e := load(dir)
	if e != nil {
		return task{}, e
	}
	var got []task
	for i := range ts {
		t := ts[i]
		if matchesID(t, id) {
			got = append(got, t)
		}
	}
	if len(got) == 0 {
		return task{}, os.ErrNotExist
	}
	if len(got) > 1 {
		return task{}, fmt.Errorf("task id %q is not unique", id)
	}
	return got[0], nil
}
func matchesID(t task, id string) bool {
	return taskstate.MatchesID(filepath.Base(t.path), t.slug, id, taskRenamedFrom(t))
}

type taskName struct{ date, clock, prio, diff, slug string }

func parseTaskName(name string) (taskName, bool) {
	m := taskstate.FilenameParts(name)
	if m == nil {
		return taskName{}, false
	}
	return taskName{date: m[1], clock: m[2], prio: m[3], diff: m[4], slug: m[5]}, true
}

// sameCreation tells whether two file names are of one ticket: tk renames it only to a new priority or difficulty.
func sameCreation(a, b string) bool {
	x, okX := parseTaskName(filepath.Base(a))
	y, okY := parseTaskName(filepath.Base(b))
	return okX && okY && x.date == y.date && x.clock == y.clock && x.slug == y.slug
}

func list(root string, o options, out, errout io.Writer) int {
	all, labels, skipped, loadedByProject, err := gatherTasks(root, o)
	if err != nil {
		return fail(errout, err)
	}
	if o.json {
		return writeListJSON(root, all, labels, loadedByProject, o, out, errout)
	}
	if len(all) == 0 && len(skipped) == 0 {
		fmt.Fprintln(out, "no tasks")
		return 0
	}
	sort.Slice(all, func(i, j int) bool { return all[i].created.Before(all[j].created) })
	for i := range all {
		printTask(out, all[i], labels[all[i].path], errout)
	}
	if len(skipped) > 0 {
		sort.Strings(skipped)
		fmt.Fprintf(out, "skipped %d files not named YYYYMMDD-HHMM-PRIO-slug.md: %s\n", len(skipped), strings.Join(skipped, ", "))
	}
	return 0
}

func gatherTasks(root string, o options) ([]task, map[string]string, []string, map[string][]task, error) {
	repos, err := taskRepos(root, o.root)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	labels := make(map[string]string)
	loadedByProject := make(map[string][]task)
	var skipped []string
	var tasks []task
	for _, repo := range repos {
		dir := filepath.Join(repo, "docs/tasks")
		var loaded []task
		if o.json {
			loaded, err = loadCachedTasks(dir)
		} else {
			loaded, err = loadTasks(dir, true)
		}
		if err != nil {
			return nil, nil, nil, nil, err
		}
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil, nil, err
		}
		label, err := repoLabel(o.root, repo)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		loadedByProject[repo] = loaded
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
				if _, ok := parseTaskName(entry.Name()); !ok {
					skipped = append(skipped, entry.Name())
				}
			}
		}
		for i := range loaded {
			t := &loaded[i]
			if includeTask(*t, o) && matchesListFilters(*t, o) {
				tasks = append(tasks, *t)
				labels[t.path] = label
			}
		}
	}
	return tasks, labels, skipped, loadedByProject, nil
}

func repoLabel(baseDir, repo string) (string, error) {
	if baseDir == "" {
		return "", nil
	}
	base, err := filepath.Abs(baseDir)
	if err != nil {
		return "", fmt.Errorf("resolve list root: %w", err)
	}
	label, err := filepath.Rel(base, repo)
	if err != nil {
		return "", fmt.Errorf("make repository label: %w", err)
	}
	if label == "." {
		label = filepath.Base(repo)
	}
	return label, nil
}

func taskRepos(root, baseDir string) ([]string, error) {
	if baseDir == "" {
		return []string{root}, nil
	}
	base, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, fmt.Errorf("resolve repository directory %q: %w", baseDir, err)
	}
	repos, err := taskroots.Find(base, os.ReadDir, os.Lstat, func(repo string) (bool, error) {
		_, err := os.Stat(filepath.Join(repo, "docs/tasks"))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil {
		return nil, err
	}
	return repos, nil
}

func includeTask(t task, o options) bool {
	if o.status != "" {
		return t.status == o.status
	}
	return o.all || t.status == "открыт" || t.status == "в работе" || t.status == "ждёт" || t.status == "на проверке"
}

func matchesListFilters(t task, o options) bool {
	if o.slug != "" && !strings.HasPrefix(strings.ToLower(t.slug), strings.ToLower(o.slug)) {
		return false
	}
	if o.by != "" {
		facts := factsForTask(t)
		who := facts.Executor
		if who == "" {
			who = facts.Opener
		}
		if !strings.EqualFold(who, o.by) {
			return false
		}
	}
	if o.due {
		if t.status != "ждёт" {
			return false
		}
		at, ok := waitTimeDeadline(factsForTask(t).Waits, time.Now())
		if ok && at.After(time.Now()) {
			return false
		}
	}
	return true
}

func printTask(out io.Writer, t task, label string, errout io.Writer) {
	age := time.Since(t.created)
	var ageText string
	switch {
	case age >= 24*time.Hour:
		ageText = fmt.Sprintf("%dд", int(age/(24*time.Hour)))
	case age >= time.Hour:
		ageText = fmt.Sprintf("%dч", int(age/time.Hour))
	default:
		ageText = fmt.Sprintf("%dм", int(age/time.Minute))
	}
	if label != "" {
		label += " "
	}
	wait := taskWait(t)
	if wait != "" {
		shown := wait
		if at, ok := waitTimeDeadline(wait, time.Now()); ok {
			shown = "до " + at.Local().Format("2006-01-02 15:04")
			if !at.After(time.Now()) {
				shown += " overdue"
			}
		} else {
			shown += " (требует даты)"
		}
		wait = " [" + shown + "]"
	}
	checkMark := ""
	if noCheck(t.body) {
		checkMark = " no-check"
	}
	fmt.Fprintf(out, "%s%s %s %s %s %s%s%s%s\n", label, t.slug, t.status, t.prio, ageText, t.title, wait, checkMark, blockMark(t, errout))
}

func waiting(s string) string {
	return headerValue(s, waitingPrefix)
}

// datedWait записывает год у ожидания ДД.ММ, чтобы срок не сдвигался после Нового года.
func datedWait(wait string, now time.Time) string {
	wait = strings.TrimSpace(wait)
	deadlineText, _, _ := waitDeadlineText(wait)
	parsed, ok := timearg.ParseDayMonth(deadlineText)
	if !ok {
		if !timearg.HasLeadingDate(wait) {
			if _, _, hasClock := timearg.LeadingClockSpan(wait); hasClock {
				return now.Format("2006-01-02 ") + wait
			}
		}
		return wait
	}
	dayMonth, valid := parsed.At(2000, now.Location())
	if !valid {
		return wait
	}
	year := now.Year()
	if dayMonth.Month() < now.Month() || (dayMonth.Month() == now.Month() && dayMonth.Day() < now.Day()) {
		year++
	}
	for ; year <= now.Year()+8; year++ {
		if candidate, ok := parsed.At(year, now.Location()); ok {
			date := candidate.Format("2006-01-02")
			return date + wait[len(parsed.Date):]
		}
	}
	return wait
}

// waitDeadlineText reduces a clock range to its start and leaves its suffix for the ordinary deadline parser.
func waitDeadlineText(value string) (string, bool, bool) {
	value = timearg.NormalizeSpaces(value)
	clockStart, clockEnd, ok := timearg.LeadingClockSpan(value)
	if !ok {
		return value, false, false
	}
	if strings.Count(value[clockStart:clockEnd], ":") > 1 {
		return value, false, false
	}
	if clockStart > 0 && (value[clockStart-1] == 'T' || value[clockStart-1] == 't') {
		return value, false, false
	}
	rest := value[clockEnd:]
	if match := waitClockRange.FindStringSubmatchIndex(rest); match != nil {
		hour, minute := rest[match[2]:match[3]], rest[match[4]:match[5]]
		if len(hour) == 2 && hour > "23" || minute > "59" {
			return value, false, true
		}
		tail := rest[match[1]:]
		if strings.HasPrefix(tail, ":") && len(tail) > 1 && tail[1] >= '0' && tail[1] <= '9' {
			tail = " " + tail
		}
		return value[:clockEnd] + tail, true, false
	}
	if ambiguousRangeHour.MatchString(rest) {
		return value, false, true
	}
	return value, false, false
}

func invalidWaitRangeEnd(value string) bool {
	clockStart, clockEnd, ok := timearg.LeadingClockSpan(value)
	if !ok {
		return false
	}
	if strings.Count(value[clockStart:clockEnd], ":") > 1 {
		return false
	}
	if clockStart > 0 && (value[clockStart-1] == 'T' || value[clockStart-1] == 't') {
		return false
	}
	match := waitClockRange.FindStringSubmatchIndex(value[clockEnd:])
	if match == nil {
		return false
	}
	hour, minute := value[clockEnd+match[2]:clockEnd+match[3]], value[clockEnd+match[4]:clockEnd+match[5]]
	return len(hour) == 2 && hour > "23" || minute > "59"
}

func waitTimeDeadline(value string, now time.Time) (time.Time, bool) {
	deadlineText, _, _ := waitDeadlineText(value)
	return timearg.Deadline(deadlineText, now)
}

func waitIsDateAlone(value string) bool {
	value = timearg.NormalizeSpaces(value)
	if _, err := time.Parse(time.DateOnly, value); err == nil {
		return true
	}
	_, end, ok := timearg.LeadingClockSpan(value)
	return ok && end == len(value)
}

// setWaiting leaves one Ждёт field in the header, right under Статус, wherever the earlier ones stood.
func setWaiting(s, value string) string {
	return setHeaderValue(removeWaiting(s), waitingPrefix, value)
}

func removeWaiting(s string) string {
	return removeHeaderLine(s, waitingPrefix)
}

func fillTicket(template, text string) string {
	sections, extra := parseTicketSections(text, template)
	return replaceTicketSections(template, sections, extra)
}

// cutCopiedHeader takes the header of a ticket out of a text that is a copy of one: the title, a status of tk as the
// next line that is not blank, and the fields up to a blank line. A text that begins otherwise is not a copy: what looks
// like a field there is a line of the author.
func cutCopiedHeader(text string) (header []string, rest string) {
	head, sections := taskstate.Header(strings.TrimSpace(text))
	lines := strings.Split(head, "\n")
	status, value, ok := taskstate.StatusLine(head)
	if !ok || !taskstate.ValidStatus(value) || !strings.HasPrefix(lines[0], "# ") || len(trimBlankEdges(lines[1:status])) > 0 {
		return nil, text
	}
	header, kept := lines[:1:1], lines[:1:1]
	for i, line := range lines[status:] {
		if strings.TrimSpace(line) == "" {
			kept = append(kept, lines[status+i:]...)
			break
		}
		if i == 0 || slices.ContainsFunc(headerPrefixes, func(prefix string) bool { return strings.HasPrefix(line+" ", prefix) }) {
			header = append(header, line)
		} else {
			kept = append(kept, line)
		}
	}
	return header, strings.Join(kept, "\n") + sections
}

// warnUnwrittenFields names the header fields that --text has otherwise than the ticket: it writes only sections. The
// lines of them that the ticket does not have are printed whole: a text from standard input is nowhere else. What is as
// in any of bodies, as before and after the command, is no news.
func warnUnwrittenFields(text string, errout io.Writer, bodies ...string) {
	header, _ := cutCopiedHeader(text)
	prefixes := headerPrefixes
	if header == nil { // of another text only the title is left out
		prefixes = nil
		header = strings.SplitN(strings.TrimSpace(text), "\n", 2)[:1]
	}
	in := func(has func(body string) bool) bool { return slices.ContainsFunc(bodies, has) }
	var differ []string
	if name, ok := strings.CutPrefix(header[0], "# "); ok && !in(func(body string) bool { return strings.TrimSpace(title(body)) == strings.TrimSpace(name) }) {
		differ = append(differ, "заголовок")
	}
	for _, prefix := range prefixes {
		values := headerFieldValues(strings.Join(header, "\n"), prefix)
		if !in(func(body string) bool { return slices.Equal(headerFieldValues(body, prefix), values) }) {
			differ = append(differ, strings.TrimSuffix(prefix, ": "))
		}
	}
	if len(differ) > 0 {
		fmt.Fprintf(errout, "tk: --text пишет только разделы, поля шапки из файла не записаны, а в тикете они другие: %s; меняй их ключами --title, --why, --back и командами tk\n", strings.Join(differ, ", "))
		var known []string
		for _, body := range bodies {
			known = append(known, headerParts(body)...)
		}
		printUnwritten(header, known, errout)
	}
}

func printUnwritten(lines, known []string, errout io.Writer) {
	for _, line := range lines {
		if strings.TrimSpace(line) != "" && !slices.Contains(known, line) {
			fmt.Fprintf(errout, "tk: не записана строка: %s\n", line)
		}
	}
}

// warnRepeatedSections prints what the ticket had under a heading that stood twice and has no more: the text for the
// heading takes the place of both sections, and its author can have seen only the first.
func warnRepeatedSections(before, after string, errout io.Writer) {
	seen := map[string]bool{}
	left := strings.Split(after, "\n")
	for _, section := range parseTicketBody(before).sections {
		name := normalizeSectionName(section.heading)
		if seen[name] && slices.ContainsFunc(section.lines, func(line string) bool { return strings.TrimSpace(line) != "" && !slices.Contains(left, line) }) {
			fmt.Fprintf(errout, "tk: раздел %q был в тикете дважды, второй заменён\n", strings.TrimPrefix(name, "## "))
			printUnwritten(section.lines, left, errout)
		}
		seen[name] = true
	}
}

// headerParts are the lines of a ticket above its first section, a block of code as one part.
func headerParts(body string) []string {
	head, _ := taskstate.Header(body)
	var parts, part []string
	inCode := false
	for line, code := range taskstate.Lines(head) {
		if len(part) > 0 && !(code && inCode) {
			parts = append(parts, strings.Join(part, "\n"))
			part = nil
		}
		part = append(part, line)
		inCode = code
	}
	return append(parts, strings.Join(part, "\n"))
}

// cutKnownHeader takes out of text its title and what the header of the ticket has too: --text leaves that header as it
// is, and a copy of the ticket would add the same lines to a section each time.
func cutKnownHeader(text, ticket string) string {
	known := headerParts(ticket)
	parts := headerParts(text)
	if strings.HasPrefix(parts[0], "# ") {
		parts = parts[1:]
	}
	parts = slices.DeleteFunc(parts, func(part string) bool { return strings.TrimSpace(part) != "" && slices.Contains(known, part) })
	_, sections := taskstate.Header(text)
	return strings.Join(parts, "\n") + sections
}

func headerFieldValues(body, prefix string) []string {
	head, _ := taskstate.Header(body)
	var values []string
	for line := range strings.SplitSeq(head, "\n") {
		if value, ok := strings.CutPrefix(line+" ", prefix); ok {
			values = append(values, strings.TrimSpace(value))
		}
	}
	return values
}

// parseTicketSections gives the sections that text has for the ticket and, as lines, those of them out of the template.
func parseTicketSections(text, ticket string) (map[string][]string, []string) {
	_, text = cutCopiedHeader(strings.TrimSpace(text))
	text = cutKnownHeader(text, ticket)
	sections := make(map[string][]string)
	var current string
	var extra []string
	lines, headings := ticketLines(strings.TrimSpace(text))
	for i, line := range lines {
		if headings[i] {
			current = normalizeSectionName(line)
			// The lines above the first heading are already there.
			if _, seen := sections[current]; !seen && current != "## Журнал" {
				sections[current] = []string{}
			}
			if !standardTicketSection(current) && current != "## Журнал" {
				extra = append(extra, current)
			}
			continue
		}
		if current == "" {
			if strings.TrimSpace(line) == "" {
				continue // a blank line alone would empty the section of the ticket
			}
			current = "## Что сделать"
		}
		if current == "## Журнал" {
			continue
		}
		sections[current] = append(sections[current], line)
		if !standardTicketSection(current) {
			extra = append(extra, line)
		}
	}
	return sections, extra
}

var sectionAliases = map[string]string{"## Постановка": "## Вход", "## Чем проверить": "## Приёмка"}

// standardTicketSections — разделы шаблона тикета в их порядке.
var standardTicketSections = []string{"## Вход", "## Что сделать", "## Приёмка", "## План"}

func standardTicketSection(section string) bool {
	return slices.Contains(standardTicketSections, section)
}

func replaceTicketSections(template string, sections map[string][]string, extra []string) string {
	lines := strings.Split(template, "\n")
	hasPlan := slices.Contains(lines, "## План")
	var out []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		// «Вход» в шаблоне нет: раздел из текста встаёт перед «Что сделать».
		if intake := trimBlankEdges(sections["## Вход"]); line == "## Что сделать" && len(intake) > 0 {
			out = append(out, "## Вход")
			out = append(out, intake...)
			out = append(out, "")
		}
		if standardTicketSection(line) {
			out = append(out, line)
			out = append(out, trimBlankEdges(sections[line])...)
			for i+1 < len(lines) && lines[i+1] == "" {
				i++
			}
			out = append(out, "")
			continue
		}
		if line == "## Журнал" && len(extra) > 0 {
			out = append(out, extra...)
			out = append(out, "")
		}
		if line == "## Журнал" && !hasPlan {
			if plan := trimBlankEdges(sections["## План"]); len(plan) > 0 {
				out = append(out, "## План")
				out = append(out, plan...)
				out = append(out, "")
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func trimBlankEdges(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func opener(s string) string {
	lines := journalLines(s)
	if len(lines) == 0 {
		return ""
	}
	first, _, _ := strings.Cut(lines[0], "\n")
	part := strings.SplitN(first, " — ", 2)
	if len(part) != 2 {
		return ""
	}
	fields := strings.Fields(part[0])
	if len(fields) == 0 || fields[len(fields)-1] != "открыт" {
		return ""
	}
	return strings.TrimSpace(part[1])
}

func journalLines(s string) []string {
	records := journalRecords(parseTicketBody(s))
	entries := make([]string, 0, len(records))
	for _, record := range records {
		entries = append(entries, strings.Join(record, "\n"))
	}
	return entries
}

func journalRecordHeader(record string) string {
	header, _, _ := strings.Cut(record, "\n")
	return header
}

// journalRecords are the records with all their lines, dated or not, for showing and rewriting them. What a record says of
// the time and the status is read by taskstate.JournalRecords.
func journalRecords(doc ticketDocument) [][]string {
	var records [][]string
	for _, section := range doc.sections {
		if section.heading != "## Журнал" {
			continue
		}
		var current []string
		flush := func() {
			for len(current) > 0 && strings.TrimSpace(current[len(current)-1]) == "" {
				current = current[:len(current)-1]
			}
			if len(current) > 0 {
				records = append(records, current)
			}
			current = nil
		}
		for _, line := range section.lines {
			if strings.HasPrefix(line, "- ") {
				flush()
				current = []string{line}
			} else if len(current) > 0 {
				current = append(current, line)
			}
		}
		flush()
	}
	return records
}

func allJournalLines(doc ticketDocument) ([]string, bool) {
	var lines []string
	found := false
	for _, section := range doc.sections {
		if section.heading != "## Журнал" {
			continue
		}
		found = true
		lines = append(lines, section.lines...)
	}
	return lines, found
}

func checkSections(s string) (found, filled bool) {
	for _, heading := range []string{"## Приёмка", "## Чем проверить"} {
		body, ok := sectionBody(s, heading)
		if !ok {
			continue
		}
		found = true
		if strings.TrimSpace(body) != "" {
			filled = true
		}
	}
	return found, filled
}

// noCheck — раздел проверки есть, но ни один не заполнен.
func noCheck(s string) bool {
	found, filled := checkSections(s)
	return found && !filled
}

func sectionBody(s, heading string) (string, bool) {
	doc := parseTicketBody(s)
	for _, section := range doc.sections {
		if section.heading == heading {
			return strings.Join(section.lines, "\n"), true
		}
	}
	return "", false
}

func executor(s string) string {
	return strings.TrimSpace(headerValue(s, executorPrefix))
}

func headerValue(s, prefix string) string {
	head, _ := taskstate.Header(s)
	return lineValue(head, prefix)
}
func removeExecutor(s string) string {
	return removeHeaderLine(s, executorPrefix)
}

func removeHeaderLine(s, prefix string) string {
	head, rest := taskstate.Header(s)
	lines := strings.Split(head, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !strings.HasPrefix(line, prefix) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n") + rest
}

func setExecutor(s, n string) string {
	return setHeaderValue(s, executorPrefix, n)
}

func setStatus(s, n string) string {
	line := statusPrefix + n
	head, rest := taskstate.Header(s)
	ls := strings.Split(head, "\n")
	if i, _, ok := taskstate.StatusLine(s); ok {
		ls[i] = line
		return strings.Join(ls, "\n") + rest
	}
	if i := titleLine(ls); i >= 0 {
		return strings.Join(slices.Insert(ls, i+1, "", line), "\n") + rest
	}
	return line + "\n" + s
}

func titleLine(header []string) int {
	first := slices.IndexFunc(header, func(line string) bool { return strings.TrimSpace(line) != "" })
	if first >= 0 && !strings.HasPrefix(header[first], "# ") {
		return -1
	}
	return first
}

func journal(s, line string) string {
	ls, headings := ticketLines(s)
	idx := -1
	for i, l := range ls {
		if headings[i] && l == "## Журнал" {
			idx = i
		}
	}
	if idx < 0 {
		return strings.TrimRight(s, "\n") + "\n\n## Журнал\n" + line + "\n"
	}
	at := len(ls)
	for i := idx + 1; i < len(ls); i++ {
		if headings[i] {
			at = i
			break
		}
	}
	if at > idx+1 && ls[at-1] == "" {
		at--
	}
	ls = append(ls[:at], append([]string{line}, ls[at:]...)...)
	return strings.Join(ls, "\n")
}

func splitPlanItem(value string) (string, string, error) {
	name, command, ok := strings.Cut(value, ":")
	name, command = strings.TrimSpace(name), strings.TrimSpace(command)

	if !ok || !planNameRE.MatchString(name) || command == "" {
		return name, command, errors.New("plan item needs 'NAME: COMMAND' with a lowercase name and non-empty command")
	}
	return name, command, nil
}

func planItems(body string) []planJSON {
	var items []planJSON
	exact, alike := planHeadings(body)
	if exact > 1 {
		items = append(items, planJSON{Invalid: "plan section appears more than once"})
	}
	if alike > 0 {
		items = append(items, planJSON{Invalid: "plan heading must be exactly '## План'"})
	}
	section, ok := sectionBody(body, "## План")
	if !ok {
		// Без раздела план пуст, но обязательные пункты из журнала никуда не деваются.
		return append(items, missingRequired(body, nil)...)
	}
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(section, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.HasPrefix(line, "- ") {
			items = append(items, planJSON{Cmd: strings.TrimSpace(line), Invalid: "plan lines must use '- NAME: COMMAND'"})
			continue
		}
		name, command, err := splitPlanItem(strings.TrimPrefix(line, "- "))
		if err == nil && seen[name] {
			err = fmt.Errorf("plan name %q appears more than once", name)
		}
		if err != nil {
			items = append(items, planJSON{Name: name, Cmd: command, Invalid: err.Error()})
			continue
		}
		seen[name] = true
		why, skipped := planSkipReason(body, name)
		pin, required := requiredPlan(body)[name]
		item := planJSON{Name: name, Cmd: command, Skipped: skipped, Why: why, Required: required}
		if required {
			// Пропуск обязательного пункта не действует, даже вписанный в журнал руками; команда — та, что добавлена.
			item.Skipped, item.Why = false, ""
			item.Invalid = pin.invalid(name, command)
		}
		items = append(items, item)
	}
	return append(items, missingRequired(body, seen)...)
}

// missingRequired — обязательные пункты, убранные из плана правкой текста: закрытие их не пропускает.
func missingRequired(body string, present map[string]bool) []planJSON {
	var items []planJSON
	req := requiredPlan(body)
	for _, name := range slices.Sorted(maps.Keys(req)) {
		if !present[name] {
			items = append(items, planJSON{Name: name, Cmd: req[name].cmd, Required: true, Missing: true, Invalid: fmt.Sprintf("required plan item %q is missing from ## План", name)})
		}
	}
	return items
}

// isLineEnd — любой конец строки, который редактор или Markdown покажет переносом.
func isLineEnd(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' || r == '\u0085'
}

// notInLine — символ, которому не место в однострочном вводе: управляющий (кроме табуляции) или разделитель
// строк и абзацев Unicode.
func notInLine(r rune) bool {
	return r != '\t' && unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp)
}

// requiredPin — команда обязательного пункта; conflict — строки «обязательный» расходятся в команде: tk таких
// не пишет (повтор с другой командой он отвергает), значит, тикет правлен руками, и верной команды не знает.
type requiredPin struct {
	cmd      string
	conflict bool
}

// invalid — почему пункт name с командой command не годится как обязательный; пусто — годится.
func (p requiredPin) invalid(name, command string) string {
	switch {
	case p.conflict:
		return fmt.Sprintf("required plan item %q has --required lines with different commands or not on a journal line of their own: the ticket was edited by hand", name)
	case p.cmd != "" && command != p.cmd:
		return fmt.Sprintf("required plan item %q runs %q, but it is pinned with --required to %q", name, command, p.cmd)
	}
	return ""
}

// requiredPlan — пункты, добавленные с --required, и их команды; однажды обязательный остаётся обязательным.
// Строки ищутся по всему тикету и делятся любым концом строки: правка разметки журнала (заголовок, лишний
// раздел, `\r` или U+2028 перед строкой) не должна снимать обязательность, а лишняя строка её только добавляет.
func requiredPlan(body string) map[string]requiredPin {
	req := map[string]requiredPin{}
	clean := map[string]int{}
	for _, l := range strings.FieldsFunc(body, isLineEnd) {
		if m := planAddRE.FindStringSubmatch(l); m != nil && m[2] != "" {
			name, command := m[3], m[4]
			clean[name]++
			if p, ok := req[name]; !ok {
				req[name] = requiredPin{cmd: command}
			} else if p.cmd != command {
				req[name] = requiredPin{cmd: p.cmd, conflict: true}
			}
			continue
		}
		if m := planRepinRE.FindStringSubmatch(l); m != nil {
			name, old, next := m[2], m[3], m[4]
			clean[name]++
			p, ok := req[name]
			if !ok || p.cmd != old || p.conflict {
				req[name] = requiredPin{cmd: p.cmd, conflict: true}
			} else {
				req[name] = requiredPin{cmd: next}
			}
		}
	}
	// Запись «обязательный» в любом месте текста, которая не разбирается целой строкой журнала (склеена с соседней
	// любым символом, с невидимым символом в начале), — правка руками: пункт неверен, а не снят.
	mentions := map[string]int{}
	for _, m := range requiredMentionRE.FindAllStringSubmatch(body, -1) {
		mentions[m[1]]++
	}
	for name, n := range mentions {
		if n != clean[name] {
			req[name] = requiredPin{cmd: req[name].cmd, conflict: true}
		}
	}
	return req
}

// planHeadings считает заголовки «## План» и похожие на него (регистр, пробелы, `\r`, двоеточие, иное число
// `#`): похожий план не исполнился бы, и тикет закрылся бы мимо него.
func planHeadings(body string) (exact, alike int) {
	notLetter := func(r rune) bool { return !unicode.IsLetter(r) }
	for line, code := range taskstate.Lines(body) {
		if code {
			continue
		}
		if line == "## План" {
			exact++
			continue
		}
		s := strings.TrimFunc(line, func(r rune) bool { return notLetter(r) && r != '#' })
		if rest, ok := strings.CutPrefix(s, "#"); ok && strings.ToLower(strings.TrimFunc(rest, notLetter)) == "план" {
			alike++
		}
	}
	return exact, alike
}

func validatePlanSection(body string) error {
	for _, item := range planItems(body) {
		if item.Invalid != "" {
			return errors.New(item.Invalid)
		}
	}
	return nil
}

// planSkipReason — причина последнего пропуска пункта; пропуск до последнего добавления пункта с тем же
// именем или до его возврата (tk unskip) к пункту больше не относится.
func planSkipReason(body, name string) (string, bool) {
	lines := journalLines(body)
	for i := len(lines) - 1; i >= 0; i-- {
		line := journalRecordHeader(lines[i])
		if m := planAddRE.FindStringSubmatch(line); m != nil && m[3] == name {
			return "", false
		}
		if m := planUnskipRE.FindStringSubmatch(line); m != nil && m[1] == name {
			return "", false
		}
		if m := planSkipRE.FindStringSubmatch(line); m != nil && m[1] == name {
			return strings.TrimSpace(m[2]), true
		}
	}
	return "", false
}

func addPlanItem(t task, o options, out, errout io.Writer) int {
	name, command, err := splitPlanItem(o.add)
	if err != nil {
		return fail(errout, err)
	}
	for _, item := range planItems(t.body) {
		if item.Name == name && !item.Missing {
			fmt.Fprintf(errout, "tk: plan name %q already exists\n", name)
			return exitUsage
		}
	}
	if pin, ok := requiredPlan(t.body)[name]; ok {
		if why := pin.invalid(name, command); why != "" {
			fmt.Fprintf(errout, "tk: %s; a required item keeps its command\n", why)
			return exitUsage
		}
	}
	line := "- " + name + ": " + command
	entry := fmt.Sprintf("- %s план — %s: добавлен пункт %s", time.Now().Format("2006-01-02 15:04"), o.by, name)
	if o.required {
		if err := checkPlanSyntax(command); err != nil {
			fmt.Fprintf(errout, "tk: required plan command has invalid bash syntax: %v\n", err)
			return exitUsage
		}
	}
	root := o.baseRoot
	if root == "" {
		root = filepath.Dir(filepath.Dir(filepath.Dir(t.path)))
	}
	if err := validatePlanCommandNameAt(command, root); err != nil {
		fmt.Fprintf(errout, "tk: %v\n", err)
		return exitUsage
	}
	if o.required {
		entry = fmt.Sprintf("- %s план — %s: добавлен обязательный пункт %s: %s", time.Now().Format("2006-01-02 15:04"), o.by, name, command)
	}
	t.body = insertPlanLine(t.body, line)
	t.body = journal(t.body, entry)
	if err := writeTask(t.path, t.body); err != nil {
		return fail(errout, err)
	}
	fmt.Fprintf(out, "%s plan added\n", t.slug)
	return 0
}

var errPlanItemMustBeCommand = errors.New(`plan item must start with a command available in PATH, a Bash builtin, or an existing file (e.g. "go test ./...")`)

// validatePlanCommandNameAt refuses an item that surely is not a command: its first statement is a simple command
// whose first word is a plain literal (no quotes, escapes, globs or expansions) that is neither a program in PATH,
// a Bash builtin or keyword, nor an existing file under root, the directory where tk check runs the item. Any other
// form passes: the check only catches prose, it does not prove that the item runs. In a && b, a || b and a | b the
// left side is the first statement.
func validatePlanCommandNameAt(command, root string) error {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		var syntaxErr syntax.ParseError
		if !errors.As(err, &syntaxErr) {
			return fmt.Errorf("cannot parse plan command: %w", err)
		}
		// Unbalanced quotes (prose with an apostrophe): judge the first field as written.
		fields := strings.Fields(command)
		if len(fields) == 0 {
			return errPlanItemMustBeCommand
		}
		return validatePlanCommandWord(fields[0], root)
	}
	if len(file.Stmts) == 0 {
		return nil
	}
	cmd := file.Stmts[0].Cmd
	// The left side of a && b, a || b and a | b runs first.
	for bin, ok := cmd.(*syntax.BinaryCmd); ok; bin, ok = cmd.(*syntax.BinaryCmd) {
		cmd = bin.X.Cmd
	}
	call, ok := cmd.(*syntax.CallExpr)
	// A prefix assignment (PATH=bin:$PATH tool) can change where the word is found: not judged.
	if !ok || len(call.Args) == 0 || len(call.Assigns) > 0 {
		return nil
	}
	return validatePlanCommandWord(plainPlanWord(call.Args[0]), root)
}

// plainPlanWord — the word if it is one unquoted literal; otherwise "". validatePlanCommandWord passes a literal
// with escapes, globs, braces, a tilde or an expansion.
func plainPlanWord(word *syntax.Word) string {
	if len(word.Parts) != 1 {
		return ""
	}
	lit, ok := word.Parts[0].(*syntax.Lit)
	if !ok {
		return ""
	}
	return lit.Value
}

func validatePlanCommandWord(word, root string) error {
	if word == "" || strings.ContainsAny(word, `\*?[]{}~$"'`+"`") {
		return nil
	}
	if strings.ContainsRune(word, os.PathSeparator) {
		path := word
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return nil
		}
		return errPlanItemMustBeCommand
	}
	if shellcmd.IsBashBuiltinOrKeyword(word) {
		return nil
	}
	// ErrDot: found through "." in PATH; bash runs it too.
	if _, err := exec.LookPath(word); err == nil || errors.Is(err, exec.ErrDot) {
		return nil
	}
	return errPlanItemMustBeCommand
}

func checkPlanSyntax(command string) error {
	cmd := exec.Command("/bin/bash", "--norc", "--noprofile", "-n", "-c", command)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("bash -n: %w: %s", err, strings.TrimSpace(output.String()))
	}
	return nil
}

func repinPlanItem(t task, o options, out, errout io.Writer) int {
	s := session()
	if s == "" {
		fmt.Fprintln(errout, "tk: --repin requires a current session")
		return exitUsage
	}
	if strings.TrimSpace(o.why) == "" {
		fmt.Fprintln(errout, "tk: plan --repin has no --why reason; pass --why TEXT to record why the command changed")
	}
	name, command, err := splitPlanItem(o.repin)
	if err != nil {
		return fail(errout, err)
	}
	if requiredMentionRE.MatchString(command) || requiredMentionRE.MatchString(o.why) {
		fmt.Fprintln(errout, "tk: --repin command and reason cannot contain a required plan journal record")
		return exitUsage
	}
	if err := checkPlanSyntax(command); err != nil {
		fmt.Fprintf(errout, "tk: repinned command has invalid bash syntax: %v\n", err)
		return exitUsage
	}
	if err := checkRepinPermission(t.body, name, s); err != nil {
		fmt.Fprintf(errout, "tk: %v\n", err)
		return exitUsage
	}
	pin, err := checkRepinPlanItem(t.body, name, command)
	if err != nil {
		fmt.Fprintf(errout, "tk: %v\n", err)
		return exitUsage
	}

	why := o.why
	if strings.TrimSpace(why) == "" {
		why = "без причины"
	}
	entry, err := repinJournalEntry(time.Now().Format("2006-01-02 15:04"), s, name, pin.cmd, command, markedJournalTextFor(o, "--why", why))
	if err != nil {
		fmt.Fprintf(errout, "tk: %v\n", err)
		return exitUsage
	}
	oldLine := "- " + name + ": " + pin.cmd
	newLine := "- " + name + ": " + command
	body, replaced := replacePlanLine(t.body, oldLine, newLine)
	if !replaced {
		fmt.Fprintf(errout, "tk: required plan item %q was edited by hand\n", name)
		return exitUsage
	}
	body = journal(body, entry)
	if !requiredPlanAfterRepin(t.body, body, name, command) {
		fmt.Fprintf(errout, "tk: required plan item %q would be edited by hand\n", name)
		return exitUsage
	}
	if err := writeTask(t.path, body); err != nil {
		return fail(errout, err)
	}
	fmt.Fprintf(out, "%s plan repinned\n", t.slug)
	return 0
}

func checkRepinPermission(body, name, currentSession string) error {
	if owner := executor(body); owner != "" && strings.EqualFold(owner, currentSession) {
		return errors.New("the ticket executor cannot repin its required plan item")
	}
	for _, line := range strings.FieldsFunc(body, isLineEnd) {
		if m := executorHistoryRE.FindStringSubmatch(line); m != nil && strings.EqualFold(m[1], currentSession) {
			return errors.New("a current or previous executor cannot repin a required plan item")
		}
		if m := planAddRE.FindStringSubmatch(line); m != nil && m[2] != "" && m[3] == name && strings.EqualFold(m[1], currentSession) {
			return errors.New("the author of a required pin cannot repin it")
		}
		if m := planRepinRE.FindStringSubmatch(line); m != nil && m[2] == name && strings.EqualFold(m[1], currentSession) {
			return errors.New("a previous repin author cannot repin the item again")
		}
	}
	return nil
}

func checkRepinPlanItem(body, name, command string) (requiredPin, error) {
	pin, ok := requiredPlan(body)[name]
	if !ok || pin.conflict || pin.cmd == "" {
		return requiredPin{}, fmt.Errorf("required plan item %q is missing or edited by hand", name)
	}
	if pin.cmd == command {
		return requiredPin{}, fmt.Errorf("required plan item %q already has that command", name)
	}
	present := false
	for _, item := range planItems(body) {
		if item.Name != name || !item.Required || item.Invalid != "" || item.Missing || item.Skipped {
			continue
		}
		if item.Cmd != pin.cmd {
			return requiredPin{}, fmt.Errorf("required plan item %q was edited by hand", name)
		}
		present = true
	}
	if !present {
		return requiredPin{}, fmt.Errorf("required plan item %q is missing from ## План", name)
	}
	return pin, nil
}

func requiredPlanAfterRepin(before, after, name, command string) bool {
	oldPins, newPins := requiredPlan(before), requiredPlan(after)
	oldPin, existed := oldPins[name]
	newPin, exists := newPins[name]
	if !existed || oldPin.conflict || !exists || newPin.conflict || newPin.cmd != command {
		return false
	}
	for pinName, old := range oldPins {
		if pinName == name {
			continue
		}
		next, ok := newPins[pinName]
		if !ok || next != old || next.conflict {
			return false
		}
	}
	for pinName, next := range newPins {
		if pinName == name {
			continue
		}
		if old, ok := oldPins[pinName]; !ok || next != old {
			return false
		}
	}
	return true
}

func repinJournalEntry(stamp, currentSession, name, oldCommand, newCommand, why string) (string, error) {
	entry := fmt.Sprintf("- %s план — %s: перезакреплён обязательный пункт %s: %s → %s — %s", stamp, currentSession, name, oldCommand, newCommand, why)
	match := planRepinRE.FindStringSubmatch(entry)
	var delimiters []string
	for _, value := range []string{currentSession, name, oldCommand, newCommand, why} {
		for _, delimiter := range []string{" → ", " — "} {
			if strings.Contains(value, delimiter) && !slices.Contains(delimiters, delimiter) {
				delimiters = append(delimiters, delimiter)
			}
		}
	}
	if match != nil && match[1] == currentSession && match[2] == name && match[3] == oldCommand && match[4] == newCommand && match[5] == why && !strings.Contains(why, " → ") {
		return entry, nil
	}
	if len(delimiters) == 0 {
		delimiters = []string{" → ", " — "}
	}
	return "", fmt.Errorf("journal delimiter %s prevents unambiguous repin record", strings.Join(delimiters, " and "))
}

func replacePlanLine(body, old, replacement string) (string, bool) {
	lines, headings := ticketLines(body)
	start, end := -1, len(lines)
	for i, line := range lines {
		if headings[i] && line == "## План" {
			if start >= 0 {
				return body, false
			}
			start = i + 1
			continue
		}
		if start >= 0 && headings[i] {
			end = i
			break
		}
	}
	if start < 0 {
		return body, false
	}
	found := -1
	for i := start; i < end; i++ {
		if lines[i] == old {
			if found >= 0 {
				return body, false
			}
			found = i
		}
	}
	if found < 0 {
		return body, false
	}
	lines[found] = replacement
	return strings.Join(lines, "\n"), true
}

func insertPlanLine(body, line string) string {
	lines, headings := ticketLines(body)
	start, end := -1, len(lines)
	for i, current := range lines {
		if headings[i] && current == "## План" {
			start = i + 1
			continue
		}
		if start >= 0 && headings[i] {
			end = i
			break
		}
	}
	if start < 0 {
		for i, current := range lines {
			if headings[i] && current == "## Журнал" {
				lines = append(lines[:i], append([]string{"## План", line, ""}, lines[i:]...)...)
				return strings.Join(lines, "\n")
			}
		}
		return strings.TrimRight(body, "\n") + "\n\n## План\n" + line + "\n"
	}
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	lines = append(lines[:end], append([]string{line}, lines[end:]...)...)
	return strings.Join(lines, "\n")
}

func skipPlanItem(t task, o options, out, errout io.Writer) int {
	found := false
	for _, item := range planItems(t.body) {
		if item.Name == o.item {
			found = true
			if item.Required {
				fmt.Fprintf(errout, "tk: plan item %q is required (added with --required) and cannot be skipped; make it pass, tk done runs it\n", o.item)
				return exitUsage
			}
			break
		}
	}
	if !found {
		fmt.Fprintf(errout, "tk: plan name %q not found\n", o.item)
		return exitNone
	}
	if strings.TrimSpace(o.why) == "" {
		fmt.Fprintln(errout, "tk: skip has no --why reason; pass --why TEXT to record why the plan item was skipped")
	}
	line := fmt.Sprintf("- %s план — %s: пропущен: %s — %s", time.Now().Format("2006-01-02 15:04"), o.by, o.item, markedJournalTextFor(o, "--why", o.why))
	body := journal(t.body, line)
	if err := writeTask(t.path, body); err != nil {
		return fail(errout, err)
	}
	fmt.Fprintf(out, "%s plan skipped\n", t.slug)
	return 0
}

// unskipPlanItem снимает действующий пропуск пункта строкой журнала: команда пункта в «## План» не меняется,
// пропуск в истории остаётся, а check и done снова исполняют пункт. Пункт без пропуска — ошибка: возврат
// не пишется впрок и не подменяет пропуск, сделанный после него.
func unskipPlanItem(t task, o options, out, errout io.Writer) int {
	for _, item := range planItems(t.body) {
		if item.Name != o.item || item.Missing {
			continue
		}
		if item.Invalid != "" {
			fmt.Fprintf(errout, "tk: plan item %q is invalid: %s\n", o.item, item.Invalid)
			return exitUsage
		}
		if !item.Skipped {
			fmt.Fprintf(errout, "tk: plan item %q is not skipped; nothing to return\n", o.item)
			return exitUsage
		}
		if strings.TrimSpace(o.why) == "" {
			fmt.Fprintln(errout, "tk: unskip has no --why reason; pass --why TEXT to record why the plan item was returned")
			o.why = "без причины"
		}
		line := fmt.Sprintf("- %s план — %s: возвращён: %s — %s", time.Now().Format("2006-01-02 15:04"), o.by, o.item, markedJournalTextFor(o, "--why", o.why))
		if err := writeTask(t.path, journal(t.body, line)); err != nil {
			return fail(errout, err)
		}
		fmt.Fprintf(out, "%s plan item %s returned; tk check runs it again\n", t.slug, o.item)
		return 0
	}
	fmt.Fprintf(errout, "tk: plan name %q not found\n", o.item)
	return exitNone
}

type planResult struct {
	item    planJSON
	exit    int
	stderr  string
	warned  bool
	skipped bool
	stopped bool
}

// shellEnvDropped — переменные, которые убираются из окружения пункта плана вместе с LD_*, MALLOC_* и
// BASH_FUNC_* (см. runPlanItem): стартовые bash и остальной список UNSECURE_ENVVARS glibc без TMPDIR — тот кода
// не грузит, а командам проверки нужен.
var shellEnvDropped = []string{"BASH_ENV", "ENV", "SHELLOPTS", "BASHOPTS",
	"GCONV_PATH", "GETCONF_DIR", "GLIBC_TUNABLES", "HOSTALIASES", "LOCALDOMAIN", "LOCPATH", "NIS_PATH", "NLSPATH",
	"RESOLV_HOST_CONF", "RES_OPTIONS", "TZDIR"}

var cancelByStopWithObserver = proc.CancelByStopWithObserver

// degradedStopWarning — предупреждение, когда отмена остановила только прямого потомка.
const degradedStopWarning = "остановлен только прямой потомок: pidfd недоступен"

func runPlanItem(root string, item planJSON, timeout time.Duration, warning io.Writer) planResult {
	ctx, stopOnSignal := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopOnSignal()
	return runPlanItemContext(ctx, root, item, timeout, warning)
}

func runPlanItemContext(ctx context.Context, root string, item planJSON, timeout time.Duration, warning io.Writer) planResult {
	// bash — по абсолютному пути, без файлов старта и без того в окружении, что меняет сам bash, а не команду:
	// BASH_ENV, ENV, функция BASH_FUNC_* или ~/.bashrc (bash читает его и в -c при SSH_CLIENT без SHLVL)
	// исполнились бы раньше команды и подменили бы её итог, SHELLOPTS=noexec не дал бы ей исполниться (выход 0),
	// BASHOPTS меняет опции; LD_* и прочие переменные, которые glibc сама убирает у setuid-программ (GCONV_PATH,
	// LOCPATH, …), подкладывают bash свой код
	cmd := exec.CommandContext(ctx, "/bin/bash", "--norc", "--noprofile", "-c", item.Cmd)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return strings.HasPrefix(name, "BASH_FUNC_") || strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "MALLOC_") ||
			slices.Contains(shellEnvDropped, name)
	})
	cmd.Dir = root
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var cancelDegraded bool
	if err := cancelByStopWithObserver(cmd, 0, syscall.SIGKILL, func(degraded bool, _ error) { cancelDegraded = degraded }); err != nil {
		return planResult{item: item, exit: 1, stderr: err.Error()}
	}
	// stderr — в файл, не в трубу: оставленный пунктом фоновый процесс держал бы трубу открытой, и Wait
	// ждал бы его после выхода bash. Остаток группы после выхода bash убивается: проверка не оставляет процессов.
	stderr, err := os.CreateTemp("", "tk-plan-*")
	if err != nil {
		return planResult{item: item, exit: 1, stderr: firstLine(err.Error())}
	}
	defer os.Remove(stderr.Name())
	defer stderr.Close()
	cmd.Stderr = stderr
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	timer := time.NewTimer(timeout)
	warned := false
	select {
	case err = <-done:
		timer.Stop()
	case <-timer.C:
		fmt.Fprintf(warning, "tk: plan item %q is still running after %s; waiting. If it is stuck, press Ctrl+C to stop this command and tk check/done.\n", item.Name, timeout)
		warned = true
		err = <-done
	}
	if cancelDegraded {
		fmt.Fprintln(os.Stderr, degradedStopWarning)
	}
	if cmd.Process != nil {
		// ESRCH — группа уже пуста: остатков нет.
		if _, stopErr := proc.StopChildGroup(cmd, 0, syscall.SIGKILL); stopErr != nil {
			return planResult{item: item, exit: 1, stderr: "stop leftover processes: " + stopErr.Error()}
		}
	}
	result := planResult{item: item, stderr: firstLine(readHead(stderr.Name())), warned: warned, stopped: ctx.Err() != nil}
	if err == nil {
		if result.stopped {
			// Прерванный план не пройден, даже если пункт успел выйти с 0: следующие пункты не запускались.
			result.exit = 1
			result.stderr = "interrupted"
		}
		return result
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.exit = exitErr.ExitCode()
	} else {
		result.exit = 1
		result.stderr = firstLine(err.Error())
	}
	return result
}

// readHead — начало файла вывода: пункту нужна только первая строка stderr.
func readHead(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return err.Error()
	}
	defer f.Close()
	buf := make([]byte, 4096)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err.Error()
	}
	return string(buf[:n])
}

func firstLine(value string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(value), "\n")
	return strings.TrimSpace(line)
}

func runPlan(root string, t task, timeout time.Duration, warning io.Writer) []planResult {
	items := planItems(t.body)
	results := make([]planResult, 0, len(items))
	for _, item := range items {
		if item.Invalid != "" {
			results = append(results, planResult{item: item, stderr: item.Invalid})
		} else if item.Skipped {
			results = append(results, planResult{item: item, skipped: true})
		} else {
			result := runPlanItem(root, item, timeout, warning)
			results = append(results, result)
			if result.stopped {
				break
			}
		}
	}
	return results
}

func checkPlan(root string, t task, timeout time.Duration, out io.Writer) int {
	return checkPlanWithWriters(root, t, timeout, out, io.Discard)
}

func checkPlanWithWriters(root string, t task, timeout time.Duration, out, warning io.Writer) int {
	results := runPlan(root, t, timeout, warning)
	if len(results) == 0 {
		fmt.Fprintln(out, "no plan")
		return 0
	}
	failed := false
	for _, result := range results {
		if result.item.Invalid != "" {
			failed = true
			fmt.Fprintf(out, "%s: invalid, %s\n", result.item.label(), result.item.Invalid)
			continue
		}
		if result.skipped {
			fmt.Fprintf(out, "%s: skipped — %s\n", result.item.Name, result.item.Why)
			continue
		}
		if result.exit == 0 {
			fmt.Fprintf(out, "%s: ok\n", result.item.Name)
			continue
		}
		failed = true
		fmt.Fprint(out, planFailure(result))
	}
	if failed {
		return exitNone
	}
	return 0
}

func planFailure(result planResult) string {
	if result.item.Invalid != "" {
		return fmt.Sprintf("%s: invalid, %s\n", result.item.label(), result.stderr)
	}
	if result.stderr != "" {
		return fmt.Sprintf("%s: exit %d, %s\n", result.item.Name, result.exit, result.stderr)
	}
	return fmt.Sprintf("%s: exit %d\n", result.item.Name, result.exit)
}

func executePlan(root string, t *task, timeout time.Duration, errout io.Writer) int {
	var failed []planResult
	for _, result := range runPlan(root, *t, timeout, errout) {
		if result.skipped {
			continue
		}
		if result.item.Invalid != "" || result.exit != 0 {
			failed = append(failed, result)
		}
	}
	if len(failed) == 0 {
		return 0
	}
	fmt.Fprintln(errout, "tk: plan checks failed:")
	for _, result := range failed {
		fmt.Fprint(errout, strings.TrimSuffix(planFailure(result), "\n"), "\n")
	}
	return exitNone
}

type glintReport struct {
	Summary *struct {
		Total *int `json:"total"`
	} `json:"summary"`
	Issues     *[]glintFinding `json:"issues"`
	Advisories []glintFinding  `json:"advisories"`
	Stats      struct {
		RulesPanicked []string `json:"rulesPanicked"`
	} `json:"stats"`
}

type glintFinding struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Context  struct {
		Function string `json:"function"`
	} `json:"context"`
}

func checkGlint(root string, flags ...string) (glintReport, error) {
	if _, err := os.Stat(filepath.Join(root, ".glint.yaml")); errors.Is(err, os.ErrNotExist) {
		return glintReport{}, nil
	} else if err != nil {
		return glintReport{}, fmt.Errorf("inspect .glint.yaml: %w", err)
	}
	path, err := exec.LookPath("glint")
	if err != nil {
		return glintReport{}, fmt.Errorf("find glint in PATH: %w", err)
	}
	cmd := exec.Command(path, append([]string{"check", ".", "-s", "low", "-o", "json"}, flags...)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	dec := json.NewDecoder(&stdout)
	var report glintReport
	if err := dec.Decode(&report); err != nil {
		if runErr != nil {
			return glintReport{}, fmt.Errorf("glint check failed (%w): %s", runErr, strings.TrimSpace(stderr.String()))
		}
		return glintReport{}, fmt.Errorf("parse glint JSON: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return glintReport{}, errors.New("parse glint JSON: trailing data")
		}
		return glintReport{}, fmt.Errorf("parse glint JSON: %w", err)
	}
	if report.Summary == nil || report.Summary.Total == nil || report.Issues == nil || *report.Summary.Total < 0 {
		return glintReport{}, errors.New("parse glint JSON: missing summary.total or issues")
	}
	if names := report.Stats.RulesPanicked; len(names) > 0 {
		return glintReport{}, fmt.Errorf("glint rules panicked, their findings are not counted: %s", strings.Join(names, ", "))
	}
	if runErr != nil && len(*report.Issues) == 0 && *report.Summary.Total == 0 {
		return glintReport{}, fmt.Errorf("glint check failed: %s", strings.TrimSpace(stderr.String()))
	}
	return report, nil
}

func openDebtTicket(dir, slug string) (bool, error) {
	t, err := find(dir, slug)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return openStatus(t.status), nil
}

func openStatus(status string) bool {
	return slices.Contains([]string{"открыт", "в работе", "ждёт", "на проверке"}, status)
}

func prepareDone(t *task, o options, errout io.Writer) int {
	if noCheck(t.body) {
		fmt.Fprintln(errout, "tk: empty Приёмка; fill it with the work's acceptance criteria")
	}
	if strings.TrimSpace(o.check) == "" {
		fmt.Fprintln(errout, "tk: done has no --check verification; pass --check TEXT to record how the work was checked")
	}
	doer := executor(t.body)
	if o.doer != "" {
		doer = o.doer
	}
	if doer == "" || !nameRE.MatchString(doer) {
		fmt.Fprintln(errout, "tk: executor unknown or invalid; set Исполнитель or pass --doer NAME")
	} else if strings.EqualFold(doer, o.by) {
		fmt.Fprintln(errout, "tk: checker matches executor; pass --by NAME for an independent checker")
	}
	// Не отказ: свежий суб-агент исполнителя — независимый проверяющий, а сессия у него родительская.
	if s := session(); s != "" && strings.EqualFold(s, doer) {
		fmt.Fprintf(errout, "tk: checked from the executor's session %s: counts only as a check by a fresh sub-agent or a worker\n", s)
	}
	if o.glintDebt != "" {
		valid, err := openDebtTicket(filepath.Dir(t.path), o.glintDebt)
		if err != nil {
			return fail(errout, err)
		}
		if !valid {
			fmt.Fprintf(errout, "tk: glint debt ticket %q not found or not open\n", o.glintDebt)
			return exitNone
		}
	}
	if o.doer != "" {
		t.body = setExecutor(t.body, o.doer)
	}
	return 0
}

// glintStep — шаг glint в done: находки закрытие держат, пока их не связали с тикетами: high и critical — каждую со своим
// (splitGlintFindings), остальные — с тикетом долга.
// Идёт и тогда, когда graft gate засчитан: влитие пропускает находки low и medium.
// С тикетом долга новые против .glint-baseline находки только называются: закрытие они не держат.
func glintStep(t *task, o options, errout io.Writer) (checks doneChecks, code int) {
	if o.baseRoot == "" {
		return checks, 0
	}
	report, err := checkGlint(o.baseRoot)
	if err != nil {
		return checks, fail(errout, err)
	}
	if report.Summary == nil {
		return checks, 0
	}
	var tickets []task
	if slices.ContainsFunc(*report.Issues, glintFinding.serious) {
		if tickets, err = load(filepath.Dir(t.path)); err != nil {
			return checks, fail(errout, err)
		}
	}
	bare, own, lesser := splitGlintFindings(*report.Issues, tickets, t.slug)
	if len(bare) > 0 {
		refuseBareFindings(errout, bare)
		code = exitNone
	}
	checks.glintFindings, checks.glintOwn = *report.Summary.Total, own
	if o.glintDebt != "" {
		if code == 0 {
			checks.glintNew = reportGlintGrowth(errout, o.baseRoot)
		}
		return checks, code
	}
	if left := checks.glintFindings - len(own) - len(bare); left > 0 {
		fmt.Fprintf(errout, "tk: glint: %d findings; fix them or pass --glint-debt SLUG (an open ticket for all of them)\n", left)
		listGlintFindings(errout, left, lesser)
		code = exitNone
	}
	return checks, code
}

// reportGlintGrowth names the findings .glint-baseline does not list and returns their number. It only reports: a list
// that is absent or cannot be compared gives a message and 0.
func reportGlintGrowth(w io.Writer, root string) int {
	const name = ".glint-baseline"
	if _, err := os.Stat(filepath.Join(root, name)); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(w, "tk: no %s: glint debt is not compared; create it with glint check . -s low --write-baseline %s\n", name, name)
		return 0
	}
	report, err := checkGlint(root, "--baseline", name)
	if err != nil {
		fmt.Fprintf(w, "tk: cannot compare with %s: %v; closing without the comparison\n", name, err)
		return 0
	}
	if report.Issues == nil {
		return 0
	}
	added := slices.Concat(*report.Issues, report.Advisories)
	if len(added) > 0 {
		fmt.Fprintf(w, "tk: glint debt grew by %d new findings; fix them or update %s in a separate change\n", len(added), name)
		listGlintFindings(w, len(added), added)
	}
	return len(added)
}

func listGlintFindings(w io.Writer, findings int, issues []glintFinding) {
	shown := min(len(issues), 10)
	for _, issue := range issues[:shown] {
		fmt.Fprintf(w, "%s %s:%d %s\n", issue.Severity, issue.File, issue.Line, issue.Rule)
	}
	if findings > shown {
		fmt.Fprintf(w, "… and %d more\n", findings-shown)
	}
}

// checkDone — всё, что done проверяет до записи: прежние условия, план, graft gate, glint и то, что тикет не
// изменился за время проверок (они идут минутами: новый пункт или пропуск иначе затёрся бы записью или прошёл
// мимо); дописанные заметки проверок не отменяют. Проверки идут без блокировки папки, чтобы заметки других не ждали их; сверка и запись — под ней: при
// коде 0 вызывающий держит её до записи и снимает release.
func checkDone(t *task, o options, errout io.Writer) (doneChecks, func(), int) {
	var checks doneChecks
	loaded := t.body
	if code := prepareDone(t, o, errout); code != 0 {
		return checks, nil, code
	}
	if code := executePlan(o.baseRoot, t, o.planLimit(), errout); code != 0 {
		return checks, nil, code
	}
	gate, code := graftGate(o.baseRoot, t, o, errout)
	if code != 0 {
		return checks, nil, code
	}
	if checks, code = glintStep(t, o, errout); code != 0 {
		return checks, nil, code
	}
	checks.gate = gate
	release, err := lockTasks(filepath.Dir(t.path))
	if err != nil {
		return checks, nil, fail(errout, err)
	}
	if code := ownTicketsOpen(filepath.Dir(t.path), checks.glintOwn, errout); code != 0 {
		release()
		return checks, nil, code
	}
	current, err := os.ReadFile(t.path)
	if err != nil {
		release()
		return checks, nil, fail(errout, err)
	}
	notes, ok := addedNotes(loaded, string(current))
	if !ok {
		release()
		fmt.Fprintf(errout, "tk: %s changed while plan checks ran; run done again\n", t.slug)
		return checks, nil, exitNone
	}
	if notes != "" {
		fmt.Fprintf(errout, "tk: added to the journal while plan checks ran:\n%s\n", notes)
	}
	checks.notes = notes
	return checks, release, 0
}

var noteRecordRE = regexp.MustCompile(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} note — `)

// addedNotes возвращает заметки, дописанные в конец журнала после loaded; false — в тикете изменилось что-то ещё.
func addedNotes(loaded, current string) (string, bool) {
	if current == loaded {
		return "", true
	}
	notes, ok := strings.CutPrefix(strings.TrimRight(journalSection(current), "\n"), strings.TrimRight(journalSection(loaded), "\n"))
	notes = strings.TrimPrefix(notes, "\n")
	if !ok || journal(loaded, notes) != current {
		return "", false
	}
	for line := range strings.SplitSeq(notes, "\n") {
		if !noteRecordRE.MatchString(line) && !strings.HasPrefix(line, noteIndent) {
			return "", false
		}
	}
	return notes, true
}

func transition(t task, o options, out, errout io.Writer) int {
	if o.cmd == "set" {
		return setTask(t, o, out, errout)
	}
	reportTransitionFindings(t, o, errout)
	if code, handled := guardClosedTransition(t, o, errout); handled {
		return code
	}
	if o.cmd == "start" {
		if code := refuseFrozenStart(o, errout); code != 0 {
			return code
		}
	}
	if code, handled := guardStart(t, o, out, errout); handled {
		return code
	}
	if code := refuseChangedDraft(t, o, errout); code != 0 {
		return code
	}
	if o.cmd == "wait" {
		if incompleteDatedMinute(o.until) {
			fmt.Fprintln(errout, "tk: --until has an incomplete minute; use a complete time such as 12:30")
			return exitUsage
		}
		if impossibleWaitDate(o.until) {
			fmt.Fprintf(errout, "tk: невозможная дата в начале --until %q; нужна настоящая: ГГГГ-ММ-ДД ЧЧ:ММ: чего ждём\n", o.until)
			return exitUsage
		}
		hint, hintErr := ownWaitHint(t, o.until)
		if hintErr != nil {
			fmt.Fprintf(errout, "tk: cannot read wait reference: %v\n", hintErr)
			return exitNone
		}
		if hint != "" {
			fmt.Fprintln(errout, "tk: "+hint)
		}
	}
	checks, release, code := prepareTransition(&t, o, errout)
	if code != 0 {
		return code
	}
	if release != nil {
		defer release()
	}
	if checks.notes != "" {
		t.body = journal(t.body, checks.notes)
	}
	next := transitionStatus(o.cmd)
	_, _, hadStatus := taskstate.StatusLine(t.body)
	body, err := transitionBody(t.body, &o, next, errout)
	if err != nil {
		return fail(errout, err)
	}
	body = setStatus(body, next)
	if o.cmd == "start" && !hadStatus {
		body = moveMetadataAfterStatus(body)
	}
	return commitTransition(t, o, next, body, checks, out, errout)
}

func reportTransitionFindings(t task, o options, errout io.Writer) {
	if (o.cmd == "reject" || o.cmd == "release") && strings.TrimSpace(o.why) == "" {
		fmt.Fprintf(errout, "tk: %s has no --why reason; pass --why TEXT to record the reason\n", o.cmd)
	}
	if o.cmd == "release" && t.status != "в работе" && t.status != "ждёт" {
		fmt.Fprintf(errout, "tk: release from status %s; use release for tickets in в работе or ждёт\n", t.status)
	}
}

var leadingISODateRE = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})`)
var leadingShortDateRE = regexp.MustCompile(`^(\d{1,2}\.\d{1,2})(?:\s|$)`)

func impossibleWaitDate(value string) bool {
	value = timearg.NormalizeSpaces(value)
	if m := leadingISODateRE.FindStringSubmatch(value); m != nil {
		_, err := time.ParseInLocation("2006-01-02", m[1], time.Local)
		return err != nil
	}
	if m := leadingShortDateRE.FindStringSubmatch(value); m != nil {
		parts := strings.Split(m[1], ".")
		day, dayErr := strconv.Atoi(parts[0])
		month, monthErr := strconv.Atoi(parts[1])
		if dayErr != nil || monthErr != nil {
			return true
		}
		m[1] = fmt.Sprintf("%02d.%02d", day, month)
		_, err := time.ParseInLocation("02.01", m[1], time.Local)
		return err != nil
	}
	return false
}

var incompleteMinuteExtraRE = regexp.MustCompile(`(?:\d{1,2}:\d[^\d\s:]|\d{1,2}[^\d\s:][^\s:]*:\d{1,2})`)

var incompleteDatedMinuteRE = regexp.MustCompile(`(?i)^(?:\d{4}-\d{2}-\d{2}|\d{1,2}\.\d{1,2})(?:\s+(?:(?:в|до|к|около)\s+)?|T)(?:\d{1,2}:[^\d\s:]+|\d{1,2}::|[^\d\s:]+:\d{1,2}|\d{1,2}\.\d+[^\d\s:]|` + incompleteMinuteExtraRE.String()[3:len(incompleteMinuteExtraRE.String())-1] + `)`)

func incompleteDatedMinute(value string) bool {
	return incompleteDatedMinuteRE.MatchString(timearg.NormalizeSpaces(value))
}

func guardClosedTransition(t task, o options, errout io.Writer) (int, bool) {
	if !taskstate.ClosedStatus(t.status) {
		return 0, false
	}
	if o.cmd == "start" && o.reopen {
		return 0, false
	}
	if o.cmd != "start" && o.cmd != "wait" && o.cmd != "review" && o.cmd != "done" && o.cmd != "reject" && o.cmd != "release" {
		return 0, false
	}
	line := lastClosingJournalLine(t.body)
	if line == "" {
		line = "нет записи о закрытии в журнале"
	}
	if o.cmd == "start" {
		fmt.Fprintf(errout, "tk: ticket is %s; закрытие: %s; to reopen: tk start %s --reopen\n", t.status, line, t.slug)
	} else {
		fmt.Fprintf(errout, "tk: ticket is %s; закрытие: %s\n", t.status, line)
	}
	return exitNone, true
}

func lastClosingJournalLine(body string) string {
	record, ok := taskstate.LastClosingRecord(body, "")
	if ok {
		return record.Line
	}
	return ""
}

func commitTransition(t task, o options, next, body string, checks doneChecks, out, errout io.Writer) int {
	o.reopen = o.reopen && taskstate.ClosedStatus(t.status)
	entry := transitionJournal(o, next, checks)
	_, acceptanceFilled := checkSections(t.body)
	missingAcceptance := o.cmd == "start" && !isJournal(t) && !acceptanceFilled
	missingWhy := o.cmd == "start" && o.prio != "" && requiresWhyForPromotion(t.prio, o.prio) && strings.TrimSpace(o.why) == "" && headerValue(t.body, whyPrefix) == ""
	if missingAcceptance {
		entry += " — старт без приёмки"
	}
	if missingWhy {
		entry += " — без причины"
	}
	body = journal(body, entry)
	newPath, err := transitionPath(&t, o)
	if err != nil {
		return fail(errout, err)
	}
	if newPath != t.path {
		body = journal(body, renameJournal(o.by, t.path, newPath))
		if err := renameTaskFile(t.path, newPath); err != nil {
			return fail(errout, err)
		}
	}
	if err := writeRenamedTask(t.path, newPath, body); err != nil {
		return fail(errout, err)
	}
	if o.cmd == "wait" {
		fmt.Fprintf(out, "%s %s: %s\n", t.slug, next, o.until)
	} else {
		fmt.Fprintf(out, "%s %s\n", t.slug, next)
	}
	if o.cmd == "start" {
		fmt.Fprintln(errout, hintAfterStart(t, body, newPath))
		printOpenQuestions(t.slug, body, errout)
	}
	if missingAcceptance {
		recordAdvice(o, "tk: нужен непустой раздел «Приёмка» или «Чем проверить»; добавь или заполни его через tk set "+t.slug+" --text FILE|-")
	}
	if missingWhy {
		recordAdvice(o, "tk: приоритет "+o.prio+" установлен без причины; добавь причину через tk set "+t.slug+" --why TEXT")
	}
	return 0
}

func guardStart(t task, o options, out, errout io.Writer) (int, bool) {
	if o.cmd != "start" || t.status != "в работе" {
		return 0, false
	}
	owner := executor(t.body)
	if strings.EqualFold(owner, o.by) && o.prio == "" && o.diff == "" && o.why == "" {
		fmt.Fprintf(out, "%s %s\n", t.slug, t.status)
		fmt.Fprintln(errout, hintAfterStart(t, t.body, t.path))
		printOpenQuestions(t.slug, t.body, errout)
		return 0, true
	}
	if owner != "" && !strings.EqualFold(owner, o.by) && !o.take {
		fmt.Fprintf(errout, "tk: ticket is assigned to %s; to take it over: tk start %s --take\n", owner, t.slug)
		return exitNone, true
	}
	return 0, false
}

func prepareTransition(t *task, o options, errout io.Writer) (doneChecks, func(), int) {
	if o.cmd != "done" {
		return doneChecks{}, nil, 0
	}
	return checkDone(t, o, errout)
}

func refuseFrozenStart(o options, errout io.Writer) int {
	project := o.mainRoot
	if project == "" {
		project = o.baseRoot
	}
	refusal, err := frozenRefusal(project, session(), errout)
	if err != nil {
		return fail(errout, err)
	}
	if refusal != "" {
		fmt.Fprintln(errout, "tk: "+refusal)
		return exitNone
	}
	return 0
}

func transitionStatus(cmd string) string {
	return map[string]string{"start": "в работе", "wait": "ждёт", "review": "на проверке", "done": "готово", "reject": "отклонён", "release": "открыт"}[cmd]
}

func transitionBody(body string, o *options, next string, _ io.Writer) (string, error) {
	if o.cmd == "start" || o.cmd == "review" && executor(body) == "" {
		body = setExecutor(body, o.by)
	}
	if o.cmd == "release" {
		body = removeWaiting(removeExecutor(body))
	}
	if o.cmd == "wait" {
		if invalidWaitRangeEnd(o.until) {
			return "", errors.New("--until has an invalid range end; use an end time from 00:00 to 23:59")
		}
		deadlineText, _, ambiguousRange := waitDeadlineText(o.until)
		if ambiguousRange {
			return "", errors.New("--until is ambiguous: смещение пиши -05:00, диапазон — 10:00-12:00")
		}
		if zoneError := timearg.ZoneError(deadlineText); zoneError != "" {
			if zoneError == "fractional-seconds" {
				return "", errors.New("--until does not support fractional seconds")
			}
			if zoneError == "utc-space" {
				return "", errors.New("--until has a UTC/GMT offset separated by a space; write UTC+3 without a space")
			}
			return "", errors.New("--until has an unsupported or invalid time zone; supported zones are Z, UTC, GMT, CET, CEST, and numeric offsets such as +03:00")
		}
		now := o.timeNow
		if now.IsZero() {
			now = time.Now()
		}
		o.until = datedWait(o.until, now)
		deadlineText = datedWait(deadlineText, now)
		deadline, hasDeadline := timearg.Deadline(deadlineText, now)
		_, hasDatedGuess := timearg.DatedGuessedTime(o.until)
		if !hasDeadline && !hasDatedGuess {
			return "", errors.New("--until needs a date or time at the start; use ГГГГ-ММ-ДД ЧЧ:ММ: чего ждём")
		}
		if o.hintFacts != nil {
			o.hintFacts.deadline, o.hintFacts.hasDeadline = deadline, hasDeadline
		}
		body = setWaiting(setStatus(body, next), o.until)
	}
	if o.cmd == "start" {
		body = removeWaiting(body)
		body = applyMetadata(body, *o)
	}
	return body, nil
}

var waitOwnTicketRE = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_./-])(?:после|за)\s+(?:своего\s+)?(?:тикета\s+)?([a-z0-9]+(?:-[a-z0-9]+)*)(?:$|[^\pL\pN_./-]|\.(?:$|\s))`)
var waitOwnQueueRE = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_])своя\s+очередь(?:$|[^\pL\pN_])`)
var waitTerminalOwnQueueRE = regexp.MustCompile(`(?i)(?:^|:)\s*(?:жду\s+)?очередь\s*$`)
var waitQueueAfterRE = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_./-])очередь\s+после\s+(?:своего\s+)?(?:тикета\s+)?([a-z0-9]+(?:-[a-z0-9]+)*)(?:$|[^\pL\pN_./-])`)
var waitQueueAfterMarkerRE = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_])очередь\s+после\s+g\d+(?:$|[^\pL\pN_])`)
var waitAfterMarkerRE = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_./-])после\s+g\d+(?:$|[^\pL\pN_./-])`)

func ownWaitHint(t task, value string) (string, error) {
	hint := "после своего тикета — `tk set <ID> --blocks <X>`; своя очередь — оставь открытым"
	if waitOwnQueueRE.MatchString(value) || waitTerminalOwnQueueRE.MatchString(value) || waitQueueAfterRE.MatchString(value) || waitQueueAfterMarkerRE.MatchString(value) || waitAfterMarkerRE.MatchString(value) {
		return hint, nil
	}
	project := taskProject(t.path)
	if project == "" {
		return "", nil
	}
	ownTicket, err := hasOwnWaitTicketReference(value, filepath.Join(project, "docs/tasks"))
	if err != nil {
		return "", err
	}
	if ownTicket {
		return hint, nil
	}
	qualified, err := hasOwnWaitQualifiedReference(value, project)
	if err != nil {
		return "", err
	}
	if qualified {
		return hint, nil
	}
	return "", nil
}

func hasOwnWaitQualifiedReference(value, project string) (bool, error) {
	refs, err := waitReferencesUsing(value, ticketref.FindProject)
	if err != nil {
		return false, err
	}
	for _, ref := range refs {
		if !strings.Contains(ref, "/") {
			continue
		}
		target, id, ok, err := waitReferenceTargetErrUsing(project, ref, ticketref.FindProject)
		if err != nil {
			return false, err
		}
		if ok && filepath.Clean(target) == filepath.Clean(project) {
			exists, err := ownTaskReferenceExists(filepath.Join(project, "docs/tasks"), id)
			if err != nil {
				return false, err
			}
			if exists {
				return true, nil
			}
		}
	}
	return false, nil
}

func hasOwnWaitTicketReference(value, dir string) (bool, error) {
	for _, re := range []*regexp.Regexp{waitOwnTicketRE, waitQueueAfterRE} {
		for _, match := range re.FindAllStringSubmatch(value, -1) {
			if len(match) == 2 {
				exists, err := ownTaskReferenceExists(dir, match[1])
				if err != nil {
					return false, err
				}
				if exists {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func ownTaskReferenceExists(dir, id string) (bool, error) {
	_, err := find(dir, id)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("check own wait reference %q: %w", id, err)
	}
	_, err = find(dir, strings.ToLower(id))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("check own wait reference %q: %w", id, err)
}

func transitionJournal(o options, next string, checks doneChecks) string {
	line := fmt.Sprintf("- %s %s — %s", time.Now().Format("2006-01-02 15:04"), next, o.by)
	if o.cmd == "start" && o.reopen {
		line += ": переоткрыт"
	}
	if o.cmd == "done" {
		checkSession := session()
		if checkSession != "" && !strings.EqualFold(checkSession, o.by) {
			line = fmt.Sprintf("- %s %s — %s (session %s)", time.Now().Format("2006-01-02 15:04"), next, o.by, checkSession)
		}
		if strings.TrimSpace(o.check) != "" {
			line += ": " + markedJournalTextFor(o, "--check", o.check)
		} else {
			line += ": " + noVerification
		}
		if checks.gate != "" {
			line += "; " + checks.gate
		}
		if checks.glintFindings+checks.glintNew > 0 {
			line += fmt.Sprintf("; glint: %d findings", checks.glintFindings)
			if o.glintDebt != "" {
				line += ", debt " + o.glintDebt
			}
			if len(checks.glintOwn) > 0 {
				line += ", own tickets " + strings.Join(checks.glintOwn, " ")
			}
			if checks.glintNew > 0 {
				line += fmt.Sprintf(", %d new", checks.glintNew)
			}
		}
	}
	if o.cmd == "reject" || o.cmd == "release" {
		line += " — " + markedJournalTextFor(o, "--why", o.why)
	}
	if o.cmd == "review" && o.note != "" {
		line += " — " + markedJournalTextFor(o, "--note", o.note)
	}
	if o.cmd == "wait" {
		line += " — " + markedGuessedTime(o, o.until)
	}
	return line
}

func transitionPath(t *task, o options) (string, error) {
	if o.cmd != "start" {
		return t.path, nil
	}
	name, err := retaggedName(filepath.Base(t.path), o)
	if err != nil {
		return "", err
	}
	newPath := filepath.Join(filepath.Dir(t.path), name)
	if newPath == t.path {
		return newPath, nil
	}
	if _, err := os.Stat(newPath); err == nil {
		return "", fmt.Errorf("target ticket name already exists: %s", name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := ensureRenameableTicket(t.path); err != nil {
		return "", err
	}
	return newPath, nil
}

// retaggedName is a ticket file name with the priority and difficulty from
// options. Without either the name stays as it is, old spellings included: old
// names are not renamed on their own. A written name uses the current spelling
// of the priority; an old word without a current form needs --prio.
func retaggedName(base string, o options) (string, error) {
	if o.prio == "" && o.diff == "" {
		return base, nil
	}
	parsed, ok := parseTaskName(base)
	if !ok {
		return "", errors.New("cannot update an unrecognized ticket name")
	}
	prio := normalizePrio(parsed.prio)
	if o.prio != "" {
		prio = o.prio
	}
	if !validPrio(prio) {
		return "", fmt.Errorf("old priority %s has no current form: pass --prio", prio)
	}
	diff := parsed.diff
	if o.diff != "" {
		diff = o.diff
	}
	name := parsed.date + "-" + parsed.clock + "-" + prio + "-"
	if diff != "" {
		name += diff + "-"
	}
	return name + parsed.slug + ".md", nil
}

func applyMetadata(body string, o options) string {
	if o.why == "" {
		return body
	}
	recordUnmarkedHeader(o, o.why)
	return setHeaderValue(body, whyPrefix, o.why)
}

// setHeaderValue writes a field in the header: over its line, or under Статус, or under the title, or first.
func setHeaderValue(body, prefix, value string) string {
	head, rest := taskstate.Header(body)
	lines := strings.Split(head, "\n")
	if i := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, prefix) }); i >= 0 {
		lines[i] = prefix + value
		return strings.Join(lines, "\n") + rest
	}
	at, _, ok := taskstate.StatusLine(head)
	if !ok {
		at = titleLine(lines) // -1 without a title
	}
	return strings.Join(slices.Insert(lines, at+1, prefix+value), "\n") + rest
}

func moveMetadataAfterStatus(body string) string {
	head, rest := taskstate.Header(body)
	var metadata, kept []string
	for line := range strings.SplitSeq(head, "\n") {
		if strings.HasPrefix(line, whyPrefix) || strings.HasPrefix(line, requesterPrefix) {
			metadata = append(metadata, line)
		} else {
			kept = append(kept, line)
		}
	}
	i, _, ok := taskstate.StatusLine(strings.Join(kept, "\n"))
	if !ok {
		return body
	}
	return strings.Join(slices.Insert(kept, i+1, metadata...), "\n") + rest
}

func setTask(t task, o options, out, errout io.Writer) int {
	prio := t.prio
	if o.prio != "" {
		prio = o.prio
	}
	missingWhy := requiresWhyForPromotion(t.prio, prio) && strings.TrimSpace(o.why) == "" && headerValue(t.body, whyPrefix) == ""
	body, err := applySetFields(t, o)
	if err != nil {
		return fail(errout, err)
	}
	if missingWhy {
		body = journal(body, "- "+time.Now().Format("2006-01-02 15:04")+" note — "+o.by+": без причины")
	}
	if o.text != "" {
		sections, _ := parseTicketSections(o.text, body)
		body, err = replaceExistingTicketSections(body, o.text)
		if err != nil {
			return fail(errout, err)
		}
		names := strings.ReplaceAll(strings.Join(slices.Sorted(maps.Keys(sections)), ", "), "## ", "")
		body = journal(body, "- "+time.Now().Format("2006-01-02 15:04")+" tk set — "+o.by+": разделы: "+names)
	}
	if o.journal {
		body = setHeaderValue(body, kindPrefix, "журнал")
	}
	newName, err := retaggedName(filepath.Base(t.path), o)
	if err != nil {
		return fail(errout, err)
	}
	newPath := filepath.Join(filepath.Dir(t.path), newName)
	if newPath != t.path {
		if _, err := os.Stat(newPath); err == nil {
			return fail(errout, fmt.Errorf("target ticket name already exists: %s", newName))
		} else if !errors.Is(err, os.ErrNotExist) {
			return fail(errout, err)
		}
		if err := ensureRenameableTicket(t.path); err != nil {
			return fail(errout, err)
		}
		body = journal(body, renameJournal(o.by, t.path, newPath))
		if err := renameTaskFile(t.path, newPath); err != nil {
			return fail(errout, err)
		}
	}
	if err := writeRenamedTask(t.path, newPath, body); err != nil {
		return fail(errout, err)
	}
	fmt.Fprintln(out, newName)
	warnUnwrittenFields(o.text, errout, t.body, body)
	warnRepeatedSections(t.body, body, errout)
	if missingWhy {
		recordAdvice(o, "tk: приоритет "+prio+" установлен без причины; добавь причину через tk set "+t.slug+" --why TEXT")
	}
	return 0
}

func applySetFields(t task, o options) (string, error) {
	body := applyMetadata(t.body, o)
	if o.title != "" {
		var err error
		body, err = setTicketTitle(body, o.title)
		if err != nil {
			return "", err
		}
		body = journal(body, fieldChangeJournal(o.by, "заголовок", t.title, o.title))
	}
	if o.back != "" {
		body = setRequester(body, o.back)
		body = journal(body, fieldChangeJournal(o.by, "заказчик", headerValue(t.body, requesterPrefix), o.back))
	}
	return body, nil
}

func fieldChangeJournal(actor, field, oldValue, newValue string) string {
	return fmt.Sprintf("- %s %s — %s: %s → %s", time.Now().Format("2006-01-02 15:04"), field, actor, oldValue, newValue)
}

func setRequester(body, name string) string {
	head, rest := taskstate.Header(body)
	lines := strings.Split(head, "\n")
	found := false
	kept := lines[:0]
	for _, line := range lines {
		if strings.HasPrefix(line, requesterPrefix) {
			if !found {
				kept = append(kept, requesterPrefix+name)
				found = true
			}
			continue
		}
		kept = append(kept, line)
	}
	if !found {
		return setHeaderValue(strings.Join(kept, "\n"), requesterPrefix, name) + rest
	}
	return strings.Join(kept, "\n") + rest
}

func setTicketTitle(body, title string) (string, error) {
	head, rest := taskstate.Header(body)
	lines := strings.Split(head, "\n")
	at := titleLine(lines)
	if at < 0 {
		return "", errors.New("ticket has no title")
	}
	lines[at] = "# " + title
	return strings.Join(lines, "\n") + rest, nil
}

func writeRenamedTask(oldPath, newPath, body string) error {
	if err := writeTask(newPath, body); err != nil {
		if newPath != oldPath {
			if rollbackErr := renameTaskFile(newPath, oldPath); rollbackErr != nil {
				return fmt.Errorf("write ticket: %v; restore old name: %w", err, rollbackErr)
			}
		}
		return err
	}
	return nil
}

func ensureRenameableTicket(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect ticket before rename: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("cannot rename a symlink ticket")
	}
	return nil
}

func renameJournal(actor, oldPath, newPath string) string {
	return fmt.Sprintf("- %s переименован — %s: %s → %s", time.Now().Format("2006-01-02 15:04"), actor, filepath.Base(oldPath), filepath.Base(newPath))
}

var renameTaskFile = os.Rename

// noteIndent — отступ строк заметки после первой.
const noteIndent = "      "

func journalNoteLine(stamp, actor, note string) string {
	return journalTextRecord(stamp, "note", actor, note)
}

// journalTextRecord is a journal record of many lines: only the first one starts at the margin.
func journalTextRecord(stamp, kind, actor, text string) string {
	lines := strings.Split(text, "\n")
	for i := 1; i < len(lines); i++ {
		lines[i] = noteIndent + lines[i]
	}
	return fmt.Sprintf("- %s %s — %s: %s", stamp, kind, actor, strings.Join(lines, "\n"))
}

func addNote(t task, o options, out, errout io.Writer) int {
	line := journalNoteLine(time.Now().Format("2006-01-02 15:04"), o.by, markedJournalTextFor(o, "note", o.note))
	body := journal(t.body, line)
	if err := writeTask(t.path, body); err != nil {
		return fail(errout, err)
	}
	fmt.Fprintf(out, "%s noted\n", t.slug)
	return 0
}

type taskJSON struct {
	Repo           string     `json:"repo,omitempty"`
	Slug           string     `json:"slug"`
	Status         string     `json:"status"`
	Prio           string     `json:"prio"`
	Diff           string     `json:"diff"`
	Back           string     `json:"back"`
	Why            string     `json:"why"`
	Title          string     `json:"title"`
	Created        string     `json:"created"`
	Changed        string     `json:"changed"`
	Path           string     `json:"path"`
	Executor       string     `json:"executor"`
	Waits          string     `json:"waits"`
	Overdue        bool       `json:"overdue"`
	Due            string     `json:"due,omitempty"`
	NoCheck        bool       `json:"no_check"`
	Check          string     `json:"check"`
	Checker        string     `json:"checker"`
	CheckerSession string     `json:"checker_session"`
	Journal        any        `json:"journal,omitempty"` // ls: true for journals; show: journal lines
	Kind           string     `json:"kind,omitempty"`
	Plan           []planJSON `json:"plan,omitempty"`
	Blocks         []string   `json:"blocks,omitempty"`
	BlockedBy      []string   `json:"blocked_by,omitempty"`
	CanTake        *bool      `json:"can_take,omitempty"`  // ls only: would tk next give it to the project's master
	NextRank       *int       `json:"next_rank,omitempty"` // ls only: --by order, or project master when omitted
	// Actors: the time of the last journal record of each author, so a watcher sees work on a ticket left open.
	Actors map[string]string `json:"actors,omitempty"`
}

type planJSON struct {
	Name     string `json:"name"`
	Cmd      string `json:"cmd"`
	Skipped  bool   `json:"skipped"`
	Why      string `json:"why"`
	Required bool   `json:"required,omitempty"`
	Missing  bool   `json:"missing,omitempty"`
	Invalid  string `json:"invalid,omitempty"`
}

// label — имя пункта в отчёте; у строки, из которой имя не прочлось, — сама строка.
func (p planJSON) label() string {
	if p.Name != "" {
		return p.Name
	}
	return strconv.Quote(p.Cmd)
}

func taskObject(root string, t task, repo string, details bool) taskJSON {
	facts := factsForTask(t)
	waits := facts.Waits
	overdue, due := false, ""
	if t.status == "ждёт" {
		if at, ok := waitTimeDeadline(waits, time.Now()); ok {
			due = at.Format(time.RFC3339)
			overdue = !at.After(time.Now())
		}
	}
	prio := normalizePrio(t.prio)
	journalEntry := facts.Journal
	obj := taskJSON{Repo: repo, Slug: t.slug, Status: t.status, Prio: prio, Diff: t.diff, Back: facts.Back, Why: facts.Why, Title: t.title,
		Created: t.created.Format(time.RFC3339), Changed: t.changed.Format(time.RFC3339),
		Path: relative(root, t.path), Executor: facts.Executor, Waits: waits, Overdue: overdue, Due: due, NoCheck: facts.NoCheck}
	if details {
		obj.Journal = journalLines(t.body)
		if journalEntry {
			obj.Kind = "журнал"
		}
	} else if journalEntry {
		obj.Journal = true
	}
	obj.Checker, obj.Check, obj.CheckerSession = facts.Checker, facts.Check, facts.CheckerSession
	obj.Plan = facts.Plan
	obj.Blocks = facts.Blocks
	obj.BlockedBy = facts.BlockedBy
	obj.Actors = facts.Actors
	return obj
}

// journalActors maps each journal author to the time of their latest record; a hand-written journal may go back
// in time, so the latest time wins, not the last line.
func journalActors(body string) map[string]string {
	actors := map[string]string{}
	for _, record := range journalLines(body) {
		m := journalActorRE.FindStringSubmatch(journalRecordHeader(record))
		if m == nil {
			continue
		}
		for _, who := range m[2:] {
			if who != "" && m[1] > actors[who] {
				actors[who] = m[1]
			}
		}
	}
	if len(actors) == 0 {
		return nil
	}
	return actors
}

func nextTask(root, main, dir string, o options, out, errout io.Writer) int {
	project := root
	if main != "" {
		project = main
	}
	// The session itself. --by is free text and counts only where no session can
	// be told, as under a daemon: next changes nothing, tk start never trusts it.
	who := session()
	if who == "" {
		who = o.by
	}
	refusal, err := frozenRefusal(project, who, errout)
	if err != nil {
		return fail(errout, err)
	}
	if refusal != "" {
		fmt.Fprintln(errout, "tk: "+refusal)
		fmt.Fprintln(out, "работы нет")
		return exitNone
	}
	choice, err := chooseNext(dir, project, o.by)
	if err != nil {
		return fail(errout, err)
	}
	if !choice.gate.Valid {
		fmt.Fprintf(errout, "tk: %s; showing started work and of new work CRIT and HIGH only (%s)\n", choice.gate.Problem, choice.gate.Path)
	}
	visible, sourceFailed, err := visibleExternal(project, choice, errout)
	if err != nil {
		return fail(errout, err)
	}
	localGroup := 99
	if choice.found {
		localGroup = nextGroup(choice.task, o.by, choice.gate)
	}
	if len(visible) > 0 && (!choice.found || externalWinsLocal(visible[0], localGroup, choice)) {
		return printExternalNext(root, choice, visible, choice.found, o.json, out, errout)
	}
	if !choice.found {
		if sourceFailed {
			fmt.Fprintln(out, "местных тикетов нет, источник недоступен: очередь неполная")
		} else {
			if why := choice.gate.CritOnlyReason(); why != "" {
				fmt.Fprintf(out, "работы нет: %s — новая работа только CRIT и вопросы q-\n", why)
			} else {
				fmt.Fprintln(out, "работы нет")
			}
		}
		return exitNone
	}
	return printCombinedNext(root, choice, visible, o.json, out, errout)
}

// externalWinsLocal: of the same group the source goes first.
func externalWinsLocal(t externalTask, localGroup int, choice nextChoice) bool {
	return externalGroup(t, choice.gate) <= localGroup
}

// externalGroup places a source record in the order of nextGroup. A started record
// under a closed pair is begun work: after CRIT and HIGH and ahead of new work.
func externalGroup(t externalTask, gate queuegate.Scope) int {
	open := task{prio: t.Prio, status: "открыт"}
	if t.Started && !gate.Passes(open.prio, open.diff) {
		return 3
	}
	return nextGroup(open, "", gate)
}

// orderExternal keeps the records the gates show, in queue order; within a group
// the source order stays.
func orderExternal(items []externalTask, gate queuegate.Scope) []externalTask {
	visible := make([]externalTask, 0, len(items))
	for _, item := range items {
		if externalVisible(item, gate) {
			visible = append(visible, item)
		}
	}
	sort.SliceStable(visible, func(i, j int) bool {
		return externalGroup(visible[i], gate) < externalGroup(visible[j], gate)
	})
	return visible
}

type nextChoice struct {
	task  task
	found bool
	gate  queuegate.Scope
}

func readTaskGate(project string) (queuegate.Scope, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return queuegate.Scope{}, fmt.Errorf("determine gate directory: %w", err)
	}
	return queuegate.Read(queuegate.Path(home), time.Now()).For(project)
}

func chooseNext(dir, project, actor string) (nextChoice, error) {
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if _, e := os.Stat(dir); errors.Is(e, os.ErrNotExist) {
			target, readErr := os.Readlink(dir)
			if readErr != nil {
				return nextChoice{}, fmt.Errorf("read dangling symlink %s: %w", dir, readErr)
			}
			return nextChoice{}, fmt.Errorf("%s is a dangling symlink to %s", dir, target)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nextChoice{}, fmt.Errorf("inspect %s: %w", dir, err)
	}
	tasks, err := loadTasks(dir, true)
	if err != nil {
		return nextChoice{}, err
	}
	index := newWaitReferenceIndex()
	if err := index.addTasks(tasks); err != nil {
		return nextChoice{}, fmt.Errorf("index wait references: %w", err)
	}
	for i := range tasks {
		tasks[i].waitIndex = index
	}
	gate, err := readTaskGate(project)
	if err != nil {
		return nextChoice{}, err
	}
	choice := nextChoice{gate: gate}
	candidates := orderedNextCandidates(tasks, actor, gate)
	if len(candidates) != 0 {
		choice.task, choice.found = candidates[0], true
	}
	return choice, nil
}

// hintNext ends tk done with the ticket tk next would give its executor, who
// takes the next one even when a checker closes this one. The ticket is already
// closed, so a failed lookup only warns.
func hintNext(t task, dir string, o options, out, errout io.Writer) {
	project := o.mainRoot
	if project == "" {
		project = o.baseRoot
	}
	actor := o.doer // the executor named at done, as prepareDone takes it
	if actor == "" {
		actor = executor(t.body)
	}
	if actor == "" {
		actor = o.by
	}
	// A hint gives no work: it names what the ticket's executor would get.
	label := "следующий: "
	files, err := readFrozenFiles()
	if err != nil {
		fmt.Fprintf(errout, "tk: next ticket is unknown: %v\n", err)
		return
	}
	currentRoot, err := normalizedRoot(project)
	if err != nil {
		fmt.Fprintf(errout, "tk: next ticket is unknown: resolve project %s: %v\n", project, err)
		return
	}
	executorProject, foundProject, err := files.executorProject(actor, currentRoot, errout)
	if err != nil {
		fmt.Fprintf(errout, "tk: next ticket is unknown: %v\n", err)
		return
	}
	if foundProject && executorProject != currentRoot {
		project = executorProject
		dir = filepath.Join(project, "docs", "tasks")
		label = "следующий в " + filepath.Base(project) + ": "
	}
	refusal, err := files.refusal(project, actor, errout)
	if err != nil {
		fmt.Fprintf(errout, "tk: next ticket is unknown: %v\n", err)
		return
	}
	if refusal != "" {
		return
	}
	choice, err := chooseNext(dir, project, actor)
	if err != nil {
		fmt.Fprintf(errout, "tk: next ticket is unknown: %v\n", err)
		return
	}
	ext, _, err := visibleExternal(project, choice, errout)
	if err != nil {
		fmt.Fprintf(errout, "tk: next ticket is unknown: %v\n", err)
		return
	}
	if len(ext) > 0 && (!choice.found || externalWinsLocal(ext[0], nextGroup(choice.task, actor, choice.gate), choice)) {
		fmt.Fprintln(out, label+externalLine(ext[0], choice.gate.Valid && !choice.gate.Live))
	} else if choice.found {
		fmt.Fprintln(out, label+nextLine(choice, errout))
	}
}

func sortExternal(items []externalTask) {
	sort.SliceStable(items, func(i, j int) bool {
		left := nextGroup(task{prio: items[i].Prio, status: "открыт"}, "", queuegate.Scope{})
		right := nextGroup(task{prio: items[j].Prio, status: "открыт"}, "", queuegate.Scope{})
		return left < right
	})
}

// readExternal returns the project's whole source list, sorted. A project
// without a source has an empty list; failure names why the source was not read.
func readExternal(project string, errout io.Writer) (items []externalTask, path, failure string, err error) {
	path, ok, err := taskSourcePath(project)
	if err != nil || !ok {
		return nil, "", "", err
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, path, "", nil
	} else if err != nil {
		return nil, path, "cannot inspect source: " + err.Error(), nil
	}
	items, bad, reason, failed := runTaskSource(path, filepath.Base(project))
	if failed {
		return nil, path, reason, nil
	}
	if bad > 0 {
		fmt.Fprintf(errout, "tk: source %s: skipped %d bad records (first: %s)\n", path, bad, firstStderrLine(reason))
	}
	sortExternal(items)
	return items, path, "", nil
}

// listExternal is the source list for an outside reader. A failed source prints
// nothing on stdout: an empty array would mean the project has no such tasks.
func listExternal(project string, out, errout io.Writer) int {
	items, path, failure, err := readExternal(project, errout)
	if err != nil {
		return fail(errout, err)
	}
	if failure != "" {
		return fail(errout, fmt.Errorf("source %s: %s", path, firstStderrLine(failure)))
	}
	if items == nil {
		items = []externalTask{}
	}
	takes := newTakeView(io.Discard) // an outside reader takes stderr for a failed source
	for i := range items {
		items[i].CanTake = takes.canTakeExternal(items[i], project, errout)
	}
	if err := json.NewEncoder(out).Encode(items); err != nil {
		return fail(errout, err)
	}
	return 0
}

func visibleExternal(project string, choice nextChoice, errout io.Writer) (items []externalTask, failed bool, err error) {
	items, path, failure, err := readExternal(project, errout)
	if err != nil {
		return nil, false, err
	}
	if failure != "" {
		sourceWarning(errout, path, failure)
		return nil, true, nil
	}
	return orderExternal(items, choice.gate), false, nil
}
func externalLine(t externalTask, closed bool) string {
	s := strings.TrimSpace(strings.Join([]string{t.Key, t.Prio, t.Status, t.Title, t.URL}, " "))
	if closed {
		s += " закрыто"
	}
	return s
}
func externalJSON(t externalTask, closed bool) map[string]any {
	return map[string]any{"source": "external", "key": t.Key, "title": t.Title, "status": t.Status, "prio": t.Prio, "url": t.URL, "closed": closed}
}
func localNextObject(root string, t task, closed bool) (map[string]any, error) {
	b, err := json.Marshal(taskObject(root, t, "", false))
	if err != nil {
		return nil, fmt.Errorf("encode local ticket: %w", err)
	}
	var obj map[string]any
	if err = json.Unmarshal(b, &obj); err != nil {
		return nil, fmt.Errorf("decode local ticket: %w", err)
	}
	obj["source"], obj["closed"] = "local", closed
	if t.status == "ждёт" {
		triggers := waitTriggers(t)
		if len(triggers) > 0 {
			obj["condition_reached"] = true
		}
		if wake := wakeReasons(t, triggers); len(wake) > 0 {
			obj["triggered_by"] = wake
		}
	}
	return obj, nil
}
func printCombinedNext(root string, choice nextChoice, ext []externalTask, jsonOutput bool, out, errout io.Writer) int {
	if !jsonOutput {
		fmt.Fprintln(out, nextLine(choice, errout))
		if len(ext) > 0 {
			fmt.Fprintln(out, "также: "+externalLine(ext[0], choice.gate.Valid && !choice.gate.Live))
			if len(ext) > 1 {
				fmt.Fprintf(out, "ещё из источника: %d\n", len(ext)-1)
			}
		}
		return 0
	}
	obj, e := localNextObject(root, choice.task, choice.gate.Valid && !choice.gate.Live)
	if e != nil {
		return fail(errout, e)
	}
	if len(ext) > 0 {
		obj["also"] = externalJSON(ext[0], choice.gate.Valid && !choice.gate.Live)
		if len(ext) > 1 {
			obj["more"] = len(ext) - 1
		}
	}
	return encodeNext(obj, out, errout)
}
func printExternalNext(root string, choice nextChoice, ext []externalTask, local bool, jsonOutput bool, out, errout io.Writer) int {
	closed := choice.gate.Valid && !choice.gate.Live
	if !jsonOutput {
		fmt.Fprintln(out, externalLine(ext[0], closed))
		if local {
			fmt.Fprintln(out, "также: "+nextLine(choice, errout))
		}
		if len(ext) > 1 {
			n := len(ext) - 1
			fmt.Fprintf(out, "ещё из источника: %d\n", n)
		}
		return 0
	}
	obj := externalJSON(ext[0], closed)
	if local {
		other, err := localNextObject(root, choice.task, closed)
		if err != nil {
			return fail(errout, err)
		}
		obj["also"] = other
	}
	if len(ext) > 1 {
		obj["more"] = len(ext) - 1
	}
	return encodeNext(obj, out, errout)
}
func encodeNext(obj any, out, errout io.Writer) int {
	if err := json.NewEncoder(out).Encode(obj); err != nil {
		return fail(errout, err)
	}
	return 0
}

func nextCandidates(tasks []task, actor string, gate queuegate.Scope) []task {
	var candidates []task
	for i := range tasks {
		t := tasks[i]
		if !eligibleForNext(t, actor) {
			continue
		}
		if !gateVisible(t, gate) {
			continue
		}
		candidates = append(candidates, t)
	}
	return candidates
}

// gateVisible: gates close the start of new work only, so what an agent already
// began and a wait that came due stay visible. Without readable gates nothing
// tells which pairs are open or which projects are live, so of new work only what
// is always open stays visible.
func gateVisible(t task, gate queuegate.Scope) bool {
	return t.status != "открыт" || ticketPasses(t, gate)
}

// ticketPasses: the one bar of a local ticket, for its visibility and its group.
func ticketPasses(t task, gate queuegate.Scope) bool {
	return gate.PassesTicket(t.slug, t.prio, t.diff)
}

func eligibleForNext(t task, actor string) bool {
	if t.status != "открыт" && t.status != "в работе" && t.status != "ждёт" {
		return false
	}
	waitDueNow := false
	if t.status == "ждёт" {
		at, ok := waitTimeDeadline(taskWait(t), time.Now())
		waitDueNow = ok && !at.After(time.Now()) || waitConditionReached(t)
	}
	if isJournal(t) && !waitDueNow {
		return false
	}
	if t.status == "открыт" || t.status == "в работе" && strings.EqualFold(taskExecutor(t), actor) {
		return true
	}
	if t.status != "ждёт" {
		return false
	}
	return waitDueNow
}

func waitConditionReached(t task) bool { return len(waitTriggers(t)) > 0 }

// waitTriggers is what ended the wait besides its date, empty while it goes on or cannot be read.
func waitTriggers(t task) []string {
	triggers, err := waitTriggersErr(t)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tk: cannot read wait reference for %q: %v\n", t.slug, err)
		return nil //nolint:log-and-return-zero // one unreadable reference must not hide the queue: the wait goes on, stderr says why
	}
	return triggers
}

// wakeReasons adds a date that has come to the triggers of a wait.
func wakeReasons(t task, triggers []string) []string {
	now := time.Now()
	if at, ok := waitTimeDeadline(taskWait(t), now); ok && !at.After(now) {
		return append([]string{"наступил срок"}, triggers...)
	}
	return triggers
}

func waitTriggersErr(t task) ([]string, error) {
	project := taskProject(t.path)
	index := t.waitIndex
	if index == nil {
		index = newWaitReferenceIndex()
	}
	var found []string
	named := make(map[string]bool) // a ticket may stand in the wait under several names
	for _, ref := range taskBlockedBy(t) {
		linked, ok, err := lookupWaitReferenceErr(project, ref, index)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", ref, err)
		}
		if ok {
			if !taskstate.ClosedStatus(linked.status) {
				return nil, nil
			}
			if closedAfterWait(linked, &t) && !named[linked.path] {
				named[linked.path] = true
				found = append(found, "закрыт "+ref)
			}
		}
	}
	gone, held, err := removedBlockerTriggers(t, project, index, named)
	if err != nil || held {
		return nil, err
	}
	found = append(found, gone...)
	refs, err := waitReferencesUsing(taskWait(t), index.resolveProject)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		linked, exists, err := lookupWaitReferenceErr(project, ref, index)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", ref, err)
		}
		if !exists || isItself(linked, &t) { // its own name holds no wait
			continue
		}
		if !taskstate.ClosedStatus(linked.status) {
			return nil, nil
		}
		if closedAfterWait(linked, &t) && !named[linked.path] && !named[ref] { // by name: a blocker gone from the queue
			named[linked.path] = true
			found = append(found, "закрыт "+ref)
		}
	}
	if waitHasUnresolvedCandidate(taskWait(t), refs) {
		return gone, nil
	}
	return found, nil
}

func isItself(linked, waiting *task) bool {
	return sameTicket(taskProject(linked.path), linked.slug, taskProject(waiting.path), waiting.slug) && sameCreation(linked.path, waiting.path)
}

var waitRangeCandidateRE = regexp.MustCompile(`(?i)\b[a-z0-9]+-[a-z0-9]+(?:…|\.\.\.)\d+\b`)
var waitTaskPathCandidateRE = regexp.MustCompile(`(?i)(?:^|\s)(?:(?:[^\s]*/)?(?:docs/tasks|tasks)/|(?:~?/|(?:git|work)/))[^\s]+\.md(?:$|\s)`)
var waitTrailingDotCandidateRE = regexp.MustCompile(`(?i)(?:^|\s)([a-z0-9][a-z0-9-]*)\.(?:\s|$)`)

func waitHasUnresolvedCandidate(value string, refs []string) bool {
	if waitRangeCandidateRE.MatchString(value) || waitTaskPathCandidateRE.MatchString(value) {
		return true
	}
	for _, match := range waitTrailingDotCandidateRE.FindAllStringSubmatch(value, -1) {
		if len(match) == 2 && !slices.Contains(refs, match[1]) {
			return true
		}
	}
	return false
}

// journalStampLayout is the time of a journal record; stamps written by it compare as text.
const journalStampLayout = "2006-01-02 15:04"

// waitAndCloseStamps are the latest records of a wait and of a close, empty when there is none.
func waitAndCloseStamps(body string) (waited, closed string) {
	for _, record := range taskstate.JournalRecords(body) {
		if record.Status == "ждёт" {
			waited = max(waited, record.Stamp)
		} else if taskstate.ClosedStatus(record.Status) {
			closed = max(closed, record.Stamp)
		}
	}
	return waited, closed
}

// journalSection is the text of the journal. A ticket may have more than one, as when the text it was given has its
// own: tk writes to the last, so the readers take them all. A merge compares and carries over the notes as they are
// written, so it needs the raw text and not taskstate.JournalRecords, which gives the heads of the records.
func journalSection(body string) string {
	var sections []string
	start, offset := -1, 0
	for line, code := range taskstate.Lines(body) {
		next := min(offset+len(line)+1, len(body))
		if !code && taskstate.IsHeading(line) {
			if start >= 0 {
				sections = append(sections, body[start:offset])
			}
			start = -1
			if line == "## Журнал" {
				start = next
			}
		}
		offset = next
	}
	if start >= 0 {
		sections = append(sections, body[start:])
	}
	return strings.Join(sections, "")
}

func closedAfterWait(linked, waiting *task) bool {
	if linked == nil || !taskstate.ClosedStatus(linked.status) {
		return false
	}
	waited, _ := taskWaitAndCloseStamps(*waiting)
	_, closed := taskWaitAndCloseStamps(*linked)
	return waited != "" && closed > waited
}

var waitCanonicalIDRE = regexp.MustCompile(`(?i)^\d{8}-\d{4}-[a-z]+-(?:(?:do|hunt|arch)-)?[a-z0-9]+(?:-[a-z0-9]+)*(?:\.md)?$`)
var waitQualifiedReferenceRE = regexp.MustCompile(`(?i)^(?:(?:git|work)/)?[a-z0-9._-]+/[a-z0-9]+(?:-[a-z0-9]+)*$`)
var waitLocalSlugReferenceRE = regexp.MustCompile(`(?i)^[a-z0-9]+(?:-[a-z0-9]+)+$`)
var waitSlugHasLetterRE = regexp.MustCompile(`(?i)[a-z]`)
var waitPageLabelRE = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_.-])([a-z0-9]+(?:-[a-z0-9]+)+)\s+(?:README\s+)?(?:p\d+|п\.\s*\d+)(?:$|[^\pL\pN_.-])`)
var waitContextSlugRE = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_.-])(?:после|за|тикет|тикета)\s+([a-z0-9]+(?:-[a-z0-9]+)*)(?:$|[^a-z0-9_.-]|\.(?:\s|$))`)
var waitContextContinuationRE = regexp.MustCompile(`(?i)^\s*и\s+([a-z0-9]+(?:-[a-z0-9]+)*)(?:$|[^a-z0-9_.-])`)
var waitSpacedProjectReferenceRE = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_./-])([a-z0-9][a-z0-9._-]*)\s+([a-z0-9]+(?:-[a-z0-9]+)+)(?:$|[^\pL\pN_./-])`)

func waitReferencesUsing(value string, resolve func(string) (string, bool, error)) ([]string, error) {
	seen := make(map[string]bool)
	var refs []string
	add := func(ref string) {
		ref = strings.Trim(ref, ".,;:!?()[]{}<>\"'`")
		if ref != "" && !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	pageLabels := waitPageLabels(value)
	spacedProjects, err := waitSpacedProjectSlugsUsing(value, resolve)
	if err != nil {
		return nil, err
	}
	addWaitTokenReferences(value, pageLabels, spacedProjects, add)
	addWaitContextReferences(value, add)
	if err := addWaitSpacedProjectReferencesUsing(value, add, resolve); err != nil {
		return nil, err
	}
	return refs, nil
}

func waitSpacedProjectSlugsUsing(value string, resolve func(string) (string, bool, error)) (map[string]bool, error) {
	slugs := make(map[string]bool)
	for _, match := range waitSpacedProjectReferenceRE.FindAllStringSubmatch(value, -1) {
		if len(match) == 3 {
			_, ok, err := resolve(match[1])
			if err != nil {
				return nil, fmt.Errorf("resolve spaced wait project %q: %w", match[1], err)
			}
			if !ok {
				continue
			}
			slugs[strings.ToLower(match[2])] = true
		}
	}
	return slugs, nil
}

func addWaitSpacedProjectReferencesUsing(value string, add func(string), resolve func(string) (string, bool, error)) error {
	for _, match := range waitSpacedProjectReferenceRE.FindAllStringSubmatch(value, -1) {
		if len(match) != 3 {
			continue
		}
		_, ok, err := resolve(match[1])
		if err != nil {
			return fmt.Errorf("resolve spaced wait project %q: %w", match[1], err)
		}
		if !ok {
			continue
		}
		add(match[1] + "/" + match[2])
	}
	return nil
}

func waitPageLabels(value string) map[string]bool {
	pageLabels := make(map[string]bool)
	for _, match := range waitPageLabelRE.FindAllStringSubmatch(value, -1) {
		if len(match) == 2 {
			pageLabels[strings.ToLower(match[1])] = true
		}
	}
	return pageLabels
}

func addWaitTokenReferences(value string, pageLabels, spacedProjects map[string]bool, add func(string)) {
	for raw := range strings.FieldsSeq(value) {
		token := strings.Trim(raw, ",;:!?()[]{}<>\"'`“”«»")
		if strings.Contains(token, "://") || strings.HasPrefix(token, "www.") {
			continue
		}
		localSlug := waitLocalSlugReferenceRE.MatchString(token) && waitSlugHasLetterRE.MatchString(token) && !pageLabels[strings.ToLower(token)] && !spacedProjects[strings.ToLower(token)]
		if waitQualifiedReferenceRE.MatchString(token) || waitCanonicalIDRE.MatchString(token) || localSlug {
			add(token)
		}
	}
}

func addWaitContextReferences(value string, add func(string)) {
	for _, indices := range waitContextSlugRE.FindAllStringSubmatchIndex(value, -1) {
		if len(indices) < 4 {
			continue
		}
		if indices[3] < len(value) && value[indices[3]] == '/' {
			continue
		}
		slug := value[indices[2]:indices[3]]
		if ticketref.ValidSlug(slug) && waitSlugHasLetterRE.MatchString(slug) {
			add(strings.ToLower(slug))
		}
		for end := indices[1]; end < len(value); {
			continuation := waitContextContinuationRE.FindStringSubmatchIndex(value[end:])
			if len(continuation) < 4 {
				break
			}
			continued := value[end+continuation[2] : end+continuation[3]]
			if end+continuation[3] < len(value) && value[end+continuation[3]] == '/' {
				end += continuation[1]
				continue
			}
			if ticketref.ValidSlug(continued) && waitSlugHasLetterRE.MatchString(continued) {
				add(strings.ToLower(continued))
			}
			end += continuation[1]
		}
	}
}

type waitReferenceIndex struct {
	projects       map[string]*waitProjectIndex
	projectLookups map[string]waitProjectResolution
}

type waitProjectResolution struct {
	path string
	ok   bool
	err  error
}

type waitProjectIndex struct {
	active, archived              map[string]map[string]*task
	activeLoaded, archiveLoaded   bool
	activeEntries, archiveEntries []os.DirEntry
	activeErr, archiveErr         error
	activeDir, archiveDir         string
}

func newWaitReferenceIndex() *waitReferenceIndex {
	return &waitReferenceIndex{projects: make(map[string]*waitProjectIndex), projectLookups: make(map[string]waitProjectResolution)}
}

func (index *waitReferenceIndex) resolveProject(name string) (string, bool, error) {
	if result, ok := index.projectLookups[name]; ok {
		return result.path, result.ok, result.err
	}
	path, ok, err := ticketref.FindProject(name)
	index.projectLookups[name] = waitProjectResolution{path: path, ok: ok, err: err}
	return path, ok, err
}

func (index *waitReferenceIndex) addTasks(tasks []task) error {
	needed, err := collectWaitReferenceRequirements(tasks, index)
	if err != nil {
		return err
	}
	index.addTasksForRequirements(tasks, needed)
	return nil
}

func collectWaitReferenceRequirements(tasks []task, index *waitReferenceIndex) (map[string]map[string]bool, error) {
	needed := make(map[string]map[string]bool)
	for i := range tasks {
		t := &tasks[i]
		if t.status != "ждёт" {
			continue
		}
		refs := append([]string(nil), taskBlockedBy(*t)...)
		closed, _ := taskGoneBlockers(*t)
		refs = append(refs, closed...)
		parsed, err := waitReferencesUsing(taskWait(*t), index.resolveProject)
		if err != nil {
			return nil, err
		}
		refs = append(refs, parsed...)
		for _, ref := range refs {
			project, id, ok, err := waitReferenceTargetErrUsing(taskProject(t.path), ref, index.resolveProject)
			if err != nil {
				return nil, fmt.Errorf("resolve wait reference %q: %w", ref, err)
			}
			if !ok {
				continue
			}
			project = filepath.Clean(project)
			if needed[project] == nil {
				needed[project] = make(map[string]bool)
			}
			needed[project][strings.ToLower(strings.TrimSuffix(id, ".md"))] = true
		}
	}
	return needed, nil
}

func (index *waitReferenceIndex) addTasksForRequirements(tasks []task, needed map[string]map[string]bool) {
	for i := range tasks {
		t := &tasks[i]
		project := filepath.Clean(taskProject(t.path))
		if project == "." || project == "" {
			continue
		}
		entry := index.project(project)
		if filepath.Base(filepath.Dir(t.path)) == "tasks-archive" || filepath.Base(filepath.Dir(t.path)) == "archive" {
			entry.archiveLoaded = true
			addWaitIndexTask(&entry.archived, t)
		} else {
			entry.activeLoaded = true
		}
		if waitTaskMatchesRequirement(*t, needed[project]) {
			if filepath.Base(filepath.Dir(t.path)) == "tasks-archive" || filepath.Base(filepath.Dir(t.path)) == "archive" {
				addWaitIndexTask(&entry.archived, t)
			} else {
				addWaitIndexTask(&entry.active, t)
			}
		}
	}
}

func waitTaskMatchesRequirement(t task, needed map[string]bool) bool {
	if len(needed) == 0 {
		return false
	}
	if needed[strings.ToLower(strings.TrimSuffix(t.slug, ".md"))] || needed[strings.ToLower(strings.TrimSuffix(filepath.Base(t.path), ".md"))] {
		return true
	}
	for _, old := range taskRenamedFrom(t) {
		if needed[strings.ToLower(strings.TrimSuffix(old, ".md"))] {
			return true
		}
	}
	return false
}

func addWaitIndexTask(index *map[string]map[string]*task, t *task) {
	if *index == nil {
		*index = make(map[string]map[string]*task)
	}
	path := filepath.Clean(t.path)
	add := func(id string) {
		id = strings.ToLower(strings.TrimSuffix(id, ".md"))
		if id == "" {
			return
		}
		if (*index)[id] == nil {
			(*index)[id] = make(map[string]*task)
		}
		(*index)[id][path] = t
	}
	add(t.slug)
	add(filepath.Base(t.path))
	for _, old := range taskRenamedFrom(*t) {
		add(old)
	}
}

func findWaitIndexTask(index map[string]map[string]*task, id string) (*task, bool, bool) {
	id = strings.ToLower(strings.TrimSuffix(id, ".md"))
	matches := index[id]
	for path, found := range matches { // the ticket of that very name before those that had it
		if strings.EqualFold(filepath.Base(path), id+".md") {
			return found, true, false
		}
	}
	if len(matches) > 1 {
		return nil, false, true
	}
	if len(matches) == 0 {
		return nil, false, false
	}
	for _, found := range matches {
		return found, true, false
	}
	return nil, false, false
}

func (index *waitReferenceIndex) project(project string) *waitProjectIndex {
	project = filepath.Clean(project)
	entry := index.projects[project]
	if entry == nil {
		entry = &waitProjectIndex{}
		index.projects[project] = entry
	}
	return entry
}

func (index *waitReferenceIndex) lookupErr(project, id string) (*task, bool, error) {
	entry := index.project(project)
	if found, ok, ambiguous := findWaitIndexTask(entry.active, id); ambiguous {
		return nil, false, fmt.Errorf("ambiguous wait reference %q in %s", id, project)
	} else if ok {
		return found, ok, nil
	}
	if found, ok, ambiguous := findWaitIndexTask(entry.archived, id); ambiguous {
		return nil, false, fmt.Errorf("ambiguous wait reference %q in %s", id, project)
	} else if ok {
		return found, ok, nil
	}
	if found, ok, err := index.lookupActive(project, id); err != nil || ok {
		return found, ok, err
	}
	if !entry.archiveLoaded {
		entry.archiveLoaded = true
		archive, err := ticketref.ArchiveDir(project)
		if err != nil {
			entry.archiveErr = err
		} else {
			entry.archiveDir = archive
			entry.archiveEntries, entry.archiveErr = readWaitEntries(archive)
		}
	}
	if entry.archiveErr != nil {
		return nil, false, entry.archiveErr
	}
	found, ok, ambiguous, err := lookupWaitEntry(entry.archiveEntries, entry.archiveDir, id)
	if err != nil {
		return nil, false, err
	}
	if ambiguous {
		return nil, false, fmt.Errorf("ambiguous wait reference %q in %s", id, project)
	}
	return found, ok, nil
}

// lookupActive looks a ticket up in docs/tasks alone, without the archive.
func (index *waitReferenceIndex) lookupActive(project, id string) (*task, bool, error) {
	entry := index.project(project)
	if found, ok, ambiguous := findWaitIndexTask(entry.active, id); ambiguous {
		return nil, false, fmt.Errorf("ambiguous wait reference %q in %s", id, project)
	} else if ok {
		return found, ok, nil
	}
	if !entry.activeLoaded {
		entry.activeLoaded = true
		entry.activeDir = filepath.Join(project, "docs/tasks")
		entry.activeEntries, entry.activeErr = readWaitEntries(entry.activeDir)
	}
	if entry.activeErr != nil {
		return nil, false, entry.activeErr
	}
	found, ok, ambiguous, err := lookupWaitEntry(entry.activeEntries, filepath.Join(project, "docs/tasks"), id)
	if err != nil {
		return nil, false, err
	}
	if ambiguous {
		return nil, false, fmt.Errorf("ambiguous wait reference %q in %s", id, project)
	}
	return found, ok, nil
}

func readWaitEntries(dir string) ([]os.DirEntry, error) {
	info, statErr := os.Stat(dir)
	if statErr == nil && info.IsDir() && info.Mode().Perm()&0o555 == 0 {
		return nil, os.ErrPermission
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

func lookupWaitEntry(entries []os.DirEntry, dir, id string) (*task, bool, bool, error) {
	var matches []*task
	id = strings.TrimSuffix(id, ".md")
	_, full := parseTaskName(id + ".md")
	exact := full && slices.ContainsFunc(entries, func(entry os.DirEntry) bool { return strings.EqualFold(entry.Name(), id+".md") })
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		parsed, validName := parseTaskName(name)
		base := strings.TrimSuffix(name, ".md")
		wanted := strings.EqualFold(base, id) || validName && !exact && (sameCreation(name, id+".md") || strings.EqualFold(parsed.slug, id))
		if !wanted {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := entry.Info()
		if err != nil {
			return nil, false, false, fmt.Errorf("stat wait reference %s: %w", path, err)
		}
		if info.Mode().Perm()&0o444 == 0 {
			return nil, false, false, os.ErrPermission
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, false, false, fmt.Errorf("read wait reference %s: %w", path, err)
		}
		if !validName {
			if strings.Contains(name, "-"+id+".") {
				return nil, false, false, fmt.Errorf("invalid task filename %s", name)
			}
			continue
		}
		t, err := parseTaskFile(path, string(data), info, false)
		if err != nil {
			return nil, false, false, fmt.Errorf("wait reference: %w", err)
		}
		matches = append(matches, &t)
	}
	if len(matches) > 1 {
		return nil, false, true, nil
	}
	if len(matches) == 0 {
		return nil, false, false, nil
	}
	return matches[0], true, false, nil
}

func lookupWaitReferenceErr(project, ref string, index *waitReferenceIndex) (*task, bool, error) {
	if index == nil {
		index = newWaitReferenceIndex()
	}
	project, id, ok, targetErr := waitReferenceTargetErrUsing(project, ref, index.resolveProject)
	if targetErr != nil {
		return nil, false, targetErr
	}
	if !ok {
		return nil, false, nil
	}
	linked, ok, err := index.lookupErr(project, id)
	return linked, ok && linked != nil, err
}

func waitReferenceTargetErrUsing(project, ref string, resolve func(string) (string, bool, error)) (string, string, bool, error) {
	parts := strings.Split(ref, "/")
	id := ref
	if len(parts) == 2 {
		var root string
		var ok bool
		var err error
		if slices.Contains(ticketref.RootNames, parts[0]) {
			var found []string
			if found, err = ticketref.RootFolders(parts[0]); len(found) == 1 {
				root, ok = found[0], true
			}
		} else {
			root, ok, err = resolve(parts[0])
		}
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", "", false, nil
			}
			return "", "", false, fmt.Errorf("resolve project %q: %w", parts[0], err)
		}
		if !ok {
			return "", "", false, nil
		}
		project, id = root, parts[1]
	} else if len(parts) == 3 && (parts[0] == "git" || parts[0] == "work") {
		if parts[1] == "" || parts[1] == "." || parts[1] == ".." || !ticketref.ValidProjectName(parts[1]) {
			return "", "", false, nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", false, fmt.Errorf("resolve wait reference home: %w", err)
		}
		project, id = filepath.Join(home, parts[0], parts[1]), parts[2]
	}
	if !ticketref.ValidID(id) {
		return "", "", false, nil
	}
	return project, id, true, nil
}

func isJournal(t task) bool {
	if t.facts != nil {
		return t.facts.Journal
	}
	return journalFromBody(t.body)
}

func taskWait(t task) string {
	if t.facts != nil {
		return t.facts.Waits
	}
	return waiting(t.body)
}

func taskExecutor(t task) string {
	if t.facts != nil {
		return t.facts.Executor
	}
	return executor(t.body)
}

func taskRenamedFrom(t task) []string {
	if t.facts != nil {
		return t.facts.RenamedFrom
	}
	return renamedFrom(t.body)
}

func taskWaitAndCloseStamps(t task) (waited, closed string) {
	if t.facts != nil {
		return t.facts.WaitedStamp, t.facts.ClosedStamp
	}
	return waitAndCloseStamps(t.body)
}

func taskBlockedBy(t task) []string {
	if t.facts != nil {
		return t.facts.BlockedBy
	}
	return headerLinks(t.body, blockedPrefix)
}

// nextGroup orders the queue. Work already begun under a closed pair stays in the
// queue without pushing out CRIT and HIGH, and goes ahead of new work.
func nextGroup(t task, actor string, gate queuegate.Scope) int {
	prio := normalizePrio(t.prio)
	if prio == "CRIT" {
		return 0
	}
	if t.status != "открыт" && !ticketPasses(t, gate) {
		return 3
	}
	if t.status == "в работе" && strings.EqualFold(taskExecutor(t), actor) {
		return 1
	}
	if prio == "HIGH" {
		return 2
	}
	if prio == "MED" {
		return 4
	}
	return 5
}

func orderedNextCandidates(tasks []task, actor string, gate queuegate.Scope) []task {
	return orderedNextCandidatesUsing(tasks, actor, gate, refBlockMark)
}

func orderedNextCandidatesForList(tasks []task, actor string, gate queuegate.Scope, allProjects map[string][]task) []task {
	lookup := func(project, ref string, errout io.Writer) string {
		return cachedListBlockMark(project, ref, allProjects, errout)
	}
	return orderedNextCandidatesUsing(tasks, actor, gate, lookup)
}

func orderedNextCandidatesUsing(tasks []task, actor string, gate queuegate.Scope, blockMark func(string, string, io.Writer) string) []task {
	candidates := nextCandidates(tasks, actor, gate)
	bySlug := make(map[string]*task, len(tasks))
	indices := make([]int, len(tasks))
	for i := range tasks {
		bySlug[tasks[i].slug] = &tasks[i]
		indices[i] = i
	}
	sort.Slice(indices, func(i, j int) bool {
		return tasks[indices[i]].slug < tasks[indices[j]].slug
	})
	depths := make(map[string]int, len(tasks))
	visiting := make(map[string]bool, len(tasks))
	var depth func(*task) int
	depth = func(t *task) int {
		if value, ok := depths[t.slug]; ok {
			return value
		}
		if visiting[t.slug] {
			return 0
		}
		visiting[t.slug] = true
		maxDepth := 0
		for _, ref := range taskBlockedBy(*t) {
			target, found := bySlug[ref]
			if strings.Contains(ref, "/") || !found {
				if maxDepth < 1 && blockMark(taskProject(t.path), ref, io.Discard) != "" {
					maxDepth = 1
				}
				continue
			}
			if taskstate.ClosedStatus(target.status) || isArchivedTask(target.path) {
				continue
			}
			if targetDepth := 1 + depth(target); targetDepth > maxDepth {
				maxDepth = targetDepth
			}
		}
		delete(visiting, t.slug)
		depths[t.slug] = maxDepth
		return maxDepth
	}
	for _, i := range indices {
		depth(&tasks[i])
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := candidates[i], candidates[j]
		leftGroup, rightGroup := nextGroup(left, actor, gate), nextGroup(right, actor, gate)
		if leftGroup != rightGroup {
			return leftGroup < rightGroup
		}
		if depths[left.slug] != depths[right.slug] {
			return depths[left.slug] < depths[right.slug]
		}
		if !left.created.Equal(right.created) {
			return left.created.Before(right.created)
		}
		return left.slug < right.slug
	})
	return candidates
}

func cachedListBlockMark(project, ref string, allProjects map[string][]task, errout io.Writer) string {
	dir, id, err := referenceLocation(project, ref)
	if err != nil { //nolint:silent-error-handling // The existing resolver handles diagnostics and transfer-ledger fallbacks.
		return refBlockMark(project, ref, errout)
	}
	loaded, ok := allProjects[filepath.Clean(dirProject(dir))]
	if !ok {
		return refBlockMark(project, ref, errout)
	}
	var match *task
	matches := 0
	for i := range loaded {
		candidate := &loaded[i]
		if candidate.statusErr {
			// The plain resolver parses status strictly and fails on any such ticket in the
			// project; the same project goes through it so the rank stays as without the cache.
			return refBlockMark(project, ref, errout)
		}
		if matchesID(*candidate, id) {
			match = candidate
			matches++
		}
	}
	if matches != 1 || isArchivedTask(match.path) {
		return refBlockMark(project, ref, errout)
	}
	if !taskstate.ClosedStatus(match.status) {
		return " заблокирован: " + ref
	}
	return ""
}

func nextLine(choice nextChoice, errout io.Writer) string {
	var row bytes.Buffer
	printTask(&row, choice.task, "", errout)
	line := strings.TrimSuffix(row.String(), "\n")
	if choice.task.status == "ждёт" {
		if wake := wakeReasons(choice.task, waitTriggers(choice.task)); len(wake) > 0 {
			line += " сработало: " + strings.Join(wake, ", ")
			if !waitIsDateAlone(taskWait(choice.task)) {
				line += "; остальной текст условия не проверен"
			}
		}
	}
	if choice.gate.Valid && !choice.gate.Live {
		line += " закрыто"
	}
	return line
}

// completion — проверяющий и проверка последней строки «готово» журнала: тикет могли открыть заново.
func completion(s string) (checker, check, checkerSession string) {
	for _, record := range journalLines(s) {
		_, after, ok := strings.Cut(journalRecordHeader(record), " готово — ")
		if !ok {
			continue
		}
		if who, what, ok := strings.Cut(after, ": "); ok {
			checker, check, checkerSession = completionParts(who, what)
		} else if who, what, ok := strings.Cut(after, " — "); ok {
			checker, check, checkerSession = completionParts(who, what)
		}
	}
	return checker, check, checkerSession
}

func completionParts(who, check string) (string, string, string) {
	checker := strings.TrimSpace(who)
	const marker = " (session "
	if i := strings.LastIndex(checker, marker); i >= 0 && strings.HasSuffix(checker, ")") {
		session := strings.TrimSuffix(checker[i+len(marker):], ")")
		checker = strings.TrimSpace(checker[:i])
		return checker, strings.TrimSpace(check), session
	}
	return checker, strings.TrimSpace(check), ""
}

func writeListJSON(root string, ts []task, labels map[string]string, loadedByProject map[string][]task, o options, out, errout io.Writer) int {
	if o.root != "" {
		var err error
		root, err = filepath.Abs(o.root)
		if err != nil {
			return fail(errout, err)
		}
	}
	waitIndex, err := indexLoadedWaitReferences(loadedByProject)
	if err != nil {
		return fail(errout, fmt.Errorf("index wait references: %w", err))
	}
	attachWaitReferenceIndex(ts, loadedByProject, waitIndex)
	takes := newTakeView(errout)
	ranks := make(map[string]int)
	projects := make(map[string][]task)
	for i := range ts {
		t := &ts[i]
		project := root
		if o.root != "" {
			project = taskProject(t.path)
		} else if o.mainRoot != "" {
			project = o.mainRoot
		}
		if _, ok := projects[project]; ok {
			continue
		}
		projects[project] = loadedByProject[filepath.Clean(taskProject(t.path))] // in a worktree, its own tickets
	}
	for project, loaded := range projects {
		state := takes.project(project, errout)
		if state.refused {
			continue
		}
		actor := o.by
		if actor == "" {
			actor = state.master
		}
		ordered := orderedNextCandidatesForList(loaded, actor, state.scope, loadedByProject)
		for i := range ordered {
			ranks[ordered[i].path] = i + 1
		}
	}
	objects := make([]taskJSON, 0, len(ts))
	for i := range ts {
		t := &ts[i]
		repo := ""
		if o.root != "" {
			repo = labels[t.path]
		}
		obj := taskObject(root, *t, repo, false)
		project := root
		if o.root != "" {
			project = taskProject(t.path)
		} else if o.mainRoot != "" {
			project = o.mainRoot
		}
		can := takes.canTake(*t, project, errout)
		obj.CanTake = &can
		if rank, ok := ranks[t.path]; ok {
			obj.NextRank = &rank
		}
		objects = append(objects, obj)
	}
	if err := json.NewEncoder(out).Encode(objects); err != nil {
		return fail(errout, err)
	}
	return 0
}

func indexLoadedWaitReferences(loadedByProject map[string][]task) (*waitReferenceIndex, error) {
	index := newWaitReferenceIndex()
	needed := make(map[string]map[string]bool)
	for _, loaded := range loadedByProject {
		neededByProject, err := collectWaitReferenceRequirements(loaded, index)
		if err != nil {
			return nil, err
		}
		for project, refs := range neededByProject {
			if needed[project] == nil {
				needed[project] = make(map[string]bool)
			}
			for ref := range refs {
				needed[project][ref] = true
			}
		}
	}
	for _, loaded := range loadedByProject {
		index.addTasksForRequirements(loaded, needed)
	}
	return index, nil
}

func attachWaitReferenceIndex(tasks []task, loadedByProject map[string][]task, index *waitReferenceIndex) {
	for project, loaded := range loadedByProject {
		for i := range loaded {
			loaded[i].waitIndex = index
		}
		loadedByProject[project] = loaded
	}
	for i := range tasks {
		tasks[i].waitIndex = index
	}
}

func showJSON(root string, t task, out, errout io.Writer) int {
	obj := taskObject(root, t, "", true)
	if err := json.NewEncoder(out).Encode(obj); err != nil {
		return fail(errout, err)
	}
	return 0
}

func lint(root, scanDir string, out, errout io.Writer) int {
	repos, err := taskRepos(root, scanDir)
	if err != nil {
		return fail(errout, err)
	}
	var problems []string
	for _, repo := range repos {
		entries, err := os.ReadDir(filepath.Join(repo, "docs/tasks"))
		if err != nil {
			return fail(errout, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
				continue
			}
			path := filepath.Join(repo, "docs/tasks", entry.Name())
			shown := lintPath(root, scanDir, repo, entry.Name(), path)
			issues, err := lintTicket(path, shown)
			if err != nil {
				return fail(errout, err)
			}
			problems = append(problems, issues...)
		}
	}
	if len(problems) == 0 {
		fmt.Fprintln(out, "ok")
		return 0
	}
	for _, problem := range problems {
		fmt.Fprintln(out, problem)
	}
	return exitNone
}

func lintPath(root, scanDir, repo, name, path string) string {
	if scanDir != "" {
		return filepath.ToSlash(filepath.Join(filepath.Base(repo), "docs/tasks", name))
	}
	return relative(root, path)
}

func lintTicket(path, shown string) ([]string, error) {
	bodyBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read ticket %s: %w", path, err)
	}
	body := string(bodyBytes)
	var issues []string
	subjectStatus, err := taskstate.Status(body)
	subjectActive := err != nil || !taskstate.ClosedStatus(subjectStatus)
	project := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	for _, ref := range headerLinks(body, blockedPrefix) {
		dir, neighbor, err := linkedPath(project, ref)
		if err != nil {
			issues = append(issues, shown+": blocking reference "+ref+" cannot be resolved: "+err.Error())
			continue
		}
		b, e := os.ReadFile(neighbor)
		if e != nil {
			continue
		}
		other, parseErr := parseTask(neighbor, string(b), false)
		if parseErr != nil {
			return nil, parseErr
		}
		name, valid := parseTaskName(filepath.Base(path))
		if !valid {
			continue
		}
		active := !taskstate.ClosedStatus(other.status)
		if active && blockPrioRank(other.prio) > blockPrioRank(name.prio) {
			issues = append(issues, shown+": priority below blocking ticket "+ref)
		}
		if !active || !subjectActive {
			continue
		}
		reverse, refErr := ticketRef(dirProject(dir), project, name.slug)
		if refErr != nil {
			return nil, refErr
		}
		if !slices.Contains(headerLinks(other.body, blocksPrefix), reverse) {
			issues = append(issues, shown+": blocking link "+ref+" has no reverse Блокирует reference")
		}
	}
	name, validName := parseTaskName(filepath.Base(path))
	if !validName {
		issues = append(issues, shown+": invalid file name")
	} else if (name.prio == "CRIT" || name.prio == "HIGH") && name.date+"-"+name.clock >= mandatoryWhySince && headerValue(body, whyPrefix) == "" {
		issues = append(issues, shown+": "+name.prio+" without Причина")
	}
	return append(issues, lintTicketBody(body, shown)...), nil
}

func lintTicketBody(body, shown string) []string {
	var issues []string
	_, statusValue, hasStatus := taskstate.StatusLine(body)
	if hasStatus && !taskstate.ValidStatus(statusValue) {
		issues = append(issues, shown+": unknown status "+statusValue)
	}
	if !hasStatus {
		return issues
	}
	issues = append(issues, lintTicketSections(body, shown)...)
	if statusValue == "готово" {
		issues = append(issues, lintCompletion(body, shown)...)
	}
	return issues
}

func lintTicketSections(body, shown string) []string {
	var issues []string
	_, acceptance := sectionBody(body, "## Приёмка")
	_, oldCheck := sectionBody(body, "## Чем проверить")
	_, hasJournal := sectionBody(body, "## Журнал")
	if !acceptance && !oldCheck {
		issues = append(issues, shown+": missing Приёмка or Чем проверить section")
	}
	if !hasJournal {
		issues = append(issues, shown+": missing Журнал section")
	}
	if noCheck(body) {
		issues = append(issues, shown+": empty Приёмка")
	}
	if err := validatePlanSection(body); err != nil {
		issues = append(issues, shown+": "+err.Error())
	}
	return issues
}

// missingVerification reports whether check is the marker done writes without --check, possibly followed
// only by the suffixes done itself appends; a user check that merely starts with the marker's words is a check.
func missingVerification(check string) bool {
	if check == noVerification {
		return true
	}
	rest, ok := strings.CutPrefix(check, noVerification+"; ")
	if !ok {
		return false
	}
	for _, suffix := range []string{"graft gate: ", "гейт пропущен: ", "glint: "} {
		if strings.HasPrefix(rest, suffix) {
			return true
		}
	}
	return false
}

func lintCompletion(body, shown string) []string {
	checker, check, _ := completion(body)
	if checker == "" || check == "" || missingVerification(check) {
		return []string{shown + ": готово without journal verification"}
	}
	if doer := executor(body); doer != "" && strings.EqualFold(checker, doer) {
		return []string{shown + ": checker equals executor"}
	}
	return nil
}

func archive(root, _ string, o options, out, errout io.Writer) int {
	repos, err := taskRepos(root, o.root)
	if err != nil {
		return fail(errout, err)
	}
	base := root
	if o.root != "" {
		base, err = filepath.Abs(o.root)
		if err != nil {
			return fail(errout, err)
		}
	}
	cut := time.Now().Add(-o.older)
	var moved []string
	var failed error
	for _, repo := range repos {
		got, err := archiveFolder(filepath.Join(repo, "docs/tasks"), cut)
		moved = append(moved, got...)
		failed = errors.Join(failed, err)
	}
	fmt.Fprintf(out, "archived %d\n", len(moved))
	for _, p := range moved {
		fmt.Fprintln(out, relative(base, p))
	}
	if failed != nil {
		return fail(errout, failed)
	}
	return 0
}
