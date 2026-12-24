package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

var (
	sharedTestBrowser context.Context
	sharedTestCancel  context.CancelFunc
	sharedAllocCancel context.CancelFunc
	sharedRootCancel  context.CancelFunc
	sharedChromeErr   error
	sharedTestOnce    sync.Once
	sharedChromeTmp   string
)

// testTab is a tab of the shared Chrome.
type testTab struct {
	ctx   context.Context
	close context.CancelFunc
}

// idleTestTabs are the tabs that tests have finished with. A new tab is a new renderer process, while a navigation
// gives the next page a document and a window object of its own at a small part of that cost.
var idleTestTabs struct {
	mu   sync.Mutex
	tabs []testTab
}

func takeTestTab(browserCtx context.Context) testTab {
	idleTestTabs.mu.Lock()
	defer idleTestTabs.mu.Unlock()
	if n := len(idleTestTabs.tabs); n > 0 {
		tab := idleTestTabs.tabs[n-1]
		idleTestTabs.tabs = idleTestTabs.tabs[:n-1]
		return tab
	}
	ctx, cancel := chromedp.NewContext(browserCtx)
	return testTab{ctx: ctx, close: cancel}
}

func returnTestTab(tab testTab) {
	idleTestTabs.mu.Lock()
	defer idleTestTabs.mu.Unlock()
	idleTestTabs.tabs = append(idleTestTabs.tabs, tab)
}

type layoutTestCase struct {
	name, html string
	pairs      int
	findings   int
	contains   string
}

// The temp folder of the package goes after its last test: the crash handler of a killed Chrome outlives it for a moment
// and makes the removed profile again. The path is short for the socket of Chrome. The page-shot of a helper process
// may be killed and takes the folder it is given.
func TestMain(m *testing.M) {
	tmp := ""
	if _, helper := os.LookupEnv("PAGE_SHOT_HELPER_ARGS"); !helper {
		var err error
		if tmp, err = os.MkdirTemp("/tmp", "ps"); err == nil {
			err = os.Setenv("TMPDIR", tmp)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	code := m.Run()
	if sharedTestCancel != nil {
		sharedTestCancel()
		sharedAllocCancel()
		sharedRootCancel()
	}
	if tmp != "" {
		removeChromeTmp(tmp)
	}
	os.Exit(code)
}

func startSharedTestBrowser() {
	chrome := ""
	for _, name := range []string{"google-chrome", "chromium-browser", "/usr/bin/google-chrome"} {
		if path, err := exec.LookPath(name); err == nil {
			chrome = path
			break
		}
	}
	if chrome == "" {
		sharedChromeErr = fmt.Errorf("нет Chrome для headless-съёмки")
	} else {
		base, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		sharedRootCancel = cancel
		sharedChromeTmp, sharedChromeErr = chromeTempDir()
		if sharedChromeErr != nil {
			return
		}
		opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(chrome), chromedp.NoSandbox, chromedp.Env("TMPDIR="+sharedChromeTmp))
		allocator, cancelAllocator := chromedp.NewExecAllocator(base, opts...)
		sharedAllocCancel = cancelAllocator
		sharedTestBrowser, sharedTestCancel = chromedp.NewContext(allocator)
		if err := chromedp.Do(sharedTestBrowser); err != nil {
			sharedChromeErr = fmt.Errorf("запустить Chrome: %w", err)
			sharedTestCancel()
			sharedAllocCancel()
			sharedRootCancel()
			removeChromeTmp(sharedChromeTmp)
			sharedChromeTmp = ""
			sharedTestBrowser = nil
		}
	}
}

// newTestBrowser returns the context of the one Chrome that the browser tests share; each scenario opens a tab of its
// own there. A context made from its allocator instead would start one more Chrome.
func newTestBrowser(t *testing.T) context.Context {
	t.Helper()
	sharedTestOnce.Do(startSharedTestBrowser)
	if sharedChromeErr != nil {
		t.Fatalf("Chrome test setup: %v", sharedChromeErr)
	}
	return sharedTestBrowser
}

func newLayoutTestBrowser(t *testing.T) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser checks run in graft test-heavy")
	}
	return newTestBrowser(t)
}

func TestCheckGazette(t *testing.T) {
	browserCtx := newLayoutTestBrowser(t)
	cases := []struct {
		name    string
		html    string
		missing bool
	}{
		{name: "missing", html: "<!doctype html><html><body></body></html>", missing: true},
		{name: "present", html: "<!doctype html><script>window.Gazette={}</script><body></body>", missing: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tabCtx, cancelTab := newLayoutTestTab(t, browserCtx, writeLayoutTestPage(t, c.name, c.html), 800, 600)
			defer cancelTab()
			missing, err := checkGazette(tabCtx)
			if err != nil {
				t.Fatal(err)
			}
			if missing != c.missing {
				t.Fatalf("отсутствие Gazette: получили %t, ждали %t", missing, c.missing)
			}
		})
	}
}

func testLayoutCases(t *testing.T, browserCtx context.Context, cases []layoutTestCase, check func(context.Context) (int, string, error), failure string) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tabCtx, cancelTab := newLayoutTestTab(t, browserCtx, writeLayoutTestPage(t, c.name, c.html), 800, 600)
			defer cancelTab()
			got, report, err := check(tabCtx)
			if err != nil {
				t.Fatal(err)
			}
			if report != "" {
				t.Log(report)
			}
			if c.contains != "" && !strings.Contains(report, c.contains) {
				t.Fatalf("отчёт не содержит %q: %s", c.contains, report)
			}
			if got != c.pairs+c.findings {
				t.Fatalf("%s: %d результатов, ждали %d", failure, got, c.pairs+c.findings)
			}
		})
	}
}

func testSingleLayoutPage(t *testing.T, browserCtx context.Context, page string, check func(context.Context) (int, string, error)) (int, string, error) {
	t.Helper()
	tabCtx, cancelTab := newLayoutTestTab(t, browserCtx, writeLayoutTestPage(t, "page", page), 800, 600)
	defer cancelTab()
	return check(tabCtx)
}
