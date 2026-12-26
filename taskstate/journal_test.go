package taskstate

import "testing"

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
