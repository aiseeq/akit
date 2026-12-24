package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
)

// removedRule — запись архива снятых правил: заголовок «## <файл>:<строка> — <дата>», строки «Класс:» и
// «Причина:», затем текст правила цитатой («> »).
type removedRule struct {
	line                        int // строка заголовка в архиве
	where, class, reason, quote string
	matched                     []int // номера слов запроса, которые нашлись в записи
}

// parseRemoved делит архив на записи; текст до первого заголовка — вступление, не запись.
func parseRemoved(data string) []removedRule {
	var rules []removedRule
	var cur *removedRule
	var quote []string
	flush := func() {
		if cur != nil {
			cur.quote = strings.Join(quote, " ")
			rules = append(rules, *cur)
		}
		quote = nil
	}
	for i, l := range strings.Split(data, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "## "):
			flush()
			cur = &removedRule{line: i + 1, where: strings.TrimSpace(strings.TrimPrefix(l, "## "))}
		case cur == nil:
		case strings.HasPrefix(t, "Класс:"):
			cur.class = strings.TrimSpace(strings.TrimPrefix(t, "Класс:"))
		case strings.HasPrefix(t, "Причина:"):
			cur.reason = strings.TrimSpace(strings.TrimPrefix(t, "Причина:"))
		case strings.HasPrefix(t, ">"):
			if s := strings.TrimSpace(strings.TrimPrefix(t, ">")); s != "" {
				quote = append(quote, s)
			}
		}
	}
	flush()
	return rules
}

// removed — архив правил, снятых разбором без ревью пользователя (~/.claude/improve/state/removed-rules.md):
// снятое находится по словам правила, места или причины и может быть возвращено. Порядок: больше разных слов, при
// равенстве свежие (ниже в архиве) сверху; на запись — место и дата, класс, причина снятия и текст правила. Нет
// архива — ничего не снимали.
func removed(w io.Writer, q query, path string) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(w, "(нет)")
		return
	}
	if err != nil {
		fmt.Fprintf(w, "(не прочитался: %v)\n", err)
		return
	}
	var hits []removedRule
	counts := q.newCounts()
	rules := parseRemoved(string(data))
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if matchFiltered(q.any, q.required, strings.Join([]string{r.where, r.class, r.reason, r.quote}, "\n")) {
			r.matched = matchedWords(q, r.where, r.class, r.reason, r.quote)
			counts.add(r.matched)
			hits = append(hits, r)
		}
	}
	if len(hits) == 0 {
		fmt.Fprintln(w, "(нет)")
		return
	}
	slices.SortStableFunc(hits, func(a, b removedRule) int { return cmp.Compare(len(b.matched), len(a.matched)) })
	weights := counts.weights(len(rules))
	if rest := q.left(len(hits) - q.show.removed); rest > 0 {
		fmt.Fprintf(w, "(совпадений %d, ниже %d лучших, ещё %d)\n", len(hits), q.show.removed, rest)
		hits = hits[:q.show.removed]
	}
	for _, r := range hits {
		head := fmt.Sprintf("removed-rules.md:%d %s", r.line, r.where)
		if r.class != "" {
			head += " [" + r.class + "]"
		}
		fmt.Fprintln(w, cut(head, q.show.width))
		reason := r.reason
		if reason == "" {
			reason = "(не указана)"
		}
		fmt.Fprintln(w, "  причина: "+q.window(reason, weights, q.show.width))
		fmt.Fprintln(w, "  правило: "+q.window(r.quote, weights, q.show.width))
	}
}
