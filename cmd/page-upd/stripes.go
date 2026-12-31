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
	handlers       = regexp.MustCompile(`\b(?:addEventListener|onload|setTimeout|requestAnimationFrame|then|await)\b`)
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
	if err != nil || !s.marked || s.draws() {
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

// when is the turn of a script or a call: at once, then deferred scripts and modules in the order of the page, then events.
type when int

const (
	atOnce when = iota
	deferred
	onEvent
)

// stripes is what the scripts of a page do for its marks.
type stripes struct {
	marked        bool // the page has data-upd
	column        bool // the column is open by this place of the page
	connected     bool // the script is on the page
	ready         bool // the script has run by this place of the page
	readyDeferred bool // or will have run by the turn of a module here
	called        bool
	calledModule  bool
	calledOnEvent bool
	drawn         bool
}

func (s *stripes) draws() bool {
	return s.drawn || s.calledModule && s.ready || s.calledOnEvent && s.connected
}

func (s *stripes) call(turn when) {
	s.called = true
	switch turn {
	case atOnce:
		s.drawn = s.drawn || s.ready && s.column
	case deferred:
		s.calledModule = true
		s.drawn = s.drawn || s.readyDeferred
	case onEvent:
		s.calledOnEvent = true
	}
}

// connect takes onEvent for an async script: only the load event is sure to come after it.
func (s *stripes) connect(turn when) {
	s.connected = true
	s.ready = s.ready || turn == atOnce
	s.readyDeferred = s.readyDeferred || turn == deferred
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
					s.call(onEvent)
				}
			}
			script = nil
			if tok.Data != "script" || !runs(tok) {
				continue
			}
			if !hasAttr(tok, "src") {
				script = &tok
			} else if isStripesFile(attr(tok, "src")) {
				s.connect(turnOfFile(tok))
			}
		case html.TextToken:
			if script == nil {
				continue
			}
			code := withoutCommentsAndStrings(string(z.Raw()))
			turn := atOnce
			if scriptType(*script) == "module" {
				turn = deferred
			}
			if stripesDefined.MatchString(code) {
				s.connect(turn)
			}
			if stripesCall.MatchString(code) {
				if handlers.MatchString(code) { // the call is taken for one of a handler: telling them apart needs a parser of JavaScript
					turn = onEvent
				}
				s.call(turn)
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

func turnOfFile(script html.Token) when {
	switch {
	case hasAttr(script, "async"):
		return onEvent
	case hasAttr(script, "defer"), scriptType(script) == "module":
		return deferred
	}
	return atOnce
}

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
		switch {
		case found[0] == '/':
			return " "
		case found[0] == '`' && strings.Contains(found, "${"):
			return found // what is in ${} is code
		}
		return `""`
	})
}
