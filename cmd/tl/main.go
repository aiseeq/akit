// tl — транскрипты сессий агентов коротким ответом для агента: окно по времени и роли (человек, агент, команда,
// вывод, письма сессий, ответы в окне вопроса), поиск по одной сессии или по всем проектам. Строка события несёт
// ссылку id:строка, полный текст — `tl id:строка`. Вбирает user-word и поиск реплик из prior.
//
// Коды выхода: 0 — события есть, 1 — ничего не нашлось, 2 — ошибка вызова, 3 — событий мало для --q, 4 — ошибка
// чтения или записи.
package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aiseeq/akit/v2/buildversion"
	"github.com/aiseeq/akit/v2/clihelp"
	"github.com/aiseeq/akit/v2/internal/cliout"
	"github.com/aiseeq/akit/v2/timearg"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

const usage = `tl — session transcripts, briefly: a time/role window or a search.

Usage:
  tl [SESSION...] [flags]     events of sessions (default: this session)
  tl --all [flags]            all Claude Code transcripts (default --since 7d)
  tl REF [REF...]              events in full; REF is id:line, id:a-b, id:a..b or id:a,b,c
  tl restore SESSION [--to DIR | --list]  write a transcript back from the database
  tl traces [--tmp DIR]... [ID...]        JSON: what a session leaves on disk, for a program that removes it
  tl --version                 print the build version
  tl --help-json               print machine-readable help

  ID in a link may be longer than 8 characters when needed to distinguish sessions.
  "== ID name" stands before the first event of a session; tl ID --max 1 adds the path of its transcript.

SESSION is a live session name (main), a session id or its prefix (6+), or a .jsonl
path (Claude Code or codex rollout).
REF is id:line, an inclusive id:first-last or id:first..last range, or a comma-separated list of lines.

  --role R,R    user ask peer agent think cmd out attach note, or all
                (assistant = agent, tool = cmd: the names in jsonl)
                (default user,ask,peer,agent: the conversation)
  --since T     from time T: 12:05, 25.10, "25.10 12:05", 2026-10-25T10:05,
                2026-10-25T10:05:00, 2026-10-25T10:05:00Z, 2026-10-25T10:05:00+01:00,
                or ago: 30m 2h 3d (default --all window: 7d)
  --until T     up to time T, same forms
  --grep RE     events whose text matches RE (case-insensitive); the name of the tool or attachment and a
                space stand before it: --role cmd --grep '^Agent ' finds the calls of a tool in seconds
                over months. Of Write and Edit it sees the path.
                Unparsable line counts include only lines retained for parsing.
  --raw RE      raw jsonl lines matching RE (case-insensitive), e.g. --raw '"hook_cancelled"';
                masked like all output (see Masking). Seconds over months when the pattern has a word;
                without one (--raw '.') it reads every line. It does not see inside base64
                (images, signatures of thinking)
  --json        with --grep or --raw: print the jsonl line of each matching event as JSON, once;
                with --raw the lines only in hidden roles are counted on stderr
  --around N    with --grep: N characters of text on each side of every match, not the
                start of the event; near matches share a piece, "…(+K)…" stands for K
                characters left out. An event without a match in its text (-C) keeps --width
  -C N          with --grep: N events around each hit
  --all         all indexed Claude Code transcripts, including subagents
  --no-subagents with --all: omit subagent transcripts
  --subagents   with SESSION: include that session's subagents
  --codex       with --all: also codex rollouts of worker fighters
  --codex-ext   with --all: also indexed codex rollouts outside worker
                (links use transcript paths)
  --project S   with --all: project folders containing S, a path in full or a
                part of the name; codex checks the
                transcript path and working directory (worker task directory if
                the session has no cwd)
  --max N       last N events (default 100, 0 = all); a word common in the last three days is not counted further back
  --width N     characters of text per event (default 300, 0 = whole)
  --usage       tokens, API cost, and subscription-week percentage instead of
                events: a TSV row per session and the total (--role defaults to all); the
                summary names the transcripts read: runs that leave none
                (claude -p --no-session-persistence) are not in it; --codex
                and --codex-ext include token_count from codex rollouts
  --open-questions  list question sentences and whether the user replied (SESSION only)
                One row per sentence with '?', linked to its event. Replies are
                matched by file order. AskUserQuestion calls whose window was
                declined or not shown are skipped. '?' inside URLs, code and quotes
                does not count. Fenced code is skipped; the last paragraph is
                the prose before a trailing code fence. Tool output, peer and
                subagent messages and reminder-only messages do not count.
                No questions is an empty successful result (exit 0).
  --worktime    Jira worktime for --grep; a key chunk starts at a key event
                and ends at the last activity within --key-gap after the last
                key match (inclusive; default 15m). Activity events: messages
                (user, ask, peer, agent, notes), tool calls and results; gaps > --gap
                split activity (default 3m). Key roles: user, agent, cmd,
                note/prompt, peer; out is not searched.
                A bare --grep key matches as a whole word (any script) only in
                --worktime; a key with regex characters stays as written.
                Key mentions in command arguments and probes count as events.
                Activity is clipped to --since/--until. Subagents launched
                inside a parent key chunk (through one minute after its end)
                count all activity; a brief with a key uses its own key chunks.
                A codex rollout without a key in its own prompt, text or
                commands is not counted; codex rollouts need --codex. A lone event
                is 1m. Midnight crossings split at local midnight; day rows
                round up to 15m and total sums the rounded rows.
  --workweek    with --worktime: one line "total<TAB>…" in Jira hours of an
                8×5 week instead of rows per day: the wall time of the period
                (24×7) × 40/168 (÷4.2), rounded up to 15m.
  --gap D       activity split threshold (default 3m)
  --key-gap D   maximum time after a key match to keep a key chunk open (default 15m)
  --wait PROG [SUB]  nearest-rank percentile of program wait time in milliseconds
                (default --q 50; example: --all --since 24h --wait 'tk done' --q 95)
                Uses the loader's wait records and parses stored lines for
                transcripts with incomplete records.
  --wait-all    TSV per start day, program and subcommand; wrapper-only commands use their first program;
                jq FILE and grep -r are programs, not wrappers; a command of several programs is left out,
                also when one of them runs only in a loop;
                subcommand * is the row over all calls of the program that day
  --q N         percentile for --wait, from 1 to 99 (default 50); needs at least
                3 events for --q 50 and below, 20 above
  Large --wait and --wait-all queries use the graft heavy queue.

restore writes a transcript the database holds to where it was, byte for byte, for --resume: a session with
its tool-results, its subagents and their metadata, a subagent with its metadata, a codex rollout alone.
Where tlfeed runs with --cut-images, small pictures that say so stand for old images tools returned.
A line over 256 MiB comes without the pictures and files inside it, or as a record of its length: stderr says so.
Nothing is written over: a transcript in place, or another file of the set with other content, is
refused and nothing changes. The files get the current time, or Claude Code would delete them as old.
  --to DIR      the same tree below DIR, paths from the home folder
  --list        write nothing; print path, size and sha256 of every file as the database holds it
                (TSV, the transcript first). It also names files deleted from disk before the rest
A transcript loaded in part is refused. The loader need not run, but it must have stored the files: look at
blobs_left in its state file. Other files of a session folder, such as its title, are not stored.
Exit: 0 done, 2 usage or no such session, 4 refused, no answer of the database, a read or write error.

traces prints one JSON object and reads only files, not the database. ID is a full session ID; its transcript
may be gone already ("transcript": false). Paths are absolute, those of temporary folders with symbolic links resolved; folders that do
not exist are left out. Without an ID only codexFolders and registry are filled. The answer is true at the
moment it is given: ask right before removing, not once for a long cleaning.
  sessions[].folders   the temporary folders of ID: s/<number>, the older <project>/<ID>, and those its
                transcripts name. "removable" is true when a folder may go together with ID: it is ID's own
                and nobody else is in it. "others" says who is, by "why": same-number (another known session
                with this number), owner (the folder is of that session, ID is its fork), works-here (a
                session that is not dead has this folder or one inside it, by its ID or its transcripts). A folder that is not ID's own is
                never removable, also when its owner is unknown.
  codexFolders  where the loader reads codex rollouts: of worker tasks and of ~/.config/akit/codex-roots
  registry      records of ~/.claude/sessions with "state" alive, dead or unknown: take unknown for alive
  scratchpadRoots  the folders claude-<uid> looked into: in CLAUDE_CODE_TMPDIR (environment and
                settings.json), in /tmp and in each --tmp DIR; a folder elsewhere is found only while a
                transcript names it, so to look again after the removal pass its directory in --tmp
  errors        what could not be read; then nothing is removable and the exit code is 4
The first call reads the transcripts of all live sessions, gigabytes of them; what was read is kept in
$XDG_STATE_HOME/akit/named-scratchpads.json (~/.local/state by default), of sessions that are not dead only, and later calls take seconds.
Exit: 0 done, 2 usage, 4 something could not be read (the object is printed all the same).

Roles: user — typed by the human; ask — the human's answer in a question
dialog; peer — a message from another session; agent — the agent's text;
think — the agent's thinking (often empty: not saved); cmd — a tool call (Bash
command as is); out — tool output; attach — a Claude Code attachment (hook,
diagnostics, …); note — background task notices, compaction, briefs and
program prompts, Claude Code system records (Who system), codex token counts.
A word and the text around it, instead of grep '.{0,300}WORD.{0,300}', which can take gigabytes:
  tl SESSION --role all --grep WORD --around 300         one session, commands and their output too
  tl DIR/ID.jsonl --role all --grep WORD --around 300    instead of grep over a transcript file
  tl --all --since 2d --grep WORD --around 300           all sessions
  rg --no-mmap --dfa-size-limit 10M -o '.{0,300}WORD.{0,300}' FILE    any other file, or stdin without
                FILE: memory is about twice the longest line plus 30 MiB; secrets are not masked
Masking: all output, --raw too, has secret values replaced with
[скрыто:KIND len=N #TAG]: N is the hidden value's length in characters, TAG a
hash of it under a local key ($XDG_STATE_HOME/akit/mask-key, by default
~/.local/state/akit/mask-key, created on first run). Equal values get equal
TAGs across tl calls; a TAG holds 24 bits, so different values rarely share
one. The value itself is not recoverable. The mask also hides some names that look like keys (a long
pk_test_… identifier): N tells whether it may be the name you expect, and the
same TAG elsewhere shows where the same text recurs. Without the key the
markers are [скрыто:KIND] and stderr says why.
Database: tl answers --all, --grep, --raw, --usage, --wait, --wait-all, SESSION and REF from
the ClickHouse tables of the transcript loader (TL_CLICKHOUSE_URL, default
http://127.0.0.1:18123; TL_CLICKHOUSE_DB, default tr; read-only). Each answer reports the loader's freshness time.
If the database is unavailable, stale, unhealthy, or belongs to another home, tl refuses with a reason.
For a live Claude session, a REF with its full UUID can also read lines beyond the loaded boundary
of its latest transcript. Use the line numbers printed by tl. TL_DB_TRACE=1 prints query timings.
TL_BACKEND was removed in v2. Values db and db-only warn, other nonempty values fail with exit 2.
Exit: 0 found, 1 none (for a REF also a line without an event), 2 usage, no such
session or a refusal of the database, 3 too few events for --q, 4 read or write error.
`

const (
	exitNone  = 1
	exitUsage = 2
	exitFew   = 3
	exitRead  = 4
)

type options struct {
	roles         map[transcript.Role]bool
	since         time.Time
	until         time.Time
	grep          string
	raw           string
	json          bool
	context       int
	around        int
	all           bool
	codex         bool
	codexExt      bool
	noSubagents   bool
	subagents     bool
	project       string
	max           int
	width         int
	usage         bool
	openQuestions bool
	worktime      bool
	workweek      bool
	gap           time.Duration
	gapSet        bool
	keyGap        time.Duration
	keyGapSet     bool
	waitProg      string
	waitSub       string
	waitAll       bool
	q             int
	qSet          bool
	maxSet        bool
	widthSet      bool
	rolesSet      bool
	version       bool
	args          []string
	originalArgs  []string
}

var errHelp = errors.New("help")
var errHelpJSON = errors.New("help json")
var valueFlags = []string{"--role", "--since", "--until", "--gap", "--key-gap", "--grep", "--raw", "--around", "-C", "--project", "--wait", "--q", "--max", "--width"}

var machineHelp = func() clihelp.Help {
	flags := append(strings.Fields("-h --help --help-json --all --codex --codex-ext --no-subagents --subagents --usage --open-questions --worktime --workweek --version --wait-all --json"), valueFlags...)
	help := clihelp.NewRoot("tl", flags, valueFlags, "args", "read session events or references with optional filters. Exit: 0 found, 1 none, 2 usage, no such session or a refusal of the database, 3 too few events for the percentile of a wait, 4 read or write error.")
	help.Commands[0].NoDashdash = true
	help.Commands = append(help.Commands, clihelp.Command{Path: []string{"restore"}, Flags: strings.Fields("-h --help --to --list"),
		ValueFlags: []string{"--to"}, Rest: "args", Desc: "write a session, a subagent or a codex rollout back from the database; --list prints what it holds", NoDashdash: true}, clihelp.Command{Path: []string{"traces"}, Flags: strings.Fields("-h --help --tmp"), ValueFlags: []string{"--tmp"}, Rest: "args",
		Desc: "JSON for a program: the temporary folders of sessions, the codex folders and the registry of sessions. Exit: 0 done, 2 usage, 4 something could not be read", NoDashdash: true})
	return help
}()

func main() {
	cliout.Run("tl", exitRead, func(stdout io.Writer) int { return start(os.Args[1:], time.Now(), stdout, os.Stderr) })
}

// start parses the arguments and runs tl. What it prints itself is masked like the output of run: an
// error quotes the argument, and a pasted key may be one.
func start(args []string, now time.Time, stdout, stderr io.Writer) int {
	switch os.Getenv("TL_BACKEND") {
	case "":
	case "db", "db-only":
		fmt.Fprintln(stderr, "tl: TL_BACKEND is ignored since v2; tl reads only the database")
	default:
		fmt.Fprintln(stderr, "tl: TL_BACKEND=files was removed in v2; tl reads only the database")
		return exitUsage
	}
	restore := len(args) > 0 && args[0] == "restore"
	traces := len(args) > 0 && args[0] == "traces"
	var opts options
	var err error
	if !restore && !traces { // they have flags of their own
		opts, err = parseArgs(args, now)
	}
	if errors.Is(err, errHelp) {
		printMasked(stdout, usage)
		return 0
	}
	if errors.Is(err, errHelpJSON) {
		if err := clihelp.Print(stdout, machineHelp); err != nil {
			fmt.Fprintf(stderr, "tl: write help: %v\n", err)
			return exitRead
		}
		return 0
	}
	if err != nil {
		printMasked(stderr, fmt.Sprintf("tl: %v\n(tl -h for usage)\n", err))
		return exitUsage
	}
	home, err := os.UserHomeDir()
	if err != nil {
		printMasked(stderr, fmt.Sprintf("tl: %v\n", err))
		return exitUsage
	}
	if traces {
		return tracesMain(args[1:], home, stdout, stderr)
	}
	if err := useMaskKey(maskKeyPath(home)); err != nil {
		printMasked(stderr, fmt.Sprintf("tl: %v\n", err))
	}
	e := env{home: home, configHome: os.Getenv("XDG_CONFIG_HOME"), sessionID: os.Getenv("CLAUDE_CODE_SESSION_ID"), now: now}
	if restore {
		return restoreMain(args[1:], e, stdout, stderr)
	}
	return run(opts, e, stdout, stderr)
}

// printMasked prints like fmt.Fprint, with secret values masked.
func printMasked(w io.Writer, text string) {
	masked, _ := hide(text)
	fmt.Fprint(w, masked)
}

// env — то, что tl берёт из окружения; в тестах подменяется.
type env struct {
	home       string
	configHome string
	sessionID  string
	now        time.Time
	dbState    transcriptdb.State // of tlfeed: how fresh the answer is
	dbTrace    io.Writer
	connect    func() (*chClient, error) // nil: newCHClientFromEnv
}

// client opens the database client of the call.
func (e env) client() (*chClient, error) {
	if e.connect != nil {
		return e.connect()
	}
	return newCHClientFromEnv()
}

func parseArgs(args []string, now time.Time) (options, error) {
	opts := options{max: 100, width: 300, q: 50, gap: defaultWorkGap, keyGap: defaultKeyGap}
	opts.originalArgs = append([]string(nil), args...)
	if err := setRoles(&opts, "user,ask,peer,agent"); err != nil {
		return opts, err
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, val, hasVal := strings.Cut(a, "=")
		if !strings.HasPrefix(a, "-") || a == "-" {
			opts.args = append(opts.args, a)
			continue
		}
		if name == "--help-json" {
			return opts, errHelpJSON
		}
		if name == "-h" || name == "--help" {
			return opts, errHelp
		}
		if setSwitch(&opts, name) {
			continue
		}
		if !slices.Contains(valueFlags, name) {
			return opts, unknownFlag(name)
		}
		if !hasVal {
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s needs a value", name)
			}
			i++
			val = args[i]
		}
		if err := setFlag(&opts, name, val, now); err != nil {
			return opts, err
		}
	}
	if opts.waitProg != "" || opts.waitAll {
		if !opts.rolesSet {
			if err := setRoles(&opts, "all"); err != nil {
				return opts, err
			}
		}
	}
	if opts.usage && !opts.rolesSet {
		if err := setRoles(&opts, "all"); err != nil {
			return opts, err
		}
	}
	return opts, checkCombos(opts)
}

// setSwitch ставит флаг без значения; false — это не переключатель.
func setSwitch(opts *options, name string) bool {
	switch name {
	case "--all":
		opts.all = true
	case "--codex":
		opts.codex = true
	case "--codex-ext":
		opts.codexExt = true
	case "--no-subagents":
		opts.noSubagents = true
	case "--subagents":
		opts.subagents = true
	case "--usage":
		opts.usage = true
	case "--open-questions":
		opts.openQuestions = true
	case "--worktime":
		opts.worktime = true
	case "--workweek":
		opts.workweek = true
	case "--wait-all":
		opts.waitAll = true
	case "--version":
		opts.version = true
	case "--json":
		opts.json = true
	default:
		return false
	}
	return true
}

// checkCombos отвергает флаги, которые не работают друг без друга или вместе.
func checkCombos(opts options) error {
	if opts.json && opts.raw == "" && opts.grep == "" {
		return errors.New("--json works with --grep or --raw")
	}
	if opts.json && (opts.usage || opts.worktime || opts.openQuestions || opts.waitProg != "" || opts.waitAll) {
		return errors.New("--json cannot be used with --usage, --worktime, --open-questions or --wait")
	}
	if opts.json && (opts.context > 0 || opts.around > 0) {
		return errors.New("--json cannot be used with -C or --around: it prints the whole line of each match")
	}
	if err := checkWorktimeCombos(opts); err != nil {
		return err
	}
	if err := checkEventOutputCombos(opts); err != nil {
		return err
	}
	if err := checkScopeCombos(opts); err != nil {
		return err
	}
	if err := checkWaitCombos(opts); err != nil {
		return err
	}
	return checkOpenQuestionsCombos(opts)
}

func checkScopeCombos(opts options) error {
	if (opts.codex || opts.codexExt || opts.project != "" || opts.noSubagents) && !opts.all {
		return errors.New("--codex, --codex-ext, --project and --no-subagents work with --all")
	}
	if opts.subagents && opts.all {
		return errors.New("--subagents works with SESSION, not --all")
	}
	return nil
}

func checkWaitCombos(opts options) error {
	if opts.waitProg != "" || opts.waitAll {
		if opts.usage {
			return errors.New("--wait and --usage cannot be used together")
		}
		if opts.rolesSet || opts.grep != "" || opts.raw != "" || opts.context > 0 || opts.maxSet || opts.widthSet {
			return errors.New("--wait cannot be used with event output options")
		}
		if opts.waitAll && opts.waitProg != "" {
			return errors.New("--wait-all and --wait cannot be used together")
		}
		if opts.waitAll && opts.qSet {
			return errors.New("--q works with --wait")
		}
	} else if opts.qSet {
		return errors.New("--q works with --wait")
	}
	return nil
}

func checkOpenQuestionsCombos(opts options) error {
	if opts.openQuestions && openQuestionsOutputOptionsSet(opts) {
		return errors.New("--open-questions works with SESSION, not event output options")
	}
	return nil
}

func openQuestionsOutputOptionsSet(opts options) bool {
	return opts.all || opts.subagents || opts.usage || opts.worktime || opts.waitProg != "" || opts.waitAll || opts.qSet ||
		opts.rolesSet || !opts.since.IsZero() || !opts.until.IsZero() || opts.grep != "" || opts.raw != "" ||
		opts.maxSet || opts.widthSet
}

func checkWorktimeCombos(opts options) error {
	if opts.worktime && !opts.all {
		return errors.New("--worktime works with --all")
	}
	if opts.worktime && opts.grep == "" {
		return errors.New("--worktime needs --grep")
	}
	if opts.worktime && opts.usage {
		return errors.New("--worktime and --usage cannot be used together")
	}
	if opts.worktime && (opts.waitProg != "" || opts.waitAll) {
		return errors.New("--worktime and --wait cannot be used together")
	}
	if !opts.worktime && opts.workweek {
		return errors.New("--workweek works with --worktime")
	}
	if !opts.worktime && opts.gapSet {
		return errors.New("--gap works with --worktime")
	}
	if !opts.worktime && opts.keyGapSet {
		return errors.New("--key-gap works with --worktime")
	}
	if opts.worktime && worktimeOutputFlagSet(opts) {
		return errors.New("--worktime cannot be used with --raw, --max, --width, --role, --around or -C")
	}
	return nil
}

func worktimeOutputFlagSet(opts options) bool {
	return opts.raw != "" || opts.maxSet || opts.widthSet || opts.rolesSet || opts.context > 0 || opts.around > 0
}

func checkEventOutputCombos(opts options) error {
	if opts.context > 0 && opts.grep == "" {
		return errors.New("-C works with --grep")
	}
	if opts.around > 0 && opts.grep == "" {
		return errors.New("--around works with --grep, also beside --raw: --raw matches the JSON line, --grep the text to cut")
	}
	if opts.around > 0 && opts.usage {
		return errors.New("--around and --usage cannot be used together")
	}
	return nil
}

func setFlag(opts *options, name, val string, now time.Time) error {
	if name == "--role" {
		opts.rolesSet = true
		return setRoles(opts, val)
	}
	if name == "--since" || name == "--until" {
		parsed, err := timearg.Parse(val, now)
		if name == "--since" {
			opts.since = parsed
		} else {
			opts.until = parsed
		}
		return err
	}
	if name == "--gap" || name == "--key-gap" {
		if name == "--gap" {
			opts.gapSet = true
		} else {
			opts.keyGapSet = true
		}
		gap, err := time.ParseDuration(val)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if gap <= 0 {
			return fmt.Errorf("%s needs a duration > 0, got %q", name, val)
		}
		if name == "--gap" {
			opts.gap = gap
		} else {
			opts.keyGap = gap
		}
		return nil
	}
	return setOtherFlag(opts, name, val)
}

func setOtherFlag(opts *options, name, val string) error {
	var err error
	switch name {
	case "--grep":
		opts.grep = val
	case "--raw":
		opts.raw = val
	case "-C":
		opts.context, err = nonNegative(name, val)
	case "--around":
		opts.around, err = nonNegative(name, val)
		if err == nil && opts.around == 0 {
			err = errors.New("--around needs a number > 0")
		}
	case "--project":
		opts.project = val
		if strings.HasPrefix(val, "/") {
			opts.project = filepath.Clean(val) // a slash at the end is in no stored path
		}
	case "--wait":
		fields := strings.Fields(val)
		if len(fields) < 1 || len(fields) > 2 {
			return errors.New("--wait needs PROG [SUB]")
		}
		opts.waitProg = fields[0]
		if len(fields) == 2 {
			opts.waitSub = fields[1]
		}
	case "--q":
		opts.q, err = strconv.Atoi(val)
		opts.qSet = true
		if err == nil && (opts.q < 1 || opts.q > 99) {
			err = fmt.Errorf("--q needs a number from 1 to 99, got %q", val)
		}
	case "--max":
		opts.max, err = nonNegative(name, val)
		opts.maxSet = true
	case "--width":
		opts.width, err = nonNegative(name, val)
		opts.widthSet = true
	default:
		return unknownFlag(name)
	}
	return err
}

func unknownFlag(name string) error {
	if countFlags[name] {
		return fmt.Errorf("unknown flag %s: the number of events is --max N", name)
	}
	return fmt.Errorf("unknown flag %s", name)
}

// countFlags — names other tools give to an output limit; tl answers with its own flag instead of a second name for it.
var countFlags = map[string]bool{"--limit": true, "--head": true, "-n": true}

func nonNegative(name, val string) (int, error) {
	n, err := strconv.Atoi(val)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s needs a number >= 0, got %q", name, val)
	}
	return n, nil
}

// roleAliases — имена ролей, как они записаны в jsonl: агенты пишут их в --role естественно.
var roleAliases = map[string]transcript.Role{"assistant": transcript.Agent, "tool": transcript.Cmd, "tool_use": transcript.Cmd, "bash": transcript.Cmd, "result": transcript.Out}

func setRoles(opts *options, list string) error {
	opts.roles = map[transcript.Role]bool{}
	for r := range strings.SplitSeq(list, ",") {
		r = strings.TrimSpace(r)
		if role, ok := roleAliases[r]; ok {
			opts.roles[role] = true
			continue
		}
		if r == "all" {
			for _, role := range transcript.Roles {
				opts.roles[role] = true
			}
			continue
		}
		known := false
		for _, role := range transcript.Roles {
			if string(role) == r {
				opts.roles[role], known = true, true
			}
		}
		if !known {
			names := make([]string, 0, len(transcript.Roles))
			for _, role := range transcript.Roles {
				names = append(names, string(role))
			}
			return fmt.Errorf("unknown role %q (roles: %s all)", r, strings.Join(names, " "))
		}
	}
	return nil
}

// run prints what runOutput prints with secret values masked: an event quoted verbatim may hold a key a
// user pasted, and tl output goes on to other agents and models. Event text that is printed across
// lines is masked as one event; the one-line listing is masked one line at a time.
func run(opts options, e env, stdout, stderr io.Writer) int {
	var errs bytes.Buffer
	out := heldOutput{w: stdout}
	if e.dbTrace == nil && os.Getenv("TL_DB_TRACE") != "" {
		e.dbTrace = &errs
	}
	output := io.Writer(&out)
	if opts.json {
		output = stdout
	}
	code := runOutput(opts, e, output, &errs)
	err := out.err
	if err == nil {
		err = writeMasked(stdout, out.String())
	}
	if err := errors.Join(err, writeMasked(stderr, errs.String())); err != nil {
		fmt.Fprintf(stderr, "tl: write output: %v\n", err)
		return exitRead
	}
	return code
}

// heldOutput holds the output until the call ends, so that a refusal of the database leaves stdout empty. A long answer
// sets whole when nothing more can refuse it: from then on its lines go to w, masked, as they come.
type heldOutput struct {
	bytes.Buffer
	w     io.Writer
	whole bool
	err   error
}

// heldPart is how much of a whole answer is masked and written at once; a variable for the tests.
var heldPart = 4 << 20

func (o *heldOutput) Write(p []byte) (int, error) {
	if o.err != nil {
		return 0, o.err
	}
	_, _ = o.Buffer.Write(p) // it does not fail
	if !o.whole || o.Len() < heldPart {
		return len(p), nil
	}
	lines := o.Next(bytes.LastIndexByte(o.Bytes(), '\n') + 1)
	if o.err = writeMasked(o.w, string(lines)); o.err != nil {
		return 0, o.err
	}
	return len(p), nil
}

// parallelMask is the shortest output masked in pieces of whole lines on all processors: each line is masked on
// its own, so the pieces do not depend on each other.
const parallelMask = 256 << 10

// writeMasked writes text masked line by line.
func writeMasked(w io.Writer, text string) error {
	return writeMaskedWith(w, text, writeMaskedLines)
}

func writeMaskedWith(w io.Writer, text string, mask func(io.Writer, string) error) error {
	if len(text) < parallelMask {
		return mask(w, text)
	}
	var pieces []string
	size := len(text)/(4*runtime.GOMAXPROCS(0)) + 1
	for len(text) > 0 {
		end := len(text)
		if size < len(text) {
			if nl := strings.IndexByte(text[size:], '\n'); nl >= 0 {
				end = size + nl + 1
			}
		}
		pieces, text = append(pieces, text[:end]), text[end:]
	}
	masked := make([]strings.Builder, len(pieces))
	errs := make([]error, len(pieces))
	var wg sync.WaitGroup
	for i := range pieces {
		wg.Go(func() { errs[i] = mask(&masked[i], pieces[i]) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for i := range masked {
		if _, err := io.WriteString(w, masked[i].String()); err != nil {
			return fmt.Errorf("write masked text: %w", err)
		}
	}
	return nil
}

func writeMaskedLines(w io.Writer, text string) error {
	bw := bufio.NewWriterSize(w, 64<<10)
	for len(text) > 0 {
		end := strings.IndexByte(text, '\n')
		if end < 0 {
			masked, _ := hide(text)
			_, err := io.WriteString(bw, masked)
			if err != nil {
				return fmt.Errorf("write masked text: %w", err)
			}
			if err := bw.Flush(); err != nil {
				return fmt.Errorf("write masked text: %w", err)
			}
			return nil
		}
		line, newline := text[:end], "\n"
		if before, ok := strings.CutSuffix(line, "\r"); ok {
			line, newline = before, "\r\n"
		}
		masked, _ := hide(line)
		if _, err := io.WriteString(bw, masked); err != nil {
			return fmt.Errorf("write masked line: %w", err)
		}
		if _, err := io.WriteString(bw, newline); err != nil {
			return fmt.Errorf("write line ending: %w", err)
		}
		text = text[end+1:]
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("write masked text: %w", err)
	}
	return nil
}

func runOutput(opts options, e env, stdout io.Writer, stderr *bytes.Buffer) int {
	if opts.version {
		fmt.Fprintln(stdout, buildversion.String("tl"))
		return 0
	}
	if err := allWithSessionError(opts); err != nil {
		fmt.Fprintf(stderr, "tl: %v\n", err)
		return exitUsage
	}
	refs, refused := argRefs(opts.args, e, stderr)
	if refused != 0 {
		return refused
	}
	if opts.openQuestions && len(refs) > 0 {
		fmt.Fprintln(stderr, "tl: --open-questions needs a SESSION, not an event reference")
		return exitUsage
	}
	if opts.usage && opts.context > 0 {
		return refuse(opts, stderr, "--usage with -C is unsupported")
	}
	if opts.around > 0 && len(refs) > 0 {
		return refuse(opts, stderr, "REF combined with --around is unsupported: give the SESSION of the event")
	}
	if opts.all && len(refs) > 0 {
		return refuse(opts, stderr, "REF combined with --all is unsupported")
	}
	if path := missingExplicitPath(opts.args, e.home); path != "" {
		return refuse(opts, stderr, fmt.Sprintf("explicit transcript path %s does not exist on disk", path))
	}
	code, err := runOutputDB(opts, e, refs, stdout, stderr)
	if err != nil {
		// Buffered output is discarded on error; streamed JSON may already have been written.
		if out, ok := stdout.(interface{ Reset() }); ok && !opts.json {
			out.Reset()
		}
		stderr.Reset()
		return refuse(opts, stderr, "database: "+err.Error())
	}
	if len(refs) == 0 {
		if hint := rawHint(opts, e.now); hint != "" {
			fmt.Fprintln(stderr, hint)
		}
	}
	return code
}

func allWithSessionError(opts options) error {
	refs, err := splitRefs(opts.args)
	if opts.all && len(opts.args) > 0 && err == nil && len(refs) == 0 {
		return errors.New("--all and SESSION together; pick one")
	}
	return nil
}

func refuse(opts options, stderr io.Writer, reason string) int {
	form := strings.Join(opts.originalArgs, " ")
	if form == "" {
		form = "current SESSION"
	}
	// run masks this stream as a whole, keys in the form and the reason included
	fmt.Fprintf(stderr, "tl: %q refused: %s\n", form, strings.Join(strings.Fields(reason), " "))
	return exitUsage
}

// argRefs parts the arguments into REFs and checks them; a nonzero code is the exit of a call refused here.
func argRefs(args []string, e env, stderr io.Writer) ([]eventRef, int) {
	refs, err := splitRefs(args)
	if err != nil {
		fmt.Fprintf(stderr, "tl: %v\n", err)
		return nil, exitUsage
	}
	return refs, checkDBArgs(args, refs, e, stderr)
}

// checkDBArgs refuses at once, without reading files, the arguments the database cannot know: not a session id, a live
// session name, a path or a REF. It returns 0 when every argument may name a transcript.
// REF validation uses the live registry and never reads transcript contents.
func checkDBArgs(args []string, refs []eventRef, e env, stderr io.Writer) int {
	home := e.home
	if len(refs) == 0 {
		invalid, err := invalidDBSessionArg(args, home)
		if err != nil { // the only failure is reading the registry of live sessions
			fmt.Fprintf(stderr, "tl: %v\n", err)
			return exitRead
		}
		if invalid {
			fmt.Fprintln(stderr, "tl: unknown SESSION; use a session id, live session name, path, or REF (id:line, id:a-b, id:a..b, id:a,b,c)")
			return exitUsage
		}
	}
	for _, ref := range refs {
		if err := unknownDBRefID(ref, home); err != nil {
			fmt.Fprintf(stderr, "tl: %v\n", err)
			return failureCode(err)
		}
	}
	return 0
}

func invalidDBSessionArg(args []string, home string) (bool, error) {
	var live map[string]bool // read only for an argument that is neither a session id nor a path
	for _, arg := range args {
		idArg := strings.TrimPrefix(arg, idPrefix)
		if strings.HasPrefix(idArg, idPrefix) {
			return true, nil
		}
		name := transcript.RefName(arg, home)
		if strings.HasSuffix(name, ".jsonl") || strings.ContainsRune(name, filepath.Separator) || looksLikeSessionID(idArg) {
			continue
		}
		if live == nil {
			names, err := liveSessionNames(home)
			if err != nil {
				return false, fmt.Errorf("live sessions: %w", err)
			}
			live = names
		}
		if !live[name] && !live[arg] {
			return true, nil
		}
	}
	return false, nil
}

func looksLikeSessionID(id string) bool {
	if len(id) < 6 {
		return false
	}
	for i := range id {
		c := id[i]
		if c == '-' {
			if i != 8 && i != 13 && i != 18 && i != 23 {
				return false
			}
		} else if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func runOutputDB(opts options, e env, refs []eventRef, stdout, stderr io.Writer) (int, error) {
	state, err := transcriptdb.CheckHealth(e.home)
	if err != nil {
		return 0, err
	}
	e.dbState = state
	unread := unreadAsked(state, opts.args, refs, e.home)
	c, err := e.client()
	if err != nil {
		return 0, err
	}
	var code int
	if waitForm(opts) && len(refs) == 0 {
		var queued bool
		code, queued, err = runWaitDB(context.Background(), c, opts, e, stdout, stderr)
		if queued {
			return code, err // the queued call reports its own freshness
		}
	} else {
		code, err = runDB(context.Background(), c, opts, e, refs, stdout, stderr)
	}
	if err != nil {
		if unread != "" {
			err = fmt.Errorf("%w; %s", err, unread) // why the database may not have it
		}
		return 0, err
	}
	fmt.Fprint(stderr, e.dbState.Freshness("tl", time.Now()))
	if unread != "" {
		fmt.Fprintf(stderr, "tl: %s\n", unread)
	}
	return code, nil
}

// unreadAsked names the transcripts asked for that tlfeed cannot read, however long the list of the unread is.
func unreadAsked(st transcriptdb.State, args []string, refs []eventRef, home string) string {
	if len(st.Unread) == 0 {
		return ""
	}
	unread := make([]source, len(st.Unread))
	for i, f := range st.Unread {
		unread[i] = transcript.NewSource(f.Path)
	}
	if len(refs) > 0 {
		args = nil
		for _, ref := range refs {
			args = append(args, ref.id)
		}
	}
	asked := map[string]bool{}
	roots := transcript.EventRoots{Home: home, DatabaseSemantics: true, RequireLiveCandidate: true}
	for _, arg := range slices.Compact(args) {
		if src, _, err := transcript.ResolveEventRef(transcript.RefName(arg, home), roots, unread); err == nil {
			asked[src.Path] = true
		}
	}
	var out []string
	for _, f := range st.Unread {
		if asked[f.Path] {
			out = append(out, fmt.Sprintf("не читается запрошенный транскрипт %s: %s", f.Path, f.Error))
		}
	}
	return strings.Join(out, "; ")
}

func missingExplicitPath(args []string, home string) string {
	for _, arg := range args {
		id, _, ok, err := transcript.ParseEventRef(arg)
		if ok && err == nil {
			arg = id
		}
		arg = transcript.RefName(arg, home)
		if strings.HasSuffix(arg, ".jsonl") || strings.ContainsRune(arg, filepath.Separator) {
			if _, err := os.Stat(arg); errors.Is(err, os.ErrNotExist) {
				return arg
			}
		}
	}
	return ""
}

func reportWaitOutput(res result, opts options, stdout, stderr io.Writer) int {
	var excluded int
	for _, sample := range res.waitRows {
		if sample.Excluded {
			excluded++
		}
	}
	if excluded > 0 {
		fmt.Fprintf(stderr, "tl: skipped %d wait call(s): the same program ran inside and outside a loop, so its wait is ambiguous\n", excluded)
	}
	if opts.waitAll {
		return reportWaitAll(res, stdout)
	}
	return reportWait(res, opts, stdout, stderr)
}
