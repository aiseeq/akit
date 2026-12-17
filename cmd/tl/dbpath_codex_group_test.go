package main

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDBCodexReferenceGroups(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendDBOnly
	for _, tc := range []struct {
		ref   string
		lines []int
	}{
		{"0199aaaa:1-9", []int{1, 2, 3, 4, 5, 6, 7, 8, 9}},
		{"0199aaaa:2..8", []int{2, 3, 4, 5, 6, 7, 8}},
		{"0199aaaa:1,3,4,5,9", []int{1, 3, 4, 5, 9}},
		{"id:0199aaaa:2-8", []int{2, 3, 4, 5, 6, 7, 8}},
		{"0199aaaa-0000-7000-8000-000000000001:2-8", []int{2, 3, 4, 5, 6, 7, 8}},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			prefix := strings.Split(tc.ref, ":")
			id := prefix[0]
			if id == "id" {
				id += ":" + prefix[1]
			}
			var wantOut, wantErr strings.Builder
			wantCode := 0
			for _, line := range tc.lines {
				code, out, errs := runTL(t, e, fmt.Sprintf("%s:%d", id, line))
				wantCode = max(wantCode, code)
				wantOut.WriteString(out)
				wantErr.WriteString(errs)
			}
			ch.rawQueries = nil
			code, out, errs := runTL(t, e, tc.ref)
			if code != wantCode || out != wantOut.String() || errs != wantErr.String() {
				t.Errorf("group=(%d,%q,%q), individual=(%d,%q,%q)", code, out, errs, wantCode, wantOut.String(), wantErr.String())
			}
			if len(ch.rawQueries) != 1 {
				t.Errorf("raw queries = %d, want 1", len(ch.rawQueries))
			}
		})
	}
}

// A longer prefix shared by a worker rollout and a Claude session stays ambiguous: only the worker's full UUID names
// it by its file name, as when its lines are read one by one.
func TestDBCodexReferenceLongPrefixStaysAmbiguous(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	claude := writeReviewClaude(t, e, "-home-x-proj", "0199aaaa-0000-4000-8000-000000000002",
		userRecord("2026-10-25T11:00:00.000Z", "neighbor one"),
		agentRecord("2026-10-25T11:00:01.000Z", "neighbor two"),
		userRecord("2026-10-25T11:00:02.000Z", "neighbor three"),
		agentRecord("2026-10-25T11:00:03.000Z", "neighbor four"))
	ch := newFakeCH(t, append(paths, claude), nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendDBOnly
	for _, ref := range []string{"0199aaaa-0000:3-4", "id:0199aaaa-0000:3-4"} {
		if code, out, _ := runTL(t, e, ref); code != 2 || out != "" {
			t.Errorf("%s: code %d, stdout %q; want an ambiguous id: code 2, no events", ref, code, out)
		}
	}
	ch.rawQueries = nil
	if code, out, _ := runTL(t, e, "0199aaaa-0000-7000-8000-000000000001:3-4"); code != 0 || strings.Contains(out, "neighbor") {
		t.Errorf("worker full UUID: code %d, stdout %q; want the worker's events", code, out)
	}
	if len(ch.rawQueries) != 1 {
		t.Errorf("worker full UUID: raw queries = %d, want 1", len(ch.rawQueries))
	}
}
