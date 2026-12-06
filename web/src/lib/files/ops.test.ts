// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { nameProblem, uploadName, visibleName } from './ops';

describe('nameProblem and the allowed marks', () => {
  it('accepts the left-to-right and right-to-left marks and the zero-width joiners', () => {
    for (const name of ['a\u200eb', 'a\u200fb', 'a\u200cb', 'a\u200db']) {
      expect(nameProblem(name)).toBeNull();
    }
  });

  it('still refuses a zero-width space, a bidi override and an isolate', () => {
    for (const name of ['a\u200bb', 'a\u202eb', 'a\u2066b']) {
      expect(nameProblem(name)).toBe('control');
    }
  });
});
describe('uploadName and visibleName', () => {
  it('removes a zero-width space and says the name changed', () => {
    expect(uploadName('a\u200bb')).toEqual({ name: 'ab', changed: true });
  });

  it('keeps the marks U+200C to U+200F, so a marked name is unchanged', () => {
    expect(uploadName('\u200fx\u200e')).toEqual({ name: '\u200fx\u200e', changed: false });
    expect(uploadName('a\u200cb\u200dc')).toEqual({ name: 'a\u200cb\u200dc', changed: false });
  });

  it('removes a soft hyphen, the line and paragraph separators, a byte order mark and a word joiner', () => {
    const removed = '\u00ad\u2028\u2029\ufeff\u2060';
    expect(uploadName(`a${removed}b`)).toEqual({ name: 'ab', changed: true });
    expect(visibleName(`a${removed}b`)).toBe('a<U+00AD><U+2028><U+2029><U+FEFF><U+2060>b');
  });

  it('leaves a control character for nameProblem', () => {
    expect(uploadName('a\u0001b')).toEqual({ name: 'a\u0001b', changed: false });
  });

  it('leaves a plain name unchanged, with changed false', () => {
    expect(uploadName('plain name.txt')).toEqual({ name: 'plain name.txt', changed: false });
    expect(visibleName('plain name.txt')).toBe('plain name.txt');
  });

  it('writes a raw name with each removed character visible', () => {
    expect(visibleName('..\u200b')).toBe('..<U+200B>');
    expect(visibleName('\u200fx')).toBe('\u200fx');
  });

  it('strips the spaces at either end, as the command line does, and keeps the ones inside', () => {
    expect(uploadName('abc ')).toEqual({ name: 'abc', changed: true });
    expect(uploadName(' abc')).toEqual({ name: 'abc', changed: true });
    expect(uploadName(' abc\u3000')).toEqual({ name: 'abc', changed: true });
    expect(uploadName('\u0085x')).toEqual({ name: 'x', changed: true });
    expect(uploadName('a b')).toEqual({ name: 'a b', changed: false });
    expect(uploadName('abc\u200b ')).toEqual({ name: 'abc', changed: true });
  });

  it('writes the stripped spaces at either end as visible characters', () => {
    expect(visibleName(' ..')).toBe('<U+0020>..');
    expect(visibleName('.. ')).toBe('..<U+0020>');
    expect(visibleName('a b')).toBe('a b');
  });
});
