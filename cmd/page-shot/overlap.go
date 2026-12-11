package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/chromedp/chromedp"
)

// overlapPair - две подписи, чьи рамки текста пересеклись: одна закрывает другую.
type overlapPair struct {
	A     overlapText `json:"a"`
	B     overlapText `json:"b"`
	Width float64     `json:"w"`
	High  float64     `json:"h"`
	// Y - верх пересечения от начала документа, CSS px: где искать на кадре полной высоты.
	Y float64 `json:"y"`
}

// overlapText - текст подписи и элемент, в котором он стоит.
type overlapText struct {
	Text     string `json:"text"`
	Selector string `json:"selector"`
}

// overlapResult - все найденные пересечения на окне.
type overlapResult struct {
	Pairs    []overlapPair    `json:"pairs"`
	Findings []overlapFinding `json:"findings"`
}

type overlapFinding struct {
	Kind     string `json:"kind"`
	Selector string `json:"selector"`
	Text     string `json:"text"`
}

// overlapMinPx - пересечение меньше этого по ширине или высоте не считается:
// соседние строки и подписи касаются краями на субпиксельном округлении.
const (
	overlapMinPx   = 2
	overlapMinPxJS = "2"
)

// overlapJS собирает рамки видимого текста и ищет пересечения и обрезку SVG.
// HTML: каждый текстовый узел, по рамке строки (Range.getClientRects), рамка
// обрезана предками с overflow не visible. SVG: элемент text целиком (tspan
// внутри - его часть). Рамка строки выше кегля (ascent+descent): по вертикали
// она сжимается до кегля, иначе соседние строки с плотным line-height давали бы
// ложное пересечение. Пары внутри одного текстового узла или одного SVG text не
// сравниваются. Невидимое (visibility, opacity 0 у предка, нулевая рамка) - мимо.
const overlapJS = `(() => {
  const min = ` + overlapMinPxJS + `;
  ` + layoutCommonJS + `
  const short = s => s.length > 40 ? s.slice(0, 40) + '…' : s;
  const items = [];
  const findings = [];
  const add = (owner, el, text, r, em, node = null) => {
    const box = textBox(el, r, em);
    if (!box) return;
    items.push({owner, el, text, node, em, ...box});
  };
  // checkVisibility: закрытый details (content-visibility: hidden), display none,
  // visibility и opacity 0; без него - свой обход предков.
  const walker = document.createTreeWalker(document.body || document.documentElement, NodeFilter.SHOW_TEXT);
  let owner = 0;
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const text = n.nodeValue.trim();
    const el = n.parentElement;
    if (!text || !el || (el.closest('svg') && !el.closest('foreignObject'))) continue;
    if (!visible(el)) continue;
    const em = parseFloat(getComputedStyle(el).fontSize) || 0;
    const range = document.createRange();
    range.selectNodeContents(n);
    owner++;
    for (const r of range.getClientRects()) add(owner, el, text, r, em, n);
  }
  for (const el of document.querySelectorAll('svg text')) {
    if (el.parentElement && el.parentElement.closest('text')) continue;
    const text = el.textContent.trim();
    if (!text || !visible(el)) continue;
    const m = el.getScreenCTM();
    const scale = m ? Math.hypot(m.a, m.b) : 1;
    const em = (parseFloat(getComputedStyle(el).fontSize) || 0) * scale;
    const r = el.getBoundingClientRect();
    const svg = el.closest('svg');
    const sr = svg.getBoundingClientRect();
    // рамка svg text больше букв на запас шрифта: сверху и снизу до пятой части кегля, с боков до десятой
    const spare = em / 5, side = em / 10;
    const clippedBySVG = getComputedStyle(svg).overflow !== 'visible' &&
      (r.left < sr.left - side || r.right > sr.right + side || r.top < sr.top - spare || r.bottom > sr.bottom + spare);
    const scrolled = (() => {
      for (let p = svg.parentElement; p && p !== document.body; p = p.parentElement) {
        const cs = getComputedStyle(p);
        if ((cs.overflowX === 'auto' || cs.overflowX === 'scroll') && p.scrollWidth > p.clientWidth) return true;
      }
      return false;
    })();
    const clippedByWindow = !scrolled && (r.left < -side || r.right > window.innerWidth + side);
    if (clippedBySVG || clippedByWindow) {
      findings.push({kind: 'обрезанный svg text', selector: short(describe(el)), text: short(text)});
    }
    owner++;
    add(owner, el, text, r, em);
  }
  items.sort((a, b) => a.t - b.t);
  const pairs = [];
  const seen = new Set();
  for (let i = 0; i < items.length; i++) {
    const a = items[i];
    for (let j = i + 1; j < items.length && items[j].t < a.b; j++) {
      const b = items[j];
      if (a.owner === b.owner) continue;
      const w = Math.min(a.r, b.r) - Math.max(a.l, b.l);
      const h = Math.min(a.b, b.b) - Math.max(a.t, b.t);
      if (w <= min || h <= min) continue;
      const key = Math.min(a.owner, b.owner) + ':' + Math.max(a.owner, b.owner);
      if (seen.has(key)) continue;
      seen.add(key);
      pairs.push({a: {text: short(a.text), selector: short(describe(a.el))}, b: {text: short(b.text), selector: short(describe(b.el))},
                  w: Math.round(w * 10) / 10, h: Math.round(h * 10) / 10, y: Math.round(Math.max(a.t, b.t) + window.scrollY)});
    }
  }
  const lineHits = [];
  const lineHitKeys = new Set();
  const rgba = value => {
    const m = value.match(/rgba?\(([^)]+)\)/);
    if (!m) return null;
    const v = m[1].split(',').map(Number);
    return {r:v[0], g:v[1], b:v[2], a:v.length > 3 ? v[3] : 1};
  };
  const luminance = c => {
    const channel = v => { v /= 255; return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; };
    return 0.2126 * channel(c.r) + 0.7152 * channel(c.g) + 0.0722 * channel(c.b);
  };
  const background = el => {
    for (let p = el; p && p !== document.documentElement; p = p.parentElement) {
      const c = rgba(getComputedStyle(p).backgroundColor);
      if (c && c.a > 0.95) return c;
    }
    const canvas = rgba(getComputedStyle(document.documentElement).backgroundColor);
    return canvas && canvas.a > 0.95 ? canvas : {r:255,g:255,b:255,a:1};
  };
  const intersects = (a, b) => Math.min(a.r,b.r) > Math.max(a.l,b.l) && Math.min(a.b,b.b) > Math.max(a.t,b.t);
  const descenderHit = (box, item) => {
    if (!item.node) return false;
    const range = document.createRange();
    for (let i = 0; i < item.node.length; i++) {
      if (!/[gjpqyрдуфцщо]/.test(item.node.nodeValue[i])) continue;
      range.setStart(item.node, i); range.setEnd(item.node, i + 1);
      for (const r of range.getClientRects()) {
        if (Math.min(box.r,r.right) <= Math.max(box.l,r.left)) continue;
        if (Math.min(box.b,r.bottom) > Math.max(box.t,r.bottom-1.5)) return true;
      }
    }
    return false;
  };
  const textBacked = item => {
    for (let p = item.el; p && p !== document.body && p !== document.documentElement; p = p.parentElement) {
      const c = rgba(getComputedStyle(p).backgroundColor);
      if (c && c.a > 0.95) {
        const r = p.getBoundingClientRect();
        if (r.width <= item.r-item.l+4 && r.height <= item.b-item.t+4 && intersects(item, {l:r.left,t:r.top,r:r.right,b:r.bottom})) return true;
      }
    }
    return false;
  };
  // addLine: boxes - куски одной линии; сначала отсев по охватывающей рамке, у графика кусков тысячи.
  const opaque = [...document.querySelectorAll('body *')].filter(e => {
    const c = rgba(getComputedStyle(e).backgroundColor);
    return c && c.a > 0.95 && visible(e);
  });
  // covered: между линией и глазом стоит непрозрачный элемент, нарисованный после неё
  const covered = (el, box) => opaque.some(e => {
    if (e === el || !(el.compareDocumentPosition(e) & Node.DOCUMENT_POSITION_FOLLOWING)) return false;
    const r = e.getBoundingClientRect();
    return r.left <= box.l && r.top <= box.t && r.right >= box.r && r.bottom >= box.b;
  });
  const addLine = (el, parts, color) => {
    const clip = clipOf(el);
    const boxes = !clip ? parts : parts.map(b => ({l:Math.max(b.l,clip.l), t:Math.max(b.t,clip.t), r:Math.min(b.r,clip.r), b:Math.min(b.b,clip.b)}))
      .filter(b => b.r > b.l && b.b > b.t);
    if (!boxes.length || !color || color.a < 0.95) return;
    const bg = background(el);
    if ((Math.max(luminance(color), luminance(bg)) + 0.05) / (Math.min(luminance(color), luminance(bg)) + 0.05) < 2) return;
    const all = {l:Infinity, t:Infinity, r:-Infinity, b:-Infinity};
    for (const b of boxes) {
      all.l = Math.min(all.l, b.l); all.t = Math.min(all.t, b.t); all.r = Math.max(all.r, b.r); all.b = Math.max(all.b, b.b);
    }
    for (const item of items) {
      const near = {l:item.l, r:item.r, t:item.t - 1, b:item.b + item.em};
      if (!intersects(all, near)) continue;
      if (!boxes.some(b => intersects(b, near) && (intersects(b, item) || descenderHit(b, item)) &&
          !covered(el, {l:Math.max(b.l,item.l), t:b.t, r:Math.min(b.r,item.r), b:b.b}))) continue;
      const textStyle = getComputedStyle(item.el);
      if (item.el === el || el.contains(item.el) || item.el.contains(el) || textBacked(item)) continue;
      const transform = textStyle.transform;
      if (transform !== 'none') {
        const m = transform.match(/^matrix\(([^)]+)\)$/);
        if (!m) continue;
        const v = m[1].split(',').map(Number);
        if (v.length !== 6 || Math.abs(v[0]-1)>=0.001 || Math.abs(v[1])>=0.001 || Math.abs(v[2])>=0.001 || Math.abs(v[3]-1)>=0.001) continue;
      }
      const svgTransform = item.el.getAttribute('transform');
      if (svgTransform && !/^translate\(/.test(svgTransform.trim())) continue;
      const stroke = rgba(textStyle.stroke);
      const outlined = textStyle.paintOrder.split(/\s+/)[0] === 'stroke' && stroke && stroke.a > 0;
      const paintedAfter = !!(item.el.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING);
      if (!paintedAfter && outlined) continue;
      const key = describe(el) + ':' + item.owner;
      if (!lineHitKeys.has(key)) {
        lineHitKeys.add(key);
        lineHits.push({kind:'линия через текст', selector:short(describe(el)), text:short(item.text)});
      }
    }
  };
  const elements = [...document.querySelectorAll('body *')];
  for (const el of elements) {
    if (!visible(el)) continue;
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    for (const side of ['Top','Right','Bottom','Left']) {
      const width = parseFloat(cs['border'+side+'Width']) || 0;
      if (width < 1 || cs['border'+side+'Style'] === 'none') continue;
      const c = rgba(cs['border'+side+'Color']);
      const b = side === 'Top' ? {l:r.left,t:r.top,r:r.right,b:r.top+width} :
        side === 'Bottom' ? {l:r.left,t:r.bottom-width,r:r.right,b:r.bottom} :
        side === 'Left' ? {l:r.left,t:r.top,r:r.left+width,b:r.bottom} :
        {l:r.right-width,t:r.top,r:r.right,b:r.bottom};
      addLine(el,[b],c);
    }
  }
  for (const el of document.querySelectorAll('svg line, svg path, svg rect')) {
    if (!visible(el) || el.closest('defs, marker, clipPath, mask, pattern')) continue;
    const r = el.getBoundingClientRect(), cs = getComputedStyle(el);
    const fill = rgba(cs.fill), stroke = rgba(cs.stroke);
    if (el.tagName.toLowerCase() === 'rect' && (r.width <= 4 || r.height <= 4)) addLine(el,[{l:r.left,t:r.top,r:r.right,b:r.bottom}],fill || stroke);
    if (typeof el.getTotalLength === 'function' && stroke && stroke.a > 0.95) {
      const len = el.getTotalLength(), m = el.getScreenCTM();
      if (!m) continue;
      const scale = Math.max(Math.hypot(m.a,m.b), Math.hypot(m.c,m.d));
      const step = 1 / Math.max(scale,0.01), half = (parseFloat(cs.strokeWidth)||1)*scale/2;
      const boxes = [];
      // штрихи и промежутки по очереди; нечётный список повторяется дважды
      let dash = cs.strokeDasharray === 'none' ? [] : cs.strokeDasharray.split(/[\s,]+/).map(parseFloat);
      if (dash.length % 2) dash = dash.concat(dash);
      const period = dash.reduce((sum, v) => sum + v, 0), shift = parseFloat(cs.strokeDashoffset) || 0;
      const drawn = d => {
        if (!(period > 0)) return true;
        let at = (((d + shift) % period) + period) % period;
        const i = dash.findIndex(v => (at -= v) < 0);
        return i % 2 === 0;
      };
      for (let d=0; d<=len; d+=step) {
        if (!drawn(d)) continue;
        const p=el.getPointAtLength(d);
        const x=m.a*p.x+m.c*p.y+m.e, y=m.b*p.x+m.d*p.y+m.f;
        boxes.push({l:x-half,t:y-half,r:x+half,b:y+half});
      }
      addLine(el,boxes,stroke);
    }
  }
  findings.push(...lineHits);
  return {pairs, findings};
})()`

// checkOverlap возвращает пересечения подписей или nil, если их нет.
func checkOverlap(ctx context.Context) (*overlapResult, error) {
	res, err := chromedp.Run(ctx, chromedp.Evaluate[overlapResult](overlapJS))
	if err != nil {
		return nil, fmt.Errorf("проверка наложения подписей: %w", err)
	}
	if len(res.Pairs) == 0 && len(res.Findings) == 0 {
		return nil, nil
	}
	return &res, nil
}

// report - текст для stderr: окно, число пар, до maxCulprits пар с текстом.
func (o *overlapResult) report(name string) string {
	var b strings.Builder
	if len(o.Pairs) > 0 {
		fmt.Fprintf(&b, "page-shot: %s: наложение подписей, пар: %d (пересечение больше %d px)\n", name, len(o.Pairs), overlapMinPx)
	}
	for i, p := range o.Pairs {
		if i == maxCulprits {
			fmt.Fprintf(&b, "  ...и ещё %d\n", len(o.Pairs)-maxCulprits)
			break
		}
		fmt.Fprintf(&b, "  %q (%s) и %q (%s): %gx%g px, y=%g\n", p.A.Text, p.A.Selector, p.B.Text, p.B.Selector, p.Width, p.High, p.Y)
	}
	if len(o.Findings) > 0 {
		fmt.Fprintf(&b, "page-shot: %s: подписи обрезаны или перечёркнуты линией: %d\n", name, len(o.Findings))
	}
	for i, f := range o.Findings {
		if i == maxCulprits {
			fmt.Fprintf(&b, "  ...и ещё %d\n", len(o.Findings)-maxCulprits)
			break
		}
		fmt.Fprintf(&b, "  %s: %q (%s)\n", f.Kind, f.Text, f.Selector)
	}
	return b.String()
}
