// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { get } from '../store';
import { ApiError } from '../apiError';
import { headFingerprint } from './digest';

// An archive upload for an import (decision 92, im2, D4). It goes through the same manager and tray as any upload, and when
// its bytes are all in it starts its import instead of waiting for a name. The harness is the one uploads.test.ts uses.
type Uploads = typeof import('./uploads');
let U: Uploads;

const LM = 1_700_000_000_000;
const USER_A = 'usr_aaaaaaaa';
const FLD = 'fld_12345678';
const NOD = 'nod_12345678';
const IMP = 'imp_5m2k8x1v0c3d9q7r4t6w8y0z2a';
const KEY = 'selfcloud.uploads';
const HEAD = 'a'.repeat(64);

let mem: Map<string, string>;

interface Reply {
  status: number;
  headers?: Record<string, string>;
  body?: string;
}
class FakeXHR {
  static sent: FakeXHR[] = [];
  static replies: Reply[] = [];
  headers: Record<string, string> = {};
  status = 0;
  responseText = '';
  withCredentials = false;
  upload: { onprogress: null | ((e: unknown) => void) } = { onprogress: null };
  onload: null | (() => void) = null;
  onerror: null | (() => void) = null;
  onabort: null | (() => void) = null;
  private resp: Record<string, string> = {};
  open(): void {}
  setRequestHeader(k: string, v: string): void {
    this.headers[k] = v;
  }
  getResponseHeader(k: string): string | null {
    return this.resp[k.toLowerCase()] ?? null;
  }
  abort(): void {
    this.onabort?.();
  }
  send(): void {
    FakeXHR.sent.push(this);
    const reply = FakeXHR.replies.shift() ?? { status: 500 };
    queueMicrotask(() => {
      this.status = reply.status;
      this.responseText = reply.body ?? '';
      for (const [k, v] of Object.entries(reply.headers ?? {})) this.resp[k.toLowerCase()] = v;
      this.onload?.();
    });
  }
}

interface Call {
  method: string;
  url: string;
  headers: Record<string, string>;
  body: unknown;
}

// stubFetch answers each request with handler's reply, and keeps what was asked.
function stubFetch(handler: (c: Call) => Response): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal('fetch', async (url: string, init: RequestInit = {}) => {
    const c: Call = {
      method: init.method ?? 'GET',
      url,
      headers: (init.headers ?? {}) as Record<string, string>,
      body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined,
    };
    calls.push(c);
    return handler(c);
  });
  return calls;
}

// The answers of the server for an import: the upload is created, its bytes are received, and the import is queued.
function importAnswers(c: Call): Response {
  if (c.method === 'POST' && c.url === '/api/v1/uploads') {
    return new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_1' } });
  }
  if (c.method === 'HEAD') return new Response(null, { status: 200, headers: { 'Upload-Offset': '0' } });
  if (c.method === 'POST' && c.url === '/api/v1/imports') {
    return new Response(JSON.stringify({ id: IMP, state: 'queued' }), { status: 202 });
  }
  return new Response(null, { status: 404 });
}

// refusedCreation answers the creation of an archive upload with the server's refusal of too many archives.
function refusedCreation(reason: string, code = 'conflict'): Response {
  return new Response(JSON.stringify({ error: { code, message: 'refused', details: { reason } } }), { status: 409 });
}

function rec(user: string, name: string, size: number, head: string, extra: Record<string, unknown> = {}) {
  return {
    user,
    name,
    size,
    lastModified: LM,
    mime: 'application/zip',
    target: { folder: FLD, parent: NOD },
    url: '/api/v1/uploads/upl_1',
    onConflict: 'rename',
    head,
    importIntent: { source: 'archive', onConflict: 'rename' },
    ...extra,
  };
}
function putRecords(list: unknown[]): void {
  mem.set(KEY, JSON.stringify(list));
}
function storedRecords(): Array<{ user: string; url: string; importIntent?: unknown }> {
  return JSON.parse(mem.get(KEY) ?? '[]');
}

beforeAll(async () => {
  vi.stubGlobal('window', { localStorage: undefined, addEventListener() {}, removeEventListener() {}, location: { href: 'http://localhost/' } });
  U = await import('./uploads');
});

beforeEach(() => {
  mem = new Map();
  vi.stubGlobal('window', {
    localStorage: {
      getItem: (k: string) => mem.get(k) ?? null,
      setItem: (k: string, v: string) => void mem.set(k, v),
      removeItem: (k: string) => void mem.delete(k),
    },
    addEventListener() {},
    removeEventListener() {},
    // api() arms its own timer on window, so the stub needs the timers as well as the storage.
    setTimeout: (f: () => void, ms: number) => globalThis.setTimeout(f, ms),
    clearTimeout: (t: ReturnType<typeof globalThis.setTimeout>) => globalThis.clearTimeout(t),
    location: { href: 'http://localhost/' },
  });
  FakeXHR.sent = [];
  FakeXHR.replies = [];
  vi.stubGlobal('XMLHttpRequest', FakeXHR);
});

afterEach(() => vi.unstubAllGlobals());

describe('starting an import from the dialog', () => {
  it('sends the archive as an upload of kind import, and names it', async () => {
    const file = new File(['zipbytes'], 'photos.zip', { lastModified: LM, type: 'application/zip' });
    const m = new U.UploadManager();
    m.bind(USER_A);
    const calls = stubFetch(importAnswers);
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': String(file.size) } }];

    await m.startImport(file, { folder: FLD, parent: NOD }, { source: 'archive', onConflict: 'rename' });
    const create = calls.find((c) => c.method === 'POST' && c.url === '/api/v1/uploads');
    expect(create?.headers['Upload-Metadata']).toContain('kind aW1wb3J0');
    expect(create?.headers['Upload-Metadata']).toContain(`name ${btoa('photos.zip')}`);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
  });

  it('a refusal of too many archives is thrown to the dialog, and no row is made for it', async () => {
    const file = new File(['zipbytes'], 'photos.zip', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch(() => refusedCreation('too_many_archives'));

    const err = await m.startImport(file, { folder: FLD }, { source: 'archive', onConflict: 'fail' }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).details).toEqual({ reason: 'too_many_archives' });
    expect(get(U.uploads)).toEqual([]);
    expect(storedRecords()).toEqual([]);
  });

  it('keeps the import\'s intent with the upload, so a reload does not lose it', async () => {
    const file = new File(['zipbytes'], 'photos.zip', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch((c) => (c.method === 'HEAD' ? new Response(null, { status: 200, headers: { 'Upload-Offset': '0' } }) : importAnswers(c)));
    FakeXHR.replies = [{ status: 500 }];

    await m.startImport(file, { folder: FLD, parent: NOD }, { source: 'archive', onConflict: 'replace' });
    const stored = storedRecords();
    expect(stored).toHaveLength(1);
    expect(stored[0].importIntent).toEqual({ source: 'archive', onConflict: 'replace' });
    expect(get(U.uploads)[0].importIntent).toEqual({ source: 'archive', onConflict: 'replace' });
    expect(get(U.uploads)[0].target).toEqual({ folder: FLD, parent: NOD });
    // The reply of 500 fails the piece; the test ends only once that is settled, so no later test sees its reply.
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('failed'));
  });
});

describe('when the archive is all in', () => {
  it('starts the import with the upload, its target and its clash rule, and the row links to it', async () => {
    const file = new File(['zipbytes'], 'photos.zip', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    const calls = stubFetch(importAnswers);
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': String(file.size) } }];

    await m.startImport(file, { folder: FLD }, { source: 'archive', onConflict: 'rename' });
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    const row = get(U.uploads)[0];
    expect(row.importID).toBe(IMP);
    expect(row.nodeID).toBeNull();
    expect(row.status).not.toBe('awaiting_name');
    const start = calls.find((c) => c.method === 'POST' && c.url === '/api/v1/imports');
    expect(start?.body).toEqual({ source: 'archive', upload: 'upl_1', folder: FLD, on_conflict: 'rename' });
    expect(storedRecords()).toEqual([]);
  });

  // The import's request is held open while a second start of the same row runs: one archive makes one import (decision 92, im2).
  it('a second start of an import that is being created sends no second import', async () => {
    const file = new File(['zipbytes'], 'photos.zip', { lastModified: LM, type: 'application/zip' });
    const m = new U.UploadManager();
    m.bind(USER_A);
    let release: (r: Response) => void = () => undefined;
    const held = new Promise<Response>((r) => (release = r));
    // The stub is async, so a held answer (a promise) is awaited like any other.
    const calls = stubFetch((c) => (c.method === 'POST' && c.url === '/api/v1/imports' ? (held as unknown as Response) : importAnswers(c)));
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': String(file.size) } }];

    await m.startImport(file, { folder: FLD }, { source: 'archive', onConflict: 'rename' });
    const starts = () => calls.filter((c) => c.method === 'POST' && c.url === '/api/v1/imports').length;
    await vi.waitFor(() => expect(starts()).toBe(1));
    const id = get(U.uploads)[0].id;
    await (m as unknown as { beginImport(id: number): Promise<void> }).beginImport(id);
    expect(starts()).toBe(1);
    release(importAnswers({ method: 'POST', url: '/api/v1/imports', headers: {}, body: undefined }));
    await vi.waitFor(() => expect(get(U.uploads)[0].importID).toBe(IMP));
  });

  it('a HEAD that says every byte is in starts the import too, and never asks for a name', async () => {
    const file = new File(['zipbytes'], 'photos.zip', { lastModified: LM, type: 'application/zip' });
    putRecords([rec(USER_A, 'photos.zip', file.size, await headFingerprint(file))]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    const id = get(U.uploads)[0].id;
    const calls = stubFetch((c) =>
      c.method === 'HEAD'
        ? new Response(null, { status: 200, headers: { 'Upload-Offset': String(file.size), 'Selfcloud-Upload-State': 'awaiting_commit' } })
        : importAnswers(c),
    );

    expect(await m.attach(id, file)).toBe(true);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    expect(get(U.uploads)[0].importID).toBe(IMP);
    expect(FakeXHR.sent).toEqual([]);
    expect(calls.some((c) => c.method === 'POST' && c.url === '/api/v1/imports')).toBe(true);
  });

  it('a refused start leaves the row failed with the reason, and the archive kept for a retry', async () => {
    const file = new File(['zipbytes'], 'photos.zip', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch((c) => {
      if (c.method === 'POST' && c.url === '/api/v1/imports') {
        return new Response(JSON.stringify({ error: { code: 'conflict', message: 'x', details: { reason: 'too_many_imports' } } }), { status: 409 });
      }
      return importAnswers(c);
    });
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': String(file.size) } }];

    await m.startImport(file, { folder: FLD }, { source: 'archive', onConflict: 'rename' });
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('failed'));
    expect(get(U.uploads)[0].error?.details).toEqual({ reason: 'too_many_imports' });
    expect(get(U.uploads)[0].status).not.toBe('awaiting_name');
    expect(storedRecords()).toHaveLength(1);
  });
});

describe('after a reload (the tray resumes an upload only when the person picks the file again)', () => {
  it('a stored import comes back interrupted with its intent, and picking the same file starts the import', async () => {
    const file = new File(['zipbytes'], 'photos.zip', { lastModified: LM, type: 'application/zip' });
    putRecords([rec(USER_A, 'photos.zip', file.size, await headFingerprint(file))]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    const row = get(U.uploads)[0];
    expect(row.status).toBe('interrupted');
    expect(row.importIntent).toEqual({ source: 'archive', onConflict: 'rename' });

    const calls = stubFetch(importAnswers);
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': String(file.size) } }];
    expect(await m.attach(row.id, file)).toBe(true);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    expect(get(U.uploads)[0].importID).toBe(IMP);
    expect(calls.find((c) => c.method === 'POST' && c.url === '/api/v1/imports')?.body).toEqual({
      source: 'archive',
      upload: 'upl_1',
      folder: FLD,
      parent: NOD,
      on_conflict: 'rename',
    });
  });

  it('a different file picked for the stored import starts a new archive upload, still as an import', async () => {
    const stored = new File(['zipbytes'], 'photos.zip', { lastModified: LM, type: 'application/zip' });
    putRecords([rec(USER_A, 'photos.zip', stored.size, HEAD)]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    const id = get(U.uploads)[0].id;
    const calls = stubFetch(importAnswers);
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': String(stored.size) } }];

    expect(await m.attach(id, stored)).toBe(true);
    await vi.waitFor(() => expect(get(U.uploads).some((u) => u.importID === IMP)).toBe(true));
    const create = calls.find((c) => c.method === 'POST' && c.url === '/api/v1/uploads');
    expect(create?.headers['Upload-Metadata']).toContain('kind aW1wb3J0');
  });
});

describe('the stored record of an import', () => {
  it('a record whose intent is not an archive import is not kept', () => {
    const file = new File(['zipbytes'], 'photos.zip', { lastModified: LM });
    putRecords([
      rec(USER_A, 'photos.zip', file.size, HEAD, { importIntent: { source: 'url', onConflict: 'rename' } }),
      rec(USER_A, 'other.zip', 3, HEAD, { importIntent: { source: 'archive', onConflict: 'nope' } }),
      rec(USER_A, 'third.zip', 3, HEAD, { target: { folder: 'not-an-id' } }),
    ]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    expect(get(U.uploads)).toEqual([]);
  });

  it('an ordinary upload record has no intent, and its row has none', () => {
    putRecords([rec(USER_A, 'plain.txt', 3, HEAD, { importIntent: undefined, mime: 'text/plain' })]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    expect(get(U.uploads)[0].importIntent).toBeNull();
  });
});
