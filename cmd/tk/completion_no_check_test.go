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

const expectedNoVerification = "без проверки"

func TestDoneWithoutCheckKeepsCheckerWithSuccessfulGate(t *testing.T) {
	oldSession := session
	session = func() string { return "gate-session" }
	t.Cleanup(func() { session = oldSession })

	entry := transitionJournal(options{cmd: "done", by: "reviewer"}, "готово", doneChecks{gate: "graft gate: ok, 0s"})
	body := "# Gate\n\nСтатус: готово\nИсполнитель: worker\n\n## Приёмка\n- inspect\n\n## Журнал\n" + entry + "\n"
	assertMissingCompletionCheck(t, body, "reviewer", "gate-session")
}

func TestDoneWithoutCheckWithGlintDebtKeepsChecker(t *testing.T) {
	oldSession := session
	session = func() string { return "glint-session" }
	t.Cleanup(func() { session = oldSession })

	entry := transitionJournal(options{cmd: "done", by: "reviewer", glintDebt: "debt"}, "готово", doneChecks{glintFindings: 2})
	body := "# Glint\n\nСтатус: готово\nИсполнитель: worker\n\n## Приёмка\n- inspect\n\n## Журнал\n" + entry + "\n"
	assertMissingCompletionCheck(t, body, "reviewer", "glint-session")
}

func TestDoneWithoutCheckAfterReopenReplacesOldCompletion(t *testing.T) {
	_, dir := testRunMainRoot(t)
	path := writeRunMainTask(t, dir, "20261215-1100-MED-reopen-empty-check.md", "# Reopen\n\nСтатус: готово\nИсполнитель: worker\n\n## Приёмка\n- inspect\n\n## Журнал\n- 2026-12-14 10:00 готово — old: first check\n")
	now := time.Date(2026, 12, 15, 11, 0, 0, 0, time.Local)
	for _, args := range [][]string{
		{"start", "reopen-empty-check", "--reopen", "--by", "worker"},
		{"done", "reopen-empty-check", "--by", "reviewer", "--no-gate", "analysis"},
	} {
		var out, errout bytes.Buffer
		if code := runMain(args, now, &out, &errout); code != 0 {
			t.Fatalf("tk %v: code=%d stdout=%q stderr=%q", args, code, out.String(), errout.String())
		}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	assertMissingCompletionCheck(t, string(body), "reviewer", "")
	if actors := journalActors(string(body)); actors["old"] == "" || actors["worker"] == "" || actors["reviewer"] == "" {
		t.Fatalf("actors after reopen = %#v", actors)
	}
}

func TestDoneWithoutCheckAndNoGateKeepsActorsAndLintWarning(t *testing.T) {
	root, dir := testRunMainRoot(t)
	if err := os.WriteFile(filepath.Join(root, ".graft.yaml"), []byte("schema: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRunMainTask(t, dir, "20261215-1200-MED-no-gate-empty-check.md", "# No gate\n\nСтатус: на проверке\nИсполнитель: worker\n\n## Приёмка\n- analyze\n\n## Журнал\n")
	var out, errout bytes.Buffer
	if code := runMain([]string{"done", "no-gate-empty-check", "--by", "reviewer", "--no-gate", "analysis only"}, time.Now(), &out, &errout); code != 0 {
		t.Fatalf("done: code=%d stderr=%q", code, errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := runMain([]string{"show", "no-gate-empty-check", "--json"}, time.Now(), &out, &errout); code != 0 {
		t.Fatalf("show: code=%d stderr=%q", code, errout.String())
	}
	var shown taskJSON
	if err := json.Unmarshal(out.Bytes(), &shown); err != nil {
		t.Fatal(err)
	}
	if shown.Checker != "reviewer" || !strings.HasPrefix(shown.Check, expectedNoVerification) || shown.Actors["reviewer"] == "" {
		t.Fatalf("show fields = %#v", shown)
	}
	out.Reset()
	errout.Reset()
	if code := runMain([]string{"ls", "--json", "--all"}, time.Now(), &out, &errout); code != 0 {
		t.Fatalf("ls: code=%d stderr=%q", code, errout.String())
	}
	var rows []taskJSON
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	var listed *taskJSON
	for i := range rows {
		if rows[i].Slug == "no-gate-empty-check" {
			listed = &rows[i]
		}
	}
	if listed == nil || listed.Checker != "reviewer" || !strings.HasPrefix(listed.Check, expectedNoVerification) || listed.Actors["reviewer"] == "" {
		t.Fatalf("ls row = %#v", listed)
	}
	out.Reset()
	errout.Reset()
	if code := runMain([]string{"lint"}, time.Now(), &out, &errout); code != 1 || !strings.Contains(out.String(), "without journal verification") {
		t.Fatalf("lint: code=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
}

func TestDoneWithCheckAndNoGateRetainsGateTextInJSON(t *testing.T) {
	root, dir := testRunMainRoot(t)
	if err := os.WriteFile(filepath.Join(root, ".graft.yaml"), []byte("schema: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRunMainTask(t, dir, "20261215-1300-MED-no-gate-verified.md", "# Verified\n\nСтатус: на проверке\nИсполнитель: worker\n\n## Приёмка\n- analyze\n\n## Журнал\n")
	var out, errout bytes.Buffer
	if code := runMain([]string{"done", "no-gate-verified", "--by", "reviewer", "--check", "verified", "--no-gate", "analysis"}, time.Now(), &out, &errout); code != 0 {
		t.Fatalf("done: code=%d stderr=%q", code, errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := runMain([]string{"show", "no-gate-verified", "--json"}, time.Now(), &out, &errout); code != 0 {
		t.Fatalf("show: code=%d stderr=%q", code, errout.String())
	}
	var shown taskJSON
	if err := json.Unmarshal(out.Bytes(), &shown); err != nil {
		t.Fatal(err)
	}
	if shown.Check != "verified; гейт пропущен: analysis" {
		t.Fatalf("show check = %q", shown.Check)
	}
}

func assertMissingCompletionCheck(t *testing.T, body, wantChecker, wantSession string) {
	t.Helper()
	checker, check, checkerSession := completion(body)
	if checker != wantChecker || checkerSession != wantSession || !strings.HasPrefix(check, expectedNoVerification) {
		t.Fatalf("completion = %q %q %q", checker, check, checkerSession)
	}
	actors := journalActors(body)
	if actors[wantChecker] == "" {
		t.Fatalf("checker missing from actors: %#v", actors)
	}
	if wantSession != "" && actors[wantSession] == "" {
		t.Fatalf("session missing from actors: %#v", actors)
	}
	path := filepath.Join(t.TempDir(), "20261215-1000-MED-completion.md")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	issues, err := lintTicket(path, "completion.md")
	if err != nil || len(issues) != 1 || !strings.Contains(issues[0], "without journal verification") {
		t.Fatalf("lint = %v, %v", issues, err)
	}
}

func TestUserCheckStartingWithNoCheckWordsIsAVerification(t *testing.T) {
	t.Parallel()
	for check, want := range map[string]bool{
		noVerification:                                 true,
		noVerification + "; graft gate: ok 2m":         true,
		noVerification + "; гейт пропущен: docs only":  true,
		noVerification + "; glint: 2 findings, debt d": true,
		noVerification + "; с проверкой — оба режима проверены вручную": false,
		"verified": false,
	} {
		if got := missingVerification(check); got != want {
			t.Errorf("missingVerification(%q) = %v, want %v", check, got, want)
		}
	}
}
