// Package pressure замеряет давление на машину и держит правило «машина занята» (busy.go):
// готовые к работе задачи, давление на диск, давление памяти с обменом со свопом. Memory (some avg60
// и занятый своп) — замеры для потребителя, правило их не судит.
package pressure

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
)

// Memory — давление памяти: PSI some avg60 и доля занятого свопа.
type Memory struct {
	PSISomeAvg60 float64 // /proc/pressure/memory, %
	SwapUsedPct  float64 // занятый своп, % от размера
}

// ParsePSI достаёт «some avg60» из /proc/pressure/<ресурс>.
func ParsePSI(s string) (float64, error) {
	return psiField(s, "some", "avg60")
}

// psiField достаёт поле key (avg10, avg60) строки kind (some, full) файла PSI.
func psiField(s, kind, key string) (float64, error) {
	var found, rowOK bool
	var value float64
	var parseErr error
	ScanPSI([]byte(s), func(r ProcRecord) {
		if r.Row {
			rowOK = r.State == Valid
		}
		if found || !rowOK || !r.HasValue || string(r.Kind) != kind || string(r.Key) != key {
			return
		}
		found = true
		if !r.FloatOK || math.IsNaN(r.Float) || math.IsInf(r.Float, 0) || r.Float < 0 {
			parseErr = fmt.Errorf("invalid number %q", r.Raw)
			return
		}
		value = r.Float
	})
	if parseErr != nil {
		return 0, fmt.Errorf("PSI %s %s: %w", kind, key, parseErr)
	}
	if !found {
		return 0, fmt.Errorf("PSI: нет строки %s с %s", kind, key)
	}
	return value, nil
}

// ParseSwapUsedPct считает занятый своп в процентах по /proc/meminfo; свопа нет — 0.
func ParseSwapUsedPct(meminfo string) (float64, error) {
	var swap swapFields
	var err error
	ScanMeminfo([]byte(meminfo), func(r ProcRecord) {
		if err == nil {
			err = swap.set(r)
		}
	})
	if err != nil {
		return 0, err
	}
	if swap.free.Uint >= swap.total.Uint { // no swap, all of it free, or counters read at different moments
		return 0, nil
	}
	return (swap.total.Float - swap.free.Float) / swap.total.Float * 100, nil
}

// swapFields holds the last SwapTotal and SwapFree records of /proc/meminfo; a missing one stays zero.
type swapFields struct{ total, free ProcRecord }

func (s *swapFields) set(r ProcRecord) error {
	if r.LineLen >= 65536 {
		return errors.New("meminfo: line too long")
	}
	var field *ProcRecord
	switch string(r.Key) {
	case "SwapTotal":
		field = &s.total
	case "SwapFree":
		field = &s.free
	default:
		return nil
	}
	if len(r.Raw) == 0 {
		return nil
	}
	if r.State != Valid || !r.FloatOK {
		return fmt.Errorf("meminfo %s: invalid value %q %q", r.Key, r.Raw, r.Unit)
	}
	*field = r
	return nil
}

// ReadMemory читает давление памяти из procRoot (/proc). При ошибке отдаёт
// то, что прочиталось (непрочитанное — 0), и ошибку.
func ReadMemory(procRoot string) (Memory, error) {
	var m Memory
	psi, err := os.ReadFile(filepath.Join(procRoot, "pressure", "memory"))
	if err != nil {
		return m, fmt.Errorf("PSI: %w", err)
	}
	if m.PSISomeAvg60, err = ParsePSI(string(psi)); err != nil {
		return m, err
	}
	mi, err := os.ReadFile(filepath.Join(procRoot, "meminfo"))
	if err != nil {
		return m, fmt.Errorf("meminfo: %w", err)
	}
	m.SwapUsedPct, err = ParseSwapUsedPct(string(mi))
	return m, err
}
