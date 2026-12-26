package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/aiseeq/akit/v2/sessionname"
	"github.com/aiseeq/akit/v2/taskstate"
)

type transferRecord struct {
	At     string   `json:"at"`
	Slug   string   `json:"slug"`
	Stem   string   `json:"stem"`
	Back   string   `json:"back"`
	Key    string   `json:"key"`
	URL    string   `json:"url"`
	Blocks []string `json:"blocks,omitempty"`
	By     string   `json:"by"` // who transferred; empty in records written before the field
}

type transferResult struct {
	Key  string `json:"key"`
	URL  string `json:"url"`
	Hint string `json:"-"`
}

func transferTask(root, dir string, o options, out, errout io.Writer) int {
	t, err := find(dir, o.id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			rows, readErr := readTransferLedger(dir)
			if readErr != nil {
				return transferError(errout, filepath.Join(dir, ".transferred.jsonl"), readErr.Error())
			}
			if row, ok := transferredRecord(rows, o.id); ok {
				fmt.Fprintf(out, "%s уже перенесён: %s %s\n", row.Slug, row.Key, row.URL)
				return 0
			}
		}
		return reportFindError(err, o, errout)
	}
	return transferFoundTask(root, t, o, out, errout)
}

func transferFoundTask(root string, t task, o options, out, errout io.Writer) int {
	dir := filepath.Dir(t.path)
	if taskstate.ClosedStatus(t.status) || isJournal(t) {
		return transferError(errout, t.path, "ticket status or kind does not allow transfer")
	}
	if code := refuseChangedDraft(t, o, errout); code != 0 {
		return code
	}
	if code := refuseOpenQuestions(t, errout); code != 0 {
		return code
	}
	stem := strings.TrimSuffix(filepath.Base(t.path), ".md")
	rows, err := readTransferLedger(dir)
	if err != nil {
		return transferError(errout, filepath.Join(dir, ".transferred.jsonl"), err.Error())
	}
	for i := range rows {
		if sameCreation(rows[i].Stem+".md", t.path) {
			return finishTransfer(t, &rows[i], out, errout)
		}
	}
	project := o.mainRoot
	if project == "" {
		project = o.baseRoot
	}
	if project == "" {
		project = root
	}
	commandPath, ok, err := taskCommandPath(project, ".tk-transfer")
	if err != nil {
		return transferError(errout, filepath.Join(filepath.Dir(project), ".tk-transfer"), err.Error())
	}
	if !ok {
		return transferError(errout, filepath.Join(filepath.Dir(project), ".tk-transfer"), "project parent is not a supported root")
	}
	if err := trustedSource(commandPath); err != nil {
		return transferError(errout, commandPath, err.Error())
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return transferError(errout, t.path, err.Error())
	}
	names, err := sessionname.ReadTable(filepath.Join(home, sessionname.File), home)
	if err != nil {
		return transferError(errout, t.path, err.Error())
	}
	people := taskstate.ForPeople(t.body, sessionname.For(project, home, names), sessionname.Folder(filepath.Base(project)))
	stdout, _, runErr := runBoundedCommand(commandPath, []string{filepath.Base(project), stem, o.parent, o.estimate}, []byte(people), 30*time.Second)
	if runErr != nil {
		return transferError(errout, commandPath, runErr.Error())
	}
	result, err := parseTransferResult(stdout)
	if err != nil {
		return transferError(errout, commandPath, err.Error())
	}
	row := transferRecord{At: time.Now().Format(time.RFC3339), Slug: t.slug, Stem: stem, Back: headerValue(t.body, requesterPrefix), Key: result.Key, URL: result.URL, Blocks: headerLinks(t.body, blockedPrefix), By: o.by}
	if err := appendTransferRecord(dir, row); err != nil {
		fmt.Fprintf(out, "%s %s\n", result.Key, result.URL)
		return transferError(errout, filepath.Join(dir, ".transferred.jsonl"), err.Error())
	}
	if err := os.Remove(t.path); err != nil {
		fmt.Fprintf(out, "%s %s\n", result.Key, result.URL)
		return transferError(errout, t.path, err.Error())
	}
	fmt.Fprintf(out, "%s перенесён: %s %s\n", t.slug, result.Key, result.URL)
	if result.Hint != "" {
		fmt.Fprintln(out, result.Hint)
	}
	return 0
}

// finishTransfer removes a ticket that the ledger has as transferred: the transfer was cut before the removal, and
// another call of the command would open a second item. A ticket changed since stays: the item lacks the change.
func finishTransfer(t task, row *transferRecord, out, errout io.Writer) int {
	at, err := time.Parse(time.RFC3339, row.At)
	if err != nil {
		return transferError(errout, t.path, "ledger time: "+err.Error())
	}
	info, err := os.Stat(t.path)
	if err != nil {
		return transferError(errout, t.path, err.Error())
	}
	if info.ModTime().After(at) {
		return transferError(errout, t.path, fmt.Sprintf("уже перенесён: %s %s, но файл изменён позже: внеси изменения туда и удали файл", row.Key, row.URL))
	}
	if err := os.Remove(t.path); err != nil {
		return transferError(errout, t.path, err.Error())
	}
	fmt.Fprintf(out, "%s уже перенесён: %s %s\n", row.Slug, row.Key, row.URL)
	return 0
}

func transferBlockRelations(t task, o options, key string, errout io.Writer) {
	for _, ref := range headerLinks(t.body, blockedPrefix) {
		dir, id, back, err := reverseTaskRef(t, ref)
		if err != nil {
			fmt.Fprintf(errout, "tk: warning: cannot update blocker %s after transfer: %v\n", ref, err)
			continue
		}
		msg := "заблокированный " + back + " перенесён в " + key
		if _, err = mutateTask(dir, id, func(current task) (string, error) {
			if !slices.Contains(headerLinks(current.body, blocksPrefix), back) {
				return current.body, nil
			}
			return journal(removeHeaderLink(current.body, blocksPrefix, back), "- "+timeStamp()+" note — "+o.by+": "+msg), nil
		}); err != nil {
			fmt.Fprintf(errout, "tk: warning: cannot update %s after transfer: %v\n", ref, err)
		}
	}
}

func finishTransferRelations(dir, id string, source task, o options, errout io.Writer) {
	rows, err := readTransferLedger(dir)
	if err != nil {
		fmt.Fprintf(errout, "tk: warning: cannot update blockers after transfer of %s: %v\n", id, err)
		return
	}
	row, ok := transferredRecord(rows, id)
	if !ok {
		fmt.Fprintf(errout, "tk: warning: transferred ticket %s has no ledger record\n", id)
		return
	}
	if source.path == "" {
		lines := make([]string, 0, len(row.Blocks))
		for _, ref := range row.Blocks {
			lines = append(lines, blockedPrefix+ref)
		}
		source = task{path: filepath.Join(dir, row.Stem+".md"), slug: row.Slug, body: strings.Join(lines, "\n")}
	}
	transferBlockRelations(source, o, row.Key, errout)
}

func parseTransferResult(data []byte) (transferResult, error) {
	var result transferResult
	d := json.NewDecoder(bytes.NewReader(data))
	var raw struct {
		Key  string          `json:"key"`
		URL  string          `json:"url"`
		Hint json.RawMessage `json:"hint"`
	}
	if err := d.Decode(&raw); err != nil {
		return result, fmt.Errorf("invalid transfer JSON: %w", err)
	}
	result.Key, result.URL = raw.Key, raw.URL
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return result, errors.New("transfer output has trailing data")
	}
	if strings.TrimSpace(result.Key) == "" {
		return result, errors.New("transfer output is missing key")
	}
	if hasControl(result.Key) || hasControl(result.URL) {
		return result, errors.New("transfer output contains control characters")
	}
	var hint string
	if len(raw.Hint) > 0 && json.Unmarshal(raw.Hint, &hint) == nil && strings.TrimSpace(hint) != "" && !hasControl(hint) {
		result.Hint = truncateTransferHint(hint)
	}
	return result, nil
}

func truncateTransferHint(hint string) string {
	runes := []rune(hint)
	if len(runes) > 300 {
		return string(runes[:300]) + "…"
	}
	return hint
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, unicode.IsControl)
}

func readTransferLedger(dir string) ([]transferRecord, error) {
	path := filepath.Join(dir, ".transferred.jsonl")
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read transfer ledger: %w", err)
	}
	var rows []transferRecord
	for line := range strings.SplitSeq(strings.TrimSuffix(string(content), "\n"), "\n") {
		if line == "" {
			continue
		}
		var row transferRecord
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("invalid transfer ledger %s: %w", path, err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func appendTransferRecord(dir string, row transferRecord) error {
	path := filepath.Join(dir, ".transferred.jsonl")
	rows, err := readTransferLedger(dir)
	if err != nil {
		return err
	}
	for i := range rows {
		if rows[i].Stem == row.Stem {
			return nil
		}
	}
	data, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("encode transfer record: %w", err)
	}
	data = append(data, '\n')
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, fileMode)
	if err != nil {
		return fmt.Errorf("open transfer ledger: %w", err)
	}
	n, writeErr := f.Write(data)
	if writeErr == nil && n != len(data) {
		writeErr = io.ErrShortWrite
	}
	closeErr := f.Close()
	return errors.Join(writeErr, closeErr)
}

func transferError(w io.Writer, path, reason string) int {
	fmt.Fprintf(w, "tk: transfer %s: %s\n", path, reason)
	return exitUsage
}
