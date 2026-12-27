package proc

import (
	"bytes"
	"errors"
	"fmt"
)

// StatRecord holds fields borrowed from a /proc/<pid>/stat byte slice.
// Comm aliases the input and remains valid while the input remains valid.
type StatRecord struct {
	Comm                             []byte
	State                            byte
	Ppid, Pgid, Sid                  int
	TTY                              int64
	Flags                            uint64
	MinFlt, CMinFlt, MajFlt, CMajFlt uint64
	UTime, STime                     uint64
	CUTime, CSTime                   int64
	Threads                          int
	Start                            []byte
	StartCode, EnvStart, EnvEnd      uint64
}

// statFieldsLeast is through the start time: every kernel has these.
const statFieldsLeast = 20

// ScanStat parses /proc/<pid>/stat without allocating. It calls visit once
// with a record whose Comm and Start slices borrow data.
func ScanStat(data []byte, visit func(StatRecord)) error {
	left := bytes.IndexByte(data, '(')
	right := bytes.LastIndexByte(data, ')')
	if left < 0 || right < left || right+2 > len(data) {
		return errors.New("stat: missing comm")
	}
	f := statFields{data: data, at: right + 2}
	r := StatRecord{Comm: data[left+1 : right]}
	if state := f.next(); len(state) > 0 {
		r.State = state[0]
	}
	r.Ppid = int(f.signed("ppid"))
	r.Pgid = int(f.signed("pgid"))
	r.Sid = int(f.signed("sid"))
	r.TTY = f.signed("tty_nr")
	f.skip(1) // tpgid
	r.Flags = f.unsigned("flags")
	r.MinFlt = f.unsigned("minflt")
	r.CMinFlt = f.unsigned("cminflt")
	r.MajFlt = f.unsigned("majflt")
	r.CMajFlt = f.unsigned("cmajflt")
	r.UTime = f.unsigned("utime")
	r.STime = f.unsigned("stime")
	r.CUTime = f.signed("cutime")
	r.CSTime = f.signed("cstime")
	f.skip(2) // priority, nice
	r.Threads = int(f.signed("num_threads"))
	f.skip(1) // itrealvalue
	r.Start = f.next()
	f.skip(3) // vsize, rss, rsslim
	r.StartCode = f.unsigned("startcode")
	f.skip(23) // endcode to arg_end
	r.EnvStart = f.unsigned("env_start")
	r.EnvEnd = f.unsigned("env_end")
	if f.count < statFieldsLeast {
		return fmt.Errorf("stat: fields %d, need %d", f.count, statFieldsLeast)
	}
	if f.bad != "" {
		return fmt.Errorf("stat: %s", f.bad)
	}
	visit(r)
	return nil
}

// statFields gives the fields one after another. Those after the last one are empty and read as zero.
type statFields struct {
	data  []byte
	at    int
	count int
	bad   string // the first field that is not its number
}

func (f *statFields) next() []byte {
	begin := f.at
	for begin < len(f.data) && statBlank(f.data[begin]) {
		begin++
	}
	end := begin
	for end < len(f.data) && !statBlank(f.data[end]) {
		end++
	}
	f.at = end
	if end > begin {
		f.count++
	}
	return f.data[begin:end]
}

func (f *statFields) skip(n int) {
	for range n {
		f.next()
	}
}

func (f *statFields) signed(name string) int64 {
	field := f.next()
	n, ok := signed64(field)
	if !ok && len(field) > 0 && f.bad == "" {
		f.bad = name
	}
	return n
}

func (f *statFields) unsigned(name string) uint64 {
	field := f.next()
	n, ok := unsigned64(field)
	if !ok && len(field) > 0 && f.bad == "" {
		f.bad = name
	}
	return n
}

func statBlank(c byte) bool { return c <= ' ' && (c == ' ' || c == '\t' || c == '\n') }

// sureDigits is how many digits always fit into uint64: the check for more divides, which is slow.
const sureDigits = 19

func unsigned64(b []byte) (uint64, bool) {
	if len(b) == 0 {
		return 0, false
	}
	var n uint64
	for i, c := range b {
		digit := uint64(c - '0')
		if digit > 9 || i >= sureDigits && n > (^uint64(0)-digit)/10 {
			return 0, false
		}
		n = n*10 + digit
	}
	return n, true
}

func signed64(b []byte) (int64, bool) {
	if len(b) == 0 {
		return 0, false
	}
	neg := b[0] == '-'
	if neg {
		b = b[1:]
	}
	n, ok := unsigned64(b)
	if !ok || neg && n > maxInt64Magnitude || !neg && n > maxInt64Magnitude-1 {
		return 0, false
	}
	if neg {
		return -int64(n), true
	}
	return int64(n), true
}

const maxInt64Magnitude uint64 = 1 << 63
