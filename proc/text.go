package proc

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseBootTime reads the btime field from /proc/stat text.
func ParseBootTime(data []byte) (time.Time, error) {
	for line := range strings.SplitSeq(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			sec, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return time.Time{}, fmt.Errorf("btime: %w", err)
			}
			return time.Unix(sec, 0), nil
		}
	}
	return time.Time{}, errors.New("в /proc/stat нет btime")
}

// ParseMemoryKB reads a memory value from /proc/PID/status and requires the kB unit.
func ParseMemoryKB(value string) (int64, error) {
	fields := strings.Fields(value)
	if len(fields) != 2 || fields[1] != "kB" {
		return 0, errors.New("memory value must be a number followed by kB")
	}
	n, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("memory value: %w", err)
	}
	return n, nil
}

// ParseCgroupPIDs reads positive process IDs from one cgroup.procs file.
func ParseCgroupPIDs(data []byte) ([]int, error) {
	fields := strings.Fields(string(data))
	pids := make([]int, 0, len(fields))
	for _, field := range fields {
		pid, err := strconv.Atoi(field)
		if err != nil || pid < 1 {
			return nil, fmt.Errorf("invalid PID %q", field)
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

// ContainerID returns a full container ID from a docker or libpod scope name.
func ContainerID(unit string) (string, bool) {
	var ok bool
	unit, ok = strings.CutSuffix(unit, ".scope")
	if !ok {
		return "", false
	}
	for _, prefix := range []string{"docker-", "libpod-"} {
		id, ok := strings.CutPrefix(unit, prefix)
		if !ok || len(id) != 64 {
			continue
		}
		for _, c := range id {
			if c < '0' || c > '9' && (c < 'a' || c > 'f') {
				return "", false
			}
		}
		return id, true
	}
	return "", false
}
