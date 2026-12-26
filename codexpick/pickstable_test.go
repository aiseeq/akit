package codexpick

import (
	"math"
	"testing"
	"time"
)

func TestPickHysteresisBandEdges(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		threshold float64
		old       bool
		pace      float64
		want      bool
	}{
		{"lower edge 10 percent inclusive", 1.5, false, 0, false},
		{"below lower edge", 1.5, false, -1, true},
		{"upper edge 10 percent inclusive", 1.5, true, 0, true},
		{"above upper edge", 1.5, true, 1, false},
		{"lower edge 0.20 inclusive", 3, false, 0, false},
		{"below 0.20 lower edge", 3, false, -1, true},
		{"upper edge 0.20 inclusive", 3, true, 0, true},
		{"above 0.20 upper edge", 3, true, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := View{Name: "work", Capacity: 100, ResetsAt: now.Add(time.Duration(float64(time.Hour) * 100 / tc.threshold))}
			threshold := v.Capacity / v.ResetsAt.Sub(now).Hours()
			band := min(0.20, threshold*0.1)
			pace := threshold - band
			if tc.old {
				pace = threshold + band
			}
			if tc.pace < 0 {
				pace = math.Nextafter(pace, 0)
			} else if tc.pace > 0 {
				pace = math.Nextafter(pace, math.Inf(1))
			}
			previous := &Decision{Views: []View{v}, Risk: map[string]bool{"work": tc.old}}
			_, got := Pick([]View{v}, pace, now, previous)
			if got["work"] != tc.want {
				t.Fatalf("risk %v, want %v", got["work"], tc.want)
			}
		})
	}
}

func TestPickHysteresisRejectsIncompatibleWindows(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	base := View{Name: "work", Capacity: 100, ResetsAt: now.Add(100 * time.Hour)}
	cases := []struct {
		name       string
		old        View
		cur        View
		compatible bool
	}{
		{"name", base, View{Name: "other", Capacity: 100, ResetsAt: base.ResetsAt}, false},
		{"capacity", base, View{Name: "work", Capacity: 500, ResetsAt: base.ResetsAt}, false},
		{"reset count", base, View{Name: "work", Capacity: 100, ResetsAt: base.ResetsAt, Resets: 1}, false},
		{"reset shifted plus 59 seconds", base, View{Name: "work", Capacity: 100, ResetsAt: base.ResetsAt.Add(59 * time.Second)}, true},
		{"reset shifted minus 59 seconds", base, View{Name: "work", Capacity: 100, ResetsAt: base.ResetsAt.Add(-59 * time.Second)}, true},
		{"reset shifted plus one minute", base, View{Name: "work", Capacity: 100, ResetsAt: base.ResetsAt.Add(time.Minute)}, false},
		{"reset shifted minus one minute", base, View{Name: "work", Capacity: 100, ResetsAt: base.ResetsAt.Add(-time.Minute)}, false},
		{"reset shifted beyond one minute", base, View{Name: "work", Capacity: 100, ResetsAt: base.ResetsAt.Add(61 * time.Second)}, false},
		{"expired reset", View{Name: "work", Capacity: 100, ResetsAt: now}, base, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameWindows([]View{tc.old}, []View{tc.cur}, now); got != tc.compatible {
				t.Fatalf("compatible %v, want %v", got, tc.compatible)
			}
		})
	}
}

func TestRuleOneAtPreviouslyRiskyAccountAfterRiskClears(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	views := []View{{Name: "work", Used: 50, Capacity: 100, ResetsAt: now.Add(200 * time.Hour)}}
	previous := &Decision{Views: views, Risk: map[string]bool{"work": true}}
	pace := 0.6
	at := RuleOneAt(views, pace, now, previous)
	if at.IsZero() {
		t.Fatal("missing threshold time")
	}
	_, before := Pick(views, pace, at.Add(-time.Minute), previous)
	if before["work"] {
		t.Fatalf("risk before transition is true: %v", before)
	}
	index, after := Pick(views, pace, at.Add(time.Minute), previous)
	if !after["work"] {
		t.Fatalf("risk after transition is false: %v", after)
	}
	// Each Pick result becomes the hysteresis input for the next decision.
	_, initialRisk := Pick(views, pace, now, previous)
	decision := &Decision{Views: views, Risk: initialRisk}
	chainAt := RuleOneAt(views, pace, now, decision)
	if chainAt.IsZero() || !chainAt.After(at) {
		t.Fatalf("chain transition %s should follow the initial transition %s", chainAt, at)
	}
	_, chainBefore := Pick(views, pace, chainAt.Add(-time.Minute), decision)
	if chainBefore["work"] {
		t.Fatalf("chain risk before transition is true: %v", chainBefore)
	}
	decision = &Decision{Views: views, Risk: chainBefore}
	_, chainAfter := Pick(views, pace, chainAt.Add(time.Minute), decision)
	if !chainAfter["work"] {
		t.Fatalf("chain risk after transition is false: %v", chainAfter)
	}
	decision = &Decision{Views: views, Risk: chainAfter}
	if next := RuleOneAt(views, pace, chainAt.Add(time.Minute), decision); !next.IsZero() {
		t.Fatalf("already risky decision returned another transition at %s (pick index %d)", next, index)
	}
}

func TestRuleOneAtUsesPreviousRiskBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		threshold     float64
		pace          float64
		previous      *bool
		missingAnswer bool
	}{
		{"false at absolute lower edge", 3, 2.8, new(false), false},
		{"false at percentage lower edge", 1, 0.9, new(false), false},
		{"true at absolute upper edge", 3, 3.6, new(true), false},
		{"true at percentage upper edge", 1, 1.2, new(true), false},
		{"missing previous answer uses exact threshold", 0.8, 1, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := View{Name: "work", Capacity: 100, ResetsAt: now.Add(time.Duration(float64(time.Hour) * 100 / tc.threshold))}
			var previous *Decision
			if tc.previous != nil {
				previous = &Decision{Views: []View{v}, Risk: map[string]bool{"work": *tc.previous}}
			} else if tc.missingAnswer {
				previous = &Decision{Views: []View{v}, Risk: map[string]bool{}}
			}
			at := RuleOneAt([]View{v}, tc.pace, now, previous)
			if at.IsZero() {
				t.Fatal("missing transition time")
			}
			_, before := Pick([]View{v}, tc.pace, at.Add(-time.Minute), previous)
			_, after := Pick([]View{v}, tc.pace, at.Add(time.Minute), previous)
			if before["work"] || !after["work"] {
				t.Fatalf("transition %s: before %v, after %v", at, before, after)
			}
		})
	}
}

//go:fix inline
func boolPointer(value bool) *bool { return new(value) }

func TestRuleOneAtFalseAnswerSchedulesPastInclusiveEdge(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	views := []View{{Name: "work", Capacity: 100, ResetsAt: now.Add(200 * time.Hour)}}
	previous := &Decision{Views: views, Risk: map[string]bool{"work": false}}
	at := RuleOneAt(views, 0.9, now, previous)
	if at.IsZero() {
		t.Fatal("missing threshold time")
	}
	_, edge := Pick(views, 0.9, at.Add(-time.Nanosecond), previous)
	_, after := Pick(views, 0.9, at, previous)
	if edge["work"] || !after["work"] {
		t.Fatalf("scheduled at %s: risk at inclusive edge %v, after edge %v", at, edge, after)
	}
}
