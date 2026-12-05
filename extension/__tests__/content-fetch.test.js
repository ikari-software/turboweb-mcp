import { describe, it, expect, vi, beforeAll, beforeEach, afterEach } from 'vitest';
import fs from 'fs';
import path from 'path';
import vm from 'vm';

// page_fetch (turboweb-ai5.2): same-session HTTP from the content script.
// fetch is mocked; the tests check request construction (form serialization,
// overrides, query strings) and response shaping (caps, json, base64, select).

let api;
let realFetch;

beforeAll(() => {
  chrome.runtime.onMessage.addListener.mockImplementation(() => {});
  const filePath = path.resolve(__dirname, '../content.js');
  let code = fs.readFileSync(filePath, 'utf8');
  const fns = [
    'pageFetch', 'serializeFormPairs', 'applyFormOverrides', 'encodePairs',
    'selectFromHTML', 'bytesToBase64',
  ].join(', ');
  code = code.replace(/\}\)\(\);?\s*$/, `globalThis.__contentFetchAPI = { ${fns} };\n})();`);
  new vm.Script(code, { filename: filePath }).runInThisContext();
  api = globalThis.__contentFetchAPI;
  realFetch = globalThis.fetch;
});

beforeEach(() => {
  document.body.innerHTML = '';
  globalThis.fetch = vi.fn();
});

afterEach(() => {
  globalThis.fetch = realFetch;
});

function respond(body, { status = 200, headers = { 'content-type': 'text/plain' } } = {}) {
  globalThis.fetch.mockResolvedValue(new Response(body, { status, headers }));
}

describe('serializeFormPairs', () => {
  it('serializes a form like $.serialize(): checked boxes only, no files, every selected option', () => {
    document.body.innerHTML = `
      <form id="f">
        <input name="qty" value="5">
        <input name="layers" type="radio" value="2">
        <input name="layers" type="radio" value="4" checked>
        <input name="gold" type="checkbox" value="Yes">
        <input name="off" value="x" disabled>
        <input name="upload" type="file">
        <select name="color" multiple><option value="r" selected>R</option><option value="g" selected>G</option><option value="b">B</option></select>
        <textarea name="note">hi</textarea>
        <button name="go" value="1">Go</button>
      </form>`;
    const pairs = api.serializeFormPairs(document.getElementById('f'));
    expect(pairs).toEqual([['qty', '5'], ['layers', '4'], ['color', 'r'], ['color', 'g'], ['note', 'hi']]);
  });

  it('walks a non-form container the same way', () => {
    document.body.innerHTML = `
      <div id="c">
        <input name="a" value="1">
        <input name="b" type="checkbox">
        <input name="c" type="checkbox" checked>
        <input type="submit" name="s" value="x">
        <select name="d"><option value="x">X</option><option value="y" selected>Y</option></select>
      </div>`;
    expect(api.serializeFormPairs(document.getElementById('c'))).toEqual([['a', '1'], ['c', 'on'], ['d', 'y']]);
  });
});

describe('applyFormOverrides', () => {
  it('replaces in place, deletes on null, appends new names, expands arrays', () => {
    const pairs = [['a', '1'], ['b', '2'], ['b', '3'], ['c', '4']];
    const out = api.applyFormOverrides(pairs, { b: 'X', c: null, d: ['p', 'q'] });
    expect(out).toEqual([['a', '1'], ['b', 'X'], ['d', 'p'], ['d', 'q']]);
  });

  it('urlencodes like a form submission', () => {
    expect(api.encodePairs([['a b', 'c&d'], ['e', 'f g']])).toBe('a+b=c%26d&e=f+g');
  });
});

describe('pageFetch', () => {
  it('POSTs formFrom with overrides to the form action when no url is given', async () => {
    document.body.innerHTML = `
      <form id="orderForm" action="/Quote/GetDeliveryDays/" method="post">
        <input name="qty" value="5"><input name="layers" value="2"><input name="drop" value="z">
      </form>`;
    respond('{"days":7}', { headers: { 'content-type': 'application/json' } });
    const r = await api.pageFetch({
      formFrom: { selector: '#orderForm', overrides: { qty: 10, drop: null } },
      responseType: 'json',
    });
    const [url, init] = globalThis.fetch.mock.calls[0];
    expect(url).toBe(new URL('/Quote/GetDeliveryDays/', location.href).href);
    expect(init.method).toBe('POST');
    expect(init.body).toBe('qty=10&layers=2');
    expect(init.headers['Content-Type']).toMatch(/x-www-form-urlencoded/);
    expect(init.credentials).toBe('include');
    expect(r.status).toBe(200);
    expect(r.json).toEqual({ days: 7 });
  });

  it('puts form pairs in the query string for GET', async () => {
    respond('ok');
    await api.pageFetch({ url: '/search?x=1', method: 'GET', form: { q: 'a b', pg: 2 } });
    const [url, init] = globalThis.fetch.mock.calls[0];
    expect(url).toMatch(/\/search\?x=1&q=a\+b&pg=2$/);
    expect(init.body).toBeUndefined();
  });

  it('refuses two body sources and a GET body', async () => {
    await expect(api.pageFetch({ url: '/x', body: 'a', form: { b: 1 } })).rejects.toThrow(/only one of/);
    await expect(api.pageFetch({ url: '/x', method: 'GET', body: 'a' })).rejects.toThrow(/cannot carry a body/);
  });

  it('passes headers and raw body through, keeps a caller content-type', async () => {
    respond('ok');
    await api.pageFetch({ url: '/api', method: 'post', body: '{"a":1}', headers: { 'content-type': 'application/json' }, credentials: 'omit' });
    const [, init] = globalThis.fetch.mock.calls[0];
    expect(init.method).toBe('POST');
    expect(init.body).toBe('{"a":1}');
    expect(init.headers).toEqual({ 'content-type': 'application/json' });
    expect(init.credentials).toBe('omit');
  });

  it('caps the body at maxBytes and flags truncation', async () => {
    respond('0123456789');
    const r = await api.pageFetch({ url: '/big', maxBytes: 4 });
    expect(r.body).toBe('0123');
    expect(r.size).toBe(4);
    expect(r.truncated).toBe(true);
  });

  it('returns base64 for binary bodies', async () => {
    globalThis.fetch.mockResolvedValue(new Response(new Uint8Array([0, 255, 37, 80]), { headers: { 'content-type': 'application/pdf' } }));
    const r = await api.pageFetch({ url: '/a.pdf', responseType: 'base64' });
    expect(r.base64).toBe(Buffer.from([0, 255, 37, 80]).toString('base64'));
    expect(r.contentType).toBe('application/pdf');
  });

  it('headers mode skips the body', async () => {
    respond('body', { headers: { 'content-length': '4', 'content-type': 'text/plain' } });
    const r = await api.pageFetch({ url: '/x', responseType: 'headers' });
    expect(r.headers['content-length']).toBe('4');
    expect(r.body).toBeUndefined();
  });

  it('reports invalid json without losing the text', async () => {
    respond('<html>login</html>');
    const r = await api.pageFetch({ url: '/x', responseType: 'json' });
    expect(r.jsonError).toBeTruthy();
    expect(r.body).toContain('login');
  });

  it('select parses HTML and resolves links against the response url', async () => {
    respond('<table><tr><td><a href="File:A.pdf">A</a></td></tr><tr><td><a href="/wiki/File:B.pdf" class="x">B</a></td></tr></table>',
      { headers: { 'content-type': 'text/html' } });
    const r = await api.pageFetch({ url: '/index.php/Mainboard_Versions', select: { selector: 'a[href*="File:"]', attrs: ['href'] } });
    expect(r.body).toBeUndefined();
    expect(r.selected.count).toBe(2);
    expect(r.selected.items[1]).toEqual({ tag: 'a', text: 'B', attrs: { href: new URL('/wiki/File:B.pdf', location.href).href } });
  });

  it('wraps network failures with a CORS hint for cross-origin urls', async () => {
    globalThis.fetch.mockRejectedValue(new TypeError('Failed to fetch'));
    await expect(api.pageFetch({ url: 'https://other.example/x' })).rejects.toThrow(/CORS/);
  });

  it('times out a hung request', async () => {
    globalThis.fetch.mockImplementation(() => new Promise(() => {}));
    await expect(api.pageFetch({ url: '/slow', timeoutMs: 20 })).rejects.toThrow(/timed out/);
  });

  it('batch: items inherit defaults, failures are per item', async () => {
    globalThis.fetch.mockImplementation(async (url) => {
      if (url.endsWith('/bad')) throw new TypeError('nope');
      return new Response('r:' + new URL(url).pathname);
    });
    const r = await api.pageFetch({
      method: 'GET', credentials: 'same-origin', concurrency: 2,
      requests: [{ url: '/a' }, { url: '/bad' }, { url: '/c', credentials: 'omit' }],
    });
    expect(r.count).toBe(3);
    expect(r.failed).toBe(1);
    expect(r.results.map(x => x.index)).toEqual([0, 1, 2]);
    expect(r.results[0].body).toBe('r:/a');
    expect(r.results[1].error).toMatch(/nope/);
    const creds = globalThis.fetch.mock.calls.map(c => c[1].credentials);
    expect(creds.sort()).toEqual(['omit', 'same-origin', 'same-origin']);
  });

  it('batch delayMs spaces request starts', async () => {
    const starts = [];
    globalThis.fetch.mockImplementation(async () => { starts.push(Date.now()); return new Response('x'); });
    await api.pageFetch({ delayMs: 30, requests: [{ url: '/a' }, { url: '/b' }, { url: '/c' }] });
    expect(starts[1] - starts[0]).toBeGreaterThanOrEqual(25);
    expect(starts[2] - starts[1]).toBeGreaterThanOrEqual(25);
  });
});
