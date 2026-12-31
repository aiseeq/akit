package taskstate

import (
	"fmt"
	"regexp"

	"github.com/aiseeq/akit/v2/internal/lazyregexp"
)

// TKForm is a journal record that tk makes by itself while it carries out a command given for another ticket, like the
// other end of a link. It bears the name of who gave that command, so only its text tells it from a note of theirs.
type TKForm struct {
	status string
	text   string  // with %s for the values
	after  *TKForm // the form is a record of tk only right after one of this form
	line   *lazyregexp.Regexp
}

// The kinds of values. A record that goes on after the last value, like "блокирует release-080: ждём", is a note.
const (
	tkRef  = `([\pL\pN_](?:[\pL\pN_./~-]*[\pL\pN_])?)` // a ticket, or its key in a tracker
	tkPrio = `(CRIT|HIGH|MEDIUM|MED|LOW)`
	tkFile = `(\S+\.md)`
)

// tkForms has every form: newTKForm adds it, so a form that tk writes is one that [WrittenByTK] knows.
var tkForms []*TKForm

// The records tk makes by itself. Journals already have these texts: to change one, leave the old form and add another.
var (
	TKBlocks           = newTKForm("note", "блокирует %s", tkRef)
	TKBlockedBy        = newTKForm("note", "заблокирован %s", tkRef)
	TKBlockerElsewhere = newTKForm("note", "блокирующий %s вне tk: подними в трекере", tkRef)
	TKPrioRaised       = newTKForm("note", "приоритет %s → %s: блокирует %s", tkPrio, tkPrio, tkRef)
	TKUnlinked         = newTKForm("note", "связь с %s снята", tkRef)
	TKBlockedClosed    = newTKForm("note", "заблокированный %s закрыт, приоритет не менялся: понизь, если не нужен", tkRef)
	TKBlockedLowered   = newTKForm("note", "заблокированный %s понижен, приоритет не менялся: понизь, если не нужен", tkRef)
	TKBlockedMoved     = newTKForm("note", "заблокированный %s перенесён в %s", tkRef, tkRef)
	TKNoReason         = newTKForm("note", "без причины")
	TKBlockerClosed    = newTKForm("разблокирован", "%s: закрыт", tkRef)
	TKBlockerUnlinked  = newTKForm("разблокирован", "%s: связь снята", tkRef)
	// TKRenamed is made by tk itself only when a link has raised the priority; after a command for this very ticket it is
	// the record of that command.
	TKRenamed = newTKForm("переименован", "%s → %s", tkFile, tkFile).rightAfter(TKPrioRaised)

	_ = newTKForm("note", "блокирующий %s закрыт", tkRef) // TKBlockerClosed before December 2026
)

func newTKForm(status, text string, kinds ...string) *TKForm {
	values := make([]any, len(kinds))
	for i, kind := range kinds {
		values[i] = kind
	}
	form := &TKForm{status: status, text: text, line: newLazyRegexp(`^- \d{4}-\d{2}-\d{2} \d{1,2}:\d{2} ` + status +
		` — \S+(?: \(session \S+\))?` + tkSeparator(status) + fmt.Sprintf(regexp.QuoteMeta(text), values...) + `$`)}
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
