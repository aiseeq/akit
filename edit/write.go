package edit

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var beforeRename = func() {} // место чужой записи в тестах

// Write записывает изменённые файлы: сначала все во временные рядом с целью, затем переименованием поверх. Если файл
// изменился на диске после чтения, или временный не записался — не меняется ни один файл. Возвращает имена
// записанных файлов.
func (p *Plan) Write() ([]string, error) {
	changed, names, err := p.check()
	if err != nil {
		return nil, err
	}
	temps := make([]string, 0, len(changed))
	// cleanup убирает временные файлы; не удалившийся называется в ошибке, чтобы агент убрал его сам.
	cleanup := func(err error) error {
		for _, t := range temps {
			if rerr := os.Remove(t); rerr != nil {
				err = errors.Join(err, fmt.Errorf("temp file left: %w", rerr))
			}
		}
		return err
	}
	for i, f := range changed {
		tmp, err := writeTemp(f)
		if err != nil {
			return nil, cleanup(fmt.Errorf("write %s: %w, nothing written", names[i], err))
		}
		temps = append(temps, tmp)
	}
	beforeRename()
	// Временные файлы пишутся долго: чужая запись за это время не должна пропасть под переименованием.
	for i, f := range changed {
		if !f.exists {
			continue // чужой новый файл не затрёт RENAME_NOREPLACE
		}
		if err := f.unchanged(names[i]); err != nil {
			return nil, cleanup(err)
		}
	}
	for i, f := range changed {
		var err error
		if f.exists {
			err = os.Rename(temps[i], f.path)
		} else {
			err = unix.Renameat2(unix.AT_FDCWD, temps[i], unix.AT_FDCWD, f.path, unix.RENAME_NOREPLACE)
		}
		if err != nil {
			temps = temps[i:]
			return names[:i], cleanup(fmt.Errorf("replace %s: %w; already written: %s", names[i], err, strings.Join(names[:i], ", ")))
		}
	}
	return names, nil
}

// Check — отказы Write, которые видны до записи: расхождение числа совпадений, файл изменился на диске, жёсткие
// ссылки. Сухой прогон зовёт его, чтобы обещать только то, что Write сделает.
func (p *Plan) Check() error {
	_, _, err := p.check()
	return err
}

// check возвращает изменённые файлы и их имена или отказ.
func (p *Plan) check() ([]*file, []string, error) {
	if !p.OK() {
		return nil, nil, errors.New("plan has mismatched match counts, nothing written")
	}
	var changed []*file
	var names []string
	for _, name := range p.order {
		f := p.files[name]
		if !f.exists || f.cur != f.orig {
			changed = append(changed, f)
			names = append(names, name)
		}
	}
	for i, f := range changed {
		if f.exists {
			err := f.unchanged(names[i])
			if err != nil {
				return nil, nil, err
			}
			continue
		}
		if _, err := os.Lstat(f.path); err == nil {
			return nil, nil, fmt.Errorf("%s appeared on disk while editing, nothing written", names[i])
		} else if !os.IsNotExist(err) {
			return nil, nil, fmt.Errorf("stat %s: %w", names[i], err)
		}
	}
	return changed, names, nil
}

// unchanged отказывает, если файл сменился после чтения или его нельзя заменить.
func (f *file) unchanged(name string) error {
	st, err := os.Lstat(f.path)
	if err != nil {
		return fmt.Errorf("stat %s: %w", name, err)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is no longer a regular file, nothing written", name)
	}
	if st.Size() != f.size || !st.ModTime().Equal(f.modTime) {
		return fmt.Errorf("%s changed on disk while editing, nothing written", name)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("stat %s: unexpected file metadata", name)
	}
	if sys.Nlink > 1 {
		return fmt.Errorf("%s has %d hard links; sub replaces the file and would break them, nothing written", name, sys.Nlink)
	}
	return nil
}

func writeTemp(f *file) (string, error) {
	t, err := createTemp(f)
	if err != nil {
		return "", fmt.Errorf("create temp: %w", err)
	}
	name := t.Name()
	_, werr := t.WriteString(f.cur)
	if werr == nil && f.exists {
		st, err := t.Stat()
		if err != nil {
			werr = err
		} else if sys, ok := st.Sys().(*syscall.Stat_t); !ok {
			werr = errors.New("unexpected temp file metadata")
		} else if int(sys.Uid) != f.uid || int(sys.Gid) != f.gid {
			werr = unix.Fchown(int(t.Fd()), f.uid, f.gid)
		}
	}
	if werr == nil && f.exists {
		werr = t.Chmod(f.mode)
	}
	if werr == nil && f.exists {
		werr = copyXattrs(f.path, name)
	}
	if werr == nil {
		werr = t.Sync()
	}
	if cerr := t.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		werr = fmt.Errorf("temp file %s: %w", name, werr)
		if rerr := os.Remove(name); rerr != nil {
			werr = errors.Join(werr, fmt.Errorf("temp file left: %w", rerr))
		}
		return "", werr
	}
	return name, nil
}

// copyXattrs делает атрибуты target такими же, как у source: переносит атрибуты source и снимает те, что target
// получил сам (ACL по умолчанию папки достаётся новому файлу, а у исходного его не было).
func copyXattrs(source, target string) error {
	have, err := listXattrs(source)
	if err != nil {
		return err
	}
	inherited, err := listXattrs(target)
	if err != nil {
		return err
	}
	for _, attr := range inherited {
		if !slices.Contains(have, attr) {
			if err := unix.Removexattr(target, attr); err != nil {
				return fmt.Errorf("remove inherited attribute %s: %w", attr, err)
			}
		}
	}
	for _, attr := range have {
		size, err := unix.Getxattr(source, attr, nil)
		if err != nil {
			return fmt.Errorf("get attribute %s: %w", attr, err)
		}
		value := make([]byte, size)
		got, err := unix.Getxattr(source, attr, value)
		if err != nil {
			return fmt.Errorf("get attribute %s: %w", attr, err)
		}
		if err := unix.Setxattr(target, attr, value[:got], 0); err != nil {
			return fmt.Errorf("set attribute %s: %w", attr, err)
		}
	}
	return nil
}

func listXattrs(path string) ([]string, error) {
	size, err := unix.Listxattr(path, nil)
	if err != nil {
		return nil, fmt.Errorf("list extended attributes of %s: %w", path, err)
	}
	if size == 0 {
		return nil, nil
	}
	list := make([]byte, size)
	n, err := unix.Listxattr(path, list)
	if err != nil {
		return nil, fmt.Errorf("list extended attributes of %s: %w", path, err)
	}
	var attrs []string
	for attr := range strings.SplitSeq(string(list[:n]), "\x00") {
		if attr != "" {
			attrs = append(attrs, attr)
		}
	}
	return attrs, nil
}

// createTemp создаёт временный файл рядом с целью. Права нового файла задаёт система по umask и ACL папки, как у
// любого созданного; os.CreateTemp дал бы 0600.
func createTemp(f *file) (*os.File, error) {
	dir, name := filepath.Dir(f.path), "."+filepath.Base(f.path)+".sub-"
	if f.exists {
		return os.CreateTemp(dir, name+"*")
	}
	return os.OpenFile(filepath.Join(dir, fmt.Sprintf("%s%x", name, rand.Uint64())), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
}
