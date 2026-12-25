package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aiseeq/akit/v2/edit"
)

// mutation is one mutant ready to run.
type mutation struct {
	path              string // the file itself, with symlinks resolved
	original, changed []byte
	line              int
}

func prepare(e edit.Edit) (*mutation, error) {
	plan, err := edit.Build([]edit.Edit{e})
	if err != nil {
		return nil, err
	}
	if !plan.OK() {
		return nil, errors.New(strings.Join(plan.Mismatches(), "; "))
	}
	m := mutation{line: 1}
	if len(plan.Results) > 0 && len(plan.Results[0].Hits) > 0 && len(plan.Results[0].Hits[0].Lines) > 0 {
		m.line = plan.Results[0].Hits[0].Lines[0]
	}
	if m.path, err = filepath.EvalSymlinks(e.Files[0]); err == nil {
		m.path, err = filepath.Abs(m.path)
	}
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", e.Files[0], err)
	}
	if m.original, err = os.ReadFile(m.path); err != nil {
		return nil, fmt.Errorf("read %s: %w", m.path, err)
	}
	m.changed = e.Apply(m.original)
	return &m, nil
}

// substitute runs a command that sees the file $1 in place of $2, in a mount namespace of its own: every process it
// starts, whatever it reads the file with, gets $1, and everyone else still has $2. The inner unshare gives the
// command back its own user, which has to be root for the mount.
const substitute = `mount --bind "$1" "$2" && user=$3 group=$4 && shift 4 && exec unshare --map-user="$user" --map-group="$group" -- "$@"`

// substituted is argv run with a copy of the file at path that holds content; done removes the copy. A file that
// somebody replaces meanwhile, as editors and git do, takes the copy away from the tests, and done says so.
func substituted(path string, content []byte, argv []string) (cmd *exec.Cmd, done func() error, err error) {
	file, err := os.Open(path) // while it is open, no other file gets its inode number
	if err != nil {
		return nil, nil, fmt.Errorf("open the mutated file: %w", err)
	}
	dir, err := os.MkdirTemp("", "mut-")
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("folder for the mutant: %w", err), file.Close())
	}
	before, err := file.Stat()
	done = func() error {
		after, err := os.Stat(path)
		if err == nil && !os.SameFile(before, after) {
			err = fmt.Errorf("%s was replaced by another file during the run", path)
		}
		return errors.Join(err, file.Close(), os.RemoveAll(dir))
	}
	mutant := filepath.Join(dir, filepath.Base(path))
	if err == nil {
		err = os.WriteFile(mutant, content, 0o600)
	}
	if err == nil {
		err = os.Chmod(mutant, before.Mode())
	}
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("write the mutant: %w", err), done())
	}
	args := []string{"-rm", "sh", "-c", substitute, "mut", mutant, path, strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid())}
	return exec.Command("unshare", append(args, argv...)...), done, nil
}

// mutant runs the tests with the mutant in place of its file.
func (r *runner) mutant(e edit.Edit) (verdict, int) {
	m, err := prepare(e)
	if err != nil {
		return verdictOf("error: "+err.Error(), 2, false), 1
	}
	result := r.runTests(m.path, m.changed)
	if result.Killed {
		b, ran := r.baselines[e.Files[0]]
		if !ran { // the original goes the same way: a test that cannot replace a mounted file fails here too
			b = r.runTests(m.path, m.original)
			r.baselines[e.Files[0]] = b
		}
		result = compared(result, b)
	}
	return result, m.line
}
