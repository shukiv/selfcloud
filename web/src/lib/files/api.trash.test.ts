// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { emptyTrashStep } from './api';

// The empty-trash request carries its folder and cutoff in the query: the server reads them there and ignores a body.
describe('emptyTrashStep', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  async function call(folder: string | null, before: number, cursor?: string) {
    const fetchMock = vi.fn(async (_path: string, _init: RequestInit) => new Response(JSON.stringify({ purged: 0, more: false }), { status: 200 }));
    vi.stubGlobal('fetch', fetchMock);
    await emptyTrashStep(folder, before, cursor);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [path, init] = fetchMock.mock.calls[0];
    const url = new URL(path, 'http://x');
    return { init, url };
  }

  it('puts folder and trashed_before in the query and sends no body', async () => {
    const { init, url } = await call('fld_x', 123);
    expect(init.method).toBe('POST');
    expect(url.pathname).toBe('/api/v1/trash/empty');
    expect(url.searchParams.get('trashed_before')).toBe('123');
    expect(url.searchParams.get('folder')).toBe('fld_x');
    expect(init.body ?? undefined).toBeUndefined();
  });

  it('leaves the folder out of the query for the whole trash', async () => {
    const { init, url } = await call(null, 5);
    expect(init.method).toBe('POST');
    expect(url.pathname).toBe('/api/v1/trash/empty');
    expect(url.searchParams.has('folder')).toBe(false);
    expect(url.searchParams.get('trashed_before')).toBe('5');
    expect(init.body ?? undefined).toBeUndefined();
  });

  it('sends the cursor in the query when given, and leaves it out otherwise', async () => {
    const { url } = await call('fld_x', 7, 'l1_abc');
    expect(url.searchParams.get('cursor')).toBe('l1_abc');
    expect(url.searchParams.get('trashed_before')).toBe('7');
    const first = await call('fld_x', 7);
    expect(first.url.searchParams.has('cursor')).toBe(false);
  });
});
