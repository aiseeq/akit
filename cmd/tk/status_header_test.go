package main

import (
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/taskstate"
)

// Every line of this section has the form of a header field, and none of them is one.
const quotedFields = "\n## Описание\n# пример\nСтатус: готово\nИсполнитель: example\nЖдёт: пример\nПричина: пример\n" +
	"Заказчик: example\nВид: журнал\nБлокирует: other\nЗаблокирован: other\n"

// What tk writes into the header it reads back, and a section that quotes header fields stays as it is.
func TestHeaderFieldsStayInTheHeader(t *testing.T) {
	field := func(prefix, value string) func(string) string {
		return func(body string) string { return headerValue(body, prefix) + "|" + value }
	}
	status := func(body string) string {
		st, err := taskstate.Status(body)
		if err != nil {
			t.Error(err)
		}
		return st + "|в работе"
	}
	must := func(body string, err error) string {
		if err != nil {
			t.Error(err)
		}
		return body
	}
	for name, c := range map[string]struct {
		write func(string) string
		read  func(string) string
	}{
		"status":   {func(s string) string { return setStatus(s, "в работе") }, status},
		"executor": {func(s string) string { return setExecutor(s, "one") }, field("Исполнитель: ", "one")},
		"reason":   {func(s string) string { return must(setHeaderValue(s, "Причина: ", "why")) }, field("Причина: ", "why")},
		"waiting":  {func(s string) string { return setWaiting(setStatus(s, "ждёт"), "reply") }, field("Ждёт: ", "reply")},
		"kind":     {func(s string) string { return must(setJournalKind(setStatus(s, "открыт"))) }, field("Вид: ", "журнал")},
		"link": {func(s string) string { return must(addHeaderLink(s, blocksPrefix, "other")) },
			func(s string) string { return strings.Join(headerLinks(s, blocksPrefix), ",") + "|other" }},
	} {
		for _, header := range []string{"# T\n", "# T\n\nСтатус: открыт\n", "# T\n\nСтатус: открыт\nИсполнитель: two\nЖдёт: old\nПричина: old\n"} {
			got := c.write(header + quotedFields)
			if !strings.HasSuffix(got, quotedFields) || strings.Count(got, "## Описание") != 1 {
				t.Errorf("%s: the section changed:\n%s", name, got)
			}
			if have, want, _ := strings.Cut(c.read(got), "|"); have != want {
				t.Errorf("%s: read back %q, want %q in\n%s", name, have, want, got)
			}
		}
	}

	const bare = "# T\n" + quotedFields
	if got := setStatus("Без заголовка\n"+quotedFields, "отклонён"); !strings.HasPrefix(got, "Статус: отклонён\n") {
		t.Errorf("a ticket without a title: %q", got)
	}
	for name, got := range map[string]string{
		"remove link": removeHeaderLink(bare, blockedPrefix, "other"), "remove waiting": removeWaiting(bare),
		"remove executor": removeExecutor(bare), "move": moveMetadataAfterStatus(bare),
	} {
		if got != bare {
			t.Errorf("%s: changed a section:\n%s", name, got)
		}
	}
	if links := headerLinks(bare, blockedPrefix); len(links) != 0 {
		t.Errorf("links read from a section: %v", links)
	}
	if journalFromBody(bare) {
		t.Error("the kind is read from a section")
	}
	moved := moveMetadataAfterStatus("# T\nПричина: a\n\nСтатус: открыт\nИсполнитель: b\n" + quotedFields)
	if want := "# T\n\nСтатус: открыт\nПричина: a\nИсполнитель: b\n" + quotedFields; moved != want {
		t.Errorf("moved = %q, want %q", moved, want)
	}
}
