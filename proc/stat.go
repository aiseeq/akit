// Package proc читает процессы из /proc: поля stat, снимок всех процессов
// и владельца процесса — сессию агента по CLAUDE_PID в окружении и по scope
// сессии в cgroup (agents.slice/agent-<имя>-<pid>.scope, так их запускает cl).
package proc

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// Stat — нужные поля /proc/<pid>/stat.
type Stat struct {
	Comm                             string
	State                            string // поле 3: R, S, D, Z (завершился, родитель ещё не прибрал) …
	Ppid                             int
	Pgid                             int
	Sid                              int
	TTY                              int64 // tty_nr: device number
	Flags                            uint64
	MinFlt, CMinFlt, MajFlt, CMajFlt uint64
	UTime, STime                     uint64 // CPU time in ticks (USER_HZ)
	CUTime, CSTime                   int64  // waited-for children's CPU time in ticks (USER_HZ)
	// Threads — поле 20: сколько потоков ещё живо, считая главный.
	Threads                     int
	Start                       string // поле 22, время старта в тиках с загрузки
	StartCode, EnvStart, EnvEnd uint64
}

// Ended сообщает, что процесс завершился целиком. Состояние Z ядро показывает и
// тогда, когда вышел только главный поток: остальные ещё работают, дети ещё его.
func (s Stat) Ended() bool {
	return s.State == "X" || s.State == "Z" && s.Threads <= 1
}

// ReadStat читает /proc/<pid>/stat. Ошибка — процесса нет (или он недоступен).
func ReadStat(procRoot string, pid int) (Stat, error) {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return Stat{}, fmt.Errorf("stat pid %d: %w", pid, err)
	}
	return ParseStatBytes(b)
}

// ParseStat parses a /proc/<pid>/stat line. Comm may contain spaces and parentheses.
func ParseStat(s string) (Stat, error) {
	return ParseStatBytes([]byte(s))
}

// ParseStatBytes parses /proc/<pid>/stat bytes into an owned Stat value.
func ParseStatBytes(data []byte) (Stat, error) {
	var st Stat
	err := ScanStat(data, func(r StatRecord) {
		st = Stat{
			Comm: string(r.Comm), State: string(r.State), Ppid: r.Ppid, Pgid: r.Pgid, Sid: r.Sid,
			TTY: r.TTY, Flags: r.Flags, MinFlt: r.MinFlt, CMinFlt: r.CMinFlt,
			MajFlt: r.MajFlt, CMajFlt: r.CMajFlt, UTime: r.UTime, STime: r.STime,
			CUTime: r.CUTime, CSTime: r.CSTime, Threads: r.Threads, Start: string(r.Start),
			StartCode: r.StartCode, EnvStart: r.EnvStart, EnvEnd: r.EnvEnd,
		}
	})
	return st, err
}
