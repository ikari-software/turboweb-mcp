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
  const fns = ['sel', 'pageCapabilities'].join(', ');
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
