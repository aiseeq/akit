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

// The script that draws a stripe beside every block with data-upd. It draws from a call of Updates.watch on.
const stripesFile = "updates.js"

var (
	stripesCall    = regexp.MustCompile(`\bUpdates\s*(?:\?\.|\.)\s*watch\s*(?:\?\.\s*)?\(`)
	stripesDefined = regexp.MustCompile(`\bUpdates\s*=[^=]`)
	runsLater      = regexp.MustCompile(`\b(?:addEventListener|onload|setTimeout|requestAnimationFrame|then|await)\b`)
	// A template is matched too, so that "https://" in it does not begin a comment.
	stringOrComment = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|` + "`(?:[^`\\\\]|\\\\[\\s\\S])*`" + `|/\*[\s\S]*?\*/|//[^\n]*`)
)

// noStripesError tells that the page has blocks with data-upd and does not show them.
type noStripesError struct {
	missing string
	insert  string // the HTML to add
	instead string // what it takes the place of
}

func (e *noStripesError) Error() string {
	return "метки data-upd на странице стоят, но полос не будет видно: " + e.missing +
		".\nВставьте перед </body>" + e.instead + ", а если страницу собирает генератор — в его шаблон:\n" + e.insert
}

// checkStripes gives a *noStripesError for a page with data-upd that does not draw the stripes.
func checkStripes(page []byte, column string) error {
	s, err := scanStripes(page, column)
	if err != nil || !s.marked || s.drawn || s.calledLater && s.connected {
		return err
	}
	var missing []string
	if !s.connected {
		missing = append(missing, "не подключён "+stripesFile)
	}
	if !s.called {
		missing = append(missing, "не вызван Updates.watch")
	} else if s.connected {
		missing = append(missing, "Updates.watch вызван раньше, чем загружен "+stripesFile+" или открыт столбец "+column)
	}
	argument := ""
	if column != defaultColumn {
		argument = `{ column: "` + column + `" }`
	}
	insert, instead := `<script>Updates.watch(`+argument+`)</script>`, ""
	switch {
	case s.connected && !s.ready:
		instead = " вместо прежнего подключения и вызова"
	case s.called:
		instead = " вместо прежнего вызова"
	}
	if !s.ready {
		insert = `<script src="` + stripesFile + `"></script>` + insert
	}
	return &noStripesError{missing: strings.Join(missing, " и "), insert: insert, instead: instead}
}

// stripes is what the scripts of a page do for its marks, in the order the browser runs them.
type stripes struct {
	marked      bool // the page has data-upd
	connected   bool // the script is on the page, at once or later
	ready       bool // the script has run by this place of the page
	column      bool // the column is open by this place of the page
	called      bool
	calledLater bool // by a module or a handler, when the whole page is there
	drawn       bool
}

func (s *stripes) call(later bool) {
	s.called = true
	s.calledLater = s.calledLater || later
	s.drawn = s.drawn || s.ready && s.column
}

func (s *stripes) connect(later bool) {
	s.connected = true
	s.ready = s.ready || !later
}

func scanStripes(page []byte, column string) (stripes, error) {
	var s stripes
	var script *html.Token // the one whose text comes next
	z := html.NewTokenizer(bytes.NewReader(page))
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); !errors.Is(err, io.EOF) {
				return s, fmt.Errorf("HTML: %w", err)
			}
			return s, nil
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			s.marked = s.marked || hasAttr(tok, "data-upd")
			s.column = s.column || matches(tok, column)
			for _, a := range tok.Attr {
				if strings.HasPrefix(a.Key, "on") && stripesCall.MatchString(a.Val) {
					s.call(true)
				}
			}
			script = nil
			if tok.Data != "script" || !runs(tok) {
				continue
			}
			if !hasAttr(tok, "src") {
				script = &tok
			} else if isStripesFile(attr(tok, "src")) {
				s.connect(isModule(tok) || hasAttr(tok, "defer") || hasAttr(tok, "async"))
			}
		case html.TextToken:
			if script == nil {
				continue
			}
			code := withoutCommentsAndStrings(string(z.Raw()))
			if stripesDefined.MatchString(code) {
				s.connect(isModule(*script))
			}
			if stripesCall.MatchString(code) {
				s.call(isModule(*script) || runsLater.MatchString(code))
			}
		case html.EndTagToken:
			script = nil
		}
	}
}

// runs tells a script from a block of data, like type="application/json".
func runs(script html.Token) bool {
	kind := scriptType(script)
	return kind == "" || kind == "module" || strings.HasSuffix(kind, "javascript") || strings.HasSuffix(kind, "ecmascript")
}

func isModule(script html.Token) bool { return scriptType(script) == "module" }

func scriptType(script html.Token) string {
	return strings.ToLower(strings.TrimSpace(attr(script, "type")))
}

func hasAttr(tok html.Token, key string) bool {
	for _, a := range tok.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func isStripesFile(src string) bool {
	src, _, _ = strings.Cut(strings.TrimSpace(src), "#")
	src, _, _ = strings.Cut(src, "?")
	return path.Base(src) == stripesFile
}

func withoutCommentsAndStrings(code string) string {
	return stringOrComment.ReplaceAllStringFunc(code, func(found string) string {
		switch found[0] {
		case '/':
			return " "
		case '`':
			return found // its ${} are code
		}
		return `""`
	})
}
