// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// The sign-out call is held open by the test, so the tests decide when it answers, times out or is overlapped.
const h = vi.hoisted(() => ({
  calls: [] as Array<{ signal?: AbortSignal }>,
  answers: [] as Array<(error?: Error) => void>,
}));

vi.mock('./api', async () => ({
  api: vi.fn(
    (_method: string, _path: string, opts?: { signal?: AbortSignal }) =>
      new Promise<void>((resolve, reject) => {
        h.calls.push({ signal: opts?.signal });
        h.answers.push((error) => error ? reject(error) : resolve());
        opts?.signal?.addEventListener('abort', () => reject(new Error('aborted')));
      }),
  ),
  ApiError: (await import('./apiError')).ApiError,
}));

import { ApiError } from './api';
import { SIGN_OUT_TIMEOUT_MS, signOut, SignOutFailedError } from './auth';
import { keepUnsaved, readUnsaved } from './code/kept';
import * as unsaved from './code/unsaved';
import * as lifecycle from './offline/lifecycle';
import * as cache from './pwa/cacheState';
import * as sessions from './session';
import { session, signingOut, type Session } from './session';
import { get } from './store';

const member: Session = {
  user: { id: 'usr_m', email: 'mateo@example.com', display_name: 'Mateo', role: 'member', locale: 'en', status: 'active' },
  account: null, csrf: 'csrf', publicLinks: false,
};

async function expectFailure(done: Promise<void>, offline: boolean) {
  await expect(done).rejects.toMatchObject({ offline });
  await expect(done).rejects.toBeInstanceOf(SignOutFailedError);
  expect(get(session)).toBe(member);
  expect(readUnsaved(member.user.id, 'nod_a')?.text).toBe('draft');
  expect(lifecycle.wipe).not.toHaveBeenCalled();
  expect(sessions.clearSession).not.toHaveBeenCalled();
  expect(unsaved.purgeAllUnsaved).not.toHaveBeenCalled();
  expect(unsaved.announceSignOut).not.toHaveBeenCalled();
  expect(cache.markSignedOut).not.toHaveBeenCalled();
  expect(signingOut()).toBe(false);
}

describe('signOut', () => {
  beforeEach(() => {
    h.calls.length = 0;
    h.answers.length = 0;
    session.set(member);
    expect(keepUnsaved(member.user.id, 'nod_a', { text: 'draft', etag: '1', bom: false, sep: '\n' })).toBe(true);
    vi.spyOn(lifecycle, 'wipe').mockResolvedValue(undefined);
    vi.spyOn(sessions, 'clearSession');
    vi.spyOn(unsaved, 'purgeAllUnsaved');
    vi.spyOn(unsaved, 'announceSignOut').mockImplementation(() => {});
    vi.spyOn(cache, 'markSignedOut').mockResolvedValue(undefined);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    session.set(null);
    sessionStorage.clear();
  });

  it.each([204, 401])('ends the session and clears local data on %i', async (status) => {
    const done = signOut();
    h.answers[0](status === 401 ? new ApiError(401, 'unauthenticated', {}, 0) : undefined);
    await done;
    expect(get(session)).toBeNull();
    expect(readUnsaved(member.user.id, 'nod_a')).toBeNull();
    expect(lifecycle.wipe).toHaveBeenCalledOnce();
    expect(sessions.clearSession).toHaveBeenCalledOnce();
    expect(unsaved.purgeAllUnsaved).toHaveBeenCalledOnce();
    expect(unsaved.announceSignOut).toHaveBeenCalledOnce();
    expect(cache.markSignedOut).toHaveBeenCalledOnce();
    expect(signingOut()).toBe(false);
  });

  it('keeps the session and the draft on a 500', async () => {
    const done = signOut();
    h.answers[0](new ApiError(500, 'internal', {}, 0));
    await expectFailure(done, false);
  });

  it('reports an offline network failure and keeps the session and the draft', async () => {
    const done = signOut();
    vi.spyOn(navigator, 'onLine', 'get').mockReturnValue(false);
    h.answers[0](new ApiError(0, 'network', {}, 0));
    await expectFailure(done, true);
  });

  it('gives up a logout that hangs after its time limit, and lets the requests after it go again', async () => {
    vi.useFakeTimers();
    const done = signOut();
    expect(signingOut()).toBe(true);
    expect(h.calls[0]?.signal?.aborted).toBe(false);

    vi.advanceTimersByTime(SIGN_OUT_TIMEOUT_MS);
    await expectFailure(done, false);

    expect(h.calls[0]?.signal?.aborted).toBe(true);
    expect(signingOut()).toBe(false);
  });

  it('keeps the guard up until both of two overlapping sign-outs have ended', async () => {
    const first = signOut();
    const second = signOut();
    expect(signingOut()).toBe(true);

    h.answers[0]?.();
    await first;
    expect(signingOut()).toBe(true);

    h.answers[1]?.();
    await second;
    expect(signingOut()).toBe(false);
  });
});
