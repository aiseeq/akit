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

const (
	statFieldsLeast = 20 // through the start time: every kernel has these
	statFieldsRead  = 49 // through env_end, the last one of StatRecord
)

// ScanStat parses /proc/<pid>/stat without allocating. It calls visit once
// with a record whose Comm and Start slices borrow data.
func ScanStat(data []byte, visit func(StatRecord)) error {
	left := bytes.IndexByte(data, '(')
	right := bytes.LastIndexByte(data, ')')
	if left < 0 || right < left || right+2 > len(data) {
		return errors.New("stat: missing comm")
	}
	r := StatRecord{Comm: data[left+1 : right]}
	rest := data[right+2:]
	var bad badStatField
	n, at := 0, 0
	for ; n < statFieldsRead; n++ {
		for at < len(rest) && statBlank(rest[at]) {
			at++
		}
		if at == len(rest) {
			break
		}
		begin := at
		for at < len(rest) && !statBlank(rest[at]) {
			at++
		}
		field := rest[begin:at]
		switch n {
		case 0:
			r.State = field[0]
		case 1:
			r.Ppid = int(bad.signed("ppid", field))
		case 2:
			r.Pgid = int(bad.signed("pgid", field))
		case 3:
			r.Sid = int(bad.signed("sid", field))
		case 4:
			r.TTY = bad.signed("tty_nr", field)
		case 6:
			r.Flags = bad.unsigned("flags", field)
		case 7:
			r.MinFlt = bad.unsigned("minflt", field)
		case 8:
			r.CMinFlt = bad.unsigned("cminflt", field)
		case 9:
			r.MajFlt = bad.unsigned("majflt", field)
		case 10:
			r.CMajFlt = bad.unsigned("cmajflt", field)
		case 11:
			r.UTime = bad.unsigned("utime", field)
		case 12:
			r.STime = bad.unsigned("stime", field)
		case 13:
			r.CUTime = bad.signed("cutime", field)
		case 14:
			r.CSTime = bad.signed("cstime", field)
		case 17:
			r.Threads = int(bad.signed("num_threads", field))
		case 19:
			r.Start = field
		case 23:
			r.StartCode = bad.unsigned("startcode", field)
		case 47:
			r.EnvStart = bad.unsigned("env_start", field)
		case 48:
			r.EnvEnd = bad.unsigned("env_end", field)
		}
	}
	if n < statFieldsLeast {
		return fmt.Errorf("stat: fields %d, need %d", n, statFieldsLeast)
	}
	if bad != "" {
		return fmt.Errorf("stat: %s", string(bad))
	}
	visit(r)
	return nil
}

func statBlank(c byte) bool { return c <= ' ' && (c == ' ' || c == '\t' || c == '\n') }

// badStatField is the name of the first field that is not its number.
type badStatField string

func (b *badStatField) signed(name string, field []byte) int64 {
	n, ok := signed64(field)
	if !ok && *b == "" {
		*b = badStatField(name)
	}
	return n
}

func (b *badStatField) unsigned(name string, field []byte) uint64 {
	n, ok := unsigned64(field)
	if !ok && *b == "" {
		*b = badStatField(name)
	}
	return n
}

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
