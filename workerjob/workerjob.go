// Package workerjob reads the names worker gives the folders of its jobs.
package workerjob

import "time"

// Created returns the minute worker created the job in whose folder is called name, MMDD-HHMM-…: the last such minute
// not after ref, in the time zone of ref. It is false for a name of another form and for a date neither the year of
// ref nor the year before has.
func Created(name string, ref time.Time) (time.Time, bool) {
	const form = "0102-1504"
	if len(name) <= len(form) || name[len(form)] != '-' {
		return time.Time{}, false
	}
	// The year of the parsed time is 0, a leap one: 0229 passes here, and the year decides below.
	t, err := time.Parse(form, name[:len(form)])
	if err != nil {
		return time.Time{}, false //nolint:error-masked-as-false-bool // a name of another form is the answer false
	}
	for _, year := range []int{ref.Year(), ref.Year() - 1} {
		created := time.Date(year, t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, ref.Location())
		if created.Day() == t.Day() && !created.After(ref) {
			return created, true
		}
	}
	return time.Time{}, false
}
