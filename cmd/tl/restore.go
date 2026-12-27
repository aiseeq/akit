package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/filelock"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

type restoreOptions struct {
	id, to string
	list   bool
}

func parseRestoreArgs(args []string) (restoreOptions, error) {
	var o restoreOptions
	for i := 0; i < len(args); i++ {
		name, val, hasVal := strings.Cut(args[i], "=")
		switch {
		case name == "-h" || name == "--help":
			return o, errHelp
		case args[i] == "--list":
			o.list = true
		case name == "--to":
			if !hasVal {
				if i++; i == len(args) {
					return o, errors.New("--to needs a folder")
				}
				val = args[i]
			}
			if val == "" {
				return o, errors.New("--to needs a folder")
			}
			o.to = val
		case strings.HasPrefix(args[i], "-"):
			return o, fmt.Errorf("unknown flag %s of restore", name)
		case o.id != "":
			return o, errors.New("restore takes one SESSION")
		default:
			o.id = args[i]
		}
	}
	if o.id == "" {
		return o, errors.New("restore needs a SESSION")
	}
	if o.list && o.to != "" {
		return o, errors.New("--list writes nothing: no --to with it")
	}
	return o, nil
}

// restoreMain runs tl restore. Its output is paths and sums, so it is not masked; an error may quote the argument,
// so it is.
func restoreMain(args []string, e env, stdout, stderr io.Writer) int {
	fail := func(code int, err error) int {
		printMasked(stderr, fmt.Sprintf("tl: restore: %v\n", err))
		return code
	}
	o, err := parseRestoreArgs(args)
	if errors.Is(err, errHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if err != nil {
		return fail(exitUsage, err)
	}
	c, err := e.client()
	if err != nil {
		return fail(exitUsage, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	r := &restorer{c: c, ctx: ctx, e: e, to: o.to, stderr: stderr}
	if err := r.find(o.id); err != nil {
		if transcriptdb.IsSourceError(err) {
			return fail(exitRead, err)
		}
		return fail(failureCode(err), err)
	}
	if o.list {
		err = r.list(stdout)
	} else {
		err = r.restore(stdout)
	}
	if err != nil {
		return fail(exitRead, err)
	}
	return 0
}

// restorer writes a transcript and the files that belong to it from the database to where they were. The database is
// asked whatever the state of the loader: what it holds does not change when the loader is down.
type restorer struct {
	c     *chClient
	ctx   context.Context
	e     env
	to    string
	main  restoreFile
	files []restoreFile // the others, by path

	stderr io.Writer
}

type restoreFile struct {
	path string // where it was
	open func() (io.ReadCloser, error)
	size int64 // of a transcript: the bytes loaded from it
}

// find collects the files of the transcript id names: of a session also its tool results and its subagents, with
// their metadata; of a subagent its metadata.
func (r *restorer) find(id string) error {
	ctx := withDBTimeout(r.ctx, dbQueryTimeout)
	path, err := r.transcriptPath(ctx, id)
	if err != nil {
		return err
	}
	dir := strings.TrimSuffix(path, ".jsonl") + string(filepath.Separator)
	rows, err := r.c.Files(ctx, "path = {path:String} OR startsWith(path, {dir:String})",
		map[string]string{"path": chString(path), "dir": chString(dir)})
	if err != nil {
		return err
	}
	newest := newestByPath(rows)
	found, ok := newest[path]
	if !ok {
		return fmt.Errorf("the database has no transcript %s", path)
	}
	for p, f := range newest {
		if f.NeedsDiskRead() {
			return readError{fmt.Errorf("transcript %s is loaded in part: %d of %d bytes", p, f.Ingested, f.Size)}
		}
		file := restoreFile{path: p, open: func() (io.ReadCloser, error) { return r.c.OpenRaw(r.ctx, *f) }, size: int64(f.Ingested)}
		if p == path {
			r.main = file
		} else {
			r.files = append(r.files, file)
		}
	}
	var prefix string
	switch found.Kind {
	case "claude":
		prefix = dir
	case "sub":
		prefix = strings.TrimSuffix(path, ".jsonl") + ".meta.json"
	default:
		return nil
	}
	blobs, err := r.c.Blobs(ctx, prefix)
	if err != nil {
		return err
	}
	for _, b := range blobs {
		r.files = append(r.files, restoreFile{path: b.Path, open: func() (io.ReadCloser, error) { return r.c.OpenBlob(r.ctx, b) }})
	}
	sort.Slice(r.files, func(i, j int) bool { return r.files[i].path < r.files[j].path })
	return nil
}

// transcriptPath is the path of the transcript id names. It is looked up as the first line of a reference: only there
// a rollout outside worker tasks is found by its id, when no session has it.
func (r *restorer) transcriptPath(ctx context.Context, id string) (string, error) {
	refs, err := splitRefs([]string{id})
	if err != nil {
		return "", err
	}
	ref := eventRef{id: id, line: 1}
	if len(refs) == 1 { // a reference to a line names its transcript
		ref = refs[0]
	}
	d := &dbPath{c: r.c, ctx: ctx, opts: options{args: []string{fmt.Sprintf("%s:%d", ref.id, ref.line)}}, e: r.e}
	if err := d.loadFiles(); err != nil {
		return "", err
	}
	roots, files := d.eventLookupInput()
	src, _, err := transcript.ResolveEventInFiles(d.lineRef(ref), roots, files, transcript.EventLookupOptions{DatabaseOnly: true})
	if err != nil {
		return "", err
	}
	return src.Path, nil
}

// newestByPath keeps the row loaded last of every path.
func newestByPath(rows []transcriptdb.File) map[string]*transcriptdb.File {
	newest := map[string]*transcriptdb.File{}
	for i := range rows {
		f := &rows[i]
		if old, ok := newest[f.Path]; !ok || f.LoadedMS >= old.LoadedMS {
			newest[f.Path] = f
		}
	}
	return newest
}

// copyFile writes the content of a file to w and gives its size and sum.
func copyFile(f restoreFile, w io.Writer) (int64, string, error) {
	src, err := f.open()
	if err != nil {
		return 0, "", err
	}
	defer src.Close()
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, sum), src)
	if err != nil {
		return 0, "", fmt.Errorf("%s: %w", f.path, err)
	}
	return n, hex.EncodeToString(sum.Sum(nil)), nil
}

// noteCut says that a transcript of n bytes in the database is not the one that was loaded: a line over 256 MiB is
// stored without the files inside it.
func (r *restorer) noteCut(f restoreFile, n int64) {
	if f.size > 0 && n != f.size {
		fmt.Fprintf(r.stderr, "tl: restore: %s: в базе %d байт из %d: строки длиннее 256 МиБ хранятся без картинок и вложений (или без всего текста)\n", f.path, n, f.size)
	}
}

// list prints path, size and sha256 of every file, the transcript first. The sums are of the bytes the database gives
// now. All of them are read before the first is printed: a cut list is not printed.
func (r *restorer) list(w io.Writer) error {
	var out strings.Builder
	for _, f := range append([]restoreFile{r.main}, r.files...) {
		n, sum, err := copyFile(f, io.Discard)
		if err != nil {
			return err
		}
		r.noteCut(f, n)
		fmt.Fprintf(&out, "%s\t%d\t%s\n", tsvEscape(f.path), n, sum)
	}
	if _, err := io.WriteString(w, out.String()); err != nil {
		return fmt.Errorf("write the list: %w", err)
	}
	return nil
}

// dest — where a file goes: where it was, or with --to the same path below that folder, from home.
func (r *restorer) dest(path string) string {
	if r.to == "" {
		return path
	}
	if rel, err := filepath.Rel(r.e.home, path); err == nil && filepath.IsLocal(rel) {
		path = rel
	}
	return filepath.Join(r.to, path)
}

type staged struct {
	dest, tmp string
	there     bool // the same content is at dest already
}

// restore writes all files aside first, then puts them in place, the transcript last: while it is missing the session
// is not restored. Nothing that exists is written over: link fails on a name that is taken.
func (r *restorer) restore(w io.Writer) (err error) {
	var made folders
	var locks folderLocks
	defer locks.release()
	defer func() {
		if err != nil {
			made.remove() // under the locks: nobody works in them yet
		}
	}()
	root := cmp.Or(r.to, r.e.home)
	if err := locks.add(r.ctx, root, &made); err != nil {
		return err
	}
	main := r.dest(r.main.path)
	// the root may have another name, a symlink above: a restore by that one has another lock
	if err := locks.add(r.ctx, filepath.Dir(main), &made); err != nil {
		return err
	}
	if _, err := os.Lstat(main); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return fmt.Errorf("look at the transcript: %w", err)
		}
		return fmt.Errorf("%s is there already; nothing is written", main)
	}
	if err := removeLeftAside(filepath.Dir(main)); err != nil {
		return err
	}
	// beside the transcript: link works within one file system
	aside, err := os.MkdirTemp(filepath.Dir(main), asidePrefix)
	if err != nil {
		return fmt.Errorf("folder for the files aside: %w", err)
	}
	defer os.RemoveAll(aside)
	var set []staged
	var total int64
	for i, f := range append(append([]restoreFile{}, r.files...), r.main) {
		s := staged{dest: r.dest(f.path), tmp: filepath.Join(aside, strconv.Itoa(i))}
		n, sum, err := writeAside(f, s.tmp)
		if err != nil {
			return err
		}
		r.noteCut(f, n)
		if s.there, err = sameContent(s.dest, sum); err != nil {
			return err
		}
		set, total = append(set, s), total+n
	}
	if err := r.ctx.Err(); err != nil {
		return fmt.Errorf("stopped, nothing is written: %w", err)
	}
	if err := place(set, &made); err != nil {
		return err
	}
	fmt.Fprintf(w, "restored %d files, %d bytes: %s\n", len(set), total, main)
	return nil
}

const asidePrefix = ".tl-restore-"

// removeLeftAside removes what a killed restore has left in dir. The lock is held: no other restore works here.
func removeLeftAside(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("look for leftovers: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), asidePrefix) {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return fmt.Errorf("remove leftovers: %w", err)
			}
		}
	}
	return nil
}

func writeAside(f restoreFile, tmp string) (int64, string, error) {
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, "", fmt.Errorf("write aside: %w", err)
	}
	n, sum, err := copyFile(f, out)
	if cerr := out.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("write aside: %w", cerr)
	}
	return n, sum, err
}

// sameContent reports whether path is a file with the content of sum; another file there is an error.
func sameContent(path, sum string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("compare with the file in place: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, fmt.Errorf("compare with the file in place: %w", err)
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return false, fmt.Errorf("%s is there already with other content; nothing is written", path)
	}
	return true, nil
}

// folders remembers the folders made on the way, to take them back.
type folders struct{ made []string }

// add makes dir and the folders above it that are missing.
func (f *folders) add(dir string) error {
	var missing []string
	for p := dir; ; p = filepath.Dir(p) {
		// a symlink that leads nowhere is there too, and not ours to take back
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) || p == filepath.Dir(p) {
			break
		}
		missing = append(missing, p)
	}
	slices.Reverse(missing)
	f.made = append(f.made, missing...)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make folder: %w", err)
	}
	return nil
}

// remove takes back the folders that are empty: one with a file of somebody else stays.
func (f *folders) remove() {
	for _, p := range slices.Backward(f.made) {
		_ = os.Remove(p) //nolint:ignored-error // a folder that is not empty is not ours to remove
	}
}

// folderLocks are the folders a restore has locked.
type folderLocks struct{ held []*os.File }

func (l *folderLocks) release() {
	for _, f := range l.held {
		filelock.Unlock(f)
	}
}

// add makes dir where it is missing and keeps a second restore below the same folder waiting: it would take the files
// the first one has placed for files that were there before, and the first may still take them back. With them it
// takes back the folders it has made, so a lock that was waited for may be of a folder that is gone: then again.
func (l *folderLocks) add(ctx context.Context, dir string, made *folders) error {
	before := len(made.made)
	for {
		if err := made.add(dir); err != nil {
			return err
		}
		f, err := os.Open(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		if l.holds(f) {
			f.Close()
			return nil
		}
		if err := filelock.LockFile(ctx, f, filelock.Exclusive); err != nil {
			f.Close()
			made.made = made.made[:before] // another works there now
			if ctx.Err() != nil {
				return fmt.Errorf("stopped waiting for another restore, nothing is written: %w", err)
			}
			return err
		}
		same, err := filelock.SamePath(f, dir)
		if same {
			l.held = append(l.held, f)
			return nil
		}
		filelock.Unlock(f)
		if err != nil {
			return err
		}
	}
}

// holds reports whether f is a folder locked already: waiting for it would not end.
func (l *folderLocks) holds(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && slices.ContainsFunc(l.held, func(h *os.File) bool {
		held, err := h.Stat()
		return err == nil && os.SameFile(held, st)
	})
}

// place links the files to their names; on an error it takes back those it has linked. The files that were there
// get the time of now, as the new ones have: Claude Code deletes the old ones when it starts.
func place(set []staged, made *folders) (err error) {
	var linked []staged
	defer func() {
		if err != nil {
			err = errors.Join(err, takeBack(linked))
		}
	}()
	for _, s := range set {
		if s.there {
			continue
		}
		if err := made.add(filepath.Dir(s.dest)); err != nil {
			return err
		}
		if err := os.Link(s.tmp, s.dest); err != nil {
			return fmt.Errorf("put in place: %w", err)
		}
		linked = append(linked, s)
	}
	now := time.Now()
	for _, s := range set {
		if !s.there {
			continue
		}
		if err := os.Chtimes(s.dest, now, now); err != nil {
			return fmt.Errorf("time of the file: %w", err)
		}
	}
	return nil
}

// takeBack removes the files linked, but not what somebody else has put under their names since.
func takeBack(linked []staged) error {
	var errs []error
	for _, s := range linked {
		ours, err := os.Lstat(s.tmp)
		if err != nil {
			errs = append(errs, fmt.Errorf("take back: %w", err))
			continue
		}
		there, err := os.Lstat(s.dest)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !os.SameFile(ours, there) {
			continue
		}
		if err == nil {
			err = os.Remove(s.dest)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("take back: %w", err))
		}
	}
	return errors.Join(errs...)
}
