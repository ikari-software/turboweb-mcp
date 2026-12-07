import { describe, it, expect, beforeAll, beforeEach } from 'vitest';
import fs from 'fs';
import path from 'path';
import vm from 'vm';

// fill_input on <select>: option by value or visible text, input+change
// events, optional blur (turboweb-ai5.11).

let api;

beforeAll(() => {
  chrome.runtime.onMessage.addListener.mockImplementation(() => {});
  const filePath = path.resolve(__dirname, '../content.js');
  let code = fs.readFileSync(filePath, 'utf8');
  code = code.replace(/\}\)\(\);?\s*$/, 'globalThis.__fillAPI = { fillInput };\n})();');
  new vm.Script(code, { filename: filePath }).runInThisContext();
  api = globalThis.__fillAPI;
});

const COUNTRY = `
  <select id="c">
    <option value="">-- choose --</option>
    <option value="PL">Polska</option>
    <option value="37">Chiny / China</option>
    <option value="DE">Niemcy</option>
  </select>`;

function record(el, types) {
  const seen = [];
  for (const t of types) el.addEventListener(t, () => seen.push(t));
  return seen;
}

beforeEach(() => {
  document.body.innerHTML = COUNTRY;
});

describe('fill_input on <select>', () => {
  it('matches option value first and fires input then change', () => {
    const el = document.getElementById('c');
    const seen = record(el, ['input', 'change', 'blur']);
    const out = api.fillInput({ selector: '#c', value: 'PL' });
    expect(out).toMatchObject({ filled: true, value: 'PL', selectedText: 'Polska', matchedBy: 'value' });
    expect(seen).toEqual(['input', 'change']);
  });

  it('falls back to the visible text when no option has that value', () => {
    const out = api.fillInput({ selector: '#c', value: 'niemcy' });
    expect(out).toMatchObject({ filled: true, value: 'DE', matchedBy: 'text' });
  });

  it('picks by optionText, exact first then substring, ignoring case', () => {
    expect(api.fillInput({ selector: '#c', optionText: 'china' })).toMatchObject({ value: '37', matchedBy: 'optionText' });
    expect(api.fillInput({ selector: '#c', optionText: 'POLSKA' }).value).toBe('PL');
  });

  it('picks by optionRegex', () => {
    const out = api.fillInput({ selector: '#c', optionRegex: '/chiny|china/i' });
    expect(out).toMatchObject({ value: '37', selectedText: 'Chiny / China', matchedBy: 'optionRegex' });
  });

  it('lists the options when nothing matches', () => {
    expect(() => api.fillInput({ selector: '#c', optionText: 'Japan' }))
      .toThrow(/no option matches optionText "Japan".*"PL"="Polska"/);
  });

  it('selects by index so options sharing a value are told apart', () => {
    document.body.innerHTML = '<select id="d"><option value="x">One</option><option value="x">Two</option></select>';
    const out = api.fillInput({ selector: '#d', optionText: 'two' });
    expect(document.getElementById('d').selectedIndex).toBe(1);
    expect(out.selectedText).toBe('Two');
  });

  it('blurs on request', () => {
    const el = document.getElementById('c');
    const seen = record(el, ['input', 'change', 'blur', 'focusout']);
    api.fillInput({ selector: '#c', optionText: 'Polska', blur: true });
    expect(seen).toEqual(['input', 'change', 'blur', 'focusout']);
    expect(document.activeElement).not.toBe(el);
  });

  it('needs value, optionText or optionRegex', () => {
    expect(() => api.fillInput({ selector: '#c' })).toThrow('needs value, optionText or optionRegex');
  });
});

describe('fill_input on text fields', () => {
  it('blurs on request after input and change', () => {
    document.body.innerHTML = '<input id="q">';
    const el = document.getElementById('q');
    const seen = record(el, ['input', 'change', 'blur']);
    const out = api.fillInput({ selector: '#q', value: '3', blur: true });
    expect(out.filled).toBe(true);
    expect(seen).toEqual(['input', 'change', 'blur']);
  });

  it('refuses optionText on a non-select and a missing value', () => {
    document.body.innerHTML = '<input id="q">';
    expect(() => api.fillInput({ selector: '#q', optionText: 'x' })).toThrow('apply to <select> only');
    expect(() => api.fillInput({ selector: '#q' })).toThrow('value is required');
  });
});
