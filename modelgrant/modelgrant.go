// Package modelgrant reads grants of a model outside the approved list: a line in the header of a tk ticket, written
// by tk model on the word of the user, lets the work on that ticket run on that model.
//
// The caller has the text it starts the work with, a prompt or a brief, and the model:
//
//	grant, err := modelgrant.Find(text, "nova")
//	var refusal *modelgrant.Refusal
//	switch {
//	case err == nil: // run on grant.ID, log grant.Ticket and grant.Word
//	case errors.As(err, &refusal) && refusal.Reason == modelgrant.TicketClosed:
//	}
package modelgrant

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/aiseeq/akit/v2/gitroot"
	"github.com/aiseeq/akit/v2/models"
	"github.com/aiseeq/akit/v2/taskstate"
	"github.com/aiseeq/akit/v2/ticketref"
)

// HeaderPrefix starts the line of a grant in the header of a ticket.
const HeaderPrefix = "Модель: "

// TicketPrefix starts the line of a call that names its ticket: Тикет: PROJECT/SLUG.
const TicketPrefix = "Тикет:"

// Grant lets the work on one ticket run on one model.
type Grant struct {
	Model string
	ID    string // the id for the provider, empty when it was not given
	Word  string // the line of the user in a transcript, SESSION:LINE as tl takes it
	At    string // when it was granted: 2006-01-02 15:04, local
	By    string // who ran tk model
	// Ticket is the reference of the text given to Find; empty from Grants.
	Ticket string
}

// Reason is why there is no grant.
type Reason string

// The reasons of a Refusal.
const (
	NoTicketLine       Reason = "no-ticket-line"       // no line of the text names a ticket
	SeveralTicketLines Reason = "several-ticket-lines" // which ticket the work belongs to is not told
	BadTicketLine      Reason = "bad-ticket-line"      // the line gives a path, a bare slug or more than the reference
	TicketNotFound     Reason = "ticket-not-found"     // no such project or no such ticket in it
	TicketClosed       Reason = "ticket-closed"
	ModelNotGranted    Reason = "model-not-granted"
	// TicketUnreadable says nothing of the grant: the tickets of the project could not be read.
	TicketUnreadable Reason = "ticket-unreadable"
)

// Refusal is the error of Find.
type Refusal struct {
	Reason Reason
	Ticket string // the reference of the text, empty when there is not one
	Err    error
}

func (r *Refusal) Error() string { return r.Err.Error() }

// Unwrap gives the cause.
func (r *Refusal) Unwrap() error { return r.Err }

var modelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+\[\]-]*$`)

// ValidModel tells whether name can be the name or the id of a model in a grant.
func ValidModel(name string) bool { return modelRE.MatchString(name) }

var grantRE = regexp.MustCompile(`^` + HeaderPrefix + `(\S+)(?: (\S+))? — tl ([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}:[1-9][0-9]*), (\d{4}-\d{2}-\d{2} \d{2}:\d{2}), (\S+)$`)

// Line is the grant as the header of a ticket keeps it.
func (g Grant) Line() string {
	name := g.Model
	if g.ID != "" {
		name += " " + g.ID
	}
	return fmt.Sprintf("%s%s — tl %s, %s, %s", HeaderPrefix, name, g.Word, g.At, g.By)
}

// Grants are the grants in the header of a ticket; a line of another form is none.
func Grants(body string) []Grant {
	head, _ := taskstate.Header(body)
	var grants []Grant
	for line := range strings.SplitSeq(head, "\n") {
		if m := grantRE.FindStringSubmatch(line); m != nil {
			grants = append(grants, Grant{Model: m[1], ID: m[2], Word: m[3], At: m[4], By: m[5]})
		}
	}
	return grants
}

// Find gives the grant of model, its name or granted id, to the ticket that text names. The text must have exactly one
// line «Тикет: PROJECT/SLUG», with a reference of package ticketref. An indent, a list marker, the mark of a heading,
// bold, italic and backticks may stand around it; a slug in a path, a quote or a code block names nothing. The ticket is looked up from any folder, in the main tree of the project, and must be open. The error is a
// *Refusal.
func Find(text, model string) (Grant, error) {
	ref, err := ticketOf(text)
	if err != nil {
		return Grant{}, err
	}
	refuse := func(reason Reason, err error) (Grant, error) {
		return Grant{}, &Refusal{Reason: reason, Ticket: ref, Err: err}
	}
	project, id, err := ticketref.Resolve(ref)
	var none *ticketref.NoProjectError
	if errors.As(err, &none) {
		return refuse(TicketNotFound, fmt.Errorf("ticket %s: %w", ref, err))
	}
	if err == nil {
		project, err = mainTree(project)
	}
	if err != nil {
		return refuse(TicketUnreadable, fmt.Errorf("ticket %s: %w", ref, err))
	}
	ticket, err := taskstate.FindWithArchive(project, id)
	if err == os.ErrNotExist { // not errors.Is: a wrapped one is a file that has gone during the search
		return refuse(TicketNotFound, fmt.Errorf("ticket %s is not in %s", ref, filepath.Join(project, "docs", "tasks")))
	}
	if err != nil {
		return refuse(TicketUnreadable, fmt.Errorf("ticket %s: %w", ref, err))
	}
	if taskstate.ClosedStatus(ticket.Status) {
		return refuse(TicketClosed, fmt.Errorf("ticket %s is closed: a grant lasts while its ticket is open", ref))
	}
	body, err := os.ReadFile(ticket.Path)
	if err != nil {
		return refuse(TicketUnreadable, fmt.Errorf("ticket %s: %w", ref, err))
	}
	grant, ok := grantOf(Grants(string(body)), model)
	if !ok {
		return refuse(ModelNotGranted, fmt.Errorf("ticket %s grants no model %q", ref, model))
	}
	grant.Ticket = ref
	return grant, nil
}

func grantOf(grants []Grant, model string) (Grant, bool) {
	for _, grant := range grants {
		if grant.Model == model {
			return grant, true
		}
	}
	for _, grant := range grants {
		if grant.ID != "" && models.Normalize(grant.ID) == models.Normalize(model) {
			return grant, true
		}
	}
	return Grant{}, false
}

// listRE is the markers of list items before the text of a line. More than four spaces after a marker begin code.
var listRE = regexp.MustCompile(`^(?:(?:[-*+]|[0-9]{1,9}[.)])(?: {1,4}|\t))+`)

// headingRE is the mark of a heading.
var headingRE = regexp.MustCompile(`^#{1,6}[ \t]+`)

// ticketLineRE takes bold, italic and code marks around the prefix or the whole line. An underscore right after the
// colon is a mark only before a space: the name of a project may begin with one.
var ticketLineRE = regexp.MustCompile("^[*_`]*" + strings.TrimSuffix(TicketPrefix, ":") + "[*_`]*:(?:[*`]+|_+[ \t])?(.*)$")

// ticketLine is what the line, without its markers, gives after «Тикет:».
func ticketLine(line string) (value string, ok bool) {
	m := ticketLineRE.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	return strings.TrimSpace(strings.TrimRight(strings.TrimLeft(strings.TrimSpace(m[1]), "*`"), "*_`")), true
}

// codeIndent is how much deeper than the text around it a line has to stand to be code.
const codeIndent = 4

// blocks follows the lists and the code blocks of a Markdown text line by line.
type blocks struct {
	items  []int  // the columns where the text of the open list items begins, the outer first
	fence  string // what opened the code block the line is in, empty outside one
	opened int    // the line of that fence
}

// next is the text of the line without its indent and markers, and whether it is code: in a block or by its indent.
// The lines that open and close a block have no text.
func (b *blocks) next(line string, number int) (text string, code bool) {
	text = strings.TrimSpace(line)
	if text == "" {
		return "", false
	}
	indent := line[:strings.Index(line, text)]
	for b.fence == "" && len(b.items) > 0 && column(indent) < b.items[len(b.items)-1] {
		b.items = b.items[:len(b.items)-1]
	}
	base := 0
	if len(b.items) > 0 {
		base = b.items[len(b.items)-1]
	}
	code = column(indent) >= base+codeIndent
	if b.fence != "" && !code && closesFence(text, b.fence) {
		b.fence = ""
		return "", false
	}
	list := listRE.FindString(text)
	text = text[len(list):]
	if b.fence == "" && !code {
		if list != "" && strings.Trim(text, "-* \t") != "" { // a row of marks alone is a rule across the page
			b.items = append(b.items, column(indent+list))
		}
		if b.fence = openingFence(text); b.fence != "" {
			b.opened = number
			return "", false
		}
	}
	return text[len(headingRE.FindString(text)):], code || b.fence != ""
}

// column is the width of text with its tabs, which lead to the next multiple of four.
func column(text string) int {
	width := 0
	for _, char := range text {
		width++
		if char == '\t' {
			width = (width + 3) / 4 * 4
		}
	}
	return width
}

// ticketOf is the reference in the only ticket line of text.
func ticketOf(text string) (string, error) {
	var values []string
	var b blocks
	hidden, indented := 0, 0 // the line of the block that has a ticket line, and a ticket line that is code by its indent
	number := 0
	for line := range strings.SplitSeq(text, "\n") {
		number++
		content, code := b.next(line, number)
		value, ok := ticketLine(content)
		switch {
		case !ok:
		case !code:
			values = append(values, value)
		case b.fence != "":
			hidden = b.opened
		default:
			indented = number
		}
	}
	switch {
	case len(values) == 0 && hidden > 0:
		state := ""
		if b.fence != "" && hidden == b.opened {
			state = " and is not closed"
		}
		return "", &Refusal{Reason: NoTicketLine, Err: fmt.Errorf("the line «%s …» is inside the code block that opens at line %d%s: put it outside", TicketPrefix, hidden, state)}
	case len(values) == 0 && indented > 0:
		return "", &Refusal{Reason: NoTicketLine, Err: fmt.Errorf("the line «%s …» at line %d is indented as code: put it at the start of the line", TicketPrefix, indented)}
	case len(values) == 0:
		return "", &Refusal{Reason: NoTicketLine, Err: errors.New("the text has no line «" + TicketPrefix + " PROJECT/SLUG»")}
	case len(values) > 1:
		return "", &Refusal{Reason: SeveralTicketLines, Err: fmt.Errorf("the text has %d lines «%s …», want one", len(values), TicketPrefix)}
	}
	if !strings.Contains(values[0], "/") || !ticketref.Valid(values[0]) {
		return "", &Refusal{Reason: BadTicketLine, Err: fmt.Errorf("the line «%s %s» names no ticket: want PROJECT/SLUG and nothing more", TicketPrefix, values[0])}
	}
	return values[0], nil
}

// openingFence is the run of ` or ~ that opens a code block of Markdown, empty for another line. A line with more
// backticks after the run is code within the line.
func openingFence(content string) string {
	for _, char := range []string{"`", "~"} {
		rest := strings.TrimLeft(content, char)
		if mark := content[:len(content)-len(rest)]; len(mark) >= 3 && (char == "~" || !strings.Contains(rest, char)) {
			return mark
		}
	}
	return ""
}

// closesFence tells whether text is a run of the same character, no shorter than the one that opened the block.
func closesFence(text, fence string) bool {
	return strings.HasPrefix(text, fence) && strings.Trim(text, fence[:1]) == ""
}

// mainTree leads from a linked worktree to the main one, where tk model writes.
func mainTree(project string) (string, error) {
	info, err := os.Lstat(filepath.Join(project, ".git"))
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.IsDir() {
		return project, nil
	}
	if err != nil {
		return "", fmt.Errorf("find the main tree: %w", err)
	}
	project, _, err = gitroot.MainProject(project)
	return project, err
}
