package codexpick

import (
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/aiseeq/akit/v2/rates"
)

// PacePoint is one raw account usage snapshot.
type PacePoint struct {
	At      time.Time
	Account string
	Used    float64
	Reset   time.Time
	Plan    string
}

type paceWindow struct {
	account string
	reset   time.Time
	reports []PacePoint
}

// Capacity returns the plan's estimated capacity and whether that estimate is
// known. Unknown plans use the same 100-unit fallback as the free plan.
func Capacity(plan string) (float64, bool) {
	if price, ok := rates.CodexPlanPrice(plan); ok {
		return price, true
	}
	return 100, plan == "free"
}

// PaceFromHistory estimates account usage per hour and returns plans whose
// capacity was unknown. Points that differ only by time and retain the same
// usage, reset, and plan add no usage; the last timestamp still defines
// freshness and the first still defines the history span.
func PaceFromHistory(points []PacePoint, now time.Time, windowHours, minimumHours int) (float64, []string) {
	if len(points) == 0 || windowHours <= 0 || minimumHours <= 0 {
		return 0, nil
	}
	points = append([]PacePoint(nil), points...)
	sort.SliceStable(points, func(i, j int) bool { return points[i].At.Before(points[j].At) })
	start := now.Add(-time.Duration(windowHours) * time.Hour)
	if points[0].At.After(start) {
		start = points[0].At
	}
	span := now.Sub(start)
	if span < time.Duration(minimumHours)*time.Hour {
		return 0, nil
	}
	var windows []paceWindow
	for _, p := range points {
		idx := -1
		for i := range windows {
			delta := windows[i].reset.Sub(p.Reset)
			if windows[i].account == p.Account && delta > -time.Hour && delta < time.Hour {
				idx = i
				break
			}
		}
		if idx < 0 {
			windows = append(windows, paceWindow{account: p.Account, reset: p.Reset})
			idx = len(windows) - 1
		}
		windows[idx].reports = append(windows[idx].reports, p)
	}
	spent := 0.0
	unknown := make(map[string]bool)
	for _, w := range windows {
		began := w.reset.Add(-7 * 24 * time.Hour)
		prev, seen := 0.0, false
		for _, p := range w.reports {
			if !p.At.Before(now.Add(-time.Duration(windowHours)*time.Hour)) && !p.At.After(now) && (seen || !began.Before(start)) {
				units, isUnknown := paceIncrease(p, prev)
				spent += units
				if isUnknown {
					unknown[p.Plan] = true
				}
			}
			prev, seen = max(prev, p.Used), true
		}
	}
	return spent / span.Hours(), slices.Sorted(maps.Keys(unknown))
}

func paceIncrease(p PacePoint, previous float64) (float64, bool) {
	delta := max(0, p.Used-previous)
	if delta == 0 {
		return 0, false
	}
	capacity, known := Capacity(p.Plan)
	return delta * capacity / 100, !known
}
