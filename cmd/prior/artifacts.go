package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// artifact — строка списка опубликованных артефактов: чей, название, ссылка, обновлён.
type artifact struct {
	owner, title, url, updated string
	matched                    []int
}

// artifacts — опубликованные артефакты claude.ai по названию из списка, который каждую ночь пишет ночной разбор. Порядок: больше
// разных слов в названии, потом свежее.
func artifacts(w io.Writer, q query, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(w, "(нет списка: %v)\n", err)
		return
	}
	var hits []artifact
	counts := q.newCounts()
	for l := range strings.Lines(string(data)) {
		l = strings.TrimSuffix(l, "\n")
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		f := strings.Split(l, "\t")
		if len(f) != 4 {
			fmt.Fprintln(w, "(строка не из 4 колонок: "+cut(l, briefLimits.width)+")")
			continue
		}
		a := artifact{owner: f[0], title: f[1], url: f[2], updated: f[3]}
		if a.matched = matchedWords(q, a.title); len(a.matched) > 0 {
			counts.add(a.matched)
			hits = append(hits, a)
		}
	}
	if len(hits) == 0 {
		fmt.Fprintln(w, "(нет)")
		return
	}
	slices.SortStableFunc(hits, func(a, b artifact) int {
		return cmp.Or(len(b.matched)-len(a.matched), strings.Compare(b.updated, a.updated))
	})
	weights := counts.weights(len(hits))
	for _, a := range hits[:min(len(hits), q.show.artifacts)] {
		fmt.Fprintf(w, "«%s» %s %s (%s)\n", q.window(a.title, weights, q.show.width), a.url, a.updated, a.owner)
	}
	if rest := q.left(len(hits) - q.show.artifacts); rest > 0 {
		fmt.Fprintf(w, "(ещё %d)\n", rest)
	}
}

// memory — файл памяти пространства и его совпадения со словами.
type memory struct {
	file, description, hit string
	matched                []int // номера слов запроса, которые нашлись в файле
	hits                   int   // совпавших строк
}

// memories — память пространств (~/.claude/projects/*/memory, кроме оглавлений MEMORY.md). Слова ищутся в имени файла,
// описании и тексте, без служебных полей шапки. Порядок: больше разных слов, потом больше строк. На файл — строка: пометка
// «архив» (память не действует без записи в инструкциях), путь, описание и место текста с наибольшим числом слов.
func memories(w io.Writer, q query, projects string) {
	files, err := filepath.Glob(filepath.Join(projects, "*", "memory", "*.md"))
	if err != nil || len(files) == 0 {
		fmt.Fprintln(w, "(нет файлов памяти)")
		return
	}
	var hits []memory
	counts := q.newCounts()
	for _, f := range files {
		if filepath.Base(f) == "MEMORY.md" {
			continue
		}
		m, err := readMemory(f, q)
		if err != nil {
			fmt.Fprintf(w, "(%v)\n", err)
			continue
		}
		if len(m.matched) > 0 {
			counts.add(m.matched)
			m.file = strings.TrimPrefix(f, projects+"/")
			hits = append(hits, m)
		}
	}
	if len(hits) == 0 {
		fmt.Fprintln(w, "(нет)")
		return
	}
	slices.SortStableFunc(hits, func(a, b memory) int { return cmp.Or(len(b.matched)-len(a.matched), b.hits-a.hits) })
	weights := counts.weights(len(hits))
	for _, m := range hits[:min(len(hits), q.show.memories)] {
		fmt.Fprintln(w, "архив: "+m.file+": "+q.windows(m.description, strings.TrimSpace(m.hit), weights))
	}
	if rest := q.left(len(hits) - q.show.memories); rest > 0 {
		fmt.Fprintf(w, "(ещё %d)\n", rest)
	}
}

// readMemory разбирает файл памяти: из шапки между «---» берутся name и description, остальное — текст.
func readMemory(path string, q query) (memory, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return memory{}, nil
	}
	if err != nil {
		return memory{}, fmt.Errorf("память не прочиталась: %w", err)
	}
	var m memory
	texts := []string{filepath.Base(path)}
	head, best := false, 0
	for i, l := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		switch {
		case i == 0 && l == "---":
			head = true
			continue
		case head && l == "---":
			head = false
			continue
		case head && strings.HasPrefix(l, "description:"):
			m.description = strings.Trim(strings.TrimSpace(strings.TrimPrefix(l, "description:")), `"`)
			texts = append(texts, m.description)
			continue
		case head && strings.HasPrefix(l, "name:"):
			texts = append(texts, l)
			continue
		case head:
			continue
		}
		texts = append(texts, l)
		if n := len(matchedWords(q, l)); n > 0 {
			m.hits++
			if n > best {
				best, m.hit = n, l
			}
		}
	}
	m.matched = matchedWords(q, texts...)
	return m, nil
}
