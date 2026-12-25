package main

import (
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/edit"
)

// keeperFlag starts the keeper: a mut that waits for the end of the one that started it and restores the file that
// one was killed over. SIGKILL gives mut itself no time for that. It has a session of its own, so what is sent to
// the process group of mut does not reach it.
const keeperFlag = "--keep"

// keeper is the end of mut that talks to the keeper process, which starts with the first mutant.
type keeper struct {
	locks   []*os.File // the keeper holds them too: another mut must not take the mutant for the original
	cmd     *exec.Cmd
	in      io.WriteCloser
	out     *gob.Encoder
	refused bool // there is no keeper, and mut has said so
}

// heldFile is a file with a mutant in it, or none when Path is empty.
type heldFile struct {
	Path              string
	Original, Changed []byte
	Mode              os.FileMode
	Mtime             time.Time
}

// hold tells the keeper of the file before the mutant goes into it.
func (k *keeper) hold(m *mutation) {
	if k.refused {
		return
	}
	err := k.start()
	if err == nil {
		err = k.out.Encode(heldFile{m.path, m.original, m.changed, m.mode, m.mtime})
	}
	if err != nil {
		k.refused = true
		fmt.Fprintf(os.Stderr, "mut: no keeper (%v): SIGKILL would leave the mutant in the file\n", err)
	}
}

func (k *keeper) start() error {
	if k.cmd != nil {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find mut itself: %w", err)
	}
	cmd := exec.Command(exe, keeperFlag)
	cmd.Dir = "/"
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = k.locks
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	k.cmd, k.in, k.out = cmd, in, gob.NewEncoder(in)
	return nil
}

// release tells the keeper that mut is done with the file.
func (k *keeper) release() {
	if k.cmd != nil && !k.refused {
		k.refused = k.out.Encode(heldFile{}) != nil
	}
}

func (k *keeper) end() {
	if k.cmd != nil {
		if err := errors.Join(k.in.Close(), k.cmd.Wait()); err != nil {
			fmt.Fprintf(os.Stderr, "mut: keeper: %v\n", err)
		}
	}
}

// keep is the work of the keeper: to restore the file named last once in has come to its end.
func keep(in io.Reader) int {
	signal.Ignore(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	var held heldFile
	for dec := gob.NewDecoder(in); ; {
		var next heldFile // gob leaves out empty fields
		if err := dec.Decode(&next); err != nil {
			if !errors.Is(err, io.EOF) { // mut was killed before it had said all, so before the mutant went in
				fmt.Fprintf(os.Stderr, "mut: keeper: %v\n", err)
			}
			break
		}
		held = next
	}
	if held.Path == "" {
		return 0
	}
	m := mutation{path: held.Path, original: held.Original, changed: held.Changed, mode: held.Mode, mtime: held.Mtime}
	if err := m.undo(); err != nil {
		fmt.Fprintf(os.Stderr, "mut was killed: %v\n", err)
		return 2
	}
	fmt.Fprintf(os.Stderr, "mut was killed: %s restored\n", held.Path)
	return 0
}

// signalError is a signal that came before the first mutant.
type signalError struct{ sig os.Signal }

func (e signalError) Error() string { return fmt.Sprintf("interrupted (%v)", e.sig) }

const lockPoll = 200 * time.Millisecond

// lockTrees waits until no other mut works in the trees of the edits: a mutant of one would fail the tests of the
// other, and the second to read a file would take the mutant in it for the original. The lock is on the folder itself,
// so nothing is left behind, and ends with the process.
func lockTrees(edits []edit.Edit, sigc <-chan os.Signal) ([]*os.File, error) {
	var locks []*os.File
	for _, root := range treeRoots(edits) {
		dir, err := os.Open(root)
		if err == nil {
			err = lockTree(dir, sigc)
		}
		if busy, ok := errors.AsType[lockError](err); ok {
			closeAll(append(locks, dir))
			return nil, busy.error
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "mut: %s is not locked for other muts: %v\n", root, err)
		}
		if dir != nil {
			locks = append(locks, dir)
		}
	}
	return locks, nil
}

// lockError is a tree another mut holds.
type lockError struct{ error }

func lockTree(dir *os.File, sigc <-chan os.Signal) error {
	for told := false; ; told = true {
		err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		if !told {
			// The other mut may be waiting for the admission this one was started under.
			if os.Getenv("GRAFT_ADMITTED") != "" {
				return lockError{fmt.Errorf("another mut works in %s; run mut without an outer graft exec --heavy, and it waits for its turn", dir.Name())}
			}
			fmt.Fprintf(os.Stderr, "mut: another mut works in %s, waiting for it to end\n", dir.Name())
		}
		select {
		case sig := <-sigc:
			return lockError{signalError{sig}}
		case <-time.After(lockPoll):
		}
	}
}

func closeAll(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// treeRoots are the trees the edits change, in one order for every mut.
func treeRoots(edits []edit.Edit) []string {
	var roots []string
	for _, e := range edits {
		path, err := filepath.EvalSymlinks(e.Files[0])
		if err == nil {
			path, err = filepath.Abs(path)
		}
		if err == nil { // the mutant tells the error
			roots = append(roots, treeRoot(filepath.Dir(path)))
		}
	}
	slices.Sort(roots)
	return slices.Compact(roots)
}

// treeRoot is the Git tree dir lies in or, outside Git, the Go module.
func treeRoot(dir string) string {
	for _, mark := range []string{".git", "go.mod"} {
		for at := dir; ; at = filepath.Dir(at) {
			if _, err := os.Lstat(filepath.Join(at, mark)); err == nil {
				return at
			}
			if at == filepath.Dir(at) {
				break
			}
		}
	}
	return dir
}
