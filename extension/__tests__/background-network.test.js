import { describe, it, expect, vi, beforeAll, beforeEach } from 'vitest';
import fs from 'fs';
import path from 'path';
import vm from 'vm';

// Background-side wiring for the execute_js replacements of epic
// turboweb-ai5: page_fetch, wait_for and handle_dialogs.

let api;

beforeAll(() => {
  globalThis.fetch = vi.fn();
  const filePath = path.resolve(__dirname, '../background.js');
  let code = fs.readFileSync(filePath, 'utf8');
  code += '\nglobalThis.__bgNetAPI = { dispatch, FRAME_LOCAL_ACTIONS };';
  new vm.Script(code, { filename: filePath }).runInThisContext();
  api = globalThis.__bgNetAPI;
});

beforeEach(() => {
  chrome.tabs.query.mockReset().mockResolvedValue([]);
  chrome.tabs.get.mockReset().mockResolvedValue({});
  chrome.tabs.sendMessage.mockReset();
  chrome.scripting.executeScript.mockReset().mockResolvedValue([{ result: {} }]);
  chrome.debugger.attach.mockReset().mockResolvedValue(undefined);
  chrome.debugger.sendCommand.mockReset();
  chrome.runtime._lastError = null;
});

// Route content-script messages to `reply(msg)`; ping always succeeds.
function contentReplies(reply) {
  const seen = [];
  chrome.tabs.sendMessage.mockImplementation((_id, msg, _opts, cb) => {
    if (msg.action === 'ping') { if (cb) cb({ ok: true }); return; }
    seen.push(msg);
    if (cb) cb(reply(msg));
  });
  return seen;
}

describe('page_fetch dispatch', () => {
  it('forwards only the data fields to the content script', async () => {
    const seen = contentReplies(() => ({ status: 200, body: 'ok' }));
    const r = await api.dispatch('page_fetch', {
      tabId: 4, url: '/x', method: 'POST', form: { a: 1 }, credentials: 'include',
      responseType: 'text', _intent: 'narration', _client: { name: 'x' },
    });
    expect(r).toEqual({ status: 200, body: 'ok' });
    expect(seen[0].action).toBe('page_fetch');
    expect(seen[0].params).toEqual({ url: '/x', method: 'POST', form: { a: 1 }, credentials: 'include', responseType: 'text' });
  });

  it('is frame-local, so a frame param routes into the iframe', () => {
    expect(api.FRAME_LOCAL_ACTIONS.has('page_fetch')).toBe(true);
  });
});

describe('wait_for loop', () => {
  it('returns as soon as the content check is met', async () => {
    chrome.tabs.get.mockResolvedValue({ id: 1, url: 'https://shop/x' });
    const seen = contentReplies(() => ({ met: true, selector: { count: 1 } }));
    const r = await api.dispatch('wait_for', { tabId: 1, selector: '#done', pollMs: 50 });
    expect(r).toMatchObject({ met: true, polls: 1, url: 'https://shop/x', selector: { count: 1 } });
    expect(seen[0].action).toBe('wait_check');
    expect(seen[0].params).toMatchObject({ selector: '#done' });
    expect(typeof seen[0].params.since).toBe('number');
  });

  it('follows the url across a navigation without touching the content script', async () => {
    const urls = ['https://a/cart', 'https://a/cart', 'https://a/checkout/1'];
    chrome.tabs.get.mockImplementation(async () => ({ id: 1, url: urls.shift() ?? 'https://a/checkout/1' }));
    const seen = contentReplies(() => ({ met: true }));
    const r = await api.dispatch('wait_for', { tabId: 1, urlRegex: '/checkout/', pollMs: 50 });
    expect(r).toMatchObject({ met: true, polls: 3, urlMatched: true });
    expect(seen).toHaveLength(0);
  });

  it('treats a failed poll (page navigating) as not met and keeps going', async () => {
    chrome.tabs.get.mockResolvedValue({ id: 1, url: 'https://a/' });
    let n = 0;
    contentReplies(() => (++n === 1 ? { error: 'Receiving end does not exist' } : { met: true }));
    const r = await api.dispatch('wait_for', { tabId: 1, text: 'Saved', pollMs: 50 });
    expect(r.met).toBe(true);
    expect(r.polls).toBe(2);
  });

  it('stops at once on an invalid selector', async () => {
    chrome.tabs.get.mockResolvedValue({ id: 1, url: 'https://a/' });
    contentReplies(() => ({ invalid: 'selector: bad' }));
    await expect(api.dispatch('wait_for', { tabId: 1, selector: 'div[', timeoutMs: 5000 })).rejects.toThrow(/selector: bad/);
  });

  it('reports a timeout as met:false with the last status', async () => {
    chrome.tabs.get.mockResolvedValue({ id: 1, url: 'https://a/' });
    contentReplies(() => ({ met: false, network: { idleForMs: 10, met: false } }));
    const r = await api.dispatch('wait_for', { tabId: 1, networkIdleMs: 500, timeoutMs: 120, pollMs: 50 });
    expect(r).toMatchObject({ met: false, timedOut: true, network: { met: false } });
    expect(r.elapsedMs).toBeGreaterThanOrEqual(120);
  });

  it('refuses an empty condition set and a bad urlRegex', async () => {
    await expect(api.dispatch('wait_for', { tabId: 1, state: 'visible' })).rejects.toThrow(/at least one condition/);
    await expect(api.dispatch('wait_for', { tabId: 1, urlRegex: '(' })).rejects.toThrow(/urlRegex/);
  });

  it('wait_check is frame-local', () => {
    expect(api.FRAME_LOCAL_ACTIONS.has('wait_check')).toBe(true);
  });
});
