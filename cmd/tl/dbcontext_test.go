package main

import (
	"slices"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

func TestContextIndexesUsesFilteredFileOrderAndMergesWindows(t *testing.T) {
	rows := []sortedHit{
		{hit: hit{src: source{Path: "/b.jsonl"}, ev: transcript.Event{Line: 4}}, seq: 2, matched: true},
		{hit: hit{src: source{Path: "/a.jsonl"}, ev: transcript.Event{Line: 8}}, seq: 1},
		{hit: hit{src: source{Path: "/b.jsonl"}, ev: transcript.Event{Line: 1}}, seq: 1},
		{hit: hit{src: source{Path: "/a.jsonl"}, ev: transcript.Event{Line: 8}}, seq: 2, matched: true},
		{hit: hit{src: source{Path: "/b.jsonl"}, ev: transcript.Event{Line: 9}}, seq: 3},
		{hit: hit{src: source{Path: "/a.jsonl"}, ev: transcript.Event{Line: 3}}, seq: 1},
		{hit: hit{src: source{Path: "/b.jsonl"}, ev: transcript.Event{Line: 1}}, seq: 0},
	}
	if got, want := contextIndexes(rows, 1), []int{0, 1, 2, 3, 4}; !slices.Equal(got, want) {
		t.Fatalf("context indexes = %v, want %v", got, want)
	}
}

func TestContextWindowHugeRadiusAndSharedEventSequence(t *testing.T) {
	sequence := []bool{false, false, false, true, false, false, false, true, false, false}
	shared := contextWindow(sequence, 2)
	if !slices.Equal(shared, []bool{false, true, true, true, true, true, true, true, true, true}) {
		t.Fatalf("overlapping windows: %v", shared)
	}
	all := make([]bool, len(sequence))
	all[2] = true
	wantAll := make([]bool, len(sequence))
	for i := range wantAll {
		wantAll[i] = true
	}
	if got := contextWindow(all, int(^uint(0)>>1)); !slices.Equal(got, wantAll) {
		t.Fatalf("max-int radius overflowed: %v", got)
	}
	if got := contextWindow(make([]bool, len(sequence)), int(^uint(0)>>1)); !slices.Equal(got, make([]bool, len(sequence))) {
		t.Fatalf("no-match window retained events: %v", got)
	}
}

func TestContextWindowOrderAndDuplicates(t *testing.T) {
	matches := []bool{false, false, false, false, false, false, false, true, false, true, true, false, false, false, false, false, true}
	for radius, want := range map[int][]int{
		0: {7, 9, 10, 16},
		2: {5, 6, 7, 8, 9, 10, 11, 12, 14, 15, 16},
		3: {4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		5: {2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
	} {
		window := []int{}
		for i, keep := range contextWindow(matches, radius) {
			if keep {
				window = append(window, i)
			}
		}
		if !slices.Equal(window, want) {
			t.Errorf("radius %d: database window gave events %v, want %v", radius, window, want)
		}
	}
}

func TestContextWindowManyOverlappingMatchesIsLinear(t *testing.T) {
	const count = 250_000
	matches := make([]bool, count)
	for i := range matches {
		matches[i] = true
	}
	started := time.Now()
	got := contextWindow(matches, count/2)
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("context selection took %s for %d overlapping matches", elapsed, count)
	}
	if len(got) != count {
		t.Fatalf("got %d rows, want %d", len(got), count)
	}
	for i, selected := range got {
		if !selected {
			t.Fatalf("row %d was not selected", i)
		}
	}
}

func TestContextWindowBoundsDoNotOverflowNearMaxInt(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	lo, hi := contextWindowBounds(maxInt-5, maxInt-10, maxInt)
	if lo != 5 || hi != maxInt-1 {
		t.Fatalf("bounds near MaxInt = (%d,%d), want (5,%d)", lo, hi, maxInt-1)
	}
	if lo, hi := contextWindowBounds(0, maxInt, 100); lo != 0 || hi != 99 {
		t.Fatalf("huge radius bounds = (%d,%d), want (0,99)", lo, hi)
	}
}
