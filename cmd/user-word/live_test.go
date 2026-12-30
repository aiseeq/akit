package main

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/internal/dbtest"
)

// Настоящий сервер: каждый запрос user-word к базе он выполняет, и ответ через базу тот же, что через файлы.
func TestLiveSameAsFiles(t *testing.T) {
	base := dbtest.Live(t)
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	// Дни недавние: ответы агента старше срока хранения из событий уходят.
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -6)
	at := func(days, hour, minute int) string {
		return day.AddDate(0, 0, days).Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute).Format("2006-01-02T15:04:05.000Z")
	}
	p := writeTranscript(t, e.home, "-home-x-proj", "live-main",
		agent(at(0, 23, 50), "Накануне: какой кэш оставить?"),
		human(at(1, 0, 1), "Оставь кэш сборки"),
		agent(at(1, 10, 0), "Удалить ветку feature-x?"),
		human(at(1, 10, 1), "да, удали ветку"),
		humanWithImage(at(1, 10, 2), "глянь ёлку на снимке"),
		ask(at(1, 10, 3), "q1"),
		answer(at(1, 10, 4), "q1", "Что с релизом?", "ок\nсобери \"релиз\"\tсейчас"),
		agent(at(1, 9, 30), "Поздняя запись с более ранним временем."),
		human(at(1, 10, 6), `путь C:\new\table и 'кавычки'`))
	other := writeTranscript(t, e.home, "-home-x-other", "live-other",
		human(at(1, 11, 0), "когда соберёшь"), human(at(1, 11, 1), "Да"), agent(at(1, 11, 2), "Собрал."), human(at(3, 9, 0), "Ёлку убери"))
	grown := writeTranscript(t, e.home, "-home-x-proj", "live-grown", human(at(1, 12, 0), "первая до загрузки"))
	// О записях этого дня знает только brief_record_days: слов пользователя в транскрипте нет, --brief его не читает.
	quiet := writeTranscript(t, e.home, "-home-x-other", "live-quiet", agent(at(4, 9, 0), "Ночная сборка прошла."))
	for _, path := range []string{p, other, grown, quiet} { // --brief по файлам не читает транскрипт, изменённый раньше дня цитаты
		if err := os.Chtimes(path, time.Time{}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	feed := dbtest.NewLoader(t, base, e.home)
	feed.RunForTools(t)
	same := func(args ...string) string {
		t.Helper()
		return sameThrough(t, e, func() { t.Setenv("TL_BACKEND", "db") }, args...)
	}
	date := func(days int) string { return day.AddDate(0, 0, days).Format("02.01") }
	brief := writeBrief(t, t.TempDir(), "Кэш (пользователь "+date(1)+": «оставь кэш сборки»).\n\n"+
		"Релиз (пользователь "+date(1)+": «собери \"релиз\"»).\n\n"+
		"Ёлка (пользователь "+date(3)+": «ёлку убери»).\n\n"+
		"Нет такого (пользователь "+date(1)+": «этого никто не говорил»).\n\n"+
		"День без записей (пользователь "+date(2)+": «тишина весь день»).\n\n"+
		"День без слов пользователя (пользователь "+date(4)+": «и этого не говорил»).\n")
	checkBrief := func() string {
		t.Helper()
		return same("--brief", brief, "--until", day.AddDate(0, 0, 4).Format(time.DateOnly)+" 11:00")
	}
	mustHave(t, "цитаты", checkBrief(), "found", "not found", "Накануне: какой кэш оставить?", "Ёлку убери", "Что с релизом?",
		"no transcript records on marker day", date(4)+": «и этого не говорил» — no matching user line on marker day")

	f, err := os.OpenFile(grown, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(f, human(at(1, 12, 1), "вторая после загрузки")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	mustHave(t, "реплика", same(p, "удали ветку", "30"), "да, удали ветку", "Удалить ветку feature-x?")
	mustHave(t, "ответ в окне", same(p, "релиз", "30"), "релиз", "Что с релизом?")
	mustHave(t, "дописанное", same(grown, "после загрузки", "30"), "вторая после загрузки")
	since := day.AddDate(0, 0, 2).Format(time.DateOnly)
	for _, search := range []struct{ word, want string }{{"да", "да, удали ветку"}, {"ёлку", "глянь ёлку"}, {`C:\new`, `C:\new\table`}, {"'кавычки'", "'кавычки'"},
		{`"релиз"`, "релиз"}, {"до загрузки", "первая до загрузки"}, {"после загрузки", "вторая после загрузки"}} {
		mustHave(t, "поиск "+search.word, same("--search", search.word), search.want)
		same("--search", search.word, "--since", since)
		same("--search", search.word, "--project", "other")
	}
	mustHave(t, "поиск с дня", same("--search", "ёлку", "--since", since), "Ёлку убери")

	mustHave(t, "цитаты после дописывания", checkBrief(), "Ёлку убери")
	feed.CheckQueries(t, "user-word", map[string]string{"lines": "", "search": "", "brief_candidates": "", "brief_record_days": "", "brief_lines": "",
		"raw": "(file_id, line) IN"}) // под именем raw идёт и чтение транскрипта целиком
}
