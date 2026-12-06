// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { nameProblem } from './ops';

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