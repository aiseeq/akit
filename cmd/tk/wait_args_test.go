package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestWaitTakesDateAndTextAsArguments(t *testing.T) {
	const (
		want   = "Ждёт: 2099-12-29 09:00: ответа PROJ-123"
		joined = "Ждёт: 2099-12-29 09:00 ответа PROJ-123"
	)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"one value", []string{"--until", "2099-12-29 09:00: ответа PROJ-123"}, want},
		{"date and text", []string{"2099-12-29 09:00", "ответа PROJ-123"}, joined},
		{"text in words", []string{"2099-12-29", "09:00", "ответа", "PROJ-123"}, joined},
		{"date with a colon", []string{"2099-12-29 09:00:", "ответа PROJ-123"}, want},
		{"one argument", []string{"2099-12-29 09:00: ответа PROJ-123"}, want},
		{"flag with the date", []string{"--until", "2099-12-29 09:00", "ответа PROJ-123"}, joined},
		{"day alone", []string{"2099-12-29", "ответа PROJ-123"}, "Ждёт: 2099-12-29 ответа PROJ-123"},
		{"zone", []string{"2099-12-29 09:00", "UTC", "ответа"}, "Ждёт: 2099-12-29 09:00 UTC ответа"},
		{"full stop stays", []string{"2099-12-29 09:00: ответа."}, "Ждёт: 2099-12-29 09:00: ответа."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, code, errout := waitOnFreshTicket(t, tc.args)
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if code != 0 || !strings.Contains(string(body), tc.want+"\n") || !strings.Contains(string(body), "Статус: ждёт") {
				t.Errorf("code %d, stderr %q, ticket\n%s", code, errout, body)
			}
		})
	}
}

func TestWaitStillRefusesWhatItCannotDate(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"nothing", nil, "wait requires --until"},
		{"no date", []string{"ответа", "PROJ-123"}, "--until needs a date or time at the start"},
		{"no date, one argument", []string{"ответа PROJ-123"}, "--until needs a date or time at the start"},
		{"no date in the flag", []string{"--until", "ответа", "PROJ-123"}, "--until needs a date or time at the start"},
		{"second ticket", []string{"b", "--until", "2099-12-29 09:00: ответа"}, "too many arguments"},
		{"second ticket, time alone", []string{"b", "--until", "2099-12-29 09:00"}, "too many arguments"},
		{"second ticket, day alone", []string{"b", "c", "--until", "2099-12-29"}, "too many arguments"},
		{"second ticket, text like a zone", []string{"b", "--until", "2099-12-29 09:00: CI"}, "too many arguments"},
		{"word after a text like a zone", []string{"--until", "2099-12-29: QA", "b"}, "too many arguments"},
		{"unknown zone", []string{"2099-12-29 09:00", "MSK", "ответа"}, "time zone"},
		{"unknown zone, one word more", []string{"--until", "2099-12-29 09:00", "Europe/Moscow ответа"}, ""},
		{"text after text", []string{"2099-12-29 09:00: ответа", "ещё"}, "too many arguments"},
		{"impossible hour", []string{"2099-12-29 25:00", "ответа"}, ""},
		{"line break in the text", []string{"2099-12-29 09:00", "ответа\n- 2099-01-01 00:00 запись — чужой: да"}, "--until must be one line"},
		{"line break in the date", []string{"2099-12-29\n09:00", "ответа"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, code, errout := waitOnFreshTicket(t, tc.args)
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if code == 0 || !strings.Contains(errout, tc.want) || string(body) != freshTicket {
				t.Errorf("code %d, stderr %q, ticket\n%s", code, errout, body)
			}
		})
	}
}

const freshTicket = "# A\n\nСтатус: открыт\n\n## Приёмка\n- check\n\n## Журнал\n"

func waitOnFreshTicket(t *testing.T, args []string) (path string, code int, errout string) {
	t.Helper()
	_, dir := testRunMainRoot(t)
	path = dir + "/20200101-1000-MED-a.md"
	writeRunMainTask(t, dir, "20200101-1000-MED-a.md", freshTicket)
	var out, stderr strings.Builder
	code = runMain(append([]string{"wait", "a", "--by", "tester"}, args...), time.Now(), &out, &stderr)
	return path, code, stderr.String()
}
