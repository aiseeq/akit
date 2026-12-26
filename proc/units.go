package proc

import (
	"encoding/hex"
	"strconv"
	"strings"
	"unicode/utf8"
)

// UnitKind identifies a systemd unit created by the agent tools.
type UnitKind uint8

const (
	// UnitUnknown is not a recognized unit.
	UnitUnknown UnitKind = iota
	// UnitAgentSession is an agent session scope.
	UnitAgentSession
	// UnitWorker is a worker service.
	UnitWorker
	// UnitPCWorker is a PC worker scope.
	UnitPCWorker
	// UnitWorkerIO is a worker I/O scope.
	UnitWorkerIO
	// UnitGraftHeavy is a graft heavy command scope.
	UnitGraftHeavy
)

// UnitInfo contains the fields represented by a recognized unit name.
type UnitInfo struct {
	Kind            UnitKind
	Name            string
	PID             int
	TaskID          string
	AlternateTaskID string
	Round           int
}

// ParseUnitName recognizes agent session scopes, worker units, and graft scopes.
func ParseUnitName(unit string) UnitInfo {
	unit = UnescapeUnit(unit)
	if name, pid, ok := ScopeName(unit); ok {
		return UnitInfo{Kind: UnitAgentSession, Name: name, PID: pid}
	}
	if info := parsePIDScope(unit, "graft-heavy-", UnitGraftHeavy); info.Kind != UnitUnknown {
		return info
	}
	if info := parsePIDScope(unit, "worker-io-", UnitWorkerIO); info.Kind != UnitUnknown {
		return info
	}
	if !strings.HasPrefix(unit, "worker-") {
		return UnitInfo{}
	}

	if strings.HasSuffix(unit, ".service") {
		return parseWorkerService(strings.TrimSuffix(strings.TrimPrefix(unit, "worker-"), ".service"))
	}
	if strings.HasSuffix(unit, ".scope") {
		return parsePCWorkerScope(strings.TrimSuffix(strings.TrimPrefix(unit, "worker-"), ".scope"))
	}
	return UnitInfo{}
}

func parsePIDScope(unit, prefix string, kind UnitKind) UnitInfo {
	if !strings.HasPrefix(unit, prefix) || !strings.HasSuffix(unit, ".scope") {
		return UnitInfo{}
	}
	pid, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(unit, prefix), ".scope"))
	if err == nil && pid > 0 {
		return UnitInfo{Kind: kind, PID: pid}
	}
	return UnitInfo{}
}

func parseWorkerService(body string) UnitInfo {
	if id, ok := strings.CutPrefix(body, "job-"); ok && id != "" {
		return UnitInfo{Kind: UnitWorker, TaskID: id}
	}
	if id, ok := strings.CutPrefix(body, "round-"); ok {
		if i := strings.LastIndexByte(id, '-'); i > 0 {
			round, err := strconv.Atoi(id[i+1:])
			if err == nil && round > 0 {
				return UnitInfo{Kind: UnitWorker, TaskID: id[:i], Round: round}
			}
		}
	}
	if body == "" || body == "settle" || body == "prune" {
		return UnitInfo{}
	}
	if i := strings.LastIndexByte(body, '-'); i > 0 {
		if round, err := strconv.Atoi(body[i+1:]); err == nil && round > 0 {
			return UnitInfo{Kind: UnitWorker, TaskID: body, AlternateTaskID: body[:i], Round: round}
		}
	}
	return UnitInfo{Kind: UnitWorker, TaskID: body}
}

func parsePCWorkerScope(body string) UnitInfo {
	body = strings.TrimSuffix(body, "-command")
	dot := strings.LastIndexByte(body, '.')
	if dot <= 0 || len(body)-dot-1 != 16 {
		return UnitInfo{}
	}
	if !validUnitHex(body[dot+1:]) {
		return UnitInfo{}
	}
	return UnitInfo{Kind: UnitPCWorker, Name: body[:dot]}
}

func validUnitHex(s string) bool {
	if len(s) != 16 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' && (s[i] < 'a' || s[i] > 'f') {
			return false
		}
	}
	return true
}

// UnescapeUnit decodes systemd byte escapes, dropping an incomplete final
// escape and any incomplete UTF-8 suffix.
func UnescapeUnit(s string) string {
	if !strings.Contains(s, `\x`) && !strings.HasSuffix(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		if i+3 >= len(s) {
			break
		}
		if s[i+1] == 'x' {
			var raw [1]byte
			if decodeUnitByte(raw[:], s[i+2:i+4]) {
				b.WriteByte(raw[0])
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	out := b.String()
	for out != "" && !utf8.ValidString(out) {
		out = out[:len(out)-1]
	}
	return out
}

func decodeUnitByte(dst []byte, s string) bool {
	if len(dst) != 1 || len(s) != 2 {
		return false
	}
	n, err := hex.Decode(dst, []byte(s))
	return n == 1 && err == nil
}
