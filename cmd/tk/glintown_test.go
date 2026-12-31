package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type glintOwnProject struct {
	root, dir, bin string
}

func newGlintOwnProject(t *testing.T) glintOwnProject {
	t.Helper()
	p := glintOwnProject{root: t.TempDir(), bin: t.TempDir()}
	p.dir = filepath.Join(p.root, "docs", "tasks")
	if err := os.MkdirAll(p.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(p.root, ".glint.yaml"), "rules: {}\n")
	writeTestFile(t, filepath.Join(p.dir, "20200101-1200-LOW-debt.md"), "# Debt\n\nСтатус: открыт\n")
	t.Setenv("PATH", p.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return p
}

// finds has glint answer with the findings.
func (p glintOwnProject) finds(t *testing.T, findings ...glintFinding) {
	t.Helper()
	answer, err := json.Marshal(map[string]any{"summary": map[string]int{"total": len(findings)}, "issues": findings})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(p.bin, "answer.json"), string(answer))
	writeTestFile(t, filepath.Join(p.bin, "glint"), "#!/bin/sh\ncat '"+filepath.Join(p.bin, "answer.json")+"'\n")
	if err := os.Chmod(filepath.Join(p.bin, "glint"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (p glintOwnProject) ticket(t *testing.T, slug, status, text string) {
	t.Helper()
	writeTestFile(t, filepath.Join(p.dir, "20200101-1202-MED-"+slug+".md"), "# T\n\nСтатус: "+status+"\n\n## Что сделать\n"+text+"\n\n## Журнал\n")
}

// done closes a new ticket with the text and returns what done said and the ticket after it.
func (p glintOwnProject) done(t *testing.T, debt, text string) (code int, stderr, body string) {
	t.Helper()
	path := filepath.Join(p.dir, "20200101-1201-MED-change.md")
	writeTestFile(t, path, "# Change\n\nСтатус: на проверке\nИсполнитель: worker\n\n## Что сделать\n"+text+"\n\n## Приёмка\ncheck\n\n## Журнал\n")
	ticket, err := find(p.dir, "change")
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code = transition(ticket, options{cmd: "done", by: "reviewer", check: "synthetic check", glintDebt: debt, baseRoot: p.root}, &out, &errOut)
	body = read(t, path)
	if closed := strings.Contains(body, "Статус: готово"); closed != (code == 0) {
		t.Fatalf("code %d, closed %v: %s", code, closed, errOut.String())
	}
	return code, errOut.String(), body
}

// lineFor is the line the refusal offers for the finding of the file.
func lineFor(t *testing.T, stderr, file string) string {
	t.Helper()
	for line := range strings.Lines(stderr) {
		if strings.Contains(line, ownFindingPrefix) && strings.Contains(line, " "+file+" ") {
			return line
		}
	}
	t.Fatalf("no line for a ticket on %s in %q", file, stderr)
	return ""
}

func TestDoneHoldsASeriousFindingWithoutItsOwnTicket(t *testing.T) {
	for _, severity := range []string{"high", "critical"} {
		t.Run(severity, func(t *testing.T) {
			p := newGlintOwnProject(t)
			finding := glintFinding{Rule: "lost-error", Severity: severity, File: "a.go", Line: 7, Code: "  _ = run()", Message: "error of line 7 is lost"}
			p.finds(t, finding)
			code, stderr, _ := p.done(t, "debt", "")
			if code == 0 || !strings.Contains(stderr, severity+" a.go:7 lost-error") {
				t.Fatalf("the common debt let it pass: code %d, %q", code, stderr)
			}
			line := lineFor(t, stderr, "a.go")
			if code, _, _ := p.done(t, "", line); code == 0 {
				t.Error("the ticket being closed answered for the finding")
			}
			p.ticket(t, "own", "открыт", "- `"+strings.TrimSpace(line)+"`")
			finding.Line, finding.Message = 19, "error of line 19 is lost"
			p.finds(t, finding)
			code, stderr, body := p.done(t, "", "")
			if code != 0 || !strings.Contains(body, "; glint: 1 findings, own tickets own\n") {
				t.Errorf("own open ticket, the line moved: code %d, %q\n%s", code, stderr, body)
			}
			p.ticket(t, "own", "готово", line)
			if code, _, _ := p.done(t, "debt", ""); code == 0 {
				t.Error("a closed ticket answered for the finding")
			}
		})
	}
}

func TestDoneTakesOneSeriousFindingPerTicket(t *testing.T) {
	first := glintFinding{Rule: "lost-error", Severity: "high", File: "a.go", Line: 7, Code: "_ = run()", Message: "lost"}
	second := first
	second.Line = 30
	other := glintFinding{Rule: "lost-error", Severity: "high", File: "b.go", Line: 7, Code: "_ = run()", Message: "lost"}
	inOther := second
	inOther.Context.Function = "stop"
	for name, pair := range map[string][2]glintFinding{"same text twice": {first, second}, "two files": {first, other}, "two functions": {first, inOther}} {
		t.Run(name, func(t *testing.T) {
			p := newGlintOwnProject(t)
			p.finds(t, pair[0], pair[1])
			lines := ownFindingPrefix + pair[0].key() + "\n" + ownFindingPrefix + pair[1].key()
			p.ticket(t, "one", "открыт", lines)
			code, stderr, _ := p.done(t, "debt", "")
			if code == 0 || !strings.Contains(stderr, "tk: glint: 1 high or critical findings") {
				t.Fatalf("one ticket for two findings: code %d, %q", code, stderr)
			}
			p.ticket(t, "two", "в работе", ownFindingPrefix+pair[1].key())
			if code, stderr, _ := p.done(t, "debt", ""); code != 0 {
				t.Errorf("a ticket for each: code %d, %q", code, stderr)
			}
		})
	}
}

func TestDoneStillNeedsTheDebtForLesserFindings(t *testing.T) {
	p := newGlintOwnProject(t)
	high := glintFinding{Rule: "lost-error", Severity: "high", File: "a.go", Line: 7}
	medium := glintFinding{Rule: "long-line", Severity: "medium", File: "b.go", Line: 8}
	low := glintFinding{Rule: "naming", Severity: "low", File: "c.go", Line: 9}
	p.finds(t, medium, low)
	if code, stderr, body := p.done(t, "debt", ""); code != 0 || !strings.Contains(body, "; glint: 2 findings, debt debt\n") {
		t.Errorf("medium and low under the debt: code %d, %q\n%s", code, stderr, body)
	}
	p.finds(t, high, medium, low)
	p.ticket(t, "own", "ждёт", ownFindingPrefix+high.key())
	if code, stderr, _ := p.done(t, "", ""); code == 0 || !strings.Contains(stderr, "tk: glint: 2 findings;") || strings.Contains(stderr, "a.go") {
		t.Errorf("no debt for the lesser two: code %d, %q", code, stderr)
	}
	if code, stderr, body := p.done(t, "debt", ""); code != 0 || !strings.Contains(body, "; glint: 3 findings, debt debt, own tickets own\n") {
		t.Errorf("each linked: code %d, %q\n%s", code, stderr, body)
	}
}

// The journal quotes the output of other work: a line of a refusal there makes no ticket the one of the finding.
func TestOwnFindingReadsTheTextOfTheTicketAlone(t *testing.T) {
	t.Parallel()
	const line = ownFindingPrefix + "rule a.go 0123456789ab"
	for body, want := range map[string]string{
		"# T\n\n## Что сделать\n" + line + "\n":        "rule a.go 0123456789ab",
		"# T\n\n```\n  " + line + "\n```\n":            "rule a.go 0123456789ab",
		"# T\n\n1. " + line + "\n":                     "rule a.go 0123456789ab",
		"# T\n\n## Журнал  \n" + line + "\n":           "",
		"# T\n\n## Журнал\n- note — x\n" + line + "\n": "",
		"# T\n\nсм. " + line + "\n":                    "",
	} {
		if got := ownFinding(body); got != want {
			t.Errorf("%q: %q, want %q", body, got, want)
		}
	}
}

// Once the finding of a ticket is fixed, the ticket is not the one of an equal line in another function.
func TestDoneTellsEqualLinesOfTwoFunctionsApart(t *testing.T) {
	p := newGlintOwnProject(t)
	fixed := glintFinding{Rule: "lost-error", Severity: "high", File: "a.go", Line: 7, Code: "return false", Message: "lost"}
	left := fixed
	fixed.Context.Function, left.Context.Function = "start", "stop"
	p.ticket(t, "own", "открыт", ownFindingPrefix+fixed.key())
	p.finds(t, left)
	if code, stderr, _ := p.done(t, "debt", ""); code == 0 {
		t.Errorf("the ticket of the fixed finding answered for another: %q", stderr)
	}
}

func TestDoneHoldsAFindingOfUnknownSeverity(t *testing.T) {
	for _, severity := range []string{"", "HIGH", "fatal"} {
		p := newGlintOwnProject(t)
		p.finds(t, glintFinding{Rule: "lost-error", Severity: severity, File: "a.go", Line: 7})
		if code, _, _ := p.done(t, "debt", ""); code == 0 {
			t.Errorf("severity %q passed under the common debt", severity)
		}
	}
}

func TestDoneSeesTheTicketOfAFindingChangeDuringTheChecks(t *testing.T) {
	for name, edit := range map[string]string{"closed": "s/открыт/готово/", "no longer names it": "/" + ownFindingPrefix + "/d"} {
		t.Run(name, func(t *testing.T) {
			p := newGlintOwnProject(t)
			finding := glintFinding{Rule: "lost-error", Severity: "high", File: "a.go", Line: 7}
			p.finds(t, finding)
			p.ticket(t, "own", "открыт", ownFindingPrefix+finding.key())
			// The comparison with the baseline runs after the tickets are read.
			writeTestFile(t, filepath.Join(p.root, ".glint-baseline"), "accepted\n")
			compared := filepath.Join(p.bin, "compared")
			script := "#!/bin/sh\ncase \" $* \" in *\" --baseline \"*) touch '" + compared + "'; sed -i '" + edit + "' '" + filepath.Join(p.dir, "20200101-1202-MED-own.md") + "' ;; esac\n"
			writeTestFile(t, filepath.Join(p.bin, "glint"), script+"cat '"+filepath.Join(p.bin, "answer.json")+"'\n")
			code, stderr, _ := p.done(t, "debt", "")
			if code == 0 || !strings.Contains(stderr, "high a.go:7 lost-error") {
				t.Errorf("code %d, %q", code, stderr)
			}
			if _, err := os.Stat(compared); err != nil {
				t.Errorf("the first look at the tickets refused already: %v", err)
			}
		})
	}
}
