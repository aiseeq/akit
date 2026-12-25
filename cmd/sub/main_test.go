package main

import (
	"bytes"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/aiseeq/akit/v2/edit"
)

func runSub(t *testing.T, stdin string, args ...string) (code int, out, errOut string) {
	t.Helper()
	opts, err := parseArgs(args)
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	var o, e bytes.Buffer
	code = run(opts, strings.NewReader(stdin), &o, &e)
	return code, o.String(), e.String()
}

func tempFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func content(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestArgsMode(t *testing.T) {
	f := tempFile(t, "a b a\n")
	code, out, errOut := runSub(t, "", "a", "c", f, "-n", "2")
	if code != 0 || content(t, f) != "c b c\n" {
		t.Fatalf("code %d, out %q, err %q, file %q", code, out, errOut, content(t, f))
	}
	if !strings.HasPrefix(out, "sub: 2 replacements in 1 file: ") {
		t.Errorf("out: %q", out)
	}
}

func TestArgsModeMismatch(t *testing.T) {
	f := tempFile(t, "a b a\n")
	code, _, errOut := runSub(t, "", "a", "c", f)
	if code != exitMismatch || content(t, f) != "a b a\n" {
		t.Fatalf("code %d, file %q", code, content(t, f))
	}
	if !strings.Contains(errOut, "nothing changed") || !strings.Contains(errOut, "expected 1, found 2") {
		t.Errorf("err: %q", errOut)
	}
}

func TestEmptyOldCreatesOneFile(t *testing.T) {
	dir := t.TempDir()
	for _, existing := range []bool{false, true} {
		path := filepath.Join(dir, map[bool]string{false: "new.txt", true: "empty.txt"}[existing])
		if existing {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		code, _, errOut := runSub(t, "", "", "package main", path)
		if code != 0 || content(t, path) != "package main" {
			t.Fatalf("existing=%v: code %d, err %q", existing, code, errOut)
		}
	}
	path := filepath.Join(dir, "dry.txt")
	code, _, _ := runSub(t, "", "--dry-run", "", "content", path)
	if code != 0 {
		t.Fatalf("dry run code %d", code)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("dry run created file: %v", err)
	}
}

func TestEmptyOldRefusals(t *testing.T) {
	dir := t.TempDir()
	nonempty := tempFile(t, "occupied")
	linkTarget := filepath.Join(dir, "target")
	if err := os.WriteFile(linkTarget, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(dir, "link")
	if err := os.Symlink(linkTarget, symlink); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"nonempty":       {"", "new", nonempty},
		"directory":      {"", "new", dir},
		"symlink":        {"", "new", symlink},
		"parent missing": {"", "new", filepath.Join(dir, "missing", "file")},
		"multiple files": {"", "new", filepath.Join(dir, "a"), filepath.Join(dir, "b")},
		"count":          {"", "new", filepath.Join(dir, "count"), "-n", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			before := ""
			if args[len(args)-1] == nonempty {
				before = content(t, nonempty)
			}
			code, _, _ := runSub(t, "", args...)
			if code == 0 {
				t.Fatal("invalid create succeeded")
			}
			if name == "nonempty" && content(t, nonempty) != before {
				t.Fatal("nonempty file changed")
			}
		})
	}
}

func TestSpecModeDryRun(t *testing.T) {
	f := tempFile(t, "hello\n")
	spec := f + "\n<<<<<<< SEARCH\nhello\n=======\nbye\n>>>>>>> REPLACE\n"
	code, out, _ := runSub(t, spec, "--dry-run")
	if code != 0 || !strings.HasPrefix(out, "sub: dry run, would make 1 replacement") || content(t, f) != "hello\n" {
		t.Fatalf("code %d, out %q, file %q", code, out, content(t, f))
	}
	code, _, _ = runSub(t, spec)
	if code != 0 || content(t, f) != "bye\n" {
		t.Fatalf("code %d, file %q", code, content(t, f))
	}
}

func TestUsageErrors(t *testing.T) {
	if _, err := parseArgs([]string{"-x"}); err == nil {
		t.Error("unknown flag accepted")
	}
	if _, err := parseArgs([]string{"-n"}); err == nil {
		t.Error("-n without value accepted")
	}
	if _, err := parseArgs([]string{"-N", "2"}); err == nil {
		t.Error("a flag in the wrong case accepted as text")
	}
	if _, err := parseArgs([]string{"-n", "all"}); err == nil {
		t.Error("a count that is no number accepted")
	}
	for _, args := range [][]string{{"- list item", "-1", "f"}, {"-", "---rule", "f"}} {
		opts, err := parseArgs(args)
		if err != nil || !slices.Equal(opts.args, args) {
			t.Errorf("text starting with - taken as a flag: %+v %v", opts, err)
		}
	}
	for _, args := range [][]string{{"--", "-x", "y", "f"}, {"-x1", "--", "-y", "f"}} {
		opts, err := parseArgs(args)
		if want := slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--" }); err != nil || !slices.Equal(opts.args, want) {
			t.Errorf("-- in %q: args %q, error %v", args, opts.args, err)
		}
	}
	if code, _, _ := runSub(t, "", "a", "b"); code != exitUsage {
		t.Errorf("two args: code %d", code)
	}
	if code, _, _ := runSub(t, "f\n<<<<<<< SEARCH\na\n", "-n", "2"); code != exitUsage {
		t.Errorf("-n with spec: code %d", code)
	}
}

// Without the refusal each of these calls edits something other than what was asked for.
func TestArgsThatContradictRefused(t *testing.T) {
	f := tempFile(t, "old\n")
	spec := f + "\n<<<<<<< SEARCH\nold\n=======\nspec\n>>>>>>> REPLACE\n"
	specFile := tempFile(t, spec)
	for name, args := range map[string][]string{
		"-F with OLD NEW FILE": {"-F", specFile, "old", "args", f},
		"empty FILE with spec": {""},
		"empty FILE to create": {"", "new", ""},
	} {
		t.Run(name, func(t *testing.T) {
			code, _, errOut := runSub(t, spec, args...)
			if code != exitUsage || content(t, f) != "old\n" {
				t.Errorf("code %d, file %q, err %q", code, content(t, f), errOut)
			}
		})
	}
}

// -F reads the spec from the file and leaves stdin alone; -F - is stdin.
func TestSpecFromFile(t *testing.T) {
	for name, args := range map[string]func(spec string) (stdin string, args []string){
		"-F FILE": func(spec string) (string, []string) { return "not a spec", []string{"-F", tempFile(t, spec)} },
		"-F=FILE": func(spec string) (string, []string) { return "not a spec", []string{"-F=" + tempFile(t, spec)} },
		"-F -":    func(spec string) (string, []string) { return spec, []string{"-F", "-"} },
	} {
		t.Run(name, func(t *testing.T) {
			f := tempFile(t, "hello\n")
			stdin, argv := args(f + "\n<<<<<<< SEARCH\nhello\n=======\nbye\n>>>>>>> REPLACE\n")
			if code, _, errOut := runSub(t, stdin, argv...); code != 0 || content(t, f) != "bye\n" {
				t.Errorf("code %d, file %q, err %q", code, content(t, f), errOut)
			}
		})
	}
}

// `sub FILE <<'EOF'` с блоками без строки пути — так агенты пишут сами.
func TestFileArgWithSpec(t *testing.T) {
	f := tempFile(t, "one two\n")
	spec := "<<<<<<< SEARCH\none\n=======\n1\n>>>>>>> REPLACE\n<<<<<<< SEARCH\ntwo\n=======\n2\n>>>>>>> REPLACE\n"
	code, out, errOut := runSub(t, spec, f)
	if code != 0 || content(t, f) != "1 2\n" {
		t.Fatalf("code %d, out %q, err %q, file %q", code, out, errOut, content(t, f))
	}
	code, _, errOut = runSub(t, filepath.Join(filepath.Dir(f), "other.txt")+"\n"+spec, f)
	if code != exitUsage || !strings.Contains(errOut, "differs from the FILE argument") || content(t, f) != "1 2\n" {
		t.Errorf("other path line: code %d, err %q, file %q", code, errOut, content(t, f))
	}
	if code, _, _ := runSub(t, spec, f, "-n", "2"); code != exitUsage {
		t.Errorf("-n with FILE and spec: code %d", code)
	}
}

// Сухой прогон обещает только то, что сделает запись: файл с жёсткой ссылкой — тот же отказ.
func TestDryRunRefusesHardLink(t *testing.T) {
	f := tempFile(t, "hello\n")
	if err := os.Link(f, f+".link"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--dry-run", "hello", "bye", f}, {"hello", "bye", f}} {
		code, out, errOut := runSub(t, "", args...)
		if code != exitUsage || out != "" || !strings.Contains(errOut, "hard link") {
			t.Errorf("%q: code %d, out %q, err %q", args, code, out, errOut)
		}
	}
}

// "sub - FILE" is a call for blocks on stdin, not two of the three arguments of one edit.
func TestDashBeforeFileNamesTheRightCall(t *testing.T) {
	path := tempFile(t, "a\n")
	code, _, errOut := runSub(t, "<<<<<<< SEARCH\na\n=======\nb\n>>>>>>> REPLACE\n", "-", path)
	if want := `blocks on stdin need no "-": sub ` + path; code != exitUsage || !strings.Contains(errOut, want) || content(t, path) != "a\n" {
		t.Errorf("code %d, stderr %q, want %q", code, errOut, want)
	}
}

// A signal in the middle of writing must not leave temporary files or half of the files replaced.
func TestWritingIsNotInterrupted(t *testing.T) {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
	notIgnored := func() { // Reset alone leaves Ignored true
		c := make(chan os.Signal, 1)
		signal.Notify(c, sigs...)
		signal.Stop(c)
	}
	notIgnored() // the tests before have written too
	t.Cleanup(notIgnored)
	path := tempFile(t, "a\n")
	if code, _, errOut := runSub(t, "", "--dry-run", "a", "b", path); code != 0 || signal.Ignored(syscall.SIGTERM) {
		t.Errorf("a dry run: code %d, stderr %q, SIGTERM ignored: %v", code, errOut, signal.Ignored(syscall.SIGTERM))
	}
	if code, _, errOut := runSub(t, "", "a", "b", path); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	for _, sig := range sigs {
		if !signal.Ignored(sig) {
			t.Errorf("%v would stop the writing", sig)
		}
	}
}

// Edits of one file made at once are all accepted, and none is lost.
func TestEditsAtOnce(t *testing.T) {
	const many = 8
	var text strings.Builder
	for i := range many {
		fmt.Fprintf(&text, "slot%d=old\n", i)
	}
	path := tempFile(t, text.String())
	refusals := make([]string, many)
	var wg sync.WaitGroup
	for i := range many {
		wg.Go(func() {
			var out bytes.Buffer
			slot := fmt.Sprintf("slot%d=", i)
			if code := run(options{args: []string{slot + "old", slot + "new", path}}, strings.NewReader(""), &out, &out); code != 0 {
				refusals[i] = out.String()
			}
		})
	}
	wg.Wait()
	if got, want := content(t, path), strings.ReplaceAll(text.String(), "old", "new"); got != want {
		t.Errorf("the file holds %q; refusals %q", got, refusals)
	}
}

// A dry run waits for nobody.
func TestDryRunTakesNoLock(t *testing.T) {
	path := tempFile(t, "a\n")
	unlock, err := edit.Lock([]edit.Edit{{Files: []string{path}}})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if code, _, errOut := runSub(t, "", "--dry-run", "a", "b", path); code != 0 {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
}
