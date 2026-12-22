// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { seg } from './seg';

describe('seg', () => {
  it('encodes a value that would change the path or query', () => {
    expect(seg('a/b?c#d%e')).toBe('a%2Fb%3Fc%23d%25e');
  });

  it('leaves a plain id unchanged', () => {
    expect(seg('nod_abc123')).toBe('nod_abc123');
  });
});
