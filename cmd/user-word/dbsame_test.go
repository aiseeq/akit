package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestBriefDatabaseStatesStatsOncePerTranscript(t *testing.T) {
	t.Parallel()
	row := func(n int) []string {
		return []string{"transcript.jsonl", "1", fmt.Sprint(n + 1), fmt.Sprint(1793440800000 + n), "user", "word", "0", "0", "2", "10", "10", "2"}
	}
	asked := 0
	states, _, _, err := briefDatabaseStates([][]string{row(0), row(1)}, func(string) (int64, error) {
		asked++
		return 10, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 || states["transcript.jsonl"].stale {
		t.Fatalf("size asked %d times for one transcript, states %+v", asked, states)
	}
}

func TestBriefDatabaseAskSearchesFivePriorAgentRows(t *testing.T) {
	t.Parallel()
	loc := time.UTC
	at := time.Date(2026, 10, 31, 10, 0, 0, 0, loc)
	lines := make([]line, 6)
	for i := range 5 {
		lines[i] = line{t: at.Add(time.Duration(i) * time.Minute)}
	}
	lines[5] = line{t: at, ask: true}
	indexes := briefDatabaseAgentIndexes(lines, map[string][]string{"2026-10-31": {"quote"}}, at, loc)
	if len(indexes) != 5 {
		t.Fatalf("prior agent indexes %v, want all five rows", indexes)
	}
}

func TestBriefDatabaseAgentContextUsesRawRecord(t *testing.T) {
	t.Parallel()
	lines := []line{{t: time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC), text: "truncated"}, {user: true}}
	key := rawKey{file: 7, line: 1}
	raw := []byte(`{"type":"assistant","timestamp":"2026-10-31T09:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"full agent context"}]}}`)
	agent := briefDatabaseAgentBefore(lines, 1, map[int]rawKey{0: key}, map[rawKey][]byte{key: raw})
	if agent == nil || agent.text != "full agent context" {
		t.Fatalf("agent context = %#v", agent)
	}
}

func TestBriefDatabaseLoadsRawOnlyForContextRows(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "brief-selected-raw",
		agent("2026-10-31T09:59:00Z", "Что оставить?"),
		human("2026-10-31T10:00:00Z", "оставь кэш сборки"))
	brief := writeBrief(t, t.TempDir(), "Кэш (пользователь 31.10: «оставь кэш сборки»).\n")
	c := loadFakeCorpus(t, e.home)
	healthyLoader(t, e.home, time.Now())
	var rawKeys string
	fakeDB(t, func(sql string, params map[string]string) string {
		if strings.Contains(sql, "FROM raw WHERE") {
			rawKeys = params["keys"]
			rows, err := c.rawRows(params)
			if err != nil {
				t.Errorf("fake raw query: %v", err)
				return ""
			}
			return fakeRowsTSV(rows)
		}
		if answer, ok := c.stream(sql, params); ok {
			return answer
		}
		rows, err := c.answer(strings.TrimSuffix(sql, " FORMAT TabSeparated"), params)
		if err != nil {
			t.Errorf("fake database: %v", err)
			return ""
		}
		return fakeRowsTSV(rows)
	})
	code, out, _ := runUW(t, e, "--brief", brief, "--until", "2026-10-31 11:00")
	want := fmt.Sprintf("[(%d,1)]", c.ids[p])
	if code != 0 || !strings.Contains(out, "found") || rawKeys != want {
		t.Fatalf("code %d, raw keys %q want %q, stdout %q", code, rawKeys, want, out)
	}
}

func fakeRowsTSV(rows [][]string) string {
	var b strings.Builder
	for _, row := range rows {
		for i, field := range row {
			if i > 0 {
				b.WriteByte('\t')
			}
			b.WriteString(transcriptdb.TSVEscape(field))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func TestBriefQuoteContextSkipsEarlierTimestampAfterTarget(t *testing.T) {
	t.Parallel()
	target := line{t: time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC), text: "target", user: true}
	earlier := line{t: target.t.Add(-time.Minute), text: "earlier", user: true, contextHuman: true}
	shown := map[string]bool{earlier.t.Format(time.RFC3339Nano): true}
	got := briefQuoteContextWithAgent([]line{target, earlier}, 0, target, nil, shown)
	if len(got) != 1 || got[0].text != "target" {
		t.Fatalf("context lines = %#v", got)
	}
}

// sameThroughDatabase — команда через файлы и через базу (фейк из тех же транскриптов) даёт тот же stdout и код,
// и ответ через базу дала база: в stderr строка свежести и нет отката на файлы. Возвращает stdout через файлы.
func sameThroughDatabase(t *testing.T, e env, args ...string) string {
	t.Helper()
	return sameThrough(t, e, func() { fakeCorpusDB(t, e) }, args...)
}

// sameThrough — то же через базу, которую включает useDB.
func sameThrough(t *testing.T, e env, useDB func(), args ...string) string {
	t.Helper()
	t.Setenv("TL_BACKEND", "files")
	codeFiles, outFiles, _ := runUW(t, e, args...)
	useDB()
	codeDB, outDB, errDB := runUW(t, e, args...)
	if codeDB != codeFiles || outDB != outFiles {
		t.Errorf("%q: files code %d, database code %d\n--- files:\n%s--- database:\n%s", args, codeFiles, codeDB, outFiles, outDB)
	}
	if !strings.Contains(errDB, "данные актуальны на") || strings.Contains(errDB, "reading files instead") {
		t.Errorf("%q: the database did not answer: %q", args, errDB)
	}
	return outFiles
}

// humanWithImage — реплика человека с картинкой: текст и одна картинка в content.
func humanWithImage(ts, text string) string {
	return fmt.Sprintf(`{"type":"user","origin":{"kind":"human"},"timestamp":"%s","message":{"role":"user","content":[{"type":"text","text":%q},`+
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}}`, ts, text)
}

// Транскрипт, где записи идут не по времени (поздняя запись с ранним временем): --brief читает его целиком через
// отбор сырых строк, который запоминает ответ агента перед цитатой; через базу контекст цитаты тот же.
func TestDatabaseBriefUnorderedTranscript(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-home-x-proj", "unordered-db",
		agent("2026-10-31T09:58:00Z", "Удалить ветку feature-x?"),
		human("2026-10-31T10:00:00Z", "да, удали ветку"),
		agent("2026-10-31T10:01:00Z", "Удалил."),
		human("2026-10-31T10:05:00Z", "теперь собери релиз"),
		agent("2026-10-31T09:50:00Z", "Поздняя запись с более ранним временем. "+strings.Repeat("длинный текст ", 300)),
		agent("2026-10-31T10:06:00Z", "Собираю."))
	b := writeBrief(t, t.TempDir(), "Ветка (пользователь 31.10: «да, удали ветку»).\n")
	out := sameThroughDatabase(t, e, "--brief", b, "--until", "2026-10-31 11:00")
	mustHave(t, "контекст цитаты", out, "Удалить ветку feature-x?", "теперь собери релиз")
}

// Короткое слово: файлы отбирают сырые строки, где оно стоит целым словом (в JSON перенос строки - «\n», буква
// перед словом), а реплика, где оно лишь внутри другого слова, находкой не становится.
func TestDatabaseSearchShortWord(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-home-x-proj", "short-word",
		human("2026-10-24T09:00:00.000Z", "когда соберёшь"),
		human("2026-10-24T09:01:00.000Z", "да"),
		human("2026-10-24T09:02:00.000Z", "Да, конечно"),
		human("2026-10-24T09:03:00.000Z", "ок\nда"),
		ask("2026-10-24T09:04:00.000Z", "q1"),
		answer("2026-10-24T09:05:00.000Z", "q1", "Собрать?", "когда-нибудь"))
	out := sameThroughDatabase(t, e, "--search", "да")
	if !strings.HasPrefix(out, "=== ") || strings.Count(out, "=== ") != 2 {
		t.Errorf("files: two hits expected:\n%s", out)
	}
	sameThroughDatabase(t, e, "--search", "да", "--since", "2026-10-24")
}

// Реплика с картинкой: база хранит текст для показа с «[image]», user-word показывает слова, как из файла.
func TestDatabaseRepliesWithImages(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "with-image",
		agent("2026-10-24T09:00:00.000Z", "Что дальше?"),
		humanWithImage("2026-10-24T09:01:00.000Z", "глянь приоритет на снимке"),
		human("2026-10-24T09:02:00.000Z", "приоритет выше"))
	sameThroughDatabase(t, e, "--search", "приоритет")
	sameThroughDatabase(t, e, "--search", "на снимке")
	out := sameThroughDatabase(t, e, p, "глянь приоритет", "30")
	mustLack(t, "картинка", out, "[image]")
}

// Окно вопроса с несколькими ответами: ищется любой ответ, не только первый.
func TestDatabaseQuestionWithSeveralAnswers(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "answers",
		ask("2026-10-24T09:00:00.000Z", "q1"),
		`{"type":"user","timestamp":"2026-10-24T09:01:00.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"q1","content":"User answered"}]},`+
			`"toolUseResult":{"answers":{"Что с кэшем?":"Оставить","Что с веткой?":"Убрать (Рекомендую)"}}}`)
	out := sameThroughDatabase(t, e, p, "Оставить")
	mustHave(t, "второй ответ", out, "Оставить ← Что с кэшем?")
	sameThroughDatabase(t, e, "--search", "Убрать (Рекомендую)")
	sameThroughDatabase(t, e, "--search", "Оставить")
}

func TestDatabaseBriefQuestionAnswerAfterNewline(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-home-x-proj", "brief-answer-newline",
		ask("2026-10-31T09:59:00Z", "question"),
		answer("2026-10-31T10:00:00Z", "question", "Что оставить?", "ок\nда"))
	brief := writeBrief(t, t.TempDir(), "Ок (пользователь 31.10: «да»).\n")
	out := sameThroughDatabase(t, e, "--brief", brief, "--until", "2026-10-31 11:00")
	mustHave(t, "ответ окна вопроса", out, "found", "ок", "да")
}

func TestDatabaseBriefQuestionMissingRawReadsTranscript(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "brief-answer-missing-raw",
		ask("2026-10-31T09:59:00Z", "question"),
		answer("2026-10-31T10:00:00Z", "question", "Что оставить?", "оставить да"))
	brief := writeBrief(t, t.TempDir(), "Ок (пользователь 31.10: «оставить да»).\n")
	fakeCorpusDBAdjust(t, e, func(c *fakeCorpus) {
		delete(c.raw, [2]uint64{c.ids[p], 2})
	})
	code, out, stderr := runUW(t, e, "--brief", brief, "--until", "2026-10-31 11:00")
	if code != 0 || !strings.Contains(out, "found") || strings.Contains(out, "not found:") ||
		strings.Contains(stderr, "reading files instead") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, stderr)
	}
}

// transcript.WithoutImages снимает с текста для показа ровно отметки картинок: слова события те же, что до Shown.
func TestWithoutImagesUndoesShown(t *testing.T) {
	t.Parallel()
	for _, e := range []transcript.Event{{Text: "глянь"}, {Text: "глянь", Images: 1}, {Text: "две\n[image]", Images: 2}, {Images: 3}, {Text: "[image]"}, {Text: "слово\n[image]", Images: 1}} {
		if got := transcript.WithoutImages(e.Shown(), e.Images); got != e.Text {
			t.Errorf("transcript.WithoutImages(%q, %d) = %q, want %q", e.Shown(), e.Images, got, e.Text)
		}
	}
}

// The agent's line just before the day of the quote is read from the database too.
func TestBriefSeesAgentLineBeforeItsDay(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-home-x-proj", "slack",
		agent("2026-10-29T23:50:00Z", "Важный контекст агента"), human("2026-10-31T00:01:00Z", "оставь надолго"))
	brief := writeBrief(t, t.TempDir(), "Дело (пользователь 31.10: «оставь надолго»).\n")
	if out := sameThroughDatabase(t, e, "--brief", brief, "--until", "2026-10-31 11:00"); !strings.Contains(out, "Важный контекст агента") {
		t.Errorf("no agent line:\n%s", out)
	}
}
