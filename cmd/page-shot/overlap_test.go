package main

import (
	"context"
	"testing"
)

// Страницы-примеры: в первых двух подпись закрыта другой, в третьей тексты
// стоят плотно, но не налезают (плотный line-height, скрытый текст, обрезка).
const (
	svgOverlap = `<!doctype html><body><svg width="400" height="200" viewBox="0 0 200 100">
<text x="10" y="50" font-size="10">Резерв 6</text>
<text x="20" y="52" font-size="10">$328 выводы</text>
<text x="10" y="90" font-size="10">отдельно</text>
</svg></body>`
	htmlOverlap = `<!doctype html><body style="font:16px sans-serif">
<div style="position:relative;height:60px">
<span style="position:absolute;left:0;top:10px">Подпись события один</span>
<span style="position:absolute;left:40px;top:14px">Подпись события два</span>
</div></body>`
	clean = `<!doctype html><body style="font:16px sans-serif;width:300px">
<details><summary>Свёрнуто</summary><span style="position:absolute;left:0;top:0">Под свёрнутым</span></details>
<p style="line-height:1">Длинный абзац с <b>жирным</b> словом и <i>курсивом</i>, который переносится
на несколько строк при плотном межстрочном интервале и не должен считаться наложением.</p>
<div style="position:relative;height:40px">
<span style="position:absolute;left:0;top:0">Видимая</span>
<span style="position:absolute;left:0;top:0;visibility:hidden">Скрытая подпись</span>
<span style="position:absolute;left:0;top:0;opacity:0">Прозрачная</span>
</div>
<div style="display:flex;gap:0">
<div style="width:60px;overflow:hidden;white-space:nowrap">обрезанный длинный текст</div>
<div>сосед</div>
</div>
<svg width="300" height="60"><text x="0" y="20" font-size="12">слева</text><text x="150" y="20" font-size="12">справа</text></svg>
</body>`
	cutSVGLeft         = `<!doctype html><body><svg width="200" height="80"><text x="-12" y="30">Обрезано слева</text></svg></body>`
	cutSVGRight        = `<!doctype html><body><svg width="200" height="80"><text x="175" y="30">Обрезано справа</text></svg></body>`
	cutSVGClip         = `<!doctype html><body><svg width="200" height="80" style="overflow:hidden"><text x="180" y="30">Обрезано svg</text></svg></body>`
	cutWindow          = `<!doctype html><body><svg width="200" height="80" style="position:absolute;left:-100px;overflow:visible"><text x="10" y="30">Обрезано окном</text></svg></body>`
	svgBelowViewport   = `<!doctype html><body><svg width="400" height="800"><text x="0" y="700">Ниже окна прокрутки</text></svg></body>`
	lineThrough        = `<!doctype html><body style="font:16px sans-serif"><div style="position:relative;height:40px"><span style="position:absolute;left:20px;top:5px">Подпись на полосе</span><i class="rule" style="position:absolute;left:0;top:16px;width:240px;border-top:2px dotted #c00"></i></div></body>`
	translatedText     = `<!doctype html><body style="font:16px sans-serif"><div style="position:relative;height:40px"><span style="position:absolute;left:20px;top:0;transform:translateY(8px)">Перемещённая подпись</span><i style="position:absolute;left:0;top:16px;width:240px;border-top:2px solid #c00"></i></div></body>`
	cssLine            = `<!doctype html><style> .mark{position:absolute;left:0;top:15px;width:240px;height:0;border-top:2px dashed #c00} </style><body style="font:16px sans-serif"><div style="position:relative;height:40px"><span style="position:absolute;left:20px;top:5px">Подпись на полосе</span><i class="mark"></i></div></body>`
	svgLineThrough     = `<!doctype html><body style="font:16px sans-serif"><svg width="300" height="60"><text x="20" y="28">Подпись графика</text><line x1="0" y1="23" x2="250" y2="23" stroke="#c00" stroke-width="2"/></svg></body>`
	svgPathThrough     = `<!doctype html><body style="font:16px sans-serif"><svg width="300" height="60"><text x="20" y="28">Подпись графика</text><path d="M0 23 H250" fill="none" stroke="#c00" stroke-width="2"/></svg></body>`
	svgRectThrough     = `<!doctype html><body style="font:16px sans-serif"><svg width="300" height="60"><text x="20" y="28">Подпись графика</text><rect x="0" y="22" width="250" height="2" fill="#c00"/></svg></body>`
	svgScaledShortPath = `<!doctype html><body style="font:16px sans-serif"><svg width="500" height="500" viewBox="0 0 100 100" style="overflow:visible"><g transform="scale(5)"><text x="10" y="10" font-size=".2">А</text><path d="M9.8 9.95 H10.2" fill="none" stroke="#c00" stroke-width=".008"/></g></svg></body>`
	lineClean          = `<!doctype html><body style="font:16px sans-serif"><table style="border-collapse:collapse"><tr><td style="border:1px solid #888;padding:8px">Текст в таблице</td></tr></table><div style="margin-top:12px;border:1px solid #888;padding:8px;width:160px">Текст в карточке</div><svg width="300" height="60"><text x="20" y="25">Подпись оси</text><line x1="0" y1="34" x2="250" y2="34" stroke="#888" stroke-width="1"/></svg></body>`
	backedText         = `<!doctype html><body style="font:16px sans-serif"><div style="position:relative;height:40px"><div style="position:absolute;left:0;top:15px;width:240px;border-top:2px solid #c00"></div><span style="position:absolute;left:20px;top:5px;background:white">Подложка под текстом</span></div></body>`
	cleanLineStyles    = `<!doctype html><style>.zero{position:relative;height:40px}.zero::before{content:"";position:absolute;left:0;top:16px;width:240px;border-top:2px solid #c00;opacity:0}.zero span{position:absolute;left:20px;top:5px}</style><body style="font:16px sans-serif"><div style="text-decoration:underline">Подчёркнутый текст</div><del>Зачёркнутый текст</del><s>Старое значение</s><div style="position:relative;height:40px"><span style="position:absolute;left:20px;top:5px">Видимый текст</span><i style="position:absolute;left:0;top:16px;width:240px;border-top:2px solid white"></i><i style="position:absolute;left:0;top:16px;width:240px;border-top:2px solid #c00;opacity:0"></i><i style="position:absolute;left:0;top:24px;width:240px;border-top:2px solid #c00;display:none"></i></div><div class="zero"><span>Под прозрачным псевдоэлементом</span></div></body>`
	svgVisible         = `<!doctype html><body><svg width="100" height="50" style="overflow:visible"><text x="90" y="25">Расширение</text></svg></body>`
	scrollSVG          = `<!doctype html><body><div style="width:300px;overflow-x:auto"><svg width="1000" height="50"><text x="600" y="25">Текст в прокручиваемом графике</text></svg></div></body>`
	scrollSVGClip      = `<!doctype html><body><div style="width:300px;overflow-x:auto"><svg width="1000" height="50" style="overflow:hidden"><text x="600" y="25">Текст в прокручиваемом графике</text></svg></div></body>`
	transformedText    = `<!doctype html><body style="font:16px sans-serif"><div style="position:relative;height:60px"><span style="position:absolute;left:20px;top:8px;transform:rotate(-18deg)">Повернутая подпись</span><i style="position:absolute;left:0;top:16px;width:240px;border-top:2px solid #c00"></i></div></body>`
	backgroundLine     = `<!doctype html><body style="font:16px sans-serif;background:#fff"><div style="position:relative;height:40px"><span style="position:absolute;left:20px;top:5px">Обычный текст</span><i style="position:absolute;left:0;top:16px;width:240px;border-top:2px solid white"></i></div></body>`
	outlinedUnderlay   = `<!doctype html><body style="font:16px sans-serif"><svg width="300" height="60"><line x1="0" y1="23" x2="250" y2="23" stroke="#888" stroke-width="1"/><text x="20" y="28" fill="#222" stroke="white" stroke-width="3" paint-order="stroke">Подпись оси</text></svg></body>`
	outlinedOverlay    = `<!doctype html><body style="font:16px sans-serif"><svg width="300" height="60"><text x="20" y="28" fill="#222" stroke="white" stroke-width="3" paint-order="stroke">Подпись оси</text><line x1="0" y1="23" x2="250" y2="23" stroke="#c00" stroke-width="1"/></svg></body>`
	lowContrastLine    = `<!doctype html><body style="font:16px sans-serif;background:white"><div style="position:relative;height:40px"><span style="position:absolute;left:20px;top:5px">Обычный текст</span><i style="position:absolute;left:0;top:16px;width:240px;border-top:2px solid #bbb"></i></div></body>`
	descenderLine      = `<!doctype html><body><div style="position:relative;height:30px;font:15.2px/19.75px sans-serif"><span>регулярное выражение</span><i style="position:absolute;left:67px;top:17.75px;height:3px;border-left:2px dotted #c00"></i></div></body>`
	noDescenderLine    = `<!doctype html><body><div style="position:relative;height:30px;font:15.2px/19.75px sans-serif"><span>метка текста</span><i style="position:absolute;left:30px;top:17.75px;height:3px;border-left:2px dotted #c00"></i></div></body>`
	thinLine           = `<!doctype html><body style="font:16px sans-serif"><div style="position:relative;height:40px"><span style="position:absolute;left:20px;top:5px">Тонкая линия</span><i style="position:absolute;left:0;top:21px;width:240px;border-top:1px solid #c00"></i></div></body>`
	scrollSVGCut       = `<!doctype html><body><div style="width:290px;overflow-x:auto"><svg width="300" height="50"><text x="285" y="25">Обрезано краем svg</text></svg></div></body>`
	svgFontSpare       = `<!doctype html><body><svg width="200" height="60"><text x="10" y="12" font-family="sans-serif" font-size="16">hello</text></svg></body>`
	svgSideSpare       = `<!doctype html><body><svg width="200" height="60"><text x="-1" y="30" font-family="sans-serif" font-size="16">I</text></svg></body>`
	tightTable         = `<!doctype html><body><table style="border-collapse:collapse"><tr><td style="border:2px solid black;padding:0;font:16px/1 sans-serif"><span>Hello</span></td><td style="border:2px solid black;padding:0;font:16px/1 sans-serif"><span>world</span></td></tr></table></body>`
	dashGap            = `<!doctype html><body style="font:16px sans-serif"><svg width="300" height="60"><text x="30" y="28">Label</text><line x1="0" y1="23" x2="250" y2="23" stroke="black" stroke-width="2" stroke-dasharray="10 100"/></svg></body>`
	dashOn             = `<!doctype html><body style="font:16px sans-serif"><svg width="300" height="60"><text x="30" y="28">Label</text><path d="M0 23 H250" stroke="black" stroke-width="2" stroke-dasharray="3 100" stroke-dashoffset="60"/></svg></body>`
	svgCutTop          = `<!doctype html><body><svg width="200" height="60"><text x="10" y="6" font-family="sans-serif" font-size="16">hello</text></svg></body>`
	hiddenLine         = `<!doctype html><body style="font:16px sans-serif"><div style="position:relative;height:50px"><div style="position:absolute;top:0;width:200px;height:5px;overflow:hidden"><i style="position:absolute;top:15px;width:200px;border-top:2px solid red"></i></div><span style="position:absolute;top:5px;left:20px">Линия не видна</span></div></body>`
	coveredLine        = `<!doctype html><body style="font:16px sans-serif"><div style="position:relative;height:40px"><i style="position:absolute;left:0;top:16px;width:240px;border-top:2px solid #c00"></i><div style="position:absolute;left:0;top:0;width:400px;height:40px;background:white"></div><span style="position:absolute;left:20px;top:5px">Линия под плашкой</span></div></body>`
	tightBorders       = `<!doctype html><body style="font:16px/1 sans-serif"><div style="border:1px solid #333;width:200px">Без полей gjpq</div><p><button style="border:1px solid #333;padding:0;font:13px/1 sans-serif">Кнопка gjpq</button> <span style="border:1px solid #333;border-radius:9px">метка gjpq</span> <mark style="border-bottom:1px solid #333">слово gjpq</mark></p><div style="border-bottom:1px solid #333;width:200px"><b>Во вложенном gjpq</b></div></body>`
)

func TestCheckOverlap(t *testing.T) {
	browserCtx := newLayoutTestBrowser(t)
	cases := []layoutTestCase{
		{name: "svg", html: svgOverlap, pairs: 1},
		{name: "html", html: htmlOverlap, pairs: 1},
		{name: "clean", html: clean, pairs: 0},
		{name: "svg-clipped-left", html: cutSVGLeft, findings: 1, contains: "svg text"},
		{name: "svg-clipped-right", html: cutSVGRight, findings: 1, contains: "svg text"},
		{name: "svg-overflow-clips", html: cutSVGClip, findings: 1, contains: "svg text"},
		{name: "svg-clipped-by-window", html: cutWindow, findings: 1, contains: "svg text"},
		{name: "svg-below-viewport-scrolls", html: svgBelowViewport, pairs: 0},
		{name: "line-through-text", html: lineThrough, findings: 1, contains: "i.rule"},
		{name: "translated-text-line-through", html: translatedText, findings: 1, contains: "i"},
		{name: "css-line-through-text", html: cssLine, findings: 1, contains: "i.mark"},
		{name: "svg-line-through-text", html: svgLineThrough, findings: 1, contains: "line"},
		{name: "svg-path-through-text", html: svgPathThrough, findings: 1, contains: "path"},
		{name: "svg-rect-through-text", html: svgRectThrough, findings: 1, contains: "rect"},
		{name: "svg-scaled-short-path", html: svgScaledShortPath, findings: 1, contains: "path"},
		{name: "clean-lines", html: lineClean, pairs: 0},
		{name: "opaque-text-back", html: backedText, pairs: 0},
		{name: "text-decorations-and-hidden-lines", html: cleanLineStyles, pairs: 0},
		{name: "svg-overflow-visible", html: svgVisible, pairs: 0},
		{name: "svg-scroll-container", html: scrollSVG, pairs: 0},
		{name: "svg-scroll-container-clips", html: scrollSVGClip, pairs: 0},
		{name: "svg-scroll-container-cut-by-svg", html: scrollSVGCut, findings: 1, contains: "svg text"},
		{name: "svg-font-spare-over-the-edge", html: svgFontSpare, pairs: 0},
		{name: "svg-side-spare-over-the-edge", html: svgSideSpare, pairs: 0},
		{name: "borders-of-a-tight-table", html: tightTable, pairs: 0},
		{name: "caption-in-the-gap-of-dashes", html: dashGap, pairs: 0},
		{name: "dash-over-the-caption", html: dashOn, findings: 1, contains: "path"},
		{name: "svg-cut-top", html: svgCutTop, findings: 1, contains: "svg text"},
		{name: "line-hidden-by-overflow", html: hiddenLine, pairs: 0},
		{name: "line-under-opaque", html: coveredLine, pairs: 0},
		{name: "borders-close-to-text", html: tightBorders, pairs: 0},
		{name: "rotated-text", html: transformedText, pairs: 0},
		{name: "line-matches-background", html: backgroundLine, pairs: 0},
		{name: "outlined-text-over-grid", html: outlinedUnderlay, pairs: 0},
		{name: "outlined-text-under-line", html: outlinedOverlay, findings: 1, contains: "line"},
		{name: "low-contrast-line", html: lowContrastLine, pairs: 0},
		{name: "descender-line", html: descenderLine, findings: 1, contains: "i"},
		{name: "line-below-ordinary-letters", html: noDescenderLine, pairs: 0},
		{name: "one-pixel-line", html: thinLine, findings: 1, contains: "i"},
	}
	testLayoutCases(t, browserCtx, cases, func(ctx context.Context) (int, string, error) {
		res, err := checkOverlap(ctx)
		if err != nil || res == nil {
			return 0, "", err
		}
		return len(res.Pairs) + len(res.Findings), res.report("800x600"), nil
	}, "пар наложения")
}
