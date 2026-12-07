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

  it('replaces or drops control characters, and says the name changed', () => {
    expect(uploadName('a\u0001b')).toEqual({ name: 'ab', changed: true });
    expect(uploadName('a\u007fb')).toEqual({ name: 'ab', changed: true });
    expect(uploadName('Summer\u0092s Day.mp3')).toEqual({ name: 'Summer\u2019s Day.mp3', changed: true });
  });

  it('maps every defined C1 rune from Windows-1252 and drops the five undefined slots', () => {
    const mapped = new Map<number, string>([
      [0x80, '\u20ac'], [0x82, '\u201a'], [0x83, '\u0192'], [0x84, '\u201e'],
      [0x85, '\u2026'], [0x86, '\u2020'], [0x87, '\u2021'], [0x88, '\u02c6'],
      [0x89, '\u2030'], [0x8a, '\u0160'], [0x8b, '\u2039'], [0x8c, '\u0152'],
      [0x8e, '\u017d'], [0x91, '\u2018'], [0x92, '\u2019'], [0x93, '\u201c'],
      [0x94, '\u201d'], [0x95, '\u2022'], [0x96, '\u2013'], [0x97, '\u2014'],
      [0x98, '\u02dc'], [0x99, '\u2122'], [0x9a, '\u0161'], [0x9b, '\u203a'],
      [0x9c, '\u0153'], [0x9e, '\u017e'], [0x9f, '\u0178'],
    ]);
    for (let code = 0x80; code <= 0x9f; code++) {
      const ch = String.fromCodePoint(code);
      expect(uploadName(ch)).toEqual({ name: mapped.get(code) ?? '', changed: true });
    }
  });

  it('drops U+0001, U+0009, U+000A, U+001F and U+007F', () => {
    for (const code of [0x01, 0x09, 0x0a, 0x1f, 0x7f]) {
      expect(uploadName(`a${String.fromCodePoint(code)}b`)).toEqual({ name: 'ab', changed: true });
    }
  });

  it('drops an undefined C1 rune and then trims the space it leaves at the end', () => {
    expect(uploadName('abc \u0090')).toEqual({ name: 'abc', changed: true });
  });

  it('maps U+0085 rather than treating it as an edge space', () => {
    expect(uploadName('\u0085 abc')).toEqual({ name: '\u2026 abc', changed: true });
  });

  it('leaves a plain name unchanged, with changed false', () => {
    expect(uploadName('plain name.txt')).toEqual({ name: 'plain name.txt', changed: false });
    expect(visibleName('plain name.txt')).toBe('plain name.txt');
  });

  it('writes a raw name with each removed character visible', () => {
    expect(visibleName('..\u200b')).toBe('..<U+200B>');
    expect(visibleName('\u200fx')).toBe('\u200fx');
  });

  it('writes a replaced or dropped control character visible', () => {
    expect(visibleName('a\u0092b')).toBe('a<U+0092>b');
    expect(visibleName('\u0090')).toBe('<U+0090>');
    expect(visibleName('abc \u0090')).toBe('abc<U+0020><U+0090>');
  });

  it('strips the spaces at either end, as the command line does, and keeps the ones inside', () => {
    expect(uploadName('abc ')).toEqual({ name: 'abc', changed: true });
    expect(uploadName(' abc')).toEqual({ name: 'abc', changed: true });
    expect(uploadName(' abc\u3000')).toEqual({ name: 'abc', changed: true });
    expect(uploadName('\u0085x')).toEqual({ name: '\u2026x', changed: true });
    expect(uploadName('a b')).toEqual({ name: 'a b', changed: false });
    expect(uploadName('abc\u200b ')).toEqual({ name: 'abc', changed: true });
  });

  it('writes the stripped spaces at either end as visible characters', () => {
    expect(visibleName(' ..')).toBe('<U+0020>..');
    expect(visibleName('.. ')).toBe('..<U+0020>');
    expect(visibleName('a b')).toBe('a b');
  });
});
