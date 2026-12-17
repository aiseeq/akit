package main

import (
	"bytes"
	"errors"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPageShotChecksFontsInEveryCapturedState(t *testing.T) {
	if testing.Short() {
		t.Skip("browser checks run in graft test-heavy")
	}
	cases := []struct {
		name string
		page string
		args []string
	}{
		{
			// The font is gone 4s after the page starts: the first moment sees it on a slow machine too, the last never.
			name: "earlier --at moment",
			page: `<!doctype html><meta charset=utf-8><style>body{font-family:"Golos Text",sans-serif}</style><p id=early style="font-family:Georgia">early moment</p><script>window.Gazette={};setTimeout(()=>{early.style.fontFamily='"Golos Text"'},4000)</script>`,
			args: []string{"--at", "0s,4500ms"},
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
			name: "hover bubble",
			page: `<!doctype html><meta charset=utf-8><style>body,button{font:16px "Golos Text"}#tip{position:fixed;top:50px;left:150px;opacity:0;background:white;color:black;font-family:Georgia}</style><button id=b>hover</button><div id=tip></div><script>window.Gazette={};b.onmouseenter=()=>{tip.innerHTML='tip<br>'.repeat(15);tip.style.opacity=1};b.onmouseleave=()=>tip.style.opacity=0</script>`,
			args: []string{"--at", "0s"},
		},
		{
			name: "hover bubble in the dark theme",
			page: `<!doctype html><meta charset=utf-8><style>@media(prefers-color-scheme:dark){body{color-scheme:dark}}body,button{font:16px "Golos Text"}#tip{position:fixed;top:50px;left:150px;opacity:0;background:white;color:black;font-family:Georgia}</style><button id=b>hover</button><div id=tip></div><script>window.Gazette={};b.onmouseenter=()=>{tip.innerHTML='tip<br>'.repeat(15);tip.style.opacity=1};b.onmouseleave=()=>tip.style.opacity=0</script>`,
			args: []string{"--at", "0s"},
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

// The fonts of the full-height state are checked in a taller window, which no frame is to show.
func TestPageShotHoverFrameKeepsWindowHeight(t *testing.T) {
	path := filepath.Join(t.TempDir(), "page.html")
	page := `<!doctype html><meta charset=utf-8><style>body{min-height:1400px}body,button{font:16px "Golos Text"}#tip{position:fixed;top:50px;left:150px;opacity:0;background:white;color:black;}</style><button id=b>hover</button><div id=tip></div><script>window.Gazette={};b.onmouseenter=()=>{tip.innerHTML='tip<br>'.repeat(15);tip.style.opacity=1};b.onmouseleave=()=>tip.style.opacity=0</script>`
	if err := os.WriteFile(path, []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPageShotHelperProcess$")
	cmd.Env = append(os.Environ(), "PAGE_SHOT_HELPER_ARGS="+strings.Join([]string{"--at", "0s", "--out", out, path}, "\n"))
	if text, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("page-shot: %v: %s", err, text)
	}
	frame, err := os.Open(filepath.Join(out, "1440x900-hover-01.png"))
	if err != nil {
		t.Fatal(err)
	}
	defer frame.Close()
	size, err := png.DecodeConfig(frame)
	if err != nil {
		t.Fatal(err)
	}
	if size.Height != 900 {
		t.Errorf("hover frame is %d px high, want the window's 900", size.Height)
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
