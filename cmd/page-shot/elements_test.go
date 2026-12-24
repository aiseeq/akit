package main

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestElementNames(t *testing.T) {
	got := elementNames([]element{{ID: "n-swap"}, {}, {ID: "n-swap"}, {ID: "../x"}, {ID: "kira.idea_2"}}, "", nil)
	want := []string{"n-swap.png", "el-2.png", "el-3.png", "el-4.png", "kira.idea_2.png"}
	if !slices.Equal(got, want) {
		t.Errorf("имена: %q, ждали %q", got, want)
	}
	got = elementNames([]element{{ID: "a"}, {ID: "a-dark"}, {}}, "-dark", []string{"a.png", "a-dark.png", "el-3.png"})
	want = []string{"el-1-dark.png", "a-dark-dark.png", "el-3-dark.png"}
	if !slices.Equal(got, want) {
		t.Errorf("имена тёмной темы: %q, ждали %q", got, want)
	}
	got = elementNames([]element{{ID: "a"}}, "-dark", []string{"a-dark.png", "el-1-dark.png"})
	if want := []string{"_el-1-dark.png"}; !slices.Equal(got, want) {
		t.Errorf("занято и запасное имя: %q, ждали %q", got, want)
	}
	got = elementNames([]element{{ID: "el-2"}, {}}, "", nil)
	if want := []string{"el-2.png", "_el-2.png"}; !slices.Equal(got, want) {
		t.Errorf("id вида запасного имени: %q, ждали %q", got, want)
	}
}

func TestElementClipCoversAFractionalBox(t *testing.T) {
	got := element{X: 0.6, Y: 1.5, Width: 1, Height: 2.25}.clip()
	if got.X != 0 || got.Y != 1 || got.Width != 2 || got.Height != 3 {
		t.Errorf("clip of 0.6,1.5 1x2.25: %+v, want 0,1 2x3", *got)
	}
}

// stderrOf returns what run writes to stderr.
func stderrOf(t *testing.T, run func()) string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = old }()
	run()
	text, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestShootElementsInBothThemes(t *testing.T) {
	if testing.Short() {
		t.Skip("browser checks run in graft test-heavy")
	}
	browser := newTestBrowser(t)
	path := writeLayoutTestPage(t, "themed-cards", `<!doctype html><style>
body{margin:0}.c{width:40px;height:20px;background:#fff}
#moon{display:none}
@media(prefers-color-scheme:dark){.c{background:#111}#sun{display:none}#moon{display:block}}
</style><div class="c" id="card"></div><div class="c" id="sun"></div><div class="c" id="moon"></div><div class="c" id="a"></div><div class="c" id="a-dark"></div>
<script>if(!matchMedia("(prefers-color-scheme:dark)").matches){const d=document.createElement("div");d.className="c";d.id="made";document.body.append(d)}
setTimeout(()=>{const d=document.createElement("div");d.className="late";d.id="late";d.textContent="late";document.body.append(d)},100)</script>`)
	out := t.TempDir()
	if err := shootElements(browser, "file://"+path, out, ".c", 0); err != nil {
		t.Fatal(err)
	}
	for name, white := range map[string]bool{"card.png": true, "sun.png": true, "card-dark.png": false, "moon-dark.png": false, "a-dark.png": true} {
		data, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if r, _, _, _ := img.At(5, 5).RGBA(); (r>>8 > 200) != white {
			t.Errorf("%s: яркость %d, светлый кадр: %v", name, r>>8, white)
		}
	}
	for selector, file := range map[string]string{"#sun": "sun.png", "#made": "made.png", "#moon": "moon-dark.png"} {
		out := t.TempDir()
		notes := stderrOf(t, func() {
			if err := shootElements(browser, "file://"+path, out, selector, 0); err != nil {
				t.Errorf("%s, элемент одной темы: %v", selector, err)
			}
		})
		if missing := map[bool]string{true: "тёмная тема: ", false: "светлая тема: "}[file != "moon-dark.png"]; !strings.Contains(notes, missing) {
			t.Errorf("%s: в stderr нет %q: %q", selector, missing, notes)
		}
		if got, err := filepath.Glob(filepath.Join(out, "*")); err != nil || len(got) != 1 || filepath.Base(got[0]) != file {
			t.Errorf("%s: кадры %q, %v, ждали %s", selector, got, err, file)
		}
	}
	if err := shootElements(browser, "file://"+path, t.TempDir(), ".missing", 0); err == nil || strings.Count(err.Error(), "нет таких элементов") != 2 {
		t.Errorf("нет ни в одной теме: %v, ждали ошибки обеих", err)
	}
	late := t.TempDir()
	if err := shootElements(browser, "file://"+path, late, "#late", 300*time.Millisecond); err != nil {
		t.Errorf("элемент появляется до момента съёмки: %v", err)
	}
	if got, err := filepath.Glob(filepath.Join(late, "*")); err != nil || len(got) != 2 {
		t.Errorf("элемент появляется до момента съёмки: кадры %q, %v, ждали обе темы", got, err)
	}
	for _, taken := range []string{"card.png", "card-dark.png"} { // a folder in place of the frame: it cannot be written
		out := t.TempDir()
		if err := os.Mkdir(filepath.Join(out, taken), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := shootElements(browser, "file://"+path, out, "#card", 0); err == nil {
			t.Errorf("%s не записан: ошибки нет", taken)
		}
	}
}

// Карточки: вторая выше окна 860 и ниже первого экрана, у третьей нет id, скрытая не снимается.
const cards = `<!doctype html><body style="margin:0;font:16px sans-serif">
<div style="height:1200px">шапка</div>
<div id="list">
<article class="note" id="first" style="width:300px;height:100px">первая</article>
<article class="note" id="tall" title="высокая карточка" style="width:300.4px;height:1500px;background:#000">высокая</article>
<article class="note" style="width:200px;height:50px">без id</article>
<article class="note" id="hidden" style="display:none">скрытая</article>
<article class="item" id="other" style="height:40px">не та</article>
</div></body>`

func TestShootElements(t *testing.T) {
	browser := newTestBrowser(t)
	dir := t.TempDir()
	page := filepath.Join(dir, "cards.html")
	if err := os.WriteFile(page, []byte(cards), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	notes := stderrOf(t, func() {
		if err := shootElements(browser, "file://"+page, out, "#list article.note", 0); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"hidden.png: элемент нулевого размера", "article#tall"} {
		if !strings.Contains(notes, want) {
			t.Errorf("в stderr нет %q: %q", want, notes)
		}
	}
	// Размер png - бокс в CSS px, округлённый наружу, на масштаб 1.25.
	for name, size := range map[string][2]int{"first.png": {375, 125}, "tall.png": {376, 1875}, "el-3.png": {250, 63}} {
		f, err := os.Open(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := [2]int{img.Bounds().Dx(), img.Bounds().Dy()}; got != size {
			t.Errorf("%s: %v, ждали %v", name, got, size)
		}
		if r, _, _, _ := img.At(5, size[1]-5).RGBA(); (r == 0) != (name == "tall.png") {
			t.Errorf("%s: яркость %d у нижнего края", name, r)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "hidden.png")); err == nil {
		t.Error("скрытый элемент снят")
	}
	if dark, err := filepath.Glob(filepath.Join(out, "*-dark.png")); err != nil || len(dark) > 0 {
		t.Errorf("страница без тёмной темы дала тёмные кадры: %q, %v", dark, err)
	}
	for selector, want := range map[string]string{"article.missing": "нет таких элементов", "#hidden": "нулевого размера"} {
		if err := shootElements(browser, "file://"+page, out, selector, 0); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, ждали %q", selector, err, want)
		}
	}
}
