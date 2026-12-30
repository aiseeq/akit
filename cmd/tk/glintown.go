package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/aiseeq/akit/v2/taskstate"
)

// A high or critical finding holds done until an open ticket of its own names it; the common debt ticket is for the
// lesser ones. The ticket names the finding by a line of its text, which the refusal prints ready to copy.

const ownFindingPrefix = "Находка glint: "

var (
	ownFindingRE   = regexp.MustCompile("^(?:[-*>`\\s]|[0-9]+[.)]\\s)*" + ownFindingPrefix + "([^`]+?)[`\\s]*$")
	findingDigitRE = regexp.MustCompile(`[0-9]+`)
)

// serious tells a high or critical finding. A severity unknown here is one too: a word glint has changed must not open done.
func (f glintFinding) serious() bool {
	return !slices.Contains([]string{"medium", "low", "info"}, strings.ToLower(f.Severity))
}

// key identifies the finding as a baseline of glint does: by the rule, the file, the text of the code line and the message
// without its numbers; the function, where glint names it, tells equal lines apart. An edit above the line does not change
// it. Findings equal in all of that share a key, and as many open tickets with it are needed.
func (f glintFinding) key() string {
	oneLine := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	text := oneLine(f.Code) + "\n" + findingDigitRE.ReplaceAllString(oneLine(f.Message), "#")
	if f.Context.Function != "" {
		text += "\n" + f.Context.Function
	}
	sum := sha256.Sum256([]byte(text))
	return f.Rule + " " + f.File + " " + hex.EncodeToString(sum[:6])
}

// ownFinding is the key of the finding a ticket is for: the first one its text names. Later ones do not count, as a ticket
// is for one finding; nor does the journal, which quotes the output of other work.
func ownFinding(body string) string {
	for line, code := range taskstate.Lines(body) {
		if !code && strings.TrimRight(line, " \t\r") == "## Журнал" {
			break
		}
		if m := ownFindingRE.FindStringSubmatch(line); m != nil {
			return m[1]
		}
	}
	return ""
}

// splitGlintFindings gives the serious findings no open ticket is for, the slugs of the tickets the others have, and the
// lesser findings. A ticket answers for one finding, also when two have the same key; the ticket being closed for none.
func splitGlintFindings(findings []glintFinding, tickets []task, closing string) (bare []glintFinding, own []string, lesser []glintFinding) {
	free := map[string][]string{}
	for i := range tickets {
		t := &tickets[i]
		if key := ownFinding(t.body); key != "" && t.slug != closing && openStatus(t.status) {
			free[key] = append(free[key], t.slug)
		}
	}
	for _, f := range findings {
		key := f.key()
		switch {
		case !f.serious():
			lesser = append(lesser, f)
		case len(free[key]) > 0:
			own, free[key] = append(own, free[key][0]), free[key][1:]
		default:
			bare = append(bare, f)
		}
	}
	slices.Sort(own)
	return bare, own, lesser
}

func refuseBareFindings(w io.Writer, bare []glintFinding) {
	const most = 20
	fmt.Fprintf(w, "tk: glint: %d high or critical findings without an open ticket of their own; --glint-debt does not cover them. Fix each, or open a ticket for it with its line below on a line of its own in the text, not in the journal; a ticket covers one finding, and the one being closed covers none. A false finding gets a ticket in glint and an exception on its line\n", len(bare))
	for _, f := range bare[:min(len(bare), most)] {
		fmt.Fprintf(w, "%s %s:%d %s\n  %s%s\n", f.Severity, f.File, f.Line, f.Rule, ownFindingPrefix, f.key())
	}
	if len(bare) > most {
		fmt.Fprintf(w, "… and %d more\n", len(bare)-most)
	}
}

// linkSerious links the serious findings to the open tickets of the folder of t and refuses those without one. done calls
// it twice, the second time under the lock of the folder: the checks take minutes, and a ticket may change meanwhile.
func linkSerious(t *task, findings []glintFinding, errout io.Writer) (own []string, lesser []glintFinding, bare, code int) {
	var tickets []task
	if slices.ContainsFunc(findings, glintFinding.serious) {
		var err error
		if tickets, err = load(filepath.Dir(t.path)); err != nil {
			return nil, nil, 0, fail(errout, err)
		}
	}
	unlinked, own, lesser := splitGlintFindings(findings, tickets, t.slug)
	if len(unlinked) > 0 {
		refuseBareFindings(errout, unlinked)
		code = exitNone
	}
	return own, lesser, len(unlinked), code
}
