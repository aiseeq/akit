package modelgrant

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/ticketref"
)

const (
	session   = "0a1b2c3d-0000-4000-8000-000000000001"
	grantLine = "Модель: nova vendor/nova-5 — tl " + session + ":7, 2030-01-02 10:30, tester"
)

// ticket writes a ticket of project, a path under HOME, with extra header lines.
func ticket(t *testing.T, home, project, folder, slug, status string, header ...string) {
	t.Helper()
	dir := filepath.Join(home, project, folder)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "# " + slug + "\n\nСтатус: " + status + "\n" + strings.Join(header, "\n") + "\n\n## Приёмка\n- check\n\n## Журнал\n- 2030-01-02 09:00 открыт — tester\n"
	if err := os.WriteFile(filepath.Join(dir, "20300102-0900-MED-"+slug+".md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tempHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CEILING_DIRECTORIES", home)
	return home
}

func wantReason(t *testing.T, name string, err error, want Reason) *Refusal {
	t.Helper()
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Errorf("%s: %v is no *Refusal, want reason %s", name, err, want)
		return &Refusal{Err: fmt.Errorf("no refusal: %w", err)}
	}
	if refusal.Reason != want {
		t.Errorf("%s: reason %s (%v), want %s", name, refusal.Reason, err, want)
	}
	return refusal
}

func TestFindGivesTheGrantOfTheNamedTicketFromAnyFolder(t *testing.T) {
	home := tempHome(t)
	ticket(t, home, ".", "docs/tasks", "root-task", "в работе", grantLine)
	ticket(t, home, "work/one", "docs/tasks", "repo-task", "открыт", "Причина: why", "Модель: astra — tl "+session+":9, 2030-01-02 10:31, tester", grantLine)
	if err := os.MkdirAll(filepath.Join(home, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, cwd := range []string{t.TempDir(), home, filepath.Join(home, "work", "one")} {
		t.Chdir(cwd)
		for _, ref := range []string{"home/root-task", "one/repo-task", "work/one/repo-task", "work/one/20300102-0900-MED-repo-task"} {
			got, err := Find("Do the work.\nТикет: "+ref+"\r\nThe end.", "nova")
			want := Grant{Model: "nova", ID: "vendor/nova-5", Word: session + ":7", At: "2030-01-02 10:30", By: "tester", Ticket: ref}
			if err != nil || got != want {
				t.Errorf("%s from %s: %+v, %v; want %+v", ref, cwd, got, err, want)
			}
		}
	}
	got, err := Find("Тикет: one/repo-task", "astra")
	if err != nil || got.Model != "astra" || got.ID != "" || got.Word != session+":9" {
		t.Errorf("a grant without an id: %+v, %v", got, err)
	}
	for _, model := range []string{"vendor/nova-5", "nova-5"} {
		if got, err = Find("Тикет: one/repo-task", model); err != nil || got.Model != "nova" {
			t.Errorf("the granted id %s: %+v, %v", model, got, err)
		}
	}
}

func TestFindRefusalsDiffer(t *testing.T) {
	home := tempHome(t)
	ticket(t, home, "git/one", "docs/tasks", "open-task", "открыт", grantLine)
	ticket(t, home, "git/one", "docs/tasks", "plain-task", "открыт")
	ticket(t, home, "git/one", "docs/tasks", "bare-task", "открыт", "Модель: nova — tl "+session+":7, 2030-01-02 10:30, tester")
	ticket(t, home, "git/one", "docs/tasks", "done-task", "готово", grantLine)
	ticket(t, home, "git/one", "docs/tasks", "rejected-task", "отклонён", grantLine)
	ticket(t, home, "git/one", "docs/tasks-archive", "old-task", "готово", grantLine)
	ticket(t, home, "git/one", "docs/tasks-archive", "kept-task", "открыт", grantLine)
	ticket(t, home, "git/broken", "docs/tasks", "odd-task", "no such status", grantLine)
	ticket(t, home, "git/twice", "docs/tasks", "same-task", "открыт", grantLine)
	ticket(t, home, "work/twice", "docs/tasks", "same-task", "открыт", grantLine)
	line := "Тикет: git/one/open-task"
	for _, tc := range []struct {
		name, text, model string
		want              Reason
	}{
		{"no line", "Do the work.", "nova", NoTicketLine},
		{"empty text", "", "nova", NoTicketLine},
		{"slug in a path", "Read ~/git/one/docs/tasks/20300102-0900-MED-open-task.md first", "nova", NoTicketLine},
		{"slug in the middle of a line", "See Тикет: git/one/open-task", "nova", NoTicketLine},
		{"quoted line", "> " + line, "nova", NoTicketLine},
		{"line in a code block", "The old brief:\n```text\n" + line + "\n```\nDo it again.", "nova", NoTicketLine},
		{"line in a longer fence", "~~~~\n~~~\n" + line + "\n~~~~\n", "nova", NoTicketLine},
		{"two lines", line + "\nТикет: git/one/plain-task", "nova", SeveralTicketLines},
		{"the same line twice", line + "\n" + line, "nova", SeveralTicketLines},
		{"a line and a path line", line + "\nТикет: /tmp/x.md", "nova", SeveralTicketLines},
		{"path in the line", "Тикет: ~/git/one/docs/tasks/20300102-0900-MED-open-task.md", "nova", BadTicketLine},
		{"absolute path in the line", "Тикет: " + home + "/git/one/docs/tasks/20300102-0900-MED-open-task.md", "nova", BadTicketLine},
		{"no project", "Тикет: open-task", "nova", BadTicketLine},
		{"words after the reference", line + " and more", "nova", BadTicketLine},
		{"way out of the roots", "Тикет: git/../open-task", "nova", BadTicketLine},
		{"nothing after the colon", "Тикет:", "nova", BadTicketLine},
		{"unknown ticket", "Тикет: git/one/absent-task", "nova", TicketNotFound},
		{"unknown project", "Тикет: absent/open-task", "nova", TicketNotFound},
		{"project in both roots", "Тикет: twice/same-task", "nova", TicketNotFound},
		{"root without tickets", "Тикет: home/open-task", "nova", TicketNotFound},
		{"closed", "Тикет: git/one/done-task", "nova", TicketClosed},
		{"rejected", "Тикет: git/one/rejected-task", "nova", TicketClosed},
		{"archived", "Тикет: git/one/old-task", "nova", TicketClosed},
		{"archived with an open status", "Тикет: git/one/kept-task", "nova", TicketClosed},
		{"another model", line, "astra", ModelNotGranted},
		{"empty model", line, "", ModelNotGranted},
		{"empty model, a grant without an id", "Тикет: git/one/bare-task", "", ModelNotGranted},
		{"prefix alone, a grant without an id", "Тикет: git/one/bare-task", "vendor/", ModelNotGranted},
		{"part of the name", line, "nov", ModelNotGranted},
		{"no grant", "Тикет: git/one/plain-task", "nova", ModelNotGranted},
		{"a ticket tk cannot read", "Тикет: git/broken/odd-task", "nova", TicketUnreadable},
	} {
		got, err := Find(tc.text, tc.model)
		if got != (Grant{}) {
			t.Errorf("%s: granted %+v", tc.name, got)
		}
		refusal := wantReason(t, tc.name, err, tc.want)
		if refusal.Error() == "" || strings.Contains(refusal.Error(), "%!") {
			t.Errorf("%s: message %q", tc.name, refusal.Error())
		}
	}
	if _, err := Find("Before\n```\nquote\n```\n"+line, "nova"); err != nil {
		t.Errorf("a line after a code block: %v", err)
	}
	if _, err := Find("```\nТикет: git/one/plain-task\n```\n"+line, "nova"); err != nil {
		t.Errorf("a quoted line does not compete with the real one: %v", err)
	}
}

// An agent reads the line whatever simple Markdown stands around it.
func TestFindReadsTheLineInSimpleMarkup(t *testing.T) {
	home := tempHome(t)
	ticket(t, home, "git/one", "docs/tasks", "open-task", "открыт", grantLine)
	ticket(t, home, "git/_one", "docs/tasks", "open-task", "открыт", grantLine)
	const ref = "git/one/open-task"
	plain := "Тикет: " + ref
	for _, line := range []string{
		"**Тикет:** " + ref, "**Тикет**: " + ref, "**Тикет: " + ref + "**", "__Тикет:__ " + ref, "*Тикет: " + ref + "*\r", "_Тикет: " + ref + "_",
		"`Тикет: " + ref + "`", "Тикет: `" + ref + "`", "**Тикет:** `" + ref + "`", "Тикет: **" + ref + "**", "```Тикет: " + ref + "```",
		"- Тикет: " + ref, "* Тикет: " + ref, "+ Тикет: " + ref, "1. Тикет: " + ref, "2) Тикет: " + ref, "- **Тикет:** " + ref,
		"# Тикет: " + ref, "## Тикет: " + ref, "###### **Тикет:** " + ref, "  Тикет: " + ref, "   - Тикет: " + ref + "  ", "- - Тикет: " + ref, "-\tТикет: " + ref,
	} {
		got, err := Find("Do the work.\n"+line+"\nThe end.", "nova")
		if err != nil || got.Ticket != ref {
			t.Errorf("%q: %+v, %v", line, got, err)
		}
		for _, text := range []string{line + "\n" + plain, plain + "\n" + line, line + "\n" + line} {
			_, err = Find(text, "nova")
			wantReason(t, text, err, SeveralTicketLines)
		}
	}
	for _, line := range []string{"> - " + plain, "- > " + plain, "  > " + plain, "| " + plain, "See **Тикет:** " + ref, "-" + plain, "#" + plain, "Подтикет: " + ref} {
		_, err := Find(line, "nova")
		wantReason(t, line, err, NoTicketLine)
	}
	for _, name := range []string{" _one/open-task", "_one/open-task", " git/_one/open-task"} {
		if got, err := Find("Тикет:"+name, "nova"); err != nil || got.Ticket != strings.TrimSpace(name) {
			t.Errorf("an underscore of the name: %+v, %v", got, err)
		}
	}
}

func TestFindTellsCodeBlocksFromCodeInALine(t *testing.T) {
	home := tempHome(t)
	ticket(t, home, "git/one", "docs/tasks", "open-task", "открыт", grantLine)
	const line = "Тикет: git/one/open-task"
	for _, text := range []string{
		"```echo x```\n" + line,
		"```echo x``` and ```echo y```\n" + line,
		"- ```\n  echo x\n  ```\n" + line,
		"1. ```sh\n   Тикет: git/one/other-task\n   ```\n" + line,
		"```\n```echo x```\n```\n" + line,
		"> ```\n> quote\n\n" + line,
		line + "\n```\n" + line,
		"- step\n\n    " + line,
		"- step\n    - part\n        - " + line,
		"1. step\n   - part\n\n   " + line,
		"   ```\n   echo x\n```\n" + line,
		"# ```\n" + line,
		"````\n```\nТикет: git/one/other-task\n```\nТикет: git/one/other-task\n````\n" + line,
		"1. - step\n\n    " + line,
		"- \t" + line,
	} {
		if _, err := Find(text, "nova"); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
	for text, want := range map[string]string{
		"Do it.\n```sh\necho x\n" + line:             "code block that opens at line 2 and is not closed: put",
		"```\n```echo x```\n" + line:                 "code block that opens at line 1 and is not closed: put",
		"```\n**Тикет:** git/one/open-task\n":        "code block that opens at line 1 and is not closed: put",
		"```\n" + line + "\n```\n```\necho x":        "code block that opens at line 1: put",
		"~~~\n```\n" + line:                          "code block that opens at line 1 and is not closed: put",
		"Do it.\n\n```\n" + line + "\n```\nThe end.": "code block that opens at line 3: put",
	} {
		_, err := Find(text, "nova")
		if refusal := wantReason(t, text, err, NoTicketLine); !strings.Contains(fmt.Sprint(refusal.Err), want) {
			t.Errorf("%q: %v, want %q", text, refusal.Err, want)
		}
	}
	for text, want := range map[string]string{
		"```\necho x\n    ```\n" + line + "\n```":     "code block that opens at line 1: put",
		"```\necho x\n\t```\n" + line + "\n```":       "code block that opens at line 1: put",
		"   ```\necho x\n    ```\n" + line + "\n```":  "code block that opens at line 1: put",
		"- ```\n  echo x\n      ```\n  " + line:       "code block that opens at line 1 and is not closed: put",
		"# ```\n```\n" + line + "\n```":               "code block that opens at line 2: put",
		"An example:\n\n    " + line:                  "at line 3 is indented as code",
		"An example:\n\n\t" + line:                    "at line 3 is indented as code",
		"An example:\n\n    - " + line:                "at line 3 is indented as code",
		"- step\n\n      " + line:                     "at line 3 is indented as code",
		"- step\n\nAn example:\n\n    " + line:        "at line 5 is indented as code",
		"- step\n  - part\n\n  text\n\n      " + line: "at line 6 is indented as code",
		"- - -\n\n    " + line:                        "at line 3 is indented as code",
	} {
		_, err := Find(text, "nova")
		if refusal := wantReason(t, text, err, NoTicketLine); !strings.Contains(fmt.Sprint(refusal.Err), want) {
			t.Errorf("%q: %v, want %q", text, refusal.Err, want)
		}
	}
	_, err := Find("```sh\necho x\n", "nova")
	if refusal := wantReason(t, "no line at all", err, NoTicketLine); strings.Contains(fmt.Sprint(refusal.Err), "code block") {
		t.Errorf("a block without the line: %v", refusal.Err)
	}
}

func TestFindKeepsEqualSlugsOfTwoProjectsApart(t *testing.T) {
	home := tempHome(t)
	ticket(t, home, "git/one", "docs/tasks", "same-task", "открыт", grantLine)
	ticket(t, home, "git/two", "docs/tasks", "same-task", "открыт")
	ticket(t, home, "work/one-more", "docs/tasks", "same-task", "готово", grantLine)
	if _, err := Find("Тикет: one/same-task", "nova"); err != nil {
		t.Errorf("the ticket with the grant: %v", err)
	}
	_, err := Find("Тикет: two/same-task", "nova")
	wantReason(t, "the same slug without a grant", err, ModelNotGranted)
	_, err = Find("Тикет: one-more/same-task", "nova")
	wantReason(t, "the same slug closed", err, TicketClosed)
}

func TestGrantLinesOutsideTheHeaderOrOfAnotherFormGiveNothing(t *testing.T) {
	good := Grant{Model: "nova", ID: "nova-5", Word: session + ":7", At: "2030-01-02 10:30", By: "tester"}
	for _, line := range []string{
		"Модель: nova",
		"Модель: nova — tl 0a1b2c3d:7, 2030-01-02 10:30, tester",
		"Модель: nova — tl " + session + ", 2030-01-02 10:30, tester",
		"Модель: nova — tl " + session + ":7",
		" " + good.Line(),
	} {
		if got := Grants("# T\n\nСтатус: открыт\n" + line + "\n\n## Журнал\n"); len(got) != 0 {
			t.Errorf("%q read as %+v", line, got)
		}
	}
	if got := Grants("# T\n\nСтатус: открыт\n\n## Что сделать\n" + good.Line() + "\n"); len(got) != 0 {
		t.Errorf("a line of a section read as %+v", got)
	}
	bare := good
	bare.ID = ""
	for _, want := range []Grant{good, bare} {
		if got := Grants("# T\n\nСтатус: открыт\n" + want.Line() + "\n"); len(got) != 1 || got[0] != want {
			t.Errorf("%q read as %+v, want %+v", want.Line(), got, want)
		}
	}
}

func TestValidModelRefusesWhatWouldBreakTheLine(t *testing.T) {
	for name, want := range map[string]bool{
		"nova": true, "vendor/nova-5.1": true, "nova-5[1m]": true, "nova:cloud": true,
		"": false, "—": false, "nova five": false, "nova\n": false, "-nova": false, "nova,": false,
	} {
		if ValidModel(name) != want {
			t.Errorf("ValidModel(%q) = %v", name, !want)
		}
	}
}

func TestTicketrefErrorForUnknownProjectIsTyped(t *testing.T) {
	tempHome(t)
	_, _, err := ticketref.Resolve("absent/some-task")
	var none *ticketref.NoProjectError
	if !errors.As(err, &none) {
		t.Errorf("%v is no *NoProjectError", err)
	}
}
