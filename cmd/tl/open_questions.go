package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/question"
	"github.com/aiseeq/akit/v2/transcript"
)

type openQuestion struct {
	at         time.Time
	text       string
	ref        string
	callID     string
	answeredAt time.Time
}

func collectOpenQuestionEvent(src source, ev transcript.Event, questions *[]openQuestion, blockedCalls map[string]bool, warnings io.Writer) {
	if !ev.Sidechain && ev.Role == transcript.Out && ev.Who == "AskUserQuestion" && ev.Error && ev.CallID != "" {
		blockedCalls[ev.CallID] = true
	}
	texts, err := questionTexts(ev)
	if err != nil {
		fmt.Fprintf(warnings, "tl: %s:%d: ignoring AskUserQuestion input: %v\n", src.Path, ev.Line, err)
		return
	}
	for _, text := range texts {
		callID := ""
		if ev.Role == transcript.Cmd && ev.Who == "AskUserQuestion" {
			callID = ev.CallID
		}
		*questions = append(*questions, openQuestion{at: ev.Time, text: text, ref: questionRef(src, ev.Line), callID: callID})
	}
	isReply := !ev.Sidechain && (ev.Role == transcript.User || ev.Role == transcript.Ask && strings.TrimSpace(ev.Answer) != "")
	if isReply {
		for i := range *questions {
			if (*questions)[i].answeredAt.IsZero() {
				(*questions)[i].answeredAt = ev.Time
			}
		}
	}
}

func filterBlockedQuestions(questions []openQuestion, blockedCalls map[string]bool) []openQuestion {
	filtered := questions[:0]
	for _, q := range questions {
		if !blockedCalls[q.callID] {
			filtered = append(filtered, q)
		}
	}
	return filtered
}

func questionRef(src source, line int) string {
	id := sourceFullID(src)
	if src.ID == src.Path {
		id = src.Path
	}
	return fmt.Sprintf("%s:%d", id, line)
}

func questionTexts(ev transcript.Event) ([]string, error) {
	if ev.Sidechain {
		return nil, nil
	}
	if ev.Role == transcript.Cmd && ev.Who == "AskUserQuestion" {
		var input struct {
			Questions json.RawMessage `json:"questions"`
		}
		if err := json.Unmarshal(ev.Raw, &input); err != nil {
			return nil, fmt.Errorf("decode AskUserQuestion input: %w", err)
		}
		if len(input.Questions) == 0 {
			return nil, nil
		}
		if !strings.HasPrefix(strings.TrimSpace(string(input.Questions)), "[") {
			return nil, fmt.Errorf("AskUserQuestion questions is not an array")
		}
		var questions []struct {
			Question string `json:"question"`
		}
		if err := json.Unmarshal(input.Questions, &questions); err != nil {
			return nil, fmt.Errorf("decode AskUserQuestion questions: %w", err)
		}
		var out []string
		for _, q := range questions {
			if q.Question != "" {
				out = append(out, q.Question)
			}
		}
		return out, nil
	}
	if ev.Role != transcript.Agent {
		return nil, nil
	}
	return question.InLastParagraph(ev.Text), nil
}
