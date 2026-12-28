package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// unmarked — прежние ответы без пометки и без слов о том, что вопроса нет: для тестов отбора, порядка и ссылок.
func unmarked(lines []string) []string {
	bare := make([]string, 0, len(lines))
	for _, l := range lines {
		l = strings.Replace(l, " ["+notPermission+"]", "", 1)
		l = strings.TrimSuffix(strings.TrimSuffix(l, " ← "+noQuestion), " ← "+unknownQuestion)
		if text := strings.TrimSpace(l); text != noQuestion && text != unknownQuestion {
			bare = append(bare, l)
		}
	}
	return bare
}

// searchLikeCommand — ответ команды prior с этими аргументами на папку home.
func searchLikeCommand(t *testing.T, home string, args ...string) string {
	t.Helper()
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	words, full, err := parseArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	q, err := newQuery(words)
	if err != nil {
		t.Fatal(err)
	}
	if full {
		q.show = fullLimits
	}
	var out bytes.Buffer
	run(q, home, &out)
	return out.String()
}

// Действующее правило стоит первым, прежний ответ виден вместе с вопросом агента и пометкой, что действия он не
// разрешает, а поручение того случая не показано ни из указателя, ни из журнала.
func TestPastReplyIsNotPermission(t *testing.T) {
	home := t.TempDir()
	const session = "1234abcd-0000-0000-0000-000000000001"
	write(t, filepath.Join(home, ".claude/CLAUDE.md"), "- маячок включай только по слову пользователя\n")
	write(t, filepath.Join(home, ".claude/said.tsv"), saidHead+
		"2026-10-09T11:00:05+02:00\t"+session+"\tmain\t~\t~\tdecision\tмаячок цвет\tсиний\t1234abcd:40\t\n"+
		"2026-10-09T12:00:05+02:00\t"+session+"\tmain\t~\t~\tpromise\tмаячок\tна все выкатки маячок дай\t1234abcd:50\t\n"+
		"2026-10-09T13:00:05+02:00\t"+session+"\tmain\t~\t~\tdecision\tмаячок звук\tда, включи маячок\t1234abcd:60\t\n")
	write(t, filepath.Join(home, ".claude/user-replies.md"),
		"### 2026-10-09T09:00:05.25Z (09.10 11:00 CEST) · ~/x · claude "+session+
			"\nв ответ на: "+strings.Repeat("Долгий отчёт о работе. ", 20)+"Каким цветом светить? Жду ответа.\nсиний\n\n"+
			"### 2026-10-09T10:00:05.5Z (09.10 12:00 CEST) · ~/x · claude "+session+"\nв ответ на: Готово.\nна все выкатки маячок дай\n\n"+
			"### 2026-10-09T11:00:05Z (09.10 13:00 CEST) · ~/x · claude "+session+"\nда, включи маячок\n")
	for _, args := range [][]string{{"маячок"}, {"--full", "маячок"}} {
		out := searchLikeCommand(t, home, args...)
		if first := strings.TrimSpace(out); !strings.HasPrefix(first, "== инструкции") {
			t.Errorf("%q: первым стоит не раздел инструкций:\n%s", args, out)
		}
		if strings.Contains(out, "на все выкатки") {
			t.Errorf("%q: показано поручение прошлого случая:\n%s", args, out)
		}
		said := strings.Join(sectionOf(out, "сказанное"), "\n")
		if !strings.Contains(said, "синий") || !strings.Contains(said, "Каким цветом светить?") {
			t.Errorf("%q: ответ без вопроса:\n%s", args, said)
		}
		if !strings.Contains(said, noQuestion) {
			t.Errorf("%q: не сказано, что вопроса не было:\n%s", args, said)
		}
		if got := strings.Count(said, notPermission); got != 2 {
			t.Errorf("%q: пометка стоит у %d ответов из 2:\n%s", args, got, said)
		}
		if !strings.Contains(said, "поручений прошлых случаев не показано: 1") {
			t.Errorf("%q: о пропущенном поручении не сказано:\n%s", args, said)
		}
	}
}

// Ответ найден только в журнале реплик: у него те же вопрос и пометка.
func TestPastReplyFromJournal(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".claude/user-replies.md"),
		"### 2026-10-09T09:00:05Z · ~/x\nв ответ на: "+strings.Repeat("Отчёт. ", 60)+"Какой порт взять?\nпорт 8080\n\n"+
			"### 2026-10-09T10:00:05Z · ~/x\nпорт закрой\n")
	for _, args := range [][]string{{"порт"}, {"--full", "порт"}} {
		replies := strings.Join(sectionOf(searchLikeCommand(t, home, args...), "реплики"), "\n")
		if !strings.Contains(replies, "Какой порт взять?") || strings.Count(replies, noQuestion) != 1 ||
			strings.Count(replies, notPermission) != 2 {
			t.Errorf("%q: реплики:\n%s", args, replies)
		}
	}
}
