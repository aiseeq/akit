package main

import (
	"bytes"
	"errors"
	"image/png"
	"math"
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
	// One run checks several states where it can: each state shows a text of its own, and the report must name them all.
	cases := []struct {
		name  string
		page  string
		args  []string
		texts []string
	}{
		{
			// The font of the first text is gone 4s after the page starts: the first moment sees it on a slow machine too,
			// the last never. The windows are lower than 1000 px, so the other two show only at the full height.
			name:  "earlier --at moment, full height by min-height query and by resize event",
			page:  `<!doctype html><meta charset=utf-8><style>html,body{margin:0}body{min-height:1400px;font-family:"Golos Text",sans-serif}#early{font-family:Georgia}#tall,#resized{display:none;font-family:Georgia}@media (min-height:1000px){#tall{display:block}}</style><p id=early>early moment</p><p id=tall>revealed by query</p><p id=resized>revealed by event</p><script>window.Gazette={};setTimeout(()=>{early.style.fontFamily='"Golos Text"'},4000);addEventListener('resize',()=>{resized.style.display='block'})</script>`,
			args:  []string{"--at", "0s,4500ms"},
			texts: []string{"early moment", "revealed by query", "revealed by event"},
		},
		{
			// At the full height the bubble is gone, so that the frame of the hover is the only one to show it.
			name:  "hover bubble",
			page:  `<!doctype html><meta charset=utf-8><style>body{min-height:1400px}body,button{font:16px "Golos Text"}@media (min-height:1000px){#tip{display:none}}#tip{position:fixed;top:50px;left:150px;opacity:0;background:white;color:black;font-family:Georgia}</style><button id=b>hover</button><div id=tip></div><script>window.Gazette={};b.onmouseenter=()=>{tip.innerHTML='bubble text<br>'.repeat(15);tip.style.opacity=1};b.onmouseleave=()=>tip.style.opacity=0</script>`,
			args:  []string{"--at", "0s"},
			texts: []string{"bubble text"},
		},
		{
			// The hover hides the first text, so that the frames before it are the only ones to show it.
			name:  "dark theme, hover bubble in it",
			page:  `<!doctype html><meta charset=utf-8><style>body,button{font:16px "Golos Text"}@media(prefers-color-scheme:dark){body{color-scheme:dark}#dark{font-family:Georgia}}#tip{position:fixed;top:50px;left:150px;opacity:0;background:white;color:black;font-family:Georgia}</style><button id=b>hover</button><p id=dark>dark only</p><div id=tip></div><script>window.Gazette={};b.onmouseenter=()=>{dark.hidden=true;tip.innerHTML='bubble text<br>'.repeat(15);tip.style.opacity=1};b.onmouseleave=()=>tip.style.opacity=0</script>`,
			args:  []string{"--at", "0s"},
			texts: []string{"dark only", "bubble text"},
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
			// The quote starts the text of a font finding; the warning about the bubble itself has it in other quotes.
			for _, text := range tc.texts {
				if !strings.Contains(stderr.String(), `"`+text) {
					t.Errorf("no font finding for %q in stderr: %q", text, stderr.String())
				}
			}
		})
	}
}

// The fonts of the full-height state are checked in a taller window, which no frame is to show. That window is as high as
// the page: the font of a still higher one is no finding.
func TestPageShotHoverFramesKeepWindowHeight(t *testing.T) {
	path := filepath.Join(t.TempDir(), "page.html")
	page := `<!doctype html><meta charset=utf-8><style>body{min-height:1400px}body,button{font:16px "Golos Text"}#tip{position:fixed;top:50px;left:150px;opacity:0;background:white;color:black;}@media(min-height:1600px){#b{font-family:Georgia}}</style><button id=b>hover</button><div id=tip></div><script>window.Gazette={};b.onmouseenter=()=>{tip.innerHTML='tip<br>'.repeat(15);tip.style.opacity=1};b.onmouseleave=()=>tip.style.opacity=0</script>`
	if err := os.WriteFile(path, []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPageShotHelperProcess$")
	cmd.Env = append(os.Environ(), "PAGE_SHOT_HELPER_ARGS="+strings.Join([]string{"--at", "0s", "--out", out, path}, "\n"))
	if text, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("page-shot: %v: %s", err, text)
	}
	for _, window := range viewports {
		data, err := os.ReadFile(filepath.Join(out, window.name()+"-hover-01.png"))
		if window.width != 1440 && window.width != 390 {
			if !os.IsNotExist(err) {
				t.Errorf("%s: a hover frame in a window without hover checks: %v", window.name(), err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		size, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if want := int(math.Round(float64(window.height) * window.scale)); size.Height != want {
			t.Errorf("%s: hover frame is %d px high, want the window's %d", window.name(), size.Height, want)
		}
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
