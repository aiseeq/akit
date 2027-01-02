package timearg

import (
	"strings"
	"testing"
	"time"
)

func TestWindowTimes(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("UTC+1", 3600)
	day := func(y int, m time.Month, d, h, minute int) time.Time { return time.Date(y, m, d, h, minute, 0, 0, loc) }
	january, october := day(2027, 1, 2, 10, 18), day(2027, 10, 10, 12, 0)
	none := time.Time{}
	for _, c := range []struct {
		name, since, until   string
		now                  time.Time
		wantSince, wantUntil time.Time
	}{
		{"both last year", "29.12 08:00", "29.12 11:30", january, day(2026, 12, 29, 8, 0), day(2026, 12, 29, 11, 30)},
		{"both this year", "01.01 00:00", "02.01 23:59", january, day(2027, 1, 1, 0, 0), day(2027, 1, 2, 23, 59)},
		{"across the year", "29.12", "03.01", january, day(2026, 12, 29, 0, 0), day(2027, 1, 3, 0, 0)},
		{"start only", "29.12 08:00:05", "", january, day(2026, 12, 29, 8, 0).Add(5 * time.Second), none},
		{"start is now", "02.01 10:18", "", january, january, none},
		{"end only, past", "", "29.12", january, none, day(2026, 12, 29, 0, 0)},
		{"end only, tomorrow", "", "03.01", january, none, day(2027, 1, 3, 0, 0)},
		{"end only, far ahead this year", "", "15.03", january, none, day(2026, 3, 15, 0, 0)},
		{"end only, later today", "", "02.01 12:00", january, none, day(2027, 1, 2, 12, 0)},
		{"end only, late tomorrow", "", "03.01 23:59", january, none, day(2027, 1, 3, 23, 59)},
		{"end only, the day after tomorrow", "", "04.01", january, none, day(2026, 1, 4, 0, 0)},
		{"end only, over half a year ago", "", "01.03", october, none, day(2027, 3, 1, 0, 0)},
		{"end only, next year", "", "01.01", day(2026, 12, 31, 12, 0), none, day(2027, 1, 1, 0, 0)},
		{"end follows a start with a year", "2026-06-01", "01.09", january, day(2026, 6, 1, 0, 0), day(2026, 9, 1, 0, 0)},
		{"end follows an age", "30d", "25.12", january, january.Add(-30 * 24 * time.Hour), day(2026, 12, 25, 0, 0)},
		{"one moment", "29.12 08:00", "29.12 08:00", january, day(2026, 12, 29, 8, 0), day(2026, 12, 29, 8, 0)},
		{"within a year", "01.09", "10.09", october, day(2027, 9, 1, 0, 0), day(2027, 9, 10, 0, 0)},
		{"leap day of last year", "29.02", "", day(2029, 1, 5, 0, 0), day(2028, 2, 29, 0, 0), none},
		{"leap day of three years ago", "29.02", "", january, day(2024, 2, 29, 0, 0), none},
		{"leap day ahead this year", "29.02", "", day(2028, 1, 10, 0, 0), day(2024, 2, 29, 0, 0), none},
		{"end on a leap day ahead this year", "", "29.02", day(2028, 1, 10, 0, 0), none, day(2024, 2, 29, 0, 0)},
		{"end on the first leap day after the start", "2026-03-01", "29.02", day(2029, 1, 2, 0, 0), day(2026, 3, 1, 0, 0), day(2028, 2, 29, 0, 0)},
		{"year of the start in the local zone", "2026-12-31T23:30:00Z", "01.01 01:00", january, day(2027, 1, 1, 0, 30), day(2027, 1, 1, 1, 0)},
		{"nothing given", "", "", january, none, none},
	} {
		since, until, err := window(c.since, c.until).Times(c.now)
		if err != nil || !since.Equal(c.wantSince) || !until.Equal(c.wantUntil) {
			t.Errorf("%s: %v — %v, %v; want %v — %v", c.name, since, until, err, c.wantSince, c.wantUntil)
		}
	}
	// The start is of 2026 in UTC and of 2025 where the user is.
	west := time.FixedZone("UTC-5", -5*3600)
	_, until, err := window("2026-01-01T03:00:00Z", "31.12 23:00").Times(time.Date(2027, 1, 2, 10, 0, 0, 0, west))
	if want := time.Date(2025, 12, 31, 23, 0, 0, 0, west); err != nil || !until.Equal(want) {
		t.Errorf("end in the local year of the start: %v, %v; want %v", until, err, want)
	}
	const order = "--since must be before --until"
	for _, c := range []struct {
		since, until string
		now          time.Time
		want         string
	}{
		{"29.12 08:00", "29.12", january, order},
		{"10.09", "01.09", october, order},
		{"2026-12-30", "2026-12-29", january, order},
		{"01.03", "29.02", day(2028, 3, 5, 0, 0), order},
		{"2d", "29.02 12:00", day(2028, 3, 5, 0, 0), order},
		{"2d", "29.02", january, order}, // the next one is more than a year ahead
		{"2027-06-01", "", january, "2027-06-01 00:00:00"},
		{"2027-06-01", "2027-07-01", january, "2027-06-01 00:00:00"},
		{"23:50", "", day(2027, 1, 2, 0, 10), "2027-01-02 23:50:00"},
		{"вчера", "", january, "invalid --since"},
		{"30.02", "", january, "invalid --since"},
		{"1d", "вчера", january, "invalid --until"},
		{"", "30.02", january, "invalid --until"},
	} {
		if since, until, err := window(c.since, c.until).Times(c.now); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q — %q at %v: %v — %v, %v; want an error with %q", c.since, c.until, c.now, since, until, err, c.want)
		}
	}
	// A flag given an empty value is an error, not a flag left out.
	var w Window
	w.SetSince("")
	if _, _, err := w.Times(january); err == nil {
		t.Error("empty --since accepted")
	}
}

// window gives the bounds that are not empty.
func window(since, until string) *Window {
	var w Window
	if until != "" {
		w.SetUntil(until)
	}
	if since != "" {
		w.SetSince(since)
	}
	return &w
}

// Parse keeps a date without a year in the current one: the time limits of other programs are ahead.
func TestParseKeepsTheYear(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 10, 18, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"03.01 09:00": time.Date(2027, 1, 3, 9, 0, 0, 0, time.UTC),
		"29.12":       time.Date(2027, 12, 29, 0, 0, 0, 0, time.UTC),
	} {
		if got, err := Parse(in, now); err != nil || !got.Equal(want) {
			t.Errorf("%q: %v, %v; want %v", in, got, err, want)
		}
	}
}
