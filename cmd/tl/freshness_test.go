package main

import (
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestFreshnessLineUsesFullDateAcrossMidnight(t *testing.T) {
	now := time.Date(2026, 11, 25, 0, 1, 0, 0, time.Local)
	through := time.Date(2026, 11, 24, 23, 59, 0, 0, time.Local)
	got := transcriptdb.FreshnessLine("tl", through, now)
	want := "tl: данные актуальны на 2026-11-24 23:59:00\n"
	if !strings.Contains(got, want) {
		t.Fatalf("freshness line = %q, want date across midnight: %q", got, want)
	}
}

func TestFreshnessNamesUnreadTranscripts(t *testing.T) {
	at := time.Date(2026, 11, 24, 23, 59, 0, 0, time.Local)
	st := transcriptdb.State{DBThrough: at, Unread: []transcriptdb.UnreadFile{}}
	if got, want := st.Freshness("tl", at), transcriptdb.FreshnessLine("tl", at, at); got != want {
		t.Fatalf("all read: %q, want %q", got, want)
	}
	unknown := transcriptdb.State{DBThrough: at}
	if got := unknown.Freshness("tl", at); !strings.Contains(got, "полнота ответа не проверена") {
		t.Fatalf("a loader that has not looked yet: %q", got)
	}
	for _, path := range []string{"/a", "/b", "/c", "/d", "/e"} {
		st.Unread = append(st.Unread, transcriptdb.UnreadFile{Path: path, Since: at, Error: "denied"})
	}
	want := "tl: ответ может быть неполным, не читаются транскрипты: /a (с 2026-11-24 23:59: denied); /b (с 2026-11-24 23:59: denied); /c (с 2026-11-24 23:59: denied); ещё 2, все — в unread файла \n"
	if got := st.Freshness("tl", at); !strings.HasSuffix(got, "\n"+want) {
		t.Fatalf("freshness %q, want the line %q", got, want)
	}
}
