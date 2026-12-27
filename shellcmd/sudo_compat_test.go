package shellcmd

import (
	"slices"
	"strings"
	"testing"
)

// Versions of sudo take different words for the environment: the programs of all of them are there.
func TestSudoOfAnyVersion(t *testing.T) {
	for script, want := range map[string]string{
		`sudo =x kill 1`:          "=x kill 1; kill 1", // before 1.8.32 and sudo-rs
		`sudo =x A=1 kill 1`:      "=x A=1 kill 1; kill 1",
		`sudo =x A-B=1 kill 1`:    "=x A-B=1 kill 1; A-B=1 kill 1; kill 1",
		`sudo =x -- kill 1`:       "=x -- kill 1; kill 1",
		`sudo X/a=1 kill 1`:       "a=1 kill 1; kill 1", // sudo-rs
		`sudo A-B=1 kill 1`:       "A-B=1 kill 1; kill 1",
		`sudo -n A-B=1 nice kill`: "A-B=1 nice kill; kill",
		`sudo -u -- X=1 kill 1`:   "X=1 kill 1; kill 1", // 1.9
		`sudo -n -u -- X=1 kill`:  "X=1 kill; kill",
		`sudo -nu -- X=1 kill 1`:  "X=1 kill 1; kill 1",
		`sudo -g -- X=1 kill 1`:   "X=1 kill 1; kill 1",
		`sudo -u -- kill 1`:       "kill 1",
		`sudo -u -- -n kill 1`:    "kill 1",
		`sudo -u -- -g -- X=1 id`: "X=1 id; id",
		// the same in all
		`sudo X=1 kill 1`:         "kill 1",
		`sudo X_1=/a kill 1`:      "kill 1",
		`sudo -u root X=1 kill 1`: "kill 1",
		`sudo X=1 -u root kill 1`: "kill 1",
		`sudo -n -- kill 1`:       "kill 1",
		`sudo -n -- X=1 kill 1`:   "X=1 kill 1; kill 1",
		`sudo /a=1 kill 1`:        "a=1 kill 1",
		`sudo - kill 1`:           "- kill 1; kill 1",
		`sudo -u --`:              "",
		`sudo =x`:                 "=x",
		`sudo -k`:                 "",
		`nice =x kill 1`:          "=x kill 1",
	} {
		calls, err := Calls(script)
		if err != nil {
			t.Errorf("Calls(%q): %v", script, err)
			continue
		}
		var got []string
		for _, call := range calls[1:] {
			got = append(got, strings.Join(append([]string{call.Name}, call.Args...), " "))
		}
		slices.Sort(got)
		wanted := strings.Split(want, "; ")
		if want == "" {
			wanted = nil
		}
		slices.Sort(wanted)
		if !slices.Equal(got, wanted) {
			t.Errorf("Calls(%q):\n got %q\nwant %q", script, got, wanted)
		}
	}
}

// An error in what one version of sudo runs takes nothing from the calls of another.
func TestSudoOfAnyVersionError(t *testing.T) {
	for script, name := range map[string]string{
		`sudo =x sh -c 'if'`:        "=x",
		`sudo =x setsid '$x'`:       "=x",
		`sudo -u -- X=1 sh -c 'if'`: "X=1",
		`sudo A-B=1 sh -c 'if'`:     "A-B=1",
		`sudo =x A-B=1 sh -c 'if'`:  "A-B=1",
	} {
		calls, err := Calls(script)
		if err == nil {
			t.Errorf("Calls(%q): no error", script)
		}
		if !slices.ContainsFunc(calls, func(call Call) bool { return call.Name == name }) {
			t.Errorf("Calls(%q) = %+v, no %s", script, calls, name)
		}
	}
}
