// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  cancelImport,
  getAccountImportSwitch,
  createImport,
  getImport,
  importSources,
  listImportItems,
  listImports,
  pauseImport,
  resumeImport,
  setArchiveSwitch,
} from './api';

// The import client calls the import routes with the session, as the file routes do. These tests read the path, the method
// and the body of each call, and answer with the server's JSON.
function stubJSON(answer: unknown, status = 200) {
  const calls: Array<{ method: string; url: string; body: unknown }> = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit = {}) => {
      calls.push({ method: init.method ?? 'GET', url, body: init.body ? JSON.parse(String(init.body)) : undefined });
      return new Response(JSON.stringify(answer), { status, headers: { 'Content-Type': 'application/json' } });
    }),
  );
  return calls;
}

const IMP = 'imp_5m2k8x1v0c3d9q7r4t6w8y0z2a';
const FLD = 'fld_5m2k8x1v0c3d9q7r4t6w8y0z2a';
const UPL = 'upl_5m2k8x1v0c3d9q7r4t6w8y0z2a';
const NOD = 'nod_5m2k8x1v0c3d9q7r4t6w8y0z2a';

describe('the import client', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('reads the sources the caller can use', async () => {
    const calls = stubJSON({ sources: [{ source: 'archive', enabled: true }] });
    expect(await importSources()).toEqual({ sources: [{ source: 'archive', enabled: true }] });
    expect(calls[0]).toMatchObject({ method: 'GET', url: '/api/v1/imports/sources' });
  });

  it('sends the caller\'s list request with its page token', async () => {
    const calls = stubJSON({ imports: [], next: null });
    await listImports('1700000000000.' + IMP);
    expect(calls[0]).toMatchObject({
      method: 'GET',
      url: `/api/v1/imports?limit=50&after=${encodeURIComponent('1700000000000.' + IMP)}`,
    });
  });

  it('starts an import with the archive, the target, and the clash rule, and leaves out a root parent', async () => {
    const calls = stubJSON({ id: IMP }, 202);
    await createImport({ upload: UPL, folder: FLD, onConflict: 'rename' });
    expect(calls[0]).toMatchObject({ method: 'POST', url: '/api/v1/imports' });
    expect(calls[0].body).toEqual({ source: 'archive', upload: UPL, folder: FLD, on_conflict: 'rename' });

    await createImport({ upload: UPL, folder: FLD, parent: NOD, onConflict: 'fail' });
    expect(calls[1].body).toEqual({ source: 'archive', upload: UPL, folder: FLD, parent: NOD, on_conflict: 'fail' });
  });

  it('refuses an identifier with the wrong prefix before it sends anything', async () => {
    const calls = stubJSON({});
    await expect(getImport('nod_5m2k8x1v0c3d9q7r4t6w8y0z2a')).rejects.toThrow();
    await expect(getImport('imp_../../x')).rejects.toThrow();
    expect(calls).toEqual([]);
  });

  it('reads one import and a page of its items, and sends pause, resume and cancel to their routes', async () => {
    const calls = stubJSON({ id: IMP });
    await getImport(IMP);
    await listImportItems(IMP, 40);
    await pauseImport(IMP);
    await resumeImport(IMP);
    await cancelImport(IMP);
    expect(calls.map((c) => `${c.method} ${c.url.split('?')[0]}`)).toEqual([
      `GET /api/v1/imports/${IMP}`,
      `GET /api/v1/imports/${IMP}/items`,
      `POST /api/v1/imports/${IMP}/pause`,
      `POST /api/v1/imports/${IMP}/resume`,
      `POST /api/v1/imports/${IMP}/cancel`,
    ]);
    expect(calls[1].url).toBe(`/api/v1/imports/${IMP}/items?limit=100&after=40`);
  });

  it('turns the account switch for the archive source on and off', async () => {
    const calls = stubJSON({ source: 'archive', enabled: false });
    const acc = 'acc_5m2k8x1v0c3d9q7r4t6w8y0z2a';
    await setArchiveSwitch(acc, false);
    expect(calls[0]).toMatchObject({ method: 'PUT', url: `/api/v1/accounts/${acc}/imports/archive` });
    expect(calls[0].body).toEqual({ enabled: false });
  });
});

describe('the account import switch', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('reads the account\'s own switch and whether the installation offers the source', async () => {
    const acc = 'acc_5m2k8x1v0c3d9q7r4t6w8y0z2a';
    const calls = stubJSON({ id: acc, imports_archive: false, imports_archive_available: true });
    expect(await getAccountImportSwitch(acc)).toEqual({ imports_archive: false, imports_archive_available: true });
    expect(calls[0]).toMatchObject({ method: 'GET', url: `/api/v1/accounts/${acc}` });
  });
});
