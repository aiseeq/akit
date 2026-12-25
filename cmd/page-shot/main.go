// page-shot снимает кадры HTML-страницы в headless Chrome на нескольких окнах
// и полную высоту, чтобы страницу смотрели глазами до публикации, и на каждом
// окне проверяет горизонтальный скролл, наложение подписей, выравнивание значков
// и семейства шрифтов:
// что-то из этого есть - код выхода 2.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image/png"
	"io"
	"math"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/internal/cliout"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// viewport - окно съёмки в CSS px; scale - deviceScaleFactor (масштаб экрана).
type viewport struct {
	width, height int64
	scale         float64
}

// name - имя кадра: ШИРИНАxВЫСОТА, при масштабе не 1 - ещё @МАСШТАБ.
func (v viewport) name() string {
	n := fmt.Sprintf("%dx%d", v.width, v.height)
	if v.scale != 1 {
		n += "@" + strconv.FormatFloat(v.scale, 'f', -1, 64)
	}
	return n
}

// Окна съёмки. 1536x860@1.25 - типичный ноутбук: экран 1920x1200 при
// масштабе KDE 125% даёт 1536x960 CSS px, минус панель и интерфейс браузера;
// дробный масштаб ломает раскладку и даёт горизонтальный скролл, которого нет при 1.
// Мобильную эмуляцию не включаем: у страниц артефактов нет <meta viewport> (его
// добавляет обёртка при публикации), и мобильный режим рисует их уменьшенной
// десктопной раскладкой. Окно 390 CSS px даёт ту же раскладку, что на телефоне.
// Числа таблицы — сами окна, имя каждому дал бы только повтор его размеров.
var viewports = []viewport{
	{1440, 900, 1},    //nolint:magic-number // viewport size from the table above
	{1536, 860, 1.25}, //nolint:magic-number // viewport size from the table above
	{1366, 768, 1},    //nolint:magic-number // viewport size from the table above
	{390, 844, 1},
}

// Коды выхода: 1 - съёмка не удалась или ответ не записан, 2 - кадры сняты, но есть горизонтальный
// скролл, наложение подписей, неверное выравнивание значков или шрифт вне набора страницы.
const (
	exitError  = 1
	exitLayout = 2
	// signalExitBase plus the signal number is the code of a process a signal ended.
	signalExitBase = 128
)

var (
	errOverflow = errors.New("горизонтальный скролл")
	errOverlap  = errors.New("наложение подписей")
	errAlign    = errors.New("значки не выровнены с текстом")
	errFonts    = errors.New("шрифты вне набора страницы")
	errUsage    = errors.New("ошибка использования page-shot")
)

// stdout is the output of the run.
var stdout cliout.Writer

func main() {
	err := run()
	code := exitCode(err)
	switch code {
	case 0:
	case exitLayout:
		for line := range strings.SplitSeq(err.Error(), "\n") {
			fmt.Fprintln(os.Stderr, "page-shot:", line)
		}
	default:
		fmt.Fprintln(os.Stderr, "page-shot:", err)
	}
	os.Exit(stdout.Exit("page-shot", code, exitError))
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if errors.Is(err, errUsage) || errors.Is(err, errOverflow) || errors.Is(err, errOverlap) || errors.Is(err, errAlign) || errors.Is(err, errFonts) {
		return exitLayout
	}
	return exitError
}

func run() error {
	if err := cleanupStaleChromeTmp(time.Now()); err != nil { // leftovers of killed runs only take space: the shot goes on
		fmt.Fprintf(os.Stderr, "page-shot: уборка старых временных папок Chrome: %v\n", err)
	}
	fs := flag.NewFlagSet("page-shot", flag.ContinueOnError)
	fs.Usage = func() { printUsage(fs) }
	at := fs.String("at", "1s", "моменты съёмки после загрузки через запятую (анимация - несколько)")
	out := fs.String("out", "", "папка кадров (по умолчанию <файл>-shots рядом со страницей)")
	timeout := fs.Duration("timeout", 2*time.Minute, "общий таймаут")
	selector := fs.String("element", "", "CSS-селектор: снять каждый подходящий элемент отдельным png в последний момент --at")
	polished := fs.String("polished", "", "записать итог полировки: число косяков; требует --by")
	by := fs.String("by", "", "имя автора итога полировки")
	// flag останавливается на первом позиционном аргументе, а флаги пишут и после файла.
	var positional []string
	for args := os.Args[1:]; ; {
		if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
			return nil
		} else if err != nil {
			return fmt.Errorf("аргументы: %w", err)
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(positional) != 1 {
		fs.Usage()
		return errors.New("нужен ровно один файл или URL")
	}
	if flagWasSet(fs, "polished") {
		if err := validatePolishFlags(fs); err != nil {
			return err
		}
		return recordPolish(positional[0], *polished, *by)
	}
	if flagWasSet(fs, "by") {
		return fmt.Errorf("%w: --by используется только с --polished", errUsage)
	}
	moments, err := parseMoments(*at)
	if err != nil {
		return err
	}
	target, defaultOut, err := resolveTarget(positional[0])
	if err != nil {
		return err
	}
	dir := *out
	if dir == "" {
		dir = defaultOut
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("папка кадров %s: %w", dir, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	allocCtx, cancelAlloc := newAllocator(ctx, chromedp.Flag("hide-scrollbars", true))
	defer cancelAlloc()

	if *selector != "" {
		return shootElements(allocCtx, target, dir, *selector, moments[len(moments)-1])
	}
	return shootViewports(allocCtx, target, dir, moments)
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func validatePolishFlags(fs *flag.FlagSet) error {
	var bad string
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "polished" && f.Name != "by" && bad == "" {
			bad = f.Name
		}
	})
	if bad != "" {
		return fmt.Errorf("%w: --%s нельзя использовать с --polished", errUsage, bad)
	}
	return nil
}

// chromeSocketTail is what Chrome appends to its temp folder for the singleton socket: com.google.Chrome.XXXXXX/
// SingletonSocket. A unix socket path holds at most 107 bytes, and Chrome exits when its path is longer.
const (
	chromeSocketTail = len("/com.google.Chrome.XXXXXX/SingletonSocket")
	maxSocketPath    = 107
)

// newAllocator starts Chrome with a temp folder of its own: Chrome and its crash handler leave com.google.Chrome.*
// folders in TMPDIR on every run. The returned cancel stops Chrome and removes the folder.
func newAllocator(ctx context.Context, opts ...chromedp.ExecAllocatorOption) (context.Context, func()) {
	opts = append(chromedp.DefaultExecAllocatorOptions[:], opts...)
	chromeTmp, err := chromeTempDir()
	if err != nil { //nolint:fallback-return // Chrome still runs in TMPDIR as before, it only leaves its folders there; the warning says so
		fmt.Fprintf(os.Stderr, "page-shot: временная папка Chrome: %v; Chrome пишет прямо в TMPDIR\n", err)
	} else {
		opts = append(opts, chromedp.Env("TMPDIR="+chromeTmp))
		opts = append(opts, chromedp.UserDataDir(chromeTmp))
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	return allocCtx, func() {
		cancelAlloc() // waits for the main Chrome process to exit
		if chromeTmp != "" {
			removeChromeTmp(chromeTmp)
		}
	}
}

// shortTmpRoot holds the temp folder of Chrome when TMPDIR is too long for it.
var shortTmpRoot = "/tmp"

const staleChromeTmpAge = 24 * time.Hour

// cleanupStaleChromeTmp removes abandoned run folders from the same roots used by chromeTempDir: a killed run
// cannot remove its own. A root or folder it cannot read or remove is reported in the returned error.
func cleanupStaleChromeTmp(now time.Time) error {
	var errs []error
	roots := []string{os.TempDir(), shortTmpRoot}
	seen := make(map[string]struct{}, len(roots))
	for _, root := range roots {
		if _, ok := seen[root]; ok {
			continue
		}
		seen[root] = struct{}{}
		entries, err := os.ReadDir(root)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "pshot") {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) { // its own run finished and removed it
					errs = append(errs, err)
				}
				continue
			}
			if now.Sub(info.ModTime()) > staleChromeTmpAge {
				if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// chromeTempDir makes the temp folder of Chrome under TMPDIR, or under shortTmpRoot when the singleton socket path
// under TMPDIR would be too long.
func chromeTempDir() (string, error) {
	var last error
	for _, root := range []string{os.TempDir(), shortTmpRoot} {
		dir, err := os.MkdirTemp(root, "pshot")
		if err != nil {
			last = err
			continue
		}
		if len(dir)+chromeSocketTail <= maxSocketPath {
			return dir, nil
		}
		removeChromeTmp(dir)
		last = fmt.Errorf("путь сокета Chrome под %s — %d байт, предел %d", root, len(dir)+chromeSocketTail, maxSocketPath)
	}
	return "", last
}

// removeChromeTmp removes the temp folder of Chrome. The crash handler can still write into it for a moment after
// Chrome exits, so a failed removal is retried for up to 5 s, then reported.
func removeChromeTmp(dir string) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := os.RemoveAll(dir)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(os.Stderr, "page-shot: не удалена временная папка Chrome %s: %v\n", dir, err)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// windowShot is what one window gave: its findings, its error and the lines it printed.
type windowShot struct {
	lay layout
	err error
	log *shotLog
}

// shootViewports shoots the page on every window and joins the layout findings
// into one error. Windows are shot at the same time, each in its own tab of one
// Chrome; what a window printed is replayed in the order of viewports, as a run
// one window after another would print it.
func shootViewports(allocCtx context.Context, target, dir string, moments []time.Duration) error {
	return shootViewportsWith(allocCtx, target, dir, moments, &stdout, os.Stderr, nil)
}

func shootViewportsWith(allocCtx context.Context, target, dir string, moments []time.Duration, stdout, stderr io.Writer, windowContext func(int, context.Context) context.Context) error {
	browserCtx, cancelBrowser := chromedp.NewContext(withScriptChecks(allocCtx))
	defer cancelBrowser()
	if err := chromedp.Do(browserCtx); err != nil {
		return fmt.Errorf("запустить Chrome: %w", err)
	}
	shots := make([]windowShot, len(viewports))
	logs := make([]*shotLog, len(viewports))
	for i := range logs {
		logs[i] = &shotLog{}
	}
	stopFlush := flushOnSignal(logs)
	var wg sync.WaitGroup
	for i, vp := range viewports {
		wg.Go(func() { //nolint:unbounded-goroutine-fanout // one tab per window of the fixed viewports table, four at most
			windowCtx := browserCtx
			if windowContext != nil {
				windowCtx = windowContext(i, browserCtx)
			}
			lay, err := shoot(withShotLog(windowCtx, logs[i]), target, dir, vp, moments)
			shots[i] = windowShot{lay: lay, err: err, log: logs[i]}
		})
	}
	wg.Wait()
	stopFlush()
	return reportWindowsTo(shots, stdout, stderr)
}

func reportWindowsTo(shots []windowShot, stdout, stderr io.Writer) error {
	var overflowed, overlapped, misaligned, badFonts []string
	var failed []error
	gazetteMissing, titlesReported := false, false
	for i, vp := range viewports {
		// A window that failed still lists the frames it saved, and the other
		// windows ran to the end, so their frames and findings are reported too.
		shots[i].log.replay(stdout, stderr)
		lay, err := shots[i].lay, shots[i].err
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", vp.name(), err))
			continue
		}
		// Tooltips do not depend on the window: one warning is enough.
		if !titlesReported && lay.titles != nil {
			fmt.Fprint(stderr, lay.titles.report())
		}
		titlesReported = true
		for _, theme := range lay.themes {
			window := vp.name()
			if theme.theme == "dark" {
				window += "-dark"
			}
			if theme.overflow != nil {
				fmt.Fprint(stderr, theme.overflow.report(window))
				overflowed = append(overflowed, window)
			}
			if theme.overlap != nil {
				fmt.Fprint(stderr, theme.overlap.report(window))
				overlapped = append(overlapped, window)
			}
			if theme.align != nil {
				fmt.Fprint(stderr, theme.align.report(window))
				misaligned = append(misaligned, window)
			}
			if theme.fonts != nil {
				fmt.Fprint(stderr, theme.fonts.report(window))
				badFonts = append(badFonts, window)
			}
		}
		gazetteMissing = gazetteMissing || lay.gazetteMissing
	}
	if gazetteMissing {
		fmt.Fprintln(stderr, "page-shot: предупреждение: нет разметки Gazette (gazette.js)")
	}
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	var errs []error
	if len(overflowed) > 0 {
		errs = append(errs, fmt.Errorf("%w на окнах %s", errOverflow, strings.Join(overflowed, ", ")))
	}
	if len(overlapped) > 0 {
		errs = append(errs, fmt.Errorf("%w на окнах %s", errOverlap, strings.Join(overlapped, ", ")))
	}
	if len(misaligned) > 0 {
		errs = append(errs, fmt.Errorf("%w на окнах %s", errAlign, strings.Join(misaligned, ", ")))
	}
	if len(badFonts) > 0 {
		errs = append(errs, fmt.Errorf("%w на окнах %s", errFonts, strings.Join(badFonts, ", ")))
	}
	return errors.Join(errs...)
}

// themeLayout - находки раскладки окна в одной теме.
type themeLayout struct {
	theme          string
	overflow       *overflow
	overlap        *overlapResult
	align          *alignResult
	fonts          *fontResult
	gazetteMissing bool
}

// layout preserves separate findings for each color scheme.
type layout struct {
	themes         []themeLayout
	titles         *titleTips
	gazetteMissing bool
}

// shoot opens the page anew on each window, so animation and layout start from
// zero, and returns the layout findings at the last moment of the shot.
// browserCtx is a context of a running Chrome: the window opens as a new tab of it.
func shoot(browserCtx context.Context, target, dir string, vp viewport, moments []time.Duration) (layout, error) {
	tabCtx, cancel, err := openTab(browserCtx)
	if err != nil {
		return layout{}, err
	}
	defer cancel()
	emulate := chromedp.EmulateViewport(vp.width, vp.height, chromedp.EmulateScale(vp.scale))
	if err := chromedp.Do(tabCtx, emulate, chromedp.Navigate(target)); err != nil {
		return layout{}, fmt.Errorf("открыть страницу: %w", err)
	}
	fonts, err := captureThemeFrames(tabCtx, dir, vp, moments, "light")
	if err != nil {
		return layout{}, err
	}
	light, titles, err := finishTheme(tabCtx, dir, vp, "light", fonts)
	if err != nil {
		return layout{}, err
	}
	combined := layout{themes: []themeLayout{light}, titles: titles, gazetteMissing: light.gazetteMissing}
	// Theme inspection runs after the light capture and checks so the light path
	// keeps the same timing and side effects as the original screenshot pass.
	needsDark, err := hasDarkTheme(tabCtx)
	if err != nil {
		return layout{}, err
	}
	var hoverFonts *fontResult
	if needsDark {
		dark, err := shootDarkTheme(browserCtx, target, dir, vp, moments)
		if err != nil {
			return layout{}, err
		}
		combined.themes = append(combined.themes, dark)
	} else if hoverFonts, err = reportHoverWarnings(tabCtx, dir, vp, "light"); err != nil {
		return layout{}, err
	}
	// Last in this tab: the resize may change the page, and no frame is to show that.
	fullFonts, err := checkFontsAtHeightOf(tabCtx, vp, filepath.Join(dir, vp.name()+"-full.png"))
	if err != nil {
		return layout{}, err
	}
	combined.themes[0].fonts = mergeFontResults(light.fonts, hoverFonts, fullFonts)
	return combined, nil
}

// openTab opens a tab of the running Chrome in the state a fresh Chrome gives
// its first tab: a browser context of its own, so the tab does not see the
// storage and cookies of other tabs, and a window without focus, so
// document.hasFocus() is false and an autofocus field draws no focus ring.
func openTab(browserCtx context.Context) (context.Context, context.CancelFunc, error) {
	browser := chromedp.FromContext(browserCtx).Browser
	profile, err := cdp.Call(browserCtx, browser, target.CreateBrowserContext, target.CreateBrowserContextParams{})
	if err != nil {
		return nil, nil, fmt.Errorf("контекст браузера для вкладки: %w", err)
	}
	dispose := func() {
		params := target.DisposeBrowserContextParams{BrowserContextID: profile.BrowserContextID}
		// After the run's deadline Chrome goes away with all its contexts.
		if _, err := cdp.Call(browserCtx, browser, target.DisposeBrowserContext, params); err != nil && browserCtx.Err() == nil {
			// The tab is closed already; the context goes away with Chrome.
			printErr(browserCtx, fmt.Sprintf("page-shot: контекст браузера %s не закрыт: %v\n", profile.BrowserContextID, err))
		}
	}
	newWindow, focus := true, false
	tab, err := cdp.Call(browserCtx, browser, target.CreateTarget, target.CreateTargetParams{
		URL:              "about:blank",
		BrowserContextID: profile.BrowserContextID,
		NewWindow:        &newWindow,
		Focus:            &focus,
	})
	if err != nil {
		dispose()
		return nil, nil, fmt.Errorf("открыть вкладку: %w", err)
	}
	tabCtx, cancelTab := chromedp.NewContext(browserCtx, chromedp.WithTargetID(tab.TargetID))
	return tabCtx, func() { cancelTab(); dispose() }, nil
}

func captureThemeFrames(ctx context.Context, dir string, vp viewport, moments []time.Duration, theme string) (*fontResult, error) {
	var elapsed, checking time.Duration
	var fonts *fontResult
	for i, m := range moments {
		// The font check between two moments is part of the wait: the next frame shows the page at its own moment.
		if err := chromedp.Do(ctx, chromedp.Sleep(max(0, m-elapsed-checking))); err != nil {
			return nil, fmt.Errorf("ожидание до %s: %w", m, err)
		}
		elapsed = m
		frame, err := chromedp.Run(ctx, chromedp.CaptureScreenshot())
		if err != nil {
			return nil, fmt.Errorf("кадр %s: %w", m, err)
		}
		if err := save(ctx, filepath.Join(dir, frameName(vp, moments, i, theme)), frame); err != nil {
			return nil, err
		}
		checkStart := time.Now()
		found, err := checkFonts(ctx)
		if err != nil {
			return nil, err
		}
		checking = time.Since(checkStart)
		fonts = mergeFontResults(fonts, found)
	}
	return fonts, nil
}

func shootDarkTheme(browserCtx context.Context, target, dir string, vp viewport, moments []time.Duration) (themeLayout, error) {
	darkCtx, cancelDark, err := openTab(browserCtx)
	if err != nil {
		return themeLayout{}, err
	}
	defer cancelDark()
	emulate := chromedp.EmulateViewport(vp.width, vp.height, chromedp.EmulateScale(vp.scale))
	if err := chromedp.Do(darkCtx, emulate); err != nil {
		return themeLayout{}, fmt.Errorf("тёмное окно %s: %w", vp.name(), err)
	}
	if err := setColorScheme(darkCtx, "dark"); err != nil {
		return themeLayout{}, err
	}
	if err := chromedp.Do(darkCtx, chromedp.Navigate(target)); err != nil {
		return themeLayout{}, fmt.Errorf("открыть страницу в тёмной теме: %w", err)
	}
	fonts, err := captureThemeFrames(darkCtx, dir, vp, moments, "dark")
	if err != nil {
		return themeLayout{}, err
	}
	dark, _, err := finishTheme(darkCtx, dir, vp, "dark", fonts)
	if err != nil {
		return themeLayout{}, err
	}
	hoverFonts, err := reportHoverWarnings(darkCtx, dir, vp, "dark")
	if err != nil {
		return themeLayout{}, err
	}
	dark.fonts = mergeFontResults(dark.fonts, hoverFonts)
	return dark, nil
}

// darkThemeJS looks for a dark theme in the styles, the color-scheme of the
// page and inline scripts. A color-scheme without dark (light, only light)
// keeps the page light under a dark system scheme, so it is no sign.
const darkThemeJS = `(() => {
  const media=/prefers-color-scheme\s*:\s*(dark|light)/i;
  const rules=rules=>{for(const rule of rules){if(rule.conditionText&&media.test(rule.conditionText))return true;try{if(rule.cssRules&&rules(rule.cssRules))return true;}catch(_){}}return false;};
  for(const sheet of document.styleSheets){try{if(rules(sheet.cssRules||[]))return true;}catch(_){}}
  const scheme=/\bdark\b/i.test(getComputedStyle(document.documentElement).colorScheme);
  const meta=[...document.querySelectorAll('meta[name="color-scheme" i]')].some(m=>/\bdark\b/i.test(m.content));
  const script=[...document.scripts].map(s=>s.textContent).join('\n');
  return scheme||meta||/matchMedia\s*\([^)]*prefers-color-scheme|prefers-color-scheme[^\n]{0,80}dark/i.test(script);
})()`

func hasDarkTheme(ctx context.Context) (bool, error) {
	detected, err := chromedp.Run(ctx, chromedp.Evaluate[bool](darkThemeJS))
	if err != nil {
		return false, fmt.Errorf("проверка признаков тёмной темы: %w", err)
	}
	if detected {
		return true, nil
	}
	return externalScriptPicksTheme(ctx)
}

// A script file picks a theme when it names prefers-color-scheme anywhere,
// asks matchMedia (the query may sit in a variable) and writes to the page.
// A file is often a library that only names the media query or reports its
// value, so the query alone is no sign, unlike in an inline script.
var (
	mediaCall = regexp.MustCompile(`matchMedia\s*\(`)
	pageWrite = regexp.MustCompile(`classList\s*\.\s*(?:add|toggle|replace)\s*\(|className\s*=[^=]|setAttribute\s*\(|dataset\s*\.\s*\w+\s*=[^=]|\.style\s*\.\s*\w+\s*=[^=]|setProperty\s*\(`)
)

// picksTheme tells whether the text of a script file picks a theme.
func picksTheme(script []byte) bool {
	// The plain search skips most of a big file faster than the patterns.
	return bytes.Contains(script, []byte("prefers-color-scheme")) && mediaCall.Match(script) && pageWrite.Match(script)
}

// scriptChecks keeps the checks of script files for all windows of one run:
// the windows load the same files, and a big file is fetched and read once.
type scriptChecks struct {
	mu    sync.Mutex
	byURL map[string]*scriptCheck
}

type scriptCheck struct {
	once  sync.Once
	picks bool
	err   error
}

type scriptChecksKey struct{}

// withScriptChecks gives the windows under ctx one store of script checks.
func withScriptChecks(ctx context.Context) context.Context {
	return context.WithValue(ctx, scriptChecksKey{}, &scriptChecks{byURL: map[string]*scriptCheck{}})
}

// checkScript runs fetch for src once per store of ctx; without a store, every time.
func checkScript(ctx context.Context, src string, fetch func() ([]byte, error)) (bool, error) {
	run := func(c *scriptCheck) {
		text, err := fetch()
		c.picks, c.err = err == nil && picksTheme(text), err
	}
	checks, ok := ctx.Value(scriptChecksKey{}).(*scriptChecks)
	if !ok {
		c := &scriptCheck{}
		run(c)
		return c.picks, c.err
	}
	checks.mu.Lock()
	c, ok := checks.byURL[src]
	if !ok {
		c = &scriptCheck{}
		checks.byURL[src] = c
	}
	checks.mu.Unlock()
	c.once.Do(func() { run(c) })
	return c.picks, c.err
}

// externalScriptPicksTheme looks for a theme pick in the scripts the page
// loaded from files, which document.scripts gives without their text.
func externalScriptPicksTheme(ctx context.Context) (bool, error) {
	logCtx := ctx
	return chromedp.Run(ctx, chromedp.Action[bool](func(ctx context.Context, target *chromedp.Target) (bool, error) {
		tree, err := cdp.Call(ctx, target, page.GetResourceTree, cdp.Empty{})
		if err != nil {
			return false, fmt.Errorf("ресурсы страницы: %w", err)
		}
		if tree.FrameTree == nil || tree.FrameTree.Frame == nil {
			return false, nil
		}
		for _, res := range tree.FrameTree.Resources {
			if res.Type != network.ResourceTypeScript || res.Failed || res.Canceled {
				continue
			}
			picks, err := checkScript(logCtx, res.URL, func() ([]byte, error) {
				content, err := cdp.Call(ctx, target, page.GetResourceContent, page.GetResourceContentParams{FrameID: tree.FrameTree.Frame.ID, URL: res.URL})
				if err != nil {
					return nil, err
				}
				return content.Content, nil
			})
			if err != nil {
				// The shot does not depend on one script: say what was not checked and go on.
				printErr(logCtx, fmt.Sprintf("page-shot: текст скрипта %s недоступен, выбор тёмной темы в нём не проверен: %v\n", res.URL, err))
				continue
			}
			if picks {
				return true, nil
			}
		}
		return false, nil
	}))
}

func frameName(vp viewport, moments []time.Duration, index int, theme string) string {
	suffix := ""
	if len(moments) > 1 {
		suffix = "-" + moments[index].String()
	}
	if theme == "dark" {
		suffix += "-dark"
	}
	return vp.name() + suffix + ".png"
}

func finishTheme(ctx context.Context, dir string, vp viewport, theme string, fonts *fontResult) (themeLayout, *titleTips, error) {
	lay := themeLayout{theme: theme}
	var err error
	if theme == "light" {
		if lay.gazetteMissing, err = checkGazette(ctx); err != nil {
			return themeLayout{}, nil, err
		}
	}
	if lay.overflow, err = checkOverflow(ctx); err != nil {
		return themeLayout{}, nil, err
	}
	if lay.overlap, err = checkOverlap(ctx); err != nil {
		return themeLayout{}, nil, err
	}
	if lay.align, err = checkAlign(ctx); err != nil {
		return themeLayout{}, nil, err
	}
	titles, fullFrame, err := finishThemeInspections(ctx, theme, checkTitles, func(ctx context.Context) ([]byte, error) {
		return chromedp.Run(ctx, chromedp.FullScreenshot(100))
	})
	if err != nil {
		return themeLayout{}, nil, err
	}
	lay.fonts = fonts
	name := vp.name()
	if theme == "dark" {
		name += "-dark"
	}
	if err := save(ctx, filepath.Join(dir, name+"-full.png"), fullFrame); err != nil {
		return themeLayout{}, nil, err
	}
	return lay, titles, nil
}

func finishThemeInspections(
	ctx context.Context,
	theme string,
	titlesCheck func(context.Context) (*titleTips, error),
	fullScreenshot func(context.Context) ([]byte, error),
) (*titleTips, []byte, error) {
	var titles *titleTips
	if theme == "light" { // the tooltips do not depend on the theme
		var err error
		if titles, err = titlesCheck(ctx); err != nil {
			return nil, nil, err
		}
	}
	frame, err := fullScreenshot(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("кадр полной высоты: %w", err)
	}
	return titles, frame, nil
}

// checkFontsAtHeightOf checks the fonts of the page as its full-height frame shows it: the browser makes the window
// as high as the page only while it captures, so the check gives the window that height again.
func checkFontsAtHeightOf(ctx context.Context, vp viewport, framePath string) (*fontResult, error) {
	frame, err := os.Open(framePath)
	if err != nil {
		return nil, fmt.Errorf("размер кадра: %w", err)
	}
	defer frame.Close()
	size, err := png.DecodeConfig(frame)
	if err != nil {
		return nil, fmt.Errorf("размер кадра: %w", err)
	}
	height := max(vp.height, int64(math.Round(float64(size.Height)/vp.scale)))
	if err := chromedp.Do(ctx, chromedp.EmulateViewport(vp.width, height, chromedp.EmulateScale(vp.scale))); err != nil {
		return nil, fmt.Errorf("высота окна по кадру: %w", err)
	}
	return checkFonts(ctx)
}

// mergeFontResults joins what the states of one page show. An element seen in several states counts once: of equal
// violations the merged result holds as many as the state with the most of them.
func mergeFontResults(results ...*fontResult) *fontResult {
	var merged *fontResult
	kept := make(map[fontViolation]int)
	for _, result := range results {
		if result == nil || len(result.Violations) == 0 {
			continue
		}
		if merged == nil {
			merged = &fontResult{}
		}
		seen := make(map[fontViolation]int)
		for _, v := range result.Violations {
			if seen[v]++; seen[v] > kept[v] {
				kept[v] = seen[v]
				merged.Violations = append(merged.Violations, v)
			}
		}
	}
	return merged
}

// reportHoverWarnings prints the warnings about hover bubbles and returns what the fonts of their frames show.
func reportHoverWarnings(ctx context.Context, dir string, vp viewport, theme string) (*fontResult, error) {
	if vp.width != 1440 && vp.width != 390 {
		return &fontResult{}, nil // no hover frames in this window
	}
	frameBase := vp.name()
	if theme == "dark" {
		frameBase += "-dark"
	}
	warnings, fonts, err := checkHoverBubbles(ctx, theme, float64(vp.height), filepath.Join(dir, frameBase+"-hover.png"))
	if err != nil {
		return nil, err
	}
	for i := range warnings {
		printErr(ctx, warnings[i].report())
	}
	return fonts, nil
}

func checkGazette(ctx context.Context) (bool, error) {
	missing, err := chromedp.Run(ctx, chromedp.Evaluate[bool]("typeof window.Gazette === 'undefined'"))
	if err != nil {
		return false, fmt.Errorf("проверка Gazette: %w", err)
	}
	return missing, nil
}

func save(ctx context.Context, path string, buf []byte) error {
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		return fmt.Errorf("запись кадра: %w", err)
	}
	printOut(ctx, path+"\n")
	return nil
}

// shotLog keeps the lines a window prints while windows are shot at the same
// time, so that they can be printed in a fixed order afterwards.
type shotLog struct {
	mu    sync.Mutex
	lines []shotLine
}

type shotLine struct {
	stderr bool
	text   string
}

type shotLogKey struct{}

// withShotLog makes printOut and printErr under ctx write to log.
func withShotLog(ctx context.Context, log *shotLog) context.Context {
	return context.WithValue(ctx, shotLogKey{}, log)
}

// printOut writes text to the log of ctx or, without one, to stdout.
func printOut(ctx context.Context, text string) { emit(ctx, false, text) }

// printErr writes text to the log of ctx or, without one, to stderr.
func printErr(ctx context.Context, text string) { emit(ctx, true, text) }

func emit(ctx context.Context, stderr bool, text string) {
	if log, ok := ctx.Value(shotLogKey{}).(*shotLog); ok {
		log.mu.Lock()
		log.lines = append(log.lines, shotLine{stderr: stderr, text: text})
		log.mu.Unlock()
		return
	}
	if stderr {
		fmt.Fprint(os.Stderr, text)
	} else {
		fmt.Fprint(&stdout, text)
	}
}

// flushOnSignal makes a TERM or INT that comes while the windows are shot
// print what each window has printed so far, in the order of windows, and
// then end the process by the same signal. A run that shoots one window after
// another has printed those lines by then. The returned func turns this off
// before the windows are reported.
func flushOnSignal(logs []*shotLog) func() {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	done := make(chan struct{})
	var mu sync.Mutex
	stopped := false
	go func() {
		select {
		case sig := <-sigs:
			mu.Lock()
			if !stopped {
				for _, log := range logs {
					log.replay(&stdout, os.Stderr)
				}
			}
			signal.Reset(sig)
			s, ok := sig.(syscall.Signal)
			if !ok {
				os.Exit(exitError)
			}
			if err := syscall.Kill(os.Getpid(), s); err != nil {
				fmt.Fprintf(os.Stderr, "page-shot: остановка по сигналу %v: %v\n", s, err)
				os.Exit(signalExitBase + int(s))
			}
			// The signal ends the process; the lock keeps the windows from being reported.
			select {}
		case <-done:
		}
	}()
	return func() {
		mu.Lock()
		stopped = true
		mu.Unlock()
		signal.Stop(sigs)
		close(done)
	}
}

// replay writes the kept lines in the order they were printed.
func (l *shotLog) replay(stdout, stderr io.Writer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if line.stderr {
			fmt.Fprint(stderr, line.text)
		} else {
			fmt.Fprint(stdout, line.text)
		}
	}
}

func parseMoments(s string) ([]time.Duration, error) {
	var res []time.Duration
	for part := range strings.SplitSeq(s, ",") {
		d, err := time.ParseDuration(strings.TrimSpace(part))
		if err != nil {
			return nil, fmt.Errorf("--at %q: %w", part, err)
		}
		if d < 0 || (len(res) > 0 && d <= res[len(res)-1]) {
			return nil, fmt.Errorf("--at: моменты должны идти по возрастанию и быть неотрицательными: %q", s)
		}
		res = append(res, d)
	}
	return res, nil
}

// resolveTarget превращает путь к файлу в file:// URL; URL оставляет как есть.
func resolveTarget(arg string) (target, outDir string, err error) {
	if u, perr := url.Parse(arg); perr == nil && (u.Scheme == "http" || u.Scheme == "https") {
		return arg, filepath.Join(".", "page-shots"), nil
	}
	abs, err := filepath.Abs(arg)
	if err != nil {
		return "", "", fmt.Errorf("путь к странице: %w", err)
	}
	if _, err := os.Stat(abs); err != nil {
		return "", "", fmt.Errorf("страница: %w", err)
	}
	base := strings.TrimSuffix(filepath.Base(abs), filepath.Ext(abs))
	return (&url.URL{Scheme: "file", Path: abs}).String(), filepath.Join(filepath.Dir(abs), base+"-shots"), nil
}

// overflow - горизонтальное переполнение страницы: документ шире окна.
type overflow struct {
	ScrollWidth int          `json:"scrollWidth"`
	ClientWidth int          `json:"clientWidth"`
	Culprits    []overflower `json:"culprits"`
}

// overflower - элемент, который вылезает правее окна.
type overflower struct {
	Selector string  `json:"selector"`
	Right    float64 `json:"right"`
}

// maxCulprits - сколько вылезающих элементов показывать на окно.
const maxCulprits = 5

// overflowTolerance - допуск переполнения в CSS px (объяснение у overflowJS);
// overflowToleranceJS - то же число для скрипта.
const (
	overflowTolerance   = 1
	overflowToleranceJS = "1"
)

// overflowJS меряет документ и ищет элементы правее окна. Допуск 1 px: при
// дробном масштабе (1.25) scrollWidth и границы округляются и дают лишний пиксель
// без всякого скролла. Виновник - либо элемент, чей бокс вылезает, а бокс родителя
// нет (его потомки вылезают вслед за ним и в список не идут), либо элемент, чей
// бокс влезает, а своё содержимое (длинная строка в pre) вылезает и ни один
// дочерний элемент не вылезает. Внутри предка с overflow-x не visible скролла
// страницы нет, такие элементы пропускаются.
const overflowJS = `(() => {
  const tol = ` + overflowToleranceJS + `;
  const se = document.scrollingElement || document.documentElement;
  const cw = se.clientWidth;
  const res = {scrollWidth: se.scrollWidth, clientWidth: cw, culprits: []};
  if (se.scrollWidth - cw <= tol || !document.body) return res;
  const out = x => x > cw + tol;
  const boxRight = el => el.getBoundingClientRect().right;
  const extent = el => {
    const r = el.getBoundingClientRect();
    return getComputedStyle(el).overflowX === 'visible' ? Math.max(r.right, r.left + el.scrollWidth) : r.right;
  };
  const clipped = el => {
    for (let p = el.parentElement; p && p !== document.body; p = p.parentElement) {
      if (getComputedStyle(p).overflowX !== 'visible') return true;
    }
    return false;
  };
  const describe = el => {
    const tag = el.tagName.toLowerCase();
    if (el.id) return tag + '#' + el.id;
    const cls = typeof el.className === 'string' ? el.className.trim().split(/\s+/).filter(Boolean).slice(0, 2) : [];
    return cls.length ? tag + '.' + cls.join('.') : tag;
  };
  const found = [];
  for (const el of document.body.querySelectorAll('*')) {
    const ext = extent(el);
    if (!out(ext) || clipped(el)) continue;
    const p = el.parentElement;
    const ownBox = out(boxRight(el)) && !(p && p !== document.body && out(boxRight(p)));
    const ownContent = !out(boxRight(el)) && ![...el.children].some(c => out(extent(c)));
    if (ownBox || ownContent) found.push({selector: describe(el), right: Math.round(ext * 100) / 100});
  }
  found.sort((a, b) => b.right - a.right);
  res.culprits = found;
  return res;
})()`

// checkOverflow возвращает переполнение по ширине или nil, если страница влезает.
func checkOverflow(ctx context.Context) (*overflow, error) {
	ov, err := chromedp.Run(ctx, chromedp.Evaluate[overflow](overflowJS))
	if err != nil {
		return nil, fmt.Errorf("проверка ширины: %w", err)
	}
	if ov.ScrollWidth-ov.ClientWidth <= overflowTolerance {
		return nil, nil
	}
	return &ov, nil
}

// report - текст для stderr: окно, на сколько шире, вылезающие элементы.
func (o *overflow) report(name string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "page-shot: %s: горизонтальный скролл, страница шире окна на %d px (scrollWidth %d, окно %d)\n",
		name, o.ScrollWidth-o.ClientWidth, o.ScrollWidth, o.ClientWidth)
	if len(o.Culprits) == 0 {
		b.WriteString("  вылезающих элементов не нашлось (возможно, псевдоэлемент или отступ)\n")
	}
	for i, c := range o.Culprits {
		if i == maxCulprits {
			fmt.Fprintf(&b, "  ...и ещё %d\n", len(o.Culprits)-maxCulprits)
			break
		}
		fmt.Fprintf(&b, "  %s right=%g\n", c.Selector, c.Right)
	}
	return b.String()
}

// printUsage печатает справку page-shot -h в fs.Output().
func printUsage(fs *flag.FlagSet) {
	fmt.Fprintln(fs.Output(), "usage: page-shot [--at 2s,6s] [--out DIR] [--element CSS] <file.html|URL>")
	fmt.Fprintln(fs.Output(), "       page-shot --polished N --by ИМЯ <file.html|URL> — записать итог полировки и подсказать, можно ли пропустить следующую.")
	fmt.Fprintln(fs.Output(), "Без разметки Gazette - предупреждение, код выхода не меняет; с --element проверки раскладки и Gazette не выполняются.")
	fs.PrintDefaults()
	fmt.Fprintln(fs.Output(), windowsHelp())
	fmt.Fprintf(fs.Output(), "--element: только окно %s, каждый элемент целиком в <id>.png (без id - el-<n>.png), без проверок раскладки.\n", elementViewport.name())
	fmt.Fprintln(fs.Output(), "Код выхода 2 - на каком-то окне горизонтальный скролл, наложение подписей, неверное выравнивание значка или неподходящий шрифт; подробности в stderr.")
	fmt.Fprintln(fs.Output(), "Подсказки title= (и <title> в SVG) - предупреждение в stderr с числом и первыми 5, код выхода не меняют: их рисует браузер цветами системы.")
	fmt.Fprintf(fs.Output(), "Тёмные кадры снимаются при признаках тёмной темы; пузыри проверяются только в выбранной теме (до %d наведений на окно), предупреждения не меняют код выхода.\n", maxHoverCandidates)
	fmt.Fprintln(fs.Output(), "В открытых shadowRoot проверяются только шрифты и пузыри; iframe и закрытые shadowRoot не обходятся.")
}

// windowsHelp - строка справки с окнами съёмки из viewports: справка и кадры не расходятся.
func windowsHelp() string {
	names := make([]string, len(viewports))
	for i, vp := range viewports {
		names[i] = vp.name()
	}
	return "Окна (CSS px, @ - масштаб экрана): " + strings.Join(names, ", ") +
		"; на каждом кадры моментов --at (<окно>.png, при нескольких моментах <окно>-<момент>.png) и <окно>-full.png полной высоты, при признаках тёмной темы то же самое в ней с суффиксом -dark: <окно>-dark.png, <окно>-dark-full.png."
}
