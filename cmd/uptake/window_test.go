package main

import (
	"strings"
	"testing"
	"time"
)

// A date without a year is a past one: in January the days of December are of the year before.
func TestWindowWithoutYear(t *testing.T) {
	t.Parallel()
	january := time.Date(2027, 1, 2, 10, 18, 0, 0, time.UTC)
	got, err := parseUptakeArgs([]string{"--since", "29.12"}, january)
	if want := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC); err != nil || !got.since.Equal(want) || !got.until.Equal(january) || got.seed != 20261229 {
		t.Errorf("--since 29.12: %+v, %v", got, err)
	}
	// Before the default start: the answer names both bounds.
	if _, err := parseUptakeArgs([]string{"--until", "20.12"}, january); err == nil || !strings.Contains(err.Error(), "2026-12-26 10:18:00 and 2026-12-20 00:00:00") {
		t.Errorf("--until 20.12: %v", err)
	}
	if _, err := parseUptakeArgs([]string{"--since", "2026-12-30", "--until", "2026-12-30"}, january); err == nil || !strings.HasSuffix(err.Error(), "2026-12-30 00:00:00 and 2026-12-30 00:00:00") {
		t.Errorf("a given start is called the default one: %v", err)
	}
	for _, c := range []struct {
		args []string
		now  time.Time
	}{
		{[]string{"--since", "10.09", "--until", "01.09"}, time.Date(2027, 10, 10, 0, 0, 0, 0, time.UTC)},
		{[]string{"--since", "29.12 08:00", "--until", "29.12"}, january},
	} {
		if _, err := parseUptakeArgs(c.args, c.now); err == nil || !strings.Contains(err.Error(), "--since must be before --until") {
			t.Errorf("%q: %v", c.args, err)
		}
	}
}
