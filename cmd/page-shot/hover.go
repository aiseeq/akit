package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

const (
	maxHoverCandidates    = 20
	redBrightnessWeight   = 299
	greenBrightnessWeight = 587
	blueBrightnessWeight  = 114
	brightnessWeightTotal = redBrightnessWeight + greenBrightnessWeight + blueBrightnessWeight
	lightBubbleBrightness = 180
	darkPageBrightness    = 120
	hoverWaitLimit        = 400 * time.Millisecond
)

type hoverCandidate struct {
	Index    int `json:"index"`
	Priority int `json:"priority"`
	WaitMS   int `json:"waitMs"`
}
type hoverBubble struct {
	NodeID   int     `json:"nodeID"`
	Selector string  `json:"selector"`
	Text     string  `json:"text"`
	Lines    int     `json:"lines"`
	Height   float64 `json:"height"`
	BG       string  `json:"bg"`
	PageBG   string  `json:"pageBg"`
	Menu     bool    `json:"menu"`
}
type hoverWarning struct {
	Bubble hoverBubble
	Theme  string
	Frame  string
	Kind   string
	// More lists the frame numbers of further bubbles with the same selector
	// and kind, reported in this line instead of a line each.
	More []string
}

func (w hoverWarning) report() string {
	more := ""
	if len(w.More) > 0 {
		more = fmt.Sprintf("; ещё %d с тем же селектором, кадры %s", len(w.More), strings.Join(w.More, ", "))
	}
	return fmt.Sprintf("page-shot: предупреждение: hover-пузырь (%s), селектор %s, тема %s: «%s», %d строк, высота %.0f px, кадр %s%s\n", w.Kind, w.Bubble.Selector, w.Theme, w.Bubble.Text, w.Bubble.Lines, w.Bubble.Height, w.Frame, more)
}

// hoverPrepareJS wraps setTimeout once per page, so the waits below see the
// short timers a scroll or a hover started, whichever function scheduled them.
// Of the descendants of a container that delegates pointer events it hovers
// first one of each tag and class set among those whose class, id or
// attribute name is quoted in the container's handler and names at most three
// of its descendants (a cell the handler picks by its own class; a quoted
// class many cells share marks the group, not a cell), then among those with
// data-* or aria-* attributes or their own pointer cursor, then among the
// others, then a sample of the rest.
const hoverPrepareJS = `(() => {
  const timers=window.__pageShotTimers||(()=>{const t={pending:new Map(),current:null,set:window.setTimeout,clear:window.clearTimeout};
   window.setTimeout=function(fn,ms,...args){if(typeof fn!=='function')return t.set.call(window,fn,ms,...args);const now=performance.now(),entry={origin:t.current?t.current.origin:now};let id;id=t.set.call(window,function(){t.pending.delete(id);const previous=t.current;t.current=entry;try{return fn.apply(this,arguments)}finally{t.current=previous}},ms,...args);if(!(Number(ms)>__MAX_WAIT_MS__))t.pending.set(id,entry);return id};
   window.clearTimeout=function(id){t.pending.delete(id);return t.clear.call(window,id)};return window.__pageShotTimers=t})();
  const visible=el=>{if(!(el instanceof Element)||!el.isConnected)return false;try{return el.checkVisibility({opacityProperty:true,visibilityProperty:true})}catch(_){const s=getComputedStyle(el);return s.display!=='none'&&s.visibility!=='hidden'}};
  const eventTypes=/^(mouse|pointer)/,groups=[[],[],[],[],[],[],[],[],[]],rank=new Map(),waitByNode=new WeakMap();
  const add=(el,p,wait=__QUICK_WAIT_MS__)=>{if(!(el instanceof Element)||!el.isConnected)return false;const old=rank.get(el);if(old!==undefined){waitByNode.set(el,Math.max(waitByNode.get(el)||0,wait));if(p<old){groups[old]=groups[old].filter(x=>x!==el);groups[p].push(el);rank.set(el,p)}return true}if(!visible(el))return false;const r=el.getBoundingClientRect();if(r.width<=0||r.height<=0)return false;rank.set(el,p);waitByNode.set(el,wait);groups[p].push(el);return true};
  const roots=[document],all=[];for(let i=0;i<roots.length;i++)for(const el of roots[i].querySelectorAll('*')){all.push(el);if(el.shadowRoot)roots.push(el.shadowRoot)}
  const pointerListeners=el=>{try{return Object.entries(getEventListeners(el)).filter(([type,list])=>eventTypes.test(type)&&list.length).flatMap(([,list])=>list)}catch(_){return []}};
  const marker='[data-gz-tip],[data-tip],[data-tooltip],[aria-describedby]',marked=el=>{try{return el.matches(marker)}catch(_){return false}};
  const parent=e=>e.parentElement||(e.getRootNode&&e.getRootNode().host),within=(root,el)=>{for(let n=el;n;n=parent(n))if(n===root)return true;return false};
  const delayedSource=source=>/\b(setTimeout|requestAnimationFrame|requestIdleCallback)\b/.test(source),delayedFor=el=>getComputedStyle(el).transitionDelay.split(',').some(value=>parseFloat(value)>0),hasDelay=style=>style.transitionDelay.split(',').some(value=>parseFloat(value)>0)||style.transition.split(',').some(part=>{const times=part.match(/-?\d*\.?\d+m?s/g)||[];return times.length>1&&parseFloat(times[1])>0});
  const delayedTokens=new Set(),inspectRules=rules=>{for(const rule of rules){if(rule.selectorText&&rule.style&&hasDelay(rule.style)){for(const token of rule.selectorText.match(/[#.][\w-]+/g)||[])delayedTokens.add(token.slice(1))}if(rule.cssRules)inspectRules(rule.cssRules)}};for(const sheet of document.styleSheets)try{inspectRules(sheet.cssRules||[])}catch(_){}for(const root of roots.slice(1))for(const style of root.querySelectorAll('style'))try{inspectRules(style.sheet?.cssRules||[])}catch(_){}
  const delayedHandler=source=>delayedSource(source)||[...delayedTokens].some(token=>source.split(/[^\w-]+/).includes(token));
  const quoted=new Map(),quotedWords=sources=>{const words=new Set();for(const source of sources)for(const literal of source.matchAll(/(['"` + "`" + `])((?:\\.|(?!\1)[^\\])*)\1/g))for(const word of literal[2].match(/[\w-]+/g)||[])words.add(word);return words};
  const delegated=[];for(const el of all){const listeners=pointerListeners(el);if(listeners.length){const sources=listeners.map(item=>Function.prototype.toString.call(item.listener)),delayed=delayedFor(el)||sources.some(delayedHandler);add(el,0,delayed?__MAX_WAIT_MS__:__QUICK_WAIT_MS__);if(sources.some(source=>/\b(target|closest|composedPath)\b/.test(source))){delegated.push(el);quoted.set(el,quotedWords(sources))}}}
  const rootListeners=[document,window,document.documentElement,document.body,...roots.slice(1)].flatMap(pointerListeners),rootDelayed=rootListeners.some(item=>delayedSource(Function.prototype.toString.call(item.listener)));
  for(const el of all)if(marked(el))add(el,1,rootDelayed||delayedFor(el)?__MAX_WAIT_MS__:__QUICK_WAIT_MS__);
  const cursor=e=>{try{return getComputedStyle(e).cursor}catch(_){return ''}},flagged=e=>[...e.attributes].some(a=>/^(data|aria)-/.test(a.name))||cursor(e)==='pointer'&&!(parent(e)&&cursor(parent(e))==='pointer'),signatures=new Set();
  const names=e=>new Set([e.id,...e.classList,...[...e.attributes].map(a=>a.name).filter(n=>n!=='id'&&n!=='class'&&n!=='style')].filter(Boolean));
  const selective=(el,words)=>{const count=new Map();if(words.size)for(const child of all)if(child!==el&&within(el,child))for(const n of names(child))if(words.has(n))count.set(n,(count.get(n)||0)+1);return new Set([...count].filter(([,n])=>n<=3).map(([word])=>word))};
  const named=(words,e)=>words.size>0&&[...names(e)].some(n=>words.has(n));
  for(const el of delegated)if(el!==document.body&&el!==document.documentElement){const words=selective(el,quoted.get(el));for(const child of all)if(child!==el&&within(el,child)){const mark=flagged(child),picked=named(words,child),signature=(picked?'!':mark?'+':'')+child.tagName+'.'+[...child.classList].sort().join('.');if(!signatures.has(signature)&&add(child,picked?2:mark?3:4))signatures.add(signature);else add(child,mark?5:6)}}
  const selectors=[];
  const scan=rules=>{for(const rule of rules){if(rule.selectorText&&/:hover\b/.test(rule.selectorText))for(const branch of rule.selectorText.split(',')){const at=branch.indexOf(':hover');if(at>=0){const selector=branch.slice(0,at+6).replace(/:hover\b/g,'').replace(/[>+~]\s*$/,'').trim();if(selector)selectors.push(selector)}}if(rule.cssRules)scan(rule.cssRules)}};
  for(const sheet of document.styleSheets)try{scan(sheet.cssRules||[])}catch(_){}
  for(const root of roots.slice(1))for(const style of root.querySelectorAll('style'))try{scan(style.sheet?.cssRules||[])}catch(_){}
  for(const selector of selectors)for(const root of roots)try{for(const el of root.querySelectorAll(selector))add(el,7,__QUICK_WAIT_MS__)}catch(_){}
  for(const root of roots)for(const el of root.querySelectorAll('a[href]'))add(el,8,__QUICK_WAIT_MS__);
  const unique=[];for(let p=0;p<groups.length;p++){const group=groups[p],slots=__MAX_HOVER_CANDIDATES__-unique.length;if(slots<=0)break;if(group.length<=slots)unique.push(...group);else for(let i=0;i<slots;i++)unique.push(group[Math.floor(i*group.length/slots)])}
  window.__pageShotHover={nodes:unique,roots,ids:new WeakMap(),nextID:0,before:new Set(),x:0,y:0,later:(fn,ms)=>timers.set.call(window,fn,ms),anims:new WeakSet(),scrollAt:0,hoverAt:0,busy:since=>{for(const entry of timers.pending.values())if(entry.origin>=since)return true;return document.getAnimations().some(a=>{if(window.__pageShotHover.anims.has(a)||!(a.pending||a.playState==='running'))return false;try{const t=a.effect.getComputedTiming();return t.endTime!==Infinity&&(a.pending||t.localTime===null||t.localTime<t.delay)}catch(_){return false}})}};return unique.map((el,index)=>({index,priority:rank.get(el),waitMs:waitByNode.get(el)}));
})()`

// hoverScrollJS waits after the scroll for short timers and delayed
// transitions the scroll itself started (a reveal on intersection), so what
// they show is already on the page before the hover.
const hoverScrollJS = `new Promise(resolve=>{const s=window.__pageShotHover,el=s.nodes[__CANDIDATE_INDEX__];if(!el||!el.isConnected){resolve(false);return}s.scrollAt=performance.now();s.anims=new WeakSet(document.getAnimations());el.scrollIntoView({block:'center',inline:'nearest',behavior:'instant'});const settle=()=>{if(!s.busy(s.scrollAt)||performance.now()-s.scrollAt>=__MAX_WAIT_MS__)resolve(true);else s.later(settle,25)};requestAnimationFrame(()=>requestAnimationFrame(()=>requestAnimationFrame(settle)))})`

// hoverSnapshotBeforeJS aims at the largest line box of an inline element
// wrapped over several lines: the centre of its bounding box may fall between
// the lines, outside the element.
const hoverSnapshotBeforeJS = `(() => {
 const s=window.__pageShotHover,el=s.nodes[__CANDIDATE_INDEX__];if(!el||!el.isConnected)return null;
 const all=[],roots=[document];for(let i=0;i<roots.length;i++)for(const e of roots[i].querySelectorAll('*')){all.push(e);if(e.shadowRoot)roots.push(e.shadowRoot)}s.roots=roots;
 const visible=e=>{if(!(e instanceof Element)||!e.isConnected)return false;const r=e.getBoundingClientRect();if(r.width<=0||r.height<=0||r.right<=0||r.bottom<=0||r.left>=innerWidth||r.top>=innerHeight)return false;try{return e.checkVisibility({opacityProperty:true,visibilityProperty:true})}catch(_){const c=getComputedStyle(e);return c.display!=='none'&&c.visibility!=='hidden'}};
 const id=e=>{let n=s.ids.get(e);if(n===undefined){n=s.nextID++;s.ids.set(e,n)}return n};s.before=new Set(all.filter(visible).map(id));
 const rects=[...el.getClientRects()],r=rects.length>1?rects.reduce((a,b)=>b.width*b.height>a.width*a.height?b:a):el.getBoundingClientRect();s.x=r.left+r.width/2;s.y=r.top+r.height/2;s.anims=new WeakSet(document.getAnimations());s.hoverAt=performance.now();return {x:s.x,y:s.y};
})()`

// hoverCollectJS takes a bubble for a menu when the rows of its items hold
// most of its visible text. A row is an item with the description after it,
// up to the largest ancestor that holds no other item, starts with the item's
// text and takes no more lines than the item: a link that opens or sits in a
// wrapped paragraph is no row. Items are links and menu items; in a bubble
// with a menu role also buttons and list items, and one item is enough there,
// three elsewhere.
const hoverCollectJS = `(() => {
 const s=window.__pageShotHover,all=[],rootList=[document];for(let i=0;i<rootList.length;i++)for(const e of rootList[i].querySelectorAll('*')){all.push(e);if(e.shadowRoot)rootList.push(e.shadowRoot)}s.roots=rootList;
 const visible=e=>{if(!(e instanceof Element)||!e.isConnected)return false;const r=e.getBoundingClientRect();if(r.width<=0||r.height<=0||r.right<=0||r.bottom<=0||r.left>=innerWidth||r.top>=innerHeight)return false;try{return e.checkVisibility({opacityProperty:true,visibilityProperty:true})}catch(_){const c=getComputedStyle(e);return c.display!=='none'&&c.visibility!=='hidden'}};
 const id=e=>{let n=s.ids.get(e);if(n===undefined){n=s.nextID++;s.ids.set(e,n)}return n};
 const near=e=>{const r=e.getBoundingClientRect(),dx=Math.max(r.left-s.x,0,s.x-r.right),dy=Math.max(r.top-s.y,0,s.y-r.bottom);return Math.hypot(dx,dy)<=Math.max(300,innerHeight)};
 const fresh=all.filter(e=>visible(e)&&!s.before.has(id(e))&&near(e)),freshSet=new Set(fresh),parent=e=>e.parentElement||(e.getRootNode&&e.getRootNode().host);
 const roots=fresh.filter(e=>{for(let p=parent(e);p;p=parent(p))if(freshSet.has(p))return false;return true});
 const describe=e=>{if(e.id)return e.tagName.toLowerCase()+'#'+e.id;const c=(e.getAttribute('class')||'').trim().split(/\s+/).filter(Boolean).slice(0,2);return e.tagName.toLowerCase()+(c.length?'.'+c.join('.'): '')};
 const canvas=document.createElement('canvas');canvas.width=canvas.height=1;const paint=canvas.getContext('2d',{willReadFrequently:true});
 const parse=c=>{paint.clearRect(0,0,1,1);paint.fillStyle='rgba(0, 0, 0, 0)';paint.fillStyle=c;paint.fillRect(0,0,1,1);const d=paint.getImageData(0,0,1,1).data;return [d[0],d[1],d[2],d[3]/255]};
 const blend=(front,back)=>{const a=front[3]+back[3]*(1-front[3]);return a===0?[0,0,0,0]:[0,1,2].map(i=>(front[i]*front[3]+back[i]*back[3]*(1-front[3]))/a).concat(a)};
 const color=e=>{for(let p=e;p;p=parent(p)){const c=getComputedStyle(p).backgroundColor;if(c!=='rgba(0, 0, 0, 0)'&&c!=='transparent')return c}const c=getComputedStyle(document.documentElement).backgroundColor;return c==='rgba(0, 0, 0, 0)'||c==='transparent'?'rgb(255, 255, 255)':c};
 let page=[255,255,255,1];for(const el of [document.documentElement,document.body])if(el)page=blend(parse(getComputedStyle(el).backgroundColor),page);const pageBG='rgb('+page.slice(0,3).map(Math.round).join(', ')+')';
 const visualText=el=>{
  const doc=el.ownerDocument,walker=doc.createTreeWalker(el,NodeFilter.SHOW_TEXT),nodes=[];let node;
  while((node=walker.nextNode()))if(node.nodeValue.trim()&&visible(node.parentElement))nodes.push(node);
  const rects=[];for(const textNode of nodes){const r=textNode.ownerDocument.createRange();r.selectNodeContents(textNode);for(const x of r.getClientRects())if(x.height>0)rects.push({top:x.top,bottom:x.bottom})}
  rects.sort((a,b)=>a.top-b.top);const rows=[];for(const r of rects){const row=rows[rows.length-1];if(row&&r.top<row.bottom&&r.bottom>row.top){row.top=Math.min(row.top,r.top);row.bottom=Math.max(row.bottom,r.bottom)}else rows.push({top:r.top,bottom:r.bottom})}
  const firstRow=rows[0]||{top:0,bottom:0};let first='';for(const textNode of nodes){const text=textNode.nodeValue;for(let i=0;i<text.length;i++){const r=textNode.ownerDocument.createRange();r.setStart(textNode,i);r.setEnd(textNode,i+1);const x=r.getBoundingClientRect();if(x.height>0&&x.top<firstRow.bottom&&x.bottom>firstRow.top)first+=text[i]}}
  return {lines:Math.max(1,rows.length),first:first.replace(/\s+/g,' ').trim()};
 };
 // surface is the background of the bubble: the deepest painted element, the larger one on a tie, as before, but a
 // decoration does not count. A decoration is an empty element (no child nodes, shadow root or ::before/::after
 // content, not a replaced or form element) that lies under no content of the bubble: no text, and no box of a
 // replaced or form element or of an element with ::before/::after content. A color swatch, a bar, a dot. An empty
 // layer under the content is the backdrop of the bubble and counts. A positioned pseudo-element lies at its offsets
 // from its containing block, moved by a translation and scaled as the block is drawn; when they are not resolved to
 // pixels, or a transform on it or an ancestor rotates, skews or mirrors, the whole bubble counts as content. The page background
 // is that of the root and body seen over the white canvas. A pseudo-element
 // with empty content (an arrow, a border) shows no content; an element with a background image does. The candidates are those of the rule before;
 // only the search for content goes into shadow roots at any depth. A translucent surface is blended over the backgrounds of
 // its ancestors that lie under its centre (the root and body always do, as their background paints the canvas) and over
 // the white canvas, so its brightness is the one seen. A canvas pixel reads any CSS colour syntax as sRGB.
 const surface=root=>{const roots=[root];if(root.shadowRoot)roots.push(root.shadowRoot);for(let i=0;i<roots.length;i++)for(const el of roots[i].querySelectorAll('*'))if(el.shadowRoot)roots.push(el.shadowRoot);const subtree=[root,...root.querySelectorAll('*')];for(const el of subtree.slice())if(el.shadowRoot)subtree.push(...el.shadowRoot.querySelectorAll('*'));const textRects=[];for(const top of roots){const walker=root.ownerDocument.createTreeWalker(top,NodeFilter.SHOW_TEXT);let node;while((node=walker.nextNode())){if(!node.nodeValue.trim()||getComputedStyle(node.parentElement||node.parentNode.host).visibility!=='visible')continue;const range=root.ownerDocument.createRange();range.selectNodeContents(node);for(const x of range.getClientRects())if(x.width>0&&x.height>0)textRects.push(x)}}const replaced=/^(IMG|INPUT|TEXTAREA|SELECT|BUTTON|IFRAME|OBJECT|EMBED|VIDEO|CANVAS|SVG|PICTURE|SLOT|PROGRESS|METER|svg)$/;const pseudo=(el,which)=>{const c=getComputedStyle(el,which).content;return c&&c!=='none'&&c!=='normal'&&c!=='""'};const placed=(el,which)=>pseudo(el,which)&&/^(absolute|fixed)$/.test(getComputedStyle(el,which).position);const px=v=>/^-?[0-9.]+px$/.test(v)?parseFloat(v):NaN;const placedBox=(el,which)=>{const st=getComputedStyle(el,which),whole=root.getBoundingClientRect();let cb=null;if(st.position==='absolute')for(let p=el;p;p=parent(p))if(getComputedStyle(p).position!=='static'||getComputedStyle(p).transform!=='none'){cb=p;break}for(let p=el;p;p=parent(p)){const m=getComputedStyle(p).transform.match(/^matrix\((-?[0-9.e+-]+), (-?[0-9.e+-]+), (-?[0-9.e+-]+), (-?[0-9.e+-]+)/);if(getComputedStyle(p).transform!=='none'&&(!m||Number(m[1])<=0||Number(m[4])<=0||Number(m[2])!==0||Number(m[3])!==0))return whole}const base=cb?cb.getBoundingClientRect():{left:0,top:0,width:0,height:0};const cs=cb?getComputedStyle(cb):null;const sx=cb&&cb.offsetWidth>0?base.width/cb.offsetWidth:1,sy=cb&&cb.offsetHeight>0?base.height/cb.offsetHeight:1;const x0=base.left+(cs?px(cs.borderLeftWidth)||0:0)*sx,y0=base.top+(cs?px(cs.borderTopWidth)||0:0)*sy;const left=px(st.left),top=px(st.top),width=px(st.width),height=px(st.height);if(st.position==='fixed'&&cb===null&&[left,top,width,height].some(Number.isNaN)||[left,top,width,height].some(Number.isNaN)){return whole}const shift=st.transform==='none'?[0,0]:(st.transform.match(/^matrix\(1, 0, 0, 1, (-?[0-9.e+-]+), (-?[0-9.e+-]+)\)$/)||[]).slice(1).map(Number);if(shift.length!==2)return whole;return new DOMRect(x0+(left+shift[0])*sx,y0+(top+shift[1])*sy,width*sx,height*sy)};for(const top of roots)for(const el of [top===root?root:null,...top.querySelectorAll('*')]){if(!el)continue;for(const which of ['::before','::after'])if(placed(el,which))textRects.push(placedBox(el,which));if(replaced.test(el.tagName)||getComputedStyle(el).backgroundImage!=='none'||pseudo(el,'::before')&&!placed(el,'::before')||pseudo(el,'::after')&&!placed(el,'::after'))for(const x of el.getClientRects())if(x.width>0&&x.height>0)textRects.push(x)}const decoration=(el,r)=>el!==root&&!el.firstChild&&!el.shadowRoot&&!replaced.test(el.tagName)&&!pseudo(el,'::before')&&!pseudo(el,'::after')&&!textRects.some(t=>t.left<r.right&&t.right>r.left&&t.top<r.bottom&&t.bottom>r.top);const colored=subtree.filter(visible).map(el=>({el,style:getComputedStyle(el),r:el.getBoundingClientRect()})).filter(x=>x.style.backgroundColor!=='rgba(0, 0, 0, 0)'&&x.style.backgroundColor!=='transparent'&&!decoration(x.el,x.r));colored.sort((a,b)=>{const depth=e=>{let n=0;for(;e&&e!==root;e=parent(e))n++;return n};return depth(b.el)-depth(a.el)||b.r.width*b.r.height-a.r.width*a.r.height});const selected=colored[0]?.el;if(!selected)return color(root);const box=selected.getBoundingClientRect(),cx=box.left+box.width/2,cy=box.top+box.height/2;const under=el=>{if(el===selected||el===document.documentElement||el===document.body)return true;const r=el.getBoundingClientRect();return cx>=r.left&&cx<=r.right&&cy>=r.top&&cy<=r.bottom};const layers=[];for(let el=selected;el;el=parent(el))if(under(el)){const current=parse(getComputedStyle(el).backgroundColor);if(current[3]>0)layers.push(current)}let result=[255,255,255,1];for(let i=layers.length-1;i>=0;i--)result=blend(layers[i],result);return 'rgb('+result.slice(0,3).map(Math.round).join(', ')+')'};
 const menuLike=el=>{let declared=false;try{declared=el.matches('[role=menu],[role=menubar],[role=listbox]')}catch(_){}const found=[...el.querySelectorAll('a[href],[role=menuitem],[role=menuitemcheckbox],[role=menuitemradio],[role=option]'+(declared?',button,li':''))].filter(visible),items=found.filter(x=>!found.some(y=>y!==x&&y.contains(x)));if(items.length<(declared?1:3))return false;const size=x=>{const walker=x.ownerDocument.createTreeWalker(x,NodeFilter.SHOW_TEXT);let n=0,node;while((node=walker.nextNode()))if(visible(node.parentElement))n+=node.nodeValue.replace(/\s+/g,'').length;return n},total=size(el);const row=x=>{let r=x;for(let p=x.parentElement;p&&p!==el&&!items.some(y=>y!==x&&p.contains(y));p=p.parentElement)r=p;return r},lines=e=>{const walker=e.ownerDocument.createTreeWalker(e,NodeFilter.SHOW_TEXT),rects=[];let node;while((node=walker.nextNode()))if(node.nodeValue.trim()){const range=e.ownerDocument.createRange();range.selectNodeContents(node);for(const x of range.getClientRects())if(x.height>0)rects.push(x)}rects.sort((a,b)=>a.top-b.top);let count=0,bottom=-Infinity;for(const x of rects)if((x.top+x.bottom)/2>bottom){count++;bottom=x.bottom}else bottom=Math.max(bottom,x.bottom);return count},isRow=(r,x)=>r===x||lines(r)<=lines(x)&&r.textContent.trim().startsWith(x.textContent.trim()),rows=new Set(items.map(x=>{const r=row(x);return isRow(r,x)?r:x}));return total>0&&[...rows].reduce((n,x)=>n+size(x),0)>=total*0.8};
 return roots.map(el=>{const r=el.getBoundingClientRect(),text=visualText(el);return {nodeID:id(el),selector:describe(el),text:text.first.slice(0,100),lines:text.lines,height:r.height,bg:surface(el),pageBg:pageBG,menu:menuLike(el)}}).filter(x=>x.text);
})()`

// hoverAwaitJS keeps polling past the candidate's own wait while timers the
// hover started or transitions still in their delay are pending, and then for two frames: what they end with shows in
// the next one. A failing collect rejects the wait instead of leaving it pending.
const hoverAwaitJS = `new Promise((resolve,reject)=>{const s=window.__pageShotHover,later=s.later,start=performance.now(),collect=()=>{try{return ( __COLLECT_JS__ )}catch(e){reject(e);throw e}},over=()=>performance.now()-start>=__MAX_WAIT_MS__,settled=()=>over()||!s.busy(s.hoverAt),frames=fn=>{let due=true;const once=()=>{if(due){due=false;fn()}};requestAnimationFrame(()=>requestAnimationFrame(once));later(once,200)},poll=()=>{const bubbles=collect();if(bubbles.length||over())resolve(bubbles);else if(performance.now()-start>=__WAIT_MS__&&settled())frames(()=>{const last=collect();if(last.length||settled())resolve(last);else later(poll,25)});else later(poll,25)};later(poll,__WAIT_MS__<=75?__WAIT_MS__:0)})`

func setColorScheme(ctx context.Context, scheme string) error {
	return chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}}})
		return err
	}))
}

// checkHoverBubbles returns the warnings about hover bubbles and the fonts of the frames saved for them.
func checkHoverBubbles(ctx context.Context, theme string, viewport float64, frame string) ([]hoverWarning, *fontResult, error) {
	candidates, err := findHoverCandidates(ctx, theme)
	if err != nil {
		return nil, nil, err
	}
	return scanHoverCandidates(ctx, theme, viewport, frame, candidates)
}

// findHoverCandidates gives the page the theme and returns the elements to hover, in the order of hovering.
func findHoverCandidates(ctx context.Context, theme string) ([]hoverCandidate, error) {
	if err := setColorScheme(ctx, theme); err != nil {
		return nil, fmt.Errorf("тема %s: %w", theme, err)
	}
	prepareJS := strings.ReplaceAll(hoverPrepareJS, "__MAX_HOVER_CANDIDATES__", strconv.Itoa(maxHoverCandidates))
	prepareJS = strings.ReplaceAll(prepareJS, "__QUICK_WAIT_MS__", strconv.FormatInt((25*time.Millisecond).Milliseconds(), 10))
	prepareJS = strings.ReplaceAll(prepareJS, "__MAX_WAIT_MS__", strconv.FormatInt(hoverWaitLimit.Milliseconds(), 10))
	candidates, err := chromedp.Run(ctx, chromedp.Evaluate[[]hoverCandidate](prepareJS, chromedp.EvalWithCommandLineAPI))
	if err != nil {
		return nil, fmt.Errorf("поиск кандидатов наведения: %w", err)
	}
	return candidates, nil
}

// hoverFindings folds the bubbles of one theme and window into warnings.
// A page may reuse one tooltip element for every trigger, so a node is
// checked on each show and only a finding already reported is skipped; a page
// may also create a new element on every hover, so further nodes with the same
// selector and kind add only their frame number to the first warning.
type hoverFindings struct {
	warnings []hoverWarning
	nodes    map[hoverNodeKind]bool
	first    map[hoverSelectorKind]int
}

type hoverNodeKind struct {
	node int
	kind string
}

type hoverSelectorKind struct {
	selector string
	kind     string
}

// add records a finding and reports whether it is new for this node and kind.
func (f *hoverFindings) add(w hoverWarning, frameNumber string) bool {
	node := hoverNodeKind{w.Bubble.NodeID, w.Kind}
	if f.nodes[node] {
		return false
	}
	f.nodes[node] = true
	key := hoverSelectorKind{w.Bubble.Selector, w.Kind}
	if i, ok := f.first[key]; ok {
		f.warnings[i].More = append(f.warnings[i].More, frameNumber)
		return true
	}
	f.first[key] = len(f.warnings)
	f.warnings = append(f.warnings, w)
	return true
}

func hoverKinds(bubble hoverBubble, viewport float64) []string {
	kinds := make([]string, 0, 2)
	if isLightBubbleOnDarkPage(bubble.BG, bubble.PageBG) {
		kinds = append(kinds, "фон")
	}
	// A dropdown menu is navigation the user asked for, not a tooltip to keep short.
	if !bubble.Menu && (bubble.Lines > 12 || bubble.Height > viewport/3) {
		kinds = append(kinds, "объём")
	}
	return kinds
}

func scanHoverCandidates(ctx context.Context, theme string, viewport float64, frame string, prepare []hoverCandidate) ([]hoverWarning, *fontResult, error) {
	var fonts *fontResult
	findings := hoverFindings{warnings: make([]hoverWarning, 0), nodes: make(map[hoverNodeKind]bool), first: make(map[hoverSelectorKind]int)}
	maxWait := strconv.FormatInt(hoverWaitLimit.Milliseconds(), 10)
	for _, candidate := range prepare {
		index := strconv.Itoa(candidate.Index)
		scrollJS := strings.ReplaceAll(strings.ReplaceAll(hoverScrollJS, "__CANDIDATE_INDEX__", index), "__MAX_WAIT_MS__", maxWait)
		if _, err := chromedp.Run(ctx, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
			if _, err := chromedp.MouseEvent(chromedp.MouseMoved, 0, 0)(ctx, target); err != nil {
				return err
			}
			_, err := chromedp.Evaluate[bool](scrollJS, chromedp.EvalAwaitPromise)(ctx, target)
			return err
		})); err != nil {
			return nil, nil, fmt.Errorf("прокрутка к кандидату: %w", err)
		}
		beforeJS := strings.ReplaceAll(hoverSnapshotBeforeJS, "__CANDIDATE_INDEX__", index)
		point, err := chromedp.Run(ctx, chromedp.Evaluate[*mousePoint](beforeJS))
		if err != nil {
			return nil, nil, fmt.Errorf("снимок до наведения: %w", err)
		}
		if point == nil {
			continue
		}
		if err := chromedp.Do(ctx, chromedp.MouseEvent(chromedp.MouseMoved, point.X, point.Y)); err != nil {
			return nil, nil, fmt.Errorf("наведение мыши: %w", err)
		}
		waitJS := strings.ReplaceAll(hoverAwaitJS, "__COLLECT_JS__", hoverCollectJS)
		waitJS = strings.ReplaceAll(waitJS, "__WAIT_MS__", strconv.Itoa(candidate.WaitMS))
		waitJS = strings.ReplaceAll(waitJS, "__MAX_WAIT_MS__", maxWait)
		bubbles, err := chromedp.Run(ctx, chromedp.Evaluate[[]hoverBubble](waitJS, chromedp.EvalAwaitPromise))
		if err != nil {
			return nil, nil, fmt.Errorf("ожидание пузыря: %w", err)
		}
		framePath, captured := hoverFramePath(frame, candidate.Index+1), false
		frameNumber := fmt.Sprintf("%02d", candidate.Index+1)
		for _, bubble := range bubbles {
			for _, kind := range hoverKinds(bubble, viewport) {
				if !findings.add(hoverWarning{Bubble: bubble, Theme: theme, Frame: framePath, Kind: kind}, frameNumber) || captured {
					continue
				}
				buf, err := chromedp.Run(ctx, chromedp.CaptureScreenshot())
				if err != nil {
					return nil, nil, fmt.Errorf("кадр при наведении: %w", err)
				}
				if err := save(ctx, framePath, buf); err != nil {
					return nil, nil, err
				}
				found, err := checkFonts(ctx)
				if err != nil {
					return nil, nil, err
				}
				fonts = mergeFontResults(fonts, found)
				captured = true
			}
		}
	}
	return findings.warnings, fonts, nil
}

type mousePoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

func hoverFramePath(base string, candidate int) string {
	ext := filepath.Ext(base)
	return strings.TrimSuffix(base, ext) + fmt.Sprintf("-%02d", candidate) + ext
}

func isLightBubbleOnDarkPage(bubble, page string) bool {
	b, err := colorBrightness(bubble)
	if err != nil {
		return false
	}
	p, err := colorBrightness(page)
	return err == nil && b >= lightBubbleBrightness && p <= darkPageBrightness
}

func colorBrightness(color string) (float64, error) {
	start, end := strings.IndexByte(color, '('), strings.IndexByte(color, ')')
	if start < 0 || end <= start {
		return 0, fmt.Errorf("неподдерживаемый формат цвета")
	}
	channels := strings.Split(color[start+1:end], ",")
	if len(channels) < 3 {
		return 0, fmt.Errorf("ожидалось три цветовых канала")
	}
	var values [3]float64
	for i := range values {
		value, err := strconv.ParseFloat(strings.TrimSpace(channels[i]), 64)
		if err != nil {
			return 0, fmt.Errorf("цветовой канал %d: %w", i+1, err)
		}
		values[i] = value
	}
	return (redBrightnessWeight*values[0] + greenBrightnessWeight*values[1] + blueBrightnessWeight*values[2]) / brightnessWeightTotal, nil
}
