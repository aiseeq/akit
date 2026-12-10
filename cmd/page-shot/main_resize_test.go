package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPageShotChecksFontsInEveryCapturedState(t *testing.T) {
	cases := []struct {
		name string
		page string
		args []string
	}{
		{
			name: "later --at moment",
			page: `<!doctype html><meta charset=utf-8><style>body{font-family:"Golos Text",sans-serif}@media(prefers-color-scheme:dark){body{color-scheme:dark}}</style><p id=late>late moment</p><script>window.Gazette={};setTimeout(()=>{if(matchMedia("(prefers-color-scheme: dark)").matches)document.getElementById("late").style.fontFamily="Georgia"},350);setTimeout(()=>document.getElementById("late").style.fontFamily='"Golos Text",sans-serif',750)</script>`,
			args: []string{"--at", "0s,500ms,1s"},
		},
		{
			name: "full height, min-height query",
			page: `<!doctype html><style>html,body{margin:0}body{min-height:1400px;font-family:"Golos Text",sans-serif}#late{display:none;font-family:Georgia}@media (min-height:1000px){#late{display:block}}</style><script>window.Gazette={}</script><p id=late>revealed on resize</p>`,
			args: []string{"--at", "0s"},
		},
		{
			name: "full height, resize event",
			page: `<!doctype html><style>html,body{margin:0}body{min-height:1400px;font-family:"Golos Text",sans-serif}#late{display:none;font-family:Georgia}</style><script>window.Gazette={};addEventListener('resize',()=>{late.style.display='block'})</script><p id=late>revealed on resize</p>`,
			args: []string{"--at", "0s"},
		},
		{
			name: "dark theme",
			page: `<!doctype html><meta charset=utf-8><style>body{font-family:"Golos Text",sans-serif}@media(prefers-color-scheme:dark){body{color-scheme:dark}#dark{font-family:Georgia}}</style><p id=dark>dark only</p><script>window.Gazette={}</script>`,
			args: []string{"--at", "0s"},
		},
		{
			name: "element frame",
			page: `<!doctype html><meta charset=utf-8><script>window.Gazette={}</script><p id=element style="font-family:Georgia">element only</p>`,
			args: []string{"--element", "#element", "--at", "0s"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "page.html")
			if err := os.WriteFile(path, []byte(tc.page), 0o644); err != nil {
				t.Fatal(err)
			}
			out := t.TempDir()
			args := append([]string{}, tc.args...)
			args = append(args, "--out", out, path)
			cmd := exec.Command(os.Args[0], "-test.run=^TestPageShotHelperProcess$")
			cmd.Env = append(os.Environ(), "PAGE_SHOT_HELPER_ARGS="+strings.Join(args, "\n"))
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != exitLayout {
				t.Fatalf("page-shot exit = %v, want code %d; stdout=%q stderr=%q", err, exitLayout, stdout.String(), stderr.String())
			}
			if !strings.Contains(stderr.String(), "шрифт вне набора") || !strings.Contains(stderr.String(), "Georgia") {
				t.Fatalf("missing font finding in stderr: %q", stderr.String())
			}
		})
	}
}

// An element several states show is one element of the report, not one for each state.
func TestMergeFontResultsCountsElementOnce(t *testing.T) {
	a := fontViolation{Selector: "p", Text: "a", Family: "Georgia"}
	b := fontViolation{Selector: "p", Text: "b", Family: "Georgia"}
	got := mergeFontResults(nil, &fontResult{Violations: []fontViolation{a}}, &fontResult{Violations: []fontViolation{a, a, b}}, &fontResult{Violations: []fontViolation{a}})
	if want := []fontViolation{a, a, b}; got == nil || !slices.Equal(got.Violations, want) {
		t.Errorf("merged %v, want %v", got, want)
	}
	if got := mergeFontResults(nil, &fontResult{}); got != nil {
		t.Errorf("merged %v of states without violations, want nil", got)
	}
}
