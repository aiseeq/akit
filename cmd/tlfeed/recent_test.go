package main

import (
	"regexp"
	"time"
)

// daysOn is how many days the samples are moved: written for the last day of 2026, they stay as old as they were then.
// The loader and the server keep events for 90 days by their own clocks, so rows of samples left in 2026 would be gone.
var daysOn = int(time.Since(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)) / (24 * time.Hour))

var sampleDay = regexp.MustCompile(`\b2026-[0-9]{2}-[0-9]{2}([T ][0-9]{2}:)`)

// recent moves the days of the timestamps in text by daysOn; the dates in names of files stay.
func recent(text string) string {
	return sampleDay.ReplaceAllStringFunc(text, func(found string) string {
		day, rest := found[:len(time.DateOnly)], found[len(time.DateOnly):]
		at, err := time.Parse(time.DateOnly, day)
		if err != nil {
			panic(err)
		}
		return at.AddDate(0, 0, daysOn).Format(time.DateOnly) + rest
	})
}
