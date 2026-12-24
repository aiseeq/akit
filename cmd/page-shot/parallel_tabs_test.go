package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/proc"
)

// A page that keeps its theme in localStorage picks it on the first visit. Each
// tab must start as a fresh Chrome: the dark tab must not read what the light
// tab of the same run saved.
func TestTabsDoNotShareStorage(t *testing.T) {
	t.Parallel()
	browser := newLayoutTestBrowser(t)
	path := writeLayoutTestPage(t, "theme-persist", `<!doctype html><meta charset=utf-8><style>.dark .w{width:3000px}</style><body><div class=w>wide only in dark</div><script>let t=localStorage.getItem("theme-persist");if(!t){t=matchMedia("(prefers-color-scheme: dark)").matches?"dark":"light";localStorage.setItem("theme-persist",t)}document.body.className=t</script>`)
	got, err := shoot(browser, "file://"+path, t.TempDir(), viewport{390, 844, 1}, []time.Duration{0})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.themes) != 2 || got.themes[1].overflow == nil {
		t.Fatalf("the dark tab read the theme the light tab saved: %#v", got.themes)
	}
}

// A fresh headless Chrome gives its page no focus, so document.hasFocus() is
// false and an autofocus field draws no focus ring; a tab must be the same.
func TestTabsHaveNoFocus(t *testing.T) {
	t.Parallel()
	browser := newLayoutTestBrowser(t)
	path := writeLayoutTestPage(t, "focus", `<!doctype html><meta charset=utf-8>`+themedHoverStyle+`<style>.wide{width:3000px}</style><body><input autofocus><p id=o>page</p><script>const wide=()=>{if(document.hasFocus())o.className="wide"};wide();addEventListener("focus",wide)</script>`)
	got, err := shoot(browser, "file://"+path, t.TempDir(), viewport{390, 844, 1}, []time.Duration{300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.themes) != 2 {
		t.Fatalf("the page has a dark theme: %#v", got.themes)
	}
	for _, theme := range got.themes {
		if theme.overflow != nil {
			t.Fatalf("the %s tab has focus: %#v", theme.theme, theme.overflow)
		}
	}
}

// A class that all cells share and the handler quotes marks the group; the one
// cell with a tooltip must still be hovered.
func TestQuotedSharedClassDoesNotLiftTheGroup(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, cell, handler string }{
		{"quoted shared class", `<span class="cell c-%d">cell %d</span> `, `if(t.classList.contains("cell")&&t.dataset.row==="41")`},
		{"toggled shared class", `<span class="c-%d hl">cell %d</span> `, `t.classList.toggle("hl");if(t.dataset.row==="41")`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Forty cells are twice the candidates a page gets, enough to leave the last cell out of an even sample.
			var cells strings.Builder
			for i := 1; i <= 40; i++ {
				fmt.Fprintf(&cells, tc.cell, i, i)
			}
			tip := strings.Replace(fmt.Sprintf(tc.cell, 41, 41), ">", ` data-row="41">`, 1)
			page := `<!doctype html>` + themedHoverStyle + `<div id=root>` + cells.String() + tip + `</div><div id=p style="position:fixed;left:300px;top:20px;opacity:0;background:#fafafa;color:#111;padding:4px"></div><script>root.addEventListener("pointerover",e=>{const t=e.target;` + tc.handler + `{p.textContent="delegated light tip";p.style.opacity=1}else p.style.opacity=0})</script>`
			warnings := checkHoverPageUpTo(t, "shared-quoted", page, "dark", `[data-row="41"]`)
			if warningWithText(warnings, "delegated light tip") == nil {
				t.Fatalf("the cell with a tooltip must be among the hovered candidates: %#v", warnings)
			}
		})
	}
}

// Rows of a declared menu are its buttons or list items; a bubble of
// paragraphs with a link in each is text, not a menu.
func TestMenuRowsAreItemsNotSentences(t *testing.T) {
	t.Parallel()
	menu := `<style>.m{position:relative;display:inline-block}.m [role]{display:none;position:absolute;left:0;top:20px;width:220px;background:#fff;padding:4px;margin:0;list-style:none}@media(prefers-color-scheme:dark){.m [role]{background:#111}}.m:hover [role]{display:block}.m [role] button{display:block;width:100%;text-align:left}</style><div class=m><button>Open</button>`
	var buttons, options, paragraphs, linkFirst strings.Builder
	for i := 1; i <= 14; i++ {
		fmt.Fprintf(&buttons, `<button>Action %d</button>`, i)
		fmt.Fprintf(&options, `<li>Option %d</li>`, i)
	}
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&paragraphs, `<span style="display:block;margin:4px 0">Paragraph %d explains the term in two lines of text, see <a href="#n%d">note %d</a> here.</span>`, i, i, i)
		fmt.Fprintf(&linkFirst, `<span style="display:block;margin:4px 0"><a href="#n%d">Term %d</a> is explained here in two lines of plain text for the reader.</span>`, i, i)
	}
	bubble := `<style>.t{position:relative;display:inline-block;margin:40px}.t .b{display:none;position:absolute;left:0;top:24px;width:300px;background:#fafafa;color:#111;padding:6px;border:1px solid #999}@media(prefers-color-scheme:dark){.t .b{background:#222;color:#eee}}.t:hover .b{display:block}</style><span class=t>Term<span class=b>`
	cases := []struct {
		name, page string
		volume     bool
	}{
		{"role menu of buttons", menu + `<div role=menu>` + buttons.String() + `</div></div>`, false},
		{"listbox of list items", menu + `<ul role=listbox>` + options.String() + `</ul></div>`, false},
		{"paragraphs with a link each", bubble + paragraphs.String() + `</span></span>`, true},
		{"paragraphs opening with a link", bubble + linkFirst.String() + `</span></span>`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			warnings := checkHoverPage(t, "menu-rows", `<!doctype html>`+themedHoverStyle+tc.page, "dark")
			if volume := warningOfKind(warnings, "объём") != nil; volume != tc.volume {
				t.Fatalf("volume finding %t, want %t: %#v", volume, tc.volume, warnings)
			}
		})
	}
}

// A script file that only names the media query or reports its value does not
// pick a theme, so it gives no dark pass.
func TestScriptFileWithoutThemePickHasNoDarkPass(t *testing.T) {
	t.Parallel()
	browser := newLayoutTestBrowser(t)
	scripts := map[string]string{
		"library":   `var features=['prefers-color-scheme','prefers-reduced-motion','forced-colors'],labels={theme:'dark-mode-toggle'};`,
		"telemetry": `window.__t={dark:matchMedia('(prefers-color-scheme: dark)').matches,w:innerWidth}`,
	}
	for name, script := range scripts {
		t.Run(name, func(t *testing.T) {
			path := writeLayoutTestPage(t, "ext-"+name, `<!doctype html><meta charset=utf-8><body><p>no dark theme</p><script src="lib.js"></script>`)
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "lib.js"), []byte(script), 0o644); err != nil {
				t.Fatal(err)
			}
			if pageHasDarkTheme(t, browser, path) {
				t.Fatal("a script file that picks no theme is taken for a dark theme")
			}
		})
	}
}

// hangPage blocks the window 1440 px wide for a while; the other windows load.
const hangPage = `<!doctype html><meta charset=utf-8><h1>hang on one window</h1><script>if(innerWidth===1440){const t=Date.now();while(Date.now()-t<10000);}</script>`

// TestPageShotHelperProcess is the page-shot process that the tests below
// start with its arguments in PAGE_SHOT_HELPER_ARGS, one per line.
func TestPageShotHelperProcess(t *testing.T) {
	args := os.Getenv("PAGE_SHOT_HELPER_ARGS")
	if args == "" {
		t.Skip("runs as a child of the page-shot process tests")
	}
	if root := os.Getenv("PAGE_SHOT_TEST_SHORT_TMP_ROOT"); root != "" {
		shortTmpRoot = root
	}
	os.Args = append([]string{"page-shot"}, strings.Split(args, "\n")...)
	os.Exit(exitCode(run()))
}

// pageShotProcess makes a page-shot process with args whose stdout goes to the returned buffer.
func pageShotProcess(args ...string) (*exec.Cmd, *bytes.Buffer) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestPageShotHelperProcess$")
	cmd.Env = append(os.Environ(), "PAGE_SHOT_HELPER_ARGS="+strings.Join(args, "\n"))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	return cmd, &stdout
}

// listsAllFrames fails the test when a frame in out is not in the output.
func listsAllFrames(t *testing.T, out, output string) {
	t.Helper()
	frames, err := filepath.Glob(filepath.Join(out, "*.png"))
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) == 0 {
		t.Fatal("the windows that do not hang saved no frames")
	}
	for _, frame := range frames {
		if !strings.Contains(output, frame+"\n") {
			t.Fatalf("frame %s is on disk but not in the output:\n%s", frame, output)
		}
	}
}

// When one window fails, frames reported by the other windows stay in output.
func TestFailedWindowKeepsFramesOfOtherWindowsInOutput(t *testing.T) {
	path := writeLayoutTestPage(t, "failed-window", `<!doctype html><meta charset=utf-8><script>if(innerWidth===1440){for(;;){}}</script>`)
	out := t.TempDir()
	runCtx, cancelRun := context.WithTimeout(newLayoutTestBrowser(t), 120*time.Second)
	defer cancelRun()
	failedWindowCancel := make(chan context.CancelFunc, 1)
	go func() {
		cancelFailedWindow := <-failedWindowCancel
		// Its error means that the run is over: the check of runCtx below reports that.
		_ = waitForViewportFrames(runCtx, out, viewports[1:])
		cancelFailedWindow()
	}()
	var stdout, stderr bytes.Buffer
	err := shootViewportsWith(runCtx, "file://"+path, out, []time.Duration{0}, &stdout, &stderr, func(i int, browserCtx context.Context) context.Context {
		if i != 0 {
			return browserCtx
		}
		windowCtx, cancel := context.WithCancel(browserCtx)
		failedWindowCancel <- cancel
		return windowCtx
	})
	if runCtx.Err() != nil {
		t.Fatalf("the emergency deadline expired before the window failure: %v", runCtx.Err())
	}
	if err == nil || !strings.Contains(err.Error(), viewports[0].name()) {
		t.Fatalf("report error = %v, want failure from window %s", err, viewports[0].name())
	}
	listsAllFrames(t, out, stdout.String())
}

func waitForViewportFrames(ctx context.Context, out string, vps []viewport) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		ready := true
		for _, vp := range vps {
			for _, suffix := range []string{".png", "-full.png"} {
				if _, err := os.Stat(filepath.Join(out, vp.name()+suffix)); err != nil {
					if !os.IsNotExist(err) {
						return err
					}
					ready = false
				}
			}
		}
		if ready {
			return nil
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// A TERM while one window hangs ends the run; the frames the other windows
// saved are listed, as a run that shot them one after another lists them.
func TestTermListsFramesOfFinishedWindows(t *testing.T) {
	t.Parallel()
	path := writeLayoutTestPage(t, "term", hangPage)
	out := t.TempDir()
	cmd, stdout := pageShotProcess("--at", "0s", "--out", out, path)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid, stopped := cmd.Process.Pid, false
	defer func() {
		if !stopped {
			// The test failed before the signal: end the run and its Chrome.
			if _, err := proc.StopChild(pid, 0, nil); err != nil {
				t.Error(err)
			}
			_ = cmd.Wait() // the test has failed already; the wait only reaps the child
		}
	}()
	// Three windows save a frame and a full-page frame each; the fourth hangs.
	deadline := time.Now().Add(20 * time.Second)
	var frames []string
	for len(frames) < 6 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		var err error
		if frames, err = filepath.Glob(filepath.Join(out, "*.png")); err != nil {
			t.Fatal(err)
		}
	}
	if len(frames) < 6 {
		t.Fatalf("the windows that do not hang saved %d frames", len(frames))
	}
	// A frame is listed right after it is written; the run gives no other sign of the line.
	time.Sleep(200 * time.Millisecond) //nolint:test-fixed-sleep-before-assert // the listing of a written frame is not observable before the signal
	// The request returns when the run has ended: what is left of its tree is Chrome without its parent, and that gets
	// no grace.
	exited := make(chan error, 1)
	var ended error
	if _, err := proc.StopChild(pid, 0, func() error {
		if err := proc.SignalChild(pid, syscall.SIGTERM); err != nil {
			return err
		}
		go func() { exited <- cmd.Wait() }()
		select {
		case ended = <-exited:
			stopped = true
			return nil
		case <-time.After(30 * time.Second):
			return errors.New("the run goes on 30 s after the signal")
		}
	}); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if !errors.As(ended, &exit) {
		t.Fatalf("the run must end by the signal: %v", ended)
	}
	listsAllFrames(t, out, stdout.String())
}
