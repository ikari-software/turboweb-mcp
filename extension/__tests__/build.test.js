import { describe, it, expect } from 'vitest';
import { createRequire } from 'module';
import fs from 'fs';
import path from 'path';

const require = createRequire(import.meta.url);
const { stripCodeExec } = require('../build.js');
const SRC = path.join(__dirname, '..');

describe('stripCodeExec (the AMO build)', () => {
  it('removes marked blocks, markers included', () => {
    const src = [
      'keep 1',
      '// @code-exec-begin: removed from the AMO build',
      'eval(x);',
      '// @code-exec-end',
      'keep 2',
    ].join('\n');
    expect(stripCodeExec(src)).toBe('keep 1\nkeep 2');
  });

  it('throws on a block that is never closed', () => {
    expect(() => stripCodeExec('a\n// @code-exec-begin\neval(x)', 'f.js')).toThrow(/f\.js:2: .*never closed/);
  });

  it('throws on an end without a begin, and on nesting', () => {
    expect(() => stripCodeExec('// @code-exec-end')).toThrow(/without a begin/);
    expect(() => stripCodeExec('// @code-exec-begin\n// @code-exec-begin\n// @code-exec-end')).toThrow(/nested/);
  });

  // The real sources: once stripped, nothing may evaluate a string, and the
  // build flag that the hello reports must be left at false.
  for (const f of ['background.js', 'content.js', 'popup.js', 'approve.js']) {
    it(`${f} has no code evaluation left once stripped`, () => {
      const out = stripCodeExec(fs.readFileSync(path.join(SRC, f), 'utf8'), f);
      expect(out).not.toMatch(/\beval\s*\(|new Function\s*\(/);
      expect(out).not.toMatch(/case 'execute_js'|case 'adapt_script'|case 'inject_script'/);
      expect(out).not.toMatch(/CODE_EXEC = true/);
    });
  }
});
