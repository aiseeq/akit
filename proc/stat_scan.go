package proc

import (
	"bytes"
	"fmt"
)

const (
	statThreadCountIndex = 17
	statStartCodeIndex   = 23
	statEnvStartIndex    = 47
	statEnvEndIndex      = 48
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

// ScanStat parses /proc/<pid>/stat without allocating. It calls visit once
// with a record whose Comm and Start slices borrow data.
func ScanStat(data []byte, visit func(StatRecord)) error {
	comm, values, n, err := splitStatFields(data)
	if err != nil {
		return err
	}
	r, err := parseStatRecord(comm, values, n)
	if err != nil {
		return err
	}
	visit(r)
	return nil
}

func splitStatFields(data []byte) ([]byte, [49][]byte, int, error) {
	left := bytes.IndexByte(data, '(')
	right := bytes.LastIndexByte(data, ')')
	if left < 0 || right < left || right+2 > len(data) {
		return nil, [49][]byte{}, 0, fmt.Errorf("stat: missing comm")
	}
	fields := data[right+2:]
	var values [49][]byte
	n := 0
	for len(fields) > 0 {
		for len(fields) > 0 && (fields[0] == ' ' || fields[0] == '\t' || fields[0] == '\n') {
			fields = fields[1:]
		}
		if len(fields) == 0 {
			break
		}
		end := bytes.IndexAny(fields, " \t\n")
		if end < 0 {
			end = len(fields)
		}
		if n < len(values) {
			values[n] = fields[:end]
		}
		n++
		fields = fields[end:]
	}
	if n < 20 {
		return nil, [49][]byte{}, 0, fmt.Errorf("stat: fields %d, need 20", n)
	}
	return data[left+1 : right], values, n, nil
}

func parseStatRecord(comm []byte, values [49][]byte, n int) (StatRecord, error) {
	fields := statNumberFields{values: values, count: n}
	var r StatRecord
	r.Comm = comm
	r.State = values[0][0]
	r.Ppid = int(fields.signed(1, "ppid"))
	r.Pgid = int(fields.signed(2, "pgid"))
	r.Sid = int(fields.signed(3, "sid"))
	r.TTY = fields.signed(4, "tty_nr")
	r.Flags = fields.unsigned(6, "flags")
	r.MinFlt = fields.unsigned(7, "minflt")
	r.CMinFlt = fields.unsigned(8, "cminflt")
	r.MajFlt = fields.unsigned(9, "majflt")
	r.CMajFlt = fields.unsigned(10, "cmajflt")
	r.UTime = fields.unsigned(11, "utime")
	r.STime = fields.unsigned(12, "stime")
	r.CUTime = fields.signed(13, "cutime")
	r.CSTime = fields.signed(14, "cstime")
	r.Threads = int(fields.signed(statThreadCountIndex, "num_threads"))
	r.Start = values[19]
	r.StartCode = fields.unsigned(statStartCodeIndex, "startcode")
	r.EnvStart = fields.unsigned(statEnvStartIndex, "env_start")
	r.EnvEnd = fields.unsigned(statEnvEndIndex, "env_end")
	if fields.err != nil {
		return StatRecord{}, fields.err
	}
	return r, nil
}

type statNumberFields struct {
	values [49][]byte
	count  int
	err    error
}

func (p *statNumberFields) signed(index int, name string) int64 {
	if index >= p.count {
		return 0
	}
	n, ok := signed64(p.values[index])
	if !ok && p.err == nil {
		p.err = fmt.Errorf("stat: %s", name)
	}
	return n
}

func (p *statNumberFields) unsigned(index int, name string) uint64 {
	if index >= p.count {
		return 0
	}
	n, ok := unsigned64(p.values[index])
	if !ok && p.err == nil {
		p.err = fmt.Errorf("stat: %s", name)
	}
	return n
}

func unsigned64(b []byte) (uint64, bool) {
	if len(b) == 0 {
		return 0, false
	}
	var n uint64
	for _, c := range b {
		if c < '0' || c > '9' || n > (^uint64(0)-uint64(c-'0'))/10 {
			return 0, false
		}
		n = n*10 + uint64(c-'0')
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
