// Command gobuild runs go build for packages with cmd/tl among them and links
// the cache codes into tl: go run ./internal/gobuild -o DIR PACKAGES, from the
// module root. The codes are hashes of sources, so they are computed at build
// time rather than kept in the repository.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/aiseeq/akit/internal/codehash"
)

const module = "github.com/aiseeq/akit"

type codes struct{ wait, reply string }

// ldflags applies to tl alone: the other commands are not linked again when a code changes.
func (c codes) ldflags() string {
	pkg := module + "/internal/buildcode"
	return "-ldflags=" + module + "/cmd/tl=-X " + pkg + ".Wait=" + c.wait + " -X " + pkg + ".Reply=" + c.reply
}

func sourceCodes() (codes, error) {
	wait, err := codehash.Hash("cmd/tl")
	if err != nil {
		return codes{}, fmt.Errorf("hash cmd/tl: %w", err)
	}
	reply, err := codehash.Hash("transcript/replycache")
	if err != nil {
		return codes{}, fmt.Errorf("hash transcript/replycache: %w", err)
	}
	return codes{wait, reply}, nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "gobuild: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("gobuild", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("o", "", "directory for the binaries")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("usage: gobuild -o DIR PACKAGES: %w", err)
	}
	if *dir == "" || flags.NArg() == 0 {
		return errors.New("usage: gobuild -o DIR PACKAGES")
	}
	built, err := sourceCodes()
	if err != nil {
		return err
	}
	// -trimpath because graft adds it only to a go build of its own step, not to one that go run starts; without it
	// the binaries carry this tree's paths and the build cache is not shared between worktrees.
	// The trailing separator makes go build treat -o as a directory.
	goArgs := append([]string{"build", "-trimpath", built.ldflags(), "-o", filepath.Clean(*dir) + string(filepath.Separator)}, flags.Args()...)
	cmd := exec.Command("go", goArgs...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	buildErr := cmd.Run()
	// A failed build of another command may have written tl already.
	if err := unchanged(built); err != nil {
		return errors.Join(buildErr, err, remove(filepath.Join(*dir, "tl")))
	}
	if buildErr != nil {
		return fmt.Errorf("go build: %w", buildErr)
	}
	return nil
}

// remove deletes a tl that may name other code than its own: it would share cache entries with that code.
func remove(tl string) error {
	if err := os.Remove(tl); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove tl: %w", err)
	}
	return nil
}

// unchanged fails when the sources have other codes than before the build: an edit made while go build ran may
// be in tl or not.
func unchanged(built codes) error {
	now, err := sourceCodes()
	if err != nil {
		return err
	}
	if now != built {
		return errors.New("sources changed during the build: build again")
	}
	return nil
}
