package main

import (
	"bytes"
	"strings"
	"testing"
)

// stdout of --json goes to programs, so what the listing says of the hidden roles in its summary is on stderr.
func TestRawJSONTellsHiddenRolesOnStderr(t *testing.T) {
	t.Parallel()
	e, paths := rawHiddenCorpus(t)
	probeServe(t, &e, paths, nil)
	const note = "tl: 1 line(s) matched --raw only in hidden roles (think, cmd): --role all\n"
	for _, test := range []struct {
		name  string
		args  []string
		code  int
		lines int
		want  string
	}{
		{"hidden-only", []string{"--raw", "hidden-model"}, exitNone, 0, note},
		{"events-and-hidden", []string{"--raw", "hidden-model|mixed-model"}, 0, 1, note},
		{"nothing-hidden", []string{"--raw", "mixed-model"}, 0, 1, ""},
		{"all-roles", []string{"--raw", "hidden-model", "--role", "all"}, 0, 1, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, out, errOut := runTL(t, e, append(test.args, "--all", "--since", "2d", "--json", "--max", "0")...)
			if code != test.code || strings.Count(out, "\n") != test.lines || strings.Contains(out, "hidden roles") || errOut != test.want {
				t.Errorf("code %d, stdout %q, stderr %q; want %d, %d line(s) and %q", code, out, errOut, test.code, test.lines, test.want)
			}
		})
	}
}

// A full disk is a write error, code 4, and not a refusal of the database.
func TestRawJSONNotWritten(t *testing.T) {
	t.Parallel()
	e, paths := rawHiddenCorpus(t)
	probeServe(t, &e, paths, nil)
	opts, err := parseArgs([]string{"--all", "--raw", "mixed-model", "--json"}, e.now)
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := run(opts, e, failedOutput{}, &stderr); code != exitRead || !strings.Contains(stderr.String(), "tl: write output: synthetic write failure") || strings.Contains(stderr.String(), "refused") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
}
