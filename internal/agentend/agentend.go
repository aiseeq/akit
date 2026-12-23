// Package agentend cuts the end of an agent's message, the context for the line with which the user answered it.
package agentend

import "strings"

// Runes is how much of the end of a message is shown.
const Runes = 1500

const (
	maxQuestions     = 5
	maxQuestionRunes = 300
)

// Cut gives the last Runes of a message and the questions asked above them.
func Cut(message string) (questions []string, end string) {
	text := []rune(message)
	if len(text) <= Runes {
		return nil, message
	}
	start := len(text) - Runes
	return Before(text[:start]), string(text[start:])
}

// Before gives the first questions of the text cut off above an excerpt. Its last line is left out: the excerpt may
// begin in the middle of it.
func Before(text []rune) []string {
	rows := strings.Split(string(text), "\n")
	if len(rows) > 1 {
		rows = rows[:len(rows)-1]
	}
	return questions(rows)
}

// After is Before for the text below an excerpt, whose first line is left out.
func After(text []rune) []string {
	rows := strings.Split(string(text), "\n")
	if len(rows) > 1 {
		rows = rows[1:]
	}
	return questions(rows)
}

func questions(rows []string) []string {
	var found []string
	for _, row := range rows {
		row = strings.TrimSpace(row)
		if !strings.HasSuffix(row, "?") {
			continue
		}
		if runes := []rune(row); len(runes) > maxQuestionRunes {
			row = string(runes[:maxQuestionRunes-1]) + "?"
		}
		if found = append(found, row); len(found) == maxQuestions {
			break
		}
	}
	return found
}
