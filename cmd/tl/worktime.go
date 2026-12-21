package main

import (
	"fmt"
	"io"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

const (
	defaultWorkGap  = 3 * time.Minute
	defaultKeyGap   = 15 * time.Minute
	maxWorktimeYear = 9999
)

type interval struct{ start, end time.Time }

type sourceActivity struct {
	src        source
	parentPath string
	events     []time.Time
	keyTimes   []time.Time
}

var worktimeActivityRoleList = []transcript.Role{transcript.User, transcript.Ask, transcript.Peer, transcript.Agent, transcript.Cmd, transcript.Out, transcript.Note}
var worktimeKeyRoleList = []transcript.Role{transcript.User, transcript.Agent, transcript.Cmd, transcript.Note, transcript.Peer}
var worktimeActivityRoles = roleSet(worktimeActivityRoleList...)

// activitySegments bounds each burst by its event times and gives every burst at least one minute.
func activitySegments(events []time.Time, gap time.Duration) []interval {
	slices.SortFunc(events, func(a, b time.Time) int { return a.Compare(b) })
	if len(events) == 0 {
		return nil
	}
	segments := make([]interval, 0, len(events))
	start, last := events[0], events[0]
	closeSegment := func() {
		end := last
		if end.Sub(start) < time.Minute {
			end = start.Add(time.Minute)
		}
		segments = append(segments, interval{start, end})
	}
	for _, at := range events[1:] {
		if at.Sub(last) > gap {
			closeSegment()
			start = at
		}
		last = at
	}
	closeSegment()
	return segments
}

func unionIntervals(in []interval) []interval {
	if len(in) == 0 {
		return nil
	}
	slices.SortFunc(in, func(a, b interval) int { return a.start.Compare(b.start) })
	out := []interval{in[0]}
	for _, cur := range in[1:] {
		last := &out[len(out)-1]
		if !cur.start.After(last.end) {
			if cur.end.After(last.end) {
				last.end = cur.end
			}
		} else {
			out = append(out, cur)
		}
	}
	return out
}

func clipIntervals(in []interval, window interval) []interval {
	out := make([]interval, 0, len(in))
	for _, span := range in {
		if span.start.Before(window.start) {
			span.start = window.start
		}
		if span.end.After(window.end) {
			span.end = window.end
		}
		if span.start.Before(span.end) {
			out = append(out, span)
		}
	}
	return out
}

func roundedWork(d time.Duration) time.Duration {
	const quantum = 15 * time.Minute
	if d <= 0 {
		return 0
	}
	return time.Duration(math.Ceil(float64(d)/float64(quantum))) * quantum
}

func jiraDuration(d time.Duration) string {
	minutes := int(roundedWork(d).Minutes())
	hours, mins := minutes/60, minutes%60
	if hours == 0 {
		return fmt.Sprintf("%dm", mins)
	}
	if mins == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh %dm", hours, mins)
}

// plainWorktimeKey tells a key without regexp operators.
func plainWorktimeKey(key string) bool { return !strings.ContainsAny(key, `.+*?()|[]{}^$\\`) }

func worktimePattern(pattern string) string {
	if !plainWorktimeKey(pattern) {
		return pattern
	}
	// \b in RE2 knows only ASCII word characters; a key in another script needs Unicode letter and digit classes.
	return `(?:^|[^\p{L}\p{N}_])` + pattern + `(?:$|[^\p{L}\p{N}_])`
}

func keyWindows(activity sourceActivity, keyGap time.Duration) []interval {
	if len(activity.keyTimes) == 0 {
		return nil
	}
	keys := append([]time.Time(nil), activity.keyTimes...)
	events := append([]time.Time(nil), activity.events...)
	slices.SortFunc(keys, func(a, b time.Time) int { return a.Compare(b) })
	slices.SortFunc(events, func(a, b time.Time) int { return a.Compare(b) })
	var windows []interval
	eventIndex := 0
	start, lastKey := keys[0], keys[0]
	appendWindow := func(from, through time.Time) {
		limit := through.Add(keyGap)
		for eventIndex < len(events) && events[eventIndex].Before(from) {
			eventIndex++
		}
		lastActivity := from
		for eventIndex < len(events) && !events[eventIndex].After(limit) {
			lastActivity = events[eventIndex]
			eventIndex++
		}
		end := lastActivity
		if end.Equal(from) {
			end = from.Add(time.Minute)
		}
		windows = append(windows, interval{from, end})
	}
	for _, at := range keys[1:] {
		if at.Sub(lastKey) > keyGap {
			appendWindow(start, lastKey)
			start = at
		}
		lastKey = at
	}
	appendWindow(start, lastKey)

	return windows
}

func childStartsInParentWindow(windows []interval, at time.Time) bool {
	for _, window := range windows {
		if !at.Before(window.start) && !at.After(window.end.Add(time.Minute)) {
			return true
		}
	}
	return false
}

func parentTranscriptPath(src source) string {
	// A subagent lies in <parent id>/subagents/, and its short ParentID comes from that directory.
	if src.ParentID == "" {
		return ""
	}
	parentDir := filepath.Dir(filepath.Dir(src.Path))
	parentID := filepath.Base(parentDir)
	if strings.HasPrefix(parentID, src.ParentID) || strings.HasPrefix(src.ParentID, parentID) {
		return parentDir + ".jsonl"
	}
	return ""
}

func matchedParentWindows(activities map[string]sourceActivity, matched map[string]bool, keyGap time.Duration) map[string][]interval {
	windows := make(map[string][]interval)
	for path, hasKey := range matched {
		if hasKey {
			windows[path] = keyWindows(activities[path], keyGap)
		}
	}
	return windows
}

func worktimeIntervals(activities map[string]sourceActivity, windows map[string][]interval,
	gap, keyGap time.Duration, timeWindow interval) ([]interval, bool) {
	var intervals []interval
	matched := false
	for _, id := range slices.Sorted(maps.Keys(activities)) {
		activity := activities[id]
		ownWindows := keyWindows(activity, keyGap)
		parentWindows := windows[activity.parentPath]
		launchedInParent := childStartsInParentWindow(parentWindows, firstTime(activity.events))
		if len(ownWindows) == 0 && !launchedInParent {
			continue
		}
		matched = true
		segments := activitySegments(append([]time.Time(nil), activity.events...), gap)
		if len(ownWindows) > 0 {
			for _, ownWindow := range ownWindows {
				intervals = append(intervals, clipIntervals(clipIntervals(segments, ownWindow), timeWindow)...)
			}
		}
		if launchedInParent && len(activity.events) > 0 {
			intervals = append(intervals, clipIntervals(segments, timeWindow)...)
		}
	}
	return intervals, matched
}

func firstTime(events []time.Time) time.Time {
	if len(events) == 0 {
		return time.Time{}
	}
	first := events[0]
	for _, at := range events[1:] {
		if at.Before(first) {
			first = at
		}
	}
	return first
}

// workweekShare converts agent wall time (24×7, 168 hours a week) to Jira hours of an 8×5 week (40 hours),
// rounded up to 15m: one 15m step of the week is 63m of wall time, so whole steps are counted without the
// remainder lost by dividing durations.
func workweekShare(wall time.Duration) time.Duration {
	const step = 15 * time.Minute
	const wallStep = step * 168 / 40
	if wall <= 0 {
		return 0
	}
	steps := wall / wallStep
	if wall%wallStep != 0 {
		steps++
	}
	return steps * step
}

// writeWorktimeOutput prints the rounded time of each local day and their sum; with workweek — one line with
// the wall time of the whole period in hours of an 8×5 week.
func writeWorktimeOutput(intervals []interval, matched, workweek bool, w io.Writer) int {
	if !matched {
		fmt.Fprintln(w, "tl: no sessions with matching key")
		return exitNone
	}
	merged := unionIntervals(intervals)
	if len(merged) == 0 {
		fmt.Fprintln(w, "tl: no activity in the selected time window")
		return exitNone
	}
	if workweek {
		var wall time.Duration
		for _, span := range merged {
			wall += span.end.Sub(span.start)
		}
		fmt.Fprintf(w, "total\t%s\n", jiraDuration(workweekShare(wall)))
		return 0
	}
	byDay := map[string]time.Duration{}
	for _, span := range merged {
		for at := span.start; at.Before(span.end); {
			local := at.In(time.Local)
			day := local.Format(time.DateOnly)
			midnight := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, time.Local)
			end := span.end
			if midnight.Before(end) {
				end = midnight
			}
			byDay[day] += end.Sub(at)
			at = end
		}
	}
	days := slices.Sorted(maps.Keys(byDay))
	var total time.Duration
	for _, day := range days {
		daily := roundedWork(byDay[day])
		total += daily
		fmt.Fprintf(w, "%s\t%s\n", day, jiraDuration(byDay[day]))
	}
	fmt.Fprintf(w, "total\t%s\n", jiraDuration(total))
	return 0
}
