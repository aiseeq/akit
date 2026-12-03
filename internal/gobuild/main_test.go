package main

import (
	"bytes"
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGraftBuildLinksCodes builds tl as the build task of .graft.yaml does: without the codes the caches are off,
// which nothing else notices.
func TestGraftBuildLinksCodes(t *testing.T) {
	t.Chdir(filepath.Join("..", ".."))
	config, err := os.ReadFile(".graft.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const step = "\n      - go run ./internal/gobuild -o bin/ ./cmd/...\n"
	if n := strings.Count(string(config), step); n != 1 {
		t.Fatalf(".graft.yaml has %d lines %q, want one", n, step)
	}
	dir := t.TempDir()
	var out bytes.Buffer
	if err := run([]string{"-o", dir, "./cmd/tl"}, &out, &out); err != nil {
		t.Fatalf("gobuild: %v\n%s", err, &out)
	}
	tl := filepath.Join(dir, "tl")
	trimmed(t, tl)
	want, err := sourceCodes()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(tl)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(want.wait)) || !bytes.Contains(data, []byte(want.reply)) {
		t.Fatalf("tl lacks a code of the sources: %+v", want)
	}
}

// trimmed fails unless the binary is built with -trimpath. Without it the build info holds the -X flags, so a code
// found in the binary would not tell that a variable got it.
func trimmed(t *testing.T, binary string) {
	t.Helper()
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range info.Settings {
		if s.Key == "-trimpath" && s.Value == "true" {
			return
		}
	}
	t.Fatalf("%s is built without -trimpath: %+v", binary, info.Settings)
}

func tlCodes(t *testing.T, dir string) codes {
	t.Helper()
	out, err := exec.Command(filepath.Join(dir, "tl")).Output()
	if err != nil {
		t.Fatal(err)
	}
	var c codes
	if _, err := fmt.Sscanf(string(out), "%s %s", &c.wait, &c.reply); err != nil {
		t.Fatalf("output of tl %q: %v", out, err)
	}
	return c
}

const fixtureTL = `package main

import (
	"fmt"

	"github.com/aiseeq/akit/internal/buildcode"
	_ "github.com/aiseeq/akit/transcript/replycache"
)

func main() { fmt.Printf("%s %s\n", buildcode.Wait, buildcode.Reply) }
`

// fixture is a small module with the packages gobuild names; the test runs in its root.
func fixture(t *testing.T) (binDir string) {
	t.Helper()
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	root := t.TempDir()
	t.Chdir(root)
	write(t, "go.mod", "module "+module+"\n\ngo 1.26.0\n")
	write(t, "cmd/tl/main.go", fixtureTL)
	write(t, "cmd/other/main.go", "package main\n\nfunc main() {}\n")
	write(t, "internal/buildcode/buildcode.go", "package buildcode\n\nvar Wait, Reply string\n")
	write(t, "transcript/transcript.go", "package transcript\n\nconst Value = 1\n")
	write(t, "transcript/replycache/cache.go", "package replycache\n\nimport _ \"github.com/aiseeq/akit/transcript\"\n")
	return filepath.Join(root, "bin")
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func build(t *testing.T) error {
	t.Helper()
	var out bytes.Buffer
	err := run([]string{"-o", "bin/", "./cmd/..."}, &out, &out)
	t.Logf("gobuild: %v\n%s", err, &out)
	return err
}

func mustBuild(t *testing.T) {
	t.Helper()
	if err := build(t); err != nil {
		t.Fatal(err)
	}
}

func TestRunLinksCodesOfSources(t *testing.T) {
	bin := fixture(t)
	mustBuild(t)
	first := tlCodes(t, bin)
	want, err := sourceCodes()
	if err != nil {
		t.Fatal(err)
	}
	if first != want || want.wait == want.reply || want.wait == "" || want.reply == "" {
		t.Fatalf("tl has codes %+v, sources %+v", first, want)
	}
	trimmed(t, filepath.Join(bin, "other"))
	write(t, "transcript/transcript_test.go", "package transcript\n")
	mustBuild(t)
	if got := tlCodes(t, bin); got != first {
		t.Fatalf("a test changed the codes: %+v, before %+v", got, first)
	}
	write(t, "transcript/transcript.go", "package transcript\n\nconst Value = 2\n")
	mustBuild(t)
	second := tlCodes(t, bin)
	if first.wait == second.wait || first.reply == second.reply {
		t.Fatalf("an edit of transcript kept a code: %+v, before %+v", second, first)
	}
}

func removed(t *testing.T, bin string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(bin, "tl")); !os.IsNotExist(err) {
		t.Fatalf("tl with a wrong code is left: %v", err)
	}
}

// wrapGo puts a go in PATH that runs then after a build.
func wrapGo(t *testing.T, then string) {
	t.Helper()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\n%q \"$@\"\ncode=$?\ntest \"$1\" = build && { %s; }\nexit $code\n", goTool, then)
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(filepath.ListSeparator)+os.Getenv("PATH"))
}

func TestRunRejectsSourcesEditedDuringBuild(t *testing.T) {
	for name, broken := range map[string]bool{"built": false, "another command broken": true} {
		t.Run(name, func(t *testing.T) {
			bin := fixture(t)
			if broken {
				mustBuild(t)
				write(t, "cmd/other/main.go", "package main\n\nfunc main() { undefined() }\n")
			}
			wrapGo(t, "echo '// edited' >> transcript/transcript.go")
			if err := build(t); err == nil || !strings.Contains(err.Error(), "sources changed") {
				t.Fatalf("build over edited sources: %v", err)
			}
			removed(t, bin)
		})
	}
}

func TestRunReportsFailedBuild(t *testing.T) {
	bin := fixture(t)
	mustBuild(t)
	write(t, "cmd/other/main.go", "package main\n\nfunc main() { undefined() }\n")
	if err := build(t); err == nil || !strings.Contains(err.Error(), "go build") {
		t.Fatalf("broken command: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bin, "tl")); err != nil {
		t.Fatalf("tl of unchanged sources: %v", err)
	}
}

func TestRunUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"-o", "bin/"}, {"./cmd/..."}, {"-x", "./cmd/..."}} {
		var out bytes.Buffer
		if err := run(args, &out, &out); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%q: %v", args, err)
		}
	}
}
