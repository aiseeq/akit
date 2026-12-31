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

// The script that draws a stripe beside every block with data-upd. It draws once Updates.watch is called.
const stripesFile = "updates.js"

var (
	stripesWatch   = regexp.MustCompile(`\bUpdates\s*\??\.\s*watch\b`) // called, or given to an event to call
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
		".\nВставьте перед </body> (прежний такой же тег уберите), а если страницу собирает генератор — в его шаблон:\n" + e.insert
}

// stripes is what a page has for its marks. In what order its scripts run is not looked at.
type stripes struct {
	marked bool // there is data-upd
	file   bool // the script is connected
	inline bool // or is in the page
	called bool
}

// checkStripes gives a *noStripesError for a page with data-upd that lacks the script or the call.
func checkStripes(page []byte, column string) error {
	s, err := scanStripes(page)
	connected := s.file || s.inline
	if err != nil || !s.marked || connected && s.called {
		return err
	}
	var missing []string
	if !connected {
		missing = append(missing, "не подключён "+stripesFile)
	}
	if !s.called {
		missing = append(missing, "не вызван Updates.watch")
	}
	argument := ""
	if column != defaultColumn {
		argument = `{ column: "` + column + `" }`
	}
	insert := `<script>Updates.watch(` + argument + `)</script>`
	if !s.inline { // with the call goes the script, for the one there may be deferred, and the one missing is needed before the call
		insert = `<script src="` + stripesFile + `"></script>` + insert
	}
	return &noStripesError{missing: strings.Join(missing, " и "), insert: insert}
}

func scanStripes(page []byte) (stripes, error) {
	var s stripes
	z := html.NewTokenizer(bytes.NewReader(page))
	code := false // the next text is that of a script that runs
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); !errors.Is(err, io.EOF) {
				return s, fmt.Errorf("HTML: %w", err)
			}
			return s, nil
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			code = tok.Data == "script" && runs(tok)
			for _, a := range tok.Attr {
				switch {
				case a.Key == "data-upd":
					s.marked = true
				case a.Key == "src" && code:
					code = false // the text of a script with src does not run
					s.file = s.file || isStripesFile(a.Val)
				case strings.HasPrefix(a.Key, "on"):
					s.called = s.called || stripesWatch.MatchString(a.Val)
				}
			}
		case html.TextToken:
			if code {
				text := withoutCommentsAndStrings(string(z.Raw()))
				s.inline = s.inline || stripesDefined.MatchString(text)
				s.called = s.called || stripesWatch.MatchString(text)
			}
		case html.EndTagToken:
			code = false
		}
	}
}

// runs tells a script from a block of data, like type="application/json".
func runs(script html.Token) bool {
	kind := strings.ToLower(strings.TrimSpace(attr(script, "type")))
	return kind == "" || kind == "module" || strings.HasSuffix(kind, "javascript") || strings.HasSuffix(kind, "ecmascript")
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
