// user-word — решение пользователя из транскрипта другой сессии: получатель читает оригинал вместо пересказа.
// Печатает конец ответа агента перед репликой (на что пользователь отвечал), саму реплику и следующие реплики
// пользователя в той же сессии за N минут: уточнения вроде «но один сегодняшний деплой» часто идут отдельным
// сообщением. Реплика — набранная человеком, поставленная в очередь или ответ в окне вопроса.
//
// Коды выхода: 0 — реплика нашлась, 1 — нет, 2 — ошибка вызова, чтения или записи ответа.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/internal/cliout"
)

const usage = `user-word — the user's own words from another session's transcript, around a fragment.

Usage:
  user-word TRANSCRIPT.jsonl 'FRAGMENT' [MINUTES]
  user-word --search 'FRAGMENT' [--since YYYY-MM-DD] [--project S]
  user-word --brief FILE [--until 'YYYY-MM-DD HH:MM'] [--count]

The first form prints the agent context before the user's matching line. Long
replies show their last part; up to 5 cut lines ending in "?" are listed above it.
The line itself and the user's next lines
within MINUTES (default 30). Several lines with FRAGMENT: the last one, since
the sender refers to the fresh decision; for an earlier one, a longer fragment.

A long text the user pasted into a message (<pasted_content>) may be anyone's.
A fragment found there, or running over its edge, is marked "pasted: whole or in
part in text the user pasted; its author is unknown" in every form: it does not confirm the user's words, but the
exit code is that of a found one. In a brief it is counted neither as found nor
as not found; stderr says how many. A line where the user typed the fragment goes
before one where it was pasted; --search lists both.

--search looks through all session transcripts in ~/.claude/projects: up to 5
hits in full, more — a list by time. --project keeps project folders whose path
contains S (a project path like ~/git/akit works too).

--brief finds user words cited in a brief and prints their transcript context.
Without --until, the brief file's modification time is used.
A quote with a tl reference to its transcript line, «quote» (tl SESSION:LINE),
needs no date: it is checked against that line. If the line is not the user's, a
quote the brief calls the user's words is not found; any other is not counted.
The agent's question beside the user's answer is not checked. Quotes with a tl
reference that were not checked are named on stderr by their lines in the brief;
the exit code does not depend on them.
--count prints only the number of words cited in the brief, without reading
transcripts. It counts every quote with a tl reference the check would open, so it
may be greater than the number of "== N." blocks.

FRAGMENT matches ignoring case, ё/е and line breaks or runs of spaces.
User lines: typed or queued by the human, and answers in a question dialog.
Question dialog searches match only the human's answer; the question is shown
as context. A brief marker zone may follow its date or clock: CET, CEST, UTC,
GMT, Z, UTC+H (any case, optional parentheses and trailing punctuation). After a
clock, «мск», «по Москве» and common uppercase abbreviations (MSK, EST) are refused
as an unknown zone. Anything else, Europe/Berlin too, is ignored and the quote is
searched in the default timezone. For a marker
without a clock, not found says when its day has no transcript records.
Two-digit marker years use the usual 00–68 and 69–99 year ranges.
Transcripts are read from the loader database, as by tl: a failing database reads the
files with a warning on stderr; a machine without the database (no loader state, no
server answering) reads them quietly; TL_BACKEND=files reads the files only.
Exit: 0 found (or pasted), 1 not found, 2 usage/IO error.
`

const (
	exitNone  = 1
	exitUsage = 2
)

type options struct {
	search  bool
	path    string
	frag    string
	mins    int
	since   string // YYYY-MM-DD, местная дата
	project string
	brief   bool
	until   string
	count   bool
}

var errHelp = errors.New("help")

func main() { cliout.Run("user-word", exitUsage, program) }

func program(stdout io.Writer) int {
	opts, err := parseArgs(os.Args[1:])
	if errors.Is(err, errHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "user-word: %v\n(user-word -h for usage)\n", err)
		return exitUsage
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "user-word: %v\n", err)
		return exitUsage
	}
	return run(opts, env{home: home, loc: time.Local, now: time.Now()}, stdout, os.Stderr)
}

// env — то, что user-word берёт из окружения; в тестах подменяется.
type env struct {
	home string
	loc  *time.Location
	now  time.Time // от него считается срок хранения событий в базе
}

var dateArg = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

func parseArgs(args []string) (options, error) {
	opts := options{mins: 30}
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			return opts, errHelp
		}
	}
	if len(args) > 0 && args[0] == "--brief" {
		return parseBriefArgs(args)
	}
	if len(args) > 0 && args[0] == "--search" {
		return parseSearchArgs(args)
	}
	return parseTranscriptArgs(args)
}

func parseBriefArgs(args []string) (options, error) {
	opts := options{mins: 30, brief: true}
	if len(args) < 2 {
		return opts, errors.New("--brief needs FILE and optional --until time or --count")
	}
	opts.path = args[1]
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--count":
			if opts.count {
				return opts, errors.New("--brief accepts --count only once")
			}
			opts.count = true
		case "--until":
			if opts.until != "" {
				return opts, errors.New("--brief accepts --until only once")
			}
			if i+1 >= len(args) || args[i+1] == "--count" || args[i+1] == "--until" {
				return opts, errors.New("--until needs YYYY-MM-DD HH:MM")
			}
			i++
			if _, err := time.ParseInLocation("2006-01-02 15:04", args[i], time.Local); err != nil {
				return opts, fmt.Errorf("--until needs YYYY-MM-DD HH:MM, got %q", args[i])
			}
			opts.until = args[i]
		default:
			return opts, fmt.Errorf("--brief accepts only --until 'YYYY-MM-DD HH:MM' and --count")
		}
	}
	return opts, nil
}

func parseSearchArgs(args []string) (options, error) {
	opts := options{mins: 30, search: true}
	if len(args) < 2 || args[1] == "" {
		return opts, errors.New("--search needs a fragment")
	}
	opts.frag = args[1]
	for i := 2; i < len(args); i += 2 {
		if i+1 >= len(args) {
			return opts, fmt.Errorf("%s needs a value", args[i])
		}
		value := args[i+1]
		switch args[i] {
		case "--since":
			if !dateArg.MatchString(value) {
				return opts, fmt.Errorf("--since needs a date YYYY-MM-DD, got %q", value)
			}
			opts.since = value
		case "--project":
			opts.project = value
		default:
			return opts, fmt.Errorf("unknown flag %s", args[i])
		}
	}
	return opts, nil
}

func parseTranscriptArgs(args []string) (options, error) {
	opts := options{mins: 30}
	if len(args) < 2 || len(args) > 3 || args[1] == "" {
		return opts, errors.New("need TRANSCRIPT.jsonl and FRAGMENT")
	}
	opts.path, opts.frag = args[0], args[1]
	if len(args) == 3 {
		n, err := strconv.Atoi(args[2])
		if err != nil || n < 0 {
			return opts, fmt.Errorf("MINUTES needs a number >= 0, got %q", args[2])
		}
		opts.mins = n
	}
	return opts, nil
}

func run(opts options, e env, stdout, stderr io.Writer) int {
	if rest, ok := strings.CutPrefix(opts.project, "~/"); ok { // quotes keep the shell from expanding it
		opts.project = filepath.Join(e.home, rest)
	}
	initWordDB(e, stderr)
	defer func() { activeWordDB = nil }()
	if opts.brief {
		return runBrief(opts, e, stdout, stderr)
	}
	if opts.search {
		return search(opts, e, stdout, stderr)
	}
	_, statErr := os.Stat(opts.path)
	var lines []line
	err := statErr
	if statErr == nil || errors.Is(statErr, os.ErrNotExist) { // файла уже нет - строки может дать база
		lines, err = readLines(opts.path, nil)
	}
	if statErr != nil && err != nil {
		fmt.Fprintf(stderr, "user-word: transcript %s: %v\n", opts.path, statErr)
		return exitUsage
	}
	if err != nil {
		fmt.Fprintf(stderr, "user-word: %v\n", err)
		return exitUsage
	}
	at, found, _ := lastWith(lines, opts.frag)
	if at < 0 {
		writeWarnings(stderr, lines)
		fmt.Fprintf(stderr, "user-word: no user line with %q in %s\nin other sessions: user-word --search %q\n", opts.frag, opts.path, opts.frag)
		return exitNone
	}
	if found == inPaste {
		fmt.Fprintln(stdout, pastedNote)
	}
	show(stdout, lines, at, opts.mins, e.loc)
	return 0
}
