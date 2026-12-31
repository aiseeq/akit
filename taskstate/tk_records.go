package taskstate

import (
	"fmt"
	"regexp"

	"github.com/aiseeq/akit/v2/internal/lazyregexp"
	"github.com/aiseeq/akit/v2/ticketref"
)

// TKForm is a journal record that tk makes by itself while it carries out a command given for another ticket, like the
// other end of a link. It bears the name of who gave that command, so only its text tells it from a note of theirs.
type TKForm struct {
	status string
	text   string  // with %s for the values
	after  *TKForm // the form is a record of tk only right after one of this form
	line   *lazyregexp.Regexp
}

// The kinds of values, each as wide as what tk puts there and no wider: "блокирует сборку" and "блокирует release-080: ждём"
// are notes.
const (
	tkRef  = `((?:(?:home|git|work)/|(?:git|work)/[^/]+/)?` + ticketref.SlugPattern + `)`
	tkKey  = `(.*\S.*)`                                               // a tracker may give any key
	tkGone = `(\S+|(?:git|work)/[^/]+/` + ticketref.SlugPattern + `)` // a ticket or its key; no person writes such a status
	tkPrio = `([A-Z]+)`
	tkFile = `(\S+)`
)

// tkForms has every form: newTKForm adds it, so a form that tk writes is one that [WrittenByTK] knows.
var tkForms []*TKForm

// The records tk makes by itself. Journals already have these texts: to change one, leave the old form and add another.
var (
	TKBlocks           = newTKForm("note", "блокирует %s", tkRef)
	TKBlockedBy        = newTKForm("note", "заблокирован %s", tkRef)
	TKBlockerElsewhere = newTKForm("note", "блокирующий %s вне tk: подними в трекере", tkKey)
	TKPrioRaised       = newTKForm("note", "приоритет %s → %s: блокирует %s", tkPrio, tkPrio, tkRef)
	TKUnlinked         = newTKForm("note", "связь с %s снята", tkRef)
	TKBlockedClosed    = newTKForm("note", "заблокированный %s закрыт, приоритет не менялся: понизь, если не нужен", tkRef)
	TKBlockedLowered   = newTKForm("note", "заблокированный %s понижен, приоритет не менялся: понизь, если не нужен", tkRef)
	TKBlockedMoved     = newTKForm("note", "заблокированный %s перенесён в %s", tkRef, tkKey)
	TKNoReason         = newTKForm("note", "без причины")
	TKBlockerClosed    = newTKForm("разблокирован", "%s: закрыт", tkGone)
	TKBlockerUnlinked  = newTKForm("разблокирован", "%s: связь снята", tkGone)
	// TKRenamed is made by tk itself only when a link has raised the priority; after a command for this very ticket it is
	// the record of that command.
	TKRenamed = newTKForm("переименован", "%s → %s", tkFile, tkFile).rightAfter(TKPrioRaised)

	// Written before December 2026, where TKBlockerClosed and TKBlockerUnlinked are now.
	_ = newTKForm("note", "блокирующий %s закрыт", tkRef)
	_ = newTKForm("note", "связь с %s снята", `(`+ticketref.TrackerKeyPattern+`)`)
)

func newTKForm(status, text string, kinds ...string) *TKForm {
	values := make([]any, len(kinds))
	for i, kind := range kinds {
		values[i] = kind
	}
	form := &TKForm{status: status, text: text, line: newLazyRegexp(`^- \d{4}-\d{2}-\d{2} \d{2}:\d{2} ` + status +
		` — \S+` + tkSeparator(status) + fmt.Sprintf(regexp.QuoteMeta(text), values...) + `$`)}
	tkForms = append(tkForms, form)
	return form
}

func (f *TKForm) rightAfter(other *TKForm) *TKForm {
	f.after = other
	return f
}

// tkSeparator stands between the author and the text.
func tkSeparator(status string) string {
	if status == "разблокирован" {
		return " — "
	}
	return ": "
}

// Record is the line of the journal, with stamp as in [JournalRecord].
func (f *TKForm) Record(stamp, author string, values ...string) string {
	return "- " + stamp + " " + f.status + " — " + author + tkSeparator(f.status) + f.Text(values...)
}

// Text is what the record says, without its time and author.
func (f *TKForm) Text(values ...string) string {
	args := make([]any, len(values))
	for i, value := range values {
		args[i] = value
	}
	return fmt.Sprintf(f.text, args...)
}

// Values reads from the first line of a record what [TKForm.Record] was given; ok is false when the line has another form.
func (f *TKForm) Values(line string) (values []string, ok bool) {
	match := f.line.FindStringSubmatch(line)
	if match == nil {
		return nil, false
	}
	return match[1:], true
}

// WrittenByTK tells the records tk has made by itself from what a person or a session did with this ticket or wrote in it.
// It takes all the [JournalRecords] of the ticket, as one record may depend on that before it, and the index of the one asked about.
func WrittenByTK(records []JournalRecord, index int) bool {
	for _, form := range tkForms {
		if form.made(records, index) {
			return true
		}
	}
	return false
}

func (f *TKForm) made(records []JournalRecord, index int) bool {
	if index < 0 || index >= len(records) {
		return false
	}
	record := records[index]
	if record.Status != f.status || record.Continued {
		return false
	}
	_, ok := f.Values(record.Line)
	return ok && (f.after == nil || f.after.made(records, index-1))
}
