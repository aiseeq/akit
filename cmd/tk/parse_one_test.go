package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A ticket is read into the same fields by the list, by the list with a cache and by the wait that names it, and what
// is wrong with it is told in the same words.
func TestTicketIsReadTheSameByEveryReader(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, err string }{
		{"20260102-0304-HI-DO-some-key.md", "# Title\nСтатус: в работе\n\n## Журнал\n- 2026-02-03 04:05 session - note\n", ""},
		{"20260102-0304-MED-no-title.md", "Статус: открыт\n", ""},
		{"20260102-0304-MED-odd-status.md", "# Title\nСтатус: странный\n", "odd-status.md"},
		{"20261302-0304-MED-bad-date.md", "# Title\nСтатус: открыт\n", "invalid task filename 20261302-0304-MED-bad-date.md"},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, tc.name)
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		name, _ := parseTaskName(tc.name)
		listed, listErr := parseTasks(dir, entries, false)
		cached, cacheErr := loadCachedTaskFromEntries(path, false, map[string]parseCacheEntry{})
		waited, found, _, waitErr := lookupWaitEntry(entries, dir, name.slug)
		linked, linkErr := parseTask(path, tc.body, false) // the reader of the blocking links, it has no use for the times
		if tc.err != "" {
			if listErr == nil || cacheErr == nil || waitErr == nil {
				t.Errorf("%s: errors %v, %v, %v", tc.name, listErr, cacheErr, waitErr)
				continue
			}
			if !strings.Contains(listErr.Error(), tc.err) || cacheErr.Error() != listErr.Error() || !strings.HasSuffix(waitErr.Error(), listErr.Error()) {
				t.Errorf("%s: errors %q, %q, %q", tc.name, listErr, cacheErr, waitErr)
			}
			continue
		}
		if listErr != nil || cacheErr != nil || waitErr != nil || linkErr != nil || len(listed) != 1 || !found {
			t.Fatalf("%s: %v, %v, %v, %v, listed %d, found %v", tc.name, listErr, cacheErr, waitErr, linkErr, len(listed), found)
		}
		linked.created, linked.changed = listed[0].created, listed[0].changed
		if !reflect.DeepEqual(listed[0], cached) || !reflect.DeepEqual(listed[0], *waited) || !reflect.DeepEqual(listed[0], linked) {
			t.Errorf("%s: list %+v, cache %+v, wait %+v, link %+v", tc.name, listed[0], cached, *waited, linked)
		}
	}
}
