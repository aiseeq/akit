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
