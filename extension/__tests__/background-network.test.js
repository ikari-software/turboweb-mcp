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
  code += '\nglobalThis.__bgNetAPI = { dispatch, FRAME_LOCAL_ACTIONS, dialogShimMain, dialogState, setWs: (w) => { ws = w; } };';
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

// --- handle_dialogs / turboweb-ntb ------------------------------------------
// Each test uses its own tab id: dialog state is per tab and module-level.

function cdpOk() {
  chrome.debugger.sendCommand.mockImplementation((_t, _m, _p, cb) => { if (cb) cb({}); });
}
const opened = (tabId, params) => chrome.debugger.onEvent._fire({ tabId }, 'Page.javascriptDialogOpening', params);
const answers = () => chrome.debugger.sendCommand.mock.calls.filter(c => c[1] === 'Page.handleJavaScriptDialog');

describe('handle_dialogs: armed modes (cdp)', () => {
  it('record: logs, acknowledges alerts, cancels confirm and prompt', async () => {
    cdpOk();
    const r = await api.dispatch('handle_dialogs', { tabId: 21, mode: 'record' });
    expect(r).toMatchObject({ tabId: 21, mode: 'record', via: 'cdp', dialogs: [], pending: null });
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

  it('accept answers prompts with promptText', async () => {
    cdpOk();
    await api.dispatch('handle_dialogs', { tabId: 22, mode: 'accept', promptText: '42' });
    opened(22, { type: 'prompt', message: 'How many?', defaultPrompt: '1' });
    expect(answers().at(-1)[2]).toEqual({ accept: true, promptText: '42' });
  });

  it('rejects an unknown mode or respond', async () => {
    await expect(api.dispatch('handle_dialogs', { tabId: 23, mode: 'maybe' })).rejects.toThrow(/mode must be/);
    await expect(api.dispatch('handle_dialogs', { tabId: 23, respond: 'yes' })).rejects.toThrow(/respond must be/);
  });
});

describe('dialogs announce themselves without arming (cdp)', () => {
  it('any tab-scoped call starts observation', async () => {
    cdpOk();
    contentReplies(() => ({ ok: true }));
    await api.dispatch('query_elements', { tabId: 40, selector: 'a' });
    await vi.waitFor(() => expect(api.dialogState.get(40)?.via).toBe('cdp'));
    expect(chrome.debugger.sendCommand.mock.calls.some(c => c[0].tabId === 40 && c[1] === 'Page.enable')).toBe(true);
  });

  it('an unarmed dialog stays open, fails the call in flight and refuses the next one', async () => {
    cdpOk();
    const sent = [];
    api.setWs({ send: (m) => sent.push(JSON.parse(m)) });
    // The click never answers: the page is frozen by the dialog it opened.
    chrome.tabs.sendMessage.mockImplementation((_id, msg, _opts, cb) => {
      if (msg.action === 'ping') { if (cb) cb({ ok: true }); }
    });
    await api.dispatch('handle_dialogs', { tabId: 41 }); // read-only: arms observation only
    const click = api.dispatch('click', { tabId: 41, selector: '#del' });
    await new Promise(r => setTimeout(r, 10));
    opened(41, { type: 'confirm', message: 'Delete this row?', url: 'https://app/rows' });

    await expect(click).rejects.toThrow(/blocked by a native dialog: confirm\("Delete this row\?"\).*handle_dialogs/);
    expect(answers()).toHaveLength(0); // nobody answered on the agent's behalf
    await expect(api.dispatch('get_html', { tabId: 41 })).rejects.toThrow(/What to do: respond with handle_dialogs/);

    // The daemon was told, so it can refuse before sending.
    expect(sent.at(-1)).toMatchObject({ type: 'dialog', tabId: 41, open: true, dialog: { type: 'confirm', message: 'Delete this row?' } });

    const state = await api.dispatch('handle_dialogs', { tabId: 41 });
    expect(state).toMatchObject({ mode: 'unarmed', pending: { type: 'confirm', message: 'Delete this row?' } });
    expect(state.dialogs.at(-1).handled).toBe('pending');
    api.setWs(null);
  });

  it('respond answers an already-open dialog without arming a mode', async () => {
    cdpOk();
    const sent = [];
    api.setWs({ send: (m) => sent.push(JSON.parse(m)) });
    await api.dispatch('handle_dialogs', { tabId: 42 });
    opened(42, { type: 'prompt', message: 'Quantity?', defaultPrompt: '1' });
    const r = await api.dispatch('handle_dialogs', { tabId: 42, respond: 'accept', promptText: '5' });
    expect(answers().at(-1)[2]).toEqual({ accept: true, promptText: '5' });
    expect(r).toMatchObject({ mode: 'unarmed', pending: null, answered: { type: 'prompt', handled: 'accepted', response: '5' } });
    expect(sent.at(-1)).toMatchObject({ type: 'dialog', tabId: 42, open: false });
    contentReplies(() => ({ html: '<p>' }));
    await expect(api.dispatch('get_html', { tabId: 42 })).resolves.toEqual({ html: '<p>' });
    api.setWs(null);
  });

  it('setting a mode answers the open dialog by that mode; off leaves it open', async () => {
    cdpOk();
    await api.dispatch('handle_dialogs', { tabId: 43 });
    opened(43, { type: 'confirm', message: 'Leave?' });
    let r = await api.dispatch('handle_dialogs', { tabId: 43, mode: 'off' });
    expect(r.pending).toMatchObject({ type: 'confirm' });
    expect(answers()).toHaveLength(0);
    r = await api.dispatch('handle_dialogs', { tabId: 43, mode: 'dismiss' });
    expect(answers().at(-1)[2]).toEqual({ accept: false });
    expect(r.pending).toBeNull();
    // Armed now: the next dialog is answered as it opens.
    opened(43, { type: 'confirm', message: 'Again?' });
    expect(answers().at(-1)[2]).toEqual({ accept: false });
  });

  it('a dialog answered in the browser clears the block', async () => {
    cdpOk();
    await api.dispatch('handle_dialogs', { tabId: 44 });
    opened(44, { type: 'alert', message: 'Saved' });
    chrome.debugger.onEvent._fire({ tabId: 44 }, 'Page.javascriptDialogClosed', { result: true });
    const r = await api.dispatch('handle_dialogs', { tabId: 44 });
    expect(r.pending).toBeNull();
    expect(r.dialogs.at(-1).handled).toBe('accepted in the browser');
  });

  it('respond with nothing open says so', async () => {
    cdpOk();
    const r = await api.dispatch('handle_dialogs', { tabId: 45, respond: 'dismiss' });
    expect(r.note).toMatch(/No dialog is open/);
  });

  it('auto-dismisses an unanswered dialog after autoDismissMs', async () => {
    cdpOk();
    await api.dispatch('handle_dialogs', { tabId: 46, autoDismissMs: 5000 });
    vi.useFakeTimers();
    try {
      opened(46, { type: 'confirm', message: 'Stuck?' });
      expect(api.dialogState.get(46).pending.autoDismissAt - api.dialogState.get(46).pending.openedAt).toBe(5000);
      vi.advanceTimersByTime(5001);
    } finally {
      vi.useRealTimers();
    }
    expect(answers().at(-1)[2]).toEqual({ accept: false });
    const st = api.dialogState.get(46);
    expect(st.pending).toBeNull();
    expect(st.log.at(-1).handled).toMatch(/auto-dismissed after 5s/);
    await api.dispatch('handle_dialogs', { tabId: 46, autoDismissMs: 180000 }); // restore default
  });

  it('autoDismissMs is clamped to at least 5s', async () => {
    cdpOk();
    const r = await api.dispatch('handle_dialogs', { tabId: 47, autoDismissMs: 1 });
    expect(r.autoDismissMs).toBe(5000);
    await api.dispatch('handle_dialogs', { tabId: 47, autoDismissMs: 180000 });
  });

  it('tab management stays usable while a tab is blocked', async () => {
    cdpOk();
    await api.dispatch('handle_dialogs', { tabId: 48 });
    opened(48, { type: 'alert', message: 'x' });
    chrome.tabs.query.mockResolvedValue([]);
    await expect(api.dispatch('list_tabs', {})).resolves.toEqual([]);
    await api.dispatch('handle_dialogs', { tabId: 48, respond: 'dismiss' });
  });
});

describe('dialogs via the page backend (no debugger)', () => {
  it('installs the bundled shim passively in unarmed mode', async () => {
    chrome.debugger.attach.mockRejectedValue(new Error('Cannot attach to this target'));
    chrome.scripting.executeScript.mockResolvedValue([{ frameId: 0, result: { mode: 'unarmed', log: [] } }]);
    contentReplies(() => ({ ok: true }));
    await api.dispatch('query_elements', { tabId: 50, selector: 'a' });
    await vi.waitFor(() => expect(api.dialogState.get(50)?.via).toBe('page'));
    const call = chrome.scripting.executeScript.mock.calls[0][0];
    expect(call.world).toBe('MAIN');
    expect(call.func).toBe(api.dialogShimMain);
    expect(call.args).toEqual(['unarmed', null, true]); // on for the call in flight
    expect(call.target).toEqual({ tabId: 50, allFrames: true });
  });

  it('a newly armed handler reads deferred dialogs from the shim log', async () => {
    chrome.debugger.attach.mockRejectedValue(new Error('Cannot attach to this target'));
    chrome.scripting.executeScript.mockResolvedValue([{ frameId: 0, result: { mode: 'unarmed', log: [] } }]);
    await api.dispatch('handle_dialogs', { tabId: 51 });
    chrome.scripting.executeScript.mockResolvedValue([
      { frameId: 0, result: { mode: 'record', log: [{ type: 'confirm', message: 'Sure?', handled: 'dismissed', deferred: true }] } },
      { frameId: 4, result: { mode: 'record', log: [{ type: 'alert', message: 'framed', handled: 'accepted' }] } },
    ]);
    const r = await api.dispatch('handle_dialogs', { tabId: 51, mode: 'accept' });
    // handle_dialogs is no page call: the shim stores the mode but leaves dialogs native.
    expect(chrome.scripting.executeScript.mock.calls.at(-1)[0].args).toEqual(['accept', null, false]);
    expect(r).toMatchObject({ via: 'page', mode: 'accept', pending: null });
    expect(r.dialogs).toEqual([
      { type: 'confirm', message: 'Sure?', handled: 'dismissed', deferred: true },
      { type: 'alert', message: 'framed', handled: 'accepted', frameId: 4 },
    ]);
    const resp = await api.dispatch('handle_dialogs', { tabId: 51, respond: 'accept' });
    expect(resp.note).toMatch(/answered as they open/);
  });

  it('re-applies the mode after a navigation during an agent call, not otherwise', async () => {
    chrome.debugger.attach.mockRejectedValue(new Error('no'));
    chrome.scripting.executeScript.mockResolvedValue([{ frameId: 0, result: { mode: 'dismiss', log: [] } }]);
    await api.dispatch('handle_dialogs', { tabId: 52, mode: 'dismiss' });
    chrome.scripting.executeScript.mockClear();
    chrome.tabs.onUpdated._fire(52, { status: 'complete' });
    expect(chrome.scripting.executeScript).not.toHaveBeenCalled(); // the human's navigation: natives

    contentReplies(() => ({ ok: true }));
    await api.dispatch('query_elements', { tabId: 52, selector: 'a' }); // grace still running after it
    chrome.scripting.executeScript.mockClear();
    chrome.tabs.onUpdated._fire(52, { status: 'complete' });
    expect(chrome.scripting.executeScript).toHaveBeenCalledTimes(1);
    expect(chrome.scripting.executeScript.mock.calls[0][0].args).toEqual(['dismiss', null, true]);
  });

  it('intercepts only while an agent call runs, then hands dialogs back to the human', async () => {
    chrome.debugger.attach.mockRejectedValue(new Error('no'));
    chrome.scripting.executeScript.mockResolvedValue([{ frameId: 0, result: { mode: 'unarmed', log: [] } }]);
    await api.dispatch('handle_dialogs', { tabId: 53 });
    expect(chrome.scripting.executeScript.mock.calls[0][0].args).toEqual(['unarmed', null, false]);
    expect(api.dialogState.get(53).shimActive).toBe(false);

    contentReplies(() => ({ ok: true }));
    const args = () => chrome.scripting.executeScript.mock.calls.map(c => c[0].args);
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      chrome.scripting.executeScript.mockClear();
      await api.dispatch('query_elements', { tabId: 53, selector: 'a' });
      expect(args()).toEqual([['unarmed', null, true]]); // switched on before the call ran
      await api.dispatch('query_elements', { tabId: 53, selector: 'b' });
      expect(args()).toHaveLength(1); // still on: no second round trip
      vi.advanceTimersByTime(1999);
      expect(args()).toHaveLength(1);
      vi.advanceTimersByTime(2);
      expect(args()).toEqual([['unarmed', null, true], ['unarmed', null, false]]); // natives back
    } finally {
      vi.useRealTimers();
    }
    await vi.waitFor(() => expect(api.dialogState.get(53).shimActive).toBe(false));
  });

  it('keeps intercepting while overlapping calls are in flight', async () => {
    chrome.debugger.attach.mockRejectedValue(new Error('no'));
    chrome.scripting.executeScript.mockResolvedValue([{ frameId: 0, result: { mode: 'unarmed', log: [] } }]);
    await api.dispatch('handle_dialogs', { tabId: 54 });
    let finishSlow;
    chrome.tabs.sendMessage.mockImplementation((_id, msg, _opts, cb) => {
      if (msg.action === 'ping') { if (cb) cb({ ok: true }); return; }
      if (msg.params?.selector === 'slow') { finishSlow = () => cb({ ok: true }); return; }
      if (cb) cb({ ok: true });
    });
    const slow = api.dispatch('query_elements', { tabId: 54, selector: 'slow' });
    await vi.waitFor(() => expect(finishSlow).toBeTypeOf('function'));
    await api.dispatch('query_elements', { tabId: 54, selector: 'fast' });
    const st = api.dialogState.get(54);
    expect(st.inflight).toBe(1);
    expect(st.graceTimer).toBeNull(); // the slow call is still running: no countdown yet
    finishSlow();
    await slow;
    expect(st.inflight).toBe(0);
    expect(st.graceTimer).not.toBeNull();
  });
});

describe('dialogShimMain (runs in the page MAIN world)', () => {
  it('unarmed: logs and answers at once (deferred), never blocks', () => {
    api.dialogShimMain('unarmed', null, true);
    expect(window.alert('hi')).toBeUndefined();
    expect(window.confirm('sure?')).toBe(false);
    expect(window.prompt('name?', 'd')).toBeNull();
    const r = api.dialogShimMain(null);
    expect(r.mode).toBe('unarmed');
    expect(r.log.map(e => [e.type, e.handled, e.deferred])).toEqual([
      ['alert', 'accepted', true], ['confirm', 'dismissed', true], ['prompt', 'dismissed', true],
    ]);
    api.dialogShimMain('off', null);
  });

  it('wraps, logs, answers per mode, and restores on off', () => {
    const native = { alert: window.alert, confirm: window.confirm, prompt: window.prompt };
    api.dialogShimMain('record', null, true);
    expect(window.confirm('sure?')).toBe(false);
    let r = api.dialogShimMain(null);
    expect(r.log.map(e => [e.type, e.message, e.handled, e.deferred])).toEqual([['confirm', 'sure?', 'dismissed', undefined]]);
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

  it('inactive (no agent call in flight): dialogs stay native and the mode is kept', () => {
    const native = { alert: window.alert, confirm: window.confirm, prompt: window.prompt };
    let r = api.dialogShimMain('dismiss', null, false);
    expect(r).toMatchObject({ mode: 'dismiss', active: false });
    expect(window.confirm).toBe(native.confirm);

    r = api.dialogShimMain(null, null, true); // a call starts: the stored mode applies
    expect(r.active).toBe(true);
    expect(window.confirm).not.toBe(native.confirm);
    expect(window.confirm('go?')).toBe(false);

    r = api.dialogShimMain(null, null, false); // it ended: the human's again
    expect(window.alert).toBe(native.alert);
    expect(window.confirm).toBe(native.confirm);
    expect(window.prompt).toBe(native.prompt);
    expect(r.log.map(e => [e.type, e.handled])).toEqual([['confirm', 'dismissed']]);

    // Reading the log (no mode, no active) changes nothing.
    api.dialogShimMain(null);
    expect(window.confirm).toBe(native.confirm);
    api.dialogShimMain('off', null, false);
  });
});
