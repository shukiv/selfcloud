// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { session, type Session } from '../session';
import { childrenPage, moveNode } from './api';
import { thumbnailPath } from './thumbnail';

const ID = 'x/y?z';
const sessionValue = { user: { id: 'u1' }, account: null, csrf: 'csrf', publicLinks: false } as unknown as Session;

function stubJSON(answer: unknown) {
  const calls: Array<{ method: string; url: string }> = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit = {}) => {
      calls.push({ method: init.method ?? 'GET', url });
      return new Response(JSON.stringify(answer), { status: 200, headers: { 'Content-Type': 'application/json' } });
    }),
  );
  return calls;
}

describe('an id pasted into a path segment', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    session.set(null);
  });

  it('stays one segment in a node move', async () => {
    const calls = stubJSON({ id: 'nod_1' });
    await moveNode(ID, { folder: 'fld_1' });
    expect(calls[0]).toMatchObject({ method: 'POST', url: '/api/v1/nodes/x%2Fy%3Fz/move' });
  });

  it('stays one segment in a thumbnail address', () => {
    expect(thumbnailPath(ID)).toBe('/api/v1/nodes/x%2Fy%3Fz/thumbnail?size=256');
  });

  it('stays one segment in a list, and the cursor stays in the query', async () => {
    session.set(sessionValue);
    const calls = stubJSON({ items: [], next_cursor: null });
    await childrenPage('fld_1', ID, 'cur/one?two');
    expect(calls[0]).toMatchObject({
      method: 'GET',
      url: '/api/v1/nodes/x%2Fy%3Fz/children?limit=200&cursor=cur%2Fone%3Ftwo',
    });
  });
});
