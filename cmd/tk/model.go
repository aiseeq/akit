package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/aiseeq/akit/v2/gitroot"
	"github.com/aiseeq/akit/v2/internal/agentend"
	"github.com/aiseeq/akit/v2/modelgrant"
	"github.com/aiseeq/akit/v2/secretmask"
	"github.com/aiseeq/akit/v2/taskstate"
	"github.com/aiseeq/akit/v2/ticketref"
	"github.com/aiseeq/akit/v2/transcript"
)

func validateModelFlags(o *options) error {
	if (o.word != "" || o.modelID != "") && o.cmd != "model" {
		return errors.New("--word/--id: flag only for model")
	}
	return nil
}

func validateModel(o *options, pos []string) error {
	if len(pos) != 2 || !ticketref.Valid(pos[0]) {
		return errors.New("model needs a ticket ID and a model name")
	}
	o.id, o.model = pos[0], pos[1]
	if !modelgrant.ValidModel(o.model) {
		return fmt.Errorf("model name %q: want one word, as the approved list gives it", o.model)
	}
	if o.modelID != "" && !modelgrant.ValidModel(o.modelID) {
		return fmt.Errorf("--id %q: want one word, the id for the provider", o.modelID)
	}
	if _, _, ok, err := transcript.ParseEventRef(o.word); err != nil {
		return fmt.Errorf("--word: %w", err)
	} else if !ok {
		return errors.New("--word needs SESSION:LINE, the line of the transcript where the user allows the model; find it with tl")
	}
	return validateActorFlag(o)
}

// declinedError is a refusal of tk itself, unlike a failure to read or write.
type declinedError string

func (e declinedError) Error() string { return string(e) }

// grantModel writes the grant into the ticket of the main tree: one in a linked worktree would go with it.
func grantModel(root string, o options, out, errout io.Writer) int {
	record, ref, err := writeModelGrant(root, o)
	var declined declinedError
	if errors.As(err, &declined) {
		fmt.Fprintf(errout, "tk: %v\n", err)
		return exitNone
	}
	if err != nil {
		return fail(errout, err)
	}
	fmt.Fprintf(out, "%s\nВ тексте вызова должна быть ровно одна такая строка:\n%s %s\n", record, modelgrant.TicketPrefix, ref)
	return 0
}

func writeModelGrant(root string, o options) (record, ref string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("home directory: %w", err)
	}
	word, err := findUserWord(home, o.word)
	if err != nil {
		return "", "", err
	}
	if root, _, err = gitroot.MainProject(root); err != nil {
		return "", "", err
	}
	project, err := normalizedRoot(root)
	if err != nil {
		return "", "", fmt.Errorf("resolve project: %w", err)
	}
	dir := filepath.Join(root, "docs/tasks")
	_, err = mutateTask(dir, o.id, func(t task) (string, error) {
		if taskstate.ClosedStatus(t.status) || isArchivedTask(t.path) {
			return "", declinedError(fmt.Sprintf("ticket %s is closed; a grant is for an open one", t.slug))
		}
		full, err := fullTicketRef(project, t.slug)
		if err != nil {
			return "", fmt.Errorf("no call could name the ticket: %w", err)
		}
		ref = full
		grant := modelgrant.Grant{Model: o.model, ID: o.modelID, Word: word.ref, At: timeStamp(), By: o.by}
		record = modelRecord(grant, word)
		return journal(setModelGrant(t.body, grant), record), nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return "", "", declinedError(fmt.Sprintf("task %q not found in %s%s", o.id, dir, elsewhereHint(root, o.id)))
	}
	return record, ref, err
}

// setModelGrant puts the grant in place of the one the model has, or after those of other models.
func setModelGrant(body string, grant modelgrant.Grant) string {
	value := strings.TrimPrefix(grant.Line(), modelgrant.HeaderPrefix)
	for _, old := range modelgrant.Grants(body) {
		if old.Model == grant.Model {
			head, rest := taskstate.Header(body)
			lines := strings.Split(head, "\n")
			lines[slices.Index(lines, old.Line())] = grant.Line()
			return strings.Join(lines, "\n") + rest
		}
	}
	return addHeaderLink(body, modelgrant.HeaderPrefix, value)
}

// modelRecord is the journal record: whoever reads it judges whether the words allow the model.
func modelRecord(grant modelgrant.Grant, word userWord) string {
	name := strings.TrimSpace(grant.Model + " " + grant.ID)
	source := "реплика пользователя"
	if word.ask {
		source = "ответ пользователя в окне вопроса (ответ ← вопрос)"
	}
	if word.pasted {
		source += "; строки с " + strings.TrimSpace(pastedLine) + " вставлены, их автор не установлен,"
	}
	text := fmt.Sprintf("%s — tl %s\n%s %s:\n%s", name, word.ref, source, word.at.Local().Format(journalStampLayout), word.text)
	if word.before != "" {
		text += "\nперед ней агент написал:\n" + word.before
	}
	if len(word.questions) > 0 {
		text += "\nвыше в том же ответе агент спросил:\n" + strings.Join(word.questions, "\n")
	}
	return journalTextRecord(grant.At, "модель", grant.By, text)
}

// journalText makes words of a talk fit for the journal, which is kept in git: it hides the secrets, keeps the line
// breaks and drops the characters a journal line cannot hold.
func journalText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.Map(func(r rune) rune {
		switch {
		case isLineEnd(r):
			return '\n'
		case r != '\t' && unicode.IsControl(r):
			return -1
		}
		return r
	}, text)
	masked, _ := secretmask.Mask(text)
	return masked
}

// userWord is a line of the user and what it answered.
type userWord struct {
	ref       string // the full session id and the line
	at        time.Time
	ask       bool     // an answer in a question window; text has the questions too
	pasted    bool     // a part of text was pasted; its lines begin with pastedLine
	text      string   // this and the words of the agent are ready for the journal, the secrets hidden
	questions []string // of the agent's message, above before
	before    string   // the end of the agent's message the line answered
}

// findUserWord reads the line from the transcript on disk: the database may not have a fresh one yet.
func findUserWord(home, ref string) (userWord, error) {
	roots := transcript.EventRootsForHome(home)
	source, line, events, err := transcript.FindEvents(ref, roots)
	if errors.Is(err, transcript.ErrNoLiveSessionOrTranscript) || errors.Is(err, os.ErrNotExist) {
		return userWord{}, declinedError(fmt.Sprintf("--word %s: %v", ref, err))
	}
	if err != nil {
		return userWord{}, fmt.Errorf("--word %s: %w", ref, err)
	}
	refuse := func(whose string) (userWord, error) {
		return userWord{}, declinedError(fmt.Sprintf("--word %s: %s; a grant needs the user's own line", ref, whose))
	}
	id, alien := transcript.UserSession(source.Path, roots.Claude)
	if alien != "" {
		return refuse(alien)
	}
	if len(events) == 0 {
		return refuse(fmt.Sprintf("no words at line %d", line))
	}
	ev, whose := transcript.UserEvent(events)
	if ev == nil {
		return refuse(whose)
	}
	word := userWord{ref: fmt.Sprintf("%s:%d", id, line), at: ev.Time, ask: ev.Role == transcript.Ask}
	word.text, word.pasted = markPasted(journalText(ev.Shown()))
	said := ev.Text
	if word.ask {
		said = ev.Answer
	}
	if nothingTyped(said) {
		return refuse("nothing but text the user pasted, its author is unknown")
	}
	if !word.ask {
		word.questions, word.before, err = agentBefore(source.Path, line)
	}
	return word, err
}

// pastedLine begins every line of pasted text in the journal: no words in the paste can pass for typed ones.
const pastedLine = "[вставка] "

// markPasted puts pastedLine in place of the tags of the pastes in text, if it has any.
func markPasted(text string) (marked string, pasted bool) {
	var blocks []string
	for _, part := range transcript.SplitPasted(text) {
		block := part.Text
		if part.Pasted {
			pasted = true
			block = pastedLine + strings.ReplaceAll(strings.Trim(block, "\n"), "\n", "\n"+pastedLine)
		}
		blocks = append(blocks, block)
	}
	if !pasted {
		return text, false
	}
	blocks = slices.DeleteFunc(blocks, func(block string) bool { return strings.TrimSpace(block) == "" })
	for i := range blocks {
		blocks[i] = strings.Trim(blocks[i], "\n")
	}
	return strings.Join(blocks, "\n"), true
}

// nothingTyped tells whether the message is a paste alone, the quotes the user put around it aside.
func nothingTyped(text string) bool {
	pasted := false
	for _, part := range transcript.SplitPasted(text) {
		if part.Pasted {
			pasted = true
		} else if strings.TrimFunc(part.Text, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Quotation_Mark, r) || r == '`' }) != "" {
			return false
		}
	}
	return pasted
}

// agentBefore gives the end of the agent's last message above the line, unless the user has spoken in between.
func agentBefore(path string, line int) (questions []string, end string, err error) {
	var message string
	_, err = transcript.Read(path, nil, func(ev transcript.Event) {
		if ev.Line >= line || ev.Sidechain {
			return
		}
		switch ev.Role {
		case transcript.User, transcript.Ask:
			message = ""
		case transcript.Agent:
			message = ev.Text
		}
	})
	if err != nil {
		return nil, "", fmt.Errorf("read what the user answered: %w", err)
	}
	// The whole message goes through the mask: a key cut in two would pass it.
	questions, end = agentend.Cut(journalText(message))
	return questions, end, nil
}
