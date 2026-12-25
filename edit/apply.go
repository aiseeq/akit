package edit

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// maxLines — сколько номеров строк показывать в ответе на одно место, остальное — «…».
const maxLines = 8

// maxQuote — сколько знаков искомой строки показывать в отказе.
const maxQuote = 200

// Hit — совпадения правки в одном файле: номера строк файла, каким он остался на диске.
type Hit struct {
	File  string
	Lines []int

	offs []int // смещения мест в тексте после step первых правок файла
	step int
}

// Result — итог одной правки по всем её файлам.
type Result struct {
	Edit  Edit
	Found int
	Hits  []Hit
	Hints []Hit // нашлось меньше ожидаемого: строки, где текст сходится без учёта пробелов и отступов

	escaped escapedText // не нашлось нигде, и без учёта пробелов тоже
}

// OK — совпало ли число с ожидаемым.
func (r Result) OK() bool { return r.Found == r.Edit.Want }

// file — содержимое файла в памяти и его снимок на момент чтения, чтобы не затереть чужую правку.
type file struct {
	path    string // куда писать: путь после разворота симлинков
	place   place
	exists  bool // был на диске при чтении; иначе Write создаёт его
	orig    string
	cur     string
	steps   []splices // правки, которые привели orig к cur
	mode    fs.FileMode
	size    int64
	modTime time.Time
	ino     uint64
	ctime   syscall.Timespec
	uid     int
	gid     int
}

// place узнаёт файл, как бы его ни назвали и есть ли он на диске: папка на диске и имя в ней.
type place struct {
	dev, ino uint64
	name     string
}

func placeOf(path string) (place, error) {
	var st unix.Stat_t
	if err := unix.Stat(filepath.Dir(path), &st); err != nil {
		return place{}, fmt.Errorf("stat the directory of %s: %w", path, err)
	}
	return place{dev: st.Dev, ino: st.Ino, name: filepath.Base(path)}, nil
}

// Plan — все правки, посчитанные в памяти. Файлы не тронуты, пока не вызван Write.
type Plan struct {
	Results []Result
	files   map[string]*file
	order   []string // файлы в порядке первого упоминания
}

// OK — сошлось ли число совпадений у всех правок.
func (p *Plan) OK() bool {
	for i := range p.Results {
		if !p.Results[i].OK() {
			return false
		}
	}
	return true
}

// Build читает файлы и применяет правки по порядку в памяти; каждая правка видит файл таким, каким его оставили
// предыдущие. Ошибка — только чтение файла; расхождение числа совпадений — в Results.
func Build(edits []Edit) (*Plan, error) {
	p := &Plan{files: map[string]*file{}}
	for _, e := range edits {
		before := map[*file]string{} // тексты файлов до этой правки
		res := Result{Edit: e}
		if e.Create && (e.Old != "" || len(e.Files) != 1 || e.Want != 1) {
			return nil, fmt.Errorf("create edit needs empty OLD, one FILE, and one match")
		}
		var names []string // без повторов: второе имя того же файла искало бы в уже заменённом
		for _, name := range e.Files {
			var f *file
			var err error
			if e.Create {
				f, err = p.loadForCreate(name)
			} else {
				f, err = p.load(name)
			}
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(names, func(other string) bool { return p.files[other] == f }) {
				continue
			}
			names = append(names, name)
			old, repl := e.textsFor(f.cur)
			found := splices{at: []int{0}, oldLen: len(old), newLen: len(repl)}
			if !e.Create {
				found.at = indexAll(f.cur, old)
			}
			if len(found.at) > 0 {
				res.Found += len(found.at)
				res.Hits = append(res.Hits, Hit{File: name, offs: slices.Clone(found.at), step: len(f.steps)})
			}
			before[f] = f.cur
			f.apply(found, repl)
		}
		res.Edit.Files = names
		if res.Found < e.Want {
			res.Hints = p.nearMisses(res, before)
		}
		if res.Found == 0 && len(res.Hints) == 0 {
			res.escaped = p.escaped(res.Edit)
		}
		p.Results = append(p.Results, res)
	}
	p.number()
	return p, nil
}

// apply заменяет найденные места; без них файл остаётся прежним.
func (f *file) apply(found splices, repl string) {
	if len(found.at) == 0 {
		return
	}
	var b strings.Builder
	b.Grow(len(f.cur) + len(found.at)*(found.newLen-found.oldLen))
	last := 0
	for _, i := range found.at {
		b.WriteString(f.cur[last:i])
		b.WriteString(repl)
		last = i + found.oldLen
	}
	b.WriteString(f.cur[last:])
	f.cur, f.steps = b.String(), append(f.steps, found)
}

func (p *Plan) load(name string) (*file, error) {
	if f, ok := p.files[name]; ok {
		return f, nil
	}
	path, err := filepath.EvalSymlinks(name)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	at, err := placeOf(path)
	if err != nil {
		return nil, err
	}
	// Один файл под двумя именами (симлинк и цель) — одно содержимое, иначе вторая запись затрёт первую.
	if f := p.byPlace(at); f != nil {
		p.files[name] = f
		return f, nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", name, err)
	}
	f, err := existing(name, path, st)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	f.place, f.orig, f.cur = at, string(data), string(data)
	p.add(name, f)
	return f, nil
}

// loadForCreate берёт только отсутствующий путь или пустой обычный файл, которых в плане ещё нет.
func (p *Plan) loadForCreate(name string) (*file, error) {
	dir, base := filepath.Split(name) // filepath.Dir свернул бы «ссылка/..» по тексту, а не по диску
	if base == "" || base == "." || base == ".." {
		return nil, fmt.Errorf("%s: not a regular file", name)
	}
	dir, err := filepath.EvalSymlinks(cmp.Or(dir, "."))
	if err != nil {
		return nil, fmt.Errorf("parent of %s: %w", name, err)
	}
	path := filepath.Join(dir, base)
	at, err := placeOf(path)
	if err != nil {
		return nil, err
	}
	if p.byPlace(at) != nil {
		return nil, fmt.Errorf("%s: another edit already changes the file to create", name)
	}
	f := &file{path: path}
	st, err := os.Lstat(path)
	if err == nil {
		if f, err = existing(name, path, st); err != nil {
			return nil, err
		}
		if st.Size() != 0 {
			return nil, fmt.Errorf("%s: OLD is empty", name)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("stat %s: %w", name, err)
	}
	f.place = at
	p.add(name, f)
	return f, nil
}

// existing — снимок обычного файла без содержимого.
func existing(name, path string, st fs.FileInfo) (*file, error) {
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", name)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("stat %s: unexpected file metadata", name)
	}
	return &file{
		path: path, exists: true, mode: st.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky),
		size: st.Size(), modTime: st.ModTime(), ino: sys.Ino, ctime: sys.Ctim, uid: int(sys.Uid), gid: int(sys.Gid),
	}, nil
}

func (p *Plan) byPlace(at place) *file {
	for _, f := range p.files {
		if f.place == at {
			return f
		}
	}
	return nil
}

func (p *Plan) add(name string, f *file) {
	p.files[name] = f
	p.order = append(p.order, name)
}

// nearMisses — места, где Old сходится без учёта пробелов и отступов, кроме уже найденных точно; before — тексты
// файлов, в которых правка искала.
func (p *Plan) nearMisses(r Result, before map[*file]string) []Hit {
	var out []Hit
	for _, name := range r.Edit.Files {
		f := p.files[name]
		text, step := before[f], len(f.steps)
		var exact []int
		for _, h := range r.Hits {
			if h.File == name {
				exact, step = lineNumbers(text, h.offs), h.step
			}
		}
		old, _ := r.Edit.textsFor(text)
		loose, blank := looseLines(text, old)
		loose = slices.DeleteFunc(loose, func(line int) bool {
			_, found := slices.BinarySearch(exact, line-blank)
			return found
		})
		if len(loose) > 0 {
			out = append(out, Hit{File: name, offs: lineStarts(text, loose), step: step})
		}
	}
	return out
}

// indexAll — смещения непересекающихся вхождений old слева направо.
func indexAll(s, old string) []int {
	var at []int
	for from := 0; ; {
		i := strings.Index(s[from:], old)
		if i < 0 {
			return at
		}
		at = append(at, from+i)
		from += i + len(old)
	}
}

// looseLines ищет old построчно без учёта пробелов: отступы и пробельные промежутки внутри строки сжимаются в один
// пробел. Самые частые промахи агента — отступ, табы против пробелов и выравнивание gofmt. Возвращает номера строк
// начала таких мест и сколько пустых строк в начале old пропущено.
func looseLines(s, old string) (lines []int, blank int) {
	want := trimLines(old)
	for len(want) > 0 && want[0] == "" {
		want = want[1:]
		blank++
	}
	if len(want) == 0 {
		return nil, blank
	}
	have := trimLines(s)
	for i := 0; i+len(want) <= len(have); i++ {
		if linesMatch(have[i:i+len(want)], want) {
			lines = append(lines, i+1)
		}
	}
	return lines, blank
}

func trimLines(s string) []string {
	parts := strings.Split(s, "\n")
	for i, p := range parts {
		parts[i] = strings.Join(strings.Fields(p), " ")
	}
	return parts
}

// linesMatch сравнивает строки; первая и последняя строка искомого могут быть хвостом и началом строки файла,
// как при поиске подстроки.
func linesMatch(have, want []string) bool {
	last := len(want) - 1
	for j, w := range want {
		h := have[j]
		switch {
		case last == 0:
			if !strings.Contains(h, w) {
				return false
			}
		case j == 0:
			if !strings.HasSuffix(h, w) {
				return false
			}
		case j == last:
			if !strings.HasPrefix(h, w) {
				return false
			}
		case h != w:
			return false
		}
	}
	return true
}
