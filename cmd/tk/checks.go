package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Verdicts of the journal of checks that the check command itself does not give.
const (
	verdictUnchecked = "unchecked"
	verdictDespite   = "despite"
)

func parseSinceOption(args []string, i *int, o *options) error {
	if o.since != 0 || *i+1 == len(args) {
		return errors.New("--since needs one value")
	}
	*i++
	since, err := duration(args[*i])
	if err == nil && since == 0 {
		err = errors.New("--since must be positive")
	}
	o.since = since
	return err
}

const defaultChecksSince = 7 * 24 * time.Hour

// questionRecipients are the keys of the question counts, all of them printed even with no question.
var questionRecipients = []string{"master", "admin", "user", "mgmt"}

// checkRow is a line of $XDG_STATE_HOME/tk/checks.jsonl. The file is shared: the command that checks tasks of an outside
// tracker writes its lines there too, with the stage "jira".
type checkRow struct {
	At        string          `json:"at"`
	Project   string          `json:"project"`
	Slug      string          `json:"slug"`
	Stage     string          `json:"stage"`
	Verdict   string          `json:"verdict"`
	To        []string        `json:"to,omitempty"`
	Questions []checkQuestion `json:"questions,omitempty"`
	Fixes     []checkFix      `json:"fixes,omitempty"`
	Seconds   float64         `json:"seconds,omitempty"`
	Model     string          `json:"model,omitempty"`
	Reason    string          `json:"reason,omitempty"`
	Despite   string          `json:"despite,omitempty"`
}

type checkQuestion struct {
	To   string `json:"to"`
	Text string `json:"text"`
}

// checkFix is a remark to fix; whether it returned the draft tells the verdict of the row. The ticket is written after the fix and does not hold it, so without the
// journal nobody can tell later whether the remark was right.
type checkFix struct {
	Reason string `json:"reason,omitempty"`
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
}

// stageOf: a transfer is checked by the rules of a start and is counted with the starts.
func stageOf(cmd string) string {
	if cmd == "new" {
		return "new"
	}
	return "start"
}

func answerRow(d draft, cmd string, answer draftAnswer) checkRow {
	row := checkRow{Project: d.project, Slug: d.slug, Stage: stageOf(cmd), Verdict: answer.Verdict,
		Seconds: math.Round(answer.seconds*10) / 10, Model: answer.Model, Reason: answer.failure}
	if answer.failure != "" {
		row.Verdict = verdictUnchecked
	}
	for i := range answer.Remarks {
		remark := &answer.Remarks[i]
		if !remark.question() {
			row.Fixes = append(row.Fixes, checkFix{Reason: remark.Reason, Text: oneLine(remark.Text), Source: oneLine(remark.Source)})
			continue
		}
		to := remark.To
		if !slices.Contains(questionRecipients, to) {
			to = "master"
		}
		row.Questions = append(row.Questions, checkQuestion{To: to, Text: oneLine(remark.Text)})
		if !slices.Contains(row.To, to) {
			row.To = append(row.To, to)
		}
	}
	return row
}

func checksPath() (string, error) {
	dir, err := stateDir("")
	return filepath.Join(dir, "checks.jsonl"), err
}

// logCheck adds a line to the journal of checks. The journal is for counting: its failure does not stop the ticket.
func logCheck(row checkRow, errout io.Writer) {
	row.At = time.Now().Format(time.RFC3339)
	data, err := json.Marshal(row)
	if err == nil {
		var path string
		if path, err = checksPath(); err == nil {
			err = appendLine(path, data)
		}
	}
	if err != nil {
		fmt.Fprintf(errout, "tk: проверка не записана в журнал проверок: %v\n", err)
	}
}

// appendLine writes a whole line in one call, so lines of several processes do not mix.
func appendLine(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, fileMode)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	n, err := f.Write(append(line, '\n'))
	if err == nil && n != len(line)+1 {
		err = io.ErrShortWrite
	}
	return errors.Join(err, f.Close())
}

// logUncheckedWork counts work that reaches its end without a single check: it never went through tk start.
func logUncheckedWork(t task, o options, errout io.Writer) {
	dir := filepath.Dir(t.path)
	judge := draftJudgeFor(dir, errout)
	if judge == nil || t.created.Before(judge.since) || isJournal(t) || len(draftMarks(t.body)) > 0 {
		return
	}
	if o.cmd == "done" && hasRecord(t.body, reviewRecordRE) {
		return // counted when it went to review
	}
	main := o.mainRoot
	if main == "" {
		main = taskProject(t.path)
	}
	logCheck(checkRow{Project: draftProject(realFolder(dir), main), Slug: t.slug, Stage: stageOf("start"), Verdict: verdictUnchecked, Reason: "без start"}, errout)
}

type uncheckedTicket struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Reason  string `json:"reason"`
}

type checksReport struct {
	Checks           int               `json:"checks"` // the ones that got an answer
	Publish          int               `json:"publish"`
	Fix              int               `json:"fix"`
	Question         int               `json:"question"`
	FixQuestion      int               `json:"fix_question"`
	Questions        map[string]int    `json:"questions"`
	Despite          int               `json:"despite"`
	Unchecked        int               `json:"unchecked"`
	UncheckedReasons map[string]int    `json:"unchecked_reasons"`
	UncheckedTickets []uncheckedTicket `json:"unchecked_tickets"`
	MedianSeconds    float64           `json:"median_seconds"`
	P90Seconds       float64           `json:"p90_seconds"`
	seconds          []float64
}

func (r *checksReport) add(row checkRow) {
	switch row.Verdict {
	case verdictDespite:
		r.Despite++
		return
	case verdictUnchecked:
		r.Unchecked++
		r.UncheckedReasons[row.Reason]++
		r.UncheckedTickets = append(r.UncheckedTickets, uncheckedTicket{Project: row.Project, Slug: row.Slug, Reason: row.Reason})
		return
	case verdictPublish:
		r.Publish++
	case verdictFix:
		r.Fix++
	case verdictQuestion:
		r.Question++
	case verdictFixQuestion:
		r.FixQuestion++
	default:
		return
	}
	r.Checks++
	r.seconds = append(r.seconds, row.Seconds)
	for _, question := range row.Questions {
		r.Questions[question.To]++
	}
}

// percentile takes the smallest value that share of the sorted values does not exceed.
func percentile(sorted []float64, share float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[max(int(math.Ceil(share*float64(len(sorted)))), 1)-1]
}

func readChecks(since time.Time) (report checksReport, broken int, err error) {
	report = checksReport{Questions: map[string]int{}, UncheckedReasons: map[string]int{}, UncheckedTickets: []uncheckedTicket{}}
	for _, to := range questionRecipients {
		report.Questions[to] = 0
	}
	path, err := checksPath()
	if err != nil {
		return report, 0, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return report, 0, nil
	}
	if err != nil {
		return report, 0, fmt.Errorf("read the journal of checks: %w", err)
	}
	defer f.Close()
	for r := bufio.NewReader(f); ; {
		line, readErr := r.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var row checkRow
			at, err := time.Time{}, json.Unmarshal(line, &row)
			if err == nil {
				at, err = time.Parse(time.RFC3339, row.At)
			}
			if err != nil {
				broken++
			} else if !at.Before(since) {
				report.add(row)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return report, broken, fmt.Errorf("read the journal of checks: %w", readErr)
		}
	}
	slices.Sort(report.seconds)
	report.MedianSeconds, report.P90Seconds = percentile(report.seconds, 0.5), percentile(report.seconds, 0.9)
	return report, broken, nil
}

func printChecks(o options, out, errout io.Writer) int {
	period := o.since
	if period == 0 {
		period = defaultChecksSince
	}
	since := time.Now().Add(-period)
	report, broken, err := readChecks(since)
	if err != nil {
		return fail(errout, err)
	}
	if broken > 0 {
		fmt.Fprintf(errout, "tk: строк журнала проверок не прочитано: %d\n", broken)
	}
	if o.json {
		if err := json.NewEncoder(out).Encode(report); err != nil {
			return fail(errout, err)
		}
		return 0
	}
	fmt.Fprintf(out, "с %s проверок: %d; публиковать %d, исправить %d, вопрос %d, исправить и вопрос %d\n",
		since.Format("2006-01-02 15:04"), report.Checks, report.Publish, report.Fix, report.Question, report.FixQuestion)
	fmt.Fprintf(out, "вопросы: мастеру %d, админу %d, пользователю %d, руководству %d\n",
		report.Questions["master"], report.Questions["admin"], report.Questions["user"], report.Questions["mgmt"])
	fmt.Fprintf(out, "время ответа: медиана %.0f с, p90 %.0f с\n", report.MedianSeconds, report.P90Seconds)
	fmt.Fprintf(out, "решено вопреки: %d\n", report.Despite)
	fmt.Fprintf(out, "вышло без проверки: %d\n", report.Unchecked)
	reasons := slices.SortedFunc(maps.Keys(report.UncheckedReasons), func(a, b string) int {
		if n := report.UncheckedReasons[b] - report.UncheckedReasons[a]; n != 0 {
			return n
		}
		return strings.Compare(a, b)
	})
	for _, reason := range reasons {
		fmt.Fprintf(out, "  %d — %s\n", report.UncheckedReasons[reason], reason)
		for _, ticket := range report.UncheckedTickets {
			if ticket.Reason == reason {
				fmt.Fprintf(out, "    %s/%s\n", ticket.Project, ticket.Slug)
			}
		}
	}
	return 0
}
