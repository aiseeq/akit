package taskstate_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/taskstate"
)

func lastWrittenByTK(t *testing.T, lines ...string) bool {
	t.Helper()
	records := taskstate.JournalRecords("# a\n\n## Журнал\n" + strings.Join(lines, "\n") + "\n")
	if len(records) == 0 {
		t.Fatalf("no records in %q", lines)
	}
	return taskstate.WrittenByTK(records, len(records)-1)
}

func TestRecordsOfOldJournalsAreByTK(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"- 2026-03-01 10:00 note — alice: блокирующий git/alpha/a-1 закрыт",
		"- 2026-03-01 10:00 note — alice: блокирует release-080",
		"- 2026-03-01 10:00 note — alice: блокирует work/a-1",
		"- 2026-03-01 10:00 note — alice: блокирует git/c++/a-1",
		"- 2026-03-01 10:00 note — alice: блокирует git/my lib/a-1",
		"- 2026-03-01 10:00 note — alice: заблокированный a-1 перенесён в #42",
		"- 2026-03-01 10:00 note — alice: блокирующий #42 вне tk: подними в трекере",
		"- 2026-03-01 10:00 note — alice: приоритет MINOR → MED: блокирует a-1",
		"- 2026-03-01 10:00 разблокирован — alice — git/my lib/a-1: связь снята",
		"- 2026-03-01 10:00 разблокирован — alice — A-17: связь снята",
		"- 2026-03-01 10:00 note — fresh:4f1c: заблокирован git/alpha/a-1",
		"- 2026-03-01 10:00 note — alice: связь с A-17 снята",
		"- 2026-03-01 10:00 note — alice: приоритет MED → HIGH: блокирует a-1",
		"- 2026-03-01 10:00 разблокирован — alice — git/alpha/a-1: закрыт\r",
	} {
		if !lastWrittenByTK(t, line) {
			t.Errorf("not by tk: %q", line)
		}
	}
}

func TestRecordsOfPeopleAreNotByTK(t *testing.T) {
	t.Parallel()
	for _, record := range []string{
		"note — alice: не блокирует release-080, проверил",
		"note — alice: блокирует release-080: ждём сборку",
		"note — alice: блокирует alpha release-080",
		"note — alice: блокирует сборку",
		"note — alice: заблокирован вчера",
		"note — alice: связь с сервером снята",
		"note — alice: блокирует a/b/c/d",
		"note — alice: блокирует git/alpha/",
		"note — alice: блокирует release-080.",
		"note — alice: проверил: блокирует release-080",
		"note — alice: приоритет поднят: блокирует release-080",
		"note — alice: без причины не закрывать",
		"note — alice: заблокированный a-1 закрыт",
		"note — alice: заголовок — блокирует release-080",
		"note — alice: заказчик — bob",
		"note — alice: tk set — release-080: разделы: План",
		"note — alice: разблокирован — alice — a-1: закрыт",
		"ждёт — alice — 2026-03-02 10:00: заблокирован a-1",
		"в работе — alice",
		"note — alice: блокирует release-080\n  ждём сборку",
		"note — alice: блокирует release-080\n\n```\nбез сборки\n```",
	} {
		if lastWrittenByTK(t, "- 2026-03-01 10:00 "+record) {
			t.Errorf("by tk: %q", record)
		}
	}
}

func TestARenameIsByTKOnlyRightAfterARaise(t *testing.T) {
	t.Parallel()
	const (
		raise  = "- 2026-03-01 10:00 note — alice: приоритет MED → HIGH: блокирует a-1"
		rename = "- 2026-03-01 10:00 переименован — alice: 20260301-1000-MED-b.md → 20260301-1000-HIGH-b.md"
		note   = "- 2026-03-01 10:00 note — alice: проверил"
	)
	if !lastWrittenByTK(t, raise, rename) {
		t.Error("the rename after a raise is not by tk")
	}
	for _, before := range [][]string{{}, {note}, {raise, note}, {raise, rename}, {raise + "\n  сам"}} {
		if lastWrittenByTK(t, append(before, rename)...) {
			t.Errorf("the rename is by tk after %q", before)
		}
	}
}

func TestContinuedSaysOfTextBelowARecord(t *testing.T) {
	t.Parallel()
	body := "## Журнал\n- 2026-03-01 10:00 note — a: x\n\n- 2026-03-01 10:01 note — a: x\n  y\n- 2026-03-01 10:02 note — a: x\n" +
		"## План\ny\n## Журнал\ny\n- 2026-03-01 10:03 note — a: x\n"
	var got []bool
	for _, record := range taskstate.JournalRecords(body) {
		got = append(got, record.Continued)
	}
	if want := []bool{false, true, false, false}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("continued = %v, want %v", got, want)
	}
}

func ExampleWrittenByTK() {
	records := taskstate.JournalRecords("## Журнал\n" +
		taskstate.TKBlockedBy.Record("2026-03-01 10:00", "alice", "git/alpha/a-1") + "\n" +
		"- 2026-03-01 10:05 note — alice: заблокирован, жду ответа\n")
	for i, record := range records {
		fmt.Println(record.Written().Text, taskstate.WrittenByTK(records, i))
	}
	// Output:
	// заблокирован git/alpha/a-1 true
	// заблокирован, жду ответа false
}
