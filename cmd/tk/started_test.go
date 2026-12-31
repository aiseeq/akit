package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// tk ls --json tells of each ticket whether it was ever in work, by its journal alone: an example of a record in another
// section starts nothing, and neither does an example of a whole journal in a code block.
func TestListJSONTellsStarted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := t.TempDir()
	dir := filepath.Join(project, "docs", "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const record = "- 2030-01-02 10:00 в работе — demo-master\n"
	const opened = "\n## Журнал\n- 2030-01-02 09:00 открыт — demo-master\n"
	for slug, body := range map[string]string{
		"never":   "# never\n\nСтатус: открыт\n" + opened,
		"example": "# example\n\nСтатус: открыт\n\n## Что сделать\n" + record + opened,
		"quoted":  "# quoted\n\nСтатус: открыт\n" + "\n## Что сделать\n```\n## Журнал\n" + record + "```\n" + opened,
		"now":     "# now\n\nСтатус: в работе\n" + opened + record,
		"again":   "# again\n\nСтатус: открыт\n" + opened + record + "- 2030-01-02 11:00 открыт — demo-master\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "20300102-0900-MED-DO-"+slug+".md"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errOut := tkIn(t, project, "", "ls", "--json")
	if code != 0 {
		t.Fatalf("ls exit %d: %s", code, errOut)
	}
	var rows []struct {
		Slug    string `json:"slug"`
		Started *bool  `json:"started"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := map[string]bool{"never": false, "example": false, "quoted": false, "now": true, "again": true}
	if len(rows) != len(want) {
		t.Fatalf("rows: %s", out)
	}
	for _, row := range rows {
		if row.Started == nil || *row.Started != want[row.Slug] {
			t.Errorf("%s: started %v, want %v", row.Slug, row.Started, want[row.Slug])
		}
	}
}
