package codexpick

import (
	"testing"
	"time"
)

func TestPickByReset(t *testing.T) {
	loc := time.FixedZone("CET", 3600)
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("02.01.2006 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	work := View{Name: "work", Capacity: 100, ResetsAt: at("30.11.2026 18:45"), Resets: 1, ResetsExpire: at("26.12.2026 13:45")}
	personal := View{Name: "personal", Used: 15, Capacity: 100, ResetsAt: at("30.11.2026 02:40")}
	cases := []struct {
		name  string
		views []View
		pace  float64
		now   time.Time
		want  string
	}{
		{"early reset", []View{personal, work}, 1, at("23.11.2026 19:00"), "work"},
		{"order", []View{work, personal}, 1, at("23.11.2026 19:00"), "work"},
		{"burns", []View{work, personal}, 1, at("26.11.2026 18:00"), "personal"},
		{"boundary", []View{work, personal}, 1, at("26.11.2026 13:40"), "personal"},
		{"before boundary", []View{work, personal}, 1, at("26.11.2026 13:30"), "work"},
		{"unknown pace", []View{work, personal}, 0, at("26.11.2026 18:00"), "work"},
		{"both burn", []View{{Name: "a", Used: 10, Capacity: 100, ResetsAt: at("24.11.2026 20:00")}, {Name: "b", Used: 10, Capacity: 100, ResetsAt: at("24.11.2026 10:00")}}, 2, at("23.11.2026 12:00"), "b"},
		{"furthest reset with early reset", []View{{Name: "a", Capacity: 100, ResetsAt: at("28.11.2026 10:00"), Resets: 1, ResetsExpire: at("20.12.2026 10:00")}, {Name: "b", Capacity: 100, ResetsAt: at("29.11.2026 10:00"), Resets: 1, ResetsExpire: at("25.12.2026 10:00")}}, 2, at("23.11.2026 12:00"), "b"},
		{"earlier expiry", []View{{Name: "a", Capacity: 100, ResetsAt: at("29.11.2026 10:00"), Resets: 1, ResetsExpire: at("25.12.2026 10:00")}, {Name: "b", Capacity: 100, ResetsAt: at("29.11.2026 10:00"), Resets: 2, ResetsExpire: at("20.12.2026 10:00")}}, 2, at("23.11.2026 12:00"), "b"},
		{"only account with early reset", []View{{Name: "a", Capacity: 100, ResetsAt: at("29.11.2026 10:00")}, {Name: "b", Capacity: 100, ResetsAt: at("27.11.2026 10:00"), Resets: 1, ResetsExpire: at("25.12.2026 10:00")}}, 2, at("23.11.2026 12:00"), "b"},
		{"nearest reset", []View{{Name: "a", Used: 10, Capacity: 100, ResetsAt: at("29.11.2026 10:00")}, {Name: "b", Used: 10, Capacity: 100, ResetsAt: at("27.11.2026 10:00")}}, 2, at("23.11.2026 12:00"), "b"},
		{"single account", []View{personal}, 1, at("23.11.2026 19:00"), "personal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			i, _ := Pick(tc.views, tc.pace, tc.now, nil)
			if i < 0 || tc.views[i].Name != tc.want {
				t.Fatalf("index %d, want %s", i, tc.want)
			}
		})
	}
}

func TestPickByResetUsesCapacity(t *testing.T) {
	now := time.Date(2026, 12, 14, 17, 14, 0, 0, time.UTC)
	views := []View{{Name: "work", Used: 4, Capacity: 100, ResetsAt: now.Add(30 * time.Hour)}, {Name: "personal", Used: 61, Capacity: 500, ResetsAt: now.Add(50 * time.Hour)}}
	if i, _ := Pick(views, 68.0/19, now, nil); i != 1 {
		t.Fatalf("picked %d, want personal", i)
	}
}

func TestPickByResetDecember15Reconstruction(t *testing.T) {
	loc := time.FixedZone("CET", 3600)
	cases := []struct {
		hour, minute         int
		work, personal, pace float64
	}{
		{5, 0, 52, 1, 4.47}, {6, 15, 54, 1, 4.32}, {7, 15, 56, 3, 4.68},
		{8, 25, 56, 5, 4.95}, {9, 0, 58, 5, 4.79},
	}
	for _, tc := range cases {
		now := time.Date(2026, 12, 15, tc.hour, tc.minute, 0, 0, loc)
		views := []View{
			{Name: "work", Used: tc.work, Capacity: 100, ResetsAt: time.Date(2026, 12, 19, 5, 36, 29, 0, loc)},
			{Name: "personal", Used: tc.personal, Capacity: 500, ResetsAt: time.Date(2026, 12, 21, 20, 27, 4, 0, loc)},
		}
		i, _ := Pick(views, tc.pace, now, nil)
		if i < 0 || views[i].Name != "work" {
			t.Errorf("%02d:%02d: picked %d, want work", tc.hour, tc.minute, i)
		}
	}
}

func TestRuleOneAtExactAndHysteresisEdges(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	v := []View{{Name: "work", Used: 50, Capacity: 100, ResetsAt: now.Add(200 * time.Hour)}}
	for _, previous := range []*Decision{nil, {Views: v, Risk: map[string]bool{"work": false}}} {
		at := RuleOneAt(v, 0.5, now, previous)
		if at.IsZero() {
			t.Fatal("missing threshold time")
		}
		_, before := Pick(v, 0.5, at.Add(-time.Minute), previous)
		_, after := Pick(v, 0.5, at.Add(time.Minute), previous)
		if before["work"] || !after["work"] {
			t.Fatalf("at %s: before %v, after %v", at, before, after)
		}
	}
}

func TestPickKeepsCompatibleRiskWithinBand(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	views := []View{{Name: "work", Used: 50, Capacity: 100, ResetsAt: now.Add(200 * time.Hour)}, {Name: "personal", Capacity: 100, ResetsAt: now.Add(100 * time.Hour)}}
	previous := &Decision{Views: views, Risk: map[string]bool{"work": false, "personal": false}}
	i, risk := Pick(views, 0.25, now, previous)
	if i != 1 || risk["work"] || !risk["personal"] {
		t.Fatalf("index %d, risk %v", i, risk)
	}
}

// The percent of the larger account weighs five times that of the smaller one, in the pace and in what remains.
func TestPickByResetCapacityRegression1412(t *testing.T) {
	now := time.Date(2026, 12, 14, 17, 14, 0, 0, time.UTC)
	resetSmall := time.Date(2026, 12, 19, 5, 36, 0, 0, time.UTC)
	resetLarge := time.Date(2026, 12, 19, 5, 0, 0, 0, time.UTC)
	points := []PacePoint{
		{At: now.Add(-19 * time.Hour), Account: "small", Used: 1, Reset: resetSmall, Plan: "prolite"},
		{At: now, Account: "small", Used: 4, Reset: resetSmall, Plan: "prolite"},
		{At: now.Add(-19 * time.Hour), Account: "large", Used: 48, Reset: resetLarge, Plan: "promax"},
		{At: now, Account: "large", Used: 61, Reset: resetLarge, Plan: "promax"},
	}
	pace, _ := PaceFromHistory(points, now, 19, 19)
	if want := 68.0 / 19; pace != want {
		t.Fatalf("pace %.6f, want %.6f", pace, want)
	}
	views := []View{
		{Name: "small", Used: 4, Capacity: 100, ResetsAt: resetSmall},
		{Name: "large", Used: 61, Capacity: 500, ResetsAt: resetLarge},
	}
	if i, _ := Pick(views, pace, now, nil); i != 1 {
		t.Fatalf("picked %d at pace %.3f, want the larger account", i, pace)
	}
}

// The caller counts in View.Resets only the early resets that are good at the moment of the pick.
func TestPickWithEarlyResetsGoodAtTheMoment(t *testing.T) {
	midnight := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	expiries := []time.Time{midnight.Add(-30 * time.Minute), midnight.Add(time.Hour)} // 23:30 and 01:00
	pick := func(now time.Time) (string, int) {
		early := View{Name: "early", Capacity: 100, ResetsAt: midnight.Add(100 * time.Hour)}
		for _, at := range expiries {
			if at.After(now) {
				if early.Resets++; early.Resets == 1 {
					early.ResetsExpire = at
				}
			}
		}
		views := []View{early, {Name: "near", Capacity: 100, ResetsAt: midnight.Add(50 * time.Hour)}}
		i, _ := Pick(views, 0, now, nil)
		return views[i].Name, early.Resets
	}
	for _, tc := range []struct {
		now    time.Time
		resets int
		want   string
	}{
		{midnight.Add(-time.Hour), 2, "early"},
		{midnight, 1, "early"},
		{midnight.Add(time.Hour), 0, "near"},
		{midnight.Add(2 * time.Hour), 0, "near"},
	} {
		if got, resets := pick(tc.now); got != tc.want || resets != tc.resets {
			t.Errorf("%s: picked %s with %d early resets, want %s with %d", tc.now.Format("15:04"), got, resets, tc.want, tc.resets)
		}
	}
}

// An event put at the instant must see the rule already in force, whatever way the hours are rounded.
func TestRuleOneAtIsNotBeforeTheRule(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	for used := range 100 {
		views := []View{{Name: "a", Used: float64(used), Capacity: 100, ResetsAt: now.Add(167*time.Hour + 13*time.Minute + time.Nanosecond)}}
		for tenths := 1; tenths <= 60; tenths++ {
			pace := float64(tenths) / 10
			for _, previous := range []*Decision{nil, {Views: views, Risk: map[string]bool{"a": false}}, {Views: views, Risk: map[string]bool{"a": true}}} {
				at := RuleOneAt(views, pace, now, previous)
				if at.IsZero() {
					continue
				}
				if _, risk := Pick(views, pace, at, previous); !risk["a"] {
					t.Fatalf("used %d, pace %.1f, previous %v: the rule is not in force at %s", used, pace, previous, at)
				}
				if before := at.Add(-3 * time.Nanosecond); before.After(now) {
					if _, risk := Pick(views, pace, before, previous); risk["a"] {
						t.Fatalf("used %d, pace %.1f, previous %v: the rule is in force before %s", used, pace, previous, at)
					}
				}
			}
		}
	}
}
