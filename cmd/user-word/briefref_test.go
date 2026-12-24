package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	refSession = "1a2b3c4d-0000-4000-8000-000000000001"
	refOther   = "2b3c4d5e-0000-4000-8000-000000000002"
	refUntil   = "2026-10-31 12:00"
)

// refTalk — транскрипт refSession: 1 — вопрос агента, 2 — ответ пользователя, 4 — ответ в окне вопроса, 5 — реплика, в
// которую пользователь вставил вопрос агента, 6 — запись без слов.
func refTalk(t *testing.T, e env) string {
	t.Helper()
	return writeTranscript(t, e.home, "-home-x-proj", refSession,
		agent("2026-10-31T09:00:00Z", "Удалить старую копию индекса?"),
		human("2026-10-31T09:01:00Z", "Удали, но новую оставь"),
		ask("2026-10-31T09:02:00Z", "q1"),
		answer("2026-10-31T09:03:00Z", "q1", "Какой кэш оставить?", "только кэш сборки"),
		human("2026-10-31T09:04:00Z", "> Удалить старую копию индекса?\nда, сегодня же"),
		`{"type":"file-history-snapshot","timestamp":"2026-10-31T09:05:00Z"}`)
}

// runRef — ответ на бриф text по файлам; через базу он тот же.
func runRef(t *testing.T, e env, text string, args ...string) (int, string) {
	t.Helper()
	args = append([]string{"--brief", writeBrief(t, t.TempDir(), text), "--until", refUntil}, args...)
	t.Setenv("TL_BACKEND", "files")
	code, out, errOut := runUW(t, e, args...)
	t.Setenv("TL_BACKEND", "")
	fakeCorpusDB(t, e)
	defer func() { activeWordDB = nil }()
	codeDB, outDB, errDB := runUW(t, e, args...)
	if codeDB != code || outDB != out || withoutFreshness(errDB) != errOut {
		t.Errorf("files code %d, database code %d\n--- files:\n%s%s--- database:\n%s%s", code, codeDB, out, errOut, outDB, errDB)
	}
	return code, out + errOut
}

func TestBriefRef(t *testing.T) {
	const none = "no user words in "
	for name, c := range map[string]struct {
		text  string
		count string // --count
		code  int
		want  []string
		lack  []string
	}{
		"found": {"Слова пользователя: «Удали, но новую оставь» (tl 1a2b3c4d:2).", "1", 0,
			[]string{"== 1. «Удали, но новую оставь» (tl 1a2b3c4d:2)", "Удалить старую копию индекса?", "--- user 31.10 09:01:00:\nУдали, но новую оставь", "1 user words: 1 found"}, nil},
		"not named":            {"Решено: «новую оставь» (`tl 1a2b3c4d:2`).", "1", 0, []string{"1 found"}, nil},
		"date after quote":     {"Решено: «новую оставь» (31.10 09:01, tl 1a2b3c4d:2).", "1", 0, []string{"1 found"}, nil},
		"marker after quote":   {"Решено: «новую оставь» (пользователь 31.10 09:01, tl 1a2b3c4d:2).", "1", 0, []string{"1 user words: 1 found"}, []string{"no «quote»"}},
		"date and prose":       {"Пользователь 31.10 09:01 решил так: ничего лишнего, «новую оставь» (tl 1a2b3c4d:2).", "1", 0, []string{"1 user words: 1 found"}, nil},
		"reference first":      {"Слово пользователя (tl 1a2b3c4d:2), дословно: «новую оставь».", "1", 0, []string{"1 found"}, nil},
		"no parentheses":       {"- 31.10 09:01, tl 1a2b3c4d:2: «новую оставь»\n- 31.10 09:03, tl 1a2b3c4d:4: «кэш сборки»", "2", 0, []string{"2 found"}, nil},
		"dash before quote":    {"Раньше: 31.10, tl 1a2b3c4d:2 — «новую оставь»; 31.10, tl 1a2b3c4d:4 — «кэш сборки»; 31.10, tl 1a2b3c4d:5 — без цитаты.", "2", 0, []string{"2 found"}, nil},
		"agent's proposal":     {"Слово пользователя: «Удали» (tl 1a2b3c4d:2) — в ответ на предложение лида (tl 1a2b3c4d:1): «Удалить старую копию индекса».", "2", 0, []string{"1 user words: 1 found"}, nil},
		"option answered":      {"Слово пользователя: «сегодня же» на вариант «Удалить копию» (tl 1a2b3c4d:5).", "1", 0, []string{"== 1. «сегодня же»", "1 found"}, nil},
		"topic":                {"Пользователь спрашивал о «старую копию индекса» (tl 1a2b3c4d:1).", "1", 0, []string{none}, nil},
		"name of a section":    {"Основание — ответ пользователя (тикет, «Основание», tl 1a2b3c4d:2).", "0", 0, []string{none}, nil},
		"second reference":     {"Слова пользователя: «сегодня же» (tl 1a2b3c4d:2, 1a2b3c4d:5).", "1", 0, []string{"== 1. «сегодня же» (tl 1a2b3c4d:2, 1a2b3c4d:5)", "--- user 31.10 09:04:00", "1 found"}, nil},
		"words of two lines":   {"Слова пользователя: «новую оставь … кэш сборки … сегодня же» (tl 1a2b3c4d:2, 1a2b3c4d:4, 1a2b3c4d:5).", "1", 0, []string{"--- user 31.10 09:01:00", "1 found"}, nil},
		"in none of the lines": {"Слова пользователя: «оставь старую» (tl 1a2b3c4d:2, 1a2b3c4d:5).", "1", 1, []string{"tl 1a2b3c4d:2: the user's line has no such words", "1 not found"}, nil},
		"time is no session":   {"Слова пользователя: «новую оставь» (tl 1a2b3c4d:2, 14:20).", "1", 0, []string{"== 1. «новую оставь» (tl 1a2b3c4d:2)"}, []string{"14:20"}},
		"across two lines":     {"Слова пользователя: «новую оставь только кэш сборки» (tl 1a2b3c4d:2, 1a2b3c4d:4).", "1", 1, []string{"1 not found"}, nil},
		"across a range":       {"Слова пользователя: «новую оставь только кэш сборки» (tl 1a2b3c4d:2-4).", "1", 1, []string{"1 not found"}, nil},
		"a part across lines":  {"Слова пользователя: «Удали … новую оставь только … сборки» (tl 1a2b3c4d:2-4).", "1", 1, []string{"1 not found"}, nil},
		"answered, verb":       {"Пользователь на вопрос лида ответил «новую оставь» (tl 1a2b3c4d:2).", "1", 0, []string{"1 found"}, nil},
		"answered, user said":  {"На предложение лида пользователь сказал «новую оставь» (tl 1a2b3c4d:2).", "1", 0, []string{"1 found"}, nil},
		"answered, dash":       {"На предложение лида (пусть просит сам) — «новую оставь» (`tl 1a2b3c4d:2`).", "1", 0, []string{"1 found"}, nil},
		"answered, user:":      {"На вопрос лида пользователь: «новую оставь» (tl 1a2b3c4d:2).", "1", 0, []string{"1 found"}, nil},
		"answered, invented":   {"На предложение лида (удалить индекс) — «выкатывай сегодня» (tl 1a2b3c4d:2).", "1", 1, []string{"1 not found"}, nil},
		"answered, agent":      {"Пользователь на вопрос лида ответил «Удалить старую копию» (tl 1a2b3c4d:1).", "1", 1, []string{"not the user's words: the words of the agent"}, nil},
		"dash, then answered":  {"На вопрос лида — «Удалить старую копию» — ответил «новую оставь» (tl 1a2b3c4d:2).", "1", 0, []string{"== 1. «новую оставь»", "1 found"}, nil},
		"answer to a point":    {"Слово автора (tl 1a2b3c4d:2): «новую оставь» — ответ на вопрос (tl 1a2b3c4d:1), дословно: «Удалить старую копию».", "2", 0, []string{"1 found", "1 quote with a tl reference not checked"}, nil},
		"prose before quote":   {"Слова автора:\n- 31.10 (tl 1a2b3c4d:2): выкатить, «но новую оставь».", "1", 0, []string{"1 found"}, []string{"not checked"}},
		"quote in brackets":    {"Пользователь разрешил: 31.10, `tl 1a2b3c4d:2` («Удали, но новую оставь»), посмотри и соседние.", "1", 0, []string{"1 found"}, nil},
		"about, then quote":    {"Слова пользователя:\n- 31.10, tl 1a2b3c4d:2, о копии другого проекта, цель та же: «новую оставь».", "1", 0, []string{"1 found"}, nil},
		"clock after ref":      {"## Слово пользователя (дословно, лиду, 31.10) tl 1a2b3c4d:2 (09:01:00):\n«новую оставь»", "1", 0, []string{"1 found"}, nil},
		"agent in brackets":    {"Слова пользователя:\n- (tl 1a2b3c4d:2), на первые идеи (лёгкий мастер, чтение разом): «новую оставь».", "1", 0, []string{"1 found"}, nil},
		"on a line, answer":    {"Слово пользователя:\n- 31.10 09:01:00 (tl 1a2b3c4d:2), на строку «Удалить старую копию?»: «новую оставь».", "1", 0, []string{"== 1. «новую оставь»", "1 found"}, []string{"not checked"}},
		"on a quote, dash":     {"Слово пользователя: 31.10 09:01, tl 1a2b3c4d:2: на «Удалить копию» — «новую оставь».", "1", 0, []string{"== 1. «новую оставь»", "1 found"}, nil},
		"on a draft, answer":   {"Слово пользователя:\n- (tl 1a2b3c4d:2), в ответ на черновик «Удалить копию»: «выкатывай сегодня».", "1", 1, []string{"== 1. «выкатывай сегодня»", "1 not found"}, nil},
		"card and answer":      {"Слово пользователя (tl 1a2b3c4d:2), ответ на карточку «78. Удалить копию?» — «новую оставь».", "1", 0, []string{"«новую оставь»", "1 found"}, nil},
		"word for a step":      {"Слово пользователя: «сегодня же» на удаление копии (tl 1a2b3c4d:5).", "1", 0, []string{"1 found"}, nil},
		"date, then brackets":  {"Мера сменена по ответу «сегодня же» 31.10 09:04 (`tl 1a2b3c4d:5`, правка).", "1", 0, []string{"1 found"}, nil},
		"dates in a list":      {"Слова пользователя:\n31.10 (tl 1a2b3c4d:2): «новую оставь».\n31.10 09:04 (tl 1a2b3c4d:5): «сегодня же» 31.10 (tl 1a2b3c4d:4): «кэш сборки».", "3", 0, []string{"3 found"}, nil},
		"json beside":          {"[{\"text\": \"раз\"}], [\"tl 1a2b3c4d:2\"], \"}], tl 1a2b3c4d:2", "0", 0, []string{none}, nil},
		"other's reference":    {"Слова автора: 31.10 «новую оставь»; 31.10 (tl 1a2b3c4d:5) — чинить прежде всего разделением.", "0", 0, []string{none}, []string{"not checked"}},
		"word of the author":   {"Слово автора 31.10 09:00 (tl 1a2b3c4d:1), дословно: «Удалить старую копию индекса».", "1", 1, []string{"not the user's words: the words of the agent"}, nil},
		"author of a letter":   {"Слова автора письма: «Удалить старую копию индекса» (tl 1a2b3c4d:1).", "1", 0, []string{none}, nil},
		"wording of the user":  {"Формулировка пользователя: «Удалить старую копию индекса» (tl 1a2b3c4d:1).", "1", 1, []string{"1 not found"}, nil},
		"goal of the user":     {"Цель пользователя — «Удалить старую копию индекса» (tl 1a2b3c4d:1).", "1", 1, []string{"1 not found"}, nil},
		"skipped, the agent's": {"# Бриф\n\nЛид предложил: «Удалить старую копию» (tl 1a2b3c4d:1).", "1", 0, []string{none, "1 quote with a tl reference not checked, line 3 of the brief\n"}, nil},
		"skipped, no place":    {"Строка «новую оставь» разобрана в tl 1a2b3c4d:2.\nА «кэш сборки» разобран в tl 1a2b3c4d:4.", "0", 0, []string{none, "2 quotes with a tl reference not checked, lines 1, 2 of the brief\n"}, nil},
		"skipped, question":    {"На вопрос лида «Удалить старую копию?» (tl 1a2b3c4d:1) ответа нет.", "0", 0, []string{none, "1 quote with a tl reference not checked, line 1 of"}, nil},
		"skipped beside found": {"Лид: «Удалить старую копию» (tl 1a2b3c4d:1). Пользователь: «новую оставь» (tl 1a2b3c4d:2).", "2", 0, []string{"1 found", "1 quote with a tl reference not checked, line 1 of"}, nil},
		"nothing skipped":      {"Пользователь 31.10: «новую оставь» (tl 1a2b3c4d:2). Разбор: tl 1a2b3c4d:4.", "1", 0, []string{"1 found"}, []string{"not checked"}},
		"range with dots":      {"Слова пользователя: «сегодня же» (tl 1a2b3c4d:3..5).", "1", 0, []string{"1 found"}, nil},
		"lines with a space":   {"Слова пользователя: «сегодня же» (tl 1a2b3c4d:2, 5).", "1", 0, []string{"== 1. «сегодня же» (tl 1a2b3c4d:2, 1a2b3c4d:5)", "1 found"}, nil},
		"number is no line":    {"Слова пользователя: «новую оставь» (tl 1a2b3c4d:2, 4 раза; 31.10).", "1", 0, []string{"== 1. «новую оставь» (tl 1a2b3c4d:2)", "1 found"}, []string{"d:4"}},
		"three dots":           {"Слова пользователя: «Удали... оставь» (tl 1a2b3c4d:2).", "1", 0, []string{"1 found"}, nil},
		"only dots":            {"Слова пользователя: «...» (tl 1a2b3c4d:2).", "1", 1, []string{"empty quote"}, nil},
		"low quotes":           {"Слова пользователя: „новую оставь“ (tl 1a2b3c4d:2).", "1", 0, []string{"== 1. „новую оставь“ (tl 1a2b3c4d:2)", "1 found"}, nil},
		"straight quotes":      {"Слова пользователя (tl 1a2b3c4d:2): \"новую оставь\".", "1", 0, []string{"== 1. \"новую оставь\" (tl 1a2b3c4d:2)", "1 found"}, nil},
		"straight, invented":   {"Слово \"нет\" пользователя: \"выкатывай сегодня\" (31.10, tl 1a2b3c4d:2).", "1", 1, []string{"1 not found"}, nil},
		"name in the brackets": {"Слова пользователя: «новую оставь» (окно \"Кэш\", tl 1a2b3c4d:2).", "1", 0, []string{"== 1. «новую оставь»", "1 found"}, []string{"not checked"}},
		"id: and a full id":    {"Решено: «новую оставь» — tl id:" + refSession + ":2.", "1", 0, []string{"1 found"}, nil},
		"two quotes":           {"Решено: «Удали», «новую оставь» (tl 1a2b3c4d:2).", "2", 0, []string{"2 found"}, nil},
		"two lines":            {"Решено: «сегодня же» (tl 1a2b3c4d:2, :5).", "1", 0, []string{"1 found"}, nil},
		"range":                {"Решено: «сегодня же» (tl 1a2b3c4d:2-5).", "1", 0, []string{"1 found"}, nil},
		"omission":             {"Решено: «Удали […] оставь» (tl 1a2b3c4d:2).", "1", 0, []string{"1 found"}, nil},
		"dialog answer":        {"Слова пользователя: «только кэш сборки» (tl 1a2b3c4d:4).", "1", 0, []string{"1 found"}, nil},
		"no such words":        {"Решено: «оставь старую» (tl 1a2b3c4d:2).", "1", 1, []string{"not found: «оставь старую» (tl 1a2b3c4d:2) — tl 1a2b3c4d:2: the user's line has no such words"}, nil},
		"agent named":          {"Слова пользователя: «старую копию индекса» (tl 1a2b3c4d:1).", "1", 1, []string{"tl 1a2b3c4d:1: not the user's words: the words of the agent"}, nil},
		"agent named above":    {"## Слова пользователя\n\n- «старую копию индекса» (tl 1a2b3c4d:1)\n", "1", 1, []string{"the words of the agent"}, nil},
		"agent named after":    {"«старую копию индекса» (пользователь, tl 1a2b3c4d:1).", "1", 1, []string{"the words of the agent"}, nil},
		"agent":                {"Лид написал пользователю: «старую копию индекса» (tl 1a2b3c4d:1).", "1", 0, []string{none}, []string{"== "}},
		"agent and user":       {"Лид: «старую копию индекса» (tl 1a2b3c4d:1), решено: «новую оставь» (tl 1a2b3c4d:2).", "2", 0, []string{"== 1. «новую", "1 user words: 1 found"}, nil},
		"dialog question":      {"Слова пользователя: «Какой кэш оставить?» (tl 1a2b3c4d:4).", "1", 1, []string{"the question of the dialog, not the answer"}, nil},
		"question, not named":  {"В окне было «Какой кэш оставить?» (tl 1a2b3c4d:4).", "1", 0, []string{none}, nil},
		"no such line":         {"Решено: «новую оставь» (tl 1a2b3c4d:99).", "1", 1, []string{"tl 1a2b3c4d:99: no words at this line"}, nil},
		"no words at line":     {"Решено: «новую оставь» (tl 1a2b3c4d:6).", "1", 1, []string{"no words at this line"}, nil},
		"no such session":      {"Решено: «новую оставь» (tl 9f9f9f9f:2).", "1", 1, []string{"tl 9f9f9f9f:2: "}, nil},
		"empty quote":          {"Решено: «…» (tl 1a2b3c4d:2).", "1", 1, []string{"empty quote"}, nil},
		"another place":        {"Слово «индекс» значит указатель (раньше — tl 1a2b3c4d:2).", "0", 0, []string{none}, nil},
		"far quote":            {"Слово «индекс» значит указатель. Проверено по tl 1a2b3c4d:2.", "0", 0, []string{none}, nil},

		"question first":        {"Вопрос лида: «Удалить старую копию индекса?»; пользователь ответил: «Удали» (tl 1a2b3c4d:2).", "1", 0, []string{"1 user words: 1 found"}, nil},
		"on question answered":  {"Пользователь на вопрос «Удалить старую копию индекса?» ответил «да, сегодня же» (tl 1a2b3c4d:5).", "1", 0, []string{"== 1. «да, сегодня же»", "1 user words: 1 found"}, nil},
		"answered on question":  {"Пользователь ответил «да, сегодня же» на вопрос «Удалить старую копию индекса?» (tl 1a2b3c4d:5).", "1", 0, []string{"== 1. «да, сегодня же»", "1 user words: 1 found"}, nil},
		"dialog first":          {"Вопрос лида: «Какой кэш оставить?»; пользователь: «только кэш сборки» (tl 1a2b3c4d:4).", "1", 0, []string{"1 user words: 1 found"}, nil},
		"dialog on question":    {"На вопрос «Какой кэш оставить?» ответил «только кэш сборки» (tl 1a2b3c4d:4).", "1", 0, []string{"1 user words: 1 found"}, nil},
		"dialog answered":       {"Ответил «только кэш сборки» на вопрос «Какой кэш оставить?» (tl 1a2b3c4d:4).", "1", 0, []string{"1 user words: 1 found"}, nil},
		"reference at question": {"На вопрос «Какой кэш оставить?» (tl 1a2b3c4d:4) пользователь ответил: «только кэш сборки».", "1", 0, []string{"== 1. «только", "1 found"}, nil},
		"question's own line":   {"На вопрос «Удалить старую копию индекса?» (tl 1a2b3c4d:1) пользователь ответил: «Удали».", "1", 0, []string{none}, nil},
		"answer to a question":  {"Ответ пользователя на вопрос о кэше (tl 1a2b3c4d:4): «только кэш сборки».", "1", 0, []string{"1 found"}, nil},
		"question of the user":  {"Вопрос пользователя: «новую оставь» (tl 1a2b3c4d:2).", "1", 0, []string{"1 found"}, nil},

		"dated":            {"Слова пользователя 31.10 09:01 (tl 1a2b3c4d:2): «Удали, но новую оставь».", "1", 0, []string{"== 1. пользователя 31.10 09:01 (tl 1a2b3c4d:2): «Удали", "1 user words: 1 found"}, nil},
		"dated, reference": {"Пользователь 31.10 09:01: «Удали, но новую оставь» (tl 1a2b3c4d:2).", "1", 0, []string{"1 user words: 1 found"}, nil},
		"dated answer":     {"На вопрос «Удалить старую копию индекса?» (tl 1a2b3c4d:5) пользователь 31.10 09:04 ответил: «да, сегодня же».", "1", 0, []string{"1 user words: 1 found"}, nil},
		"dated on question": {"Пользователь 31.10 09:04 на вопрос «Удалить старую копию индекса?» ответил «да, сегодня же» (tl 1a2b3c4d:5).", "1", 0,
			[]string{"--- agent message with question", "1 user words: 1 found"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			e := testEnv(t)
			refTalk(t, e)
			code, out := runRef(t, e, c.text)
			if code != c.code {
				t.Errorf("code %d, want %d", code, c.code)
			}
			mustHave(t, "ответ", out, c.want...)
			mustLack(t, "ответ", out, c.lack...)
			codeCount, count := runRef(t, e, c.text, "--count")
			if want := map[bool]int{true: 1}[c.count == "0"]; strings.TrimSpace(count) != c.count || codeCount != want {
				t.Errorf("--count %q, code %d; want %s, %d", count, codeCount, c.count, want)
			}
		})
	}
}

// --count транскриптов не читает: их папки может и не быть.
func TestBriefRefCountReadsNoTranscripts(t *testing.T) {
	e := testEnv(t)
	p := refTalk(t, e)
	old := openTranscript
	openTranscript = func(string) (*os.File, error) { t.Error("transcript opened"); return nil, fs.ErrPermission }
	t.Cleanup(func() { openTranscript = old })
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TL_BACKEND", "files")
	code, out := briefRun(t, e, writeBrief(t, t.TempDir(), "Решено: «новую оставь» (tl 1a2b3c4d:2)."), "--count")
	if code != 0 || out != "1\n" {
		t.Errorf("code %d, %q", code, out)
	}
}

// У суб-агента и Codex в роли пользователя говорит агент, который их запустил.
func TestBriefRefOfAnAgentsTalk(t *testing.T) {
	e := testEnv(t)
	refTalk(t, e)
	write := func(p string, lines ...string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(e.home, ".claude", "projects", "-home-x-proj", refSession, "subagents", "agent-abcdef123456.jsonl"),
		human("2026-10-31T09:00:00Z", "проверь индекс"))
	write(filepath.Join(e.home, ".codex", "sessions", "2026", "10", "31", "rollout-2026-10-31T09-00-00-"+refOther+".jsonl"),
		`{"timestamp":"2026-10-31T09:00:00Z","type":"session_meta","payload":{"id":"`+refOther+`"}}`,
		`{"timestamp":"2026-10-31T09:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"проверь индекс"}}`)
	for ref, whose := range map[string]string{"abcdef123456:1": "a transcript of a sub-agent", "2b3c4d5e:2": "a Codex transcript"} {
		code, out := runRef(t, e, "Слова пользователя: «проверь индекс» (tl "+ref+").")
		if code != 1 {
			t.Errorf("%s: code %d", ref, code)
		}
		mustHave(t, ref, out, "not found: ", "tl "+ref+": not the user's words: "+whose)
		if code, out = runRef(t, e, "Задание: «проверь индекс» (tl "+ref+")."); code != 0 {
			t.Errorf("%s, not named: code %d", ref, code)
		}
		mustHave(t, ref, out, "no user words in ")
	}
}

// Реплика транскрипта, которого на диске уже нет, находится в базе; базы нет — ошибка, а не «не найдено».
func TestBriefRefGoneFromDisk(t *testing.T) {
	e := testEnv(t)
	p := refTalk(t, e)
	b := writeBrief(t, t.TempDir(), "Слова пользователя: «новую оставь» (tl 1a2b3c4d:2), «кэш сборки» (tl 1a2b3c4d:4).")
	t.Setenv("TL_BACKEND", "files")
	_, want, _ := runUW(t, e, "--brief", b, "--until", refUntil)
	t.Setenv("TL_BACKEND", "")
	fakeCorpusDB(t, e)
	defer func() { activeWordDB = nil }()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runUW(t, e, "--brief", b, "--until", refUntil)
	if code != 0 || out != want {
		t.Errorf("code %d\n%s--- want:\n%s", code, out, want)
	}
	mustHave(t, "ответ", out, "2 found")

	fakeDB(t, func(string, map[string]string) string { return "broken\n" })
	code, out, errOut := runUW(t, e, "--brief", b, "--until", refUntil)
	if code != exitUsage || strings.Contains(out, "not found") {
		t.Errorf("a failed database: code %d\n%s%s", code, out, errOut)
	}
}

// Строки, которых в базе нет, берутся с диска: сказанные после загрузки, переписанного и ещё не загруженного файла.
func TestBriefRefNotLoaded(t *testing.T) {
	e := testEnv(t)
	p := refTalk(t, e)
	t.Setenv("TL_BACKEND", "")
	fakeCorpusDB(t, e)
	defer func() { activeWordDB = nil }()
	appendLines(t, p, dayNoon, human("2026-10-31T09:06:00Z", "и проверь после загрузки"))
	writeTranscript(t, e.home, "-home-x-proj", refOther, human("2026-10-31T09:07:00Z", "новая сессия"))
	code, out := briefRun(t, e, writeBrief(t, t.TempDir(), "Решено: «проверь после загрузки» (tl 1a2b3c4d:7), «новая сессия» (tl 2b3c4d5e:1)."), "--until", refUntil)
	if code != 0 {
		t.Errorf("code %d", code)
	}
	mustHave(t, "ответ", out, "2 found")

	rewrite(t, p, agent("2026-10-31T09:00:00Z", strings.Repeat("другое начало ", 100)), human("2026-10-31T09:01:00Z", "другие слова"))
	code, out = briefRun(t, e, writeBrief(t, t.TempDir(), "Решено: «другие слова» (tl 1a2b3c4d:2)."), "--until", refUntil)
	if code != 0 {
		t.Errorf("a rewritten transcript: code %d", code)
	}
	mustHave(t, "ответ", out, "1 found")
}

func TestBriefRefAfterBrief(t *testing.T) {
	e := testEnv(t)
	refTalk(t, e)
	t.Setenv("TL_BACKEND", "files")
	code, out := briefRun(t, e, writeBrief(t, t.TempDir(), "Решено: «новую оставь» (tl 1a2b3c4d:2)."), "--until", "2026-10-31 09:00")
	if code != 1 {
		t.Errorf("code %d", code)
	}
	mustHave(t, "ответ", out, "the line is later than the brief time")
}

// Нечитаемый транскрипт — ошибка чтения, а не «не найдено».
func TestBriefRefUnreadable(t *testing.T) {
	e := testEnv(t)
	p := refTalk(t, e)
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(p); !errors.Is(err, fs.ErrPermission) {
		t.Skip("the file is readable without permissions")
	}
	t.Setenv("TL_BACKEND", "files")
	code, out := briefRun(t, e, writeBrief(t, t.TempDir(), "Решено: «новую оставь» (tl 1a2b3c4d:2)."), "--until", refUntil)
	if code != exitUsage {
		t.Errorf("code %d\n%s", code, out)
	}
}

// Ответ утилиты, вставленный в бриф целиком, даёт тот же ответ: заголовок с одной ссылкой, с двумя и с диапазоном.
func TestBriefRefRoundTrip(t *testing.T) {
	e := testEnv(t)
	refTalk(t, e)
	for name, text := range map[string]string{
		"one":      "«новую оставь» (tl 1a2b3c4d:2)",
		"dialog":   "«кэш сборки» (tl 1a2b3c4d:4)",
		"two":      "«сегодня же» (tl 1a2b3c4d:2 и :5)",
		"range":    "«кэш сборки» (tl id:1a2b3c4d:2-5)",
		"dots":     "«сегодня же» (tl 1a2b3c4d:4..5)",
		"straight": "\"новую ... оставь\" (tl 1a2b3c4d:2)",
		"low":      "„новую оставь“ (tl 1a2b3c4d:2, 4)",
		"together": "«новую оставь … сегодня же» (tl 1a2b3c4d:2, tl 1a2b3c4d:5)",
	} {
		for _, said := range []string{"Слова пользователя: ", "Решено: "} {
			code, first := runRef(t, e, said+text+".")
			mustHave(t, name, first, "== 1. ", "1 user words: 1 found")
			codeAgain, again := runRef(t, e, first)
			if code != 0 || codeAgain != 0 || again != first {
				t.Errorf("%s: code %d, then %d\n--- first:\n%s--- again:\n%s", name, code, codeAgain, first, again)
			}
		}
	}
}

// Контекст реплики один и тот же по событиям базы и по строкам: ответ агента перед ней, хотя между ними была другая
// реплика, и поздние реплики — 20, об остальных сказано, сколько их.
func TestBriefRefContext(t *testing.T) {
	e := testEnv(t)
	lines := []string{agent("2026-10-31T09:00:00Z", "Удалить копию?"), human("2026-10-31T09:01:00Z", "сейчас"), human("2026-10-31T09:01:30Z", "удали копию"),
		ask("2026-10-31T09:02:00Z", "q1"), answer("2026-10-31T09:03:00Z", "q1", "Какой кэш?", "кэш сборки")}
	for i := range 30 {
		lines = append(lines, human(fmt.Sprintf("2026-10-31T10:%02d:00Z", i), fmt.Sprintf("позже %d", i)))
	}
	p := writeTranscript(t, e.home, "-home-x-proj", refSession, lines...)
	for quote, want := range map[string]string{"«удали копию» (tl 1a2b3c4d:3)": "--- 11 more user lines", "«кэш сборки» (tl 1a2b3c4d:5)": "--- 10 more user lines"} {
		b := writeBrief(t, t.TempDir(), "Решено: "+quote+".")
		_, queries := sameAfter(t, e, nil, nil, "--brief", b, "--until", refUntil)
		if queries["user-word:raw_offsets"] != 0 {
			t.Errorf("%s: the raw lines were read though the events are whole: %v", quote, queries)
		}
		out, _ := sameAfter(t, e, func(c *fakeCorpus) { c.evLines[p] = 0 }, nil, "--brief", b, "--until", refUntil)
		mustHave(t, quote, out, "1 found", "Удалить копию?", want)
	}
}
