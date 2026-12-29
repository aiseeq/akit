package proc

import (
	"bytes"
	"fmt"
	"strconv"
)

// EachKeyed visits each valid “key number” row. Key borrows data until visit returns.
func EachKeyed(data []byte, visit func(key []byte, value int64)) error {
	return eachRow(data, func(key, raw []byte) bool {
		value, ok := signed64(raw)
		if ok {
			visit(key, value)
		}
		return ok
	})
}

// EachKeyedUint64 is EachKeyed for counters above the range of int64.
func EachKeyedUint64(data []byte, visit func(key []byte, value uint64)) error {
	return eachRow(data, func(key, raw []byte) bool {
		value, err := strconv.ParseUint(string(raw), 10, 64)
		if err == nil {
			visit(key, value)
		}
		return err == nil
	})
}

// eachRow splits “key value” rows; visit tells whether the value is a valid one.
func eachRow(data []byte, visit func(key, raw []byte) bool) error {
	for len(data) > 0 {
		line := data
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line, data = data[:i], data[i+1:]
		} else {
			data = nil
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		i := bytes.IndexAny(line, " \t")
		if i <= 0 {
			return fmt.Errorf("cgroup: malformed row %q", line)
		}
		if key := line[:i]; !visit(key, bytes.TrimSpace(line[i:])) {
			return fmt.Errorf("cgroup: invalid value for %q", key)
		}
	}
	return nil
}

// ParseKeyed reads “key number” rows into dst, clearing its previous entries.
func ParseKeyed(data []byte, dst map[string]int64) (map[string]int64, error) {
	if dst == nil {
		dst = make(map[string]int64)
	}
	clear(dst)
	if err := EachKeyed(data, func(key []byte, value int64) {
		dst[string(key)] = value
	}); err != nil {
		return nil, err
	}
	return dst, nil
}
