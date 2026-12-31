package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// withoutFreshness — stderr без строки свежести: файлы её не пишут.
func withoutFreshness(s string) string {
	var out []string
	for l := range strings.Lines(s) {
		if !strings.Contains(l, "данные актуальны") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "")
}

// sameAfter — база (фейк) загружает транскрипты, after меняет файлы, и команда через базу и через файлы даёт то же:
// stdout, код и stderr без строки свежести; запуск остаётся на базе. Возвращает stdout и счёт запросов по имени.
func sameAfter(t *testing.T, e env, adjust func(*fakeCorpus), after func(), args ...string) (string, map[string]int) {
	t.Helper()
	queries := fakeCorpusDBAdjust(t, e, adjust)
	if after != nil {
		after()
	}
	codeDB, outDB, errDB := runUW(t, e, args...)
	t.Setenv("TL_BACKEND", "files")
	codeFiles, outFiles, errFiles := runUW(t, e, args...)
	if codeDB != codeFiles || outDB != outFiles {
		t.Errorf("%q: files code %d, database code %d\n--- files:\n%s--- database:\n%s%s", args, codeFiles, codeDB, outFiles, outDB, errDB)
	}
	if got, want := withoutFreshness(errDB), withoutFreshness(errFiles); got != want {
		t.Errorf("%q: stderr\n--- files:\n%s--- database:\n%s", args, want, got)
	}
	if strings.Contains(errDB, "reading files instead") {
		t.Errorf("%q: the run left the database: %s", args, errDB)
	}
	return outDB, queries
}

// unreadable делает файл нечитаемым: размер виден, открыть нельзя.
func unreadable(t *testing.T, path string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root opens any file")
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
}

// noFileRead — команда через базу при нечитаемых файлах даёт то же, что через файлы.
func noFileRead(t *testing.T, e env, adjust func(*fakeCorpus), paths []string, args ...string) string {
	t.Helper()
	t.Setenv("TL_BACKEND", "files")
	codeFiles, outFiles, errFiles := runUW(t, e, args...)
	fakeCorpusDBAdjust(t, e, adjust)
	for _, p := range paths {
		unreadable(t, p)
	}
	codeDB, outDB, errDB := runUW(t, e, args...)
	if codeDB != codeFiles || outDB != outFiles || withoutFreshness(errDB) != errFiles {
		t.Errorf("%q: files code %d, database code %d\n--- files:\n%s%s--- database:\n%s%s", args, codeFiles, codeDB, outFiles, errFiles, outDB, errDB)
	}
	return outFiles
}

// appendLines дописывает строки в конец файла; modified — время его изменения.
func appendLines(t *testing.T, path string, modified time.Time, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, strings.Join(lines, "\n")+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

var dayNoon = time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)

func rewrite(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

const untilNoon = "2026-10-31 12:00"

func TestStoredBadLineSimple(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", agent("2026-10-31T09:00:00Z", "Собрать?"), human("2026-10-31T09:01:00Z", "собери релиз"),
		`{"type":"user","timest`, human("2026-10-31T09:02:00Z", "и проверь"))
	out := noFileRead(t, e, nil, []string{p}, p, "собери релиз")
	mustHave(t, "предупреждение", out, "skipped 1 malformed transcript lines (line 3:", "и проверь")
}

func TestSearchUnreadableGrowthWarnsWithoutFileFallback(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "growth-search", human("2026-10-31T09:00:00Z", "older phrase"))
	fakeCorpusDB(t, e)
	appendLines(t, p, time.Now(), human("2026-10-31T10:00:00Z", "new needle phrase"))
	opens := 0
	oldOpen := openTranscript
	openTranscript = func(path string) (*os.File, error) {
		if path == p {
			opens++
			return nil, &os.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
		}
		return oldOpen(path)
	}
	t.Cleanup(func() { openTranscript = oldOpen })
	code, out, stderr := runUW(t, e, "--search", "needle phrase")
	if code != exitUsage || strings.Contains(out, "new needle phrase") || !strings.Contains(stderr, p) || strings.Contains(stderr, "reading files instead") || opens != 1 {
		t.Fatalf("unreadable growth: code %d, opens %d, stdout %q, stderr %q", code, opens, out, stderr)
	}
}

func TestSearchUnknownUnreadableFileWarnsWithoutFileFallback(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	fakeCorpusDB(t, e)
	p := writeTranscript(t, e.home, "-home-x-proj", "unknown", human("2026-10-31T10:00:00Z", "needle phrase"))
	opens := 0
	oldOpen := openTranscript
	openTranscript = func(path string) (*os.File, error) {
		if path == p {
			opens++
			return nil, &os.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
		}
		return oldOpen(path)
	}
	t.Cleanup(func() { openTranscript = oldOpen })
	code, out, stderr := runUW(t, e, "--search", "needle phrase")
	if code != exitUsage || out != "" || !strings.Contains(stderr, p) || strings.Contains(stderr, "reading files instead") || opens != 1 {
		t.Fatalf("unknown unreadable file: code %d, opens %d, stdout %q, stderr %q", code, opens, out, stderr)
	}
}

func TestSearchWarningKeepsFullHitOutput(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	hitPath := writeTranscript(t, e.home, "-home-x-proj", "known", agent("2026-10-31T09:59:00Z", "What should we fix?"),
		human("2026-10-31T10:00:00Z", "needle phrase in context"))
	fakeCorpusDB(t, e)
	badPath := writeTranscript(t, e.home, "-home-x-proj", "unknown", human("2026-10-31T10:01:00Z", "needle phrase inaccessible"))
	oldOpen := openTranscript
	openTranscript = func(path string) (*os.File, error) {
		if path == badPath {
			return nil, &os.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
		}
		return oldOpen(path)
	}
	t.Cleanup(func() { openTranscript = oldOpen })
	code, out, stderr := runUW(t, e, "--search", "needle phrase")
	if code != exitUsage || !strings.Contains(out, hitPath) || !strings.Contains(out, "What should we fix?") || !strings.Contains(out, "needle phrase in context") || !strings.Contains(stderr, badPath) {
		t.Fatalf("warning must preserve full hit output: code %d, stdout %q, stderr %q", code, out, stderr)
	}
}

// The database knows the line of a transcript the disk no longer gives: the lines of other transcripts still print.
func TestSearchUnreadableHitKeepsOtherHits(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	badPath := writeTranscript(t, e.home, "-home-x-proj", "aaa", human("2026-10-31T10:00:00Z", "needle phrase first"))
	writeTranscript(t, e.home, "-home-x-proj", "zzz", human("2026-10-31T10:01:00Z", "needle phrase second"))
	fakeCorpusDB(t, e)
	appendLines(t, badPath, time.Now(), human("2026-10-31T10:02:00Z", "later line"))
	oldOpen := openTranscript
	openTranscript = func(path string) (*os.File, error) {
		if path == badPath {
			return nil, &os.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
		}
		return oldOpen(path)
	}
	t.Cleanup(func() { openTranscript = oldOpen })
	code, out, stderr := runUW(t, e, "--search", "needle phrase")
	if code != exitUsage || !strings.Contains(out, "needle phrase second") || !strings.Contains(stderr, badPath) {
		t.Fatalf("unreadable hit: code %d, stdout %q, stderr %q", code, out, stderr)
	}
}

// The transcript leaves the disk between the look at it and the reading: its line comes from the database.
func TestSearchMissingBetweenStatAndOpenComesFromDatabase(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "vanishing", human("2026-10-31T10:00:00Z", "needle phrase"))
	fakeCorpusDBAdjust(t, e, func(c *fakeCorpus) { c.bad[p] = 1 })
	appendLines(t, p, time.Now(), human("2026-10-31T10:01:00Z", "later line"))
	opens := removeOnFirstOpen(t, p)
	code, out, stderr := runUW(t, e, "--search", "needle phrase")
	if code != 0 || !strings.Contains(out, "needle phrase") || strings.Contains(stderr, p) || strings.Contains(stderr, "warning:") || strings.Contains(stderr, "reading files instead") || *opens != 1 {
		t.Fatalf("missing file: code %d, opens %d, stdout %q, stderr %q", code, *opens, out, stderr)
	}
}

func TestStoredBadLineSearch(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "слово раз"), human("2026-10-31T09:02:00Z", "иное"), `{"broken слово`)
	noFileRead(t, e, nil, []string{p}, "--search", "слово")
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, errOut := runUW(t, e, "--search", "broken") // без находок о битой строке сказано
	mustHave(t, "предупреждение", errOut, "skipped 1 malformed transcript lines")
	sameAfter(t, e, nil, nil, "--search", "broken")
}

func TestStoredBadLineBrief(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", agent("2026-10-31T09:58:00Z", "Что с кэшем?"), human("2026-10-31T09:59:00Z", "оставь кэш сборки"),
		`{"type":"user","origin":{"kind":"human"},"timestamp":"2026-10-31T10:00:00Z","message":`)
	b := writeBrief(t, t.TempDir(), "Кэш (пользователь 31.10: «оставь кэш сборки»).\n")
	out := noFileRead(t, e, nil, []string{p}, "--brief", b, "--until", untilNoon)
	mustHave(t, "контекст", out, "Что с кэшем?", "оставь кэш сборки")
}

// Записи не по времени: --brief читает строки raw целиком через тот же отбор, что у файла.
func TestStoredUnorderedBrief(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", agent("2026-10-31T09:58:00Z", "Удалить ветку?"), human("2026-10-31T10:00:00Z", "да, удали ветку"),
		agent("2026-10-31T09:50:00Z", "Поздняя запись. "+strings.Repeat("длинный текст ", 300)), agent("2026-10-31T10:06:00Z", "Собираю."))
	b := writeBrief(t, t.TempDir(), "Ветка (пользователь 31.10: «да, удали ветку»).\n")
	out := noFileRead(t, e, func(c *fakeCorpus) { c.bad[p] = 1 }, []string{p}, "--brief", b, "--until", untilNoon)
	mustHave(t, "контекст", out, "Удалить ветку?")
}

// tlfeed --cut-images заменил в базе картинку инструмента короткой и добил строку пробелами: ответы те же.
func TestStoredCutImages(t *testing.T) {
	e := testEnv(t)
	image := func(data string) string {
		return `{"type":"user","timestamp":"2026-10-31T09:59:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[` +
			`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}}]}]}}`
	}
	was, cut := image("iVBORw0KGgo"+strings.Repeat("A", 9000)), image("iVBORw0KGgo=")
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:00:00Z", "начни"), agent("2026-10-31T09:58:00Z", "Удалить старую копию?"), was,
		human("2026-10-31T10:00:00Z", "оставь кэш сборки"))
	b := writeBrief(t, t.TempDir(), "Кэш (пользователь 31.10: «оставь кэш сборки»).\n")
	inBase := func(c *fakeCorpus) {
		c.raw[[2]uint64{c.ids[p], 3}] = cut + strings.Repeat(" ", len(was)-len(cut))
	}
	for _, args := range [][]string{{"--search", "кэш"}, {p, "кэш"}, {"--brief", b, "--until", untilNoon}} {
		out := noFileRead(t, e, inBase, []string{p}, args...)
		mustHave(t, "реплика", out, "оставь кэш сборки")
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// events отстают от raw: недостающее даёт raw.
func TestStoredEventsBehindRaw(t *testing.T) {
	for _, evLines := range []int{0, 1, 3} {
		e := testEnv(t)
		p := writeTranscript(t, e.home, "-p", "a", agent("2026-10-31T09:00:00Z", "Какой кэш?"), human("2026-10-31T09:01:00Z", "оставь кэш сборки"),
			ask("2026-10-31T09:02:00Z", "q1"), answer("2026-10-31T09:03:00Z", "q1", "Что с веткой?", "убрать ветку совсем"))
		b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «оставь кэш сборки»), Y (пользователь 31.10: «убрать ветку совсем»).\n")
		behind := func(c *fakeCorpus) { c.evLines[p] = evLines }
		for _, args := range [][]string{{"--search", "ветку"}, {"--search", "кэш", "--since", "2026-10-31"}, {p, "кэш"}, {"--brief", b, "--until", untilNoon}} {
			noFileRead(t, e, behind, []string{p}, args...)
			if err := os.Chmod(p, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Реплика-кандидат дня позже --until: строк событий у кандидата нет, а файл не читается.
func TestStoredCandidateWithoutRows(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", agent("2026-10-31T09:00:00Z", "Начало"), human("2026-10-31T11:59:00Z", "оставь кэш сборки"))
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «оставь кэш сборки»).\n")
	noFileRead(t, e, nil, []string{p}, "--brief", b, "--until", "2026-10-31 10:00")
}

func questionTranscript(t *testing.T, e env) string {
	return writeTranscript(t, e.home, "-p", "u", human("2026-10-31T09:00:00Z", "начни"), agent("2026-10-31T09:57:00Z", "Удалить старую копию?"),
		agent("2026-10-31T09:58:00Z", "Жду ответа"), agent("2026-10-31T09:59:00Z", "Ещё жду"), human("2026-10-31T10:00:00Z", "готово совсем"), human("2026-10-31T10:01:00Z", "дальше"))
}

func TestStoredQuestion(t *testing.T) {
	e := testEnv(t)
	p := questionTranscript(t, e)
	b := writeBrief(t, t.TempDir(), "Пользователь 31.10 на вопрос «Удалить старую копию?» ответил «готово совсем».\n")
	out := noFileRead(t, e, nil, []string{p}, "--brief", b, "--until", untilNoon)
	mustHave(t, "вопрос", out, "Удалить старую копию?", "готово совсем")
}

func TestStoredQuoteContext(t *testing.T) {
	e := testEnv(t)
	p := questionTranscript(t, e)
	at := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	activeWordDB = nil
	want, wantAll, err := readBriefQuoteContext(p, at, at.Add(time.Hour), briefLater+1)
	if err != nil {
		t.Fatal(err)
	}
	fakeCorpusDB(t, e)
	var stderr bytes.Buffer
	initWordDB(e, &stderr)
	defer func() { activeWordDB = nil }()
	unreadable(t, p)
	got, gotAll, err := readBriefQuoteContext(p, at, at.Add(time.Hour), briefLater+1)
	if err != nil || gotAll != wantAll || !reflect.DeepEqual(got, want) || len(want) < 3 {
		t.Errorf("files %v %v, database %v %v, %v", want, wantAll, got, gotAll, err)
	}
}

func formatBriefContextLines(lines []line) string {
	var out strings.Builder
	for _, l := range lines {
		before := l.agentBefore
		l.agentBefore = nil
		fmt.Fprintf(&out, "%+v", l)
		if before != nil {
			fmt.Fprintf(&out, " agentBefore=%+v", *before)
		}
	}
	return out.String()
}

func TestStoredQuestionUnordered(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-p", "other", human("2026-10-31T09:00:00Z", "иное"))
	writeTranscript(t, e.home, "-p", "u", agent("2026-10-31T09:58:00Z", "Удалить старую копию?"), agent("2026-10-31T09:50:00Z", "поздняя"), human("2026-10-31T10:00:00Z", "готово совсем"))
	b := writeBrief(t, t.TempDir(), "Пользователь 31.10 на вопрос «Удалить старую копию?» ответил «готово совсем».\n")
	sameAfter(t, e, nil, nil, "--brief", b, "--until", "2026-10-31 11:00")
}

func TestStoredQuestionInTail(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "u", human("2026-10-31T09:00:00Z", "начни"))
	b := writeBrief(t, t.TempDir(), "Пользователь 31.10 на вопрос «Удалить старую копию?» ответил «готово совсем».\n")
	sameAfter(t, e, nil, func() {
		appendLines(t, p, dayNoon, agent("2026-10-31T09:57:00Z", "Удалить старую копию?"), agent("2026-10-31T09:58:00Z", "Жду ответа"), human("2026-10-31T10:00:00Z", "готово совсем"))
	}, "--brief", b, "--until", "2026-10-31 11:00")
}

func TestStoredSearchDedup(t *testing.T) {
	e := testEnv(t)
	for _, n := range []string{"a", "b"} {
		writeTranscript(t, e.home, "-p", n, agent("2026-10-31T09:00:00Z", "q"), human("2026-10-31T09:01:00Z", "needle phrase"))
	}
	sameAfter(t, e, nil, nil, "--search", "needle phrase")
}

// Одна запись в двух транскриптах: в хвосте одного и в events другого — находка одна.
func TestStoredSearchDedupWithTail(t *testing.T) {
	for _, grown := range []string{"a", "b"} {
		e := testEnv(t)
		paths := map[string]string{}
		for _, n := range []string{"a", "b"} {
			paths[n] = writeTranscript(t, e.home, "-p", n, human("2026-10-31T08:00:00Z", "начало "+n))
			if n != grown {
				appendLines(t, paths[n], dayNoon, human("2026-10-31T09:01:00Z", "needle phrase"))
			}
		}
		sameAfter(t, e, nil, func() { appendLines(t, paths[grown], dayNoon, human("2026-10-31T09:01:00Z", "needle phrase")) }, "--search", "needle phrase")
	}
}

func TestStoredSearchSinceIsEventDate(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-30T23:59:59.999Z", "needle old"), human("2026-10-31T00:00:00.000Z", "needle new"))
	sameAfter(t, e, nil, func() {
		appendLines(t, p, dayNoon, human("2026-10-30T09:01:00Z", "needle late old"), human("2026-10-31T10:01:00Z", "needle late new"))
	}, "--search", "needle", "--since", "2026-10-31")
}

// Файл дописан во время вызова: его время изменения позже начала.
func TestStoredTailModifiedLater(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "old"))
	sameAfter(t, e, nil, func() { appendLines(t, p, time.Now().Add(time.Minute), human("2026-10-31T10:01:00Z", "needle new")) }, "--search", "needle")
}

// Вызов окна вопроса до границы базы, ответ за ней.
func TestStoredAskAcrossBoundary(t *testing.T) {
	e := testEnv(t)
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle reply words»).\n")
	for _, args := range [][]string{{"--search", "needle reply"}, {"p", "needle reply"}, {"--brief", b, "--until", "2026-10-31 11:00"}} {
		p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "old"), ask("2026-10-31T09:02:00Z", "q1"))
		if args[0] == "p" {
			args[0] = p
		}
		out, _ := sameAfter(t, e, nil, func() { appendLines(t, p, dayNoon, answer("2026-10-31T09:03:00Z", "q1", "Q?", "needle reply words")) }, args...)
		mustHave(t, "ответ", out, "needle reply words")
	}
}

func TestStoredBadInTail(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "old"), `{"broken needle`, human("2026-10-31T09:02:00Z", "old"))
	sameAfter(t, e, nil, func() {
		appendLines(t, p, dayNoon, human("2026-10-31T10:01:00Z", "x"), `{"broken2 needle`)
	}, "--search", "needle")
	e = testEnv(t)
	p = writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "old"))
	sameAfter(t, e, nil, func() { appendLines(t, p, dayNoon, human("2026-10-31T10:01:00Z", "x"), `{"broken needle`) }, p, "old")
}

func TestStoredTiesInFileOrder(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "needle one"))
	p := writeTranscript(t, e.home, "-p", "b", human("2026-10-31T08:01:00Z", "z"))
	writeTranscript(t, e.home, "-p", "c", human("2026-10-31T09:01:00Z", "needle three"))
	sameAfter(t, e, nil, func() { appendLines(t, p, dayNoon, human("2026-10-31T09:01:00Z", "needle two")) }, "--search", "needle")
}

// Усечённый файл читается с диска, остальные — из базы.
func TestStoredTruncated(t *testing.T) {
	e := testEnv(t)
	a := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "needle one words"))
	p := writeTranscript(t, e.home, "-p", "b", human("2026-10-31T08:01:00Z", "z"), human("2026-10-31T08:02:00Z", "needle two words"))
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»).\n")
	for _, args := range [][]string{{"--search", "needle"}, {p, "needle"}, {"--brief", b, "--until", "2026-10-31 11:00"}} {
		out, _ := sameAfter(t, e, nil, func() { rewrite(t, p, human("2026-10-31T08:01:00Z", "z")) }, args...)
		mustLack(t, "удалённая реплика", out, "needle two words\n")
		rewrite(t, p, human("2026-10-31T08:01:00Z", "z"), human("2026-10-31T08:02:00Z", "needle two words"))
	}
	fakeCorpusDB(t, e)
	rewrite(t, p, human("2026-10-31T08:01:00Z", "z"))
	unreadable(t, a)
	if code, out, errOut := runUW(t, e, "--search", "needle one"); code != 0 || !strings.Contains(out, "needle one words") || strings.Contains(errOut, "reading files instead") {
		t.Errorf("code %d\n%s%s", code, out, errOut)
	}
}

// Файл переписан и длиннее прежнего: строки базы — уже не его строки.
func TestStoredRewrittenLonger(t *testing.T) {
	long := human("2026-10-31T08:01:00Z", strings.Repeat("other text ", 80))
	for _, form := range []string{"simple", "search", "brief"} {
		e := testEnv(t)
		p := writeTranscript(t, e.home, "-p", "b", human("2026-10-31T08:01:00Z", "z"), human("2026-10-31T08:02:00Z", "needle two words"))
		b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»).\n")
		args := map[string][]string{"simple": {p, "needle"}, "search": {"--search", "needle"}, "brief": {"--brief", b, "--until", "2026-10-31 11:00"}}[form]
		sameAfter(t, e, nil, func() { rewrite(t, p, long, human("2026-10-31T08:03:00Z", "final")) }, args...)
	}
}

// Пропуск в raw: этот транскрипт — с диска, запуск остаётся на базе.
func TestStoredRawGap(t *testing.T) {
	for _, gap := range []uint64{1, 2, 4} {
		e := testEnv(t)
		p := writeTranscript(t, e.home, "-p", "a", agent("2026-10-31T09:00:00Z", "Что?"), human("2026-10-31T09:01:00Z", "first needle words"),
			ask("2026-10-31T09:02:00Z", "q1"), answer("2026-10-31T09:03:00Z", "q1", "Q?", "needle reply\nsecond words"))
		b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «first needle words»), Y (пользователь 31.10: «needle reply»).\n")
		for _, evLines := range []int{2, 4} {
			for _, args := range [][]string{{"--search", "needle"}, {p, "needle reply"}, {p, "first needle"}, {"--brief", b, "--until", untilNoon}} {
				sameAfter(t, e, func(c *fakeCorpus) { delete(c.raw, [2]uint64{c.ids[p], gap}); c.evLines[p] = evLines }, nil, args...)
			}
		}
	}
}

// Транскрипта ещё нет в базе.
func TestStoredNewTranscript(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "needle one words"))
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»).\n")
	for _, args := range [][]string{{"--search", "needle"}, {"--brief", b, "--until", untilNoon}} {
		p := ""
		sameAfter(t, e, nil, func() { p = writeTranscript(t, e.home, "-p", "b", human("2026-10-31T09:02:00Z", "needle two words")) }, args...)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStoredLineWithoutEnd(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "old"))
	whole := human("2026-10-31T09:02:00Z", "needle new")
	for _, tail := range []string{whole, whole[:len(whole)-9]} {
		for _, args := range [][]string{{p, "needle new"}, {"--search", "needle new"}, {p, "old"}} {
			sameAfter(t, e, nil, func() {
				if err := os.WriteFile(p, []byte(human("2026-10-31T09:01:00Z", "old")+"\n"+tail), 0o600); err != nil {
					t.Fatal(err)
				}
			}, args...)
			rewrite(t, p, human("2026-10-31T09:01:00Z", "old"))
		}
	}
}

func TestStoredEmptyThenGrown(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "old"))
	for _, args := range [][]string{{p, "needle new"}, {"--search", "needle new"}} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		sameAfter(t, e, nil, func() { appendLines(t, p, dayNoon, human("2026-10-31T09:02:00Z", "needle new")) }, args...)
	}
}

// Хвост без куска и хвост после --until не тянут raw транскрипта.
func TestStoredTailAloneNeedsNoRaw(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", ask("2026-10-31T08:59:00Z", "q1"), human("2026-10-31T09:01:00Z", "needle old"))
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «absent quote words»).\n")
	for _, args := range [][]string{{"--search", "needle"}, {p, "needle"}, {"--brief", b, "--until", "2026-10-31 11:00"}} {
		_, queries := sameAfter(t, e, nil, func() {
			appendLines(t, p, dayNoon, agent("2026-10-31T11:29:00Z", "ответ"), human("2026-10-31T11:30:00Z", "needle new"))
		}, args...)
		for _, name := range []string{"user-word:raw", "user-word:raw_offsets"} {
			if queries[name] > 0 {
				t.Errorf("%q: %s asked %d times", args, name, queries[name])
			}
		}
		rewrite(t, p, ask("2026-10-31T08:59:00Z", "q1"), human("2026-10-31T09:01:00Z", "needle old"))
	}
}

func TestStoredFallbackReadsFilesOnce(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "needle one"))
	healthyLoader(t, e.home, time.Now())
	fakeDB(t, func(string, map[string]string) string { return "garbage\n" })
	code, out, errOut := runUW(t, e, "--search", "needle one")
	if code != 0 || strings.Count(out, "needle one") != 1 || strings.Count(errOut, "reading files instead") != 1 {
		t.Errorf("code %d\n%s%s", code, out, errOut)
	}
}

// Сервер отвечает ошибкой на чтение raw: об этом сказано один раз, ответ — по файлам.
func TestStoredServerErrorMidway(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "needle one"), `{"broken`)
	fakeCorpusDB(t, e)
	failing := failingRaw(t)
	defer failing.Close()
	for _, args := range [][]string{{p, "needle one"}, {"--search", "needle one"}} {
		code, out, errOut := runUW(t, e, args...)
		if code != 0 || !strings.Contains(out, "needle one") || strings.Count(errOut, "reading files instead") != 1 {
			t.Errorf("%q: code %d\n%s%s", args, code, out, errOut)
		}
	}
}

// changedRaw — база, у которой ответы потоков raw меняет change; счёт запросов, начиная с первого такого.
func changedRaw(t *testing.T, change func(http.ResponseWriter, []byte)) *atomic.Int32 {
	t.Helper()
	proxy := behindProxy(t)
	count := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name := r.URL.Query().Get("log_comment"); name != "user-word:raw" && name != "user-word:raw_offsets" {
			if count.Load() > 0 {
				count.Add(1)
			}
			proxy.ServeHTTP(w, r)
			return
		}
		count.Add(1)
		answer := httptest.NewRecorder()
		proxy.ServeHTTP(answer, r)
		change(w, answer.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	t.Setenv("TL_CLICKHOUSE_URL", server.URL)
	return count
}

// brokenRaw — как ломается ответ потока raw.
var brokenRaw = map[string]func(http.ResponseWriter, []byte){
	"cut": func(w http.ResponseWriter, b []byte) { _, _ = w.Write(b[:len(b)*2/3]) },
	"exception": func(w http.ResponseWriter, b []byte) {
		_, _ = w.Write(append(bytes.Clone(b[:len(b)*2/3]), "Code: 241. DB::Exception: Memory limit"...))
	},
	"exception after a row": func(w http.ResponseWriter, _ []byte) { _, _ = io.WriteString(w, "\r\n__exception__\r\n") },
	"exception at the end": func(w http.ResponseWriter, b []byte) {
		_, _ = w.Write(append(bytes.Clone(b), "\r\n__exception__\r\n"...))
	},
	"empty": func(http.ResponseWriter, []byte) {},
	"error": func(w http.ResponseWriter, _ []byte) {
		http.Error(w, "Code: 241. Memory", http.StatusInternalServerError)
	},
	"aborted": func(http.ResponseWriter, []byte) { panic(http.ErrAbortHandler) },
}

// Ответ базы оборван или в нём исключение: ответ — по файлам, отметка одна.
func TestStoredBrokenAnswer(t *testing.T) {
	for name, change := range brokenRaw {
		for _, form := range []string{"search", "simple", "brief"} {
			t.Run(name+" "+form, func(t *testing.T) {
				e := testEnv(t)
				p := writeTranscript(t, e.home, "-p", "a", agent("2026-10-31T09:00:00Z", "Q?"), human("2026-10-31T09:01:00Z", "needle two words"),
					`{"broken`, human("2026-10-31T09:03:00Z", "fresh"))
				b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»).\n")
				args := map[string][]string{"search": {"--search", "needle two"}, "simple": {p, "needle two"}, "brief": {"--brief", b, "--until", untilNoon}}[form]
				t.Setenv("TL_BACKEND", "files")
				codeFiles, outFiles, _ := runUW(t, e, args...)
				fakeCorpusDB(t, e)
				changedRaw(t, change)
				codeDB, outDB, errDB := runUW(t, e, args...)
				if codeDB != codeFiles || outDB != outFiles {
					t.Errorf("files code %d, database code %d\n--- files:\n%s--- database:\n%s", codeFiles, codeDB, outFiles, outDB)
				}
				if strings.Count(errDB, "reading files instead") != 1 {
					t.Errorf("stderr: %s", errDB)
				}
			})
		}
	}
}

// Отказавшую базу запуск больше не спрашивает; отметка одна.
func TestStoredOutageEndsDatabase(t *testing.T) {
	e := testEnv(t)
	var paths []string
	for i := range 30 {
		paths = append(paths, writeTranscript(t, e.home, "-p", fmt.Sprint("a", i), human("2026-10-31T09:01:00Z", fmt.Sprint("needle two words ", i)), `{"broken needle`))
	}
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»).\n")
	tail := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «fresh words of the tail»).\n") // транскрипты читаются параллельно
	grown := func(args []string) {
		for i, p := range paths {
			rewrite(t, p, human("2026-10-31T09:01:00Z", fmt.Sprint("needle two words ", i)), `{"broken needle`)
		}
		fakeCorpusDB(t, e)
		if args[1] == tail {
			for _, p := range paths {
				appendLines(t, p, dayNoon, human("2026-10-31T09:05:00Z", "fresh words of the tail"), `{"broken`)
			}
		}
	}
	for _, name := range []string{"error", "aborted", "cut"} {
		for _, args := range [][]string{{"--search", "needle two"}, {"--brief", b, "--until", untilNoon}, {"--brief", tail, "--until", untilNoon}} {
			grown(args)
			asked := changedRaw(t, brokenRaw[name])
			_, _, errOut := runUW(t, e, args...)
			if n, marks := asked.Load(), strings.Count(errOut, "reading files instead"); n != 1 || marks != 1 {
				t.Errorf("%s %q: %d queries from the failed one on, %d marks", name, args[:2], n, marks)
			}
		}
	}
}

// База отказала после отданного транскрипта: чтения уже идут вместе, отметка одна.
func TestStoredOutageMarkedOnce(t *testing.T) {
	var stderr bytes.Buffer
	d := &wordDB{stderr: &stderr}
	activeWordDB = d
	defer func() { activeWordDB = nil }()
	for _, step := range []struct {
		err    error
		proved bool
	}{{errReadFile, false}, {fmt.Errorf("%w", transcriptdb.ErrRawGap), true}} {
		if err := d.read(func() error { return step.err }); !errors.Is(err, errReadFile) || d.proved != step.proved || workingWordDB() != d {
			t.Fatalf("after %v: %v, proved %v, failed %v", step.err, err, d.proved, d.failed.Load())
		}
	}
	var started, wg sync.WaitGroup
	started.Add(3)
	for range 3 {
		wg.Go(func() {
			err := d.read(func() error {
				started.Done()
				started.Wait()
				return transcriptdb.ErrUnavailable
			})
			if !errors.Is(err, errReadFile) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if marks := strings.Count(stderr.String(), "reading files instead"); marks != 1 || workingWordDB() != nil {
		t.Errorf("%d marks: %s", marks, stderr.String())
	}
}

// Ошибка файла базу не снимает; ошибка базы снимает, даже если с ней вместе ошибка файла.
func TestStoredFailureOfFile(t *testing.T) {
	defer func() { activeWordDB = nil }()
	file := fmt.Errorf("transcript: %w", &fs.PathError{Op: "open", Path: "p", Err: fs.ErrPermission})
	for _, tc := range []struct {
		err    error
		failed bool
	}{{file, false}, {errors.Join(file, transcriptdb.ErrUnavailable), true}, {errors.New("a row of the answer"), true}} {
		activeWordDB = &wordDB{stderr: io.Discard}
		if setWordFreshnessFailure(tc.err); (workingWordDB() == nil) != tc.failed {
			t.Errorf("%v: failed %v", tc.err, !tc.failed)
		}
	}
}

// Порча одного транскрипта базу не отключает: остальные файлы не читаются.
func TestStoredGapKeepsDatabase(t *testing.T) {
	for _, gap := range []uint64{1, 2, 3} {
		e := testEnv(t)
		var paths []string
		for i := range 4 {
			paths = append(paths, writeTranscript(t, e.home, "-p", fmt.Sprint("a", i), agent("2026-10-31T09:00:00Z", "Q?"),
				human("2026-10-31T09:01:00Z", fmt.Sprint("needle two words ", i)), `{"broken needle`))
		}
		b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words 3»).\n")
		for _, args := range [][]string{{"--search", "needle two"}, {"--brief", b, "--until", untilNoon}} {
			noFileRead(t, e, func(c *fakeCorpus) { delete(c.raw, [2]uint64{c.ids[paths[0]], gap}) }, paths[1:], args...)
			for _, p := range paths {
				if err := os.Chmod(p, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// Повтор последней строки в raw — порча одного транскрипта: отметки нет, выдача как у файлов.
func TestStoredRepeatedLastLine(t *testing.T) {
	for _, form := range []string{"search", "simple", "brief"} {
		e := testEnv(t)
		lines := []string{agent("2026-10-31T09:00:00Z", "Q?"), human("2026-10-31T09:01:00Z", "needle two words")}
		p := writeTranscript(t, e.home, "-p", "a", lines...)
		b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»).\n")
		args := map[string][]string{"search": {"--search", "needle two"}, "simple": {p, "needle two"}, "brief": {"--brief", b, "--until", untilNoon}}[form]
		t.Setenv("TL_BACKEND", "files")
		codeFiles, outFiles, _ := runUW(t, e, args...)
		fakeCorpusDBAdjust(t, e, func(c *fakeCorpus) { c.evLines[p] = 0 })
		asked := changedRaw(t, func(w http.ResponseWriter, b []byte) {
			row := 4 + 2 + len(lines[1])
			if len(b) == 24 { // места строк
				row = 12
			}
			_, _ = w.Write(append(bytes.Clone(b), b[len(b)-row:]...))
		})
		codeDB, outDB, errDB := runUW(t, e, args...)
		if asked.Load() == 0 || codeDB != codeFiles || outDB != outFiles || strings.Contains(errDB, "instead") {
			t.Errorf("%s: %d queries, files code %d, database code %d\n--- files:\n%s--- database:\n%s%s", form, asked.Load(), codeFiles, codeDB, outFiles, outDB, errDB)
		}
	}
}

// changedAt — команда через базу; на запросе k файл меняет change. Число запросов до её конца.
func changedAt(t *testing.T, e env, c fakeCorpus, k int, change func(), args ...string) (string, int) {
	t.Helper()
	fakeCorpusDBAdjust(t, e, func(loaded *fakeCorpus) { *loaded = c })
	proxy := behindProxy(t)
	var mu sync.Mutex
	n := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if n++; n == k {
			change()
		}
		proxy.ServeHTTP(w, r)
	}))
	defer server.Close()
	t.Setenv("TL_CLICKHOUSE_URL", server.URL)
	_, _, errOut := runUW(t, e, args...)
	return errOut, n
}

// Файл удалён, усечён, переписан или закрыт от чтения посреди запуска: это не отказ базы, и запуск кончается.
func TestStoredFileChangeIsNotOutage(t *testing.T) {
	for _, form := range []string{"search", "simple", "brief"} {
		for _, kind := range []string{"delete", "deny", "cut", "rewrite"} {
			for k := 1; k <= 10; k++ {
				e := testEnv(t)
				p := writeTranscript(t, e.home, "-p", "a", agent("2026-10-31T09:00:00Z", "Q?"), human("2026-10-31T09:01:00Z", "needle two words"), `{"broken`)
				b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»).\n")
				args := map[string][]string{"search": {"--search", "needle two"}, "simple": {p, "needle"}, "brief": {"--brief", b, "--until", untilNoon}}[form]
				c := loadFakeCorpus(t, e.home)
				if k%2 == 0 {
					c.bad[p] = 0
				}
				appendLines(t, p, dayNoon, human("2026-10-31T09:02:00Z", "needle tail"))
				change := map[string]func(){
					"delete":  func() { _ = os.Remove(p) },
					"deny":    func() { _ = os.Chmod(p, 0) },
					"cut":     func() { rewrite(t, p, human("2026-10-31T09:01:00Z", "z")) },
					"rewrite": func() { rewrite(t, p, human("2026-10-31T09:01:00Z", strings.Repeat("y ", 900))) },
				}[kind]
				errOut, n := changedAt(t, e, c, k, change, args...)
				if strings.Contains(errOut, "instead") {
					t.Errorf("%s %s at query %d: %s", form, kind, k, errOut)
				}
				if n < k {
					break
				}
			}
		}
	}
}

// Последняя строка без перевода строки загружена позже: у кандидата она читается с диска.
func TestStoredUnterminated(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "needle two words"))
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»), Z (пользователь 31.10: «fresh new words»).\n")
	whole := human("2026-10-31T09:01:00Z", "needle two words") + "\n" + human("2026-10-31T09:03:00Z", "fresh new words")
	if err := os.WriteFile(p, []byte(whole), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--search", "fresh new"}, {p, "fresh new"}, {"--brief", b, "--until", untilNoon}} {
		out, _ := sameAfter(t, e, nil, nil, args...)
		mustHave(t, "последняя строка", out, "fresh new words")
	}
}

// Время с микросекундами: повтор в хвосте другого транскрипта — та же запись.
func TestStoredMicrosecondsDedup(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00.123456Z", "needle words"))
	p := writeTranscript(t, e.home, "-p", "b", human("2026-10-31T08:01:00Z", "z"))
	sameAfter(t, e, nil, func() { appendLines(t, p, dayNoon, human("2026-10-31T09:01:00.123456Z", "needle words")) }, "--search", "needle")
}

// Растущий файл переписан на месте, пока читались строки raw: транскрипт — целиком с диска.
func TestStoredRewrittenWhileRead(t *testing.T) {
	e := testEnv(t)
	base := []string{human("2026-10-31T09:01:00Z", "needle two words"), `{"broken needle`}
	p := writeTranscript(t, e.home, "-p", "a", base...)
	var long []string
	for i := range 20 {
		long = append(long, human(fmt.Sprintf("2026-10-31T08:%02d:00Z", i), fmt.Sprintf("needle other %d %s", i, strings.Repeat("w ", 60))))
	}
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»), Y (пользователь 31.10: «needle other 7»).\n")
	for _, args := range [][]string{{"--search", "needle other 7"}, {p, "needle other 7"}, {"--brief", b, "--until", untilNoon}} {
		rewrite(t, p, base...)
		fakeCorpusDB(t, e)
		appendLines(t, p, dayNoon, human("2026-10-31T09:05:00Z", "needle fresh words"))
		changedRaw(t, func(w http.ResponseWriter, b []byte) {
			rewrite(t, p, long...)
			_, _ = w.Write(b)
		})
		codeDB, outDB, errDB := runUW(t, e, args...)
		t.Setenv("TL_BACKEND", "files")
		codeFiles, outFiles, _ := runUW(t, e, args...)
		if codeDB != codeFiles || outDB != outFiles || strings.Contains(errDB, "malformed") {
			t.Errorf("%q: files code %d, database code %d\n--- files:\n%s--- database:\n%s%s", args, codeFiles, codeDB, outFiles, outDB, errDB)
		}
	}
}

// Хвост читается, а файл под ним переписан — с диска целиком; удалён — прочитано то, что было.
func TestStoredTailChangedWhileRead(t *testing.T) {
	t.Parallel()
	for _, gone := range []bool{false, true} {
		e := testEnv(t)
		p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "needle one"))
		loaded, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		appendLines(t, p, dayNoon, human("2026-10-31T09:02:00Z", "needle two"))
		f := transcriptdb.File{Path: p, Ingested: uint64(len(loaded)), Lines: 1, Tail: transcriptdb.TailSum(loaded[max(len(loaded)-transcriptdb.TailBytes, 0):])}
		lines, err := tailLines(f, func([]byte) bool {
			if gone {
				_ = os.Remove(p)
			} else {
				rewrite(t, p, human("2026-10-31T09:01:00Z", "needle 0ne"), human("2026-10-31T09:02:00Z", "needle two"))
			}
			return true
		})
		if gone && (err != nil || len(lines) != 1 || lines[0].no != 2) || !gone && !errors.Is(err, errReadFile) {
			t.Errorf("gone %v: %v %v", gone, lines, err)
		}
	}
}

// Файл удалён между поиском и показом: реплика показана из базы.
func TestStoredDeletedBeforeShow(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "needle two words"), `{"broken needle`)
	fakeCorpusDB(t, e)
	first := true
	changedRaw(t, func(w http.ResponseWriter, b []byte) {
		if first {
			first = false
			if err := os.Remove(p); err != nil {
				t.Error(err)
			}
		}
		_, _ = w.Write(b)
	})
	code, out, errOut := runUW(t, e, "--search", "needle two")
	if code != 0 || !strings.Contains(out, "\nneedle two words\n") {
		t.Errorf("code %d\n%s%s", code, out, errOut)
	}
}

// Предупреждение о битой строке за окном цитаты.
func TestStoredBriefWarningOutsideWindow(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-p", "x", human("2026-10-31T09:00:00Z", "quote value"), `{"type":"user","timestamp":"2026-11-10T10:00:00Z",`)
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «quote value»).\n")
	sameAfter(t, e, nil, nil, "--brief", b, "--until", untilNoon)
}

// Растущий транскрипт длиннее окна: цитаты до границы загруженного и в хвосте.
func TestStoredBriefGrowing(t *testing.T) {
	e := testEnv(t)
	var ls []string
	for i := range 10 {
		ls = append(ls, agent(fmt.Sprintf("2026-10-29T09:%02d:00Z", i), fmt.Sprintf("old agent %d", i)),
			human(fmt.Sprintf("2026-10-29T09:%02d:30Z", i), fmt.Sprintf("old user %d", i)))
	}
	ls = append(ls, agent("2026-10-31T09:00:00Z", "Agent asks X?"), human("2026-10-31T09:01:00Z", "needle two words"),
		agent("2026-10-31T09:02:00Z", "Agent asks Y?"), ask("2026-10-31T09:02:30Z", "q1"),
		answer("2026-10-31T09:03:00Z", "q1", "Q?", "reply three words"))
	p := writeTranscript(t, e.home, "-p", "b", ls...)
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»), Y (пользователь 31.10: «reply three words»), "+
		"Z (пользователь 31.10: «fresh new words»).\n")
	out, _ := sameAfter(t, e, nil, func() {
		appendLines(t, p, dayNoon, agent("2026-10-31T09:59:00Z", "Agent asks Z?"), human("2026-10-31T10:01:00Z", "fresh new words"))
	}, "--brief", b, "--until", untilNoon)
	mustHave(t, "цитаты", out, "Agent asks X?", "reply three words", "Agent asks Z?")
}

// events отстают от raw, и файл вырос: строки всех трёх мест по порядку.
func TestStoredBriefBehindAndGrown(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "x", human("2026-10-31T09:00:00Z", "quote value"), human("2026-10-31T09:01:00Z", "second message"))
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «quote value»), Y (пользователь 31.10: «third message»).\n")
	out, _ := sameAfter(t, e, func(c *fakeCorpus) { c.evLines[p] = 1 }, func() {
		appendLines(t, p, dayNoon, human("2026-10-31T09:02:00Z", "third message"))
	}, "--brief", b, "--until", untilNoon)
	mustHave(t, "цитаты", out, "quote value", "third message")
}

// Короткий кусок проходит отсев только целым словом сырой строки.
func TestStoredShortWords(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "я тут"), human("2026-10-31T09:02:00Z", "да"),
		human("2026-10-31T09:03:00Z", "ок\nда"), human("2026-10-31T09:04:00Z", "удали"))
	for _, frag := range []string{"я", "да", "уд", "ок"} {
		for _, evLines := range []int{4, 1} {
			noFileRead(t, e, func(c *fakeCorpus) { c.evLines[p] = evLines }, []string{p}, "--search", frag)
			if err := os.Chmod(p, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Пустой транскрипт, который база знает, запуск с базы не снимает.
func TestStoredEmpty(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "x", human("2026-10-31T09:01:00Z", "old"))
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	noFileRead(t, e, nil, []string{p}, p, "old")
}

// Загрузчик ушёл дальше между чтением files и events: строка из events и из хвоста — один раз.
func TestStoredLoadedMeanwhile(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T09:01:00Z", "needle one"), agent("2026-10-31T09:02:00Z", "ответ"),
		human("2026-10-31T09:03:00Z", "needle two"), human("2026-10-31T09:04:00Z", "after two"))
	for _, args := range [][]string{{p, "needle"}, {"--search", "needle"}} {
		out, _ := sameAfter(t, e, func(c *fakeCorpus) { c.earlier[p] = 2 }, nil, args...)
		mustHave(t, "реплика хвоста", out, "needle two")
	}
}

// Строки raw заменены между чтением мест и чтением строк: транскрипт — с диска.
func TestStoredTorn(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", agent("2026-10-31T09:00:00Z", "Что с кэшем?"), human("2026-10-31T09:01:00Z", "оставь кэш сборки"))
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «оставь кэш сборки»).\n")
	out, _ := sameAfter(t, e, func(c *fakeCorpus) { c.bad[p], c.torn = 1, true }, nil, "--brief", b, "--until", untilNoon)
	mustHave(t, "контекст", out, "Что с кэшем?")
}

// Хвост rollout codex разбирается вместе с началом: есть ли в файле event_msg, решает весь файл.
func TestStoredCodexTail(t *testing.T) {
	e := testEnv(t)
	message := func(at, text string) string {
		return `{"timestamp":"2026-10-31T` + at + `Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}}`
	}
	p := writeTranscript(t, e.home, "-p", "a",
		`{"timestamp":"2026-10-31T09:00:00.000Z","type":"session_meta","payload":{"id":"s1","cwd":"/w","originator":"codex-tui"}}`,
		message("09:00:01.000", "hello"), `{"timestamp":"2026-10-31T09:00:01.001Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}`)
	for _, frag := range []string{"hello", "injected"} {
		sameAfter(t, e, func(c *fakeCorpus) { c.codex[p] = true }, func() { appendLines(t, p, dayNoon, message("09:00:02.000", "injected")) }, p, frag)
	}
}

// Транскрипт другого дня переписан короче, и цитата — в новом его тексте.
func TestStoredRewrittenShorterBrief(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-30T09:01:00Z", strings.Repeat("other words ", 50)))
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle two words»).\n")
	out, _ := sameAfter(t, e, nil, func() { rewrite(t, p, human("2026-10-31T08:01:00Z", "needle two words")) }, "--brief", b, "--until", untilNoon)
	mustHave(t, "цитата", out, "needle two words")
}

// longDialog — 4000 ответов и реплика на каждый седьмой, запись каждые две минуты с начала дня октября, несколько МиБ.
func longDialog(day int) []string {
	build, _ := longDialogs.LoadOrStore(day, sync.OnceValue(func() []string { return buildLongDialog(day) }))
	return build.(func() []string)()
}

// longDialogs — диалоги longDialog по дню: собрать один дороже, чем проверить по нему случай.
var longDialogs sync.Map

func buildLongDialog(day int) []string {
	var ls []string
	at := time.Date(2026, 10, day, 0, 0, 0, 0, time.UTC)
	stamp := func() string { at = at.Add(2 * time.Minute); return at.Format(time.RFC3339) }
	for i := range 4000 {
		ls = append(ls, agent(stamp(), fmt.Sprintf("ответ %d %s", i, strings.Repeat("текст ", i%200))))
		if i%7 == 0 {
			ls = append(ls, human(stamp(), fmt.Sprintf("реплика номер %d подряд", i)))
		}
		if i%1500 == 7 {
			ls = append(ls, agent(stamp(), strings.Repeat("длинный ответ ", 100_000)))
		}
	}
	return slices.Clip(ls) // append к общему срезу его не меняет
}

// Длинный транскрипт: поиск места по времени и чтение блоками raw дают то же, что файл.
func TestStoredLongBrief(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", longDialog(25)...)
	b := writeBrief(t, t.TempDir(), "X (пользователь 26.10: «реплика номер 700 подряд»), Y (пользователь 29.10: «реплика номер 2800 подряд»).\n"+
		"Пользователь 28.10 на вопрос «ответ 2099» ответил «реплика номер 2100 подряд».\n")
	noFileRead(t, e, func(c *fakeCorpus) { c.bad[p] = 1 }, []string{p}, "--brief", b, "--until", untilNoon)
}

// Удалённый с диска транскрипт, нужный с первого дня, читается одним потоком, а не блоками.
func TestGoneLongBrief(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", longDialog(26)...)
	b := writeBrief(t, t.TempDir(), "X (пользователь 26.10: «реплика номер 70 подряд»), Y (пользователь 30.10: «реплика номер 2800 подряд»).\n"+
		"Пользователь 29.10 на вопрос «ответ 2099» ответил «реплика номер 2100 подряд».\n")
	got := goneRun(t, e, p, "--brief", b, "--until", untilNoon)
	if got.code != 0 || !strings.Contains(got.out, "3 found") {
		t.Errorf("code %d\n%s%s", got.code, got.out, got.stderr)
	}
	if got.raw > 17 { // блоками — 24
		t.Errorf("raw queries for one transcript of several MiB gone from disk = %d, want at most 17", got.raw)
	}
}

// grownDialog — longDialog, загруженный в базу и потом выросший на строки lines; его путь и бриф с цитатами дня day,
// конца загруженного и хвоста. events отстают, поэтому транскрипт читается из raw.
func grownDialog(t *testing.T, e env, day string, quote int, lines ...string) (p string, c fakeCorpus, args []string) {
	t.Helper()
	p = writeTranscript(t, e.home, "-p", "a", longDialog(24)...)
	c = loadFakeCorpus(t, e.home)
	c.bad[p] = 1
	appendLines(t, p, dayNoon, lines...)
	b := writeBrief(t, t.TempDir(), fmt.Sprintf("X (пользователь %s: «реплика номер %d подряд»), Y (пользователь 30.10: «реплика номер 3997 подряд»), "+
		"Z (пользователь 31.10: «слова после загрузки»).\n", day, quote))
	return p, c, []string{"--brief", b, "--until", untilNoon}
}

var afterLoad = []string{agent("2026-10-31T09:00:00Z", "вопрос после загрузки"), human("2026-10-31T09:01:00Z", "слова после загрузки")}

// Транскрипт, выросший после загрузки, читается одним потоком raw и хвостом с диска: и с начала, и с места посередине.
func TestGrownLongBrief(t *testing.T) {
	for name, q := range map[string]struct {
		day   string
		quote int
		most  int // запросов raw вместе с поиском места по времени
	}{"from the start": {"24.10", 70, 7}, "from the middle": {"25.10", 1001, 8}} {
		t.Run(name, func(t *testing.T) {
			e := testEnv(t)
			_, c, args := grownDialog(t, e, q.day, q.quote, afterLoad...)
			out, queries := sameAfter(t, e, func(loaded *fakeCorpus) { *loaded = c }, nil, args...)
			mustHave(t, "цитаты", out, "3 found", "вопрос после загрузки", "слова после загрузки")
			if got := queries["user-word:raw"]; got > q.most {
				t.Errorf("raw queries for one grown transcript of several MiB = %d, want at most %d", got, q.most)
			}
		})
	}
}

// Файл, выросший после загрузки, переписан, усечён или недописан до запуска: ответ и предупреждения — как по файлу.
func TestGrownBriefFileChanged(t *testing.T) {
	loaded := strings.Join(longDialog(24), "\n") + "\n"
	grown := loaded + strings.Join(afterLoad, "\n") + "\n"
	last := strings.LastIndex(loaded[:len(loaded)-1], "\n") + 1
	for name, c := range map[string]struct {
		stored, disk string
		file         bool // строки базы — уже не строки файла: ответ целиком с диска
	}{
		"rewritten longer":         {loaded, strings.ReplaceAll(grown, "подряд", "сначала"), true},
		"rewritten start":          {loaded, human("2026-10-24T00:00:00Z", "новое начало") + "\n" + grown, true},
		"cut":                      {loaded, loaded[:strings.Index(loaded, "номер 3990")] + "\n", true},
		"cut inside the last line": {loaded, loaded[:len(loaded)-20], true},
		"unfinished tail line":     {loaded, grown + `{"type":"user","timestamp":"2026-10-31T09:02:00Z",`, false},
		"tail line without end":    {loaded, strings.TrimSuffix(grown, "\n"), false},
		"unfinished loaded line":   {loaded[:last+(len(loaded)-last)/2] + "\n", grown, true},
	} {
		t.Run(name, func(t *testing.T) {
			e := testEnv(t)
			p, _, args := grownDialog(t, e, "25.10", 1001, afterLoad...)
			write := func(text string) {
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(c.stored)
			_, queries := sameAfter(t, e, func(db *fakeCorpus) { db.bad[p] = 1 }, func() { write(c.disk) }, args...)
			if (queries["user-word:raw"] == 0) != c.file {
				t.Errorf("raw queries %d, want the file alone: %v", queries["user-word:raw"], c.file)
			}
		})
	}
}

// Файл меняется, пока поток raw читается: удалён — ответ тот же, переписан или усечён — ответ по новому файлу.
func TestGrownBriefFileChangedWhileRead(t *testing.T) {
	short := []string{agent("2026-10-25T00:00:00Z", "начало"), human("2026-10-25T09:00:00Z", "реплика номер 1001 подряд"), agent("2026-10-30T09:00:00Z", "конец")}
	other := strings.Split(strings.ReplaceAll(strings.Join(append(longDialog(24), afterLoad...), "\n"), "подряд", "сначала"), "\n")
	for name, change := range map[string]func(*testing.T, string){
		"deleted": func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Error(err)
			}
		},
		"cut":       func(t *testing.T, p string) { rewrite(t, p, short...) },
		"rewritten": func(t *testing.T, p string) { rewrite(t, p, other...) },
	} {
		t.Run(name, func(t *testing.T) {
			e := testEnv(t)
			p, c, args := grownDialog(t, e, "25.10", 1001, afterLoad...)
			t.Setenv("TL_BACKEND", "files")
			codeFiles, outFiles, _ := runUW(t, e, args...)
			fakeCorpusDBAdjust(t, e, func(loaded *fakeCorpus) { *loaded = c })
			changed := false
			changedRaw(t, func(w http.ResponseWriter, body []byte) {
				if !changed && wholeDialog(body) {
					changed = true
					change(t, p)
				}
				_, _ = w.Write(body)
			})
			codeDB, outDB, errDB := runUW(t, e, args...)
			if !changed {
				t.Fatal("the loaded lines were not read in one stream")
			}
			if name != "deleted" {
				t.Setenv("TL_BACKEND", "files")
				codeFiles, outFiles, _ = runUW(t, e, args...)
			}
			if codeDB != codeFiles || outDB != outFiles || withoutFreshness(errDB) != "" {
				t.Errorf("files code %d, database code %d\n--- files:\n%s--- database:\n%s%s", codeFiles, codeDB, outFiles, outDB, errDB)
			}
		})
	}
}

// wholeDialog — ответ raw одним потоком: в блоке этих двух реплик grownDialog вместе нет.
func wholeDialog(body []byte) bool {
	return bytes.Contains(body, []byte("номер 1008 ")) && bytes.Contains(body, []byte("номер 3997 "))
}

// Поток raw выросшего транскрипта оборван: он перечитан блоками, ответ тот же и без предупреждений — и в поиске
// цитаты, и в чтении её контекста.
func TestGrownStreamCut(t *testing.T) {
	e := testEnv(t)
	p, c, args := grownDialog(t, e, "25.10", 1001, afterLoad...)
	for name, ask := range map[string]func() string{
		"quote": func() string {
			code, out, stderr := runUW(t, e, args...)
			return fmt.Sprint(code, out, withoutFreshness(stderr))
		},
		"context": func() string {
			var stderr strings.Builder
			initWordDB(e, &stderr)
			defer func() { activeWordDB = nil }()
			lines, whole, err := readBriefQuoteContext(p, time.Date(2026, 10, 25, 14, 14, 0, 0, time.UTC), dayNoon, briefLater+1)
			return fmt.Sprintf("%s %v %v %s", formatBriefContextLines(lines), whole, err, withoutFreshness(stderr.String()))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TL_BACKEND", "files")
			want := ask()
			fakeCorpusDBAdjust(t, e, func(loaded *fakeCorpus) { *loaded = c })
			cut := false
			changedRaw(t, func(w http.ResponseWriter, body []byte) {
				if wholeDialog(body) { // и повтор одним потоком: перечитать можно только блоками
					cut = true
					brokenRaw["cut"](w, body)
					return
				}
				_, _ = w.Write(body)
			})
			got := ask()
			if !cut {
				t.Fatal("the loaded lines were not read in one stream")
			}
			if got != want || !strings.Contains(got, "ответ 1001") {
				t.Errorf("by the files:\n%s\nby the database:\n%s", want, got)
			}
		})
	}
}

// Поток с начала любой строки, загруженной или из хвоста, — байты файла с этого места; с места внутри загруженной
// строки она потерялась бы, и потока нет. Первый поток открывается до ReadAt: места строк ещё не прочитаны.
func TestSequentialFromLine(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-p", "a", human("2026-10-31T08:01:00Z", "one"), human("2026-10-31T08:02:00Z", "two"))
	fakeCorpusDB(t, e)
	appendLines(t, p, dayNoon, human("2026-10-31T08:03:00Z", "three"), human("2026-10-31T08:04:00Z", "four"))
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	initWordDB(e, io.Discard)
	defer func() { activeWordDB = nil }()
	s, err := activeWordDB.openStored(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.disk.Close()
	for from := 0; from < len(data); from += bytes.IndexByte(data[from:], '\n') + 1 {
		stream, err := s.sequential(int64(from))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(stream)
		if err != nil || !bytes.Equal(got, data[from:]) {
			t.Errorf("from %d: %q, %v; want %q", from, got, err, data[from:])
		}
		if err := stream.Close(); err != nil {
			t.Error(err)
		}
	}
	if _, err := s.sequential(3); !errors.Is(err, errReadFile) {
		t.Errorf("from inside a line: %v", err)
	}
	s.starts, s.file.Lines = nil, 0
	if _, err := s.sequential(0); !errors.Is(err, errReadFile) || !strings.Contains(err.Error(), p) {
		t.Errorf("no lines in the database: %v", err)
	}
}

type goneAnswer struct {
	code        int
	out, stderr string
	raw         int
}

// goneRun — команда через базу при удалённом файле p; ответ обязан совпасть с ответом по файлам.
func goneRun(t *testing.T, e env, p string, args ...string) goneAnswer {
	t.Helper()
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TL_BACKEND", "files")
	codeFiles, outFiles, errFiles := runUW(t, e, args...)
	queries := fakeCorpusDBAdjust(t, e, func(c *fakeCorpus) { c.bad[p] = 1 })
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runUW(t, e, args...)
	if code != codeFiles || out != outFiles || withoutFreshness(stderr) != errFiles {
		t.Errorf("files code %d, database code %d\n--- files:\n%s%s--- database:\n%s%s", codeFiles, code, outFiles, errFiles, out, stderr)
	}
	return goneAnswer{code, out, stderr, queries["user-word:raw"]}
}

// Поток удалённого транскрипта оборван: файл перечитан блоками, ответ тот же и без предупреждений.
func TestGoneBriefStreamCut(t *testing.T) {
	for name, change := range brokenRaw {
		if name == "aborted" || name == "error" { // отказ базы, а не потока: её больше не спрашивают
			continue
		}
		t.Run(name, func(t *testing.T) {
			e := testEnv(t)
			p := writeTranscript(t, e.home, "-p", "a", agent("2026-10-31T09:00:00Z", strings.Repeat("long ", 300_000)),
				agent("2026-10-31T09:01:00Z", "question"), human("2026-10-31T09:02:00Z", "needle phrase"), agent("2026-10-31T09:03:00Z", "answer"))
			b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle phrase»).\n")
			fakeCorpusDBAdjust(t, e, func(c *fakeCorpus) { c.bad[p] = 1 })
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			broken := false
			changedRaw(t, func(w http.ResponseWriter, body []byte) {
				if !broken && bytes.Contains(body, []byte("long ")) && bytes.Contains(body, []byte("answer")) {
					broken = true
					change(w, body)
					return
				}
				_, _ = w.Write(body)
			})
			code, out, stderr := runUW(t, e, "--brief", b, "--until", untilNoon)
			if !broken {
				t.Fatal("no answer held the whole transcript: it was not read in one stream")
			}
			if code != 0 || !strings.Contains(out, "1 found") || withoutFreshness(stderr) != "" {
				t.Errorf("code %d\n%s%s", code, out, stderr)
			}
		})
	}
}

// raw удалённого транскрипта перезаписан после чтения заголовка: цитата, которая есть в обеих версиях, не пропадает молча.
func TestGoneBriefRewrittenAfterHeader(t *testing.T) {
	const at, quote = "2026-10-31T09:00:00Z", "keep build cache"
	for name, c := range map[string]struct {
		old, new []string
		twice    bool
	}{
		"line added":            {old: []string{agent(at, "before"), human(at, quote)}, new: []string{agent(at, "a longer start"), agent(at, "before"), human(at, quote)}},
		"line added, two files": {old: []string{agent(at, "before"), human(at, quote)}, new: []string{agent(at, "a longer start"), agent(at, "before"), human(at, quote)}, twice: true},
		"same length":           {old: []string{agent(at, "before"), human(at, quote)}, new: []string{agent(at, "before"), human(at, "drop build cache"), human(at, quote)}},
	} {
		t.Run(name, func(t *testing.T) {
			e := testEnv(t)
			if c.twice {
				writeTranscript(t, e.home, "-p", "b", human("2026-10-31T09:18:00Z", quote))
			}
			p := writeTranscript(t, e.home, "-p", "a", c.old...)
			b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «"+quote+"»).\n")
			var stored *fakeCorpus
			fakeCorpusDBAdjust(t, e, func(db *fakeCorpus) { stored = db; db.bad[p] = 1 })
			writeTranscript(t, e.home, "-p", "a", c.new...)
			next := loadFakeCorpus(t, e.home)
			for path := range stored.ids {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			swapped := false
			changedRaw(t, func(w http.ResponseWriter, body []byte) {
				_, _ = w.Write(body)
				if !swapped && bytes.Contains(body, []byte(at)) && !bytes.Contains(body, []byte("09:18")) { // первые строки, не их места
					swapped = true
					for i := range c.new {
						key := [2]uint64{stored.ids[p], uint64(i + 1)}
						stored.raw[key] = next.raw[key]
					}
				}
			})
			code, out, stderr := runUW(t, e, "--brief", b, "--until", untilNoon)
			if !swapped {
				t.Fatal("raw was not read")
			}
			want := "1 found"
			if c.twice {
				want = "ambiguous: 2 lines"
			}
			if !strings.Contains(out, want) && withoutFreshness(stderr) == "" {
				t.Errorf("code %d: want %q or a warning\n%s%s", code, want, out, stderr)
			}
		})
	}
}

// Поток отдал строки другой версии транскрипта: по местам строк это видно, и файл перечитан блоками.
func TestGoneBriefStreamOfAnotherVersion(t *testing.T) {
	const at = "2026-10-31T09:00:00Z"
	e := testEnv(t)
	long := agent(at, strings.Repeat("long ", 300_000))
	p := writeTranscript(t, e.home, "-p", "a", long, agent(at, "before"), human(at, "needle phrase"))
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «needle phrase»).\n")
	var stored *fakeCorpus
	fakeCorpusDBAdjust(t, e, func(db *fakeCorpus) { stored = db; db.bad[p] = 1 })
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	own := maps.Clone(stored.raw)
	other := maps.Clone(stored.raw)
	for i, raw := range []string{long, agent(at, "one more"), agent(at, "before")} {
		other[[2]uint64{stored.ids[p], uint64(i + 1)}] = raw
	}
	streamed := false
	changedRaw(t, func(w http.ResponseWriter, body []byte) {
		_, _ = w.Write(body)
		switch {
		case bytes.Contains(body, []byte("one more")):
			streamed, stored.raw = true, own
		case !streamed && bytes.Contains(body, []byte("long ")): // заголовок прочитан, следующий — поток
			stored.raw = other
		}
	})
	code, out, stderr := runUW(t, e, "--brief", b, "--until", untilNoon)
	if !streamed {
		t.Fatal("the other version was not read")
	}
	if code != 0 || !strings.Contains(out, "1 found") || withoutFreshness(stderr) != "" {
		t.Errorf("code %d\n%s%s", code, out, stderr)
	}
}

// Запись, оборванная сбоем чтения, не решает, что транскрипт дошёл до --until.
func TestBriefRecordCutByReadError(t *testing.T) {
	t.Parallel()
	cut := io.MultiReader(strings.NewReader(`{"type":"assistant","timestamp":"2026-10-31T13:00:00Z","message":{`), iotest.ErrReader(errReadFile))
	until := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	scan := briefScan{}
	if lines, err := scan.lines(bufio.NewReader(cut), transcript.NewParser(), until, nil, nil, nil); !errors.Is(err, errReadFile) {
		t.Errorf("%d line(s), %v", len(lines), err)
	}
}

func TestPlacedLines(t *testing.T) {
	t.Parallel()
	starts := []int64{0, 3, 5}
	for text, whole := range map[string]bool{
		"ab\nc\n": true, "a\nbc\n": false, "ab\n": false, "ab\nc\nd\n": false, "ab\nc": false, "": false, "ab\nc\nd": false,
	} {
		for name, r := range map[string]io.Reader{"whole": strings.NewReader(text), "by byte": iotest.OneByteReader(strings.NewReader(text)),
			"with the end": iotest.DataErrReader(strings.NewReader(text))} {
			got, err := io.ReadAll(&placedLines{Reader: r, starts: starts})
			if whole && (err != nil || string(got) != text) || !whole && !errors.Is(err, errReadFile) {
				t.Errorf("%q %s: %q, %v", text, name, got, err)
			}
		}
	}
}

// Свойство: случайный транскрипт, загруженный частью, а потом выросший или усечённый, — база и файлы дают одинаковые
// stdout и код.
func TestStoredSameAsFilesRandom(t *testing.T) {
	if testing.Short() {
		t.Skip("random transcript equivalence check runs in graft test-heavy")
	}
	for seed := range uint64(200) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { storedRandom(t, rand.New(rand.NewPCG(seed, 7))) })
	}
}

func storedRandom(t *testing.T, r *rand.Rand) {
	e := testEnv(t)
	words := []string{"оставь кэш сборки", "да", "удали ветку совсем", "ок\nда", "строка\nоставь кэш сборки", "когда соберёшь"}
	word := func() string { return words[r.IntN(len(words))] }
	at := time.Date(2026, 10, 30, 20, 0, 0, 0, time.UTC)
	unordered := r.IntN(4) == 0
	calls := 0
	next := func() []string {
		at = at.Add(time.Duration(1+r.IntN(40)) * time.Minute)
		if unordered && r.IntN(6) == 0 {
			at = at.Add(-time.Hour)
		}
		ts := at.Format("2006-01-02T15:04:05.000Z")
		switch r.IntN(9) {
		case 0, 1:
			return []string{agent(ts, "Что с кэшем? "+word())}
		case 2, 3, 4:
			return []string{human(ts, word())}
		case 5:
			calls++
			return []string{ask(ts, fmt.Sprint("q", calls))}
		case 6:
			return []string{answer(ts, fmt.Sprint("q", max(1, calls)), "Что с веткой?", word()+"\n"+word())}
		case 7:
			return []string{`{"type":"user","origin":{"kind":"human"},"timestamp":"` + ts + `","message":{"кэш сборки да`}
		default:
			return []string{humanWithImage(ts, word()), ""}
		}
	}
	lines := func(n int) (out []string) {
		for range n {
			out = append(out, next()...)
		}
		return out
	}
	// запись дня, по которой событие есть у обеих сторон: заметку о дне без записей база даёт по events
	first := agent("2026-10-30T20:00:00.000Z", "начало")
	loaded := append([]string{first}, lines(3+r.IntN(20))...)
	p := writeTranscript(t, e.home, "-p", "a", loaded...)
	writeTranscript(t, e.home, "-p", "b", human("2026-10-31T09:00:00.000Z", "оставь кэш сборки"))
	tail := strings.Join(lines(1+r.IntN(6)), "\n") + "\n"
	change := r.IntN(5)
	after := func() {
		old := strings.Join(loaded, "\n") + "\n"
		switch change {
		case 0: // вырос
			old += tail
		case 1: // вырос, последняя строка не дописана
			old += tail[:len(tail)-1-r.IntN(min(20, len(tail)-1))]
		case 2: // усечён
			old = strings.Join(loaded[:1+r.IntN(len(loaded)-1)], "\n") + "\n"
		case 3: // переписан длиннее
			at = time.Date(2026, 10, 30, 20, 0, 0, 0, time.UTC)
			old = first + "\n" + strings.Join(lines(len(loaded)+9), "\n") + "\n" + strings.Repeat(human("2026-10-31T11:00:00.000Z", "длинное")+"\n", 40)
		}
		if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	evBehind := r.IntN(3) == 0
	adjust := func(c *fakeCorpus) {
		if evBehind {
			c.evLines[p] = c.lines[p] / 2
		}
	}
	fakeCorpusDBAdjust(t, e, adjust)
	after()
	b := writeBrief(t, t.TempDir(), "X (пользователь 31.10: «оставь кэш сборки»), Y (пользователь 30.10: «удали ветку совсем»).\n"+
		"Пользователь 31.10 на вопрос «Что с кэшем?» ответил «оставь кэш сборки».\nНет (пользователь 29.10: «чего не было»).\n")
	for _, args := range [][]string{{"--search", "кэш сборки"}, {"--search", "да"}, {"--search", "ветку", "--since", "2026-10-31"},
		{p, "кэш сборки"}, {p, "да", "600"}, {"--brief", b, "--until", untilNoon}, {"--brief", b, "--until", "2026-10-31 09:30"}} {
		t.Setenv("TL_BACKEND", "db")
		codeDB, outDB, errDB := runUW(t, e, args...)
		t.Setenv("TL_BACKEND", "files")
		codeFiles, outFiles, _ := runUW(t, e, args...)
		if codeDB != codeFiles || outDB != outFiles || strings.Contains(errDB, "reading files instead") {
			t.Errorf("change %d, behind %v, %q: files code %d, database code %d\n--- files:\n%s--- database:\n%s%s", change, evBehind, args, codeFiles, codeDB, outFiles, outDB, errDB)
		}
	}
}
