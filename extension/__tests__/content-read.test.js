import { describe, it, expect, beforeAll, beforeEach } from 'vitest';
import fs from 'fs';
import path from 'path';
import vm from 'vm';

// Read tools that replace execute_js snippets (bd epic turboweb-ai5):
// page_capabilities status/layout fields, find_text / extract_text
// regex/context/hidden/paging, read_form, extract_table.

let api;

beforeAll(() => {
  chrome.runtime.onMessage.addListener.mockImplementation(() => {});
  const filePath = path.resolve(__dirname, '../content.js');
  let code = fs.readFileSync(filePath, 'utf8');
  const fns = ['sel', 'pageCapabilities', 'findText', 'extractText', 'readForm'].join(', ');
  code = code.replace(/\}\)\(\);?\s*$/, `globalThis.__contentAPI = { ${fns} };\n})();`);
  new vm.Script(code, { filename: filePath }).runInThisContext();
  api = globalThis.__contentAPI;
});

function rect(el, { x = 0, y = 0, width = 100, height = 20 } = {}) {
  el.getBoundingClientRect = () => ({
    x, y, width, height, top: y, left: x, right: x + width, bottom: y + height,
  });
}

function rectAll(root = document.body) {
  let yy = 0;
  root.querySelectorAll('*').forEach((el) => { rect(el, { y: yy, width: 200 }); yy += 20; });
}

beforeEach(() => {
  document.body.innerHTML = '';
  document.head.innerHTML = '';
  window.scrollX = 0;
  window.scrollY = 0;
});

describe('pageCapabilities status fields', () => {
  it('reports url, title, readyState, text length and iframes', () => {
    document.title = 'Probe page';
    document.body.innerHTML = '<p>Hello there</p><iframe id="f1" src="about:blank" name="inner"></iframe>';
    const r = api.pageCapabilities({});
    expect(r.url).toBe(location.href);
    expect(r.title).toBe('Probe page');
    expect(r.readyState).toBe(document.readyState);
    expect(r.visibilityState).toBeDefined();
    expect(typeof r.hasFocus).toBe('boolean');
    expect(r.bodyTextLength).toBe(document.body.textContent.length);
    expect(r.iframes_count).toBe(1);
    expect(r.iframes[0]).toMatchObject({ selector: '#f1', src: 'about:blank', name: 'inner' });
    expect(r.textHead).toBeUndefined();
  });

  it('returns textHead only when asked, capped at N chars', () => {
    document.body.innerHTML = '<p>abcdefghij</p>';
    expect(api.pageCapabilities({ textHead: 4 }).textHead).toBe('abcd');
  });

  it('lists meta http-equiv tags', () => {
    document.head.innerHTML = '<meta http-equiv="refresh" content="5;url=/next">';
    const r = api.pageCapabilities({});
    expect(r.meta_http_equiv).toEqual([{ httpEquiv: 'refresh', content: '5;url=/next' }]);
  });

  it('reports layout metrics and the outermost elements past the right edge', () => {
    document.body.innerHTML =
      '<div id="ok">fits</div>' +
      '<div id="wide"><span id="inner">inside wide</span></div>' +
      '<img id="pic">';
    const de = document.documentElement;
    Object.defineProperty(de, 'clientWidth', { value: 1000, configurable: true });
    Object.defineProperty(de, 'scrollWidth', { value: 1400, configurable: true });
    rect(document.getElementById('ok'), { width: 500 });
    rect(document.getElementById('wide'), { width: 1400 });
    rect(document.getElementById('inner'), { width: 1300 });
    rect(document.getElementById('pic'), { x: 900, width: 200 });
    try {
      const { layout } = api.pageCapabilities({});
      expect(layout.clientWidth).toBe(1000);
      expect(layout.scrollWidth).toBe(1400);
      expect(layout.overflowX).toBe(true);
      // #inner is inside #wide, which already overflows: only the root counts.
      expect(layout.offenders.map((o) => o.selector)).toEqual(['#wide', '#pic']);
      expect(layout.offenders[0]).toMatchObject({ tag: 'div', right: 1400, overflowBy: 400 });
    } finally {
      delete de.clientWidth;
      delete de.scrollWidth;
    }
  });
});

describe('findText regex, scope, hidden text and context', () => {
  it('matches a regex and reports the matched text', () => {
    document.body.innerHTML = '<p>Part W675822AS1M5 in stock</p><p>Part X1</p>';
    rectAll();
    const r = api.findText({ query: 'W\\d+AS\\w+', regex: true });
    expect(r.found).toBe(1);
    expect(r.results[0].match).toBe('W675822AS1M5');
  });

  it('treats the query literally without regex', () => {
    document.body.innerHTML = '<p>a.c</p><p>abc</p>';
    rectAll();
    expect(api.findText({ query: 'a.c' }).found).toBe(1);
  });

  it('rejects an invalid regex with a clear error', () => {
    document.body.innerHTML = '<p>x</p>';
    expect(() => api.findText({ query: '(', regex: true })).toThrow(/Invalid regex/);
  });

  it('limits the search to a selector scope', () => {
    document.body.innerHTML = '<p>match</p><section id="s"><p>match</p></section>';
    rectAll();
    const r = api.findText({ query: 'match', selector: '#s' });
    expect(r.found).toBe(1);
    expect(r.results[0].selector).toContain('s');
  });

  it('skips hidden text unless includeHidden', () => {
    document.body.innerHTML = '<div style="display:none"><span style="display:none">secret tab</span></div>';
    rectAll();
    expect(api.findText({ query: 'secret' }).found).toBe(0);
    const r = api.findText({ query: 'secret', includeHidden: true });
    expect(r.found).toBe(1);
    expect(r.results[0].hidden).toBe(true);
    expect(r.results[0].text).toBe('secret tab');
  });

  it('never matches script or style contents', () => {
    document.body.innerHTML = '<script>var needle = 1;</script><style>.needle{}</style><p>hay</p>';
    rectAll();
    expect(api.findText({ query: 'needle', includeHidden: true }).found).toBe(0);
  });

  it('returns characters of context around each hit across elements', () => {
    document.body.innerHTML = '<div>Minimum order: <b>500 times</b> per year, lead time 4 weeks</div>';
    const r = api.findText({ query: '500 times', context: 10 });
    expect(r.mode).toBe('context');
    expect(r.found).toBe(1);
    expect(r.hits[0].match).toBe('500 times');
    expect(r.hits[0].context).toBe('um order: 500 times per year,');
  });

  it('returns surrounding lines with contextLines', () => {
    // innerText is polyfilled as textContent in jsdom, so use includeHidden,
    // whose walker emits one line per text node.
    document.body.innerHTML = '<p>Header</p><p>Stock:</p><p>1,234</p><p>Factory Lead</p><p>8 weeks</p>';
    const r = api.findText({ query: 'stock:', contextLines: 1, includeHidden: true });
    expect(r.hits).toEqual([{ line: 2, match: 'Stock:', context: 'Header\nStock:\n1,234' }]);
  });

  it('finds every regex hit in context mode up to max', () => {
    document.body.innerHTML = '<p>id=1 id=22 id=333</p>';
    const r = api.findText({ query: 'id=\\d+', regex: true, context: 0, contextLines: 0 });
    expect(r.mode).toBeUndefined(); // element mode without context
    const c = api.findText({ query: 'id=\\d+', regex: true, context: 1, max: 2 });
    expect(c.hits.map((h) => h.match)).toEqual(['id=1', 'id=22']);
  });
});

describe('extractText text format, hidden text and paging', () => {
  it('returns the scope as one plain string', () => {
    document.body.innerHTML = '<p>One</p><section id="s"><p>Two</p></section>';
    const r = api.extractText({ format: 'text', selector: '#s' });
    expect(r.format).toBe('text');
    expect(r.text).toBe('Two');
    expect(r.truncated).toBe(false);
    expect(r.nextOffset).toBeUndefined();
  });

  it('pages long text with offset and maxChars', () => {
    document.body.innerHTML = '<p>abcdefghij</p>';
    const a = api.extractText({ format: 'text', maxChars: 4 });
    expect(a).toMatchObject({ text: 'abcd', totalLength: 10, truncated: true, nextOffset: 4 });
    const b = api.extractText({ format: 'text', maxChars: 4, offset: a.nextOffset });
    expect(b).toMatchObject({ text: 'efgh', offset: 4, nextOffset: 8 });
    const c = api.extractText({ format: 'text', maxChars: 4, offset: 8 });
    expect(c).toMatchObject({ text: 'ij', truncated: false });
  });

  it('includes hidden text in text format when asked', () => {
    document.body.innerHTML = '<p>shown</p><div style="display:none">tab two</div><script>x()</script>';
    const r = api.extractText({ format: 'text', includeHidden: true });
    expect(r.text).toBe('shown\ntab two');
  });

  it('rejects region with format text and unknown formats', () => {
    expect(() => api.extractText({ format: 'text', region: { rx: 0, ry: 0, rw: 1, rh: 1 } })).toThrow(/region/);
    expect(() => api.extractText({ format: 'html' })).toThrow(/format/);
  });

  it('includes hidden blocks, flagged, with includeHidden', () => {
    document.body.innerHTML = '<div id="a">Visible</div><div id="b" style="display:none">Hidden</div>';
    rect(document.getElementById('a'));
    rect(document.getElementById('b'), { width: 0, height: 0 });
    expect(api.extractText({}).count).toBe(1);
    const r = api.extractText({ includeHidden: true });
    expect(r.blocks.map((b) => [b.text, !!b.hidden])).toEqual([['Visible', false], ['Hidden', true]]);
  });

  it('pages blocks with offset and reports nextOffset', () => {
    document.body.innerHTML = '<div>A</div><div>B</div><div>C</div>';
    rectAll();
    const a = api.extractText({ max: 2 });
    expect(a.blocks.map((b) => b.text)).toEqual(['A', 'B']);
    expect(a).toMatchObject({ truncated: true, nextOffset: 2 });
    const b = api.extractText({ max: 2, offset: 2 });
    expect(b.blocks.map((x) => x.text)).toEqual(['C']);
    expect(b.truncated).toBeUndefined();
  });
});

describe('readForm', () => {
  const FORM =
    '<form id="orderForm" action="/quote" method="POST">' +
    '  <label for="qty">Quantity</label><input id="qty" name="qty" value="5" required>' +
    '  <input type="hidden" name="csrf" value="tok">' +
    '  <input type="password" name="pw" value="hunter2">' +
    '  <select name="country"><option value="pl">Poland</option><option value="cn" selected>China</option></select>' +
    '  <fieldset><legend>Surface finish</legend>' +
    '    <input type="radio" id="r1" name="finish" value="hasl"><label for="r1">HASL</label>' +
    '    <input type="radio" id="r2" name="finish" value="enig" checked><label for="r2">ENIG</label>' +
    '  </fieldset>' +
    '  <input type="checkbox" id="c1" name="opts" value="a" checked><label for="c1">Opt A</label>' +
    '  <input type="checkbox" id="c2" name="opts" value="b"><label for="c2">Opt B</label>' +
    '  <input name="note" value="hello world" disabled>' +
    '  <input type="email" name="email" value="not-an-email">' +
    '  <input type="submit" value="Go">' +
    '  <span class="field-validation-error">Email is invalid</span>' +
    '</form>';

  it('reads fields with values, labels, checked state and select text', () => {
    document.body.innerHTML = FORM;
    rectAll();
    const r = api.readForm({});
    expect(r.form).toMatchObject({ action: '/quote', method: 'post', id: 'orderForm', selector: '#orderForm' });
    const by = (n) => r.fields.filter((f) => f.name === n);
    expect(by('qty')[0]).toMatchObject({ type: 'text', value: '5', label: 'Quantity', required: true, visible: true });
    expect(by('csrf')).toEqual([]); // hidden skipped by default
    expect(by('country')[0]).toMatchObject({ value: 'cn', selectedText: 'China' });
    expect(by('country')[0].options).toEqual([{ value: 'pl', text: 'Poland' }, { value: 'cn', text: 'China', selected: true }]);
    expect(by('finish').map((f) => f.checked)).toEqual([false, true]);
    expect(by('note')[0].disabled).toBe(true);
    expect(r.fields.some((f) => f.type === 'submit')).toBe(false);
  });

  it('never returns password values', () => {
    document.body.innerHTML = FORM;
    rectAll();
    const r = api.readForm({ serialize: true });
    const pw = r.fields.find((f) => f.name === 'pw');
    expect(pw).toMatchObject({ value: '', valueRedacted: true });
    expect(JSON.stringify(r)).not.toContain('hunter2');
  });

  it('groups radios and checkboxes with labels and the picked values', () => {
    document.body.innerHTML = FORM;
    rectAll();
    const { groups } = api.readForm({});
    const finish = groups.find((g) => g.name === 'finish');
    expect(finish).toMatchObject({ type: 'radio', label: 'Surface finish', value: 'enig' });
    expect(finish.options).toEqual([
      { value: 'hasl', label: 'HASL', checked: false },
      { value: 'enig', label: 'ENIG', checked: true },
    ]);
    expect(groups.find((g) => g.name === 'opts').value).toEqual(['a']);
  });

  it('serializes like the form would submit', () => {
    document.body.innerHTML = FORM;
    rectAll();
    const r = api.readForm({ serialize: true });
    expect(r.pairs).toEqual([
      ['qty', '5'], ['csrf', 'tok'], ['pw', '[redacted]'], ['country', 'cn'],
      ['finish', 'enig'], ['opts', 'a'], ['email', 'not-an-email'],
    ]);
    expect(r.serialized).toBe('qty=5&csrf=tok&pw=%5Bredacted%5D&country=cn&finish=enig&opts=a&email=not-an-email');
  });

  it('includes hidden inputs in fields when asked', () => {
    document.body.innerHTML = FORM;
    rectAll();
    const csrf = api.readForm({ includeHidden: true }).fields.find((f) => f.name === 'csrf');
    expect(csrf).toMatchObject({ type: 'hidden', value: 'tok', visible: false });
  });

  it('reports invalid fields and visible error messages', () => {
    document.body.innerHTML = FORM + '<div role="alert">Please fix the errors</div>';
    rectAll();
    const r = api.readForm({});
    const email = r.fields.find((f) => f.name === 'email');
    expect(email.invalid).toBe(true);
    expect(email.validationMessage).toBeTruthy();
    expect(r.errors.map((e) => e.text)).toEqual(['Email is invalid', 'Please fix the errors']);
  });

  it('visibleOnly drops fields the user cannot see but keeps label-visible radios', () => {
    document.body.innerHTML =
      '<form><input id="a" name="a"><input id="b" name="b">' +
      '<input type="radio" id="r" name="r" value="1"><label id="rl" for="r">One</label></form>';
    rectAll();
    rect(document.getElementById('b'), { width: 0, height: 0 });
    rect(document.getElementById('r'), { width: 0, height: 0 });
    const r = api.readForm({ visibleOnly: true });
    expect(r.fields.map((f) => f.name)).toEqual(['a', 'r']);
    expect(r.skippedInvisible).toBe(1);
  });

  it('accepts a non-form container and includes form= associated controls', () => {
    document.body.innerHTML =
      '<div id="panel"><input name="x" value="1"></div>' +
      '<form id="f"><input name="in" value="2"></form><input name="outside" form="f" value="3">';
    rectAll();
    expect(api.readForm({ selector: '#panel' }).fields.map((f) => f.name)).toEqual(['x']);
    expect(api.readForm({ selector: '#f', serialize: true }).pairs).toEqual([['in', '2'], ['outside', '3']]);
  });

  it('throws when the selector matches nothing', () => {
    expect(() => api.readForm({ selector: '#nope' })).toThrow(/Form not found/);
  });
});
