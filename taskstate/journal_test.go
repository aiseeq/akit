package taskstate

import (
	"reflect"
	"strings"
	"testing"
)

func TestJournalRecordsAcrossSections(t *testing.T) {
	tests := []string{
		"# one\n```md\n## Журнал\n- 2026-11-02 10:00 готово — fake: code\n```\n## Журнал\n- 2026-11-01 10:00 готово — a: first\n## Заметка\n      ## Приёмка\n      - 2026-11-03 10:00 готово — fake: note\n## Журнал\n- 2026-10-20 10:00 готово — b: last\n",
		"# two\n## Журнал\n- 2026-11-04 10:00 в работе — a: started\n## Примечание\n      ## Приёмка\n      - 2026-11-05 10:00 готово — fake: note\n## Журнал\n- 2026-10-19 10:00 готово — b: closed\n",
		"# three\n```\n## Журнал\n- 2026-11-07 10:00 готово — fake: code\n```\n## Журнал\n- 2026-11-06 10:00 отклонён — a: first\n## Журнал\n- 2026-10-18 10:00 отклонён — b: last\n",
	}
	for i, body := range tests {
		t.Run(string(rune('1'+i)), func(t *testing.T) {
			records := JournalRecords(body)
			if len(records) != 2 {
				t.Fatalf("JournalRecords returned %d records: %#v", len(records), records)
			}
			if records[0].Line == "" || records[1].Line == "" || body[records[1].Offset:] != records[1].Line+"\n" {
				t.Fatalf("records or final offset = %#v", records)
			}
			if records[1].Stamp >= records[0].Stamp {
				t.Fatalf("records were not kept in text order: %#v", records)
			}
		})
	}
}

func TestLastClosingRecord(t *testing.T) {
	body := "## Журнал\n" +
		"- 2026-11-01 10:00 готово — a: first close\n" +
		"- 2026-11-02 10:00 в работе — a: returned\n" +
		"- 2026-10-20 10:00 отклонён — b: second close\n" +
		"- 2026-11-03 10:00 в работе — b: returned again\n" +
		"- 2026-11-04 10:00 готово — c: last close\n"
	if got, ok := LastClosingRecord(body, ""); !ok || got.Stamp != "2026-11-04 10:00" {
		t.Fatalf("LastClosingRecord(any) = %#v, %v", got, ok)
	}
	if got, ok := LastClosingRecord(body, "отклонён"); !ok || got.Stamp != "2026-10-20 10:00" {
		t.Fatalf("LastClosingRecord(отклонён) = %#v, %v", got, ok)
	}
	openOnly := "## Журнал\n- 2026-11-02 10:00 в работе — a: open\n"
	if got, ok := LastClosingRecord(openOnly, ""); ok || got != (JournalRecord{}) {
		t.Fatalf("LastClosingRecord without close = %#v, %v", got, ok)
	}
	if got, ok := LastClosingRecord(openOnly, "в работе"); ok || got != (JournalRecord{}) {
		t.Fatalf("LastClosingRecord with a non-closing status = %#v, %v", got, ok)
	}
}

func TestJournalRecordsGiveWholeStatus(t *testing.T) {
	body := "## Журнал\n" +
		"- 2026-11-01 10:00 открыт — a\n" +
		"- 2026-11-01 10:01 в работе — a\n" +
		"- 2026-11-01 10:02 ждёт — a: reason\n" +
		"- 2026-11-01 10:03 на проверке\n" +
		"- 2026-11-01 10:04 note — a: в работе\n" +
		"- 2026-11-01 10:05 готово влито — a\n" +
		"- 2026-11-01 10:06 готово, но не всё — a\n" +
		"- 2026-11-01 10:07 в работеx — a\n" +
		"- 2026-11-01 10:08\n" +
		"-  2026-11-01  9:05  на  проверке — a\n"
	want := []string{"открыт", "в работе", "ждёт", "на проверке", "note", "готово", "готово,", "в", "", "на проверке"}
	var got []string
	var last string
	for _, record := range JournalRecords(body) {
		got, last = append(got, record.Status), record.Stamp
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("statuses = %q, want %q", got, want)
	}
	if last != "2026-11-01 09:05" {
		t.Errorf("stamp of an hour with one digit = %q", last)
	}
}

func TestLastClosingRecordTakesNoUndatedLine(t *testing.T) {
	closed := "- 2026-12-01 10:03 готово — a: closed"
	for _, line := range []string{
		"- мусор мусор готово готово текст",
		"- 2026-12-02 готово — a: no clock",
		"- 2026-13-02 10:00 готово — a: no such month",
		"- 2026-12-02 10:00:05 готово — a: seconds",
		"-",
		"- ",
	} {
		body := "## Журнал\n" + closed + "\n" + line + "\n"
		if got := JournalRecords(body); len(got) != 1 {
			t.Errorf("%q: %d records, want one: %#v", line, len(got), got)
		}
		if got, ok := LastClosingRecord(body, ""); !ok || got.Line != closed {
			t.Errorf("%q: last closing = %#v, %v", line, got, ok)
		}
	}
}

// The clock of a machine or a hand may put an earlier time below a later one: the order of the text decides.
func TestLastClosingRecordFollowsTextAndNotTime(t *testing.T) {
	body := "## Журнал\n- 2026-11-01 10:00 готово — a: first\n- 2026-10-20 10:00 готово — b: last\n"
	for _, status := range []string{"", "готово"} {
		if got, ok := LastClosingRecord(body, status); !ok || got.Stamp != "2026-10-20 10:00" {
			t.Errorf("LastClosingRecord(%q) = %#v, %v; want the record of 2026-10-20", status, got, ok)
		}
	}
}

func TestJournalRecordsPassHeadingInsideRecord(t *testing.T) {
	body := "## Журнал\n- 2026-11-01 10:00 note — a: the text of a ticket\n      ## Приёмка\n      - 2026-11-05 10:00 готово — a: quoted\n" +
		"- 2026-11-02 10:00 готово — b: closed\n"
	got, ok := LastClosingRecord(body, "")
	if !ok || got.Stamp != "2026-11-02 10:00" || body[got.Offset:] != got.Line+"\n" {
		t.Fatalf("LastClosingRecord = %#v, %v; want the record below the note", got, ok)
	}
	if records := JournalRecords(body); len(records) != 2 {
		t.Fatalf("%d records, want 2: %#v", len(records), records)
	}
}

func TestJournalHeadingWithBlanksAtItsEnd(t *testing.T) {
	const line = "- 2026-11-02 10:00 готово — b: closed"
	for name, body := range map[string]string{
		"space": "## Журнал \n- 2026-11-01 10:00 note — a: ```\n" + line + "\n## План\n```\n```\n",
		"tab":   "## Журнал\t\n" + line + "\n",
		"CRLF":  "# T\r\n\r\n## Журнал\r\n- 2026-11-01 10:00 note — a\r\n```\r\n" + line + "\r\n```\r\n",
	} {
		got, ok := LastClosingRecord(body, "")
		if !ok || got.Line != line || got.Status != "готово" || !strings.HasPrefix(body[got.Offset:], line) {
			t.Errorf("%s: LastClosingRecord = %#v, %v", name, got, ok)
		}
	}
	other := "## Журнал соседа\n" + line + "\n## Журнал: копия\n" + line + "\n"
	if got := JournalRecords(other); len(got) != 0 {
		t.Errorf("the journal of another ticket was read: %#v", got)
	}
	people := ForPeople("# T\n## Журнал \n- 2026-11-01 10:00 note — ann: hello\n## Внутреннее\ntext\n")
	if strings.Contains(people, "Внутреннее") || !strings.Contains(people, "ann: hello") {
		t.Errorf("ForPeople below a heading with a blank at its end = %q", people)
	}
}

// longJournal is a journal of 40 records of about 4 KB each.
func longJournal() string {
	return "# T\n\n## Журнал\n" + strings.Repeat("- 2026-11-01 10:00 note — a: "+strings.Repeat("word ", 800)+"\n", 40)
}

func TestJournalRecordsReadOnlyTheBeginning(t *testing.T) {
	body := longJournal()
	if got := len(JournalRecords(body)); got != 40 {
		t.Fatalf("%d records, want 40", got)
	}
	// The stamp of a record is a string of its own; the list grows a few times.
	if allocs := testing.AllocsPerRun(10, func() { JournalRecords(body) }); allocs >= 80 {
		t.Errorf("%.0f allocations for 40 records: the text of the records is split or copied", allocs)
	}
}

func BenchmarkJournalRecords(b *testing.B) {
	body := longJournal()
	b.ReportAllocs()
	for b.Loop() {
		JournalRecords(body)
	}
}
