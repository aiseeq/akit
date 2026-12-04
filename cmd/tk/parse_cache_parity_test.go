package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// parityQueue is a project whose ticket files are old enough for the parse cache to keep.
func parityQueue(t *testing.T) unblockQueue {
	t.Helper()
	q := newUnblockQueue(t)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(q.home, ".cache"))
	t.Setenv("TK_NO_PARSE_CACHE", "")
	docsFolderDirs(t, filepath.Join(q.home, "git", "p1", ".git"), filepath.Join(q.home, "git", "p2", ".git"))
	gateDir := filepath.Join(q.home, ".local", "state", "queue")
	docsFolderDirs(t, gateDir)
	gate, err := json.Marshal(map[string]any{
		"at": time.Now().Add(-time.Minute).Format(time.RFC3339), "live": []string{"p1", "p2"},
		"open": []string{"MED", "MED-DO", "MED-HUNT", "MED-ARCH"}, "open_by_root": map[string][]string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gateDir, "gate.json"), gate, 0o600); err != nil {
		t.Fatal(err)
	}
	return q
}

func (q unblockQueue) old(dir, name, body string) {
	q.t.Helper()
	path := writeRunMainTask(q.t, dir, name+".md", body)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, at, at); err != nil {
		q.t.Fatal(err)
	}
}

type parityPass struct {
	name, out, errout string
	reads             int
}

// passes runs the same list with an empty cache, from the cache and without one.
func (q unblockQueue) passes(args ...string) []parityPass {
	q.t.Helper()
	if err := os.RemoveAll(filepath.Join(q.home, ".cache")); err != nil {
		q.t.Fatal(err)
	}
	defer func() {
		parseCacheBeforeRead = nil
		q.t.Setenv("TK_NO_PARSE_CACHE", "")
	}()
	var passes []parityPass
	for _, name := range []string{"empty", "cached", "off"} {
		pass := parityPass{name: name}
		parseCacheBeforeRead = func(string) { pass.reads++ }
		if name == "off" {
			q.t.Setenv("TK_NO_PARSE_CACHE", "1")
		}
		var out, errout bytes.Buffer
		if code := runMain(append([]string{"ls", "--json"}, args...), time.Now(), &out, &errout); code != 0 {
			q.t.Fatalf("%s: code=%d err=%q", name, code, errout.String())
		}
		pass.out, pass.errout = out.String(), errout.String()
		passes = append(passes, pass)
	}
	return passes
}

type parityRow struct {
	Slug    string `json:"slug"`
	CanTake bool   `json:"can_take"`
}

func parityRows(t *testing.T, out string) []parityRow {
	t.Helper()
	var rows []parityRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func parityTicket(status, header string, records ...string) string {
	var body strings.Builder
	body.WriteString("# title\n\nСтатус: " + status + "\n" + header + "\n## Приёмка\n- check\n\n## Журнал\n- 2026-01-01 10:00 открыт — tester\n")
	for _, record := range records {
		body.WriteString("- 2026-01-" + record + "\n")
	}
	return body.String()
}

func TestCanTakeFromTheCacheIsWhatNextGives(t *testing.T) {
	const wait = "02 10:00 ждёт — tester — ответ"
	const earlier = "01 11:00 готово — checker: checked" // closed and reopened before the wait
	const closed, rejected = "03 10:00 готово — checker: checked", "03 10:00 отклонён — tester: no"
	for name, tc := range map[string]struct {
		header, status string
		records        []string
		want           bool
	}{
		"link closed after":   {"Заблокирован: blocker\nЖдёт: ответ\n", "готово", []string{closed}, true},
		"link rejected after": {"Заблокирован: blocker\nЖдёт: ответ\n", "отклонён", []string{rejected}, true},
		"link closed before":  {"Заблокирован: blocker\nЖдёт: ответ\n", "готово", []string{earlier}, false},
		"link open":           {"Заблокирован: blocker\nЖдёт: ответ\n", "в работе", nil, false},
		"text closed after":   {"Ждёт: после blocker\n", "готово", []string{closed}, true},
		"text rejected after": {"Ждёт: после blocker\n", "отклонён", []string{rejected}, true},
		"text closed before":  {"Ждёт: после blocker\n", "готово", []string{earlier}, false},
		"text open":           {"Ждёт: после blocker\n", "в работе", nil, false},
		"same minute":         {"Ждёт: после blocker\n", "готово", []string{"02 10:00 готово — checker: checked"}, false},
		"no close record":     {"Ждёт: после blocker\n", "готово", nil, false},
		"closed twice":        {"Ждёт: после blocker\n", "готово", []string{closed, earlier}, true},
		"blocker had waited":  {"Ждёт: после blocker\n", "готово", []string{"01 11:00 ждёт — tester — ответ", closed}, true},
	} {
		t.Run(name, func(t *testing.T) {
			q := parityQueue(t)
			q.old(q.dir, "20260101-1000-MED-blocker", parityTicket(tc.status, "Исполнитель: other\n", tc.records...))
			q.old(q.dir, "20260101-1100-MED-waiter", parityTicket("ждёт", tc.header, earlier, "01 11:10 в работе — tester", wait))
			for _, pass := range q.passes() {
				for _, row := range parityRows(t, pass.out) {
					if row.Slug == "waiter" && row.CanTake != tc.want {
						t.Errorf("%s: can_take=%v", pass.name, row.CanTake)
					}
				}
			}
			if got := q.wakes("waiter"); got != tc.want {
				t.Fatalf("tk next gives it: %v", got)
			}
		})
	}

	t.Run("an unpadded hour", func(t *testing.T) {
		q := parityQueue(t)
		q.old(q.dir, "20260101-1000-MED-blocker", parityTicket("готово", "", "02 10:00 готово — checker: checked"))
		q.old(q.dir, "20260101-1100-MED-waiter", parityTicket("ждёт", "Ждёт: после blocker\n", "02 9:00 ждёт — tester — ответ"))
		for _, pass := range q.passes() {
			if rows := parityRows(t, pass.out); len(rows) != 1 || !rows[0].CanTake {
				t.Errorf("%s: %+v", pass.name, rows)
			}
		}
		if !q.wakes("waiter") {
			t.Fatal("tk next does not give it")
		}
	})

	t.Run("a wait without its record", func(t *testing.T) {
		q := parityQueue(t)
		q.old(q.dir, "20260101-1000-MED-blocker", parityTicket("готово", "", closed))
		q.old(q.dir, "20260101-1100-MED-waiter", parityTicket("ждёт", "Ждёт: после blocker\n"))
		for _, pass := range q.passes() {
			if rows := parityRows(t, pass.out); len(rows) != 1 || rows[0].CanTake {
				t.Errorf("%s: %+v", pass.name, rows)
			}
		}
		if q.wakes("waiter") {
			t.Fatal("tk next gives it")
		}
	})
}

func TestListIsTheSameWithAndWithoutTheParseCache(t *testing.T) {
	q := parityQueue(t)
	p2 := filepath.Join(q.home, "git", "p2", "docs", "tasks")
	archive := filepath.Join(q.home, "git", "p1", "docs", "tasks-archive")
	docsFolderDirs(t, archive)
	const wait = "02 10:00 ждёт — tester — ответ"
	const closed = "03 10:00 готово — checker (session s1): checked"
	ahead := time.Now().AddDate(1, 0, 0).Format("2006-01-02")
	n := 0
	add := func(dir, slug, status, header string, records ...string) {
		n++
		q.old(dir, time.Date(2026, 1, 1, 0, n, 0, 0, time.UTC).Format("20060102-1504")+"-MED-"+slug, parityTicket(status, header, records...))
	}
	add(q.dir, "b-open", "открыт", "Блокирует: w-link-open\n")
	add(q.dir, "b-done", "готово", "Исполнитель: maker\n", closed)
	add(q.dir, "b-rejected", "отклонён", "", "03 10:00 отклонён — tester: no")
	add(q.dir, "b-early", "готово", "", "01 11:00 готово — checker: checked")
	add(q.dir, "b-renamed", "готово", "", "01 12:00 переименован — tester: b-former → b-renamed", closed)
	add(p2, "far-done", "готово", "", closed)
	add(p2, "far-open", "на проверке", "Исполнитель: far\n")
	add(archive, "b-archived", "готово", "", closed)

	add(q.dir, "w-link-done", "ждёт", "Заблокирован: b-done\nЖдёт: ответ\n", wait)
	add(q.dir, "w-link-rejected", "ждёт", "Заблокирован: b-rejected\nЖдёт: ответ\n", wait)
	add(q.dir, "w-link-early", "ждёт", "Заблокирован: b-early\nЖдёт: ответ\n", wait)
	add(q.dir, "w-link-open", "ждёт", "Заблокирован: b-open\nЖдёт: ответ\n", wait)
	add(q.dir, "w-link-both", "ждёт", "Заблокирован: b-done\nЗаблокирован: b-open\nЖдёт: ответ\n", wait)
	add(q.dir, "w-link-renamed", "ждёт", "Заблокирован: b-former\nЖдёт: ответ\n", wait)
	add(q.dir, "w-link-far", "ждёт", "Заблокирован: git/p2/far-done\nЖдёт: ответ\n", wait)
	add(q.dir, "w-link-archived", "ждёт", "Заблокирован: b-archived\nЖдёт: ответ\n", wait)
	add(q.dir, "w-link-moved", "ждёт", "Заблокирован: moved\nЖдёт: ответ\n", wait)
	add(q.dir, "w-text-done", "ждёт", "Ждёт: после b-done\n", wait)
	add(q.dir, "w-text-early", "ждёт", "Ждёт: после b-early\n", wait)
	add(q.dir, "w-text-open", "ждёт", "Ждёт: после b-open\n", wait)
	add(q.dir, "w-text-far", "ждёт", "Ждёт: git/p2/far-done\n", wait)
	add(q.dir, "w-text-far-open", "ждёт", "Ждёт: git/p2/far-open\n", wait)
	add(q.dir, "w-text-moved", "ждёт", "Ждёт: после moved\n", wait)
	add(q.dir, "w-text-unresolved", "ждёт", "Ждёт: после b-done и A-1…3\n", wait)
	add(q.dir, "w-date-past", "ждёт", "Ждёт: 2026-01-03 ответ\n", wait)
	add(q.dir, "w-date-ahead", "ждёт", "Ждёт: "+ahead+" ответ\n", wait)
	add(q.dir, "w-date-link", "ждёт", "Заблокирован: b-done\nЖдёт: "+ahead+" ответ\n", wait)
	add(q.dir, "w-gone-closed", "ждёт", "Ждёт: ответ\n", wait, "03 10:00 разблокирован — tester — b-done: закрыт")
	add(q.dir, "w-gone-reopened", "ждёт", "Ждёт: ответ\n", wait, "03 10:00 разблокирован — tester — b-open: закрыт")
	add(q.dir, "w-gone-unlinked", "ждёт", "Ждёт: ответ\n", wait, "03 10:00 разблокирован — tester — b-open: связь снята")
	add(q.dir, "w-gone-before", "ждёт", "Ждёт: ответ\n", "01 11:00 разблокирован — tester — b-done: закрыт", wait)
	add(q.dir, "w-journal-due", "ждёт", "Вид: журнал\nЖдёт: после b-done\n", wait)
	add(q.dir, "w-no-record", "ждёт", "Ждёт: после b-done\n")

	add(q.dir, "journal", "открыт", "Вид: журнал\n")
	add(q.dir, "mine", "в работе", "Исполнитель: p1-master\nЗаказчик: buyer\n", "02 10:00 в работе — p1-master")
	add(q.dir, "other", "в работе", "Исполнитель: other\nБез проверки: да\n", "02 10:00 в работе — other")
	add(q.dir, "checked", "на проверке", "Исполнитель: other\n", "02 10:00 на проверке — other")
	add(q.dir, "blocked", "открыт", "Заблокирован: b-open\nЗаблокирован: git/p2/far-open\n")
	add(q.dir, "blocked-moved", "открыт", "Заблокирован: moved\n")
	add(q.dir, "badstatus", "странный", "")
	q.old(q.dir, "20260102-1000-HIGH-do-planned", "# planned\n\nСтатус: открыт\nПричина: urgent\n\n## План\n- verify: go test ./...\n- skipped: make\n\n## Журнал\n- 2026-01-01 10:00 открыт — tester\n- 2026-01-02 10:00 план — tester: добавлен обязательный пункт verify: go test ./...\n- 2026-01-02 10:01 план — tester: пропущен skipped — later\n")
	q.old(q.dir, "20260102-1001-MED-bare", "no header\n")
	q.old(q.dir, "20260102-1002-MED-nojournal", "# title\nСтатус: открыт\n")
	q.old(q.dir, "20260102-1003-MED-after-journal", parityTicket("открыт", "", "02 10:00 note — tester: a")+"\n## Ещё\n- 2026-02-01 10:00 note — late: b\n")
	q.old(q.dir, "20260102-1004-MED-two-journals", parityTicket("открыт", "", "02 10:00 note — tester: a")+"\n## Журнал\n")
	q.old(q.dir, "20260102-1005-MED-two-journals-mtime", parityTicket("открыт", "")+"\n## Журнал\n- note\n")
	q.old(q.dir, "20260102-1006-MED-crlf", strings.ReplaceAll(parityTicket("открыт", ""), "\n", "\r\n"))
	if err := os.WriteFile(filepath.Join(q.dir, ".transferred.jsonl"), []byte(`{"slug":"moved","stem":"20260101-1000-MED-moved","key":"ABC-7","url":"https://tracker.example/ABC-7"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{"--all"}, nil, {"--due"}, {"--by", "other"}, {"--by", "tester"}, {"--slug", "w-"}, {"--status", "ждёт"}, {"--all", "--root", filepath.Join(q.home, "git")}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			q := q
			q.t = t
			passes := q.passes(args...)
			if passes[0].reads == 0 || passes[1].reads != 0 {
				t.Fatalf("the cache was not used: reads %d, then %d", passes[0].reads, passes[1].reads)
			}
			off := passes[2]
			for _, pass := range passes[:2] {
				if pass.errout != off.errout {
					t.Errorf("%s: stderr %q, without the cache %q", pass.name, pass.errout, off.errout)
				}
				if pass.out == off.out {
					continue
				}
				got, want := parityObjects(t, pass.out), parityObjects(t, off.out)
				for slug, fields := range want {
					for field, value := range fields {
						if string(got[slug][field]) != string(value) {
							t.Errorf("%s: %s %s=%s, without the cache %s", pass.name, slug, field, got[slug][field], value)
						}
					}
				}
				t.Errorf("%s: the output differs:\n%s", pass.name, cacheOutputDiff(pass.out, off.out))
			}
		})
	}

	var takes []string
	for _, row := range parityRows(t, q.passes()[1].out) {
		if row.CanTake && strings.HasPrefix(row.Slug, "w-") {
			takes = append(takes, row.Slug)
		}
	}
	want := []string{"w-link-done", "w-link-rejected", "w-link-renamed", "w-link-far", "w-link-archived", "w-text-done", "w-text-far", "w-date-past", "w-date-link", "w-gone-closed", "w-gone-unlinked", "w-journal-due"}
	slices.Sort(takes)
	slices.Sort(want)
	if !slices.Equal(takes, want) {
		t.Errorf("waits to take:\n%v\nwant\n%v", takes, want)
	}
}

func parityObjects(t *testing.T, out string) map[string]map[string]json.RawMessage {
	t.Helper()
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatal(err)
	}
	objects := make(map[string]map[string]json.RawMessage)
	for _, row := range rows {
		objects[string(row["slug"])] = row
	}
	return objects
}

func TestCanTakeOfAQuestionUnderCritOnlyIsTheSameFromTheCache(t *testing.T) {
	q := parityQueue(t)
	root := filepath.Join(q.home, "git")
	gate, err := json.Marshal(map[string]any{
		"at": time.Now().Add(-time.Minute).Format(time.RFC3339), "live": []string{"p1"},
		"open_by_root": map[string][]string{root: {"MED-DO"}}, "crit_only": map[string]string{root: "day off"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(q.home, ".local", "state", "queue", "gate.json"), gate, 0o600); err != nil {
		t.Fatal(err)
	}
	q.old(q.dir, "20260101-1000-MED-DO-plain", parityTicket("открыт", ""))
	q.old(q.dir, "20260101-1100-MED-DO-q-x", parityTicket("открыт", ""))
	for _, pass := range q.passes() {
		got := map[string]bool{}
		for _, row := range parityRows(t, pass.out) {
			got[row.Slug] = row.CanTake
		}
		if !got["q-x"] || got["plain"] || len(got) != 2 {
			t.Errorf("%s: can_take %v", pass.name, got)
		}
	}
	var out, errout bytes.Buffer
	if code := runMain([]string{"next", "--by", "taker"}, time.Now(), &out, &errout); code != 0 || !strings.HasPrefix(out.String(), "q-x ") {
		t.Errorf("tk next: code %d, out %q, err %q", code, out.String(), errout.String())
	}
}
