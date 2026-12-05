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
  code += '\nglobalThis.__bgNetAPI = { dispatch, FRAME_LOCAL_ACTIONS, dialogShimMain };';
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

describe('handle_dialogs via CDP', () => {
  function cdpOk() {
    chrome.debugger.sendCommand.mockImplementation((_t, _m, _p, cb) => { if (cb) cb({}); });
  }
  const opened = (tabId, params) => chrome.debugger.onEvent._fire({ tabId }, 'Page.javascriptDialogOpening', params);
  const answers = () => chrome.debugger.sendCommand.mock.calls.filter(c => c[1] === 'Page.handleJavaScriptDialog');

  it('record: logs, acknowledges alerts, cancels confirm and prompt', async () => {
    cdpOk();
    const r = await api.dispatch('handle_dialogs', { tabId: 21, mode: 'record' });
    expect(r).toMatchObject({ tabId: 21, mode: 'record', via: 'cdp', dialogs: [] });
    expect(chrome.debugger.sendCommand.mock.calls.some(c => c[1] === 'Page.enable')).toBe(true);

    opened(21, { type: 'alert', message: 'Please choose a quantity', url: 'https://pcb/x' });
    opened(21, { type: 'confirm', message: 'Delete order?' });
    opened(21, { type: 'prompt', message: 'Name?', defaultPrompt: 'x' });
    expect(answers().map(c => c[2])).toEqual([{ accept: true }, { accept: false }, { accept: false }]);

    const log = await api.dispatch('handle_dialogs', { tabId: 21, clear: true });
    expect(log.dialogs.map(d => [d.type, d.message, d.handled])).toEqual([
      ['alert', 'Please choose a quantity', 'accepted'],
      ['confirm', 'Delete order?', 'dismissed'],
      ['prompt', 'Name?', 'dismissed'],
    ]);
    expect(log.cleared).toBe(3);
    expect((await api.dispatch('handle_dialogs', { tabId: 21 })).dialogs).toEqual([]);
  });

  it('accept answers prompts with promptText; off stops handling', async () => {
    cdpOk();
    await api.dispatch('handle_dialogs', { tabId: 22, mode: 'accept', promptText: '42' });
    opened(22, { type: 'prompt', message: 'How many?', defaultPrompt: '1' });
    expect(answers().at(-1)[2]).toEqual({ accept: true, promptText: '42' });

    await api.dispatch('handle_dialogs', { tabId: 22, mode: 'off' });
    const before = answers().length;
    opened(22, { type: 'alert', message: 'left for the human' });
    expect(answers().length).toBe(before);
  });

  it('ignores dialogs on tabs it was not asked to handle', async () => {
    cdpOk();
    opened(999, { type: 'alert', message: 'x' });
    expect(answers()).toHaveLength(0);
  });

  it('rejects an unknown mode', async () => {
    await expect(api.dispatch('handle_dialogs', { tabId: 23, mode: 'maybe' })).rejects.toThrow(/mode must be/);
  });
});

describe('handle_dialogs via the page backend', () => {
  it('falls back to the bundled MAIN-world function when the debugger cannot attach', async () => {
    chrome.debugger.attach.mockRejectedValue(new Error('Cannot attach to this target'));
    chrome.scripting.executeScript.mockResolvedValue([
      { frameId: 0, result: { mode: 'record', log: [] } },
    ]);
    const r = await api.dispatch('handle_dialogs', { tabId: 31, mode: 'record' });
    expect(r.via).toBe('page');
    const call = chrome.scripting.executeScript.mock.calls[0][0];
    expect(call.world).toBe('MAIN');
    expect(call.func).toBe(api.dialogShimMain);
    expect(call.args).toEqual(['record', null]);
    expect(call.target).toEqual({ tabId: 31, allFrames: true });

    // Reading drains the frames' logs into the background log.
    chrome.scripting.executeScript.mockResolvedValue([
      { frameId: 0, result: { mode: 'record', log: [{ type: 'alert', message: 'top' }] } },
      { frameId: 4, result: { mode: 'record', log: [{ type: 'confirm', message: 'framed' }] } },
    ]);
    const log = await api.dispatch('handle_dialogs', { tabId: 31 });
    expect(chrome.scripting.executeScript.mock.calls.at(-1)[0].args).toEqual([null, null]);
    expect(log.dialogs).toEqual([{ type: 'alert', message: 'top' }, { type: 'confirm', message: 'framed', frameId: 4 }]);
  });

  it('re-applies the mode after a navigation', async () => {
    chrome.debugger.attach.mockRejectedValue(new Error('no'));
    chrome.scripting.executeScript.mockResolvedValue([{ frameId: 0, result: { mode: 'dismiss', log: [] } }]);
    await api.dispatch('handle_dialogs', { tabId: 32, mode: 'dismiss' });
    chrome.scripting.executeScript.mockClear();
    chrome.tabs.onUpdated._fire(32, { status: 'complete' });
    expect(chrome.scripting.executeScript).toHaveBeenCalledTimes(1);
    expect(chrome.scripting.executeScript.mock.calls[0][0].args).toEqual(['dismiss', null]);
  });
});

describe('dialogShimMain (runs in the page MAIN world)', () => {
  it('wraps, logs, answers per mode, and restores on off', () => {
    const native = { alert: window.alert, confirm: window.confirm, prompt: window.prompt };
    api.dialogShimMain('record', null);
    expect(window.alert('hi')).toBeUndefined();
    expect(window.confirm('sure?')).toBe(false);
    expect(window.prompt('name?', 'd')).toBeNull();
    let r = api.dialogShimMain(null);
    expect(r.mode).toBe('record');
    expect(r.log.map(e => [e.type, e.message, e.handled])).toEqual([
      ['alert', 'hi', 'accepted'], ['confirm', 'sure?', 'dismissed'], ['prompt', 'name?', 'dismissed'],
    ]);
    expect(api.dialogShimMain(null).log).toEqual([]); // drained

    api.dialogShimMain('accept', 'yes');
    expect(window.confirm('ok?')).toBe(true);
    expect(window.prompt('q', 'dflt')).toBe('yes');
    api.dialogShimMain('accept', null);
    expect(window.prompt('q', 'dflt')).toBe('dflt');
    r = api.dialogShimMain('dismiss', null);
    expect(r.log.at(-1)).toMatchObject({ type: 'prompt', response: 'dflt' });
    expect(window.confirm('ok?')).toBe(false);

    api.dialogShimMain('off', null);
    expect(window.alert).toBe(native.alert);
    expect(window.confirm).toBe(native.confirm);
    expect(window.prompt).toBe(native.prompt);
  });
});
