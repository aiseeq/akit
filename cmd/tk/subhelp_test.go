package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func runTK(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errout bytes.Buffer
	code = runMain(args, time.Now(), &out, &errout)
	return code, out.String(), errout.String()
}

func tkHelp(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errout := runTK(t, args...)
	if code != 0 || errout != "" {
		t.Fatalf("tk %v: code %d, stderr %q", args, code, errout)
	}
	return out
}

func TestSubcommandHelpShowsItsOwnFlags(t *testing.T) {
	t.Parallel()
	whole := tkHelp(t, "-h")
	for _, args := range [][]string{{"help"}, {"--help"}, {"unknown", "-h"}} {
		if tkHelp(t, args...) != whole {
			t.Errorf("tk %v differs from tk -h", args)
		}
	}
	for _, tc := range []struct {
		cmd       string
		want, not []string
	}{
		{"wait", []string{"tk wait ID --until", "--until TEXT", "--by NAME", "tk wait ID '2026-12-29 09:00' '"}, []string{"--check", "tk new"}},
		{"done", []string{"--check TEXT", "--doer NAME", "--glint-debt S", "graft gate: ok", "--no-gate TEXT", "--timeout D"}, []string{"--until", "--older"}},
		{"set", []string{"tk set ID", "tk set JIRA-123", "--unblocks ID", "--why TEXT     new: record"}, []string{"--why TEXT     reject", "--estimate"}},
		{"reject", []string{"--why TEXT     reject/release"}, []string{"--blocks"}},
		{"plan", []string{"--add TEXT", "--repin TEXT", "--required", "--why TEXT     reject/release/skip/unskip/repin"}, []string{"--older"}},
		{"ls", []string{"--all ", "--due", "--slug PREFIX"}, []string{"TK_NO_PARSE_CACHE", "tk new", "--take"}},
		{"check", []string{"  tk check ID", "--timeout D"}, []string{"tk checks"}},
	} {
		help := tkHelp(t, tc.cmd, "-h")
		for _, form := range [][]string{{tc.cmd, "--help"}, {"help", tc.cmd}} {
			if tkHelp(t, form...) != help {
				t.Errorf("tk %v differs from tk %s -h", form, tc.cmd)
			}
		}
		if lines := strings.Split(strings.TrimSuffix(help, "\n"), "\n"); !strings.Contains(lines[len(lines)-1], "tk -h") {
			t.Errorf("%s: the last line does not lead to tk -h: %q", tc.cmd, lines[len(lines)-1])
		}
		for _, s := range tc.want {
			if !strings.Contains(help, s) {
				t.Errorf("%s: no %q in\n%s", tc.cmd, s, help)
			}
		}
		for _, s := range tc.not {
			if strings.Contains(help, s) {
				t.Errorf("%s: %q in\n%s", tc.cmd, s, help)
			}
		}
	}
	if tkHelp(t, "list", "-h") != tkHelp(t, "ls", "-h") {
		t.Error("tk list -h differs from tk ls -h")
	}
}

func TestNewHelpSaysWhatDraftsAreReturnedFor(t *testing.T) {
	t.Parallel()
	if !strings.Contains(helpText([]string{"new", "-h"}), newAdvice) {
		t.Error("tk new -h does not say what most drafts are returned for")
	}
	if strings.Contains(helpText([]string{"set", "-h"}), newAdvice) || strings.Contains(usageHint([]string{"new"}), newAdvice) {
		t.Error("the advice for a new draft stands outside tk new -h")
	}
}

func TestUsageErrorShowsTheUsageLineOfTheCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"wait", "a"}, "  tk wait ID --until TEXT"},
		{[]string{"show", "a", "b"}, "  tk show ID "},
		{[]string{"list", "--nope"}, "  tk ls [--all]"},
	} {
		code, out, errout := runTK(t, tc.args...)
		if code != exitUsage || out != "" || !strings.HasPrefix(errout, "tk: ") || !strings.Contains(errout, "\n"+tc.want) || !strings.HasSuffix(errout, "\n(tk -h for usage)\n") {
			t.Errorf("tk %v: code %d, stdout %q, stderr %q", tc.args, code, out, errout)
		}
	}
	if code, _, errout := runTK(t, "nope"); code != exitUsage || errout != "tk: unknown command \"nope\"\n(tk -h for usage)\n" {
		t.Errorf("unknown command: code %d, stderr %q", code, errout)
	}
}

func TestListIsLs(t *testing.T) {
	_, dir := testRunMainRoot(t)
	writeRunMainTask(t, dir, "20200101-1000-MED-a.md", "# A\n\nСтатус: открыт\n\n## Приёмка\n- check\n\n## Журнал\n")
	_, want, _ := runTK(t, "ls", "--all")
	if code, out, errout := runTK(t, "list", "--all"); code != 0 || out != want || !strings.Contains(out, "a") {
		t.Errorf("tk list: code %d, stdout %q, stderr %q, want %q", code, out, errout, want)
	}
}

// Every command and flag the parser accepts is in the help and in the help of a command: a new one written without
// a usage line, an entry or a label fails here.
func TestHelpCoversTheParser(t *testing.T) {
	t.Parallel()
	commands, flags := parserWords(t)
	if len(commands) < 20 || len(flags) < 30 {
		t.Fatalf("the parser was not read: commands %v, flags %v", commands, flags)
	}
	entry := func(flag string) *regexp.Regexp { return regexp.MustCompile(`(?m)^  ` + flag + `( |$)`) }
	shown := map[string]bool{}
	for _, cmd := range commands {
		help := tkHelp(t, cmd, "-h")
		if !strings.HasPrefix(help, "  tk "+cmd) || strings.Contains(help, "\nUsage:\n") {
			t.Errorf("tk %s has no usage line in the help", cmd)
			continue
		}
		for _, flag := range flags {
			has := entry(flag).MatchString(help)
			shown[flag] = shown[flag] || has
			if !has && regexp.MustCompile(flag+`\b[^-]`).MatchString(commandUsage(usage, cmd)) {
				t.Errorf("tk %s -h names %s and does not describe it", cmd, flag)
			}
		}
	}
	for _, flag := range flags {
		if !shown[flag] {
			t.Errorf("no command shows %s in its help", flag)
		}
	}
	known := " " + strings.Join(commands, " ") + " repin "
	for _, e := range flagEntries(usage) {
		for _, label := range e.labels {
			if !strings.Contains(known, " "+label+" ") {
				t.Errorf("%s is labelled for %q, which is not a command", e.name, label)
			}
		}
	}
}

// parserWords reads the commands and flags out of the code that parses them.
func parserWords(t *testing.T) (commands, flags []string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	words := func(n ast.Node, keep func(string) bool) (found []string) {
		ast.Inspect(n, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil && keep(s) {
					found = append(found, s)
				}
			}
			return true
		})
		return found
	}
	isFlag := regexp.MustCompile(`^--[a-z-]+[a-z]$`).MatchString
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok && v.Names[0].Name == "ownParsers" {
					flags = append(flags, words(v, isFlag)...)
				}
			}
		case *ast.FuncDecl:
			switch d.Name.Name {
			case "parseOptions":
				flags = append(flags, words(d, isFlag)...)
			case "validateCommand", "validateSimpleCommand":
				ast.Inspect(d, func(n ast.Node) bool {
					if c, ok := n.(*ast.CaseClause); ok {
						for _, e := range c.List {
							commands = append(commands, words(e, func(string) bool { return true })...)
						}
					}
					return true
				})
			}
		}
	}
	return commands, flags
}

func TestSubUsageDoesNotHideWhatIsNotLabelled(t *testing.T) {
	t.Parallel()
	const help = `tk

Usage:
  tk old ID [--one] [--two T] [--four]
  tk fresh ID [--two T] [--three]
  tk bare

Flags:
  --one          old: first

  --two T        old: second
                 and its continuation
  --three        third, no label
  --four         nope: labelled for another command only
  --five F       fresh: missing in the usage line
  --six          nowhere: no; and no usage line names it
  --seven        no label and no usage line
  A NOTE that is not a flag.
                 with a tail

Next: section
  --eight        old: not a flag entry
`
	for cmd, want := range map[string]string{
		"old":     "  tk old ID [--one] [--two T] [--four]\n|--one|--two|continuation|--four|--seven",
		"fresh":   "  tk fresh ID [--two T] [--three]\n|--two|continuation|--three|--five|--seven",
		"bare":    "  tk bare\n|--seven",
		"unknown": "",
	} {
		got := subUsage(help, cmd)
		if want == "" {
			if got != "" {
				t.Errorf("%s: %q", cmd, got)
			}
			continue
		}
		for s := range strings.SplitSeq(want, "|") {
			if !strings.Contains(got, s) {
				t.Errorf("%s: no %q in\n%s", cmd, s, got)
			}
		}
		if lines := strings.Count(got, "\n"); lines != strings.Count(want, "|")+2 {
			t.Errorf("%s: %d lines:\n%s", cmd, lines, got)
		}
	}
}
