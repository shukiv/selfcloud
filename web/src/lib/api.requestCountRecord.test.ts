// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';

vi.mock('./offline/lifecycle', () => ({ wipe: vi.fn(async () => undefined) }));

import { api } from './api';
import { session, type Session } from './session';
import { STORE_KEY, writeRecord } from './sharing/requestCountRecord';

// A session the server ended (expiry, not only a sign-out) must not leave the stored count behind for the next sign-in.
describe('an authenticated request answered 401', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    session.set(null);
    localStorage.clear();
  });

  it('removes the stored request count record', async () => {
    session.set({ user: { id: 'ann', email: 'a@example.com', display_name: 'ann', role: 'member', locale: 'en' }, account: null, csrf: 'c', publicLinks: false } as unknown as Session);
    writeRecord({ s: 'abc', at: 1, n: 2, until: 0 });
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ error: { code: 'unauthorized' } }), { status: 401 })));
    await expect(api('GET', '/api/v1/access-requests')).rejects.toMatchObject({ status: 401 });
    expect(localStorage.getItem(STORE_KEY)).toBeNull();
  });
});
