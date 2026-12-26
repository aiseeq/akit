package codexpick

import (
	"testing"
	"time"
)

func TestPaceFromHistoryUsesPlanCapacity(t *testing.T) {
	now := time.Date(2026, 12, 14, 17, 14, 0, 0, time.UTC)
	points := []PacePoint{
		{At: now.Add(-19 * time.Hour), Account: "work", Used: 1, Reset: now.Add(5 * 24 * time.Hour), Plan: "prolite"},
		{At: now, Account: "work", Used: 4, Reset: now.Add(5 * 24 * time.Hour), Plan: "prolite"},
		{At: now.Add(-19 * time.Hour), Account: "personal", Used: 48, Reset: now.Add(5 * 24 * time.Hour), Plan: "promax"},
		{At: now, Account: "personal", Used: 61, Reset: now.Add(5 * 24 * time.Hour), Plan: "promax"},
	}
	pace, _ := PaceFromHistory(points, now, 19, 19)
	if want := 68.0 / 19; pace != want {
		t.Fatalf("pace %.8f, want %.8f", pace, want)
	}
}

func TestPaceFromHistoryPureCases(t *testing.T) {
	now := time.Date(2026, 12, 14, 17, 14, 0, 0, time.UTC)
	reset := now.Add(6 * 24 * time.Hour)
	t.Run("insufficient history", func(t *testing.T) {
		points := []PacePoint{{At: now.Add(-time.Hour), Account: "work", Used: 10, Reset: reset, Plan: "prolite"}, {At: now, Account: "work", Used: 20, Reset: reset, Plan: "prolite"}}
		if got, _ := PaceFromHistory(points, now, 19, 19); got != 0 {
			t.Fatalf("pace %.3f, want 0", got)
		}
	})
	t.Run("window starts inside history", func(t *testing.T) {
		points := []PacePoint{{At: now.Add(-10 * time.Hour), Account: "work", Used: 10, Reset: reset, Plan: "prolite"}, {At: now, Account: "work", Used: 20, Reset: reset, Plan: "prolite"}}
		if got, _ := PaceFromHistory(points, now, 19, 1); got != 1 {
			t.Fatalf("pace %.3f, want 1", got)
		}
	})
	t.Run("unknown plan in account list", func(t *testing.T) {
		points := []PacePoint{
			{At: now.Add(-time.Hour), Account: "work", Used: 0, Reset: reset, Plan: ""},
			{At: now, Account: "work", Used: 8, Reset: reset, Plan: "future-plan"},
			{At: now.Add(-time.Hour), Account: "personal", Used: 5, Reset: reset, Plan: "prolite"},
			{At: now, Account: "personal", Used: 7, Reset: reset, Plan: "prolite"},
		}
		pace, unknown := PaceFromHistory(points, now, 1, 1)
		if pace != 10 || len(unknown) != 1 || unknown[0] != "future-plan" {
			t.Fatalf("pace %.3f, unknown %v; want 10 and [future-plan]", pace, unknown)
		}
	})
	t.Run("extra unchanged points do not alter pace", func(t *testing.T) {
		start := now.Add(-3 * time.Hour)
		base := []PacePoint{{At: start, Account: "work", Used: 10, Reset: reset, Plan: "prolite"}, {At: now, Account: "work", Used: 22, Reset: reset, Plan: "prolite"}}
		withExtras := []PacePoint{base[0], {At: start.Add(time.Hour), Account: "work", Used: 10, Reset: reset, Plan: "prolite"}, {At: start.Add(2 * time.Hour), Account: "work", Used: 18, Reset: reset, Plan: "prolite"}, base[1]}
		got, _ := PaceFromHistory(withExtras, now, 19, 1)
		if got != 4 {
			t.Fatalf("pace %.3f, want 4", got)
		}
	})
}

// Reports of one window give its reset with a jitter of a second.
func TestPaceFromHistoryGroupsResetSecondJitter(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	from := now.Add(-19 * time.Hour)
	reset := now.Add(5 * 24 * time.Hour)
	points := []PacePoint{
		{At: from.Add(-time.Hour), Account: "a", Used: 8, Reset: reset, Plan: "prolite"},
		{At: from.Add(time.Hour), Account: "a", Used: 10, Reset: reset.Add(time.Second), Plan: "prolite"},
		{At: from.Add(2 * time.Hour), Account: "a", Used: 12, Reset: reset.Add(-time.Second), Plan: "prolite"},
		{At: from.Add(3 * time.Hour), Account: "a", Used: 14, Reset: reset.Add(time.Second), Plan: "prolite"},
	}
	if got, _ := PaceFromHistory(points, now, 19, 19); got != 6.0/19 {
		t.Errorf("pace %.6f, want %.6f", got, 6.0/19)
	}
}

func TestPaceFromHistoryStartsResetWindowAtZero(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	from := now.Add(-19 * time.Hour)
	points := []PacePoint{
		{At: from.Add(-time.Hour), Account: "a", Used: 98, Reset: now.Add(-6 * 24 * time.Hour), Plan: "prolite"},
		{At: from.Add(time.Hour), Account: "a", Used: 2, Reset: now.Add(7 * 24 * time.Hour), Plan: "prolite"},
	}
	if got, _ := PaceFromHistory(points, now, 19, 19); got != 2.0/19 {
		t.Errorf("pace %.6f, want %.6f", got, 2.0/19)
	}
}

func TestCapacityByPlan(t *testing.T) {
	for _, tc := range []struct {
		plan     string
		capacity float64
		known    bool
	}{
		{"self_serve_business_prolite", 100, true},
		{"prolite", 100, true},
		{"promax", 500, true},
		{"free", 100, true},
		{"future-plan", 100, false},
		{"", 100, false},
	} {
		if capacity, known := Capacity(tc.plan); capacity != tc.capacity || known != tc.known {
			t.Errorf("Capacity(%q) = %v, %v; want %v, %v", tc.plan, capacity, known, tc.capacity, tc.known)
		}
	}
}
