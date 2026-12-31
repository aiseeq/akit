package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// Все разделы полны, каждая строка длиннее ширины вывода: ответ помещается у агента целиком, виден
// каждый раздел, и каждый называет остаток числом. Кириллица занимает вдвое больше байт: её строки укорачиваются.
func TestWholeReplyFitsBash(t *testing.T) {
	home, runs := t.TempDir(), filepath.Join(t.TempDir(), "runs")
	fillEverySection(t, home, "ключслово "+strings.Repeat("длинная строка ", 60))
	for _, name := range []string{"daydigest", "inventory"} {
		path := filepath.Join(home, ".claude/improve/bin", name)
		write(t, path, "#!/bin/sh\necho "+name+" >> '"+runs+"'\necho note; exit 1\n")
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if out := runPrior(t, home, "ключслово"); len(out) > bashReply || strings.Count(out, "\n== ") != 9 {
		t.Errorf("ответ из кириллицы %d байт, помещается %d; разделов %d:\n%s", len(out), bashReply, strings.Count(out, "\n== "), out)
	}
	// Ответ собран не с первого раза, а программы разбора работали по разу.
	started, err := os.ReadFile(runs)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(started)); len(got) != 2 || got[0] == got[1] {
		t.Errorf("запуски программ разбора на один ответ: %q", got)
	}

	said := sectionOf(runPrior(t, home, "ключслово"), "сказанное")
	if links := strings.Count(strings.Join(said, "\n"), "(tl "); links != briefLimits.said {
		t.Errorf("в укороченном ответе ссылок tl %d из %d:\n%s", links, briefLimits.said, strings.Join(said, "\n"))
	}

	home = t.TempDir()
	fillEverySection(t, home, "ключслово "+strings.Repeat("a long line ", 60))
	out := runPrior(t, home, "ключслово")
	if len(out) >= bashReply {
		t.Errorf("ответ %d байт, у агента помещается %d:\n%.200s", len(out), bashReply, out)
	}
	for title, rest := range map[string]string{
		"сказанное": "ещё 22)", "инструкции": "(ещё 20)", "снятые": "ещё 27)", "механизмы": "(ещё 22 карточек)",
		"артефакты": "(ещё 27)", "память": "(ещё 28)", "пробы": "(ещё 118)", "реплики": "ещё 27)",
	} {
		lines := sectionOf(out, title)
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "(") && strings.Contains(l, rest) }) {
			t.Errorf("раздел «%s» не называет остаток %q:\n%s", title, rest, strings.Join(lines, "\n"))
		}
	}
	if got := strings.Count(strings.Join(sectionOf(out, "реплики"), "\n")+"\n", " (ещё совпавших строк: 3)\n"); got != briefLimits.replies {
		t.Errorf("остаток строк ответа назван у %d реплик, ждали %d", got, briefLimits.replies)
	}
	cards := strings.Join(sectionOf(out, "механизмы"), "\n")
	if detailed, bare := strings.Count(cards, " (ещё совпавших строк: 1)"), strings.Count(cards, " (ещё совпавших строк: 3)"); detailed != briefLimits.detailedCards ||
		bare != briefLimits.cards-briefLimits.detailedCards {
		t.Errorf("остаток совпавших строк назван у %d карточек со строками и у %d без них:\n%s", detailed, bare, cards)
	}
	if got := strings.Count(out, "--full"); got != 1 || strings.Contains(out, "сузьте") {
		t.Errorf("где взять остаток, сказано %d раз, ждали 1", got)
	}
}

// Подсказки о длинных фразах — в том же выводе: сколько бы их ни было, чем бы ни были разделены их слова и каким бы
// письмом ни были заполнены разделы, ответ помещается. О фразах сверх пяти сказано числом; --full называет каждую.
func TestHintsLeaveRoomForTheAnswer(t *testing.T) {
	for name, long := range map[string]string{"латиница": "a long line ", "кириллица": "длинная строка "} {
		home := t.TempDir()
		fillEverySection(t, home, "ключслово "+strings.Repeat(long, 60))
		for _, space := range []string{" ", "\n"} {
			for _, n := range []int{0, 5, 6, 52} {
				words := []string{"ключслово"}
				for i := range n {
					words = append(words, fmt.Sprintf("фраза%d", i)+strings.Repeat(space+"слово", 30))
				}
				out := runPrior(t, home, words...)
				more := fmt.Sprintf("\nprior: и ещё фраз от 5 слов: %d\n", n-5)
				if hints := strings.Count(out, "prior: «фраза"); len(out) > bashReply || hints != min(n, 5) || strings.Contains(out, more) != (n > 5) {
					t.Errorf("%s, фраз %d через %q: ответ %d байт с %d подсказками, у агента помещается %d", name, n, space, len(out), hints, bashReply)
				}
				if len(sectionOf(out, "реплики")) < 3 || len(sectionOf(out, "инструкции")) < 3 {
					t.Errorf("%s, фраз %d: в ответе не осталось находок:\n%s", name, n, out)
				}
			}
		}
		words := []string{"ключслово"}
		for i := range 52 {
			words = append(words, fmt.Sprintf("фраза%d", i)+strings.Repeat(" слово", 30))
		}
		if hints := strings.Count(runPriorShowing(t, fullLimits, home, words...), "prior: «фраза"); hints != 52 {
			t.Errorf("--full назвал %d фраз из 52", hints)
		}
	}
}

// Чего ширина строк не сокращает — знаки в четыре байта, длинные пути, — то обрывает конец ответа, на целой строке.
func TestShortAnswerIsCutAtALine(t *testing.T) {
	home := t.TempDir()
	fillEverySection(t, home, "ключслово "+strings.Repeat("😀", 60))
	skills := filepath.Join(home, ".claude/skills")
	for i := range 30 {
		write(t, filepath.Join(skills, fmt.Sprintf("%s%02d", strings.Repeat("a", 240), i), "SKILL.md"), "- ключслово "+strings.Repeat("😀", 60)+"\n")
	}
	words := []string{"ключслово"}
	for i := range 5 {
		words = append(words, fmt.Sprintf("фраза%d", i)+strings.Repeat(" слово", 30))
	}
	const note = "\nprior: дальше не поместилось; ответ целиком — prior --full\n"
	out, full := runPrior(t, home, words...), runPriorShowing(t, fullLimits, home, words...)
	if len(out) > bashReply || !strings.HasSuffix(out, "\n"+note) || strings.Contains(full, note) || !utf8.ValidString(out) {
		t.Errorf("ответ %d байт, у агента помещается %d; конец %q", len(out), bashReply, out[max(0, len(out)-200):])
	}
	for room, want := range map[int]string{len(note) + 6: "aa\nbb\n" + note, len(note) + 5: "aa\n" + note, len(note) + 2: note, 3: note} {
		if got := cutLines("aa\nbb\n"+strings.Repeat("c", 200), room); got != want {
			t.Errorf("в %d байт: %q, ждали %q", room, got, want)
		}
	}
	if got := cutLines("aa\nbb\n", 6); got != "aa\nbb\n" {
		t.Errorf("ответ, который помещается, обрезан: %q", got)
	}
}

// fillEverySection — в каждом разделе больше находок, чем он показывает, и в каждой строке long.
func fillEverySection(t *testing.T, home, long string) {
	t.Helper()
	c := filepath.Join(home, ".claude")
	var saidRows, removedRows, artifactRows, stateRows, replyRows strings.Builder
	for i := range 30 {
		fmt.Fprintf(&saidRows, "2026-10-20T10:%02d:00+02:00\t3333cccc-0000\tmain\t~\t~/git/project-with-a-long-name\tdecision\tслова\t%s\t3333cccc:%d\t\n", i, long, i+1)
		fmt.Fprintf(&removedRows, "## rules/r%d.md:3 — 2026-01-03\nКласс: дубль\nПричина: %s\n> %s\n\n", i, long, long)
		fmt.Fprintf(&artifactRows, "mine\t%s\thttps://claude.ai/artifact/%d\t2026-10-16\n", long, i)
		fmt.Fprintf(&stateRows, "%s\n", long)
		fmt.Fprintf(&replyRows, "### 2026-10-01T10:%02d:00Z · ~/x\nв ответ на: %s\n%s\n%s\n%s\n%s\n%s\n", i, long, long, long, long, long, long)
		write(t, filepath.Join(c, "skills", fmt.Sprintf("skill-with-a-long-name-%02d", i), "SKILL.md"), "- "+long+"\n")
		write(t, filepath.Join(c, "projects/-p/memory", fmt.Sprintf("m%02d.md", i)), "---\ndescription: "+long+"\n---\n"+long+"\n")
		write(t, filepath.Join(c, "improve/mechanisms", fmt.Sprintf("tool-with-a-long-name-%02d.md", i)),
			"# "+long+"\nСтатус: УСТАРЕЛА - источник новее карточки\nЧто: "+long+"\n"+long+"\n"+long+"\n"+long+"\n")
	}
	write(t, filepath.Join(c, "said.tsv"), saidRows.String())
	write(t, filepath.Join(c, "improve/state/removed-rules.md"), removedRows.String())
	write(t, filepath.Join(c, "improve/state/artifacts.tsv"), artifactRows.String())
	write(t, filepath.Join(c, "user-replies.md"), replyRows.String())
	for _, f := range stateFiles {
		write(t, filepath.Join(c, "improve/state", f), stateRows.String())
	}
}

// Сверх потолка видны строки, где сошлось больше слов, а не первые в файле.
func TestLimitedSectionsKeepBestMatches(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".claude/improve/state")
	filler := strings.Repeat("alpha прочее\n", 9)
	write(t, filepath.Join(state, "experiments.tsv"), filler)
	write(t, filepath.Join(state, "declined.md"), filler+"alpha и beta вместе\n")
	var archive strings.Builder
	archive.WriteString("## rules/both.md:1 — 2026-01-01\nПричина: alpha\n> beta\n\n")
	for i := range 9 {
		fmt.Fprintf(&archive, "## rules/one%d.md:1 — 2026-01-02\nПричина: alpha\n> прочее\n\n", i)
	}
	write(t, filepath.Join(state, "removed-rules.md"), archive.String())
	out := runPrior(t, home, "alpha", "beta")
	if got := sectionOf(out, "пробы"); len(got) != briefLimits.stateLines+1 || got[0] != "declined.md:10:alpha и beta вместе" ||
		got[1] != "experiments.tsv:9:alpha прочее" || got[2] != "(ещё 17)" {
		t.Errorf("пробы:\n%s", strings.Join(got, "\n"))
	}
	if got := sectionOf(out, "снятые"); len(got) < 5 || got[1] != "removed-rules.md:1 rules/both.md:1 — 2026-01-01" ||
		!strings.Contains(got[4], "rules/one8.md") {
		t.Errorf("снятые правила:\n%s", strings.Join(got, "\n"))
	}
}

// saidIndex — указатель из записей «слова → цитата», позже в списке — свежее.
func saidIndex(t *testing.T, home string, quotes ...string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("time\tsession\tname\tproject\tscope\tkind\twords\tquote\tref\tsupersedes\n")
	for i, q := range quotes {
		fmt.Fprintf(&b, "2026-10-%02dT10:%02d:00Z\t3333cccc-0000\tmain\t~\t~\tdecision\t\t%s\t3333cccc:%d\t\n", 1+i/60, i%60, q, i+1)
	}
	write(t, filepath.Join(home, ".claude/said.tsv"), b.String())
}

// Одно редкое слово запроса говорит о теме больше, чем два частых: число совпавших слов порядок не решает.
func TestSaidRareWordOutweighsCommonOnes(t *testing.T) {
	home := t.TempDir()
	quotes := []string{"редкое квазар"}
	for i := range 20 {
		quotes = append(quotes, fmt.Sprintf("очередь тикет %d", i))
	}
	for i := range 60 {
		quotes = append(quotes, fmt.Sprintf("прочее %d", i))
	}
	saidIndex(t, home, quotes...)
	got := unmarked(sectionOf(runPrior(t, home, "очередь", "тикет", "квазар"), "сказанное"))
	if len(got) != 1+briefLimits.said || !strings.HasSuffix(got[1], "(tl 3333cccc:1) редкое квазар") {
		t.Fatalf("запись с редким словом не первая:\n%s", strings.Join(got, "\n"))
	}
	if !strings.HasSuffix(got[2], ") очередь тикет 19") {
		t.Errorf("при равном весе первой стоит не свежая:\n%s", strings.Join(got, "\n"))
	}
}

// Запись с одним, и не самым редким, словом запроса показывается, пока для неё есть место, а лишние входят в общее число.
func TestSaidShowsEveryMatchThatFits(t *testing.T) {
	home := t.TempDir()
	quotes := []string{"квазар пульсар магнетар", "орбита затмение комета"}
	for i := range 9 {
		quotes = append(quotes, fmt.Sprintf("предел %d", i))
	}
	for i := range 90 {
		quotes = append(quotes, fmt.Sprintf("прочее %d", i))
	}
	saidIndex(t, home, quotes...)
	got := unmarked(sectionOf(runPrior(t, home, "предел", "квазар", "пульсар", "магнетар", "орбита", "затмение", "комета"), "сказанное"))
	if len(got) != 1+briefLimits.said || got[0] != "(совпадений 11, ниже 8 лучших, ещё 3)" ||
		!strings.HasSuffix(got[1], ") орбита затмение комета") || !strings.HasSuffix(got[3], ") предел 8") {
		t.Errorf("записи с одним словом:\n%s", strings.Join(got, "\n"))
	}
}

// Редкое слово запроса решает и порядок инструкций, а общие инструкции, которые у агента уже в контексте, при равном
// весе уступают место остальным.
func TestInstructionRareWordAndContextOrder(t *testing.T) {
	home := t.TempDir()
	common := strings.Repeat("- очередь и тикет\n", 20)
	write(t, filepath.Join(home, ".claude/CLAUDE.md"), common+"- квазар общий\n")
	write(t, filepath.Join(home, ".claude/skills/one/SKILL.md"), "- тикет\n- квазар в скилле\n")
	got := strings.Split(strings.TrimSpace(searchInstructions(t, home, "очередь", "тикет", "квазар")), "\n")
	if len(got) != briefLimits.instructionLines+1 || got[0] != ".claude/skills/one/SKILL.md:2:- квазар в скилле" ||
		got[1] != ".claude/CLAUDE.md:21:- квазар общий" || got[2] != ".claude/CLAUDE.md:1:- очередь и тикет" {
		t.Errorf("порядок инструкций:\n%s", strings.Join(got, "\n"))
	}
}

// Карточку выбирает редкое слово запроса, а не частое, совпавшее с куском чужого имени. Слово в имени карточки важнее
// того же слова в тексте другой, а точное имя механизма ставит его карточку первой, где бы ещё оно ни встретилось.
func TestMechanismsRareWordAndExactName(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude/improve/mechanisms")
	card := func(name, body string) {
		write(t, filepath.Join(dir, name+".md"), "# "+name+"\nСтатус: актуальна\nЧто: x\n"+body+"\n")
	}
	for i := range 10 {
		card(fmt.Sprintf("tool-version%d", i), "io очередь\nio диск")
	}
	card("tool-freeze", "снимок делает restic")
	card("tool-tl", "беседы")
	card("tool-tlfeed", "tl один\ntl два")
	card("cmd-disk-check", "место")
	card("tool-other", "disk один\ndisk два")
	for _, c := range []struct {
		words []string
		want  string
	}{
		{[]string{"restic", "io", "очередь"}, "tool-freeze.md:1:"},
		{[]string{"tl"}, "tool-tl.md:1:"},
		{[]string{"disk"}, "cmd-disk-check.md:1:"},
	} {
		got := sectionOf(runPrior(t, home, c.words...), "механизмы")[1:] // первая строка — нет inventory
		if !strings.HasPrefix(got[0], c.want) {
			t.Errorf("запрос %q: первая карточка не %s\n%s", c.words, c.want, strings.Join(got, "\n"))
		}
	}
}

// Найденное слово видно в любой строке, где бы оно ни стояло, а из нескольких - самое редкое; путь и номер строки места
// у текста не отнимают.
func TestLongLinesShowRarestWord(t *testing.T) {
	home := t.TempDir()
	c := filepath.Join(home, ".claude")
	filler := strings.Repeat("длинная строка ", 30)
	long := "частое " + filler + "квазар " + filler
	write(t, filepath.Join(c, "said.tsv"), "2026-10-20T10:00:00Z\t3333cccc-0000\tmain\t~\t~\tdecision\t\t"+long+"\t3333cccc:1\t\n"+
		"2026-10-20T10:01:00Z\t3333cccc-0000\tmain\t~\t~\tdecision\t\tчастое\t3333cccc:2\t\n")
	write(t, filepath.Join(c, "skills/one/SKILL.md"), "- "+long+"\n- частое\n")
	write(t, filepath.Join(c, "improve/state/removed-rules.md"), "## rules/r.md:3 — 2026-01-03\nПричина: частое\n> "+long+"\n\n## rules/s.md:3 — 2026-01-03\n> частое\n")
	write(t, filepath.Join(c, "improve/mechanisms/tool.md"), "# tool\nСтатус: актуальна\nЧто: "+long+"\n"+long+"\n")
	write(t, filepath.Join(c, "improve/mechanisms/other.md"), "# other\nСтатус: актуальна\nЧто: частое\n")
	write(t, filepath.Join(c, "improve/state/artifacts.tsv"), "mine\t"+long+"\thttps://claude.ai/artifact/1\t2026-10-16\nmine\tчастое\thttps://claude.ai/artifact/2\t2026-10-16\n")
	write(t, filepath.Join(c, "projects/-p/memory/m.md"), "---\ndescription: "+filler+"\n---\n"+long+"\n")
	write(t, filepath.Join(c, "projects/-p/memory/n.md"), "частое\n")
	write(t, filepath.Join(c, "improve/state/experiments.tsv"), long+"\nчастое\n")
	write(t, filepath.Join(c, "user-replies.md"), "### 2026-10-01T10:00:00Z · ~/x\nв ответ на: "+long+"\n"+long+"\n### 2026-10-01T10:01:00Z · ~/x\nчастое\n")
	out := runPrior(t, home, "частое", "квазар")
	for title, want := range map[string]int{"сказанное": 1, "инструкции": 1, "снятые": 1, "механизмы": 2, "артефакты": 1, "память": 1, "пробы": 1, "реплики": 2} {
		lines := sectionOf(out, title)
		if got := strings.Count(strings.Join(lines, "\n"), "квазар"); got != want {
			t.Errorf("раздел «%s»: редкое слово видно в %d строках, ждали %d:\n%s", title, got, want, strings.Join(lines, "\n"))
		}
	}
	line := sectionOf(out, "инструкции")[0]
	text, ok := strings.CutPrefix(line, ".claude/skills/one/SKILL.md:1:")
	if n := utf8.RuneCountInString(text); !ok || n != briefLimits.width || !strings.HasPrefix(text, "- частое длинная строка") || !strings.HasSuffix(text, "…") {
		t.Errorf("отрезок из %d знаков, ждали %d с началом строки и «…»: %q", n, briefLimits.width, line)
	}
}

func TestWindowEdges(t *testing.T) {
	q, err := newQuery([]string{"слово", "длин.*хвост", "нет"})
	if err != nil {
		t.Fatal(err)
	}
	weights := []float64{1, 2, 3}
	for _, c := range []struct{ name, text, want string }{
		{"помещается", "тут слово и точка", "тут слово и точка"},
		{"слово в начале", "раз слово " + strings.Repeat("ы", 30), "раз слово " + strings.Repeat("ы", 9) + "…"},
		{"слово в конце", strings.Repeat("ы", 30) + " слово", "ыыыыы … " + strings.Repeat("ы", 6) + " слово"},
		{"слово в середине", strings.Repeat("ы", 30) + " слово " + strings.Repeat("ю", 30), "ыыыыы … ыыы слово ю…"},
		{"совпадение длиннее отрезка", strings.Repeat("ы", 30) + "длин" + strings.Repeat("ю", 30) + "хвост", "ыыыыы … длинююююююю…"},
		{"слов нет", strings.Repeat("ы", 30), strings.Repeat("ы", 19) + "…"},
	} {
		got := q.window(c.text, weights, 20)
		if got != c.want {
			t.Errorf("%s: %q, ждали %q", c.name, got, c.want)
		}
		if n := utf8.RuneCountInString(got); n > 20 {
			t.Errorf("%s: %d знаков, предел 20", c.name, n)
		}
		if whole := q.window(c.text, weights, 0); whole != c.text {
			t.Errorf("%s: без предела строка обрезана: %q", c.name, whole)
		}
	}
}

// --full отдаёт строки целиком и больше из каждого раздела; пока остаток есть, ответ не советует сам --full, а когда
// показано всё, не советует ничего.
func TestFull(t *testing.T) {
	words, full, err := parseArgs([]string{"--full", "предел"})
	if err != nil || !full || !slices.Equal(words, []string{"предел"}) {
		t.Fatalf("parseArgs(--full предел) = %q, %v, %v", words, full, err)
	}
	home := t.TempDir()
	long := "предел " + strings.Repeat("длинная строка ", 60) + "конец"
	var quotes []string
	for range 42 {
		quotes = append(quotes, long)
	}
	for i := range 12 {
		write(t, filepath.Join(home, ".claude/skills", fmt.Sprintf("skill-with-a-long-name-%02d", i), "SKILL.md"), "- "+long+"\n")
		write(t, filepath.Join(home, ".claude/improve/mechanisms", fmt.Sprintf("m%02d.md", i)), "# m\nСтатус: актуальна\nЧто: x\n"+long+"\n")
	}
	write(t, filepath.Join(home, ".claude/improve/state/experiments.tsv"), strings.Repeat(long+"\n", 5))
	saidIndex(t, home, quotes...)
	q, err := newQuery(words)
	if err != nil {
		t.Fatal(err)
	}
	q.show = fullLimits
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	var b strings.Builder
	run(q, home, &b)
	out := b.String()
	for title, want := range map[string]int{"сказанное": 40, "инструкции": 12, "механизмы": 12, "пробы": 5} {
		if got := strings.Count(strings.Join(sectionOf(out, title), "\n"), long); got != want {
			t.Errorf("раздел «%s»: целых строк %d, ждали %d", title, got, want)
		}
	}
	if strings.Contains(out, "--full") || !strings.Contains(out, "\n== остальное: ") {
		t.Errorf("остаток указателя не отсылает к отдельному запросу или советует --full:\n%s", cut(out, 500))
	}
	if out := runPrior(t, home, "нетакогослова"); strings.Contains(out, "== остальное") {
		t.Errorf("остатка нет, а ответ о нём говорит:\n%s", out)
	}
}
