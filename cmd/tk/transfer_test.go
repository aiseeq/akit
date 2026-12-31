package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTransferRunsUnderLockAndRecordsOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, "git", "sample")
	dir := filepath.Join(project, "docs", "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, "calls")
	input := filepath.Join(home, "input")
	t.Setenv("TRANSFER_MARKER", marker)
	t.Setenv("TRANSFER_INPUT", input)
	script := "#!/bin/sh\nprintf '%s|' \"$@\" >> \"$TRANSFER_MARKER\"\ncat > \"$TRANSFER_INPUT\"\nprintf '%s' '{\"key\":\"EXT-7\",\"url\":\"https://example.test/EXT-7\"}'\n"
	command := filepath.Join(home, "git", ".tk-transfer")
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	name := "20261104-1200-MED-DO-task.md"
	ticketPath := filepath.Join(dir, name)
	writeNames(t, home, "~/git/sample\tcustom-master\n")
	body := "# Task\n\nСтатус: открыт\nЗаказчик: back-item\n\n## Что сделать\nbody\n\n## Приёмка\ncheck\n\n## Журнал\n- 2026-01-01 10:00 note — custom-master: internal\n- 2026-01-01 10:01 note — sample-master: old internal\n"
	if err := os.WriteFile(ticketPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	o := options{cmd: "transfer", id: "task", parent: "PARENT-1", estimate: "1d 4h", baseRoot: project, mainRoot: project, by: "tester"}
	var out, errOut bytes.Buffer
	if code := runLockedCommand(project, dir, o, &out, &errOut); code != 0 {
		t.Fatalf("transfer exit %d; stdout %q stderr %q", code, out.String(), errOut.String())
	}
	if got, want := out.String(), "task перенесён: EXT-7 https://example.test/EXT-7\n"; got != want {
		t.Fatalf("transfer output = %q, want %q", got, want)
	}
	if _, err := os.Stat(ticketPath); !os.IsNotExist(err) {
		t.Fatalf("ticket remains after transfer: %v", err)
	}
	gotInput, err := os.ReadFile(input)
	wantInput := "# Task\n## Что сделать\nbody\n\n## Приёмка\ncheck\n\n## Журнал\n"
	if err != nil || string(gotInput) != wantInput {
		t.Fatalf("command stdin = %q, %v", gotInput, err)
	}
	gotCalls, err := os.ReadFile(marker)
	if err != nil || string(gotCalls) != "sample|20261104-1200-MED-DO-task|PARENT-1|1d 4h|" {
		t.Fatalf("command args = %q, %v", gotCalls, err)
	}
	ledger, err := os.ReadFile(filepath.Join(dir, ".transferred.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var row transferRecord
	if err := json.Unmarshal(bytes.TrimSpace(ledger), &row); err != nil || row.Slug != "task" || row.Stem != strings.TrimSuffix(name, ".md") || row.Back != "back-item" || row.Key != "EXT-7" {
		t.Fatalf("ledger row = %#v; %v; %s", row, err, ledger)
	}
	out.Reset()
	errOut.Reset()
	if code := runLockedCommand(project, dir, o, &out, &errOut); code != 0 || !strings.Contains(out.String(), "уже перенесён: EXT-7") {
		t.Fatalf("repeat transfer = %d %q %q", code, out.String(), errOut.String())
	}
	o.id = strings.TrimSuffix(name, ".md")
	out.Reset()
	errOut.Reset()
	if code := runLockedCommand(project, dir, o, &out, &errOut); code != 0 || !strings.Contains(out.String(), "уже перенесён: EXT-7") {
		t.Fatalf("repeat transfer by file stem = %d %q %q", code, out.String(), errOut.String())
	}
	o.id = name
	out.Reset()
	errOut.Reset()
	if code := runLockedCommand(project, dir, o, &out, &errOut); code != 0 || !strings.Contains(out.String(), "уже перенесён: EXT-7") {
		t.Fatalf("repeat transfer by file name = %d %q %q", code, out.String(), errOut.String())
	}
	gotCalls, _ = os.ReadFile(marker)
	if strings.Count(string(gotCalls), "sample|") != 1 {
		t.Fatalf("transfer command called repeatedly: %q", gotCalls)
	}
}

// A transfer cut between the record and the removal of the ticket is finished by its repeat, not made anew.
func TestTransferIsNotRepeatedForARecordedTicket(t *testing.T) {
	const stem = "20261104-1200-MED-DO-task"
	for _, tc := range []struct {
		name    string
		file    string        // of the ticket now
		changed time.Duration // from the transfer
		removed bool
	}{
		{"as transferred", stem, -time.Hour, true},
		{"changed since", stem, time.Hour, false},
		{"renamed", "20261104-1200-HIGH-task", -time.Hour, true},
		{"priority set since", "20261104-1200-HIGH-task", time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			project := filepath.Join(home, "git", "sample")
			dir := filepath.Join(project, "docs", "tasks")
			docsFolderDirs(t, dir)
			calls := filepath.Join(home, "calls")
			t.Setenv("TRANSFER_MARKER", calls)
			script := "#!/bin/sh\necho call >> \"$TRANSFER_MARKER\"\nprintf '%s' '{\"key\":\"EXT-8\",\"url\":\"https://example.test/EXT-8\"}'\n"
			if err := os.WriteFile(filepath.Join(home, "git", ".tk-transfer"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			at := time.Date(2026, 11, 5, 10, 0, 0, 0, time.Local)
			if err := appendTransferRecord(dir, transferRecord{At: at.Format(time.RFC3339), Slug: "task", Stem: stem, Key: "EXT-7", URL: "https://example.test/EXT-7"}); err != nil {
				t.Fatal(err)
			}
			path := writeRunMainTask(t, dir, tc.file+".md", "# Task\n\nСтатус: открыт\n\n## Что сделать\nbody\n\n## Приёмка\ncheck\n\n## Журнал\n- 2026-11-05 09:00 note — tester: text\n")
			if err := os.Chtimes(path, at, at.Add(tc.changed)); err != nil {
				t.Fatal(err)
			}
			o := options{cmd: "transfer", id: "task", estimate: "1h", baseRoot: project, mainRoot: project, by: "tester"}
			var out, errOut bytes.Buffer
			code := runLockedCommand(project, dir, o, &out, &errOut)
			if _, err := os.Stat(calls); !os.IsNotExist(err) {
				t.Errorf("the ticket was transferred twice: %v", err)
			}
			_, err := os.Stat(path)
			if tc.removed && (code != 0 || errOut.Len() > 0 || !os.IsNotExist(err) || !strings.Contains(out.String(), "уже перенесён: EXT-7")) {
				t.Errorf("code %d, ticket %v, out %q err %q", code, err, out.String(), errOut.String())
			}
			if !tc.removed && (code == 0 || err != nil || !strings.Contains(errOut.String(), "EXT-7")) {
				t.Errorf("code %d, ticket %v, out %q err %q", code, err, out.String(), errOut.String())
			}
		})
	}
}

func TestTransferNeedsAnEstimate(t *testing.T) {
	t.Parallel()
	for estimate, ok := range map[string]bool{
		"2h": true, "1d 4h": true, "1w 2d 3h 30m": true,
		"": false, "2": false, "h": false, "0h": false, "2h ": false, "1d4h": false, "2 hours": false, "-2h": false,
	} {
		args := []string{"transfer", "task", "--by", "tester", "--estimate", estimate}
		if estimate == "" {
			args = args[:4]
		}
		o, err := parseArgs(args)
		if (err == nil) != ok || ok && o.estimate != estimate {
			t.Errorf("--estimate %q: %q, %v", estimate, o.estimate, err)
		}
		if err != nil && !strings.Contains(err.Error(), "--estimate") {
			t.Errorf("--estimate %q: the refusal does not name the flag: %v", estimate, err)
		}
	}
	for _, args := range [][]string{
		{"note", "task", "text", "--by", "tester", "--estimate", ""},
		{"ls", "--estimate", ""},
		{"transfer", "task", "--by", "tester", "--estimate", "2h", "--estimate", "3h"},
		{"transfer", "task", "--by", "tester", "--estimate"},
	} {
		if _, err := parseArgs(args); err == nil || !strings.Contains(err.Error(), "--estimate") {
			t.Errorf("%q: %v", args, err)
		}
	}
	if _, err := parseArgs([]string{"note", "task", "text", "--by", "tester", "--estimate", "2h"}); err == nil || !strings.Contains(err.Error(), "only for transfer") {
		t.Errorf("note took --estimate: %v", err)
	}
}

func TestTransferHintHandling(t *testing.T) {
	longHint := strings.Repeat("界", 305)
	tests := []struct {
		name string
		hint any
		want string
	}{
		{name: "valid", hint: "Assigned to team", want: "Assigned to team"},
		{name: "newline", hint: "first\nsecond"},
		{name: "escape", hint: "first\x1bsecond"},
		{name: "other control", hint: "first\x01second"},
		{name: "number", hint: 7},
		{name: "object", hint: map[string]string{"text": "synthetic"}},
		{name: "null", hint: nil},
		{name: "blank", hint: " \t "},
		{name: "spaces", hint: "   "},
		{name: "at limit", hint: strings.Repeat("界", 300), want: strings.Repeat("界", 300)},
		{name: "long", hint: longHint, want: strings.Repeat("界", 300) + "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			project := filepath.Join(home, "git", "sample")
			dir := filepath.Join(project, "docs", "tasks")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			response, err := json.Marshal(map[string]any{
				"key": "EXT-8", "url": "https://example.test/EXT-8", "hint": tt.hint,
			})
			if err != nil {
				t.Fatal(err)
			}
			command := filepath.Join(home, "git", ".tk-transfer")
			script := "#!/bin/sh\nprintf '%s' '" + string(response) + "'\n"
			if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			name := "20261104-1200-MED-DO-task.md"
			ticketPath := filepath.Join(dir, name)
			body := "# Task\n\nСтатус: открыт\n\n## Что сделать\nbody\n\n## Приёмка\ncheck\n\n## Журнал\n"
			if err := os.WriteFile(ticketPath, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			o := options{cmd: "transfer", id: "task", baseRoot: project, mainRoot: project, by: "tester"}
			var out, errOut bytes.Buffer
			if code := runLockedCommand(project, dir, o, &out, &errOut); code != 0 {
				t.Fatalf("transfer exit %d; stdout %q stderr %q", code, out.String(), errOut.String())
			}
			want := "task перенесён: EXT-8 https://example.test/EXT-8\n"
			if tt.want != "" {
				want += tt.want + "\n"
			}
			if got := out.String(); got != want {
				t.Fatalf("transfer output = %q, want %q", got, want)
			}
			if _, err := os.Stat(ticketPath); !os.IsNotExist(err) {
				t.Fatalf("ticket remains after transfer: %v", err)
			}
			ledger, err := os.ReadFile(filepath.Join(dir, ".transferred.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var row transferRecord
			if err := json.Unmarshal(bytes.TrimSpace(ledger), &row); err != nil || row.Key != "EXT-8" {
				t.Fatalf("ledger row = %#v; %v; %s", row, err, ledger)
			}
		})
	}
}

func TestParseTransferResult(t *testing.T) {
	t.Parallel()
	if got, err := parseTransferResult([]byte("{\"key\":\"K-1\",\"url\":\"https://example.test\"}")); err != nil || got.Key != "K-1" || got.Hint != "" {
		t.Fatalf("parsed result = %#v, %v", got, err)
	}
	for _, input := range []string{"null", "{}", "{\"key\":\"K\\n1\"}", "{\"key\":\"K\",\"url\":\"a\\nb\"}", "{\"key\":\"K\"} trailing"} {
		if _, err := parseTransferResult([]byte(input)); err == nil {
			t.Errorf("accepted transfer output %q", input)
		}
	}
}

func TestTransferRecordsAuthor(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, "git", "sample")
	dir := filepath.Join(project, "docs", "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s' '{\"key\":\"EXT-9\",\"url\":\"https://example.test/EXT-9\"}'\n"
	if err := os.WriteFile(filepath.Join(home, "git", ".tk-transfer"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ledgerPath := filepath.Join(dir, ".transferred.jsonl")
	old := `{"at":"2026-01-02T03:04:05Z","slug":"old","stem":"20260102-0304-LOW-old","back":"","key":"EXT-1","url":"https://example.test/EXT-1"}` + "\n"
	if err := os.WriteFile(ledgerPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	body := "# Task\n\nСтатус: в работе\nИсполнитель: worker-a\n\n## Что сделать\nbody\n\n## Приёмка\ncheck\n\n## Журнал\n"
	if err := os.WriteFile(filepath.Join(dir, "20261104-1200-MED-DO-task.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	o := options{cmd: "transfer", id: "task", baseRoot: project, mainRoot: project, by: "session-x"}
	var out, errOut bytes.Buffer
	if code := runLockedCommand(project, dir, o, &out, &errOut); code != 0 {
		t.Fatalf("transfer exit %d; stdout %q stderr %q", code, out.String(), errOut.String())
	}
	ledger, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(ledger), "\n"), "\n")
	if len(lines) != 2 || lines[0]+"\n" != old {
		t.Fatalf("ledger = %q", ledger)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &raw); err != nil || raw["by"] != "session-x" {
		t.Fatalf("new ledger line = %s; %v", lines[1], err)
	}
	rows, err := readTransferLedger(dir)
	if err != nil || len(rows) != 2 {
		t.Fatalf("ledger rows = %#v, %v", rows, err)
	}
	if rows[0].Key != "EXT-1" || rows[0].By != "" {
		t.Fatalf("old row = %#v, want EXT-1 with empty by", rows[0])
	}
	if rows[1].Key != "EXT-9" || rows[1].By != "session-x" {
		t.Fatalf("new row = %#v, want EXT-9 by session-x", rows[1])
	}
	repeat := rows[1]
	repeat.By = "session-y"
	if err := appendTransferRecord(dir, repeat); err != nil {
		t.Fatal(err)
	}
	if again, err := os.ReadFile(ledgerPath); err != nil || !bytes.Equal(again, ledger) {
		t.Fatalf("a second record of the same stem changed the ledger: %q, %v", again, err)
	}
}

func TestTransferNamesTheBrokenLineOfTheLedger(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, "git", "sample")
	dir := filepath.Join(project, "docs", "tasks")
	ledger := filepath.Join(dir, ".transferred.jsonl")
	ticket := filepath.Join(dir, "20261104-1200-MED-DO-task.md")
	writeTestFile(t, filepath.Join(home, "git", ".tk-transfer"), "#!/bin/sh\nprintf '%s' '{\"key\":\"EXT-9\",\"url\":\"https://example.test/EXT-9\"}'\n")
	if err := os.Chmod(filepath.Join(home, "git", ".tk-transfer"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := "# Task\n\nСтатус: в работе\nИсполнитель: worker-a\n\n## Что сделать\nbody\n\n## Приёмка\ncheck\n\n## Журнал\n"
	writeTestFile(t, ticket, body)
	old := `{"slug":"old","stem":"20260102-0304-LOW-old","key":"EXT-1"}` + "\n\n{broken\n" + `{"slug":"next","stem":"20260102-0305-LOW-next","key":"EXT-2"}` + "\n"
	writeTestFile(t, ledger, old)
	transfer := func() string {
		t.Helper()
		var out, errOut bytes.Buffer
		o := options{cmd: "transfer", id: "task", baseRoot: project, mainRoot: project, by: "session-x"}
		if code := runLockedCommand(project, dir, o, &out, &errOut); code == 0 {
			t.Fatalf("transfer went on; stdout %q stderr %q", out.String(), errOut.String())
		}
		if got := readTestFile(t, ticket); got != body {
			t.Fatalf("the ticket has changed: %q", got)
		}
		return errOut.String()
	}
	if got := transfer(); !strings.Contains(got, ledger+" at line 3: invalid character 'b'") {
		t.Errorf("stderr = %q; want the ledger, line 3 and the error of JSON", got)
	}
	if got := readTestFile(t, ledger); got != old {
		t.Errorf("the ledger has changed: %q", got)
	}
	if err := os.Remove(ledger); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(ledger, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := transfer(); strings.Count(got, "read transfer ledger") != 1 || !strings.Contains(got, ledger) {
		t.Errorf("stderr = %q; want one refusal to read that names the ledger", got)
	}
}
