package shellcmd_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/aiseeq/akit/v2/shellcmd"
)

func TestNeedsOwnName(t *testing.T) {
	for script, want := range map[string]bool{
		`test -f "${0%/*}/fixture"`:           true,
		`cd "$(dirname "$0")" && ls`:          true,
		`cd "$(dirname "${0}")"`:              true,
		`here=${BASH_SOURCE[0]}`:              true,
		`echo "$BASH_ARGV0"`:                  true,
		`f() { echo "usage: ${0##*/}"; }; f`:  true,
		`eval 'cd "${0%/*}"'`:                 true,
		`trap 'rm -f "$0.tmp"' EXIT`:          true,
		`builtin eval 'test -f "$0.dep"'`:     true,
		`command trap 'rm "${00}.tmp"' EXIT`:  true,
		`test -f "${00%/*}/fixture"`:          true,
		`command -v eval '$0'`:                false,
		`command -pv eval '$0'`:               false,
		`command -pp eval 'test -f "$0.dep"'`: true,
		`command -p -p trap 'rm "$0"' EXIT`:   true,
		`eval 'echo "${#0}"'`:                 true,
		`eval 'echo "${#}" "${#10}"'`:         false,
		"cat <<END\n$0\nEND":                  true,
		"cat <<'END'\n$0\nEND":                false,
		`awk '{print $0}' data.txt`:           false,
		`echo '${0%/*}'`:                      false,
		`echo \$0`:                            false,
		`echo "$1 ${10} $BASH_SOURCES $# $@"`: false,
		`eval 'echo "$1"'`:                    false,
		`dirname "$1"`:                        false,
		"# the folder of $0\necho done":       false,
		`grep BASH_SOURCE notes.txt`:          false,
	} {
		got, err := shellcmd.NeedsOwnName(script)
		if err != nil || got != want {
			t.Errorf("NeedsOwnName(%q) = %v, %v; want %v", script, got, err, want)
		}
	}
	if _, err := shellcmd.NeedsOwnName(`if true; then echo "$0`); err == nil {
		t.Error("a script that does not parse gives no error")
	}
}

func ExampleNeedsOwnName() {
	beside, _ := shellcmd.NeedsOwnName(`test -f "${0%/*}/fixture"`)
	field, _ := shellcmd.NeedsOwnName(`awk '{print $0}' data.txt`)
	fmt.Println(beside, field)
	// Output: true false
}

func TestParseJqTellsPlaces(t *testing.T) {
	type value = shellcmd.JqValue
	for _, tc := range []struct {
		args   []string
		filter int
		files  []int
		values []value
	}{
		{args: []string{"-1", "data.json"}, filter: 0, files: []int{1}},
		{args: []string{"-r", ".a", "x.json", "y.json"}, filter: 1, files: []int{2, 3}},
		{args: []string{"-n"}, filter: -1},
		{args: []string{"-nf", "prog.jq", "x.json"}, filter: 1, files: []int{2}},
		{args: []string{"--from-file", "prog.jq", "x.json"}, filter: 1, files: []int{2}},
		{args: []string{"x.json", "-L", "lib", "-f", "y.json"}, filter: 0, files: []int{4}},
		{args: []string{"--arg", "id", "7", ".", "--", "-x.json"}, filter: 3, files: []int{5},
			values: []value{{Option: "arg", Name: "id", Value: "7", At: 2}}},
		{args: []string{"--argjson", "body", `{"a":1}`, "$body", "--rawfile", "note", "~/n.txt", "--slurpfile", "s", "s.json"}, filter: 3,
			values: []value{{Option: "argjson", Name: "body", Value: `{"a":1}`, At: 2}, {Option: "rawfile", Name: "note", Value: "~/n.txt", At: 6},
				{Option: "slurpfile", Name: "s", Value: "s.json", At: 9}}},
		{args: []string{"--args", "$ARGS", "one", "--arg", "a", "1", "two"}, filter: 1, values: []value{{Option: "arg", Name: "a", Value: "1", At: 5}}},
		{args: []string{".", "--arg", "a"}, filter: 0},
	} {
		got := shellcmd.ParseJq(tc.args)
		if got.FilterAt != tc.filter || !slices.Equal(got.FilesAt, tc.files) || !slices.Equal(got.Values, tc.values) {
			t.Errorf("ParseJq(%q): filter at %d, files at %v, values %+v; want %d, %v, %+v",
				tc.args, got.FilterAt, got.FilesAt, got.Values, tc.filter, tc.files, tc.values)
		}
		if len(got.Files) != len(got.FilesAt) {
			t.Errorf("ParseJq(%q): files %q at %v", tc.args, got.Files, got.FilesAt)
			continue
		}
		for i, at := range got.FilesAt {
			if tc.args[at] != got.Files[i] {
				t.Errorf("ParseJq(%q): file %q is not at %d", tc.args, got.Files[i], at)
			}
		}
	}
}

func ExampleParseJq() {
	args := []string{"--argjson", "body", "{}", "-f", "prog.jq", "data.json"}
	jq := shellcmd.ParseJq(args)
	fmt.Println(jq.FromFile, args[jq.FilterAt], jq.FilesAt, jq.Values[0].Value)
	// Output: true prog.jq [5] {}
}
