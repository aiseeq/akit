package taskstate_test

import (
	"fmt"
	"testing"

	"github.com/aiseeq/akit/v2/taskstate"
)

func TestJournalRecordWritten(t *testing.T) {
	for line, want := range map[string]taskstate.Written{
		"- 2026-03-01 10:00 открыт — demo-master":                                 {Author: "demo-master"},
		"- 2026-03-01 10:00 в работе — demo-master":                               {Author: "demo-master"},
		"- 2026-03-01 10:00 note — demo-master: a: b — c":                         {Author: "demo-master", Text: "a: b — c"},
		"- 2026-03-01 10:00 готово — fresh:aa11bb22 (session demo-master): green": {Author: "fresh:aa11bb22", Session: "demo-master", Text: "green"},
		"- 2026-03-01 10:00 готово — fresh:aa11bb22: green":                       {Author: "fresh:aa11bb22", Text: "green"},
		"- 2026-03-01 10:00 готово — fresh agent (session demo-master): green":    {Author: "fresh agent", Session: "demo-master", Text: "green"},
		"- 2026-03-01 10:00 готово — demo-master — by hand: ok":                   {Author: "demo-master", Text: "by hand: ok"},
		"- 2026-03-01 10:00 ждёт — demo-master (session side): 2026-03-02":        {Author: "demo-master", Session: "side", Text: "2026-03-02"},
		"- 2026-03-01 10:00 note — demo-master: ":                                 {Author: "demo-master"},
		"- 2026-03-01 10:00 note — odd:: text":                                    {Author: "odd:", Text: "text"},
		"- 2026-03-01 10:00 в работе — odd:":                                      {Author: "odd:"},
		"- 2026-03-01 10:00 note — demo (draft): text":                            {Author: "demo (draft)", Text: "text"},
		"- 2026-03-01 10:00 note — demo-master: said (session other): x":          {Author: "demo-master", Text: "said (session other): x"},
		"- 2026-03-01 10:00 note — demo (session open: text":                      {Author: "demo (session open", Text: "text"},
		"- 2026-03-01 10:00 note without an author":                               {},
	} {
		records := taskstate.JournalRecords("## Журнал\n" + line + "\n")
		if len(records) != 1 {
			t.Fatalf("%q: %d records", line, len(records))
		}
		if got := records[0].Written(); got != want {
			t.Errorf("%q: %+v, want %+v", line, got, want)
		}
	}
}

func ExampleJournalRecord_Written() {
	body := "## Журнал\n- 2026-03-01 10:00 готово — fresh:aa11bb22 (session demo-master): green\n"
	w := taskstate.JournalRecords(body)[0].Written()
	fmt.Println(w.Author, w.Session, w.Text)
	// Output: fresh:aa11bb22 demo-master green
}

func TestPrioRank(t *testing.T) {
	for prio, want := range map[string]int{"CRIT": 0, "HIGH": 1, "MED": 2, "MEDIUM": 2, "LOW": 3, "OTHER": 4, "": 4, "low": 4} {
		if got := taskstate.PrioRank(prio); got != want {
			t.Errorf("PrioRank(%q) = %d, want %d", prio, got, want)
		}
	}
	for prio, want := range map[string]string{"MEDIUM": "MED", "MED": "MED", "OTHER": "OTHER", "": ""} {
		if got := taskstate.NormalizePrio(prio); got != want {
			t.Errorf("NormalizePrio(%q) = %q, want %q", prio, got, want)
		}
	}
}

func ExamplePrioRank() {
	fmt.Println(taskstate.PrioRank("HIGH") < taskstate.PrioRank("MEDIUM"), taskstate.PrioRank("OTHER"))
	// Output: true 4
}
