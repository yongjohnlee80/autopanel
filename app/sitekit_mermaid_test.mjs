// The kit's start script, run against a page made of plain objects: what it
// does to the ways a style is written while Mermaid draws, and that it puts
// every one of them back. No browser: the browsers' own answer is the claim
// test of docs/decisions/site.md, run by hand before a release.
//
//   node app/sitekit_mermaid_test.mjs
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(path.join(path.dirname(fileURLToPath(import.meta.url)), 'sitekit_mermaid.js'), 'utf8');

// page is a page as the script needs it: elements that keep what is done to
// them, a stylesheet that reads flat rules, and a Mermaid whose run is draw.
function page({ draw, sheets = true, theme = 'forest', fails = false } = {}) {
  class Node {
    insertBefore(node) { (this.children ??= []).unshift(node); node.parentNode = this; return node; }
    appendChild(node) { (this.children ??= []).push(node); node.parentNode = this; return node; }
    removeChild(node) { this.children = (this.children ?? []).filter((c) => c !== node); return node; }
  }
  class Element extends Node {
    constructor(localName, id = '') {
      super();
      Object.assign(this, { nodeType: 1, localName, id, attributes: {}, style: { cssText: '' }, textContent: '', markup: '', found: {} });
    }
    setAttribute(name, value) { this.attributes[name] = String(value); }
    getAttribute(name) { return name in this.attributes ? this.attributes[name] : null; }
    removeAttribute(name) { delete this.attributes[name]; }
    closest(name) { for (let e = this; e; e = e.parentNode) if (e.localName === name) return e; return null; }
    querySelectorAll(selector) { return this.found[selector] ?? []; }
  }
  Object.defineProperty(Element.prototype, 'innerHTML', {
    configurable: true, enumerable: true,
    get() { return this.markup; },
    set(v) { this.markup = v; },
  });
  class DOMParser {
    parseFromString(markup, type) { return { markup, type }; }
  }
  class CSSStyleSheet {
    constructor() { if (!sheets) throw new TypeError('Illegal constructor'); this.cssRules = []; }
    replaceSync(css) {
      // flat rules, and @keyframes with its nested blocks
      for (let i = 0; i < css.length;) {
        const open = css.indexOf('{', i);
        if (open < 0) break;
        let depth = 1;
        let close = open + 1;
        for (; close < css.length && depth > 0; close++) depth += css[close] === '{' ? 1 : css[close] === '}' ? -1 : 0;
        const selector = css.slice(i, open).trim();
        this.cssRules.push(selector.startsWith('@keyframes') ? { type: 7, selectorText: undefined } : { type: 1, selectorText: selector });
        i = close;
      }
    }
    deleteRule(i) { this.cssRules.splice(i, 1); }
  }
  const pres = [new Element('pre'), new Element('pre')];
  const document = {
    documentElement: { dataset: { mermaid: theme } },
    adoptedStyleSheets: [],
    querySelectorAll: (selector) => (selector === 'pre.mermaid' ? pres : []),
  };
  const state = { config: null, asked: null, settled: null };
  const mermaid = {
    initialize(config) { state.config = config; },
    run(asked) {
      state.asked = asked;
      try {
        draw?.({ Element, Node, DOMParser, document, pres });
      } catch (e) {
        state.thrown = e;
      }
      state.settled = fails ? Promise.reject(new Error('mermaid failed')) : Promise.resolve();
      return state.settled;
    },
  };
  const originals = {
    setAttribute: Element.prototype.setAttribute,
    insertBefore: Node.prototype.insertBefore,
    appendChild: Node.prototype.appendChild,
    parseFromString: DOMParser.prototype.parseFromString,
    innerHTML: Object.getOwnPropertyDescriptor(Element.prototype, 'innerHTML'),
  };
  vm.runInNewContext(source, { document, Element, Node, DOMParser, CSSStyleSheet, mermaid, Object, Array, String, Promise });
  if (state.thrown) throw state.thrown;
  return { state, document, pres, Element, Node, DOMParser, originals };
}

const settle = (p) => p.state.settled.catch(() => {}).then(() => new Promise((r) => setTimeout(r, 0)));

// 1. Mermaid is started in strict security, in the page's theme, with every kind at the page's width.
{
  const p = page();
  assert.equal(p.state.config.securityLevel, 'strict');
  assert.equal(p.state.config.startOnLoad, false);
  assert.equal(p.state.config.theme, 'forest');
  for (const kind of ['flowchart', 'sequence', 'class', 'state', 'er', 'gantt', 'pie']) {
    assert.deepEqual({ ...p.state.config[kind] }, { useMaxWidth: true }, kind);
  }
  assert.deepEqual({ ...p.state.asked }, { querySelector: 'pre.mermaid', suppressErrors: true });
  // each diagram's box holds what is laid out and painted in it
  for (const pre of p.pres) assert.equal(pre.style.contain, 'layout paint');
}

// 2. While it draws: a style attribute becomes the element's declarations, and any other attribute is set as ever.
{
  const p = page({
    draw({ Element }) {
      const g = new Element('g');
      g.setAttribute('style', 'fill: red');
      g.setAttribute('class', 'node');
      assert.equal(g.style.cssText, 'fill: red');
      assert.equal(g.getAttribute('style'), null, 'the attribute itself is never written');
      assert.equal(g.getAttribute('class'), 'node');
    },
  });
  await settle(p);
}

// 3. A diagram's style element is kept out of the page; of its rules, those scoped to its own id are
// adopted, and its keyframes. A rule for the page, for another diagram, or a list that names
// anything else, is dropped whole.
{
  const p = page({
    draw({ Element }) {
      const svg = new Element('svg', 'm1');
      const style = new Element('style');
      style.textContent = '#m1{font-size:16px}#m1 .node rect{fill:#eee}#m1.dark>g{x:y}#m1:hover{a:b}#m1[x]{c:d}'
        + 'body{display:none}#m10 .node{fill:red}#m1 .a,.site-header{display:none}.b #m1{e:f}'
        + '@keyframes dash{from{a:b}to{c:d}}';
      assert.equal(svg.insertBefore(style, null), style);
      assert.equal((svg.children ?? []).length, 0, 'the style element is not in the diagram');
      const inner = new Element('g');
      svg.appendChild(inner);
      const second = new Element('style');
      second.textContent = '#m1 .edge{stroke:#333}html{zoom:2}';
      inner.appendChild(second);
      assert.deepEqual(inner.children ?? [], []);
      // one that is not a style element goes in as ever
      const rect = new Element('rect');
      inner.appendChild(rect);
      assert.deepEqual(inner.children, [rect]);
    },
  });
  await settle(p);
  const kept = p.document.adoptedStyleSheets.map((s) => s.cssRules.map((r) => r.selectorText ?? '@keyframes'));
  assert.deepEqual(kept, [
    ['#m1', '#m1 .node rect', '#m1.dark>g', '#m1:hover', '#m1[x]', '@keyframes'],
    ['#m1 .edge'],
  ]);
}

// 4. A style element with no text yet is adopted with the text it has when Mermaid is done; one
// outside any diagram is adopted nowhere.
{
  let late;
  const p = page({
    draw({ Element }) {
      const svg = new Element('svg', 'm2');
      late = new Element('style');
      svg.appendChild(late);
      late.textContent = '#m2 text{fill:#000}p{color:red}';
      const stray = new Element('style');
      stray.textContent = '#m2 .x{a:b}';
      new Element('div').appendChild(stray);
    },
  });
  assert.equal(p.document.adoptedStyleSheets.length, 0, 'not before Mermaid is done');
  await settle(p);
  assert.deepEqual(p.document.adoptedStyleSheets.map((s) => s.cssRules.map((r) => r.selectorText)), [['#m2 text']]);
}

// 5. Markup: read back, given to a parser, or inserted, it carries the attribute and the element
// under other names, in tags alone; once inserted, the declarations are put back and a style
// element that came as markup is removed.
{
  const cases = [
    ['<g style="fill:red" class="a"><text>style="x" stays</text></g>', '<g data-ap-style="fill:red" class="a"><text>style="x" stays</text></g>'],
    ['<style>#a{b:c}</style><rect  style="x:y"/>', '<ap-style>#a{b:c}</ap-style><rect  data-ap-style="x:y"/>'],
    ['<a title="a style=&quot;q&quot; > b" style="k:v">t</a>', '<a title="a style=&quot;q&quot; > b" data-ap-style="k:v">t</a>'],
    ["<p data-style='1' STYLE='a:b'>x</p>", "<p data-style='1' data-ap-style='a:b'>x</p>"],
    ['<styled>x</styled><div>no change</div>', '<styled>x</styled><div>no change</div>'],
    ['a < b style="not a tag" > c <i style="d:e">f</i>', 'a < b style="not a tag" > c <i data-ap-style="d:e">f</i>'],
    ['<STYLE type="text/css">x</STYLE>', '<ap-style type="text/css">x</ap-style>'],
    ['<p>nothing to rename</p>', '<p>nothing to rename</p>'],
    // every way the parser reads an attribute's name: spaces around the sign, after a closing
    // quote, after a solidus, a value with no quotes, no value at all
    ["<span style = 'color:red'>s</span>", "<span data-ap-style = 'color:red'>s</span>"],
    ['<span style\n=\t"a:b">s</span>', '<span data-ap-style\n=\t"a:b">s</span>'],
    ['<b class="a"style="c:d">x</b>', '<b class="a"data-ap-style="c:d">x</b>'],
    ['<br/style="e:f">', '<br/data-ap-style="e:f">'],
    ['<i style=g:h>x</i>', '<i data-ap-style=g:h>x</i>'],
    ['<p style>x</p>', '<p data-ap-style>x</p>'],
    // and what is no attribute's name: inside a value with no quotes, inside a quoted one, in a comment
    ['<a href=/style=1 title=style=2>x</a>', '<a href=/style=1 title=style=2>x</a>'],
    ['<q data-x = "style=\'y\'" cite=\'style="z"\' style="k:v">x</q>', '<q data-x = "style=\'y\'" cite=\'style="z"\' data-ap-style="k:v">x</q>'],
    ['<!-- <i style="n:o"> --><i style="p:q">x</i>', '<!-- <i style="n:o"> --><i data-ap-style="p:q">x</i>'],
    // a tag that never ends
    ['<u style="x', '<u data-ap-style="x'],
    ['<u style', '<u data-ap-style'],
    // what the parser reads as text is an author's text, and stays as written: a textarea's, with
    // either form of the attribute; the tag's own attribute is still one
    ["<textarea><b style = 'color:red'>literal</b></textarea>", "<textarea><b style = 'color:red'>literal</b></textarea>"],
    ['<textarea style="w:1"><b style="a:b">x</b></textarea><i style="c:d">y</i>', '<textarea data-ap-style="w:1"><b style="a:b">x</b></textarea><i data-ap-style="c:d">y</i>'],
    // its end is its own closing tag, in any case, and no other
    ['<TEXTAREA><b style="a:b"></textareas><b style="c:d"></TextArea ><i style="e:f">y</i>', '<TEXTAREA><b style="a:b"></textareas><b style="c:d"></TextArea ><i data-ap-style="e:f">y</i>'],
    ['<textarea><b style="a:b">never closed', '<textarea><b style="a:b">never closed'],
    ['<plaintext><b style="a:b">x</b></plaintext><i style="c:d">y</i>', '<plaintext><b style="a:b">x</b></plaintext><i style="c:d">y</i>'],
    // a comment ends at its dashes, not at the first ">"; a CDATA section at its brackets
    ['<!-- a > <i style="n:o"> --><i style="p:q">x</i>', '<!-- a > <i style="n:o"> --><i data-ap-style="p:q">x</i>'],
    ['<!-- a > <i style="n:o"> --!><i style="p:q">x</i>', '<!-- a > <i style="n:o"> --!><i data-ap-style="p:q">x</i>'],
    ['<!--><i style="p:q">x</i>', '<!--><i data-ap-style="p:q">x</i>'],
    ['<!---><i style="p:q">x</i>', '<!---><i data-ap-style="p:q">x</i>'],
    ['<!-- never closed <i style="p:q">x</i>', '<!-- never closed <i style="p:q">x</i>'],
    ['<svg><![CDATA[ <a> <b style = "x"> ]]></svg><i style="p:q">x</i>', '<svg><![CDATA[ <a> <b style = "x"> ]]></svg><i data-ap-style="p:q">x</i>'],
    ['<!doctype html><i style="p:q">x</i>', '<!doctype html><i data-ap-style="p:q">x</i>'],
    // where the parser reads markup and this reads text, the markup is left alone: a script or a
    // title inside an svg
    ['<svg><script><b style="a:b">x</b></script></svg><i style="p:q">x</i>', '<svg><script><b style="a:b">x</b></script></svg><i data-ap-style="p:q">x</i>'],
    ['<svg><title><b style="a:b">x</b></title></svg><i style="p:q">x</i>', '<svg><title><b style="a:b">x</b></title></svg><i data-ap-style="p:q">x</i>'],
    // what the parser makes a comment of, to the first ">": "<?", and "</" before what is no letter
    ['<?x <b style="a:b">?><i style="p:q">x</i>', '<?x <b style="a:b">?><i data-ap-style="p:q">x</i>'],
    ['<?x title="a>b" style="c:d"><i style="p:q">x</i>', '<?x title="a>b" style="c:d"><i data-ap-style="p:q">x</i>'],
    ['</ b style="a:b"><i style="p:q">x</i>', '</ b style="a:b"><i data-ap-style="p:q">x</i>'],
    ['</3 style="a:b"><i style="p:q">x</i>', '</3 style="a:b"><i data-ap-style="p:q">x</i>'],
    ['</><i style="p:q">x</i>', '</><i data-ap-style="p:q">x</i>'],
    ['<? never closed <i style="p:q"', '<? never closed <i style="p:q"'],
    ['</', '</'],
    // a script's text ends where the parser ends it. After "<!--", a second "<script" opens and
    // closes inside the first, and "-->" ends that part
    ['<script><!--<script></script><b style="a:b"></script><i style="p:q">x</i>', '<script><!--<script></script><b style="a:b"></script><i data-ap-style="p:q">x</i>'],
    ['<script><!--<SCRIPT ></ScRiPt ><b style="a:b"></script><i style="p:q">x</i>', '<script><!--<SCRIPT ></ScRiPt ><b style="a:b"></script><i data-ap-style="p:q">x</i>'],
    // in any case: the second script's opening, and its closing
    ['<script><!--<SCRIPT></script><b style="a:b"></script><i style="p:q">x</i>', '<script><!--<SCRIPT></script><b style="a:b"></script><i data-ap-style="p:q">x</i>'],
    ['<script><!--<script></SCRIPT><b style="a:b"></script><i style="p:q">x</i>', '<script><!--<script></SCRIPT><b style="a:b"></script><i data-ap-style="p:q">x</i>'],
    ['<script><!--<script></script>--></script><b style="a:b">x</b>', '<script><!--<script></script>--></script><b data-ap-style="a:b">x</b>'],
    ['<script><!--<script>--></script><b style="a:b">x</b>', '<script><!--<script>--></script><b data-ap-style="a:b">x</b>'],
    ['<script><!--x</script><b style="a:b">x</b>', '<script><!--x</script><b data-ap-style="a:b">x</b>'],
    ['<script><!--<scripts></script><b style="a:b">x</b>', '<script><!--<scripts></script><b data-ap-style="a:b">x</b>'],
    ['<script><script></script><b style="a:b">x</b>', '<script><script></script><b data-ap-style="a:b">x</b>'],
    ['<script><!--></script><b style="a:b">x</b>', '<script><!--></script><b data-ap-style="a:b">x</b>'],
    ['<script><!--><script></script><b style="a:b">x</b>', '<script><!--><script></script><b data-ap-style="a:b">x</b>'],
    ['<script><!--<script><b style="a:b">never closed', '<script><!--<script><b style="a:b">never closed'],
  ];
  // every element whose content the parser reads as text
  for (const name of ['textarea', 'title', 'xmp', 'iframe', 'noembed', 'noframes', 'noscript', 'script']) {
    const held = `<${name}><b style="a:b">x</b> <i style = 'c'>y</i></${name}>`;
    cases.push([held + '<i style="e:f">z</i>', held + '<i data-ap-style="e:f">z</i>']);
  }
  const p = page({
    draw({ Element, DOMParser }) {
      for (const [given, want] of cases) {
        const el = new Element('div');
        el.markup = given;
        assert.equal(el.innerHTML, want, 'read back: ' + given);
        assert.equal(new DOMParser().parseFromString(given, 'text/html').markup, want, 'parsed: ' + given);
        const into = new Element('pre');
        into.innerHTML = given;
        assert.equal(into.markup, want, 'inserted: ' + given);
      }
      // what the insertion left under the other names is put back, and removed
      const host = new Element('pre');
      const span = new Element('span');
      span.attributes['data-ap-style'] = 'color: #333';
      const stray = new Element('ap-style');
      host.appendChild(stray);
      host.found = { '[data-ap-style]': [span], 'ap-style': [stray] };
      host.innerHTML = '<span style="color: #333">x</span><style>p{}</style>';
      assert.equal(span.style.cssText, 'color: #333');
      assert.equal(span.getAttribute('data-ap-style'), null);
      assert.deepEqual(host.children, [], 'a style element that came as markup is removed');
    },
  });
  await settle(p);
}

// 6. When Mermaid is done, or has failed, every method is the one it was.
for (const fails of [false, true]) {
  const p = page({
    fails,
    draw({ Element, Node, DOMParser }) {
      assert.notEqual(Element.prototype.setAttribute, undefined);
    },
  });
  assert.notEqual(p.Element.prototype.setAttribute, p.originals.setAttribute, 'changed while Mermaid draws');
  await settle(p);
  assert.equal(p.Element.prototype.setAttribute, p.originals.setAttribute);
  assert.equal(p.Node.prototype.insertBefore, p.originals.insertBefore);
  assert.equal(p.Node.prototype.appendChild, p.originals.appendChild);
  assert.equal(p.DOMParser.prototype.parseFromString, p.originals.parseFromString);
  assert.deepEqual(Object.getOwnPropertyDescriptor(p.Element.prototype, 'innerHTML'), p.originals.innerHTML);
  const el = new p.Element('g');
  el.setAttribute('style', 'fill: red');
  assert.equal(el.getAttribute('style'), 'fill: red', 'after Mermaid, an attribute is an attribute again');
}

// 7. A browser without constructed stylesheets still draws: the style element is kept out as
// before (the policy would refuse it), nothing is adopted, and nothing throws.
{
  const p = page({
    sheets: false,
    draw({ Element }) {
      const svg = new Element('svg', 'm3');
      const style = new Element('style');
      style.textContent = '#m3{a:b}';
      svg.appendChild(style);
    },
  });
  await settle(p);
  assert.equal(p.document.adoptedStyleSheets.length, 0);
}

console.log('sitekit_mermaid.js: ok');
