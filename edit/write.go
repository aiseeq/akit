package edit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/aiseeq/akit/v2/filelock"
)

var beforeRename = func() {} // место чужой записи в тестах

var lockFile = filelock.LockFile // тесты подставляют отказ файловой системы

// Write записывает изменённые файлы: сначала все во временные рядом с целью, затем переименованием поверх. Если файл
// изменился на диске после чтения, временный не записался или один из файлов не заменился — не меняется ни один.
// Возвращает имена записанных файлов. От других правок план бережёт Lock, взятый до Build.
func (p *Plan) Write() ([]string, error) {
	changed, names, err := p.check()
	if err != nil {
		return nil, err
	}
	swaps := make([]*swap, 0, len(changed))
	// cleanup убирает временные файлы; не удалившийся называется в ошибке, чтобы агент убрал его сам.
	cleanup := func(err error) error {
		for _, s := range swaps {
			if !s.held {
				continue
			}
			if rerr := os.Remove(s.tmp); rerr != nil {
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
		swaps = append(swaps, &swap{file: f, tmp: tmp, held: true})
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
	for i, s := range swaps {
		if err := s.put(i == len(swaps)-1); err != nil {
			return failed(swaps[:i], names, fmt.Errorf("replace %s: %w", names[i], err), cleanup)
		}
	}
	if err := cleanup(nil); err != nil {
		return names, fmt.Errorf("written: %s, but %w", strings.Join(names, ", "), err)
	}
	return names, nil
}

// failed возвращает уже заменённые файлы к прежним; невозвращённые называет.
func failed(done []*swap, names []string, err error, cleanup func(error) error) ([]string, error) {
	var left []string
	for i, s := range slices.Backward(done) {
		if berr := s.takeBack(); berr != nil {
			left = append(left, names[i])
			err = errors.Join(err, fmt.Errorf("take back %s: %w", names[i], berr))
		}
	}
	if len(left) == 0 {
		return nil, cleanup(fmt.Errorf("%w, nothing written", err))
	}
	return left, cleanup(fmt.Errorf("%w; already written: %s", err, strings.Join(left, ", ")))
}

// swap — замена файла его временным. Пока не заменены остальные файлы, прежний лежит под временным именем.
type swap struct {
	*file
	tmp    string
	held   bool        // под именем tmp есть файл: ещё не поставленный новый или прежний
	placed unix.Stat_t // отпечаток нового файла сразу после замены
	unseen error       // почему отпечатка нет
}

// stamp — отпечаток файла, который сейчас на месте. Чтение файла и запись его блоков на диск отпечатка не меняют.
func (s *swap) stamp() (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Lstat(s.path, &st); err != nil {
		return st, fmt.Errorf("stat the new file: %w", err)
	}
	st.Atim, st.Blocks = unix.Timespec{}, 0
	return st, nil
}

// put ставит временный файл на место; после last возвращать уже нечего, и прежний файл не хранится.
func (s *swap) put(last bool) error {
	switch {
	case !s.exists:
		if err := unix.Renameat2(unix.AT_FDCWD, s.tmp, unix.AT_FDCWD, s.path, unix.RENAME_NOREPLACE); err != nil {
			return fmt.Errorf("put the new file: %w", err)
		}
	case !last:
		err := unix.Renameat2(unix.AT_FDCWD, s.tmp, unix.AT_FDCWD, s.path, unix.RENAME_EXCHANGE)
		if err == nil {
			s.placed, s.unseen = s.stamp()
			return nil
		}
		if !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EOPNOTSUPP) {
			return fmt.Errorf("exchange with the new file: %w", err)
		}
		fallthrough // файловая система не умеет менять файлы местами: вернуть прежний не выйдет
	default:
		if err := os.Rename(s.tmp, s.path); err != nil {
			return fmt.Errorf("put the new file: %w", err)
		}
	}
	s.held = false
	s.placed, s.unseen = s.stamp()
	return nil
}

// takeBack отменяет put, если на месте всё ещё поставленный файл: чужую запись поверх него возврат бы стёр.
func (s *swap) takeBack() error {
	flags := uint(unix.RENAME_EXCHANGE)
	if !s.exists {
		flags = unix.RENAME_NOREPLACE
	} else if !s.held {
		return errors.New("the file system keeps no old copy")
	}
	now, err := s.stamp()
	if err := cmp.Or(s.unseen, err); err != nil {
		return fmt.Errorf("is it still ours: %w", err)
	}
	if now != s.placed {
		return errors.New("another program changed it after the replacement, left as it is")
	}
	if err := unix.Renameat2(unix.AT_FDCWD, s.path, unix.AT_FDCWD, s.tmp, flags); err != nil {
		return fmt.Errorf("rename back: %w", err)
	}
	s.held = true
	return nil
}

// lockWait — сколько всего ждать замков. Правка держит свой миллисекунды, а чужая программа может держать папку часами.
var lockWait = 5 * time.Second

// Lock не пускает другие правки в папки файлов до вызова unlock. Его берут до Build и отпускают после Write: тогда
// вторая правка читает файл уже после первой, а не затирает её и не получает отказа. Замок на папке, а не на файле:
// файл при замене становится другим. Где замка нет (сетевая файловая система, папка без права чтения) или его за
// lockWait не отдали, остаётся сверка в Write; путь, которого нет, назовёт Build.
func Lock(edits []Edit) (unlock func(), err error) {
	dirs := map[place]string{}
	for _, e := range edits {
		for _, name := range e.Files {
			path, err := filepath.EvalSymlinks(name)
			if errors.Is(err, os.ErrNotExist) {
				path, err = name, nil // файл ещё не создан
			}
			if err != nil {
				return nil, fmt.Errorf("resolve %s: %w", name, err)
			}
			at, err := placeOf(path)
			if errors.Is(err, os.ErrNotExist) {
				continue // нет и папки
			}
			if err != nil {
				return nil, err
			}
			at.name = ""
			dirs[at] = filepath.Dir(path)
		}
	}
	// Один порядок у всех: две правки с общими папками не ждут друг друга по кругу.
	order := slices.SortedFunc(maps.Keys(dirs), func(a, b place) int {
		return cmp.Or(cmp.Compare(a.dev, b.dev), cmp.Compare(a.ino, b.ino))
	})
	var held []*os.File
	unlock = func() {
		for _, dir := range held {
			filelock.Unlock(dir) // замка могло и не быть
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	for _, at := range order {
		dir, err := os.OpenFile(dirs[at], os.O_RDONLY|unix.O_DIRECTORY, 0)
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOENT) {
			continue // читать папку нельзя или её уже нет
		}
		if err != nil {
			unlock()
			return nil, fmt.Errorf("the directory of an edited file: %w", err)
		}
		held = append(held, dir)
		if err := lockFile(ctx, dir, filelock.Exclusive); err != nil && !withoutLock(err) {
			unlock()
			return nil, fmt.Errorf("the directory of an edited file: %w", err)
		}
	}
	return unlock, nil
}

// withoutLock — отказ, с которым правка идёт дальше: остаётся сверка в Write. Срок вышел или файловая система не даёт
// замка на папке: ENOLCK отвечает сетевая без службы замков, EBADF — NFS, которой для замка нужен файл, открытый на
// запись.
func withoutLock(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errors.ErrUnsupported) ||
		errors.Is(err, unix.ENOLCK) || errors.Is(err, unix.EBADF)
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
		if err := unix.Access(filepath.Dir(f.path), unix.W_OK|unix.X_OK); err != nil {
			return nil, nil, fmt.Errorf("the directory of %s: %w, nothing written", names[i], err)
		}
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
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("stat %s: unexpected file metadata", name)
	}
	// Размер и время бывают прежними и после записи: правка той же длины в тот же такт часов или cp -p.
	if st.Size() != f.size || !st.ModTime().Equal(f.modTime) || sys.Ino != f.ino || sys.Ctim != f.ctime {
		return fmt.Errorf("%s changed on disk while editing, nothing written", name)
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
		werr = copyXattrs(f.path, name)
	}
	if werr == nil && f.exists { // после атрибутов: файлу без права записи атрибут user.* не поставить
		werr = t.Chmod(f.mode)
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
