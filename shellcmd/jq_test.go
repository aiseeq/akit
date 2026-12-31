package shellcmd

import (
	"slices"
	"testing"
)

func TestJqWithoutFilesHasAnEmptyList(t *testing.T) {
	if files := ParseJq([]string{"."}).Files; files == nil || len(files) != 0 {
		t.Errorf("files %#v", files)
	}
}

func TestParseJq(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		files []string
		input bool
		aside bool
	}{
		{[]string{".a", "f"}, []string{"f"}, true, false},
		{[]string{".a"}, nil, true, false},
		{[]string{"-n", "-L", "lib", ".a", "f"}, []string{"f"}, false, false},
		{[]string{"-nL", "lib", "inputs", "f"}, []string{"f"}, true, false},
		{[]string{"-n", "-rL", "lib", "inputs", "f"}, []string{"f"}, true, false},
		{[]string{"-Lnode", ".a", "f"}, []string{"f"}, true, false},
		{[]string{"-n", "-f", "prog.jq", "f"}, []string{"f"}, true, false},
		{[]string{"-n", ".input_tokens", "f"}, []string{"f"}, false, false},
		{[]string{"-n", "--slurpfile", "x", "f", "$x"}, nil, false, true},
		{[]string{"-n", "--arg", "x", "input", "$x", "f"}, []string{"f"}, false, false},
		{[]string{"$ARGS", "--args", "f"}, nil, true, false},
		{[]string{"-n", "--jsonargs", "inputs + $ARGS.positional[0]", "1"}, nil, true, false},
		{[]string{"-n", "--args", "-(inputs)", "1"}, nil, true, false},
		{[]string{"-n", "--args", "-1", "inputs", "f"}, nil, false, false},
		{[]string{"-n", "--args", "-1", "-r", "--", "-x"}, nil, false, false},
		{[]string{"--args", "-n", "--", ".a", "f"}, nil, false, false},
	} {
		if jq := ParseJq(tc.args); !slices.Equal(jq.Files, tc.files) || jq.ReadsInput != tc.input || jq.ReadsAside != tc.aside {
			t.Errorf("ParseJq(%q) = %+v", tc.args, jq)
		}
	}
}
