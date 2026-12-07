import { describe, it, expect, beforeAll, beforeEach, afterEach, vi } from 'vitest';
import fs from 'fs';
import path from 'path';
import vm from 'vm';

// wait_for's per-poll check (turboweb-ai5.5). The background owns the loop;
// these tests cover one evaluation of each condition.

let api;

beforeAll(() => {
  chrome.runtime.onMessage.addListener.mockImplementation(() => {});
  const filePath = path.resolve(__dirname, '../content.js');
  let code = fs.readFileSync(filePath, 'utf8');
  code = code.replace(/\}\)\(\);?\s*$/, 'globalThis.__contentWaitAPI = { waitCheck, parseWaitRegex };\n})();');
  new vm.Script(code, { filename: filePath }).runInThisContext();
  api = globalThis.__contentWaitAPI;
});

// jsdom has no layout: give an element a box so it counts as visible.
function show(el, { width = 50, height = 20 } = {}) {
  el.getBoundingClientRect = () => ({ x: 1, y: 2, width, height, top: 2, left: 1, right: 1 + width, bottom: 2 + height });
  el.checkVisibility = () => width > 0 || height > 0;
}
function hide(el) {
  el.getBoundingClientRect = () => ({ x: 0, y: 0, width: 0, height: 0, top: 0, left: 0, right: 0, bottom: 0 });
  el.checkVisibility = () => false;
}

beforeEach(() => { document.body.innerHTML = ''; });
afterEach(() => { vi.restoreAllMocks(); });

describe('waitCheck selector states', () => {
  it('visible (default) needs a shown match and reports the element', () => {
    document.body.innerHTML = '<div id="a">Ready</div>';
    const a = document.getElementById('a');
    hide(a);
    expect(api.waitCheck({ selector: '#a' }).met).toBe(false);
    show(a);
    const r = api.waitCheck({ selector: '#a' });
    expect(r.met).toBe(true);
    expect(r.selector).toMatchObject({ state: 'visible', count: 1, visible: 1 });
    expect(r.element).toMatchObject({ tag: 'div', selector: '#a', text: 'Ready', x: 1, y: 2 });
  });

  it('attached / detached', () => {
    expect(api.waitCheck({ selector: '.row', state: 'attached' }).met).toBe(false);
    expect(api.waitCheck({ selector: '.row', state: 'detached' }).met).toBe(true);
    document.body.innerHTML = '<p class="row"></p>';
    hide(document.querySelector('.row'));
    expect(api.waitCheck({ selector: '.row', state: 'attached' }).met).toBe(true);
    expect(api.waitCheck({ selector: '.row', state: 'detached' }).met).toBe(false);
  });

  it('hidden: met when the spinner is hidden or gone', () => {
    document.body.innerHTML = '<div id="dvLoading">…</div>';
    const s = document.getElementById('dvLoading');
    show(s);
    expect(api.waitCheck({ selector: '#dvLoading', state: 'hidden' }).met).toBe(false);
    hide(s);
    expect(api.waitCheck({ selector: '#dvLoading', state: 'hidden' }).met).toBe(true);
    s.remove();
    expect(api.waitCheck({ selector: '#dvLoading', state: 'hidden' }).met).toBe(true);
  });

  it('text narrows the selector to matching elements', () => {
    document.body.innerHTML = '<table><tr class="r"><td>KSA0M211</td></tr><tr class="r"><td>other</td></tr></table>';
    document.querySelectorAll('.r').forEach(show);
    const r = api.waitCheck({ selector: '.r', text: 'KSA0M211' });
    expect(r.met).toBe(true);
    expect(r.selector.count).toBe(1);
    expect(api.waitCheck({ selector: '.r', textRegex: '/ksa0m9/i' }).met).toBe(false);
  });

  it('bad selector or regex is invalid, not merely unmet', () => {
    expect(api.waitCheck({ selector: 'div[' }).invalid).toMatch(/selector/);
    expect(api.waitCheck({ textRegex: '(' }).invalid).toMatch(/textRegex/);
    expect(api.waitCheck({ selector: 'a', state: 'gone' }).invalid).toMatch(/state/);
  });
});

describe('waitCheck page text, readyState, network idle', () => {
  it('text alone searches the page', () => {
    document.body.innerHTML = '<p>Order total: 12.50</p>';
    expect(api.waitCheck({ text: 'total' }).text.met).toBe(true);
    expect(api.waitCheck({ textRegex: '/TOTAL: \\d+/i' }).met).toBe(true);
    expect(api.waitCheck({ text: 'missing' }).met).toBe(false);
  });

  it('readyState is a minimum', () => {
    // jsdom documents are complete by the time tests run.
    expect(api.waitCheck({ readyState: 'interactive' })).toMatchObject({ met: true, readyState: { current: 'complete', met: true } });
    expect(api.waitCheck({ readyState: 'nope' }).invalid).toBeTruthy();
  });

  it('network idle counts from the later of the last finished request and the wait start', () => {
    const origin = performance.timeOrigin;
    vi.spyOn(performance, 'now').mockReturnValue(10000);
    vi.spyOn(performance, 'getEntriesByType').mockImplementation((t) => (t === 'resource' ? [{ responseEnd: 9800 }] : []));
    // Last request ended 200 ms ago.
    expect(api.waitCheck({ networkIdleMs: 500, since: 0 }).network).toEqual({ idleForMs: 200, met: false });
    expect(api.waitCheck({ networkIdleMs: 150, since: 0 }).met).toBe(true);
    // The wait started 100 ms ago: idle time cannot predate it.
    expect(api.waitCheck({ networkIdleMs: 150, since: origin + 9900 }).network).toEqual({ idleForMs: 100, met: false });
  });

  it('all conditions must hold together', () => {
    document.body.innerHTML = '<div id="x">done</div>';
    show(document.getElementById('x'));
    expect(api.waitCheck({ selector: '#x', readyState: 'complete' }).met).toBe(true);
    expect(api.waitCheck({ selector: '#x', text: 'not here' }).met).toBe(false);
  });
});

describe('parseWaitRegex', () => {
  it('accepts /pattern/flags and bare patterns', () => {
    expect(api.parseWaitRegex('/abc/i').test('ABC')).toBe(true);
    expect(api.parseWaitRegex('a/b').test('xa/by')).toBe(true);
  });
});
