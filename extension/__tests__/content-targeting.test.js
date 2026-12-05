import { describe, it, expect, beforeAll, beforeEach } from 'vitest';
import fs from 'fs';
import path from 'path';
import vm from 'vm';

// Shared element targeting (turboweb-ai5.1): text/textRegex, visibleOnly,
// nth and within, used by click, type_text, fill_input and query_elements.

let api;

beforeAll(() => {
  chrome.runtime.onMessage.addListener.mockImplementation(() => {});
  const filePath = path.resolve(__dirname, '../content.js');
  let code = fs.readFileSync(filePath, 'utf8');
  const fns = [
    'resolveElement', 'findTargets', 'clickElement', 'typeText', 'fillInput', 'queryElements',
  ].join(', ');
  code = code.replace(/\}\)\(\);?\s*$/, `globalThis.__targetingAPI = { ${fns} };\n})();`);
  new vm.Script(code, { filename: filePath }).runInThisContext();
  api = globalThis.__targetingAPI;
});

beforeEach(() => {
  document.body.innerHTML = '';
});

const CART = `
  <table id="cart">
    <tr id="r1"><td>KSA0M211 Switch</td><td><input id="q1" name="qty"></td><td><button id="b1">Buy</button></td></tr>
    <tr id="r2"><td>200-SSQ12501SD Header</td><td><input id="q2" name="qty"></td><td><button id="b2">Buy</button></td></tr>
    <tr id="r3"><td>Hidden row 200-SSQ</td><td style="display:none"><input id="q3" name="qty"></td></tr>
  </table>`;

describe('resolveElement', () => {
  it('matches by text substring, case-insensitively, choosing the innermost element', () => {
    document.body.innerHTML = '<div><p>Intro</p><button id="get"><span id="lbl">Get  Datasheet</span></button></div>';
    expect(api.resolveElement({ text: 'get datasheet' }).el.id).toBe('lbl');
    expect(api.resolveElement({ selector: 'button', text: 'GET DATASHEET' }).el.id).toBe('get');
  });

  it('matches by textRegex, bare or as a /source/flags literal', () => {
    document.body.innerHTML = '<a id="a1" href="/x">Overview</a><a id="a2" href="/y">FG484 Pinout</a>';
    expect(api.resolveElement({ selector: 'a', textRegex: '/pinout|fg484/i' }).el.id).toBe('a2');
    expect(api.resolveElement({ selector: 'a', textRegex: '^Over' }).el.id).toBe('a1');
    expect(() => api.resolveElement({ selector: 'a', textRegex: '^over' })).toThrow('nothing matched');
  });

  it('reports a bad regex clearly instead of evaluating anything', () => {
    document.body.innerHTML = '<a>x</a>';
    expect(() => api.resolveElement({ selector: 'a', textRegex: '(' })).toThrow('not a valid regular expression');
  });

  it('picks the nth match and explains an out-of-range nth', () => {
    document.body.innerHTML = '<button id="x1">Buy</button><button id="x2">Buy</button>';
    expect(api.resolveElement({ selector: 'button', text: 'buy', nth: 1 }).el.id).toBe('x2');
    expect(() => api.resolveElement({ selector: 'button', text: 'buy', nth: 2 })).toThrow(/out of range: 2 element/);
    expect(api.resolveElement({ selector: 'button', nth: 1 }).el.id).toBe('x2');
  });

  it('skips hidden matches by default and reaches them with visibleOnly:false', () => {
    document.body.innerHTML = '<button id="h" style="display:none">Save</button><button id="v">Save</button>';
    const r = api.resolveElement({ selector: 'button', text: 'save' });
    expect(r.el.id).toBe('v');
    expect(r.hiddenSkipped).toBe(1);
    expect(api.resolveElement({ selector: 'button', text: 'save', visibleOnly: false }).el.id).toBe('h');
    document.getElementById('v').remove();
    expect(() => api.resolveElement({ selector: 'button', text: 'save' })).toThrow(/all are hidden.*visibleOnly:false/);
  });

  it('scopes to the nearest container whose text matches (within)', () => {
    document.body.innerHTML = CART;
    const r = api.resolveElement({ selector: 'input', within: { selector: 'tr', text: '200-SSQ12501SD' } });
    expect(r.el.id).toBe('q2');
    expect(api.resolveElement({ selector: 'button', within: { selector: 'tr', textRegex: '/ksa0m211/i' } }).el.id).toBe('b1');
    expect(() => api.resolveElement({ selector: 'input', within: { selector: 'tr', text: 'nope' } }))
      .toThrow('no container matched');
  });

  it('uses the innermost container so an enclosing row does not leak siblings in', () => {
    document.body.innerHTML = `
      <table><tr id="outer"><td>
        <table>
          <tr><td>Alpha</td><td><input id="ia"></td></tr>
          <tr><td>Beta</td><td><input id="ib"></td></tr>
        </table>
      </td></tr></table>`;
    const res = api.findTargets({ selector: 'input', within: { selector: 'tr', text: 'beta' } });
    expect(res.matches.map((e) => e.id)).toEqual(['ib']);
  });

  it('names form fields by their label, not by their option text', () => {
    document.body.innerHTML = `
      <label for="c">Country</label><select id="c"><option>Poland</option><option>China</option></select>
      <input id="e" placeholder="Email address">`;
    expect(api.resolveElement({ selector: 'select,input', text: 'country' }).el.id).toBe('c');
    expect(api.resolveElement({ selector: 'select,input', text: 'email' }).el.id).toBe('e');
    expect(() => api.resolveElement({ selector: 'select', text: 'china' })).toThrow('nothing matched');
  });

  it('keeps the plain-selector path and its messages unchanged', () => {
    expect(() => api.resolveElement({ selector: '#nope' })).toThrow('Element not found: #nope');
    expect(() => api.resolveElement({})).toThrow('Provide selector, text, textRegex or within');
  });
});

describe('tools using the shared resolver', () => {
  it('click by text clicks the button and reports how many matched', () => {
    document.body.innerHTML = CART;
    let clicked = null;
    document.getElementById('b2').addEventListener('click', () => { clicked = 'b2'; });
    const out = api.clickElement({ selector: 'button', within: { selector: 'tr', text: '200-SSQ12501SD' } });
    expect(clicked).toBe('b2');
    expect(out.clicked).toBeTruthy();
  });

  it('click with text and no selector clicks the element holding the text', () => {
    document.body.innerHTML = '<button id="ok">Odrzuć wszystkie</button>';
    let hits = 0;
    document.getElementById('ok').addEventListener('click', () => { hits++; });
    api.clickElement({ text: 'odrzuć wszystkie' });
    expect(hits).toBe(1);
  });

  it('fill_input finds the input in the row containing some text', () => {
    document.body.innerHTML = CART;
    const out = api.fillInput({ within: { selector: 'tr', text: '200-SSQ12501SD' }, value: '3' });
    expect(out.filled).toBe(true);
    expect(document.getElementById('q2').value).toBe('3');
    expect(document.getElementById('q1').value).toBe('');
  });

  it('fill_input picks a field by its label', () => {
    document.body.innerHTML = '<label>Quantity <input id="qq"></label><label>Note <input id="nn"></label>';
    api.fillInput({ text: 'note', value: 'hi' });
    expect(document.getElementById('nn').value).toBe('hi');
  });

  it('type_text takes targetText for the field since text is what to type', () => {
    document.body.innerHTML = '<input id="a" placeholder="First name"><input id="b" placeholder="Last name">';
    const out = api.typeText({ targetText: 'last name', text: 'Kowalski', clear: true });
    expect(document.getElementById('b').value).toBe('Kowalski');
    expect(out.verified).toBe(true);
  });

  it('type_text without a selector or targeting still types into the focused element', () => {
    document.body.innerHTML = '<input id="f">';
    document.getElementById('f').focus();
    api.typeText({ text: 'x' });
    expect(document.getElementById('f').value).toBe('x');
  });

  it('query_elements filters by textRegex and lists hidden matches unless visibleOnly', () => {
    document.body.innerHTML = CART;
    const all = api.queryElements({ selector: 'tr', textRegex: '200-SSQ' });
    expect(all.elements.map((e) => e.attrs.id)).toEqual(['r2', 'r3']);
    const vis = api.queryElements({ selector: 'input', visibleOnly: true });
    expect(vis.elements.map((e) => e.attrs.id)).toEqual(['q1', 'q2']);
    const one = api.queryElements({ selector: 'input', within: { selector: 'tr', text: 'ksa0m211' } });
    expect(one.elements.map((e) => e.attrs.id)).toEqual(['q1']);
    const nth = api.queryElements({ selector: 'button', nth: 1 });
    expect(nth.elements.map((e) => e.attrs.id)).toEqual(['b2']);
  });

  it('query_elements with only a selector behaves as before', () => {
    document.body.innerHTML = CART;
    expect(api.queryElements({ selector: 'input' }).count).toBe(3);
  });
});
