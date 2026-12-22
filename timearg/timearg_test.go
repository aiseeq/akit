package timearg

import (
	"testing"
	"time"
)

func TestParseTime(t *testing.T) {
	loc := time.FixedZone("UTC+1", 3600)
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, loc)
	cases := map[string]time.Time{
		"30m":                  now.Add(-30 * time.Minute),
		"2d":                   now.Add(-48 * time.Hour),
		"10:05":                time.Date(2026, 10, 25, 10, 5, 0, 0, loc),
		"24.10":                time.Date(2026, 10, 24, 0, 0, 0, 0, loc),
		"24.10 23:09":          time.Date(2026, 10, 24, 23, 9, 0, 0, loc),
		"2026-10-20":           time.Date(2026, 10, 20, 0, 0, 0, 0, loc),
		"2026-10-25T03:00":     time.Date(2026, 10, 25, 3, 0, 0, 0, loc),
		"2026-10-25T03:00:05":  time.Date(2026, 10, 25, 3, 0, 5, 0, loc),
		"2026-10-25 03:00":     time.Date(2026, 10, 25, 3, 0, 0, 0, loc),
		"2026-10-25T09:00:00Z": time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC),
	}
	for in, want := range cases {
		got, err := Parse(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%q: got %v %v, want %v", in, got, err, want)
		}
	}
	if _, err := Parse("вчера", now); err == nil {
		t.Error("bad time accepted")
	}
}

func TestParseMonthsAgo(t *testing.T) {
	// The clocks change between the two dates: a calendar month keeps the local time.
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 20, 12, 34, 0, 0, loc)
	for in, want := range map[string]time.Time{
		"6mo":  time.Date(2026, 6, 20, 12, 34, 0, 0, loc),
		"12mo": time.Date(2025, 12, 20, 12, 34, 0, 0, loc),
		"30m":  now.Add(-30 * time.Minute),
	} {
		if got, err := Parse(in, now); err != nil || !got.Equal(want) {
			t.Errorf("%q: got %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"mo", "6 mo", "6mon", "-6mo"} {
		if got, err := Parse(in, now); err == nil {
			t.Errorf("%q accepted as %v", in, got)
		}
	}
}
