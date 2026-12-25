package edit

import (
	"fmt"
	"regexp"
	"strings"
)

// escapeMeans — что значит знак после обратной черты в строке, взятой в кавычки. Агент, который собирает команду
// внутри такой строки, экранирует лишний раз, и в OLD вместо перевода строки приходят два знака: черта и n.
var escapeMeans = map[byte]string{'n': "\n", 't': "\t", '"': `"`, '\'': "'", '`': "`", '$': "$"}

// escapedText — буквальные \n и \t в ненайденном OLD: где лежит тот же текст, если прочесть его знаки с чертой как в
// строке в кавычках. Часть их может быть в файле буквально, как "\n" в коде, поэтому каждый сверяется в обоих видах.
type escapedText struct {
	literal string // какие знаки буквально есть в OLD: «\n», «\t» или «\n and \t»; пусто — ни одного
	real    string // чем они оказались в файле: переводы строк, табы или та же черта, но одна
	found   int
	err     error // сверить не вышло: в OLD байты не из UTF-8
	hits    []Hit
}

func (p *Plan) escaped(e Edit) escapedText {
	lineBreak, tab := strings.Contains(e.Old, `\n`), strings.Contains(e.Old, `\t`)
	res := escapedText{literal: both(lineBreak, `\n`, tab, `\t`)}
	if res.literal == "" {
		return res
	}
	expr, plain := escapedPattern(e.Old)
	pattern, err := regexp.Compile(expr)
	if err != nil {
		res.err = err
		return res
	}
	for _, name := range e.Files {
		text := p.files[name].cur
		if !strings.Contains(text, plain) {
			continue
		}
		var lines []int
		line, at := 1, 0
		for _, m := range pattern.FindAllStringIndex(text, -1) {
			if res.real == "" {
				res.real = escapedMeaning(e.Old, text[m[0]:m[1]])
			}
			line += strings.Count(text[at:m[0]], "\n")
			at = m[0]
			lines = append(lines, line)
		}
		if len(lines) > 0 {
			res.found += len(lines)
			res.hits = append(res.hits, Hit{File: name, Lines: lines})
		}
	}
	return res
}

// escapedPattern находит OLD, в котором каждый знак с чертой стоит либо как есть, либо тем, что он значит. plain —
// самый длинный кусок OLD без таких знаков: без него в файле нет и всего текста.
func escapedPattern(old string) (pattern, plain string) {
	var b strings.Builder
	for {
		piece, _, _ := strings.Cut(old, `\`)
		b.WriteString(regexp.QuoteMeta(piece))
		if len(piece) > len(plain) {
			plain = piece
		}
		old = old[len(piece):]
		if old == "" {
			return b.String(), plain
		}
		next := strings.TrimLeft(old, `\`)
		run := len(old) - len(next) // черт подряд: каждая стоит сама за себя или экранирует соседнюю
		old = next
		if next == "" || escapeMeans[next[0]] == "" {
			b.WriteString(backslashes(run))
			continue
		}
		fmt.Fprintf(&b, "(?:%s%s|%s%s)", backslashes(run), regexp.QuoteMeta(next[:1]), backslashes(run-1), regexp.QuoteMeta(escapeMeans[next[0]]))
		old = next[1:]
	}
}

// backslashes находит столько черт, сколько остаётся от n, если часть их парами означает одну.
func backslashes(n int) string { return fmt.Sprintf(`\\{%d,%d}`, (n+1)/2, n) }

func escapedMeaning(old, found string) string {
	more := func(s string) bool { return strings.Count(found, s) > strings.Count(old, s) }
	if real := both(more("\n"), "line breaks", more("\t"), "tabs"); real != "" {
		return "real " + real + " in their place"
	}
	return "one backslash less"
}

// answer дополняет отказ; пусто — буквальных знаков нет.
func (x escapedText) answer() string {
	switch {
	case x.literal == "":
		return ""
	case x.err != nil:
		return fmt.Sprintf("; it has literal %s, taken as typed; not looked for with real ones: %v", x.literal, x.err)
	case x.found == 0:
		return fmt.Sprintf("; it has literal %s, taken as typed, and is not there with real ones either", x.literal)
	}
	return fmt.Sprintf("; it has literal %s, taken as typed: with %s there is %s at %s; type OLD and NEW exactly as in the file, best as a block in a heredoc (<<'EOF')",
		x.literal, x.real, matches(x.found), hitList(x.hits))
}

func matches(n int) string {
	if n == 1 {
		return "1 match"
	}
	return fmt.Sprintf("%d matches", n)
}

func both(a bool, first string, b bool, second string) string {
	switch {
	case a && b:
		return first + " and " + second
	case a:
		return first
	case b:
		return second
	}
	return ""
}
