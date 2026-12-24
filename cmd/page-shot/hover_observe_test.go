package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

const themedHoverStyle = `<style>:root{background:#fff;color:#111;font:14px sans-serif}@media(prefers-color-scheme:dark){:root{background:#111;color:#eee}}</style>`

func checkHoverPage(t *testing.T, name, page, theme string) []hoverWarning {
	t.Helper()
	browser := newLayoutTestBrowser(t)
	path := writeLayoutTestPage(t, name, page)
	ctx, cancel := newLayoutTestTab(t, browser, path, 800, 600)
	defer cancel()
	warnings, _, err := checkHoverBubbles(ctx, theme, 600, filepath.Join(t.TempDir(), "frame.png"))
	if err != nil {
		t.Fatal(err)
	}
	return warnings
}

// checkHoverPageUpTo is checkHoverPage that ends with the candidate that matches selector: the hovers after it can only
// add findings, and a page of many cells has up to maxHoverCandidates of them. No such candidate fails the test.
func checkHoverPageUpTo(t *testing.T, name, page, theme, selector string) []hoverWarning {
	t.Helper()
	browser := newLayoutTestBrowser(t)
	path := writeLayoutTestPage(t, name, page)
	ctx, cancel := newLayoutTestTab(t, browser, path, 800, 600)
	defer cancel()
	candidates, err := findHoverCandidates(ctx, theme)
	if err != nil {
		t.Fatal(err)
	}
	last, err := chromedp.Run(ctx, chromedp.Evaluate[int](fmt.Sprintf(`window.__pageShotHover.nodes.findIndex(el=>el.matches(%q))`, selector)))
	if err != nil {
		t.Fatal(err)
	}
	if last < 0 || last >= len(candidates) {
		t.Fatalf("%s is not among the %d hover candidates", selector, len(candidates))
	}
	warnings, _, err := scanHoverCandidates(ctx, theme, 600, filepath.Join(t.TempDir(), "frame.png"), candidates[:last+1])
	if err != nil {
		t.Fatal(err)
	}
	return warnings
}

func TestDelegatingContainerCellWithTooltipIsHovered(t *testing.T) {
	plain, marked := strings.Repeat(`<span class=c>cell</span> `, 300), strings.Repeat(`<span class=c data-row="1">cell</span> `, 300)
	cases := []struct{ name, tipCell, match string }{
		{"distinct class", `<span class=has-tip>needs tip</span>`, `.has-tip`},
		{"aria attribute", `<span class=c aria-label="cell with tip">needs tip</span>`, `[aria-label]`},
		{"data attribute", `<span class=c data-row="7">needs tip</span>`, `[data-row]`},
		{"own pointer cursor", `<span class=c style="cursor:pointer">needs tip</span>`, `[style]`},
		{"every cell has a data attribute", `<span class=has-tip data-row="301">needs tip</span>`, `.has-tip`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cells := plain
			if strings.Contains(tc.name, "every cell") {
				cells = marked
			}
			page := `<!doctype html>` + themedHoverStyle + `<div id=root>` + cells + tc.tipCell + `</div><div id=p style="position:fixed;left:300px;top:20px;opacity:0;background:#fafafa;color:#111;padding:4px"></div><script>root.addEventListener('pointerover',e=>{if(e.target.matches('` + tc.match + `')){p.textContent='delegated light tip';p.style.opacity=1}else p.style.opacity=0})</script>`
			warnings := checkHoverPageUpTo(t, "root-delegate", page, "dark", tc.match)
			if warningWithText(warnings, "delegated light tip") == nil {
				t.Fatalf("the one cell of 300 with a tooltip must be among the hovered candidates: %#v", warnings)
			}
		})
	}
}

func TestDropdownMenuIsNotVolume(t *testing.T) {
	items := strings.Repeat(`<li><a href="#">Menu item</a></li>`, 14)
	cases := []struct{ name, page string }{
		{"list of links", `<style>nav li{list-style:none;position:relative}nav li ul{display:none;position:absolute;left:0;top:20px;background:#fff;border:1px solid #888;margin:0;padding:4px}@media(prefers-color-scheme:dark){nav li ul{background:#111}}nav li:hover>ul{display:block}</style><nav><ul><li><a href="#">Menu</a><ul>` + items + `</ul></li></ul></nav>`},
		{"role menu", `<style>.m{position:relative;display:inline-block}.m [role=menu]{display:none;position:absolute;left:0;top:20px;background:#fff;padding:4px}@media(prefers-color-scheme:dark){.m [role=menu]{background:#111}}.m:hover [role=menu]{display:block}</style><div class=m><button>Actions</button><div role=menu>` + strings.Repeat(`<div role=menuitem>Action</div>`, 14) + `</div></div>`},
	}
	for _, tc := range cases {
		for _, theme := range []string{"light", "dark"} {
			t.Run(tc.name+" "+theme, func(t *testing.T) {
				warnings := checkHoverPage(t, "menu", `<!doctype html>`+themedHoverStyle+tc.page, theme)
				if w := warningOfKind(warnings, "объём"); w != nil {
					t.Fatalf("a dropdown menu is not a tooltip to keep short: %#v", warnings)
				}
			})
		}
	}
}

// When every cell has its own class, the handler picks the cell with the
// tooltip by its class, and that cell must be hovered.
func TestCellPickedByItsOwnClassIsHovered(t *testing.T) {
	t.Parallel()
	// Forty cells are twice the candidates a page gets, enough to leave the last cell out of an even sample.
	for name, marked := range map[string]bool{"own class": false, "own class and a data attribute": true} {
		var cells strings.Builder
		for i := 1; i <= 41; i++ {
			attr, text := "", "cell"
			if marked {
				attr = fmt.Sprintf(` data-row="%d"`, i)
			}
			if i == 41 {
				text = "needs tip"
			}
			fmt.Fprintf(&cells, `<span class=c-%d%s>%s</span> `, i, attr, text)
		}
		t.Run(name, func(t *testing.T) {
			page := `<!doctype html>` + themedHoverStyle + `<div id=root>` + cells.String() + `</div><div id=p style="position:fixed;left:300px;top:20px;opacity:0;background:#fafafa;color:#111;padding:4px"></div><script>root.addEventListener('pointerover',e=>{if(e.target.matches('.c-41')){p.textContent='delegated light tip';p.style.opacity=1}else p.style.opacity=0})</script>`
			warnings := checkHoverPageUpTo(t, "own-class", page, "dark", ".c-41")
			if warningWithText(warnings, "delegated light tip") == nil {
				t.Fatalf("the cell the handler picks by its own class must be among the hovered candidates: %#v", warnings)
			}
		})
	}
}

func TestRoleMenuBubbleWithLongTextIsVolume(t *testing.T) {
	t.Parallel()
	text := strings.Repeat(`Line of explanation text that keeps going on. `, 40)
	page := `<!doctype html>` + themedHoverStyle + `<style>.m{position:relative;display:inline-block}.m [role=menu]{display:none;position:absolute;left:0;top:20px;width:220px;background:#fff;padding:4px}@media(prefers-color-scheme:dark){.m [role=menu]{background:#111}}.m:hover [role=menu]{display:block}</style><div class=m><button>Actions</button><div role=menu><p>` + text + `</p><div role=menuitem>Edit</div><div role=menuitem>Share</div><div role=menuitem>Delete</div></div></div>`
	for _, theme := range []string{"light", "dark"} {
		t.Run(theme, func(t *testing.T) {
			warnings := checkHoverPage(t, "rolemenu-long", page, theme)
			if warningOfKind(warnings, "объём") == nil {
				t.Fatalf("a role=menu bubble that is mostly a long text keeps the volume finding: %#v", warnings)
			}
		})
	}
}

func TestMenuItemsWithVisibleDescriptionsAreNotVolume(t *testing.T) {
	t.Parallel()
	var items strings.Builder
	for i := 1; i <= 14; i++ {
		fmt.Fprintf(&items, `<li><a href="#">Item %d</a> <small>visible description of item %d</small></li>`, i, i)
	}
	page := `<!doctype html>` + themedHoverStyle + `<style>nav li{list-style:none;position:relative}nav li ul{display:none;position:absolute;left:0;top:20px;background:#fff;border:1px solid #888;margin:0;padding:4px;width:360px}@media(prefers-color-scheme:dark){nav li ul{background:#111}}nav li:hover>ul{display:block}</style><nav><ul><li><a href="#">Menu</a><ul>` + items.String() + `</ul></li></ul></nav>`
	for _, theme := range []string{"light", "dark"} {
		t.Run(theme, func(t *testing.T) {
			warnings := checkHoverPage(t, "menu-desc", page, theme)
			if w := warningOfKind(warnings, "объём"); w != nil {
				t.Fatalf("a menu whose items carry a short visible description is not a tooltip: %#v", warnings)
			}
		})
	}
}

func TestDelayedBubblesAreAwaitedByObservation(t *testing.T) {
	cases := []struct{ name, page string }{
		{"css transition delay", `<style>.zone{position:relative;width:120px;height:60px;background:#ccc}.zone .tipx{position:absolute;left:130px;top:0;opacity:0;background:#fafafa;color:#111;padding:4px;white-space:nowrap;transition:opacity .1s 0s}.zone:hover .tipx{opacity:1;transition-delay:.2s}</style><div class="zone">zone<span class="tipx">delayed light tip</span></div>`},
		{"timer in a helper", `<button id=b>helper delay</button><div id=p style="position:fixed;left:300px;top:20px;opacity:0;background:#fafafa;color:#111;padding:4px"></div><script>function showLater(){setTimeout(()=>{p.textContent='delayed light tip';p.style.opacity=1},150)}function hideNow(){p.style.opacity=0}b.addEventListener('mouseenter',()=>showLater());b.addEventListener('mouseleave',()=>hideNow())</script>`},
		{"timer, then frames", `<button id=b>frames</button><div id=p style="position:fixed;left:300px;top:20px;opacity:0;background:#fafafa;color:#111;padding:4px"></div><script>function showLater(){setTimeout(()=>requestAnimationFrame(()=>requestAnimationFrame(()=>{p.textContent='delayed light tip';p.style.opacity=1})),40)}b.addEventListener('mouseenter',()=>showLater())</script>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			warnings := checkHoverPage(t, "delay", `<!doctype html>`+themedHoverStyle+tc.page, "dark")
			if warningWithText(warnings, "delayed light tip") == nil {
				t.Fatalf("a bubble shown after a delay the hover started must be awaited: %#v", warnings)
			}
		})
	}
}

func TestDelayedScrollRevealIsNotHoverBubble(t *testing.T) {
	page := `<!doctype html>` + themedHoverStyle + `<style>.rv{opacity:0;height:500px;padding:10px;background:inherit}.rv.in{opacity:1}</style><div style="height:1000px">top</div><section class=rv>Lazy section shown after it intersects, ordinary article content.</section><button id=b>below trigger</button><div id=p style="position:fixed;left:300px;top:20px;opacity:0;background:#fafafa;color:#111;padding:4px"></div><script>const io=new IntersectionObserver(es=>es.forEach(e=>{if(e.isIntersecting)setTimeout(()=>e.target.classList.add('in'),60)}));document.querySelectorAll('.rv').forEach(s=>io.observe(s));b.onmouseenter=()=>{p.textContent='tip';p.style.opacity=1};b.onmouseleave=()=>p.style.opacity=0</script>`
	for _, theme := range []string{"light", "dark"} {
		t.Run(theme, func(t *testing.T) {
			warnings := checkHoverPage(t, "reveal-delay", page, theme)
			if warningWithText(warnings, "Lazy section") != nil {
				t.Fatalf("a reveal the scroll started is not a hover bubble: %#v", warnings)
			}
		})
	}
}

func TestBubbleRecreatedOnEveryHoverIsOneWarning(t *testing.T) {
	var buttons strings.Builder
	for i := 1; i <= 8; i++ {
		buttons.WriteString(`<button class=b>item ` + string(rune('0'+i)) + `</button>`)
	}
	page := `<!doctype html>` + themedHoverStyle + `<style>.tip{position:fixed;left:300px;top:20px;background:#fafafa;color:#111;padding:4px}</style>` + buttons.String() + `<script>let cur;document.querySelectorAll(".b").forEach(b=>{b.addEventListener("mouseenter",()=>{cur=document.createElement("div");cur.className="tip";cur.textContent="light tip for "+b.textContent;document.body.append(cur)});b.addEventListener("mouseleave",()=>{cur&&cur.remove();cur=null})})</script>`
	warnings := checkHoverPage(t, "recreate", page, "dark")
	if len(warnings) != 1 {
		t.Fatalf("one finding per selector and kind is expected, got %d: %#v", len(warnings), warnings)
	}
	report := warnings[0].report()
	if !strings.Contains(report, "«light tip for item 1»") || !strings.Contains(report, "ещё 7 с тем же селектором, кадры 02, 03, 04, 05, 06, 07, 08") {
		t.Fatalf("the first bubble is reported with the frame numbers of the other seven: %s", report)
	}
}

func TestWrappedInlineCandidateIsHoveredOnItsText(t *testing.T) {
	page := `<!doctype html>` + themedHoverStyle + `<div id=root style="width:150px;font:16px/3 monospace"><span class=c>aaaaaaaaa</span> <span class=has-tip>bb cccccccccc</span></div><div id=p style="position:fixed;left:300px;top:20px;opacity:0;background:#fafafa;color:#111;padding:4px"></div><script>root.addEventListener('pointerover',e=>{if(e.target.matches('.has-tip')){p.textContent='wrapped light tip';p.style.opacity=1}else p.style.opacity=0})</script>`
	warnings := checkHoverPage(t, "wrapped-inline", page, "dark")
	if warningWithText(warnings, "wrapped light tip") == nil {
		t.Fatalf("an inline candidate wrapped over two lines must be hovered on its text, not between the lines: %#v", warnings)
	}
}

func TestBubbleSelectorAndTextSplitOnWhitespace(t *testing.T) {
	page := `<!doctype html>` + themedHoverStyle + `<button id=b>show</button><div class="tip  wide extra" style="position:fixed;left:300px;top:20px;opacity:0;background:#fafafa;color:#111;padding:4px;white-space:pre">light    tip	text</div><script>b.onmouseenter=()=>document.querySelector('.tip').style.opacity=1</script>`
	warnings := checkHoverPage(t, "selector-classes", page, "dark")
	if len(warnings) != 1 || warnings[0].Bubble.Selector != "div.tip.wide" || warnings[0].Bubble.Text != "light tip text" {
		t.Fatalf("classes join with dots and runs of whitespace in the text become one space: %#v", warnings)
	}
}

func TestMenuRuleKeepsVolumeOfLongTooltip(t *testing.T) {
	text := strings.Repeat(`Line of explanation text that keeps going. `, 30)
	page := `<!doctype html>` + themedHoverStyle + `<style>.tt{display:none;position:absolute;left:120px;top:0;background:#fafafa;color:#111;padding:4px;width:200px}.has:hover .tt{display:block}</style><span class=has style="position:relative">hover me<span class=tt>` + text + `<span role=menu><a href="#">one</a> <a href="#">two</a> <a href="#">three</a></span></span></span>`
	warnings := checkHoverPage(t, "menu-in-tip", page, "light")
	if warningOfKind(warnings, "объём") == nil {
		t.Fatalf("a long tooltip that ends with a small menu still has the volume finding: %#v", warnings)
	}
}

func TestMenuItemsWithHiddenTipsAreNotVolume(t *testing.T) {
	var items strings.Builder
	for i := 1; i <= 14; i++ {
		items.WriteString(`<li><a href="#">Item</a><span class=tip>Hidden explanation of a menu item shown on its own hover</span></li>`)
	}
	page := `<!doctype html>` + themedHoverStyle + `<style>nav li{list-style:none;position:relative}nav li ul{display:none;position:absolute;left:0;top:20px;background:#fff;border:1px solid #888;margin:0;padding:4px}nav li ul .tip{display:none}nav li:hover>ul{display:block}</style><nav><ul><li><a href="#">Menu</a><ul>` + items.String() + `</ul></li></ul></nav>`
	for _, theme := range []string{"light", "dark"} {
		t.Run(theme, func(t *testing.T) {
			warnings := checkHoverPage(t, "menu-hidden-tips", page, theme)
			if w := warningOfKind(warnings, "объём"); w != nil {
				t.Fatalf("hidden text of menu items does not make a menu a tooltip: %#v", warnings)
			}
		})
	}
}
