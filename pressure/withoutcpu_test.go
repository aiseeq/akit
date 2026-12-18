package pressure

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestVerdictWithoutCPU(t *testing.T) {
	limits := Limits{Runnable: 4, MaxIOFull: 10, MaxMemSome: 10, MaxSwapKBs: 100, MaxDirtyMB: 50}
	until := time.Now().Add(time.Hour)
	for name, tc := range map[string]struct {
		load Load
		want string
	}{
		"runnable only":     {Load{Runnable: 9}, ""},
		"load average only": {Load{Avg1: 9}, ""},
		"runnable, half":    {Load{Runnable: 3, HalfUntil: until, HalfBy: "a", HalfWhy: "b"}, ""},
		"io":                {Load{Runnable: 9, Avg1: 9, IOFull: 20}, IO},
		"writeback":         {Load{Runnable: 9, DirtyMB: 60}, Writeback},
		"swap":              {Load{Avg1: 9, MemSome: 20, SwapKBs: 200}, Swap},
		"memory, no swap":   {Load{Avg1: 9, MemSome: 20}, ""},
		"quiet":             {Load{Runnable: 9, IOFull: 20, QuietUntil: until}, Quiet},
	} {
		busy := Rule(tc.load, limits, make([]error, 0, 4)) // the spare capacity shows a write into the caller's slice
		if tc.want != Quiet && busy.Measure != CPU {
			t.Fatalf("%s: measure %q before, want cpu", name, busy.Measure)
		}
		got := busy.WithoutCPU(limits)
		if got.Measure != tc.want || !reflect.DeepEqual(got.Load, tc.load) || len(got.Skipped) != 0 || busy.Skipped[:1][0] != nil {
			t.Errorf("%s: %+v, want %q and the same measurements", name, got, tc.want)
		}
	}
	skipped := []error{ErrNoIOPressure}
	got := Rule(Load{Runnable: 9, IOFull: 20}, limits, skipped).WithoutCPU(limits)
	if got.Busy() || len(got.Skipped) != 1 || !errors.Is(got.Skipped[0], ErrNoIOPressure) {
		t.Errorf("a measure skipped before: %+v, want free and the same one skipped", got)
	}
}
