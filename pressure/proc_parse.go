package pressure

import (
	"bytes"
	"strconv"
	"unicode"
	"unicode/utf8"
)

// FieldState distinguishes an absent field from a present malformed one.
type FieldState uint8

const (
	// Absent is the zero state: the field was not in the input.
	Absent FieldState = iota
	// Invalid means the field is present, but its value or unit is malformed.
	Invalid
	// Valid means the value has the form the kernel writes.
	Valid
)

// ProcRecord is one field in input order. Its slices are read-only and usually
// borrow the input buffer; loadavg keys use shared constant names.
// Uint is in the input unit, never converted to bytes; Raw preserves the spelling.
// Kind is the PSI row and Unit is the optional meminfo unit. Row identifies a
// PSI row marker; HasValue identifies a PSI field containing an equals sign.
// No record means
// the field is Absent; an emitted malformed record has state Invalid.
type ProcRecord struct {
	Kind, Key, Raw, Unit []byte
	Uint                 uint64
	Float                float64
	Int                  int64
	FloatOK, IntOK       bool // compatibility of the raw number with strconv
	Row, HasValue        bool
	State                FieldState
	LineLen              int // meminfo line length, excluding newline
}

func lineBytes(data []byte) ([]byte, []byte) {
	if before, after, ok := bytes.Cut(data, []byte{'\n'}); ok {
		return before, after
	}
	return data, nil
}

func fieldBytes(data []byte) ([]byte, []byte) {
	start := 0
	for start < len(data) {
		r, n := utf8.DecodeRune(data[start:])
		if !unicode.IsSpace(r) {
			break
		}
		start += n
	}
	end := start
	for end < len(data) {
		r, n := utf8.DecodeRune(data[end:])
		if unicode.IsSpace(r) {
			break
		}
		end += n
	}
	return data[start:end], data[end:]
}

func uintRecord(r *ProcRecord) {
	r.State = Invalid
	digits := len(r.Raw) > 0
	for _, b := range r.Raw {
		if b < '0' || b > '9' {
			digits = false
			break
		}
	}
	if digits {
		n, err := strconv.ParseUint(string(r.Raw), 10, 64)
		if err == nil {
			r.Uint, r.State = n, Valid
			r.Float, r.FloatOK = float64(n), true
			if n <= uint64(^uint64(0)>>1) {
				r.Int, r.IntOK = int64(n), true
			}
			return
		}
	}
	var err error
	r.Float, err = strconv.ParseFloat(string(r.Raw), 64)
	r.FloatOK = err == nil
	r.Int, err = strconv.ParseInt(string(r.Raw), 10, 64)
	r.IntOK = err == nil
}

func floatRecord(r *ProcRecord) {
	r.State = Invalid
	v, err := strconv.ParseFloat(string(r.Raw), 64)
	r.FloatOK = err == nil
	if !r.FloatOK {
		return
	}
	r.Float = v
	// Kernel averages are unsigned decimals with two fractional digits.
	p := bytes.IndexByte(r.Raw, '.')
	if p <= 0 || len(r.Raw)-p != 3 {
		return
	}
	for i, b := range r.Raw {
		if i != p && (b < '0' || b > '9') {
			return
		}
	}
	r.State = Valid
}

// ScanMeminfo visits all named records, including malformed and duplicate ones.
// No unit conversion, field selection, or duplicate policy is applied.
func ScanMeminfo(data []byte, visit func(ProcRecord)) {
	for len(data) > 0 {
		var line []byte
		line, data = lineBytes(data)
		colon := bytes.IndexByte(line, ':')
		if colon < 0 {
			visit(ProcRecord{LineLen: len(line), State: Invalid})
			continue
		}
		key := bytes.TrimSpace(line[:colon])
		r := ProcRecord{Key: key, LineLen: len(line)}
		var rest []byte
		r.Raw, rest = fieldBytes(line[colon+1:])
		r.Unit, rest = fieldBytes(rest)
		uintRecord(&r)
		// These kernel-defined memory sizes always carry the kB suffix. Counts
		// such as HugePages_Total have no suffix and remain valid without one.
		switch string(key) {
		case "MemTotal", "MemFree", "MemAvailable", "Buffers", "Cached", "SwapCached",
			"Active", "Inactive", "Active(anon)", "Inactive(anon)", "Active(file)", "Inactive(file)",
			"Unevictable", "Mlocked", "SwapTotal", "SwapFree", "Zswap", "Zswapped", "Dirty", "Writeback",
			"AnonPages", "Mapped", "Shmem", "KReclaimable", "Slab", "SReclaimable", "SUnreclaim",
			"KernelStack", "PageTables", "SecPageTables", "NFS_Unstable", "Bounce", "WritebackTmp",
			"CommitLimit", "Committed_AS", "VmallocTotal", "VmallocUsed", "VmallocChunk", "Percpu",
			"HardwareCorrupted", "AnonHugePages", "ShmemHugePages", "ShmemPmdMapped", "FileHugePages",
			"FilePmdMapped", "CmaTotal", "CmaFree", "Unaccepted", "Balloon", "GPUActive", "GPUReclaim",
			"Hugepagesize", "Hugetlb", "DirectMap4k", "DirectMap2M", "DirectMap1G":
			if string(r.Unit) != "kB" {
				r.State = Invalid
			}
		case "HugePages_Total", "HugePages_Free", "HugePages_Rsvd", "HugePages_Surp":
			if len(r.Unit) != 0 {
				r.State = Invalid
			}
		}
		if colon != len(key) || len(line) == 0 || (colon < 15 && (colon+1 >= len(line) || line[colon+1] != ' ')) || (len(r.Unit) != 0 && string(r.Unit) != "kB") || len(bytes.TrimSpace(rest)) != 0 {
			r.State = Invalid
		}
		visit(r)
	}
}

// ScanVMStat visits each named counter, including incomplete records.
func ScanVMStat(data []byte, visit func(ProcRecord)) {
	for len(data) > 0 {
		var line []byte
		line, data = lineBytes(data)
		key, rest := fieldBytes(line)
		if len(key) == 0 {
			continue
		}
		separator := rest
		r := ProcRecord{Key: key}
		r.Raw, rest = fieldBytes(rest)
		uintRecord(&r)
		if !bytes.HasPrefix(line, key) || len(separator) < 2 || separator[0] != ' ' || separator[1] < '0' || separator[1] > '9' || len(bytes.TrimSpace(rest)) != 0 {
			r.State = Invalid
		}
		visit(r)
	}
}

// ScanPSI visits a row marker (Row is true) then each field in input order.
// Even an invalid value retains its key and raw bytes. Rows need not be complete.
func ScanPSI(data []byte, visit func(ProcRecord)) {
	for len(data) > 0 {
		var line []byte
		line, data = lineBytes(data)
		kind, rest := fieldBytes(line)
		if len(kind) == 0 {
			continue
		}
		rowValid := len(line) > len(kind) && line[0] != ' ' && line[0] != '\t' && line[len(kind)] == ' ' && (string(kind) == "some" || string(kind) == "full")
		state := Invalid
		if rowValid {
			state = Valid
		}
		visit(ProcRecord{Kind: kind, Row: true, State: state})
		for len(bytes.TrimSpace(rest)) > 0 {
			var f []byte
			f, rest = fieldBytes(rest)
			key, raw, ok := bytes.Cut(f, []byte{'='})
			r := ProcRecord{Kind: kind, Key: key, Raw: raw, HasValue: ok, State: Invalid}
			if ok {
				if string(key) == "total" {
					uintRecord(&r)
				} else {
					floatRecord(&r)
				}
			}
			if !rowValid || len(key) == 0 {
				r.State = Invalid
			}
			visit(r)
		}
	}
}

var loadKeys = [...][]byte{[]byte("avg1"), []byte("avg5"), []byte("avg15"), []byte("running"), []byte("total"), []byte("pid")}

// ScanLoadAvg visits avg1, avg5, avg15, running, total and pid in order.
// Missing fields are not emitted; malformed fields are emitted as Invalid.
func ScanLoadAvg(data []byte, visit func(ProcRecord)) {
	for i := range 5 {
		var f []byte
		f, data = fieldBytes(data)
		if len(f) == 0 {
			return
		}
		if i == 3 {
			a, b, ok := bytes.Cut(f, []byte{'/'})
			r := ProcRecord{Key: loadKeys[3], Raw: a}
			uintRecord(&r)
			if !ok {
				r.State = Invalid
			}
			visit(r)
			r = ProcRecord{Key: loadKeys[4], Raw: b}
			uintRecord(&r)
			visit(r)
			continue
		}
		idx := i
		if i == 4 {
			idx = 5
		}
		r := ProcRecord{Key: loadKeys[idx], Raw: f}
		if i < 3 {
			floatRecord(&r)
		} else {
			uintRecord(&r)
		}
		visit(r)
	}
}
