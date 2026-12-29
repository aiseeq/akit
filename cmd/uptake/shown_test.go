package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/edit"
)

// The lines of the file a refusal shows do not change its outcome, whatever they say.
func TestShownTextIsNotTheAnswerOfSub(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, second := range []string{"(sub -h for usage)", "sub: dry run, would make 1 replacement", "sub: 1 replacement in 1 file: f 1 (line 1)", "expected 1, found 2", `a \"quoted\" C:\new "x"`} {
		if err := os.WriteFile("f", []byte("anchor line\n"+second+"\nlast\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		plan, err := edit.Build([]edit.Edit{{Origin: "OLD", Files: []string{"f"}, Old: "anchor line\nunknown\nlast", New: "x", Want: 1}})
		if err != nil {
			t.Fatal(err)
		}
		refusal := "sub: nothing changed: 1 of 1 edits mismatched\n  " + strings.Join(plan.Mismatches(), "\n") + "\n"
		if !strings.Contains(refusal, second) {
			t.Fatalf("the refusal does not show the line: %q", refusal)
		}
		raw, err := json.Marshal(map[string]string{"output": refusal + "next \"line\"\n"})
		if err != nil {
			t.Fatal(err)
		}
		var inside struct{ Output string }
		if err := json.Unmarshal([]byte(withoutShownText(string(raw))), &inside); err != nil {
			t.Fatal(err)
		}
		out := withoutShownText(refusal + "next \"line\"\n")
		if strings.Contains(out, second) || !strings.HasSuffix(out, "\nnext \"line\"\n") || inside.Output != out {
			t.Errorf("%q, in JSON %q", out, inside.Output)
		}
		u := newRun(time.Now().Add(-time.Hour), time.Now(), 1, t.TempDir(), t.TempDir())
		u.addError("sub", "new", 1, out, false)
		if s := u.errorStats["sub\tnew"]; s.fail != 1 || s.callerr != 0 || u.outcome("sub", out, 1) != "not-found" {
			t.Errorf("%s: %+v, outcome %s", second, *s, u.outcome("sub", out, 1))
		}
	}
}
