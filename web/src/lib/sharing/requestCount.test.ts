// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { get } from '../store';
import { session, type Session } from '../session';
import { ApiError } from '../apiError';

const mocks = vi.hoisted(() => ({ list: vi.fn() }));
vi.mock('./api', () => ({ listAccessRequests: mocks.list }));

import {
  clearRequestCountMemory,
  pendingRequests,
  refreshPendingRequests,
  resetPendingRequests,
  setPendingRequests,
} from './requestCount';
import { STORE_KEY } from './requestCountRecord';

function person(id: string, csrf = id): Session {
  return { user: { id, email: `${id}@example.com`, display_name: id, role: 'member', locale: 'en' }, account: null, csrf, publicLinks: false } as unknown as Session;
}

const answer = (n: number) => ({ items: Array.from({ length: n }, () => ({})) });
const rate = (retryAfter: number) => new ApiError(429, 'rate_limited', {}, retryAfter);

function held<T>() {
  let settle!: { resolve: (v: T) => void; reject: (e: unknown) => void };
  const promise = new Promise<T>((resolve, reject) => {
    settle = { resolve, reject };
  });
  return { promise, ...settle };
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-25T10:00:00Z'));
  localStorage.clear();
  mocks.list.mockReset();
  session.set(person('ann', 'tok-secret-1'));
  resetPendingRequests();
  pendingRequests.set(null);
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  session.set(null);
  localStorage.clear();
});

const later = (s: number) => vi.setSystemTime(Date.now() + s * 1000);

describe('one read at a time, spaced by the gap', () => {
  it('two calls at once send one read and both resolve to its count', async () => {
    const a = held<{ items: unknown[] }>();
    mocks.list.mockReturnValue(a.promise);
    const p1 = refreshPendingRequests();
    const p2 = refreshPendingRequests();
    a.resolve(answer(3));
    await expect(p1).resolves.toBe(3);
    await expect(p2).resolves.toBe(3);
    expect(mocks.list).toHaveBeenCalledTimes(1);
  });

  it('a second call 10 s after a read sends nothing; one at 31 s sends one', async () => {
    mocks.list.mockResolvedValue(answer(2));
    await refreshPendingRequests();
    later(10);
    await expect(refreshPendingRequests()).resolves.toBe(2);
    expect(mocks.list).toHaveBeenCalledTimes(1);
    later(21);
    mocks.list.mockResolvedValue(answer(5));
    await expect(refreshPendingRequests()).resolves.toBe(5);
    expect(mocks.list).toHaveBeenCalledTimes(2);
  });

  it('force skips the gap', async () => {
    mocks.list.mockResolvedValue(answer(2));
    await refreshPendingRequests();
    later(10);
    await refreshPendingRequests({ force: true });
    expect(mocks.list).toHaveBeenCalledTimes(2);
  });

  it('setPendingRequests sets the store and starts the gap', async () => {
    setPendingRequests(4);
    expect(get(pendingRequests)).toBe(4);
    later(5);
    await expect(refreshPendingRequests()).resolves.toBe(4);
    expect(mocks.list).not.toHaveBeenCalled();
    later(26);
    mocks.list.mockResolvedValue(answer(1));
    await expect(refreshPendingRequests()).resolves.toBe(1);
  });
});

describe('the back-off after a 429', () => {
  it('sends nothing until Retry-After has passed, forced calls included, and keeps the count shown', async () => {
    mocks.list.mockResolvedValueOnce(answer(7));
    await refreshPendingRequests();
    later(31);
    const error = vi.spyOn(console, 'error');
    const warn = vi.spyOn(console, 'warn');
    mocks.list.mockRejectedValueOnce(rate(5));
    await expect(refreshPendingRequests()).resolves.toBe(7);
    expect(get(pendingRequests)).toBe(7);
    later(4);
    await refreshPendingRequests();
    await refreshPendingRequests({ force: true });
    expect(mocks.list).toHaveBeenCalledTimes(2);
    later(2);
    mocks.list.mockResolvedValueOnce(answer(8));
    await expect(refreshPendingRequests()).resolves.toBe(8);
    expect(mocks.list).toHaveBeenCalledTimes(3);
    expect(error).not.toHaveBeenCalled();
    expect(warn).not.toHaveBeenCalled();
  });

  it('a Retry-After of 0 holds 60 s', async () => {
    mocks.list.mockRejectedValueOnce(rate(0));
    await refreshPendingRequests();
    later(59);
    await refreshPendingRequests({ force: true });
    expect(mocks.list).toHaveBeenCalledTimes(1);
    later(2);
    mocks.list.mockResolvedValueOnce(answer(1));
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(2);
  });

  it('a Retry-After of 86400 holds 300 s, not more', async () => {
    mocks.list.mockRejectedValueOnce(rate(86400));
    await refreshPendingRequests();
    later(299);
    await refreshPendingRequests({ force: true });
    expect(mocks.list).toHaveBeenCalledTimes(1);
    later(2);
    mocks.list.mockResolvedValueOnce(answer(1));
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(2);
  });
});

describe('the session', () => {
  it('a sign-in as another person, or as the same one with a new csrf, reads at once within the gap', async () => {
    mocks.list.mockResolvedValue(answer(1));
    await refreshPendingRequests();
    session.set(person('bob'));
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(2);
    session.set(person('bob', 'another-token'));
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(3);
  });

  it('a late answer after the session changed sets nothing', async () => {
    const a = held<{ items: unknown[] }>();
    mocks.list.mockReturnValue(a.promise);
    const load = refreshPendingRequests();
    await vi.waitFor(() => expect(mocks.list).toHaveBeenCalled());
    session.set(person('bob'));
    a.resolve(answer(2));
    await expect(load).resolves.toBeNull();
    expect(get(pendingRequests)).toBeNull();
  });

  it('a 500 sets null', async () => {
    mocks.list.mockResolvedValueOnce(answer(2));
    await refreshPendingRequests();
    later(31);
    mocks.list.mockRejectedValueOnce(new ApiError(500, 'internal', {}, 0));
    await expect(refreshPendingRequests()).resolves.toBeNull();
    expect(get(pendingRequests)).toBeNull();
  });
});

describe('the stored record across loads and tabs', () => {
  const boot = () => {
    clearRequestCountMemory();
    pendingRequests.set(null);
  };

  it('a new boot within 30 s shows the stored count and sends nothing; after 30 s it reads', async () => {
    mocks.list.mockResolvedValueOnce(answer(6));
    await refreshPendingRequests();
    boot();
    later(10);
    await expect(refreshPendingRequests()).resolves.toBe(6);
    expect(get(pendingRequests)).toBe(6);
    expect(mocks.list).toHaveBeenCalledTimes(1);
    boot();
    later(21);
    mocks.list.mockResolvedValueOnce(answer(2));
    await expect(refreshPendingRequests()).resolves.toBe(2);
    expect(mocks.list).toHaveBeenCalledTimes(2);
  });

  it('a stored back-off holds across a new boot', async () => {
    mocks.list.mockRejectedValueOnce(rate(20));
    await refreshPendingRequests();
    boot();
    later(10);
    await refreshPendingRequests({ force: true });
    expect(mocks.list).toHaveBeenCalledTimes(1);
    boot();
    later(11);
    mocks.list.mockResolvedValueOnce(answer(1));
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(2);
  });

  it('a record for another person, or the same person with another csrf, is ignored', async () => {
    mocks.list.mockResolvedValue(answer(6));
    await refreshPendingRequests();
    clearRequestCountMemory();
    session.set(person('bob'));
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(2);
    // The record now belongs to bob; the same person with a new token also reads.
    clearRequestCountMemory();
    session.set(person('bob', 'new-token'));
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(3);
  });

  it('the stored record holds neither the token nor the session key', async () => {
    mocks.list.mockResolvedValueOnce(answer(1));
    await refreshPendingRequests();
    const raw = localStorage.getItem(STORE_KEY) ?? '';
    expect(raw).not.toBe('');
    expect(raw).not.toContain('tok-secret-1');
    expect(raw).not.toContain('ann');
    expect(JSON.parse(raw).s).toMatch(/^[0-9a-f]{64}$/);
  });

  it.each([
    ['not JSON', 'not json'],
    ['wrong types', JSON.stringify({ s: 1, at: 'x', n: null, until: [] })],
    ['a time far ahead', JSON.stringify({ s: 'x', at: 9e15, n: 3, until: 0 })],
  ])('a broken record (%s) is ignored and the read goes out', async (_name, raw) => {
    localStorage.setItem(STORE_KEY, raw);
    mocks.list.mockResolvedValueOnce(answer(1));
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(1);
  });

  it('a record with a time beyond now + 300 s is ignored even for this session', async () => {
    mocks.list.mockResolvedValueOnce(answer(2));
    await refreshPendingRequests();
    const rec = JSON.parse(localStorage.getItem(STORE_KEY) ?? '{}');
    later(31);
    localStorage.setItem(STORE_KEY, JSON.stringify({ ...rec, until: Date.now() + 301_000 }));
    clearRequestCountMemory();
    mocks.list.mockResolvedValueOnce(answer(3));
    await expect(refreshPendingRequests()).resolves.toBe(3);
    localStorage.setItem(STORE_KEY, JSON.stringify({ ...rec, at: Date.now() + 301_000 }));
    clearRequestCountMemory();
    mocks.list.mockResolvedValueOnce(answer(4));
    await expect(refreshPendingRequests()).resolves.toBe(4);
  });

  it('a boot keeps the record; a sign-out removes it', async () => {
    mocks.list.mockResolvedValueOnce(answer(1));
    await refreshPendingRequests();
    session.set(null);
    session.set(person('ann', 'tok-secret-1'));
    expect(localStorage.getItem(STORE_KEY)).not.toBeNull();
  });

  it('a sign-out removes the record', async () => {
    mocks.list.mockResolvedValueOnce(answer(1));
    await refreshPendingRequests();
    expect(localStorage.getItem(STORE_KEY)).not.toBeNull();
    const { resetUserStores } = await import('../store');
    session.set(null);
    resetUserStores();
    expect(localStorage.getItem(STORE_KEY)).toBeNull();
  });
});

describe('storage that is missing or refuses', () => {
  it('without crypto.subtle the page memory still holds the gap and nothing throws', async () => {
    vi.stubGlobal('crypto', {});
    mocks.list.mockResolvedValue(answer(2));
    await refreshPendingRequests();
    later(10);
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(1);
    later(21);
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(2);
    expect(localStorage.getItem(STORE_KEY)).toBeNull();
  });

  it('a localStorage that throws leaves the memory rules', async () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('full');
    });
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('denied');
    });
    mocks.list.mockResolvedValue(answer(2));
    await expect(refreshPendingRequests()).resolves.toBe(2);
    later(10);
    await refreshPendingRequests();
    expect(mocks.list).toHaveBeenCalledTimes(1);
    mocks.list.mockRejectedValueOnce(rate(5));
    later(30);
    await refreshPendingRequests();
    later(3);
    await refreshPendingRequests({ force: true });
    expect(mocks.list).toHaveBeenCalledTimes(2);
  });
});
