package main

import (
	"fmt"
	"strings"
	"testing"
)

const laterAgentSession = "5a6b7c8d-0000-4000-8000-000000000003"

// A later reply is shown with the end of the agent message it answers, whichever way the brief names the found line,
// from the files and from the database alike.
func TestBriefShowsAgentMessageBeforeLaterReply(t *testing.T) {
	report := "НАЧАЛО отчёта. Удалить старый отчёт?\n" + strings.Repeat("Подробности замера. ", 200) + "\nПод копии подходит большой диск сервера."
	tail := []rune(report)
	tail = tail[len(tail)-agentTail:]
	for name, c := range map[string]struct {
		brief string
	}{
		"dated quote":    {"Кэш (пользователь 31.10: «оставь кэш сборки»).\n"},
		"line reference": {"Слова пользователя: «оставь кэш сборки» (tl 5a6b7c8d:2).\n"},
		"file reference": {"`user-word PATH 'оставь кэш сборки'`\n"},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() { activeWordDB = nil }()
			e := testEnv(t)
			p := writeTranscript(t, e.home, "-home-x-proj", laterAgentSession,
				agent("2026-10-31T09:59:00Z", "Какой кэш оставить?"),
				human("2026-10-31T10:00:00Z", "оставь кэш сборки"),
				agent("2026-10-31T10:01:00Z", "Промежуточное сообщение."),
				agent("2026-10-31T10:02:00Z", report),
				human("2026-10-31T10:03:00Z", "подходит, туда и сливай"),
				human("2026-10-31T10:04:00Z", "и ещё одно слово вдогонку"),
				agent("2026-10-31T10:05:00Z", "Сливаю. Проверить суммы?"),
				human("2026-10-31T10:06:00Z", "проверь"),
				agent("2026-10-31T10:07:00Z", "Ответа на это сообщение нет."),
			)
			b := writeBrief(t, t.TempDir(), strings.ReplaceAll(c.brief, "PATH", p))
			out := sameThroughDatabase(t, e, "--brief", b, "--until", "2026-10-31 12:00")
			mustHave(t, "found line", out, "--- agent before the line (31.10 09:59:00), end:\nКакой кэш оставить?\n--- user 31.10 10:00:00:\nоставь кэш сборки\n"+
				"--- agent before the later line (31.10 10:02:00), end:\n"+string(tail)+"\n"+
				"--- user later, 31.10 10:03:00 (may be about something else):\nподходит, туда и сливай\n"+
				"--- user later, 31.10 10:04:00 (may be about something else):\nи ещё одно слово вдогонку\n"+
				"--- agent before the later line (31.10 10:05:00), end:\nСливаю. Проверить суммы?\n"+
				"--- user later, 31.10 10:06:00 (may be about something else):\nпроверь\n")
			mustLack(t, "messages no reply answers", out, "Промежуточное", "Ответа на это", "НАЧАЛО", "Удалить старый отчёт")
		})
	}
}

// The agent messages take none of the places of the later replies: as many replies are shown as before, the hidden
// ones are counted, and a hidden reply brings no agent message.
func TestBriefLaterRepliesKeepTheirNumber(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	lines := []string{human("2026-10-31T10:00:00Z", "оставь кэш сборки")}
	for i := range briefLater + 2 {
		lines = append(lines, agent(fmt.Sprintf("2026-10-31T10:%02d:10Z", i+1), fmt.Sprintf("вопрос %d.", i)),
			human(fmt.Sprintf("2026-10-31T10:%02d:20Z", i+1), fmt.Sprintf("ответ %d.", i)))
	}
	p := writeTranscript(t, e.home, "-home-x-proj", laterAgentSession, lines...)
	for _, brief := range []string{"Кэш (пользователь 31.10: «оставь кэш сборки»).\n", "Слова пользователя: «оставь кэш сборки» (tl 5a6b7c8d:1).\n",
		"`user-word " + p + " 'оставь кэш сборки'`\n"} {
		out := sameThroughDatabase(t, e, "--brief", writeBrief(t, t.TempDir(), brief), "--until", "2026-10-31 12:00")
		if n := strings.Count(out, "--- user later"); n != briefLater {
			t.Errorf("%q: %d later replies, want %d", brief, n, briefLater)
		}
		if n := strings.Count(out, "--- agent before the later line"); n != briefLater {
			t.Errorf("%q: %d agent messages, want %d", brief, n, briefLater)
		}
		mustHave(t, brief, out, fmt.Sprintf("вопрос %d.", briefLater-1), fmt.Sprintf("ответ %d.", briefLater-1), "--- 2 more user lines not shown")
		mustLack(t, brief, out, fmt.Sprintf("вопрос %d.", briefLater), fmt.Sprintf("ответ %d.", briefLater))
	}
}

// Without a brief the window of minutes shows them the same way.
func TestShowAgentMessageBeforeLaterReply(t *testing.T) {
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", laterAgentSession,
		human("2026-10-31T10:00:00Z", "оставь кэш сборки"),
		agent("2026-10-31T10:02:00Z", "Диск сервера подходит?"),
		human("2026-10-31T10:03:00Z", "подходит"))
	out := sameThroughDatabase(t, e, p, "оставь кэш сборки")
	mustHave(t, "window", out, "оставь кэш сборки\n--- agent before the later line (31.10 10:02:00), end:\nДиск сервера подходит?\n--- user later, 31.10 10:03:00")
}

// Two replies in a row: the found second one keeps the agent message before the first, and records that are no words
// of the user, like the result of a tool, do not hide the agent message from a later reply.
func TestBriefAgentMessageBehindOtherRecords(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", laterAgentSession,
		agent("2026-10-31T09:58:00Z", "Какой кэш оставить?"),
		human("2026-10-31T09:59:00Z", "сейчас посмотрю"),
		human("2026-10-31T10:00:00Z", "оставь кэш сборки"),
		human("2026-10-31T10:01:00Z", "остальное удали"),
		agent("2026-10-31T10:02:00Z", "Диск сервера подходит?"),
		`{"type":"assistant","timestamp":"2026-10-31T10:02:10Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"b1","name":"Bash","input":{"command":"df"}}]}}`,
		`{"type":"user","timestamp":"2026-10-31T10:02:20Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"b1","content":"3 TB"}]}}`,
		human("2026-10-31T10:03:00Z", "подходит"))
	for _, brief := range []string{"Кэш (пользователь 31.10: «оставь кэш сборки»).\n", "Слова пользователя: «оставь кэш сборки» (tl 5a6b7c8d:3).\n",
		"`user-word " + p + " 'оставь кэш сборки'`\n"} {
		out := sameThroughDatabase(t, e, "--brief", writeBrief(t, t.TempDir(), brief), "--until", "2026-10-31 12:00")
		mustHave(t, brief, out, "--- user 31.10 10:00:00:\nоставь кэш сборки\n--- user later, 31.10 10:01:00 (may be about something else):\nостальное удали\n"+
			"--- agent before the later line (31.10 10:02:00), end:\nДиск сервера подходит?\n--- user later, 31.10 10:03:00")
	}
	for _, brief := range []string{"Кэш (пользователь 31.10: «оставь кэш сборки»).\n", "Слова пользователя: «оставь кэш сборки» (tl 5a6b7c8d:3).\n"} {
		out := sameThroughDatabase(t, e, "--brief", writeBrief(t, t.TempDir(), brief), "--until", "2026-10-31 12:00")
		mustHave(t, brief, out, "--- agent before the line (31.10 09:58:00), end:\nКакой кэш оставить?\n--- user 31.10 10:00:00:")
	}
}
