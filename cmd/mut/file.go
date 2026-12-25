package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/edit"
)

// mutation is one mutant and the file it goes into.
type mutation struct {
	path              string
	original, changed []byte
	mode              os.FileMode
	mtime             time.Time
	line              int
	old, new          []byte
}

func prepare(e edit.Edit) (*mutation, error) {
	plan, err := edit.Build([]edit.Edit{e})
	if err != nil {
		return nil, err
	}
	if !plan.OK() {
		return nil, errors.New(strings.Join(plan.Mismatches(), "; "))
	}
	line := 1
	if len(plan.Results) > 0 && len(plan.Results[0].Hits) > 0 && len(plan.Results[0].Hits[0].Lines) > 0 {
		line = plan.Results[0].Hits[0].Lines[0]
	}
	path, err := filepath.EvalSymlinks(e.Files[0])
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", e.Files[0], err)
	}
	if path, err = filepath.Abs(path); err != nil { // the keeper works in another folder
		return nil, fmt.Errorf("resolve %s: %w", e.Files[0], err)
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return &mutation{
		path: path, original: original, changed: e.Apply(original), mode: st.Mode(), mtime: st.ModTime(), line: line,
		old: []byte(e.Old), new: []byte(e.New),
	}, nil
}

// mutant runs the tests on the file with the mutant and puts the file back.
func (r *runner) mutant(e edit.Edit) (verdict, int) {
	m, err := prepare(e)
	if err != nil {
		return verdictOf("error: "+err.Error(), 2, false), 1
	}
	name := e.Files[0]
	r.keeper.hold(m)
	defer r.keeper.release()
	if err = m.write(); err != nil {
		v := verdictOf(fmt.Sprintf("error: write %s: %v", name, err), 2, false)
		if err = m.undo(); err != nil {
			v.Text, v.Stop = v.Text+"; "+err.Error(), true
		}
		return v, m.line
	}
	undone := false
	graft := r.graft
	graft.onSignal = func() { undone = m.undo() == nil }
	result := runTests(graft, r.args, r.sigc)
	if !undone {
		if problem := m.finish(name); problem != "" {
			return verdict{Text: "error: " + problem, Code: 2, Stop: true}, m.line
		}
	}
	if result.Code == exitInterrupt || result.Code == exitTerminate || result.Code == exitHangup {
		return verdictOf(fmt.Sprintf("error: interrupted, %s restored", name), result.Code, false), m.line
	}
	return r.baselineCheck(result), m.line
}

func (m *mutation) write() error {
	if err := overwrite(m.path, m.changed); err != nil {
		return fmt.Errorf("write mutated file: %w", err)
	}
	if err := os.Chmod(m.path, m.mode); err != nil {
		return fmt.Errorf("set mutated file mode: %w", err)
	}
	return nil
}

func (m *mutation) restore() error {
	if err := overwrite(m.path, m.original); err != nil {
		return fmt.Errorf("write original bytes: %w", err)
	}
	return m.restoreStat()
}

func (m *mutation) restoreStat() error {
	if err := os.Chmod(m.path, m.mode); err != nil {
		return fmt.Errorf("restore mode: %w", err)
	}
	if err := os.Chtimes(m.path, m.mtime, m.mtime); err != nil {
		return fmt.Errorf("restore modification time: %w", err)
	}
	return nil
}

// overwrite writes data over the content of the file. The file is cut only after that: emptied first, it would lose
// its content if the disk has no room or the process is killed.
func overwrite(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err //nolint:error-wrap // the callers say what was to be written, the error names the file
	}
	_, err = f.WriteAt(data, 0)
	if err == nil {
		err = f.Truncate(int64(len(data)))
	}
	return errors.Join(err, f.Close())
}

// brokenWrite reports whether current is what is left of a broken off overwrite of previous with next.
func brokenWrite(current, previous, next []byte) bool {
	written := commonPrefix(current, next)
	if written == len(current) && written >= len(previous) {
		return true
	}
	return len(current) == len(previous) && bytes.Equal(current[written:], previous[written:])
}

func commonPrefix(a, b []byte) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

func commonSuffix(a, b []byte) int {
	n := 0
	for n < len(a) && n < len(b) && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	return n
}

// undo puts the original back over the mutant, whole or broken off in the middle of a write. A file with any other
// content is someone's edit: undo leaves it and tells where a copy of the original is.
func (m *mutation) undo() error {
	current, err := os.ReadFile(m.path)
	if err != nil {
		return errors.New(m.unread(m.path, err))
	}
	if bytes.Equal(current, m.original) {
		st, err := os.Stat(m.path)
		if err != nil {
			return fmt.Errorf("stat %s: %w", m.path, err)
		}
		if st.Mode() == m.mode && st.ModTime().Equal(m.mtime) {
			return nil
		}
		return m.restoreStat()
	}
	if !bytes.Equal(current, m.changed) && !brokenWrite(current, m.original, m.changed) && !brokenWrite(current, m.changed, m.original) {
		return errors.New(notRestored(m.path, sourceCopy(m.original)))
	}
	if err := m.restore(); err != nil {
		return errors.New(m.unrestored(m.path, err))
	}
	return nil
}

// finish puts the file back after the run, and says what is wrong if it did not find its mutant there: the verdict of
// such a run does not count.
func (m *mutation) finish(name string) string {
	current, err := os.ReadFile(m.path)
	if err != nil {
		return m.unread(name, err)
	}
	if bytes.Equal(current, m.changed) {
		if err := m.restore(); err != nil {
			return m.unrestored(name, err)
		}
		return ""
	}
	if bytes.Equal(current, m.original) {
		return name + " changed during the run: it holds its original content again, so the tests may not have seen the mutant"
	}
	if own, ok := m.revert(current); ok {
		st, err := os.Stat(m.path)
		if err == nil {
			theirs := mutation{path: m.path, original: own, mode: st.Mode(), mtime: st.ModTime()}
			err = theirs.restore()
		}
		if err != nil {
			return m.unrestored(name, err)
		}
		return fmt.Sprintf("%s changed during the run; mutant reverted in place, other changes kept (source copy: %s)", name, sourceCopy(m.original))
	}
	return notRestored(name, sourceCopy(m.original))
}

func (m *mutation) unread(name string, err error) string {
	copyPath := sourceCopy(m.original)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Sprintf("%s is gone after the run, not restored (source copy: %s)", name, copyPath)
	}
	return fmt.Sprintf("check %s after the run: %v; the mutant may still be in the file (source copy: %s)", name, err, copyPath)
}

func (m *mutation) unrestored(name string, err error) string {
	return fmt.Sprintf("restore %s: %v; the mutant may still be in the file (source copy: %s)", name, err, sourceCopy(m.original))
}

// revert takes the mutant out of current, a content someone has edited since, if it is plain where the mutant lies:
// outside the part that differs from what mut wrote or, with edits on both sides of it, by the count of its text.
func (m *mutation) revert(current []byte) ([]byte, bool) {
	// The edit lies between the common beginning and the common end. When these overlap, as after a line was added
	// beside its equal, the edit may be anywhere in the overlap, which so belongs to neither.
	prefix, suffix := commonPrefix(m.changed, current), commonSuffix(m.changed, current)
	short := min(len(m.changed), len(current))
	if prefix+suffix < short && (len(m.new) == 0 || bytes.Count(current, m.new) > bytes.Count(m.changed, m.new)) {
		// More than one edit, and one of them may have brought the text that looks like the mutant.
		return nil, false
	}
	before := min(prefix, short-suffix)
	after := len(m.changed) - min(suffix, short-prefix)
	var out []byte
	kept := 0 // how much of current is in out
	take := func(start, end int) {
		out = append(append(out, current[kept:start]...), m.old...)
		kept = end
	}
	hits := m.hits()
	for _, at := range hits {
		end := at + len(m.new)
		switch shift := len(current) - len(m.changed); {
		case end < before || end == before && len(m.new) > 0:
			take(at, end)
		case at > after || at == after && len(m.new) > 0:
			take(at+shift, end+shift)
		default:
			return m.revertByCount(current, hits)
		}
	}
	return append(out, current[kept:]...), true
}

// hits are the places of the mutant in the changed content.
func (m *mutation) hits() []int {
	var hits []int
	done, shift := 0, 0
	for {
		i := bytes.Index(m.original[done:], m.old)
		if i < 0 {
			return hits
		}
		hits = append(hits, done+i+shift)
		done += i + len(m.old)
		shift += len(m.new) - len(m.old)
	}
}

// revertByCount replaces the occurrences of the mutant's text that are the mutant. The file may hold the same text of
// its own, so all of them must still be there.
func (m *mutation) revertByCount(current []byte, hits []int) ([]byte, bool) {
	if len(m.new) == 0 {
		return nil, false
	}
	was, now := occurrences(m.changed, m.new), occurrences(current, m.new)
	if len(was) != len(now) {
		return nil, false
	}
	var out []byte
	kept, found := 0, 0
	for i, at := range was {
		if found < len(hits) && at == hits[found] {
			out = append(append(out, current[kept:now[i]]...), m.old...)
			kept = now[i] + len(m.new)
			found++
		}
	}
	return append(out, current[kept:]...), found == len(hits)
}

func occurrences(data, text []byte) []int {
	var places []int
	for done := 0; ; {
		i := bytes.Index(data[done:], text)
		if i < 0 {
			return places
		}
		places = append(places, done+i)
		done += i + len(text)
	}
}

func notRestored(file, copyPath string) string {
	return fmt.Sprintf("%s changed during the run, not restored: %s; the mutant may still be in the file", file, copyPath)
}

// sourceCopy saves the original and returns the path of the copy, or why there is none.
func sourceCopy(data []byte) string {
	path, err := saveOriginal(data)
	if err != nil {
		return "(could not save source copy: " + err.Error() + ")"
	}
	return path
}

func saveOriginal(data []byte) (string, error) {
	f, err := os.CreateTemp(os.TempDir(), "mut-source-*")
	if err != nil {
		return "", fmt.Errorf("create source copy: %w", err)
	}
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("write source copy: %w", err)
	}
	if err = f.Close(); err != nil {
		return "", fmt.Errorf("close source copy: %w", err)
	}
	return f.Name(), nil
}
