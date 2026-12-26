package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/aiseeq/akit/v2/proc"
)

// cond — одно условие ожидания. check отвечает, выполнено ли оно сейчас; ошибка — ждать дальше нельзя (нет прав,
// кривой файл). state — что видно сейчас, для ответа по таймауту и об исполнении.
type cond interface {
	check(ctx context.Context) (bool, error)
	String() string
	state() string
}

// fileCond — файл есть и не пуст; папка не пуста, когда в ней есть хоть одна запись: её собственный размер об этом
// не говорит (у пустой он 40 байт на tmpfs и 4096 на ext4).
type fileCond struct {
	path  string
	size  int64
	seen  bool
	dir   bool
	ready bool
}

func (c *fileCond) check(context.Context) (bool, error) {
	st, err := os.Stat(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		c.seen = false
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s: %w", c, err)
	}
	c.seen, c.size, c.dir, c.ready = true, st.Size(), st.IsDir(), st.Size() > 0
	if c.dir {
		c.ready, err = hasEntries(c.path)
		if errors.Is(err, fs.ErrNotExist) { // removed since the Stat
			c.seen = false
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("%s: %w", c, err)
		}
	}
	return c.ready, nil
}

func hasEntries(dir string) (bool, error) {
	f, err := os.Open(dir)
	if err != nil {
		return false, fmt.Errorf("open directory: %w", err)
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read directory: %w", err)
	}
	return len(names) > 0, nil
}

func (c *fileCond) String() string { return "file " + c.path }

func (c *fileCond) state() string {
	if !c.seen {
		return "absent"
	}
	if c.dir {
		if c.ready {
			return "directory with entries"
		}
		return "empty directory"
	}
	return fmt.Sprintf("%d bytes", c.size)
}

// goneCond — пути нет.
type goneCond struct {
	path string
	size int64
	gone bool
}

func (c *goneCond) check(context.Context) (bool, error) {
	st, err := os.Lstat(c.path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) { // ENOTDIR: a file has taken the place of the directory
		c.gone = true
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s: %w", c, err)
	}
	c.size = st.Size()
	return false, nil
}

func (c *goneCond) String() string { return "gone " + c.path }

func (c *goneCond) state() string {
	if c.gone {
		return "removed"
	}
	return fmt.Sprintf("still there, %d bytes", c.size)
}

// lineCond — в файле есть строка по регулярному выражению. Файл читается с места прошлой проверки; заменён (mv,
// перезапись на месте) — читается сначала. Недописанная последняя строка тоже проверяется.
type lineCond struct {
	re   *regexp.Regexp
	path string
	progress
	file    os.FileInfo // прочитанный файл: другой inode — файл заменён
	settled bool        // время файла при чтении было давним: следующая запись его сменит
	hit     string
	hitLine int
	absent  bool
	skipped bool // начато с --new или --after: повтор вызова должен продолжить с той же строки
}

// progress — что уже прочитано.
type progress struct {
	off     int64  // сколько байт прочитано целыми строками
	lines   int    // сколько это строк
	text    []byte // они сами, пока их не больше verifyLen, дальше только начало
	edge    []byte // байты перед off
	tail    []byte // недописанная последняя строка
	matched bool   // tail уже сверен с выражением
	partial bool   // tail начат до старта (--new, --after) и не в счёт, пока не кончится
	last    string // короткая последняя непустая строка — для ответа
}

// markLen — сколько байт начала и края прочитанного сверяется, чтобы узнать перезапись на месте.
const markLen = 64

// verifyLen — до этого размера прочитанное сверяется целиком: файл состояния переписывают на месте той же длины, с тем
// же началом и концом. Больший файл — журнал, у него сверяются только начало и край.
const verifyLen = 256 << 10

// readLen — по столько читается большой файл: в памяти он целиком не нужен.
const readLen = 1 << 20

// mtimeGrain — две записи ближе этого могут оставить файлу одно время.
const mtimeGrain = 2 * time.Second

// newLineCond — условие line. onlyNew (--new): прежнее содержимое файла не в счёт, только дописанное после старта;
// after > 0 (--after N): не в счёт первые N строк — так повтор вызова продолжает с места прошлого.
func newLineCond(expr, path string, onlyNew bool, after int) (*lineCond, error) {
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("line %q: %w", expr, err)
	}
	c := &lineCond{re: re, path: path}
	if onlyNew || after > 0 {
		c.skipped = true
		if err := c.skipLines(onlyNew, after); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// open does not wait for a writer of a pipe and refuses what cannot be read again from its start. The null device is an
// empty file that never gets a line: a wait for one is a pause.
func (c *lineCond) open() (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(c.path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", c, err)
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() && !st.IsDir() && c.path != os.DevNull {
		err = errors.New("not a regular file")
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%s: %w", c, err)
	}
	return f, st, nil
}

// skipLines пропускает все целые строки файла (all) или первые n; неполная последняя строка, которую они
// покрывают, пропускается целиком, когда допишется. В файле меньше n строк — это уже другой файл: он в счёт весь.
func (c *lineCond) skipLines(all bool, n int) error {
	f, st, err := c.open()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	rest, enough, err := c.readLines(f, st, func(line []byte) bool {
		c.seeLast(line)
		return !all && c.lines == n
	})
	if err != nil {
		return err
	}
	c.file = st
	if enough {
		return nil
	}
	if c.partial = len(rest) > 0 && (all || n == c.lines+1); c.partial {
		c.tail = rest
	} else if !all {
		c.progress = progress{}
	}
	return nil
}

// readLines gives take the whole lines after off, until it says enough; rest is the unfinished line after them.
func (c *lineCond) readLines(f *os.File, st os.FileInfo, take func(line []byte) bool) (rest []byte, enough bool, err error) {
	size := min(max(st.Size()-c.off, 0)+1, readLen) // one byte more, to see the end of the file in one call
	for {
		data := make([]byte, size)
		n, err := f.ReadAt(data, c.off)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, false, fmt.Errorf("%s: %w", c, err)
		}
		atEnd, data := err != nil, data[:n]
		end := 0
		for !enough {
			next := bytes.IndexByte(data[end:], '\n') + 1
			if next == 0 {
				break
			}
			c.lines++
			enough = take(data[end : end+next])
			end += next
		}
		c.consumed(data[:end])
		if enough || atEnd {
			return bytes.Clone(data[end:]), enough, nil
		}
		if end == 0 {
			size *= 2 // the line is longer
		}
	}
}

// consumed — прочитаны целые строки chunk: off вперёд, метки прочитанного — по ним.
func (c *lineCond) consumed(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	c.off += int64(len(chunk))
	c.edge = bytes.Clone(chunk[max(0, len(chunk)-markLen):])
	if c.off <= verifyLen {
		c.text = append(c.text, chunk...)
	} else if len(c.text) != markLen {
		c.text = bytes.Clone(append(c.text, chunk[:min(markLen, len(chunk))]...)[:markLen])
	}
}

// change — что стало с прочитанным.
type change int

const (
	intact  change = iota // на месте
	edited                // переписано на месте, первая строка прежняя
	another               // другой файл: другой inode, короче прочитанного, другая первая строка или переписанный журнал
)

// compare is not grown.Check: it reads a short file whole and tells an edit in place from a new run by the first line.
func (c *lineCond) compare(f *os.File, st os.FileInfo) (change, error) {
	if c.file != nil && !os.SameFile(c.file, st) {
		return another, nil
	}
	for _, m := range []struct {
		at   int64
		want []byte
	}{{0, c.text}, {c.off - int64(len(c.edge)), c.edge}} {
		got := make([]byte, len(m.want))
		if _, err := f.ReadAt(got, m.at); errors.Is(err, io.EOF) { // cut since the Stat
			return another, nil
		} else if err != nil {
			return another, fmt.Errorf("%s: %w", c, err)
		}
		switch {
		case bytes.Equal(got, m.want):
		case c.off <= verifyLen && sameStart(got, m.want):
			return edited, nil
		default:
			return another, nil
		}
	}
	return intact, nil
}

// sameStart — первая строка прежняя: файл правили. Другая — в тот же файл пишет новый запуск, и прежних строк в нём нет,
// даже когда такая же стоит на том же месте.
func sameStart(got, want []byte) bool {
	n := min(bytes.IndexByte(want, '\n')+1, markLen)
	return bytes.Equal(got[:n], want[:n])
}

func (c *lineCond) check(context.Context) (bool, error) {
	st, err := os.Stat(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		c.absent = true
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s: %w", c, err)
	}
	if c.unchanged(st) {
		c.absent = false
		return false, nil
	}
	return c.checkContent()
}

// unchanged — всё, что есть в файле, уже прочитано и сверено. Прочитанное длиннее прежнего размера — файл дописали
// между его Stat и чтением: дописанное могли срезать с прежним временем.
func (c *lineCond) unchanged(st os.FileInfo) bool {
	return c.settled && os.SameFile(c.file, st) && c.file.ModTime().Equal(st.ModTime()) &&
		c.file.Size() == st.Size() && st.Size() == c.off+int64(len(c.tail)) &&
		(len(c.tail) == 0 || c.partial || c.matched)
}

func (c *lineCond) checkContent() (bool, error) {
	f, st, err := c.open()
	if errors.Is(err, fs.ErrNotExist) {
		c.absent = true
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	c.absent = false
	became, err := c.compare(f, st)
	if err != nil {
		return false, err
	}
	var old []byte // строки до правки на месте: какая осталась прежней, та не новая
	switch became {
	case intact:
	case edited:
		old = c.text
		tail, partial := c.tail, c.partial
		c.progress = progress{}
		c.tail, c.partial = tail, partial
	case another:
		c.progress = progress{}
	}
	c.file, c.settled = st, time.Since(st.ModTime()) > mtimeGrain
	rest, found, err := c.readLines(f, st, func(line []byte) bool {
		c.seeLast(line)
		n := bytes.IndexByte(old, '\n') + 1
		was := old[:n]
		old = old[n:]
		if n == 0 && c.partial {
			c.partial = false
			if bytes.HasPrefix(line, c.tail) {
				return false
			}
		}
		return !(n > 0 && bytes.Equal(line, was)) && c.match(bytes.TrimRight(line, "\r\n"), c.lines)
	})
	if err != nil || found {
		return found, err
	}
	if len(old) > 0 || !bytes.HasPrefix(rest, c.tail) {
		c.partial = false // начатую до старта строку срезали, на её месте новая
	}
	if !bytes.Equal(rest, c.tail) {
		c.tail, c.matched = rest, false
	}
	if c.partial || c.matched || len(c.tail) == 0 {
		return false, nil
	}
	c.matched = true
	c.seeLast(c.tail)
	return c.match(c.tail, c.lines+1), nil
}

func (c *lineCond) seeLast(line []byte) {
	if s := shortBytes(line); s != "" {
		c.last = s
	}
}

func (c *lineCond) match(line []byte, n int) bool {
	if !c.re.Match(line) {
		return false
	}
	c.hit, c.hitLine = string(line), n
	return true
}

func (c *lineCond) String() string { return fmt.Sprintf("line '%s' in %s", c.re, c.path) }

// resume — сколько строк пропустить повтору (--after): прочитанные и начатая до старта неполная. Файла нет — тот, что
// появится, в счёт весь.
func (c *lineCond) resume() int {
	if c.absent {
		return 0
	}
	if c.partial {
		return c.lines + 1
	}
	return c.lines
}

func (c *lineCond) state() string {
	if c.hitLine > 0 {
		return fmt.Sprintf("line %d: %s", c.hitLine, short(c.hit))
	}
	if c.absent {
		return "file absent"
	}
	if c.partial {
		return fmt.Sprintf("%d lines and one begun before the start, last: %s", c.lines, c.last)
	}
	return fmt.Sprintf("%d lines, last: %s", c.lines, c.last)
}

// exitCond — процессы завершились. Процесс сверяется по времени старта: pid, занятый новым процессом, — уже конец.
type exitCond struct {
	pids   []int
	start  map[int]string
	comm   map[int]string
	left   []int
	absent []int // не было уже на старте: опечатка в pid выглядит так же, как конец процесса
}

func newExitCond(pids []int) (*exitCond, error) {
	c := &exitCond{pids: pids, start: map[int]string{}, comm: map[int]string{}}
	for _, pid := range pids {
		st, err := proc.ReadStat("/proc", pid)
		if proc.Gone(err) {
			c.absent = append(c.absent, pid) // уже завершился: ждать нечего
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("exit %d: %w", pid, err)
		}
		if st.Ended() {
			c.absent = append(c.absent, pid)
			continue
		}
		c.start[pid], c.comm[pid] = st.Start, st.Comm
	}
	return c, nil
}

func (c *exitCond) check(context.Context) (bool, error) {
	c.left = c.left[:0]
	for _, pid := range c.pids {
		start, ok := c.start[pid]
		if !ok {
			continue
		}
		st, err := proc.ReadStat("/proc", pid)
		if proc.Gone(err) {
			delete(c.start, pid)
			continue
		}
		if err != nil {
			return false, fmt.Errorf("exit %d: %w", pid, err)
		}
		if st.Start != start || st.Ended() {
			// pid занят новым процессом, или процесс завершился, а родитель его ещё не прибрал
			delete(c.start, pid)
			continue
		}
		c.comm[pid] = st.Comm // after an exec it is another program
		c.left = append(c.left, pid)
	}
	return len(c.left) == 0, nil
}

func (c *exitCond) String() string {
	s := make([]string, len(c.pids))
	for i, pid := range c.pids {
		s[i] = fmt.Sprint(pid)
	}
	return "exit " + strings.Join(s, " ")
}

func (c *exitCond) state() string {
	var parts []string
	if len(c.left) == 0 {
		parts = append(parts, "exited")
	} else {
		s := make([]string, len(c.left))
		for i, pid := range c.left {
			s[i] = fmt.Sprintf("%d (%s)", pid, c.comm[pid])
		}
		parts = append(parts, "running: "+strings.Join(s, ", "))
	}
	if len(c.absent) > 0 {
		s := make([]string, len(c.absent))
		for i, pid := range c.absent {
			s[i] = fmt.Sprint(pid)
		}
		parts = append(parts, "not running at start: "+strings.Join(s, " "))
	}
	return strings.Join(parts, ", ")
}

// timeCond — наступило время.
type timeCond struct {
	at  time.Time
	now func() time.Time
}

func (c *timeCond) check(context.Context) (bool, error) { return !c.now().Before(c.at), nil }

func (c *timeCond) String() string { return "time " + c.at.Format("02.01 15:04:05") }

func (c *timeCond) state() string {
	if left := c.at.Sub(c.now()); left > 0 {
		return "in " + left.Round(time.Second).String()
	}
	return "reached"
}

var cancelByStopWithObserver = proc.CancelByStopWithObserver

// background — условие, которое ждёт своей команды, не задерживая остальные.
type background interface {
	attach(commands context.Context, wake chan<- struct{}) // сколько живут его команды и куда сообщать, что его пора проверить
	settle()                                               // дождаться конца начатой команды; её итог отдаст следующий check
}

// okCond — команда bash вышла с кодом 0. Запускается не чаще раза в every.
type okCond struct {
	cmd         string
	every       time.Duration
	next        time.Time
	now         func() time.Time
	commands    context.Context
	wake        chan<- struct{}
	running     chan okRun // начатый запуск
	runs        int
	code        int
	out         string
	lastCommand *exec.Cmd
}

// okRun — конец одного запуска.
type okRun struct {
	cmd      *exec.Cmd
	out      string
	err      error // чем кончилась сама команда
	stopErr  error // не остановлено то, что она оставила
	degraded bool
}

func (c *okCond) attach(commands context.Context, wake chan<- struct{}) {
	c.commands, c.wake = commands, wake
}

func (c *okCond) settle() {
	if c.running != nil {
		c.running <- <-c.running
	}
}

// signalWake never blocks: a wake that is not taken yet covers this one too.
func signalWake(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (c *okCond) check(ctx context.Context) (bool, error) {
	if c.running != nil {
		select {
		case run := <-c.running:
			c.running = nil
			if ok, err := c.ended(run); ok || err != nil {
				return ok, err
			}
		default:
			return false, nil
		}
	}
	if ctx.Err() != nil || c.now().Before(c.next) {
		return false, nil
	}
	c.next = c.now().Add(c.every)
	running, wake := make(chan okRun, 1), c.wake
	c.running = running
	time.AfterFunc(c.every, func() { signalWake(wake) }) // a tick may come just before next
	go func() {
		running <- runOnce(c.commands, c.cmd)
		signalWake(wake)
	}()
	return false, nil
}

func runOnce(ctx context.Context, command string) (run okRun) {
	cmd := exec.CommandContext(ctx, "bash", "-c", command)
	run.cmd = cmd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if run.stopErr = cancelByStopWithObserver(cmd, 0, syscall.SIGKILL, func(degraded bool, _ error) { run.degraded = degraded }); run.stopErr != nil {
		return run
	}
	cmd.WaitDelay = 100 * time.Millisecond
	var out outputEnd
	cmd.Stdout, cmd.Stderr = &out, &out
	run.err = cmd.Run()
	run.out = lastLine(out)
	if cmd.Process != nil {
		// Bash may have exited while commands it started are still running.
		_, run.stopErr = proc.StopChildGroup(cmd, 0, syscall.SIGKILL)
	}
	return run
}

// outputEnd keeps the end of the output of a command, however much it writes.
type outputEnd []byte

const outputEndLen = 64 << 10

func (o *outputEnd) Write(p []byte) (int, error) {
	*o = append(*o, p...)
	if extra := len(*o) - outputEndLen; extra > outputEndLen {
		*o = append((*o)[:0], (*o)[extra:]...)
	}
	return len(p), nil
}

func (c *okCond) ended(run okRun) (bool, error) {
	c.lastCommand = run.cmd
	if run.degraded {
		fmt.Fprintln(os.Stderr, "остановлен только прямой потомок: pidfd недоступен")
	}
	if run.stopErr != nil {
		return false, fmt.Errorf("%s: stop leftover processes: %w", c, run.stopErr)
	}
	if run.err == nil || errors.Is(run.err, exec.ErrWaitDelay) { // ErrWaitDelay: the command itself succeeded
		c.runs, c.code, c.out = c.runs+1, 0, run.out
		return true, nil
	}
	if c.commands.Err() != nil {
		// запуск оборван концом самого ожидания: в ответе остаётся прошлый целый запуск
		return false, nil
	}
	c.runs++
	c.out = run.out
	var exitErr *exec.ExitError
	if errors.As(run.err, &exitErr) {
		c.code = exitErr.ExitCode()
		return false, nil
	}
	return false, fmt.Errorf("%s: %w", c, run.err)
}

func (c *okCond) String() string { return fmt.Sprintf("ok '%s'", short(c.cmd)) }

func (c *okCond) state() string {
	if c.runs == 0 {
		return "no run finished yet"
	}
	return fmt.Sprintf("%d run(s), last exit %d, output: %s", c.runs, c.code, short(c.out))
}

// lastLine — последняя непустая строка вывода.
func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// short — строка не длиннее 200 рун.
func short(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= 200 {
		return string(r)
	}
	return string(r[:200]) + fmt.Sprintf("…(+%d)", len(r)-200)
}

func shortBytes(b []byte) string {
	b = bytes.TrimSpace(b)
	end := 0
	for range 200 {
		if end == len(b) {
			return string(b)
		}
		_, size := utf8.DecodeRune(b[end:])
		end += size
	}
	if end == len(b) {
		return string(b)
	}
	if len(b) <= 4096 {
		return string(b[:end]) + fmt.Sprintf("…(+%d)", utf8.RuneCount(b)-200)
	}
	return string(b[:end]) + "…"
}

// idleCond — машина разгрузилась по правилу graft: одна копия правила, в graft.
// --local: иначе при remote_heavy проекта graft ждал бы разгрузки другой машины. graft ждёт сам, поэтому он
// запускается один раз в фоне, а check только смотрит, вышел ли он.
type idleCond struct {
	graft    string
	commands context.Context
	wake     chan<- struct{}
	done     chan error // итог graft; остаётся здесь и после check
	out      syncBuf
	queue    string // последнее слово graft при последней проверке: остановленный пишет уже не об очереди
	met      bool
}

// syncBuf — вывод graft: пишут горутины exec, читает state.
type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

func (c *idleCond) attach(commands context.Context, wake chan<- struct{}) {
	c.commands, c.wake = commands, wake
}

func (c *idleCond) settle() {
	if c.done != nil {
		c.done <- <-c.done
	}
}

// graftStop — сколько graft даётся, чтобы уйти из очереди самому; столько он может задержать ответ.
const graftStop = 300 * time.Millisecond

func (c *idleCond) start() error {
	cmd := exec.CommandContext(c.commands, c.graft, "exec", "--heavy", "--local", "--", "true")
	if err := proc.CancelByStop(cmd, graftStop, syscall.SIGTERM); err != nil {
		return fmt.Errorf("idle: %w", err)
	}
	cmd.WaitDelay = 2 * graftStop // after the stop above; the output may be held by what graft has left
	cmd.Stdout, cmd.Stderr = &c.out, &c.out
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("idle: %w", err)
	}
	done, wake := make(chan error, 1), c.wake
	c.done = done
	go func() {
		done <- cmd.Wait()
		signalWake(wake)
	}()
	return nil
}

func (c *idleCond) check(context.Context) (bool, error) {
	if c.commands.Err() != nil { // stopped: what it says now is not about the machine
		return false, nil
	}
	if c.done == nil {
		if err := c.start(); err != nil {
			return false, err
		}
	}
	select {
	case err := <-c.done:
		c.done <- err
		if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
			return false, fmt.Errorf("idle: graft exec --heavy: %w: %s", err, lastLine(c.out.Bytes()))
		}
		c.met = true
	default:
		c.queue = lastLine(c.out.Bytes())
	}
	return c.met, nil
}

func (c *idleCond) String() string { return "idle" }

func (c *idleCond) state() string {
	if c.met {
		return "machine calm"
	}
	return "graft queue: " + short(c.queue)
}
