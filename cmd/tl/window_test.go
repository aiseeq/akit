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
	at := func(text string) time.Time {
		parsed, err := time.Parse("2006-01-02 15:04", text)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	for _, c := range []struct{ since, until, wantSince, wantUntil string }{
		{"29.12 08:00", "29.12 11:30", "2026-12-29 08:00", "2026-12-29 11:30"},
		{"01.01 00:00", "02.01 23:59", "2027-01-01 00:00", "2027-01-02 23:59"},
		{"29.12", "03.01", "2026-12-29 00:00", "2027-01-03 00:00"},
	} {
		for _, args := range [][]string{
			{"--all", "--since", c.since, "--until", c.until},
			{"--all", "--until=" + c.until, "--since=" + c.since},
		} {
			opts, err := parseArgs(args, january)
			if err != nil || !opts.since.Equal(at(c.wantSince)) || !opts.until.Equal(at(c.wantUntil)) {
				t.Errorf("%q: %v — %v, %v", args, opts.since, opts.until, err)
			}
		}
	}
	// A session has no default start: any end is good.
	if opts, err := parseArgs([]string{"--until", "20.12"}, january); err != nil || !opts.until.Equal(at("2026-12-20 00:00")) {
		t.Errorf("--until 20.12 of a session: %v, %v", opts.until, err)
	}
	for _, c := range []struct {
		args []string
		now  time.Time
		want string
	}{
		{[]string{"--since", "2027-06-01"}, january, "2027-06-01"},
		{[]string{"--all", "--until", "20.12"}, january, "give --since"},
		{[]string{"--all", "--until", "2026-12-20"}, january, "20.12.2026 "},
		{[]string{"--since", "23:50"}, time.Date(2027, 1, 2, 0, 10, 0, 0, time.UTC), "2027-01-02 23:50"},
		{[]string{"--since", "29.12 08:00", "--until", "29.12"}, january, "--since must be before --until"},
		{[]string{"--since", "10.09", "--until", "01.09"}, time.Date(2027, 10, 10, 0, 0, 0, 0, time.UTC), "--since must be before --until"},
	} {
		if _, err := parseArgs(c.args, c.now); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want an error with %q", c.args, err, c.want)
		}
	}
}

// The lines about the window name the year when it is not the current one.
func TestWindowNamesAnotherYear(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 10, 18, 0, 0, time.Local)
	last, this := time.Date(2026, 12, 29, 8, 0, 0, 0, time.Local), time.Date(2027, 1, 1, 9, 0, 0, 0, time.Local)
	for _, c := range []struct{ name, got, want string }{
		{"window", windowNote(options{since: last, until: this}, env{now: now}), "since 29.12.2026 08:00, until 01.01 09:00"},
		{"end", windowNote(options{until: last}, env{now: now}), "until 29.12.2026 08:00"},
		{"default start", windowNote(options{all: true}, env{now: now}), "since 26.12.2026 10:18 (default)"},
		{"hidden lines", rawSummary{hidden: 1, since: last}.notes(now), "1 line(s) since 29.12.2026 08:00 "},
		{"not counted", result{countedFrom: last}.earlier(0, now), "those before 29.12.2026 08:00,"},
		{"not counted this year", result{countedFrom: this}.earlier(0, now), "those before 01.01 09:00,"},
	} {
		if !strings.Contains(c.got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, c.got, c.want)
		}
	}
	// What is wrong with the flags comes before the advice to give --since.
	if _, err := parseArgs([]string{"--all", "--worktime", "--until", "2026-12-20"}, now); err == nil || err.Error() != "--worktime needs --grep" {
		t.Errorf("--worktime without --grep: %v", err)
	}
}
