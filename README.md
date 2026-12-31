# akit

Console tools for coding agents, one toolkit in the unix way: each tool does one job and answers the agent briefly.

Built for Claude Code and codex agents on Linux; some tools read files of the author's own agent
setup under `~/.claude` (noted per tool). MIT license.

An answer that was not written (a full disk under `> file`) is never exit 0, except in `tlfeed`: the tool exits
with its code of an error, and stderr says that the output is lost and with which code the work itself ended, so
a command that has changed something is not to be repeated. A reader that has gone (`| head -1`) ends the tool by
SIGPIPE, silently. An output closed by the caller (`>&-`) cannot be told from `/dev/null` and gives no error.

Layout: library packages at the root (`edit`, `transcript`, `frozen`, …), one command per tool in `cmd/<tool>`. The `frozen` package reads and parses the frozen-project list for `tk` and other callers.
The `secretmask` package hides secrets in text with `Mask`; use `MaskCommand` for process command lines, where bare secret names and values are also recognized. Its `Kinds` is the table of kinds of keys, with patterns strict enough to refuse a commit.
Install: `graft install` — builds `cmd/...` into `bin/` and installs into `~/bin` from committed code only, prints each tool's revision.

`models` reads the list of approved models and the difficulty map, and tells which provider a model belongs to.

`modelgrant` answers whether a ticket lets its work run on a model outside that list: `modelgrant.Find(text, model)` takes the text of the call, which names the ticket in one line `Тикет: PROJECT/SLUG` (simple Markdown around it is fine, a quote or a code block is not), and gives the grant (name, id, reference to the user's line) or a `*Refusal` with a `Reason`. `tk model` writes the grants. `ticketref` reads the references `PROJECT/SLUG`, `git/PROJECT/SLUG`, `work/PROJECT/SLUG`, `home/SLUG`, `git/SLUG` and `work/SLUG` from any folder.

`mdfence` tells the code blocks of a Markdown text from its prose: `mdfence.Lines(text)` walks the lines with their numbers and says of each whether it is text, code or a fence, lists taken into account; `mdfence.Walker` does the same line by line, for a caller whose next line depends on the last answer; `mdfence.Parse(line)` reads one fence, for a caller with its own rules of what a block is.

`grown` tells whether a file that was read in part has only grown since: keep the `grown.Mark` of what was read (`grown.Of`), ask `mark.Check` before reading on, and get appended, rewritten, another file or unknown.

`graftjournal.Read` gives the lines of `graft stats --journal` one by one, without keeping the output, with a deadline that holds also when a descendant of graft keeps the output open, and counts the lines that graft or the caller left out.

`workerjob.Created` reads the time a worker job was created from the name of its folder.

`codexlimit` provides `Accounts` for the Codex logins of a host (`~/.codex`, `~/.codex-NAME`) whose sessions `~/.config/akit/codex-roots` names, `Read` for weekly account limits, `Consume` for reset credits, and `ReadApproved` for reset approvals.
`codexlimit.Ask` asks the app server any other method; `Options.ExitWait` gives it the time to end by itself after the answer, for a method that writes files.

`oneshot.LastCodexAnswer` is the answer of a `codex exec --json` run after each event: the last final message that is not empty.

`proc.DockerCommand` gives the engine and the words from the subcommand on, without the options before it. `proc.UserManagerCgroup` is the folder of the user manager under a cgroup root, and `proc.SlicesBelow` finds the slices under a folder by the end of their names, also one inside another.

`transcript.CodexStart` reads when a rollout begins, by its first record alone, and in which folder.

## pstop

`pstop [--grace D] [--signal S] PID` sends the request signal to the processes
of the tree observed before the request, then sends SIGKILL to tracked survivors,
including processes found while waiting (such as a cleanup the target starts on
the request), after the grace. Its answer says whether SIGKILL was needed and how
many processes received it. A failure for one process does not stop the others:
`pstop` then exits 1 naming each failed PID. It accepts a descendant of itself or
of the consecutive shells directly above it (told by the program they run, so
scripts count), allowing calls from a shell, a script, `$(...)`, and `bash -c`. A non-shell (a terminal, a multiplexer, an agent, any
program) and a service manager are never owners, even as the direct parent: a
shell running `pstop` as its last command replaces itself with it. Stopping a job
of another terminal tab or another agent call is not this tool's job; a program
stopping its own child uses `proc.StopChild`. See
`pstop -h` for the PID identity and tree discovery limits. It requires Linux
pidfds and refuses unsafe targets. The default grace is 2s.

`proc.StopChild(pid, grace, request)` provides the same observed-tree stopping
for a direct child; the caller supplies the request (signal, stdin close or
context cancellation) and remains responsible for `exec.Cmd.Wait` and
`WaitDelay`. `proc.StopChildGroup(cmd, grace, signal)` also stops the child's
own process group when `cmd` was started with `Setpgid` or `Setsid`; it can clean
up group members after `cmd.Wait`. `proc.SignalChild(pid, signal)` signals only
a direct child after checking its process identity. `proc.StopFromShell(pid,
grace, signal)` implements the CLI's ancestry rule. Stop operations return
`proc.StopResult`, including the number sent SIGKILL, and an error.
## shellcmd

Finds program calls in shell scripts, including nested substitutions, wrapper commands, and scripts
passed to `bash -c` or through a shell heredoc. It returns each program name, arguments, source line,
raw command text, and wrappers that led to the call.

```go
import "github.com/aiseeq/akit/v2/shellcmd"

calls, err := shellcmd.Calls(`timeout 5 bash -c 'rg pattern file'`)
```

`Calls` returns every program call; `Find` filters the result by program name. `Call.Offset` is the
byte offset of the program word in the command, nested scripts included (`-1` for a program taken
from a variable or a substitution); `Call.Redirs` lists redirections with heredoc bodies and their byte bounds; `Call.Loop`
marks calls inside a `while`, `until` or `for` body; `Call.Background` marks calls in a background job.
A program or a script taken from a variable also gives calls for the other literal values the script may
have left in it by then, as after `[ -t 0 ] && D=echo`; the calls with the value assigned last come last. An
argument keeps its text, `$D` included, and a name with too many values gives a call of `$D` itself.
Scripts are expanded from `bash -c` (also under an unknown program), a shell heredoc read as stdin, and
the remote command of `ssh` (`Via` names the way in). A shell heredoc is not treated as a script when
the shell has `-c` or a script file. `Calls` and `Find` return calls found outside a malformed nested
script with a `NestedError` that identifies the script and unwraps its parse error.
`Unwrap` finds the program among the words of a command line behind `env`, `sudo`, `xargs` and other wrappers;
`ShellScript` tells what a shell runs with its arguments: the text of `-c`, a script file or standard input;
`GitSubcommand` finds the subcommand of git after its global options, and `GitValueOptions` lists those of them whose
value may be the next word, for a caller that is a shell script. `Call.Writes` returns the files a call writes by
redirections and by `-i` of sed, perl and ruby; `InPlaceFiles` answers the latter by a name and arguments.
`WrapperOptions` reads the options of a wrapper with their values, as the directory of `env -C` or `-S` of `sudo`, and
tells where they end. `SourceFile` finds the file `source` runs, `ParseKill` the signal and the targets of `kill`,
`PgrepPattern` the pattern of `pgrep` and `pkill` with `-f` and `-A`. `RedirWrites` tells whether a redirection writes a
file by its operator, descriptor and target. `Quote` writes a word as one literal argument of a shell.
`WordValue` is the value of a literal word of the `mvdan.cc/sh` syntax tree.
`NeedsOwnName` tells whether a script asks for its own name or place (`$0`, `BASH_SOURCE`). `ParseJq` finds the program,
the input files and the values of `--arg` and the like among the arguments of `jq`, with the place of each.
`Scopes` returns function bodies, subshells, substitutions, coprocesses, pipeline parts and background
jobs with byte bounds and kinds. These bounds describe syntax; they do not encode trap, callback,
alias, or `lastpipe` execution effects.
`Assigns` returns assignments in source order with their original byte offsets and innermost scope.
Prefix assignments (`S=x cmd`) are omitted; a function called with one sees the prefix value, so a name with a prefix and a reference inside a function body is Unknown. `Assign.Unknown` is set for script-wide triggers:
`eval`, a dynamic command word, an alias definition or write to `BASH_ALIASES`, a command trap,
`mapfile`/`readarray -C`, `source`/`.`, a nameref declaration, or a recognized nested shell reading
`-c`, `-s`, a here-document, or a here-string. Per-name triggers include arithmetic and `-i`
declarations, `${name:=…}`, write targets of `read`, `printf -v`, `getopts`, `mapfile`/`readarray`,
`unset`, `wait -p`, `coproc`, and `{name}>…`; readonly and case-transform declarations;
special-builtin prefix assignments; writes inside function bodies; and assignments in `if`/`elif`/
`case`, the right side of `&&`/`||`, loop conditions and bodies, conditional parameter expansions,
case patterns, and here-document or here-string expansions. A name read in a function body with
multiple assignments in the script is Unknown too. These rules mark all assignments to a
suspicious name without simulating the control flow.

`Assign.VisibleAt` checks source offsets and syntactic scopes. It does not model execution order in
functions, branches, loop conditions or bodies, traps, callbacks, pipelines, deferred here-document
expansion, or `lastpipe`. In particular, the package does not inspect sourced files or generated
command text, or resolve arbitrary indirection; implicit writes may have no returned assignment
record. Unknown assignments retain their source offsets and syntactic scopes.
## busy

Is the machine busy, in one line, by the rule graft uses to queue heavy tasks
(`akit/pressure`): tasks ready to run now (`procs_running`, one reading) or the 1-minute load average
at or above the machine's threads, disk IO pressure at or above 9.6% over 5 seconds or a disk freeze in
progress reported by the disk state source, dirty and writeback memory (`Dirty`+`Writeback` in
`/proc/meminfo`, one reading) at or above the machine's background write-out threshold
(`vm.dirty_background_bytes`, or `vm.dirty_background_ratio` of free and file memory when the bytes
are 0; the kernel also subtracts its page reserve, which `/proc/meminfo` does not show, so this
threshold is slightly higher) —
a write-out to disk in progress, which a new heavy task would only lengthen — or memory pressure (some avg10) above
10% while swapping above 1024 KB/s over a second; swapping alone is not busy. On a fresh check, when the disk
state source responds and memory pressure is at or below its limit, swapping is not measured because it cannot
affect the verdict. Disk pressure comes
from the disk state source at `$XDG_RUNTIME_DIR/io-state.sock`; if unavailable, busy uses the change
in full total from `/proc/pressure/io` over the swap window. Waiting under an `io.max` cap is a task
waiting for its own limit, not for the disk: when the source judges that only cgroups at their caps
waited in the 5-second window, or in the freeze in progress, that pressure or freeze is not busy, and
the busy line says so. Without the source, or with a source that gives no such judgement, caps are
not told apart and the line names the missing judgement. Use `--io-full` to change the threshold
(100 disables disk checks, the freeze too). Your own thresholds go in
`$XDG_CONFIG_HOME/akit/pressure.yaml` as `key: value` lines (`runnable`, `max_io_full`, `max_mem_some`,
`max_swap_kbs`, `swap_window`, `max_dirty_mb`), shared with graft; flags override the file, and a value that is not a
finite positive number (or a positive duration) is an error. Use busy instead of reading `/proc/loadavg`
by hand to decide whether to start heavy work now: it applies both CPU numbers and the rest of the rule
in one call. Exit 0 free, 1 busy,
2 usage, reading or write error. `pressure.ReadLoadAvg` reads the system load average for watching long
overload. `busy --quiet 2h --why "call"` keeps the machine busy until then, whatever it measures; the
busy line and graft's wait name the session that set it and why. `--ignore-quiet` judges a
measurement taken inside quiet mode by the readings alone; `--quiet-off` ends it.

### Disk state source

The optional disk state source listens on the Unix socket `$XDG_RUNTIME_DIR/io-state.sock`. Each
connection carries one JSON request line and returns one JSON response line. The request is
`{"v":1,"q":"now"}`. Without `XDG_RUNTIME_DIR` there is no source.

The client reads `v`, `error`, `at` (RFC 3339 with nanoseconds), `1s`, `5s`, `30s`, `nproc`, and `open`. Each window
contains `steps`, `io_full_ms`, `stall_ms`, `write_bps`, `read_bps`, `w_await_ms`, `inflight_max`,
`cpu_some_ms`, and `runnable_max`, and optionally `capped`: `{"capped":…,"outside_ms":…,"capped_ms":…}`,
whether only cgroups at their `io.max` caps waited in that window, the largest wait of a cgroup outside
caps and the wait of leaves at caps, in ms. `open` contains `open`, `ms`, and optionally `capped`, true or false:
the same judgement for the freeze in progress; a source that sends `capped` in the 5-second window
must send it in an open freeze too.
Extra response fields are ignored.

The client allows 200 ms for connection and response. A response with a version other than 1, a
nonempty `error`, an invalid JSON line, `capped` in only one of the 5-second window and an open
freeze, or an `at` timestamp more than two seconds from the client's current time means the source
failed. When the source is unavailable or fails, busy falls back to the
change in `full total` from `/proc/pressure/io` over the sampling interval.

    busy                        # busy: runnable 31 is at or above 22; runnable 31 (busy at 22, threads 22); …
    busy --runnable 16          # busy from 16 runnable tasks instead of the thread count

## uptake

Measures calls to akit tools and their earlier equivalents in Claude and Codex transcripts over a time window. It writes count, example, error, repeat, empty-search, and edit-cost TSV tables plus a Markdown report. The default window covers the previous seven days; `--since` and `--until` accept RFC3339 timestamps, `--seed` fixes example selection, and `--out` selects the output directory.

## claude-rules-export

Claude Code rules and skills exported for colleagues and checked for private data: the chosen
skills, the chosen sections of the global CLAUDE.md and the workspace rules are built in a temporary
folder, literal replacements are made, listed lines dropped, the build is searched for private data
patterns and then put into OUT_DIR. With private data found OUT_DIR is not touched: the build stays in its
temporary folder, named in the output, to be looked through and removed. A new or empty OUT_DIR is simply
filled. One that holds anything must be the root of a git repository with no files or with an earlier export in
it (a tracked `global/CLAUDE.md`), whose state git can bring back: `git status` shows nothing changed, untracked or ignored,
and no file is a submodule or hidden from status (skip-worktree, assume-unchanged). Its tracked files are then
removed and the export written; `.git` stays. Anything else is refused before OUT_DIR is touched. So export
into a new folder first and check it there; the repository takes the final export. Undo a failed or unwanted
export in the repository with git, do not commit it to get past the refusal. An OUT_DIR that is or holds what is read is
refused early, after symlinks are resolved (lying inside a read folder, as `~/work/claude-rules` does, is fine); an empty path is
refused; a skill folder that is a link is exported as its content; skills named `.git` and paths differing
only in case are refused. What to export and what counts as private is data in the
`--rules` folder (`manifest/`, `README.template.md`), not code. A section name or a line to drop that
matches nothing in the run fails it before OUT_DIR is touched; a replacement that never applies is only
warned about. Exit 0 clean, 1 private data, a missing skill, an unmatched section name or line to drop,
2 usage/IO error.

    claude-rules-export ~/work/claude-rules

## page-shot

Frames of an HTML page in headless Chrome before publishing: windows 1440×900, 1536×860 at scale
1.25, 1366×768, 390×844 and the full height. On every window it checks for a horizontal scroll,
font families outside Golos Text, Russo One and JetBrains Mono, labels drawn over each other, and
small icons (svg, img, a symbol glyph, an `ic`/`icon` class, an empty
decorated box) whose center is more than 2 px off the first text line next to them in the same row; text
farther than 3em from the icon is not its line (table cells, chart columns). Exit 0 frames clean, 1 shooting failed, 2 frames taken but a
layout fault found (window and culprits in stderr).

Font visibility follows one scrolling rule: `overflow: auto` and `scroll` leave text reachable when
the element actually scrolls on that axis (`scrollHeight > clientHeight` or `scrollWidth > clientWidth`).
This includes the window and a viewport-sized scrolling `body`. A `body` that grows to fit its text
does not count as a scroller. `hidden` and `clip` cut off text. An `auto` or `scroll` element that does
not scroll does not make text reachable; visibility then follows its ancestors and the window. A `body`
with `hidden` or `clip` cuts off its contents only when `html` has non-visible overflow; otherwise the
body overflow is transferred to the window. A fixed element attached to the window is bounded by the
viewport even when the document is tall; fixed elements attached to a transformed, filtered, or
contained ancestor follow that ancestor's clipping. Fixed elements are not clipped by body overflow.
A scrollable container exposes its scrollport area, which is still clipped by hidden ancestors and the
window.

    page-shot page.html                 # frames into page-shots/ next to the page
    page-shot --at 1s,4s page.html      # an animation: frames at several moments
    page-shot --element '#noticed article.note' --out shots page.html
                                        # each matching element whole, 1536×860 at 1.25 only:
                                        # <id>.png (el-<n>.png without an id), paths in stdout
                                        # a page with a dark theme gives the same frames in it: -dark
    page-shot --polished 0 --by NAME page.html
                                        # record that polishing the page found 0 faults and say
                                        # whether the next delivery can skip polishing

`--polished` appends date, page, faults and name, tab-separated, to a journal. After `skip-after` results in
a row without faults every other delivery of the page can go unpolished, until polishing finds a fault
again. Both settings are required, in `$XDG_CONFIG_HOME/akit/polish` (`~/.config/akit/polish`):

    journal=~/polish.tsv
    skip-after=5

## page-upd

Compares direct child elements of `main` with a previous HTML snapshot, ignoring `data-upd` while
comparing normalized markup. Changed or new blocks receive the current local time, except a block
already stamped since the snapshot. Source formatting and all bytes outside the changed opening tag are preserved. `--column` accepts a tag, `#id` or
`.class`. If the snapshot argument is omitted, `--artifacts DIR/ID` selects the lexically latest
HTML snapshot under that page's artifact directory.

The stripes beside the stamped blocks are drawn by a script of the page, `updates.js`, from a call of `Updates.watch` on.
When the page has `data-upd` and lacks either, the stamps are written, but the exit code is 1 and the line to insert is
printed. The script may also be inline. Not checked: whether the file is there and
whether it runs before the call; any `Updates.watch` in a script counts as the call, except in a line that is a comment.

    page-upd page.html snapshot.html
    page-upd --column .content --artifacts ~/.claude/artifacts/ID page.html

## prior

Has this come up before, and what do we already have: one search over the instructions, what the user has said (rules
and decisions, word for word), the user's replies, the mechanism cards, the nightly review's probes and
queues, before asking the user or building a new mechanism. Rules the review removed are found in its
archive with the reason and the removed text, so they can be brought back. Words are case-insensitive regular
expressions, any of them matches. A quoted argument of five words or more is searched as one phrase; if no section has
the whole phrase, `prior` searches its words and says so in the first line. The whole answer fits in one tool reply of
an agent: every section has its own cap and names what it left out by number, and of a long line it shows the start
and the part around the rarest word found in it. The instructions
come first, for only they are in force. A past answer gives a fact, a preference or the answer to the same question,
never a permission to act: each is marked so and printed with the agent's question it answers, or with a note that no
question is seen there. A past answer takes one line: the date, the
place, the `tl` link and a mark if it was withdrawn, then the text and the question, so an answer cut by `head` or
`cut` keeps the records and their links. `--full` prints more of every section and whole
lines, for programs and for what was left out. In the user's words and in the instructions a rare word of the query
weighs more than a common one. Reads the author's setup under `~/.claude`; the nightly review's programs (`inventory`
to refresh stale cards, `daydigest` to append replies) are called by path in `~/.claude/improve/bin`.

    prior компак compact 'окн[оа] сжатия'

## sub

Exact-text replace with an expected match count, all or nothing: if any edit finds a different
number of matches, no file changes and the answer names the mismatch (counts, line numbers, or a
near-miss that differs only in indentation). Literal `\n` and `\t` in OLD are taken as typed; when the text is in
the file with real line breaks and tabs, the answer says so and names the line. When OLD is not in the file but one place is
much like it, the refusal shows the lines of that place from the first one that differs. Replacements preserve extended attributes (including ACLs)
and ownership; files with hard links are refused because replacing them would break those links. Several `sub`
at once in one folder go one after another, each reading what the one before it wrote: they take a lock (`flock`)
on the folder, and if another program holds it, write without it after 5 seconds. A file changed
after it was read is refused, not overwritten. If one of
several files cannot be replaced, the others get their old text back, except one that another program has changed
since: it is left and named; only `kill -9` or a power cut in
the middle can leave some files replaced and a temp file `.NAME.sub-*`. Exit 0
written, 1 mismatch, 2 usage/IO error.

    sub OLD NEW FILE... [-n N]         # exactly N matches across all FILEs (default 1)
    sub '' NEW FILE                    # create FILE if it is missing or empty
    sub [--dry-run] <<'EOF'            # many edits, files and lines in one call
    path/to/file.go
    <<<<<<< SEARCH
    old text
    =======
    new text
    >>>>>>> REPLACE
    EOF

    sub path/to/file.go <<'EOF'        # every block edits this file, no path line needed

`<<<<<<< SEARCH 3` expects 3 matches. Blocks apply in order; a path line sets the file for the
blocks after it, and any other text outside a block is an error. With a FILE argument a path line may only repeat that file (`./a.go` for
`a.go` is fine), another path is an error. `sub -h` prints the full format.

## mut

Runs Go tests against each exact-text mutation in isolation and reports whether the mutant was killed or survived. A mutant that hits the memory ceiling of `graft exec --heavy` counts as killed; tests that fail with the mutant and without it, a build error, no test run or every test skipped are an error, and a survivor names the tests skipped beside it. A survivor is not run without the mutant: its tests may have been red and the mutant repaired them. A run that was stopped from outside (a signal, memory taken by other work) is an error too: its failed tests say nothing of the mutant.

mut never writes the file it mutates. The tests get a copy with the mutant, mounted over the file in a mount namespace of their own, so `go build`, a test that reads the file as data and any process they start see the mutant, while a commit, another build or a second mut in the same tree see the file as it is. This needs Linux with unprivileged user namespaces, `unshare` and `mount`. If an editor or git replaces the file during the run, the mount is gone and that mutant is an error.

In the namespace the mounted file can be written but not deleted, renamed or replaced, and files of root belong to nobody, so `sudo`, `ssh` and rootless `podman` fail. The run without the mutant has the same mount, so a test that needs any of these is an error, not a killed mutant. What a service outside runs for a test (a container, `systemd-run` without `--scope`) reads the file without the mutant, and so does a test that opens another hard link of the file.

    mut OLD NEW FILE -- <go test arguments>
    mut [-F SPEC] -- <go test arguments>
    mut --test-db -F SPEC -- -run TestStore ./store   # tests on the database of the graft test_db section
    SAMPLE_VAR=1 mut --env SAMPLE_VAR OLD NEW FILE -- ./...   # tests read SAMPLE_VAR
    mut --local OLD NEW FILE -- ./...   # tests need this machine

All mutants of one call, also a single one, run under one admission of the heavy queue: mut starts itself through `graft exec --heavy`, and that inner mut runs the mutants one after another. Mutants it has not started within 10 minutes queue again. The group goes to the other machine if graft (from its v2.176.0) names `mut` in `remote_heavy.programs` and both machines have the same mut; otherwise it stays here. A group that does not start is an error. graft repeats a group here if its tests write into the tree, so run such tests with `--local`. A mutant may change a migration too: with graft from v2.179.0 each test run brings the test database to the schema of its tree on either machine.

Tests that need the project test database run with `--test-db`: the runs then go through `graft exec --heavy --test-db`, which raises that database and passes its DSN to `go test`.

A heavy run can move to another machine, which gets only the variables named with graft's `--env`; `mut --env NAME` (repeatable) passes each name on, so a test that reads the variable runs there as it does here.

Only tests that need this machine (its files, sockets, services) run with `--local`: the runs are `graft exec --heavy --local` and stay here. `--past-load REASON` passes the authorization to go past the CPU load limits of the heavy queue on to `graft exec --heavy` for the whole group; it has no effect on a run that moved to another machine, so add `--local`. A reason that is blank or starts with `-` is a usage error.

## secrets

`secrets` searches and checks the Markdown secrets registry at `$HOME/secrets/LEDGER.md` by default; `--root DIR` selects an alternate registry root and may follow subcommand arguments.

    secrets find WORD [--root DIR]
    secrets add FILE… --section NAME [--what TEXT] [--from SOURCE] [--where LOCATION] [--status STATUS] [--root DIR]
    secrets check [--root DIR]

The table columns are `Место | Что | Откуда | Проверка | Где ещё | Статус`. `add` accepts only files under the root; relative file paths start at the current directory. It sets file and parent directory modes to 600 and 700, then adds a row with status `рабочий` (or the `--status` value, such as `отозван`) without printing file contents. `--section` must name an existing `## ` heading exactly; when a supplied name is unknown, `add` writes nothing, exits 1 and lists the three closest headings. If `--section` is absent or empty, `add` reports that it is required. A new section starts as a heading and table header written into `LEDGER.md` by hand. Empty or omitted `--what`, `--from`, and `--where` values are written as empty cells and reported as findings after the row is written. It computes a file hash, certificate serial and expiry, or private key public key hash. Encrypted keys retain the file hash and are marked as encrypted. A certificate and key in one file are checked as a pair; a CA certificate can be added alongside a separate matching key and client certificate. `find` searches every row case insensitively, including `инвентаризация`. `check` reports files without rows, rows without files, overly broad permissions, unreadable files and directories, and certificates expiring within 30 days. A registry containing a lone CR line ending is rejected with the offending line number.

## tk

`tk new` and `tk set` can link tickets with repeatable `--blocks` flags; `tk set --unblocks` removes a link. A ticket that blocks other work inherits at least its priority, so work hidden by queue gates can rise with the ticket it blocks. Links can point across projects under `$HOME/git` and `$HOME/work` using `git/PROJECT/SLUG` or `work/PROJECT/SLUG`.
A root ticket is named `home/SLUG`, `git/SLUG` or `work/SLUG`. A ticket of another project is named after it: `NAME/SLUG`, `git/NAME/SLUG` or
`work/NAME/SLUG`.

Repository task files live in `docs/tasks/`. `tk done` and `tk reject` move the tickets of the same project
closed more than 35 days ago to `docs/tasks-archive/`; `tk archive` does it at once and for a shorter age.
Where `docs/tasks/` is an ignored directory, not a symlink, ignore `docs/tasks-archive/` too.

    tk new fix-login --prio HIGH --title 'Fix login' --by agent
    tk plan fix-login --add 'tests: go test ./...'
    tk plan fix-login --add 'accept: ./accept.sh' --required   # tk skip refuses it
    tk check fix-login                  # run plan checks without closing
    tk skip fix-login tests --why 'covered by another check'
    tk ls                              # open tickets, oldest first
    tk start fix-login --by agent
    tk release fix-login --why 'The assigned session ended' --by any-worker
    tk set fix-login --title 'Repair login' --back requester
    tk wait fix-login --until '2026-10-28 09:00' --by agent
    tk review fix-login --by reviewer
    tk done fix-login --check 'graft gate' --by reviewer
    tk archive                         # closed tickets older than 14 days
    tk archive --root DIR              # archive tasks in DIR and its first-level repositories
    tk checks --since 7d               # what the draft checks answered

In a linked worktree of a repository whose main tree ignores `docs/tasks/`, `tk` uses the main tree's
`docs/tasks/`, so every branch sees the same tickets; plan checks and glint still run in the current
worktree. Where `docs/tasks/` is not ignored, each worktree keeps its own tickets, as do worktrees
of a bare repository or of a submodule. The whole directory is meant to be ignored: a negated
pattern that lets some ticket files back into git is not honoured.

`docs/tasks` may also be a symlink into a separate task store (ignore it as `/docs/tasks`, without
the trailing slash: git treats a symlink as a file). Worktrees then use the main tree's link, and
`tk archive` moves closed tickets to `docs/tasks/archive/` inside the store instead of
`docs/tasks-archive/` in the repository.

A project listed in `~/.config/queue/frozen` (one per line: absolute or `~/` path, who, date, why, tab-separated; `#` starts a comment) is worked on only by its running master, its session in `~/.config/cl/names.tsv` or, without a line there, `<folder>-master` in lower case for a folder right in `~/git` or `~/work`: for any other session `tk next` gives no work and `tk start` refuses with the reason from the file. `tk new`, `tk ls` and `tk note` work as usual, so tickets accumulate. The identity is the session itself, not `--by`.

Queue gates close only the start of new work: a ticket the agent already took and a wait that came due stay visible to `tk next` under a closed pair and under an unreadable gate file, after CRIT and HIGH and ahead of new work. Within a priority group, an open local blocker comes before its blocked ticket; tickets blocked by a foreign project or an external transfer reference follow unblocked tickets in that group.
`tk done` ends with a `следующий:` line when the queue has a ticket: the one `tk next` would give the
ticket's executor. If the current root is none of that executor's folders, by `~/.config/cl/names.tsv`
or by the name `<folder>-master` in `~/git` and `~/work`, the hint uses the queue of its own project; `--doer` names the executor first.

In projects under `$HOME/git` or `$HOME/work`, `tk next` can read an executable `.tk-next-source`
in the projects root. It receives the project directory name and prints a JSON array of tickets with
`key`, `title`, `status`, `prio` and `url`, and optionally `"started": true` for work already begun
there, which the queue gates treat as a ticket in progress; it has a five second limit, and a failed source leaves
local tickets available with a warning. `tk external --json` prints that whole list for an outside
reader, without gates and local tickets: `[]` when the project has no source, a nonzero code and
nothing on stdout when the source fails; `can_take` on each record says whether `tk next` would show
it to the project's master under the current gate and frozen list. `tk new --to NAME` resolves names in either projects root
and reports an error if both contain that name; a path that ends in the `docs` folder of a project means that
project, and a project of its own named `docs` is a repository or has its own `docs/tasks`. When creating tickets in an eligible repository,
`tk new` links `docs/tasks` to the shared `tasks/PROJECT` store and records the ignore rule in the
repository's exclude file when needed.

`tk new` and `tk start` name the next step on stderr; stdout stays what scripts read.

A draft can be judged before it becomes work. `$XDG_CONFIG_HOME/akit/draft-check.json` (by default under `~/.config`) names the command:
`{"command": ["~/bin/judge"], "roots": ["~/git"], "since": "2026-01-01T00:00:00Z", "timeout": "5m"}`. `roots` are compared with the real
path of the ticket folder; tickets created before `since` are left alone by `tk start`. Without the file nothing is checked, and a broken one gives a warning. The command gets
`{"project", "slug", "title", "text", "previous": {"draft", "remarks"}}` on standard input and prints
`{"verdict": "publish|fix|question|fix+question", "summary", "remarks": [{"kind": "fix|question", "reason", "place", "text", "source", "replacement", "options", "recommendation", "to": "master|admin|user|mgmt", "blocks"}], "model"}`;
`previous` comes only with a draft it has returned before. On `fix` `tk new` creates nothing, `tk start` and `tk transfer` refuse, with exit code 5 and the remarks on stderr;
the draft of `tk new` stays in `$XDG_STATE_HOME/tk/drafts`, one file for each text, for 30 days, and `--text` with that file corrects it in place; an edit of anything the command has seen calls for a new check. A question goes to the journal: `tk start` repeats it and `tk transfer` refuses until a note that begins with `ответ:`.
`--despite 'NAME: WHY'` goes on with a returned draft by the decision of NAME, who is neither the author of the ticket nor, at `tk start`, the caller, unless the caller is the master of the project. A command that fails, prints something else or exceeds the timeout
does not hold the work, nor does a draft that cannot be saved: the journal gets `не проверена` with the reason. CRIT tickets go first and are checked after; journals, empty stubs and calls outside a session are not checked.
A tk stopped while it waits for the answer is not a failed check: `tk new` still leaves the ticket, `tk start` and `tk transfer` do nothing. The next `tk start` of the same statement sends the same request, so a command that works on in a session of its own can give its answer then.
`tk start` checks a ticket not yet begun when its statement has no verdict: every section but the plan and the journal counts. `tk checks [--since 7d] [--json]` counts the answers, the questions by
recipient, the decisions against the check, the tickets that went without one and the time of an answer.

Use `tk new --journal` or `tk set ID --journal` to mark a journal ticket; it stays out of `tk next`
until a wait deadline is due or a ticket named by its wait condition or blocker is closed. Queue gates use `open_by_root` in `gate.json`, keyed by absolute project
roots; `crit_only` maps such a root to a reason (a day off, say) and closes all new work there but
CRIT and question tickets (slug `q-…`); `tk next` names the reason when the queue is empty. `tk transfer ID --estimate TIME [--parent KEY]` passes the project name, ticket filename stem, parent
key (empty without the flag) and time estimate as arguments to the executable `.tk-transfer` in the parent of the project under
`$HOME/git` or `$HOME/work`. Its standard input is the ticket text for people: the title, the sections above the journal and the journal notes that neither a service nor a master of the project wrote. The command prints a JSON object with `key` and `url`, and may include an optional string `hint`. `tk transfer` prints a valid hint on its own line after the transfer confirmation; invalid hints are ignored and long hints are shortened. The command must make repeated transfers with the same stem idempotent; if tk stops after the transfer command ran,
the operator must decide whether to retry.

`tk new` starts a ticket with `Что сделать`, `Приёмка` and `Журнал` sections. The optional
`## План` section lists `- name: command` checks; `tk plan` adds checks, `tk skip` records a reason,
`tk check` runs them, and `tk done` runs every unskipped check before closing. Each check gets 8 minutes
by default (a project gate may wait in the heavy-task queue), `--timeout D` sets another limit for that run. A check added with
`--required` first checks the command with `/bin/bash --norc --noprofile -n -c COMMAND`; a syntax error refuses the add with exit 2 and Bash's diagnostic, without running the command. A required command cannot be skipped: `tk skip` refuses it with exit 2, a skip line written into the
journal by hand does not count, and `tk done` refuses a ticket whose plan no longer has it (the
section removed or renamed included) or runs another command under its name. The journal line
`добавлен обязательный пункт NAME: COMMAND` marks it wherever it stands in the ticket, so editing the
journal headings or line breaks around it does not drop it. The line pins the command: `tk plan --add`
of that name with another command is refused (exit 2), with the same command it brings a removed item
back. `tk plan ID --repin 'NAME: COMMAND' [--why TEXT]` can replace a required command from a different current session. The current executor, anyone recorded as an executor in an earlier `в работе` or `на проверке` entry, and every earlier pin or repin author are refused, regardless of `--by`. Omitting `--why` warns and records `без причины`; otherwise the journal records the supplied reason, along with the session and old and new commands. Bash checks the new command's syntax without running it. `tk skip`, `tk unskip`, `tk reject` and `tk release` also accept an omitted `--why` with a warning.
Lines that disagree on the command, or a record of the add that does not stand as a journal line
of its own (glued to the line before by any character, an invisible character in front) — only a hand
edit makes them — leave the item invalid, so `tk done` refuses. Text tk writes into a ticket (note,
`--add`, `--why`, `--check`, `--title`, `--until`) must be one line: no control character but a tab, no
Unicode line or paragraph separator.
Each check runs in
`/bin/bash --norc --noprofile -c` from the repository root, without `BASH_ENV`, `ENV`, `BASH_FUNC_*`, `SHELLOPTS`,
`BASHOPTS`, `LD_*`, `MALLOC_*` and the other variables glibc drops for setuid programs (`GCONV_PATH`, `LOCPATH`, …; `TMPDIR`
stays) from the caller's environment (what changes bash itself; the
programs a check calls are found by the caller's `PATH`), within the limit above (8 minutes, or `--timeout`); processes it leaves in its process group are killed. A `## План` section
can also be supplied with `--text` to `tk new` or `tk set`; set replaces only supplied sections and keeps other sections and the journal. The file can be a copy of a ticket: its header is not written, stderr names the fields that differ from the ticket and repeats their lines, and other header lines go to `Что сделать` unless the ticket has them in its header. A `## ` line inside a closed ``` or ~~~ block is text, not a section; a block left open that would hide a heading is refused with the number of its line. A heading inside a closed block is named on stderr, and so is the text that `set` erases when the ticket has the section twice. `tk start` requires a nonempty `Приёмка` or `Чем проверить` section; a missing section also blocks start, except for journal tickets. A `## Вход` section (context: request source and facts) goes
before `Что сделать` and is omitted when absent.

Ticket IDs accept the slug, the full file name, or the file name without `.md`. When a ticket is not
found, the refusal names the tickets with that name in other projects and in the archives, with the file and the
reference to use. Outside a Git
repository, `tk` uses the nearest `docs/tasks/` up to `$HOME`; `new` creates it in the current
directory when none exists. `tk ls --all` includes closed tickets; `--status STATUS` filters by
status, `--by NAME` filters by executor (or opening actor on older tickets), and `--due` lists
waiting tickets whose deadline has passed, plus older waits without a readable date that need one: the time at the start of `--until` (`2026-10-28 09:00`, `2026-10-28T09:00`,
`28.10 09:00`, a date, RFC3339; `UTC` after it means UTC), any text after it is a note. A clock time without a date
gets today's date when written. A new `tk wait` needs a readable date or time at the start. A wait for its own queue or after its own ticket prints a finding and is recorded; `tk set ID --blocks X` can express a dependency. An older undated condition stays visible in `tk ls --due` with `требует даты`; `tk next` gives a wait whose date has come, or whose every blocker and every named ticket it finds has a closing journal entry later than the wait entry; it names what fired (`сработало: закрыт X`, the list `triggered_by` with `--json`) and, unless the wait is a date alone, says that the rest of the condition is not checked. Empty acceptance sections are marked `no-check`.
When `.glint.yaml` exists at the task base, `tk done` checks all glint severities; findings block
completion unless `--glint-debt SLUG` links them to an open ticket. That covers medium and low ones: a high or
critical finding needs an open ticket of its own, which has the line the refusal prints in its text, not in its
journal. A ticket covers one finding, and the ticket being closed covers none. With a root `.glint-baseline`,
that option reports new findings and records their count while allowing completion; create the list
with `glint check . -s low --write-baseline .glint-baseline`.
`tk ls --root DIR` lists tasks for DIR and its first-level repositories, skipping linked worktrees;
`--slug PREFIX` filters by a case-insensitive slug prefix, and `--json` emits the filtered list with
completion details; a waiting ticket whose deadline parses has it in `due` (RFC3339), the same time `--due` compares. `can_take` on each row is whether `tk next` would give the ticket to its project's master, decided by the same code; filters do not change it, and where that cannot be worked out it is false with the reason on stderr. `started` tells whether the journal has a dated record that put the ticket in work. `next_rank` is the ticket's one-based place in the `tk next` order for `--by`, or for the project master when `--by` is omitted; tickets `tk next` cannot return have no `next_rank`. Records of an external source (`.tk-next-source`) are not ranked, so `tk next` may give one of them before rank 1. `actors` maps each journal author to the time of their last record (`YYYY-MM-DD HH:MM`), so a watcher sees a ticket still worked while it stays open. `tk archive --root DIR` archives each repository's tasks to its own
`docs/tasks-archive/` and prints paths relative to DIR. Completion journal entries record the
checker session when it differs from `--by` (`checker_session` in JSON): a fresh sub-agent runs in its
parent's session, so the session alone does not tell a self-check apart. `tk done --by` names the checker (a fresh sub-agent or worker); use `--doer` for the executor of an older ticket. `tk done` warns when the check runs in the executor's session and counts only as a check by a fresh sub-agent or a worker. Empty `Приёмка`/`Чем проверить` and a missing `--check` each produce a warning but do not block closing; `tk lint` reports empty acceptance and a completed ticket without a journal check. `--check` is optional. `tk release` returns an in-progress or waiting ticket to the open queue and clears its executor and its wait; it warns when used from another status, and refuses to change a closed ticket.
`tk signal CLASS --note TEXT [--text FILE|- --title TEXT …]` is for watchers and scheduled scripts: one trouble has one open ticket. The tickets of a class are `CLASS`
and `CLASS-NUMBER`, such as `CLASS-2` or `CLASS-20261126-0523`. The open one gets the note; when there is none, a new one is created from `--text` under a free name, also when
the last one was closed today. It prints one line, the outcome first: `created SLUG PATH`, `noted SLUG PATH`, `tracked SLUG PATH` (open, but the file is under git: nothing is
written, so that no uncommitted edit stays in the main tree, and the caller brings the note to the master another way) or `none [SLUG PATH]` (none is open and there was no
`--text`; the last closed one is named). So a call without `--text` shows, before a ticket is created, whether the trouble was dealt with already.
`tk model ID MODEL --word SESSION:LINE [--id MODEL_ID]` lets the work on one open ticket run on a model outside the approved list, by the word of the user.
The line of the transcript must be the user's own (typed, queued or an answer in a question window) in a Claude Code session; the words of an agent, a letter
of another session, tool output, a sub-agent and a Codex transcript are refused with exit 1, and so is a line with nothing but text the user pasted.
Beside typed words the pasted lines go into the journal with `[вставка]` before each. `tk` does not judge whether the words allow the model: it prints them
with the end of the agent's message before them and puts both into the journal, secrets hidden. The grant is a header line `Модель: …`, one per model, always in the ticket of the main tree, so it outlives the worktree.
`tk show ID` prints the ticket path and full text with lines over 150 characters wrapped at spaces (the file keeps them whole), or
structured details with `--json`. Use `--section NAME` (repeatable) for selected sections, `--head` for the ticket header and status, or `--tail N` for the header, sections and last N journal entries, each with its continuation lines (`--tail 0` prints the whole journal). Tickets over 20 KiB default to the header, sections and last 30 journal entries, followed by the count of entries left out and a command to print the full journal. `tk note ID TEXT` appends a journal entry without changing status.
`tk lint` checks ticket names, statuses, acceptance sections, and independent completion checks;
`--root DIR` scans DIR and its first-level repositories. Without `--by`, actor commands use the
current session name when it can be read from the process cgroup. `tk -h` lists commands and flags.

## tl

Session transcripts for an agent, briefly: a time/role window of one session or a search across
all projects. Reads Claude Code transcripts, their subagents and codex rollouts. Each event line carries a reference
`id:line`; `tl id:line` prints that event in full. Exit 0 events found, 1 none (for a REF also a line without an event),
2 usage, no such session or a refusal of the database, 3 too few events for `--q`, 4 read or write error.

`tl` queries the ClickHouse tables populated by `tlfeed`. It reports the freshness of each answer
and refuses a request with a reason if the database is unavailable, stale or missing required data.
For a live Claude session, a REF with its full UUID can also read lines beyond the loaded boundary
of its latest transcript. Use the line numbers printed by `tl`.

Version 2 removes `TL_BACKEND`. The old values `db` and `db-only` produce a warning. Other nonempty values fail with exit 2.
Live names select the newest available indexed copy, even when a newer unindexed copy exists. A live transcript on disk that is not loaded counts as missing: other references in the same query still answer, and the query exits 2.
`--subagents` skips deleted children while the parent file exists. If the parent and all indexed children are gone, it shows stored children even when new unindexed children exist.

    tl backend --since 12:00               # the conversation of a live session since noon
    tl --all --role user,ask --grep wfor   # what the human said about wfor, last 7 days
    tl backend --role all --grep wfor --around 300  # 300 characters on each side of every match, not the event's start
    tl --all --since 75d --role cmd --grep '^Agent ' --json  # calls of one tool: --grep sees the name of the tool before the text; --json prints whole lines
    tl --all --raw '"isSidechain":true'    # records marked as subagent events: for JSON fields --grep does not see
    tl backend --subagents                 # this session and its subagents
    tl 1a2b3c4d:7759                       # one event in full
    tl --all --since 1d --usage            # tokens and API cost per session, TSV
    tl --all --since 24h --wait 'tk done' --q 95  # 95th percentile wait for output, ms
    tl --open-questions backend            # agent questions and reply status

Roles: `user` typed by the human, `ask` answers in a question dialog, `peer` messages from other
sessions, `agent`, `think` the agent's thinking, `cmd` tool calls, `out` tool output, `attach`
Claude Code attachments (hooks, diagnostics), `note` notices, compaction, briefs and program
prompts. `assistant` and `tool`, as jsonl names them, mean `agent` and `cmd`. `tl -h` prints
all flags.

The `--usage` summary names the transcripts it read. Runs that write no transcript, such as
`claude -p --no-session-persistence`, are not counted, and `--codex` and `--codex-ext` include
token counts from Codex rollouts.
The percent of a subscription week takes its rate from `~/.config/akit/rates.tsv`. A provider that
charges its models by prices of its own, as ChatGPT does, has their weights in `weights.tsv` beside it:
`valid_from`, `provider`, `model` (an exact id, `*` for the rest), `week_pct_per_usd`, `rough`.
`price --model ID` converts by the same weights.

`tl restore SESSION` writes a transcript that is gone from disk back from the database, byte for byte, so that the
session can be resumed: a session with its tool results, subagents and their metadata, a subagent, or a codex
rollout. It writes nothing over a transcript in place or a file with other content. `--to DIR` writes the tree below
DIR, `--list` only prints path, size and sha256. Exit 0 done, 2 usage or no such session, 4 refused, no answer of the
database, a read or write error. `tlfeed` stores the tool results and the metadata beside the transcripts, up to
256 MiB a file; `blobs_left` in its state file counts those still to be stored. With `tlfeed --cut-images 168h`,
images that tools returned, and all images of Codex tasks of `worker`, those attached to the task too, are cut out of
transcripts a week after their last write, once they are gone from disk: the restored file then has the same size, and
small pictures that say so in place of those images. Images of the user stay.
A line longer than 256 MiB, a message with hundreds of pictures, is stored without the pictures and other files inside
it, or as a record of its length when it is too long without them too; `cut_lines` in the state file counts such lines,
`tl` says so in a call about the transcript, and a restored file differs from the original there.
`unread` in the state file lists the transcripts that are there and could not be read at the last look: `lag_bytes` does
not count them, so `tl`, `prior` and `user-word` tell of them after the freshness line, and the answer may lack their newest lines.
It is null until a run has looked at every file, and the three say that the answer may be incomplete then too.

    tl restore 1a2b3c4d --list             # what the database holds of it
    tl restore 1a2b3c4d                    # back to where it was

`tl traces ID...` prints JSON for a program that removes a session: its temporary folders, each with a mark whether it
may go with the session and who else is in it, the folders with Codex rollouts, and the registry of sessions with
`alive`, `dead` or `unknown`. It reads files only and keeps what
it has read of live sessions in `~/.local/state/akit/named-scratchpads.json`. What could not be read is in `errors`, and the exit code is then 4.
The same answers in Go: `session.NamedScratchpads`, `ScratchpadFolders`, `ScratchpadRoots` and `Registry.Liveness`,
`transcript.CodexFolders`.

`--open-questions SESSION` prints one row for each question sentence, with its time, `открыт` or
`закрыт` status, the time of the first user reply for a closed question, an excerpt ending at `?`,
and a link to the event. Questions are sentences with `?` in the last prose paragraph of a main-session
agent message, and the `question` fields of `AskUserQuestion` calls. A declined or unshown
`AskUserQuestion` window is skipped. Human messages typed or queued in the session and answers in an
`AskUserQuestion` dialog count as replies; the first one after the question in file order closes it.
Tool output, messages from other sessions, reminder-only messages and subagent messages do not count.
Question marks that are part of URLs, code and quoted text are ignored. Fenced code blocks are skipped, including
blank lines inside them; if a message ends with a code block, the prose paragraph before it is the last
paragraph. An empty list is successful (exit 0). This is a hint about the conversation, not a restriction
on what to do next.

Large `--wait` and `--wait-all` queries use graft's heavy queue. Smaller ones run immediately.

All output, `--raw` included, has secret values masked as `[скрыто:KIND len=N #TAG]`: `N` is the
hidden value's length in characters and `TAG` a keyed hash of it: equal values get the same `TAG`
across `tl` calls, different ones rarely share it (24 bits), and the value itself is not shown. The key is created on the
first run in `$XDG_STATE_HOME/akit/mask-key` (`~/.local/state/akit/mask-key` when unset); without it
markers carry the kind only and stderr says why. The mask also hides some names that look like keys,
such as long `pk_test_…` identifiers: `N` tells whether it may be the name you expect, and the same
`TAG` elsewhere shows where the same text recurs.

`--wait PROG [SUB]` prints the nearest-rank percentile of milliseconds from a shell command call to
its output; calls without output, background Bash calls, and commands that also run unrelated programs
are excluded. The default percentile is 50; `--q` accepts 1–99. Fewer matching events than the
percentile needs (3 for `--q` 50 and below, 20 above) returns exit 3 with the count in stderr and no
stdout. For each transcript, `tl` checks the loader’s wait records (`wait_calls`) against the stored
events and lines. If the records lack commands, outputs or Codex completions, `tl` parses the stored lines.

## user-word

The user's own words from another session's transcript around a fragment: the end of the agent's
reply before it (what the user answered), the line itself and the user's next lines within N
minutes. Lines typed or queued by the human and answers in a question dialog count. Exit 0 found,
1 not found, 2 usage/IO error. `--brief` finds linked fragments and dated user
quotes in a brief, showing each matching line with its agent reply and up to 20
later user lines from the same session through the brief time. Without `--until`,
the brief file's modification time is used. A dated quote is
`пользователь DD.MM [HH:MM[:SS]] …: «quote»`: the first quote after the colon,
which may start on the next line in the same paragraph. A comma after the marker
word is accepted, as are one digit for the day or month, any case and grammatical
form of “пользователь”, and an approximate clock such as `~15:43`. Approximate
times search within 15 minutes; exact times search within two minutes. A zone
may follow the date or clock: `CET` and `CEST` mean UTC offsets +1 and +2;
`UTC`, `GMT`, and `Z` mean UTC, with an offset such as `UTC+3` or `GMT-2:30`;
all forms accept any case, optional parentheses and trailing punctuation. A zone
without a clock sets the timezone for the whole day. A clock followed by a zone
uses it. After a clock, `мск`, `по Москве` and common uppercase abbreviations
(`MSK`, `EST`) are refused as an unknown zone. Anything else, `Europe/Berlin`
too, is ignored and the quote is searched in the default timezone. For a marker
without a clock, not found says when its day has no transcript records. A year after the day (`31.10.2025` or `31.10.25`) is
used; two-digit years follow Go's 00–68 = 2000–2068 and 69–99 = 1969–1999 rule.
Several consecutive quotes after one marker are checked separately. The quote
matches whole words; `…` and `[…]` mark omitted text between ordered pieces. More
than one user line on the marker day, the same text at different times included,
is shown as ambiguous. Without a clock, the whole marked day is searched.
A transcript reference is written as a `user-word` call: it counts only when its
path starts with `/` or `~/`, ends in `.jsonl`, and is followed by a fragment in single or double quotes; several lines
with the fragment give the last one and a note. `~` expands only at the start of
`~/`.

A quote that the date rules do not recognize is checked by its `tl` reference:
`«quote» (tl SESSION:LINE)`, also with a date or other words in the parentheses, or
with the reference first: `(tl SESSION:LINE): «quote»`. Next to a reference „…“, “…” and
"…" are quotes too. The quote must be in that line, in the user's typed words or in the
answer of a question dialog. A reference may name several lines: `SESSION:2, 4`,
`SESSION:2-4`, `SESSION:2..4`, `SESSION:2, SESSION:4`. The quote is then in one of them, or
its parts between `…` are, in order: words that run from one line into the next without
`…` are not found. If the line belongs to
someone else (an agent, another session, a command, a sub-agent or Codex transcript), a
quote the brief calls the user's words is not found, with whose words they are, and any
other quote is not counted. The agent's question beside the user's answer
(`на вопрос «Q» ответил «A» (tl …)`) is not checked. Quotes with a reference that were
not checked, these and any whose reference stands elsewhere in the sentence, are named on
stderr by their lines in the brief; the exit code does not depend on them. `--count` reads no transcripts and
counts every quote with a reference, so it may be greater than the number of `== N.`
blocks.

A marker without a quote, an impossible date, an empty quote, or a
`user-word …jsonl` reference in another form is reported as not found, not skipped.

A long text the user pasted into a message stands there between `<pasted_content>` tags, and
its author may be anyone: an agent, a colleague or the user. A fragment that is only
in such text, or runs over its edge, is marked in every form of the command, `--search` too:

    pasted: whole or in part in text the user pasted; its author is unknown

It does not confirm the user's words, and it is no error of the brief: the last line of
`--brief` counts it neither as found nor as not found, stderr says how many such quotes there
are, and the exit code is that of a found one. A line where the user typed the fragment goes
before a line where it was pasted, even a later one; `--search` lists both and marks the second.

    user-word ~/.claude/projects/-home-x/1a2b3c4d-….jsonl 'да, делай' [MINUTES]
    user-word --search 'да, делай' [--since 2026-10-24] [--project akit]
    user-word --brief task.md [--until '2026-10-31 15:00']

## timeit

Measures a command's median runtime in milliseconds, running it up to five times while the first-run
budget permits. It starts the first run unconditionally; each later run starts only if less than the
budget has elapsed since the first run started. After the first run, the effective budget is the smaller
of `--budget` and `--limit` minus that run's duration, with a floor of zero. Defaults are 45s for the
budget and 60s for the limit, so a slow first run leaves less time for repeats.

The command runs directly, without a shell. Its stdout is discarded and stderr is kept for reporting a
failed run. At most the last 64 KiB of stderr is printed, with a note when its beginning was truncated.
Input is empty unless `--stdin FILE` reopens a regular file for every run. `--ok-exit` accepts a
comma-separated list of successful exit codes; `--fail-on-stderr TEXT` marks a run as failed if stderr
contains the text. A failed run stops the measurement, prints its stderr and run number, and returns
its exit code (1 if that is 0). If the command is killed by a signal, timeit prints
`signal NAME` and exits with 128 plus the signal number. Interrupting timeit with SIGINT, SIGTERM, or
SIGHUP also exits with 128 plus the signal number. Usage, launch and write errors exit 2.

    timeit --runs 5 --budget 45s --limit 60s -- ./bin/reference --case small

`timeit -h` lists all flags and defaults.

## wfor

Wait for conditions in one call, with a timeout, instead of a `while … sleep` loop. The answer
says what was met and when; on timeout, what is still missing and what it looks like now (file
absent, last line of the log, last exit and output of the command). Exit 0 done, 1 not yet,
2 usage error, a failed check or an answer not written.

The default timeout is 30m: an agent whose client wakes it when a background task ends runs `wfor`
as one (not with `&`) and ends its turn. After a timeout the answer says how to go on; with `--new`
it gives `--after N`, so lines written between the calls still count. A line begun before the start
does not count under `--new`, even when it is finished later, and `--after N` counts it among the N. When a
file of up to 256 KB is changed in place, the lines that stay where and what they were do not count
either; a file that was cut or replaced counts whole. So does a log with fewer lines than N: it is a new
one, put there between the calls.

    wfor line '^(ok|FAIL)' test.log                # a line in a log (FILE may not exist yet)
    wfor exit 31337 31338                          # processes ended (zombies count as ended)
    wfor file result.tsv ok 'worker status | grep -q done' --any
    wfor idle                                      # machine calm by graft's rule

Conditions: `file PATH`, `gone PATH`, `line RE FILE`, `exit PID...`, `time T`, `ok CMD`, `idle`. The `ok`
command runs in a process group of its own, killed when it exits and on timeout; a process that leaves the
group (`setsid`, a daemon) is left running, and the timeout still holds. The other conditions are checked
while the command runs. Conditions are checked once per `--every`, 1s by default, and at the deadline: what has
come by then counts, however long `--every` is. `line RE /dev/null` never comes: a pause.
A heavy command after the wait goes as `graft exec --heavy -- CMD`, not `wfor idle && CMD`: graft
waits the same way and keeps the command in its queue. `wfor -h` prints all flags.

## webtext

Text of a web page WebFetch could not open (403, 429, a bot check). Direct GET under the honest
name `akit-webtext/<version>`; on any failure, up to 3 latest Wayback snapshots with status 200. HTML
and PDF (through `pdftotext`) become text in a file; the answer is one line with the source and
the path, or the steps and what to do next. No disguise: no browser user agent, no fingerprint
faking, no proxies. Internal hosts and URLs with tokens never go to Wayback.

    webtext https://example.com/article            # text → ~/.cache/akit/webtext/<hash>.txt
    webtext --json --timeout 45s URL               # for the WebFetch hook
    webtext --no-direct URL                        # the site already answered 429: archive only

Exit 0 text saved, 1 the page could not be opened, 2 usage or write error. `webtext -h` prints all
flags.
