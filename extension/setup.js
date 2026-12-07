import { vi } from 'vitest';

// --- Event mock helper ---
function makeEvent() {
  const listeners = [];
  return {
    addListener: vi.fn((fn) => listeners.push(fn)),
    removeListener: vi.fn((fn) => {
      const idx = listeners.indexOf(fn);
      if (idx !== -1) listeners.splice(idx, 1);
    }),
    hasListeners: vi.fn(() => listeners.length > 0),
    _listeners: listeners,
    _fire(...args) { listeners.forEach(fn => fn(...args)); },
  };
}

// Export for tests that need to access event internals
globalThis.__makeEvent = makeEvent;

// --- Chrome API mock ---
globalThis.chrome = {
  runtime: {
    connect: vi.fn(() => ({
      onMessage: makeEvent(),
      onDisconnect: makeEvent(),
      postMessage: vi.fn(),
      name: 'popup',
    })),
    sendMessage: vi.fn(),
    getManifest: vi.fn(() => ({ version: '0.0.0-test' })),
    getURL: vi.fn((path) => `chrome-extension://test-id/${path}`),
    id: 'test-id',
    onMessage: makeEvent(),
    onConnect: makeEvent(),
    get lastError() { return chrome.runtime._lastError; },
    set lastError(v) { chrome.runtime._lastError = v; },
    _lastError: null,
  },
  tabs: {
    query: vi.fn().mockResolvedValue([]),
    get: vi.fn().mockResolvedValue({}),
    update: vi.fn().mockResolvedValue({}),
    reload: vi.fn().mockResolvedValue(undefined),
    goBack: vi.fn().mockResolvedValue(undefined),
    goForward: vi.fn().mockResolvedValue(undefined),
    create: vi.fn().mockResolvedValue({}),
    move: vi.fn().mockResolvedValue({}),
    remove: vi.fn().mockResolvedValue(undefined),
    sendMessage: vi.fn(),
    captureVisibleTab: vi.fn().mockResolvedValue('data:image/jpeg;base64,AAAA'),
    onActivated: makeEvent(),
    onRemoved: makeEvent(),
    onUpdated: makeEvent(),
  },
  scripting: {
    executeScript: vi.fn().mockResolvedValue([{ result: {} }]),
  },
  windows: {
    update: vi.fn().mockResolvedValue({}),
    create: vi.fn().mockResolvedValue({ id: 900 }),
    onRemoved: makeEvent(),
  },
  // Agent approval is off by default here so tests of everything else do
  // not have to answer a prompt; the approval tests turn it on.
  storage: {
    local: {
      _data: { askBeforeConnect: false },
      get: vi.fn(async () => ({ ...chrome.storage.local._data })),
      set: vi.fn(async (v) => { Object.assign(chrome.storage.local._data, v); }),
    },
    session: {
      _data: {},
      get: vi.fn(async () => ({ ...chrome.storage.session._data })),
      set: vi.fn(async (v) => { Object.assign(chrome.storage.session._data, v); }),
    },
  },
  debugger: {
    attach: vi.fn().mockResolvedValue(undefined),
    detach: vi.fn().mockResolvedValue(undefined),
    sendCommand: vi.fn(),
    onEvent: makeEvent(),
    onDetach: makeEvent(),
  },
  alarms: {
    create: vi.fn(),
    clear: vi.fn(),
    onAlarm: makeEvent(),
  },
  action: {
    setBadgeText: vi.fn(),
    setBadgeBackgroundColor: vi.fn(),
    setIcon: vi.fn(),
  },
};

// --- MockWebSocket ---
class MockWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSING = 2;
  static CLOSED = 3;
  static instances = [];

  constructor(url) {
    this.url = url;
    this.readyState = MockWebSocket.CONNECTING;
    this.onopen = null;
    this.onmessage = null;
    this.onclose = null;
    this.onerror = null;
    this.send = vi.fn();
    this.close = vi.fn(() => {
      this.readyState = MockWebSocket.CLOSED;
      if (this.onclose) this.onclose();
    });
    MockWebSocket.instances.push(this);
  }

  _open() {
    this.readyState = MockWebSocket.OPEN;
    if (this.onopen) this.onopen();
  }

  _receive(data) {
    if (this.onmessage) this.onmessage({ data: JSON.stringify(data) });
  }

  _error() {
    if (this.onerror) this.onerror(new Event('error'));
  }
}
globalThis.WebSocket = MockWebSocket;
globalThis.MockWebSocket = MockWebSocket;

// --- CSS.escape polyfill ---
if (typeof CSS === 'undefined') globalThis.CSS = {};
if (!CSS.escape) {
  CSS.escape = (s) => String(s).replace(/([^\w-])/g, '\\$1');
}

// --- Window dimensions ---
Object.defineProperty(window, 'innerWidth', { value: 1280, writable: true, configurable: true });
Object.defineProperty(window, 'innerHeight', { value: 800, writable: true, configurable: true });
Object.defineProperty(window, 'devicePixelRatio', { value: 2, writable: true, configurable: true });
Object.defineProperty(window, 'scrollX', { value: 0, writable: true, configurable: true });
Object.defineProperty(window, 'scrollY', { value: 0, writable: true, configurable: true });

// --- Mock scrollBy ---
window.scrollBy = vi.fn();

// jsdom doesn't implement window.matchMedia — popup.js calls it at load
// time to set the action icon for the current colour-scheme.  Return a
// minimal MediaQueryList stub: never matches (dark=false) and addEventListener
// is a no-op so the change listener registers without throwing.
if (typeof window.matchMedia !== 'function') {
  window.matchMedia = vi.fn((query) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
    dispatchEvent: vi.fn(),
  }));
}

// --- jsdom polyfills ---
// jsdom 26 doesn't implement innerText (returns undefined)
if (typeof HTMLElement.prototype.innerText === 'undefined') {
  Object.defineProperty(HTMLElement.prototype, 'innerText', {
    get() { return this.textContent; },
    set(v) { this.textContent = v; },
    configurable: true,
  });
}

// jsdom doesn't implement document.execCommand
if (typeof document.execCommand !== 'function') {
  document.execCommand = vi.fn().mockReturnValue(true);
}

// jsdom has no layout engine — offsetParent is always null, which makes
// resolveVisible() treat every element as hidden and throw.
// Polyfill: connected elements return their parentElement (truthy ≠ null);
// disconnected elements or those with inline display:none stay null.
Object.defineProperty(HTMLElement.prototype, 'offsetParent', {
  get() {
    if (!this.isConnected) return null;
    // Walk up checking for inline display:none (same as browser behaviour)
    let node = this;
    while (node && node !== document.documentElement) {
      if (node.style && node.style.display === 'none') return null;
      node = node.parentElement;
    }
    return this.parentElement;
  },
  configurable: true,
});

// jsdom doesn't implement PointerEvent — content.js click() dispatches the
// full pointer+mouse sequence a real click produces. PointerEvent extends
// MouseEvent in the spec, so a thin subclass is a faithful polyfill.
if (typeof globalThis.PointerEvent === 'undefined') {
  globalThis.PointerEvent = class PointerEvent extends MouseEvent {
    constructor(type, params = {}) {
      super(type, params);
      this.pointerId = params.pointerId ?? 0;
      this.pointerType = params.pointerType ?? '';
      this.isPrimary = params.isPrimary ?? false;
    }
  };
  if (typeof window !== 'undefined') window.PointerEvent = globalThis.PointerEvent;
}
