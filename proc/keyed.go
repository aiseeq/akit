package proc

import (
	"bytes"
	"fmt"
)

// EachKeyed visits each valid “key number” row. Key borrows data until visit returns.
func EachKeyed(data []byte, visit func(key []byte, value int64)) error {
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
		key := line[:i]
		valueBytes := bytes.TrimSpace(line[i:])
		value, ok := signed64(valueBytes)
		if !ok {
			return fmt.Errorf("cgroup: invalid value for %q", key)
		}
		visit(key, value)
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
