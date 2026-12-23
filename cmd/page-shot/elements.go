package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// elementViewport - окно снимков элементов: типичный ноутбук (см. viewports).
var elementViewport = viewports[1]

// element - найденный по селектору элемент: id и бокс в CSS px от начала документа.
type element struct {
	ID     string  `json:"id"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// elementsJS находит элементы по селектору (подставляется JSON-строкой) и меряет их боксы от начала документа.
const elementsJS = `[...document.querySelectorAll(%s)].map(el => {
  const r = el.getBoundingClientRect();
  return {id: el.id, x: r.left + scrollX, y: r.top + scrollY, width: r.width, height: r.height};
})`

// errNoFrame: the page has nothing to shoot in this theme, the other one may.
var errNoFrame = errors.New("снимать нечего")

// safeID - id, годный в имя файла как есть.
var safeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// elementNames - имена png по порядку элементов: <id>.png, у элемента без id, с id не для имени файла или
// с повтором id - el-<n>.png, n - номер элемента среди найденных с 1; занятое имя получает ещё «_». suffix
// добавляется к имени; taken - имена уже снятых кадров: id «a-dark» светлой темы не затирается тёмным кадром «a».
func elementNames(els []element, suffix string, taken []string) []string {
	names := make([]string, len(els))
	used := map[string]bool{}
	for _, name := range taken {
		used[name] = true
	}
	for i, el := range els {
		names[i] = el.ID + suffix + ".png"
		if !safeID.MatchString(el.ID) || used[names[i]] {
			names[i] = "el-" + strconv.Itoa(i+1) + suffix + ".png"
		}
		for used[names[i]] {
			names[i] = "_" + names[i]
		}
		used[names[i]] = true
	}
	return names
}

// clip - бокс элемента целыми CSS px наружу: снимок не срезает край дробного бокса.
func (el element) clip() *page.Viewport {
	x, y := math.Floor(el.X), math.Floor(el.Y)
	return &page.Viewport{X: x, Y: y, Width: math.Ceil(el.X+el.Width) - x, Height: math.Ceil(el.Y+el.Height) - y, Scale: 1}
}

// screenshot снимает бокс элемента PNG, часть ниже окна тоже.
func (el element) screenshot() chromedp.Action[[]byte] {
	return func(ctx context.Context, t *chromedp.Target) ([]byte, error) {
		yes := true
		r, err := cdp.Call(ctx, t, page.CaptureScreenshot, page.CaptureScreenshotParams{
			Clip: el.clip(), CaptureBeyondViewport: &yes, FromSurface: &yes,
		})
		if err != nil {
			return nil, err
		}
		return r.Data, nil
	}
}

// shootElements снимает каждый элемент по селектору целиком, даже выше окна, на одном окне в последний момент
// съёмки и пишет <id>.png в dir, при признаках тёмной темы ещё <id>-dark.png. Элемент нулевого размера (скрыт)
// пропускается с пометкой в stderr.
func shootElements(allocCtx context.Context, target, dir, selector string, moment time.Duration) error {
	tabCtx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	vp := elementViewport
	emulate := chromedp.EmulateViewport(vp.width, vp.height, chromedp.EmulateScale(vp.scale))
	if err := chromedp.Do(tabCtx, emulate, chromedp.Navigate(target), chromedp.Sleep(moment)); err != nil {
		return fmt.Errorf("открыть страницу: %w", err)
	}
	names, lightErr := captureElements(tabCtx, dir, selector, "", nil)
	if lightErr != nil && !errors.Is(lightErr, errNoFrame) {
		return lightErr
	}
	tips, err := checkTitles(tabCtx)
	if err != nil {
		return err
	}
	if tips != nil {
		fmt.Fprint(os.Stderr, tips.report())
	}
	needsDark, err := hasDarkTheme(tabCtx)
	if err != nil {
		return err
	}
	if !needsDark {
		return lightErr
	}
	darkCtx, cancelDark, err := openTab(tabCtx)
	if err != nil {
		return err
	}
	defer cancelDark()
	if err := chromedp.Do(darkCtx, emulate); err != nil {
		return fmt.Errorf("тёмное окно %s: %w", vp.name(), err)
	}
	if err := setColorScheme(darkCtx, "dark"); err != nil {
		return err
	}
	if err := chromedp.Do(darkCtx, chromedp.Navigate(target), chromedp.Sleep(moment)); err != nil {
		return fmt.Errorf("открыть страницу в тёмной теме: %w", err)
	}
	_, darkErr := captureElements(darkCtx, dir, selector, "-dark", names)
	if darkErr != nil {
		darkErr = fmt.Errorf("тёмная тема: %w", darkErr)
	}
	// An element of one theme alone, such as its logo: the frames of that theme are what was asked for.
	switch {
	case lightErr != nil && darkErr != nil:
		return errors.Join(lightErr, darkErr)
	case errors.Is(darkErr, errNoFrame):
		fmt.Fprintf(os.Stderr, "page-shot: %v\n", darkErr)
		return nil
	case lightErr != nil:
		fmt.Fprintf(os.Stderr, "page-shot: светлая тема: %v\n", lightErr)
	}
	return darkErr
}

// captureElements returns the names of the frames it was to save; suffix and taken are for elementNames.
func captureElements(tabCtx context.Context, dir, selector, suffix string, taken []string) ([]string, error) {
	js, err := json.Marshal(selector)
	if err != nil {
		return nil, fmt.Errorf("--element: %w", err)
	}
	quoted := string(js)
	els, err := chromedp.Run(tabCtx, chromedp.Evaluate[[]element](fmt.Sprintf(elementsJS, quoted)))
	if err != nil {
		return nil, fmt.Errorf("--element %s: %w", quoted, err)
	}
	if len(els) == 0 {
		return nil, fmt.Errorf("%w: --element %s: на странице нет таких элементов", errNoFrame, quoted)
	}
	shot := 0
	names := elementNames(els, suffix, taken)
	for i, name := range names {
		if els[i].Width == 0 || els[i].Height == 0 {
			fmt.Fprintf(os.Stderr, "page-shot: %s: элемент нулевого размера, не снят\n", name)
			continue
		}
		buf, err := chromedp.Run(tabCtx, els[i].screenshot())
		if err != nil {
			return nil, fmt.Errorf("снимок %s: %w", name, err)
		}
		if err := save(tabCtx, filepath.Join(dir, name), buf); err != nil {
			return nil, err
		}
		shot++
	}
	if shot == 0 {
		return nil, fmt.Errorf("%w: --element %s: все найденные элементы нулевого размера", errNoFrame, quoted)
	}
	return names, nil
}
