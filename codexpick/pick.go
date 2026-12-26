// Package codexpick selects an account whose remaining usage is unlikely to be
// spent before its reset, preferring the nearest reset. If none qualifies, it
// selects an account with an early reset and the furthest planned reset, then
// the account with the nearest reset. Its risk hysteresis uses a band of
// min(0.20, 10% of the threshold), includes both edges, and keeps the previous
// answer while the windows remain compatible.
package codexpick

import (
	"slices"
	"time"
)

const margin = 0.20

// View is the limit window of an account that may be picked, and its early
// resets. Pick does not leave out an exhausted account: the caller does.
type View struct {
	Name         string
	Used         float64 // Usage in percent.
	Capacity     float64
	ResetsAt     time.Time
	Resets       int       // Early resets that can still be used at now of the call; an expired one does not count.
	ResetsExpire time.Time // When the first of them expires.
}

// Decision is the previous risk state and the windows it described.
type Decision struct {
	Views []View
	Risk  map[string]bool
}

// Pick applies the rule of the package comment and returns the index of the
// account, -1 without views, and whether each account is at risk now: its usage
// cannot be spent before the reset. A nil previous decision disables hysteresis.
func Pick(views []View, pace float64, now time.Time, previous *Decision) (int, map[string]bool) {
	risk := make(map[string]bool, len(views))
	compatible := previous != nil && sameWindows(previous.Views, views, now)
	best := -1
	for i, v := range views {
		burns := canSpendBeforeReset(v, pace, now)
		if compatible && !v.ResetsAt.IsZero() && v.ResetsAt.After(now) && v.Capacity > 0 {
			threshold := v.Capacity * (100 - v.Used) / 100 / v.ResetsAt.Sub(now).Hours()
			band := min(margin, threshold*0.1)
			if old, ok := previous.Risk[v.Name]; ok && pace >= threshold-band && pace <= threshold+band {
				burns = old
			}
		}
		risk[v.Name] = burns
		if burns && (best < 0 || v.ResetsAt.Before(views[best].ResetsAt)) {
			best = i
		}
	}
	if best < 0 {
		best = pickWithoutRisk(views)
	}
	return best, risk
}

// RuleOneAt returns the first instant at which a currently non-risky account
// becomes risky at pace: Pick with the same arguments has it at risk then.
// Compatible windows use the hysteresis edge matching the previous answer; a
// missing answer or incompatible windows use the exact threshold.
//
// The instant holds while previous stays the stored decision and no window of
// views or previous resets. Once a newer Pick replaces the decision, ask again.
// A reset before the instant ends the hysteresis for all accounts, and one kept
// not at risk by the band may become risky sooner: ask again at each reset.
func RuleOneAt(views []View, pace float64, now time.Time, previous *Decision) time.Time {
	if pace <= 0 {
		return time.Time{}
	}
	compatible := previous != nil && sameWindows(previous.Views, views, now)
	_, currentRisk := Pick(views, pace, now, previous)
	var soon time.Time
	for _, v := range views {
		if v.ResetsAt.IsZero() || !v.ResetsAt.After(now) || v.Capacity <= 0 || v.Used >= 100 {
			continue
		}
		if currentRisk[v.Name] {
			continue
		}
		threshold := pace
		old, hasOld := false, false
		if compatible {
			old, hasOld = previous.Risk[v.Name]
		}
		if hasOld && old {
			threshold = max(pace-margin, pace/1.1)
		} else if hasOld {
			threshold = min(pace+margin, pace/0.9)
		}
		at := v.ResetsAt.Add(-time.Duration(v.Capacity * (100 - v.Used) / 100 / threshold * float64(time.Hour)))
		// The upper edge of the band still keeps the old answer, and rounding may put any edge a nanosecond early.
		at = at.Add(time.Nanosecond)
		if at.After(now) && (soon.IsZero() || at.Before(soon)) {
			soon = at
		}
	}
	return soon
}

// pickWithoutRisk picks when no account is at risk: by the early resets, then by the nearest reset.
func pickWithoutRisk(views []View) int {
	best := -1
	for i, v := range views {
		if v.Resets <= 0 {
			continue
		}
		if best < 0 || v.ResetsAt.After(views[best].ResetsAt) || (v.ResetsAt.Equal(views[best].ResetsAt) && earlierExpiry(v.ResetsExpire, views[best].ResetsExpire)) {
			best = i
		}
	}
	if best >= 0 {
		return best
	}
	for i, v := range views {
		if best < 0 || resetBefore(v.ResetsAt, views[best].ResetsAt) {
			best = i
		}
	}
	return best
}

func canSpendBeforeReset(v View, pace float64, now time.Time) bool {
	if pace <= 0 || v.Capacity <= 0 || v.ResetsAt.IsZero() || !v.ResetsAt.After(now) {
		return false
	}
	return (v.Capacity*(100-v.Used)/100)/pace >= v.ResetsAt.Sub(now).Hours()
}

func sameWindows(a, b []View, now time.Time) bool {
	if len(a) != len(b) {
		return false
	}
	for _, v := range a {
		i := slices.IndexFunc(b, func(candidate View) bool { return candidate.Name == v.Name })
		if i < 0 || v.Resets != b[i].Resets || v.Capacity != b[i].Capacity || (!v.ResetsAt.IsZero() && !v.ResetsAt.After(now)) {
			return false
		}
		d := v.ResetsAt.Sub(b[i].ResetsAt)
		if v.ResetsAt.IsZero() != b[i].ResetsAt.IsZero() || d <= -time.Minute || d >= time.Minute {
			return false
		}
	}
	return true
}

func earlierExpiry(a, b time.Time) bool { return !a.IsZero() && (b.IsZero() || a.Before(b)) }
func resetBefore(a, b time.Time) bool   { return !a.IsZero() && (b.IsZero() || a.Before(b)) }
