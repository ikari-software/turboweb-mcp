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
