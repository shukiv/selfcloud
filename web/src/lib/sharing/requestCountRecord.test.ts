// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { hashKey, readRecord, removeRecord, STORE_KEY, writeRecord } from './requestCountRecord';

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
});

describe('the stored record', () => {
  it('is written, read for its own session only, and removed', () => {
    writeRecord({ s: 'abc', at: 100, n: 2, until: 0 });
    expect(readRecord('abc', 100)).toEqual({ s: 'abc', at: 100, n: 2, until: 0 });
    expect(readRecord('other', 100)).toBeNull();
    removeRecord();
    expect(localStorage.getItem(STORE_KEY)).toBeNull();
  });

  it('never throws on a storage that refuses', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('denied');
    });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('denied');
    });
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
      throw new Error('denied');
    });
    expect(readRecord('abc', 0)).toBeNull();
    expect(() => writeRecord({ s: 'abc', at: 1, n: 1, until: 0 })).not.toThrow();
    expect(() => removeRecord()).not.toThrow();
  });

  it('a time beyond now + 300 s makes the record broken', () => {
    writeRecord({ s: 'abc', at: 1_000_000 + 300_001, n: 1, until: 0 });
    expect(readRecord('abc', 1_000_000)).toBeNull();
    writeRecord({ s: 'abc', at: 0, n: 1, until: 1_000_000 + 300_000 });
    expect(readRecord('abc', 1_000_000)).not.toBeNull();
  });

  it('hashKey is lowercase hex SHA-256, and null without crypto.subtle', async () => {
    expect(await hashKey('')).toBe('e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
    vi.stubGlobal('crypto', {});
    expect(await hashKey('x')).toBeNull();
    vi.unstubAllGlobals();
  });
});
