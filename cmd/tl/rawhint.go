package main

import "time"

// rawHintWindow is the window from which --raw takes long enough for a hint: it often has to match the lines its index
// finds, whole ones of JSON.
const rawHintWindow = 7 * 24 * time.Hour

const rawHintText = `tl: --raw searches whole JSON lines; --grep is faster over a long window: --role cmd --grep '^Agent ' for the calls of a tool, --json for whole lines. ` +
	"Only --raw sees the other JSON fields and what Write and Edit put into a file"

// rawHint names --grep for a --raw over a long window; empty when the window is short or --grep is there.
func rawHint(opts options, now time.Time) string {
	if opts.raw == "" || opts.grep != "" || opts.usage {
		return ""
	}
	since, until := opts.since, opts.until
	if since.IsZero() {
		if !opts.all {
			return ""
		}
		since = now.Add(-sinceDefault)
	}
	if until.IsZero() {
		until = now
	}
	if until.Sub(since) < rawHintWindow {
		return ""
	}
	return rawHintText
}
