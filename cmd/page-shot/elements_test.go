package main

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

func TestShootElementsInBothThemes(t *testing.T) {
	if testing.Short() {
		t.Skip("browser checks run in graft test-heavy")
	}
	allocCtx := newTestAllocator(t)
	path := writeLayoutTestPage(t, "themed-cards", `<!doctype html><style>
body{margin:0}.c{width:40px;height:20px;background:#fff}
#moon{display:none}
@media(prefers-color-scheme:dark){.c{background:#111}#sun{display:none}#moon{display:block}}
</style><div class="c" id="card"></div><div class="c" id="sun"></div><div class="c" id="moon"></div>
<script>if(!matchMedia("(prefers-color-scheme:dark)").matches){const d=document.createElement("div");d.className="c";d.id="made";document.body.append(d)}</script>`)
	out := t.TempDir()
	if err := shootElements(allocCtx, "file://"+path, out, ".c", 0); err != nil {
		t.Fatal(err)
	}
	for name, white := range map[string]bool{"card.png": true, "sun.png": true, "card-dark.png": false, "moon-dark.png": false} {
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
		if err := shootElements(allocCtx, "file://"+path, out, selector, 0); err != nil {
			t.Errorf("%s, элемент одной темы: %v", selector, err)
		}
		if got, err := filepath.Glob(filepath.Join(out, "*")); err != nil || len(got) != 1 || filepath.Base(got[0]) != file {
			t.Errorf("%s: кадры %q, %v, ждали %s", selector, got, err, file)
		}
	}
	if err := shootElements(allocCtx, "file://"+path, t.TempDir(), ".missing", 0); err == nil {
		t.Error("нет ни в одной теме: ошибки нет")
	}
}

// Карточки: вторая выше окна 860 и ниже первого экрана, у третьей нет id, скрытая не снимается.
const cards = `<!doctype html><body style="margin:0;font:16px sans-serif">
<div style="height:1200px">шапка</div>
<div id="list">
<article class="note" id="first" style="width:300px;height:100px">первая</article>
<article class="note" id="tall" style="width:300.4px;height:1500px">высокая</article>
<article class="note" style="width:200px;height:50px">без id</article>
<article class="note" id="hidden" style="display:none">скрытая</article>
<article class="item" id="other" style="height:40px">не та</article>
</div></body>`

func TestShootElements(t *testing.T) {
	allocCtx := newTestAllocator(t)
	dir := t.TempDir()
	page := filepath.Join(dir, "cards.html")
	if err := os.WriteFile(page, []byte(cards), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := shootElements(allocCtx, "file://"+page, out, "#list article.note", 0); err != nil {
		t.Fatal(err)
	}
	// Размер png - бокс в CSS px, округлённый наружу, на масштаб 1.25.
	for name, size := range map[string][2]int{"first.png": {375, 125}, "tall.png": {376, 1875}, "el-3.png": {250, 63}} {
		f, err := os.Open(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := png.DecodeConfig(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := [2]int{cfg.Width, cfg.Height}; got != size {
			t.Errorf("%s: %v, ждали %v", name, got, size)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "hidden.png")); err == nil {
		t.Error("скрытый элемент снят")
	}
	if dark, err := filepath.Glob(filepath.Join(out, "*-dark.png")); err != nil || len(dark) > 0 {
		t.Errorf("страница без тёмной темы дала тёмные кадры: %q, %v", dark, err)
	}
	err := shootElements(allocCtx, "file://"+page, out, "article.missing", 0)
	if err == nil || !strings.Contains(err.Error(), "нет таких элементов") {
		t.Errorf("пустой селектор: %v", err)
	}
}
