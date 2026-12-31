package main

import (
	"strings"
	"testing"
	"time"
)

func TestFilesFromLooksUpCandidatesOnlyForNarrowConditions(t *testing.T) {
	t.Parallel()
	const plain, candidates = " FROM files FINAL WHERE a OR b", " FROM files FINAL WHERE file_id IN (SELECT file_id FROM files WHERE a OR b) AND (a OR b)"
	if got := filesFrom(where{sql: "a OR b"}); got != candidates {
		t.Errorf("narrow: %s", got)
	}
	if got := filesFrom(where{sql: "a OR b", wide: true}); got != plain {
		t.Errorf("wide: %s", got)
	}
	long := strings.Repeat("x", candidateSQL)
	if got := filesFrom(where{sql: long}); strings.Count(got, long) != 2 {
		t.Error("a condition at the size bound is not looked up by candidates")
	}
	if got := filesFrom(where{sql: long + "x"}); got != " FROM files FINAL WHERE "+long+"x" {
		t.Error("a condition over the size bound is written twice")
	}

	now := time.Date(2030, 1, 31, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		since time.Time
		wide  bool
	}{
		{time.Time{}, false}, // the default period
		{now.Add(-candidateWindow), false},
		{now.Add(-candidateWindow - time.Second), true},
	} {
		d := &dbPath{opts: options{all: true, since: tc.since}, e: env{now: now}}
		if got := d.allFilePredicate().wide; got != tc.wide {
			t.Errorf("since %v: wide = %t, want %t", tc.since, got, tc.wide)
		}
	}
}
