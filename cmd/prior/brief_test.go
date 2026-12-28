package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const saidHead = "time\tsession\tname\tproject\tscope\tkind\twords\tquote\tref\tsupersedes\n"

// sectionNames — первые слова заголовков разделов по порядку вывода.
func sectionNames(out string) []string {
	var names []string
	for l := range strings.Lines(out) {
		if title, ok := strings.CutPrefix(l, "== "); ok {
			names = append(names, strings.Trim(strings.Fields(title)[0], ":\n"))
		}
	}
	return names
}

// Действующие правила стоят первыми, реплики — сразу после сказанного: вывод режут снизу, и последний раздел терялся.
// С --full реплики последние.
func TestInstructionsStandFirst(t *testing.T) {
	home := t.TempDir()
	fillEverySection(t, home, "ключслово")
	want := []string{"инструкции", "сказанное", "реплики", "снятые", "механизмы", "артефакты", "память", "пробы", "остальное"}
	if got := sectionNames(runPrior(t, home, "ключслово")); !slices.Equal(got, want) {
		t.Errorf("порядок разделов %q, ждали %q", got, want)
	}
	want = []string{"инструкции", "сказанное", "снятые", "механизмы", "артефакты", "память", "пробы", "реплики", "остальное"}
	if got := sectionNames(runPriorShowing(t, fullLimits, home, "ключслово")); !slices.Equal(got, want) {
		t.Errorf("порядок разделов с --full %q, ждали %q", got, want)
	}
}

// Запись сказанного и реплика занимают по строке, ссылка и пометка об отмене стоят до текста: cut по ширине их не
// теряет. У реплики — слова пользователя и фраза агента, обе не шире строки. С --full вид прежний.
func TestBriefRecordIsOneLine(t *testing.T) {
	home := t.TempDir()
	long := strings.Repeat("длинная строка ", 30)
	write(t, filepath.Join(home, ".claude/said.tsv"), saidHead+
		"2026-10-20T10:00:00+02:00\t3333cccc-0000\tmain\t~\tglobal\trule\t\tключслово "+long+"\t3333cccc:7\t\n"+
		"2026-10-21T10:00:00+02:00\t3333cccc-0000\tmain\t~\tglobal\trule\t\tдругое\t3333cccc:9\t3333cccc:7\n")
	session := "1234abcd-0000-0000-0000-000000000001"
	write(t, filepath.Join(home, ".claude/projects/-p", session+".jsonl"), `{"type":"user","timestamp":"2026-10-05T08:07:09.440Z"}`+"\n")
	write(t, filepath.Join(home, ".claude/user-replies.md"),
		"### 2026-10-05T08:07:09.44Z (05.10 10:07 CEST) · ~/x · claude "+session+"\nв ответ на: вопрос "+long+
			"верно?\n  раз ключслово "+long+"\n  два ключслово\n  три ключслово\n")
	out := runPrior(t, home, "ключслово")

	said := sectionOf(out, "сказанное")
	const saidStart = "2026-10-20 main rule global, сказано в ~ (tl 3333cccc:7) ОТМЕНЕНА или изменена записью 3333cccc:9 [" + notInForce + "] "
	if len(said) != 1 || !strings.HasPrefix(said[0], saidStart+"ключслово ") {
		t.Fatalf("запись сказанного:\n%s", strings.Join(said, "\n"))
	}
	if n := len([]rune(strings.TrimSuffix(strings.TrimPrefix(said[0], saidStart), " ← "+unknownQuestion))); n != briefLimits.width {
		t.Errorf("текст записи %d знаков, ждали %d", n, briefLimits.width)
	}

	replies := replyLines(out)
	const replyStart = "2026-10-05T08:07Z ~/x · tl 1234abcd:1 · [" + notPermission + "] "
	if len(replies) != 1 || !strings.HasPrefix(replies[0], replyStart) {
		t.Fatalf("реплика:\n%s", strings.Join(sectionOf(out, "реплики"), "\n"))
	}
	answer, context, ok := strings.Cut(strings.TrimPrefix(replies[0], replyStart), " ← ")
	first, second, both := strings.Cut(answer, " ⏎ ")
	context, rest := strings.CutSuffix(context, " (ещё совпавших строк: 1)")
	if !ok || !both || !rest || !strings.HasPrefix(first, "раз ключслово ") || second != "два ключслово" ||
		!strings.HasPrefix(context, "в ответ на: вопрос ") {
		t.Errorf("реплика: %q", replies[0])
	}
	if a, c := len([]rune(first)), len([]rune(strings.TrimPrefix(context, inAnswerTo))); a != briefLimits.width || c != briefLimits.width {
		t.Errorf("слова пользователя %d знаков, фраза агента %d, ждали по %d", a, c, briefLimits.width)
	}

	full := strings.Join(sectionOf(runPriorShowing(t, fullLimits, home, "ключслово"), "реплики"), "\n")
	want := "### 2026-10-05T08:07:09.44Z (05.10 10:07 CEST) · ~/x · claude " + session + " · tl 1234abcd:1 [" + notPermission + "]\n" +
		"  в ответ на: вопрос " + long + "верно?\n    раз ключслово " + long + "\n    два ключслово\n    три ключслово"
	if !strings.HasSuffix(full, want) {
		t.Errorf("реплика с --full:\n%s\nждали:\n%s", full, want)
	}
}

// Короткое «да» без вопроса ничего не говорит: реплика, найденная только по словам вопроса, показана вместе с ним.
func TestBriefShowsQuestionOfShortReply(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".claude/user-replies.md"), "### 2026-10-05T08:07:09Z · ~/x\nв ответ на: удалять старый кэш?\n  да\n")
	got := replyLines(runPrior(t, home, "кэш"))
	if want := []string{"2026-10-05T08:07Z ~/x · [" + notPermission + "] да ← в ответ на: удалять старый кэш?"}; !slices.Equal(got, want) {
		t.Errorf("реплики %q, ждали %q", got, want)
	}
}

// repeatedReplies — указатель с одной записью о реплике 09:00 и журнал, где перед ней ещё три.
func repeatedReplies(t *testing.T, saidWords, quote, block string) string {
	t.Helper()
	home := t.TempDir()
	const session = "1234abcd-0000-0000-0000-000000000001"
	write(t, filepath.Join(home, ".claude/said.tsv"), saidHead+
		"2026-10-09T11:00:05+02:00\t"+session+"\tmain\t~\t~\tdecision\t"+saidWords+"\t"+quote+"\t1234abcd:40\t\n")
	var journal strings.Builder
	for i := range 3 {
		fmt.Fprintf(&journal, "### 2026-10-0%dT09:00:00Z (0%d.10 11:00 CEST) · ~/x · claude %s\n  кэш, реплика %d\n", i+1, i+1, session, i+1)
	}
	fmt.Fprintf(&journal, "### 2026-10-09T09:00:05.25Z (09.10 11:00 CEST) · ~/x · claude %s\n%s", session, block)
	write(t, filepath.Join(home, ".claude/user-replies.md"), journal.String())
	return home
}

// Реплика из сказанного в репликах не повторяется: место занимает следующая, а число повторов названо. С --full она есть
// в обоих разделах.
func TestBriefDoesNotRepeatSaidReply(t *testing.T) {
	home := repeatedReplies(t, "", "кэш удаляй", "в ответ на: что с ним?\n  кэш удаляй\n")
	out := runPrior(t, home, "кэш")
	if got := sectionOf(out, "сказанное"); len(got) != 1 || !strings.Contains(got[0], "кэш удаляй") {
		t.Fatalf("сказанное: %q", got)
	}
	got := replyLines(out)
	if len(got) != briefLimits.replies || !strings.Contains(got[0], "кэш, реплика 1") || strings.Contains(strings.Join(got, "\n"), "кэш удаляй") {
		t.Errorf("реплики:\n%s", strings.Join(got, "\n"))
	}
	if notes := sectionOf(out, "реплики"); !slices.Contains(notes, "(уже показаны в сказанном: 1)") {
		t.Errorf("о повторе не сказано:\n%s", strings.Join(notes, "\n"))
	}
	if full := sectionOf(runPriorShowing(t, fullLimits, home, "кэш"), "реплики"); !slices.Contains(full, "    кэш удаляй") {
		t.Errorf("реплики с --full:\n%s", strings.Join(full, "\n"))
	}

	// Остаток и повторы — в одной пометке; повтор — та же секунда той же сессии, соседняя реплика остаётся.
	more := "### 2026-10-09T09:00:06Z (09.10 11:00 CEST) · ~/x · claude 1234abcd-0000-0000-0000-000000000001\n  кэш следом\n" +
		"### 2026-10-09T09:00:05Z (09.10 11:00 CEST) · ~/x · claude 9999abcd-0000-0000-0000-000000000001\n  кэш в другой сессии\n"
	home = repeatedReplies(t, "", "кэш удаляй", "  кэш удаляй\n"+more)
	text := strings.Join(sectionOf(runPrior(t, home, "кэш"), "реплики"), "\n")
	if !strings.Contains(text, "(совпадений 5, ниже 3 ") || !strings.Contains(text, "; ещё 2; уже показаны в сказанном: 1)") {
		t.Errorf("пометка об остатке и повторе:\n%s", text)
	}
	if !strings.Contains(text, "кэш следом") || !strings.Contains(text, "кэш в другой сессии") {
		t.Errorf("соседняя реплика выброшена как повтор:\n%s", text)
	}
}

// Цитата сказанного бывает куском реплики, а секунда — общей у двух: реплика, чьих слов запроса в напечатанной цитате нет,
// остаётся.
func TestBriefKeepsReplyThatSaidShowsInPart(t *testing.T) {
	for name, block := range map[string]string{
		"другой кусок":                  "  кэш удаляй\n  индекс оставь\n",
		"другая реплика той же секунды": "  кэш удаляй\n### 2026-10-09T09:00:05Z (09.10 11:00 CEST) · ~/x · claude 1234abcd-0000-0000-0000-000000000001\n  индекс оставь\n",
	} {
		t.Run(name, func(t *testing.T) {
			home := repeatedReplies(t, "", "кэш удаляй", block)
			got := strings.Join(sectionOf(runPrior(t, home, "кэш", "индекс"), "реплики"), "\n")
			if !strings.Contains(got, "индекс оставь") {
				t.Errorf("реплики:\n%s", got)
			}
		})
	}
}

// Путь папки не вытесняет из строки ссылку и цитату.
func TestBriefShortensDeepPlace(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".claude/said.tsv"), saidHead+
		"2026-10-09T11:00:05+02:00\t1234abcd\tmain\t~/a/b/c/d/page\t~\tdecision\t\tкэш удаляй\t1234abcd:40\t\n"+
		"2026-10-08T11:00:05+02:00\t1234abcd\tmain\t~/a/b/page\t~\tdecision\t\tкэш оставь\t1234abcd:30\t\n")
	got := strings.Join(unmarked(sectionOf(runPrior(t, home, "кэш"), "сказанное")), "\n")
	if !strings.Contains(got, "~, сказано в …/page (tl 1234abcd:40) кэш удаляй") || !strings.Contains(got, "сказано в ~/a/b/page (tl 1234abcd:30)") {
		t.Errorf("сказанное:\n%s", got)
	}
	if full := strings.Join(sectionOf(runPriorShowing(t, fullLimits, home, "кэш"), "сказанное"), "\n"); !strings.Contains(full, "сказано в ~/a/b/c/d/page (") {
		t.Errorf("сказанное с --full:\n%s", full)
	}
}

// «Да» есть и в сказанном, где совпало по словам записи, и в журнале, где совпал только вопрос агента: сказанное
// показывает и вопрос, поэтому в репликах она не повторяется.
func TestBriefShowsQuestionOfSaidOnce(t *testing.T) {
	home := repeatedReplies(t, "кэш удаление", "да", "в ответ на: удалять старый кэш?\n  да\n")
	out := runPrior(t, home, "кэш")
	if got := sectionOf(out, "сказанное"); len(got) != 1 || !strings.HasSuffix(got[0], "(tl 1234abcd:40) ["+notPermission+"] да ← в ответ на: удалять старый кэш?") {
		t.Fatalf("сказанное: %q", got)
	}
	if got := strings.Join(replyLines(out), "\n"); strings.Contains(got, "удалять старый кэш?") {
		t.Errorf("ответ из сказанного повторён в репликах:\n%s", got)
	}
}

// Фраза от пяти слов ищется целиком; если её нет ни в одном разделе, ответ — тот же, что на её слова отдельными
// аргументами, и одна строка об этом. Фраза, которая где-то есть, на слова не делится.
func TestPhraseFallsBackToItsWords(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".claude/skills/one/SKILL.md"), "- старый секрет клиента удалить позже\n- секрет храни отдельно\n")
	write(t, filepath.Join(home, ".claude/user-replies.md"), "### 2026-10-05T08:07:09Z · ~/x\n  секрет удалить сегодня\n")

	hint, body, _ := strings.Cut(runPrior(t, home, "старый секрет клиента удалить позже"), "\n")
	if !strings.HasPrefix(hint, "prior: «старый секрет клиента удалить позже» — один аргумент из 5 слов, ищется одной фразой целиком") {
		t.Errorf("подсказка о найденной фразе: %q", hint)
	}
	if got := sectionOf(body, "инструкции"); !slices.Equal(got, []string{".claude/skills/one/SKILL.md:1:- старый секрет клиента удалить позже"}) ||
		len(replyLines(body)) != 0 {
		t.Errorf("найденная фраза разбита на слова:\n%s", body)
	}

	for _, show := range []limits{briefLimits, fullLimits} {
		hint, body, _ = strings.Cut(runPriorShowing(t, show, home, "Секрет, удалить ли его (срочно) сегодня?"), "\n")
		if !strings.HasPrefix(hint, "prior: «Секрет, удалить ли его (срочно) сегодня?» — такой фразы целиком нет ни в одном разделе, ниже найденное по её словам") {
			t.Errorf("не сказано, что фразы нет: %q", hint)
		}
		if want := runPriorShowing(t, show, home, "Секрет", "удалить", "его", "срочно", "сегодня"); body != want {
			t.Errorf("ответ по словам фразы:\n%s\nждали:\n%s", body, want)
		}
		if !strings.Contains(body, "секрет удалить сегодня") {
			t.Errorf("по словам фразы ничего не найдено:\n%s", body)
		}
	}

	// Рядом с найденным словом: фразы, которой нет, это слово не заслоняет, а найденная фраза остаётся фразой.
	out := runPrior(t, home, "отдельно", "совсем другой набор слов сегодня", "старый секрет клиента удалить позже")
	if strings.Count(out, "\nprior: ")+1 != 2 || !strings.Contains(out, "секрет удалить сегодня") || !strings.Contains(out, "секрет храни отдельно") ||
		!strings.Contains(out, "«совсем другой набор слов сегодня» — такой фразы") || !strings.Contains(out, "«старый секрет клиента удалить позже» — один аргумент") {
		t.Errorf("фразы рядом со словом:\n%s", out)
	}
}

// Слово, повторённое во фразе или уже заданное отдельно, ищется один раз: дважды оно весило бы вдвое.
func TestByWordsKeepsEachWordOnce(t *testing.T) {
	q, err := newQuery([]string{"секрет", "старый Секрет и новый секрет клиента"})
	if err != nil {
		t.Fatal(err)
	}
	byWord, split, err := q.byWords()
	if want := []string{"секрет", "старый", "новый", "клиента"}; err != nil || len(split) != 1 || !slices.Equal(byWord.args, want) {
		t.Errorf("слова %q, фразы %q, %v; ждали слова %q", byWord.args, split, err, want)
	}
}

func TestWordsOf(t *testing.T) {
	for phrase, want := range map[string][]string{
		"как убрать «старый» кэш, и когда?": {"как", "убрать", "старый", "кэш", "когда"},
		"окн[оа] сжатия|300 ?тыс знаков":    {"окн[оа]", "сжатия", "300", "тыс", "знаков"},
		"(первое второе)третье a[б":         {"первое", "второе", "третье"},
		"не по на в из":                     nil,
	} {
		if got := wordsOf(phrase); !slices.Equal(got, want) {
			t.Errorf("wordsOf(%q) = %q, ждали %q", phrase, got, want)
		}
	}
}
