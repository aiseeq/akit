package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// The script that draws a stripe beside every block with data-upd, and the call that starts it.
const stripesFile = "updates.js"

var (
	stripesCall    = regexp.MustCompile(`\bUpdates\s*(?:\?\.|\.)\s*watch\s*(?:\?\.\s*)?\(`)
	stripesDefined = regexp.MustCompile(`\bUpdates\s*=[^=]`)
	// Strings are matched too, so that "https://" does not begin a comment.
	stringOrComment = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|` + "`(?:[^`\\\\]|\\\\[\\s\\S])*`" + `|/\*[\s\S]*?\*/|//[^\n]*`)
)

// noStripesError tells that the page has blocks with data-upd and does not show them.
type noStripesError struct {
	missing string
	insert  string // the HTML to add
}

func (e *noStripesError) Error() string {
	return "метки data-upd на странице стоят, но полос не будет видно: " + e.missing +
		".\nВставьте перед </body>, а если страницу собирает генератор — в его шаблон:\n" + e.insert
}

// checkStripes gives a *noStripesError for a page with data-upd that lacks the script or its call.
func checkStripes(page []byte, column string) error {
	marked, script, call, err := scanStripes(page)
	if err != nil || !marked || script && call {
		return err
	}
	var missing, insert []string
	if !script {
		missing = append(missing, "не подключён "+stripesFile)
		insert = append(insert, `<script src="`+stripesFile+`"></script>`)
	}
	if !call {
		missing = append(missing, "не вызван Updates.watch")
		argument := ""
		if column != defaultColumn {
			argument = `{ column: "` + column + `" }`
		}
		insert = append(insert, `<script>Updates.watch(`+argument+`)</script>`)
	} else {
		missing[0] += " (он нужен раньше вызова Updates.watch)"
	}
	return &noStripesError{missing: strings.Join(missing, " и "), insert: strings.Join(insert, "")}
}

func scanStripes(page []byte) (marked, script, call bool, err error) {
	z := html.NewTokenizer(bytes.NewReader(page))
	inline := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); !errors.Is(err, io.EOF) {
				return false, false, false, fmt.Errorf("HTML: %w", err)
			}
			return marked, script, call, nil
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			inline = tok.Data == "script" && runs(tok)
			for _, a := range tok.Attr {
				switch {
				case a.Key == "data-upd":
					marked = true
				case a.Key == "src" && inline:
					inline = false // the text of a script with src does not run
					script = script || isStripesFile(a.Val)
				case strings.HasPrefix(a.Key, "on"):
					call = call || stripesCall.MatchString(a.Val)
				}
			}
		case html.TextToken:
			if inline {
				code := withoutComments(string(z.Raw()))
				script = script || stripesDefined.MatchString(code)
				call = call || stripesCall.MatchString(code)
			}
		case html.EndTagToken:
			inline = false
		}
	}
}

// runs tells a script from a block of data, like type="application/json".
func runs(script html.Token) bool {
	kind := strings.ToLower(strings.TrimSpace(attr(script, "type")))
	return kind == "" || kind == "module" || strings.HasSuffix(kind, "/javascript")
}

func isStripesFile(src string) bool {
	src, _, _ = strings.Cut(strings.TrimSpace(src), "#")
	src, _, _ = strings.Cut(src, "?")
	return path.Base(src) == stripesFile
}

func withoutComments(code string) string {
	return stringOrComment.ReplaceAllStringFunc(code, func(found string) string {
		if found[0] == '/' {
			return " "
		}
		return found
	})
}
