// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { confirmDevice, resetPassword, signIn, signInWithLink, signOut, verifyAccount } from './auth';
import * as unsaved from './code/unsaved';
import * as lifecycle from './offline/lifecycle';
import { session, SIGN_IN_WAIT_MS, signingOut } from './session';
import { get } from './store';

// The sign-in page shows as soon as the session is cleared, while the sign-out is still clearing the app's caches. The
// real api runs here, so its refusal of requests during a sign-out is part of the test.
describe('a sign-in made while the last sign-out is still clearing the caches', () => {
  const answer = { user: { id: 'usr_n' }, csrf_token: 'csrf-new' };
  let sent: string[];
  let clearing: Promise<void>;
  let release: () => void;

  beforeEach(() => {
    sent = [];
    vi.stubGlobal('fetch', vi.fn(async (path: string, init: RequestInit) => {
      sent.push(`${init.method} ${path}`);
      return path === '/api/v1/auth/logout' ? new Response(null, { status: 204 }) : new Response(JSON.stringify(answer), { status: 200 });
    }));
    const held = new Promise<void>((resolve) => { release = resolve; });
    clearing = new Promise<void>((started) => {
      vi.stubGlobal('caches', {
        keys: async () => ['selfcloud-build1'],
        delete: async () => {
          started();
          await held;
          return true;
        },
        open: async () => ({ put: async () => undefined }),
      });
    });
    vi.spyOn(lifecycle, 'wipe').mockResolvedValue(undefined);
    vi.spyOn(unsaved, 'announceSignOut').mockImplementation(() => {});
    session.set({
      user: { id: 'usr_m', email: 'mateo@example.com', display_name: 'Mateo', role: 'member', locale: 'en', status: 'active' },
      account: null, csrf: 'csrf', publicLinks: false,
    });
  });

  afterEach(() => {
    release();
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    session.set(null);
  });

  it.each([
    ['signIn', '/api/v1/auth/login', () => signIn('ann@example.com', 'a passphrase')],
    ['confirmDevice', '/api/v1/auth/device-confirm', () => confirmDevice('tok')],
    ['verifyAccount', '/api/v1/auth/verify', () => verifyAccount('tok', 'a passphrase')],
    ['signInWithLink', '/api/v1/auth/sign-in-link', () => signInWithLink('tok')],
    ['resetPassword', '/api/v1/auth/password/reset', () => resetPassword('tok', 'a passphrase')],
  ])('%s sends its request once, after the sign-out has ended', async (_name, path, start) => {
    const out = signOut();
    await clearing;
    expect(get(session)).toBeNull();
    expect(signingOut()).toBe(true);

    const signed = start();
    // A refused sign-in rejects before it is awaited below; the assertion there still sees it.
    signed.catch(() => undefined);
    await new Promise((resolve) => setTimeout(resolve));
    expect(sent).toEqual(['POST /api/v1/auth/logout']);

    release();
    await out;
    await expect(signed).resolves.toEqual(answer);
    expect(sent).toEqual(['POST /api/v1/auth/logout', `POST ${path}`]);
    expect(signingOut()).toBe(false);
  });

  it('is refused, and sends nothing, when the caches are still not cleared at the time limit', async () => {
    vi.useFakeTimers();
    const out = signOut();
    await clearing;

    let refusal: unknown = null;
    const signed = signIn('ann@example.com', 'a passphrase').catch((err: unknown) => { refusal = err; });
    await vi.advanceTimersByTimeAsync(SIGN_IN_WAIT_MS - 1);
    expect(refusal).toBeNull();
    await vi.advanceTimersByTimeAsync(1);
    expect(refusal).toBeInstanceOf(ApiError);
    expect(refusal).toMatchObject({ status: 0, code: 'signing_out' });

    // The sign-out that ends after all sends nothing for the sign-in that gave up.
    release();
    await out;
    await signed;
    expect(sent).toEqual(['POST /api/v1/auth/logout']);
  });
});
