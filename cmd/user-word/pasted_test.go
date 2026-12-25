package main

import (
	"fmt"
	"strings"
	"testing"
)

// paste — вставка так, как её записывает Claude Code.
func paste(text string) string {
	return "<pasted_content id=\"ab12\">\n" + text + "\n</pasted_content id=\"ab12\">"
}

// pasteTalk — реплики со вставками: 2 — вставка между набранными словами, 3 — только вставка, 4 и 6 — фраза сначала
// набрана, потом вставлена, 8 — вставка в ответе окна вопроса, 9 — набранное с двух сторон вставки, 10 — во вставке сразу
// слова набранных 2 и 4.
func pasteTalk(t *testing.T, e env) string {
	t.Helper()
	return writeTranscript(t, e.home, "-home-x-proj", refSession,
		agent("2026-10-31T09:00:00Z", "Сделаю два прохода, если хватит времени."),
		human("2026-10-31T09:01:00Z", "\"\n\n"+paste("Сделаю два прохода,\n  если хватит времени.")+"\n\n\" - да, но начни с короткого"),
		human("2026-10-31T09:02:00Z", paste("Отчёт сдан без замечаний")),
		human("2026-10-31T09:03:00Z", "архив пока не трогай"),
		agent("2026-10-31T09:04:00Z", "Понял."),
		human("2026-10-31T09:05:00Z", paste("архив пока не трогай")+"\nэто ещё в силе"),
		ask("2026-10-31T09:06:00Z", "q1"),
		answer("2026-10-31T09:07:00Z", "q1", "Какой кэш оставить?", "тот, что назван: "+paste("кэш сборки проекта")),
		human("2026-10-31T09:08:00Z", "начало фразы "+paste("середина")+" конец фразы"),
		human("2026-10-31T09:09:00Z", paste("начни с короткого и архив пока не трогай")))
}

func TestPastedQuote(t *testing.T) {
	e := testEnv(t)
	p := pasteTalk(t, e)
	const typed, pasted, none = "found", "pasted", "none"
	for name, c := range map[string]struct {
		quote string
		line  int
		want  string
		shown string // время показанной реплики
	}{
		"typed beside a paste":            {"да, но начни с короткого", 2, typed, "09:01:00"},
		"inside a paste":                  {"два прохода, если хватит", 2, pasted, "09:01:00"},
		"over the edge of a paste":        {"если хватит времени.\" - да, но начни", 2, pasted, "09:01:00"},
		"nothing but a paste":             {"сдан без замечаний", 3, pasted, "09:02:00"},
		"typed before, pasted afterwards": {"архив пока не трогай", 4, typed, "09:03:00"},
		"the answer of a dialog":          {"тот, что назван", 8, typed, "09:07:00"},
		"a paste in the answer":           {"кэш сборки", 8, pasted, "09:07:00"},
		"over the whole paste":            {"начало фразы конец фразы", 9, none, ""},
		"nowhere":                         {"удали всё", 2, none, ""},
	} {
		link := fmt.Sprintf("user-word %s '%s'", p, c.quote)
		brief := func(text string) []string {
			return []string{"--brief", writeBrief(t, t.TempDir(), text), "--until", refUntil}
		}
		paths := map[string][]string{
			"reference": brief(fmt.Sprintf("Слова пользователя: «%s» (tl 1a2b3c4d:%d).", c.quote, c.line)),
			"date":      brief(fmt.Sprintf("Пользователь 31.10: «%s».", c.quote)),
			"link":      brief("Решение: " + link),
			"direct":    {p, c.quote},
			"search":    {"--search", c.quote},
		}
		for path, args := range paths {
			if name == "over the edge of a paste" && (path == "link" || path == "direct" || path == "search") {
				continue // там кусок сверяется вместе с кавычками и переносами, и через границу вставки его нет
			}
			name := name + ", " + path
			out, _ := sameAfter(t, e, nil, nil, args...)
			code, _, errOut := runUW(t, e, args...)
			isBrief := args[0] == "--brief"
			if wantCode := map[bool]int{true: exitNone}[c.want == none]; code != wantCode {
				t.Errorf("%s: код %d, нужен %d:\n%s%s", name, code, wantCode, out, errOut)
			}
			switch c.want {
			case typed:
				if path != "search" { // поиск показывает все реплики с куском, и вставку тоже
					mustLack(t, name, out+errOut, "pasted:")
				}
				if isBrief {
					mustHave(t, name, out, "1 user words: 1 found, 0 ambiguous, 0 not found")
				}
			case pasted:
				mustHave(t, name, out, pastedNote+"\n")
				if isBrief {
					mustHave(t, name, out, "1 user words: 0 found, 0 ambiguous, 0 not found")
					mustHave(t, name, errOut, "1 of 1 quotes only in text the user pasted")
				}
			case none:
				mustLack(t, name, out+errOut, "pasted:")
				if isBrief {
					mustHave(t, name, out, "1 not found")
				}
			}
			if c.want != none {
				mustHave(t, name, out, "--- user 31.10 "+c.shown)
			}
		}
	}
}

// Список --search помечает каждую реплику, где кусок только во вставке, и лишь её.
func TestPastedInSearchList(t *testing.T) {
	e := testEnv(t)
	var lines []string
	for i := range fullHits + 1 {
		text := fmt.Sprintf("кэш сборки %d", i)
		if i%2 == 1 {
			text = paste(text)
		}
		lines = append(lines, human(fmt.Sprintf("2026-10-31T09:0%d:00Z", i), text))
	}
	writeTranscript(t, e.home, "-home-x-proj", refSession, lines...)
	out, _ := sameAfter(t, e, nil, nil, "--search", "кэш сборки")
	mustHave(t, "список", out, "6 hits, by time")
	for i, row := range strings.Split(out, "\n2026-10-31 ")[1:] {
		if strings.Contains(row, pastedNote) != (i%2 == 1) {
			t.Errorf("реплика %d:\n%s", i, row)
		}
	}
}

// Одна цитата по нескольким ссылкам: набранная реплика важнее вставки, стоит она до или после.
func TestPastedAmongReferences(t *testing.T) {
	e := testEnv(t)
	pasteTalk(t, e)
	for name, c := range map[string]struct {
		text   string
		pasted bool
	}{
		"typed first":            {"«архив пока не трогай» (tl 1a2b3c4d:4, 6)", false},
		"pasted first":           {"«архив пока не трогай» (tl 1a2b3c4d:6, 4)", false},
		"parts in typed words":   {"«начни с короткого … архив пока не трогай» (tl 1a2b3c4d:2, 4)", false},
		"parts typed and pasted": {"«начни с короткого … архив пока не трогай» (tl 1a2b3c4d:2, 10, 4)", false},
		"a part in a paste":      {"«начни с короткого … без замечаний» (tl 1a2b3c4d:2, 3)", true},
		"both only in the paste": {"«два прохода … без замечаний» (tl 1a2b3c4d:2, 3)", true},
	} {
		code, out := runRef(t, e, "Слова пользователя: "+c.text+".")
		if code != 0 || strings.Contains(out, pastedNote) != c.pasted || strings.Contains(out, " 1 found") == c.pasted {
			t.Errorf("%s: код %d:\n%s", name, code, out)
		}
	}
}

// Вставка, повторённая в двух репликах дня, — та же пометка, а не ambiguous; рядом с ней ненайденная цитата по-прежнему
// ошибка брифа.
func TestPastedTwiceInADay(t *testing.T) {
	e := testEnv(t)
	writeTranscript(t, e.home, "-home-x-proj", refSession,
		human("2026-10-31T09:01:00Z", paste("кэш сборки")), human("2026-10-31T09:02:00Z", "снова\n"+paste("кэш сборки")))
	out, _ := sameAfter(t, e, nil, nil, "--brief", writeBrief(t, t.TempDir(), "Пользователь 31.10: «кэш сборки»."), "--until", refUntil)
	mustHave(t, "две вставки", out, pastedNote, "note: 2 lines", "09:01:00", "09:02:00", "0 found, 0 ambiguous, 0 not found")
	b := writeBrief(t, t.TempDir(), "Пользователь 31.10: «кэш сборки».\n\nПользователь 31.10: «удали всё».")
	if code, out := briefRun(t, e, b, "--until", refUntil); code != exitNone || !strings.Contains(out, "0 found, 0 ambiguous, 1 not found") {
		t.Errorf("код %d:\n%s", code, out)
	}
}
