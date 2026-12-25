// claude-rules-export — выгрузка правил и скиллов Claude Code коллегам: выбранные скиллы, разделы общего CLAUDE.md
// и правила рабочего пространства копируются в OUT_DIR, в тексте делаются замены и вычёркиваются строки, затем
// выгрузка проверяется на личные данные. Что выгружать и что считать личным — данные выгрузки в папке --rules,
// не код: в akit не попадают ни имена, ни политика.
//
// Коды выхода: 0 — выгрузка чистая, 1 — в выгрузке личные данные или нет скилла из списка, 2 — ошибка вызова
// или чтения.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/aiseeq/akit/v2/internal/cliout"
)

const usage = `claude-rules-export — Claude Code rules and skills exported for colleagues, checked for private data.

Usage:
  claude-rules-export [--src-home DIR] [--rules DIR] OUT_DIR

OUT_DIR is cleared (all but .git) and filled from the source home (default $HOME):
skills/<name> for each line of manifest/skills.txt, work/CLAUDE.md, global/CLAUDE.md
with the sections of ~/.claude/CLAUDE.md named in manifest/global-sections.txt, and
README.md from README.template.md. Then in every file but README.md the literal
replacements of manifest/replace.tsv (FROM<TAB>TO) are made and lines containing a
line of manifest/drop-lines.txt are dropped. A section name or a line to drop that matches
nothing fails the run before OUT_DIR is touched; a replacement that never applies is
only warned about. Last, manifest/pii.tsv
(KIND<TAB>REGEXP<TAB>ALLOWED REGEXP) is searched for: each hit not fully matching
ALLOWED is printed as file:line: KIND.

The export is built and checked in a temporary folder first, then put into OUT_DIR. With
private data found OUT_DIR is not touched: the build stays in its temporary folder, named in
the output, to be looked through and removed. A new or empty OUT_DIR is simply filled. One
that holds anything must be the root of a git repository with no files or with an earlier
export in it (a tracked global/CLAUDE.md), whose state git can bring back: git status shows
nothing changed, untracked or ignored, and no file is a submodule or hidden from status
(skip-worktree, assume-unchanged). Its tracked files are then removed and the export written;
.git stays. Anything else is refused before OUT_DIR is touched. So export into a new folder
first and check it there; the repository takes the final export. Undo a failed or unwanted
export in the repository with git, do not commit it to get past the refusal. An OUT_DIR that
is or holds what is read is refused early, after symlinks are resolved (lying inside a read
folder such as ~/work is fine); an empty path is refused. A skill folder that is a link is
exported as its content; skills named .git and paths differing only in case are refused.

--rules is the folder with manifest/ and README.template.md
(default ~/.claude/tools/claude-rules-export).
Exit: 0 clean, 1 private data, a missing skill, an unmatched section name or an unmatched line to remove, 2 usage/IO error.
`

const (
	exitDirty = 1
	exitUsage = 2
)

type options struct {
	srcHome, rules, out string
}

var errHelp = errors.New("help")

// errDirty — в собранной выгрузке личные данные, в OUT_DIR она не попала: подробности уже напечатаны.
var errDirty = errors.New("export is not clean")

func main() { cliout.Run("claude-rules-export", exitUsage, runMain) }

func runMain(stdout io.Writer) int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "claude-rules-export: %v\n", err)
		return exitUsage
	}
	opts, err := parseArgs(os.Args[1:], home)
	if errors.Is(err, errHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "claude-rules-export: %v\n(claude-rules-export -h for usage)\n", err)
		return exitUsage
	}
	return run(opts, stdout, os.Stderr)
}

func parseArgs(args []string, home string) (options, error) {
	opts := options{srcHome: home, rules: filepath.Join(home, ".claude", "tools", "claude-rules-export")}
	var rest []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "-h", "--help":
			return opts, errHelp
		case "--src-home", "--rules":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s needs a value", a)
			}
			i++
			if a == "--src-home" {
				opts.srcHome = args[i]
			} else {
				opts.rules = args[i]
			}
		default:
			if len(a) > 1 && a[0] == '-' {
				return opts, fmt.Errorf("unknown flag %s", a)
			}
			rest = append(rest, a)
		}
	}
	if len(rest) != 1 {
		return opts, errors.New("need one OUT_DIR")
	}
	// пустой путь — текущая папка: незаданная переменная в вызове очистила бы её
	if rest[0] == "" || opts.srcHome == "" || opts.rules == "" {
		return opts, errors.New("OUT_DIR, --src-home and --rules must not be empty")
	}
	opts.out = rest[0]
	return opts, nil
}

func run(opts options, stdout, stderr io.Writer) int {
	err := export(opts, stdout)
	switch {
	case errors.Is(err, errDirty):
		return exitDirty
	case errors.As(err, new(missingSkill)):
		fmt.Fprintf(stderr, "claude-rules-export: %v\n", err)
		return exitDirty
	case errors.As(err, new(missingManifestEntry)):
		fmt.Fprintf(stderr, "claude-rules-export: %v\n", err)
		return exitDirty
	case err != nil:
		fmt.Fprintf(stderr, "claude-rules-export: %v\n", err)
		return exitUsage
	}
	return 0
}
