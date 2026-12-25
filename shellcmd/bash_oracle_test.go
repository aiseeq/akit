package shellcmd

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestBashOracle runs the commands the tests of this package are written with in Bash, inside an empty sandbox, and
// fails for a program that started but Calls does not name. It needs Linux with bwrap, takes minutes and runs only
// when asked:
//
//	SHELLCMD_ORACLE=1 go test ./shellcmd -run TestBashOracle -v
//
// Every program there, apart from Bash and the wrappers of oracleTools, is a stub that records its
// name, arguments and, for names starting with r, standard input.

// oracleTools are the real programs of the sandbox: they start other programs, so a stub would replace
// the behavior under test.
var oracleTools = []string{"bash", "timeout", "env", "nice", "xargs", "nohup", "setsid", "stdbuf", "cat"}

// oracleStub finishes with status 0, 1 or alternating ones as /run/world says, and flips the status
// after twelve records, which ends most loops.
const oracleStub = `#!/usr/bin/bash -p
case $- in *p*) ;; *) exit 0 ;; esac # read as a script file, not started as a program
exec 9>>/log/calls
name=${0##*/}
in=
case $name in r*) IFS= read -r -t 1 -d '' in ;; esac
IFS=$'\x1f'
printf '%s\x1e' "$name"$'\x1f'"$in"$'\x1f'"$#"$'\x1f'"$*" >&9
mapfile -d $'\x1e' -t seen </log/calls
read -r world </run/world
n=${#seen[@]}
if ((world)); then echo w1 w2; fi
if ((n > 12)); then exit $((n % 2)); fi
case $world in 0) exit 0 ;; 1) exit 1 ;; esac
exit $((n % 2))
`

// oracleInit is PID 1: it limits resources, runs the command and waits for the jobs it left behind.
const oracleInit = `ulimit -c 0 -f 256 -t 2 -v 400000 -u 60
printf '%s\n' "$2" >/run/world
: >/log/calls
cd /tmp
printf '%s\x1e' "$1" >/run/ready
bash -c "$1" oracle </dev/null >/dev/null 2>&1 &
main=$!
wait $main
exec 8<> <(:)
for ((i = 0; i < 40; i++)); do
	set -- /proc/[0-9]*
	left=0
	for p; do
		[ "$p" = /proc/1 ] && continue
		read -r _ _ state _ 2>/dev/null <"$p/stat" || continue
		[ "$state" = Z ] || left=1
	done
	((left)) || break
	read -r -t 0.02 _ <&8
done
echo
while IFS= read -r -d $'\x1e' l; do printf '%s\x1e' "$l"; done </log/calls
printf done
`

type oracleRun struct {
	name  string
	stdin string
	args  []string
}

type oracle struct {
	bwrap string
	root  string // host directory with bin and lib, the only one the sandbox sees, read-only
}

func newOracle(t *testing.T, names []string) *oracle {
	t.Helper()
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		t.Fatal(err)
	}
	o := &oracle{bwrap: bwrap, root: t.TempDir()}
	for _, dir := range []string{"bin", "lib"} {
		if err := os.Mkdir(filepath.Join(o.root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	copyFile := func(from, to string) {
		data, err := os.ReadFile(from)
		if err == nil {
			err = os.WriteFile(filepath.Join(o.root, to), data, 0o755)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range oracleTools {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		copyFile(path, "bin/"+tool)
		libs, err := exec.Command("ldd", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, lib := range regexp.MustCompile(`/\S+/(\S+)`).FindAllStringSubmatch(string(libs), -1) {
			copyFile(lib[0], "lib/"+lib[1])
		}
	}
	copyFile("/usr/libexec/coreutils/libstdbuf.so", "lib/libstdbuf.so")
	if err := os.WriteFile(filepath.Join(o.root, "bin/stub"), []byte(oracleStub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(o.root, "init"), []byte(oracleInit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bash", filepath.Join(o.root, "bin/sh")); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := os.Symlink("stub", filepath.Join(o.root, "bin", name)); err != nil && !os.IsExist(err) {
			t.Fatal(err)
		}
	}
	o.proveIsolation(t)
	return o
}

// command builds the sandbox: no network, no host files except bin and lib, own process, IPC, UTS and
// user namespaces, no capabilities, bounded temporary directories.
func (o *oracle) command(ctx context.Context, script string, args ...string) *exec.Cmd {
	argv := []string{"--unshare-all", "--unshare-user", "--disable-userns", "--uid", "65534", "--gid", "65534", "--cap-drop", "ALL",
		"--die-with-parent", "--new-session", "--as-pid-1", "--clearenv", "--hostname", "oracle",
		"--ro-bind", filepath.Join(o.root, "bin"), "/usr/bin", "--ro-bind", filepath.Join(o.root, "lib"), "/usr/lib64",
		"--ro-bind", filepath.Join(o.root, "init"), "/init",
		"--ro-bind", filepath.Join(o.root, "lib"), "/usr/libexec/coreutils",
		"--symlink", "usr/bin", "/bin", "--symlink", "usr/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev",
		"--size", "4194304", "--tmpfs", "/tmp", "--size", "1048576", "--tmpfs", "/log", "--size", "1048576", "--tmpfs", "/run",
		"--setenv", "PATH", "/usr/bin", "--setenv", "HOME", "/tmp", "--remount-ro", "/", "--chdir", "/tmp", "/usr/bin/bash"}
	argv = append(argv, script)
	cmd := exec.CommandContext(ctx, o.bwrap, append(argv, args...)...)
	cmd.Env = []string{}
	return cmd
}

func (o *oracle) proveIsolation(t *testing.T) {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "marker")
	if err := os.WriteFile(marker, []byte("host"), 0o600); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(o.root, "init")
	script := `m=$1
shopt -s nullglob dotglob
echo "root:" /*
echo "pids:" /proc/[0-9]*
[ -e /home ] || [ -e "$m" ] || [ -e /etc ] || [ -e /var ] || [ -e /root ] || echo no-host-files
(echo x >"$m") 2>/dev/null || echo no-host-write
(echo x >/usr/bin/new) 2>/dev/null || echo no-bin-write
(echo x >>/init) 2>/dev/null || echo no-init-write
(echo x >/new) 2>/dev/null || echo no-root-write
(exec 3<>/dev/tcp/127.0.0.1/22) 2>/dev/null || echo no-network
while read -r l; do echo "if:${l%%:*}"; done </proc/net/dev
while read -r k v; do [ "$k" = CapEff: ] && echo "caps:$v"; done </proc/self/status
echo "mounts:"; while read -r _ _ _ from to opts _; do echo "$from $to $opts"; done </proc/self/mountinfo
`
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := o.command(ctx, "-c", script, "probe", marker).CombinedOutput()
	text := string(out)
	if err != nil {
		t.Fatalf("sandbox probe: %v\n%s", err, text)
	}
	for _, want := range []string{"no-host-files", "no-host-write", "no-bin-write", "no-init-write", "no-root-write",
		"no-network", "pids: /proc/1\n", "caps:0000000000000000"} {
		if !strings.Contains(text, want) {
			t.Fatalf("sandbox probe has no %q:\n%s", want, text)
		}
	}
	for _, line := range regexp.MustCompile(`(?m)^if:(\w+)$`).FindAllStringSubmatch(text, -1) {
		if line[1] != "lo" {
			t.Fatalf("sandbox sees interface %s", line[1])
		}
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "host" {
		t.Fatalf("sandbox changed the host marker: %q, %v", data, err)
	}
	if data, err := os.ReadFile(probe); err != nil || string(data) != oracleInit {
		t.Fatalf("sandbox changed its init on the host: %v", err)
	}
	t.Logf("sandbox probe:\n%s", text)
}

// run executes command in the sandbox and returns the stub records in start order.
func (o *oracle) run(command string, world int) ([]oracleRun, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := o.command(ctx, "/init", command, fmt.Sprint(world))
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	text, ok := strings.CutSuffix(out.String(), "done")
	if err != nil || !ok {
		return nil, fmt.Errorf("sandbox: %v: %s", err, stderr.String())
	}
	var runs []oracleRun
	for record := range strings.SplitSeq(strings.TrimPrefix(text, "\n"), "\x1e") {
		fields := strings.Split(record, "\x1f")
		if len(fields) < 4 {
			continue
		}
		run := oracleRun{name: fields[0], stdin: fields[1]}
		if fields[2] != "0" {
			run.args = fields[3:]
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// oracleMisses are the programs a command started that its calls do not name, unless they say something is unknown:
// a wrapper the calls pass through is named by them too.
func oracleMisses(command string, runs []oracleRun) []string {
	calls, err := Calls(command)
	if err != nil {
		return nil
	}
	named := make(map[string]bool)
	for _, c := range calls {
		if c.Name == "" || c.ScriptInput || strings.ContainsAny(c.Name, "$`{}*?[") {
			return nil
		}
		named[c.Name] = true
		for _, name := range c.Via {
			named[name] = true
		}
	}
	missed := make(map[string]bool)
	for _, run := range runs {
		if !named[run.name] {
			missed[run.name] = true
		}
	}
	return slices.Sorted(maps.Keys(missed))
}

// oracleForms are the commands written in the tests of this package and the programs they name. The signal builtin
// gets another name, so that its stub runs.
func oracleForms(t *testing.T) ([]string, []string) {
	t.Helper()
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	builtinKill, plain := regexp.MustCompile(`\bkill\b`), regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	names, forms := map[string]bool{"zkill": true}, make(map[string]bool)
	for _, file := range files {
		if file == "bash_oracle_test.go" {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(literal.Value)
			if err != nil || len(text) > 2000 || !strings.ContainsAny(text, " \n") || strings.ContainsAny(text, "\x00\x1e\x1f") {
				return true
			}
			text = builtinKill.ReplaceAllString(text, "zkill")
			calls, _ := Calls(text)
			forms[text] = len(calls) > 0
			for _, c := range calls {
				if plain.MatchString(c.Name) && !IsBashBuiltinOrKeyword(c.Name) && c.Name != "stub" {
					names[c.Name] = true
				}
			}
			return true
		})
	}
	maps.DeleteFunc(forms, func(_ string, runs bool) bool { return !runs })
	return slices.Sorted(maps.Keys(forms)), slices.Sorted(maps.Keys(names))
}

// oracleKnown matches the forms that start a program Calls does not see.
var oracleKnown = regexp.MustCompile(strings.Join([]string{
	`NV=/dev/stdin`,                       // a startup file is not read
	`command (-p )?-["$]`,                 // the program is named "-"
	`^setsid sudo( |$)`,                   // a wrapper under another one has nothing to run
	`local -r D=yy; }; f; read D <<< zk`,  // the name may be readonly, so it keeps its value
	`\(eval 'D=zk'\); \$D x`,              // a name with no value outside the subshell
	`\{ local [DG]=zk; .*\{ \$[DG] x; \}`, // a function sees the locals of the one that calls it
	`coproc \{ D=zk; \}; \$D x`,           // the assignment of a coprocess in a new shell ends with it
	`-C callback`,                         // mapfile runs its callback
}, "|"))

// oracleBranches matches the forms where the status of a stub chooses what runs.
var oracleBranches = regexp.MustCompile(`&&|\|\||!|\b(if|while|until|ERR|errexit|set -e)\b`)

func TestBashOracle(t *testing.T) {
	if os.Getenv("SHELLCMD_ORACLE") == "" {
		t.Skip("SHELLCMD_ORACLE is not set")
	}
	forms, names := oracleForms(t)
	o := newOracle(t, names)
	jobs := make(chan string)
	var mu sync.Mutex
	var wg sync.WaitGroup
	compared, failed := 0, 0
	for range 4 {
		wg.Go(func() {
			for form := range jobs {
				missed := make(map[string]bool)
				ran, broken := false, false
				worlds := 1
				if oracleBranches.MatchString(form) {
					worlds = 3
				}
				for world := range worlds {
					runs, err := o.run(form, world)
					broken = broken || err != nil
					ran = ran || len(runs) > 0
					for _, name := range oracleMisses(form, runs) {
						missed[name] = true
					}
				}
				mu.Lock()
				if ran {
					compared++
				}
				if broken {
					failed++ // the sandbox hit its limits
				}
				if len(missed) > 0 && !oracleKnown.MatchString(form) {
					t.Errorf("%q starts %q", form, slices.Sorted(maps.Keys(missed)))
				}
				mu.Unlock()
			}
		})
	}
	for _, form := range forms {
		jobs <- form
	}
	close(jobs)
	wg.Wait()
	t.Logf("%d of %d commands started a program, the sandbox stopped %d", compared, len(forms), failed)
}
