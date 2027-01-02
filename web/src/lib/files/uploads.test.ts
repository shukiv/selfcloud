// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { get } from '../store';
import { headFingerprint, sha256Base64 } from './digest';
import type { UploadItem } from './uploads';

// The upload manager reads window.localStorage and writes beforeunload, so the module is loaded after a
// window stub exists. Its imports reach the page's origin only through the stubbed window.
type Uploads = typeof import('./uploads');
let U: Uploads;
let session: typeof import('../session');

const LM = 1_700_000_000_000;
const USER_A = 'usr_aaaaaaaa';
const USER_B = 'usr_bbbbbbbb';
const FLD = 'fld_12345678';
const KEY = 'selfcloud.uploads';
const LAST_KEY = 'selfcloud.uploads.last';
// HEAD is a well-formed fingerprint for records that do not depend on the bytes.
const HEAD = 'a'.repeat(64);

let mem: Map<string, string>;

// FakeXHR answers the piece requests from a queue and keeps what was sent.
interface Reply {
  status: number;
  headers?: Record<string, string>;
  body?: string;
  // held keeps the piece in flight until the promise settles.
  held?: Promise<void>;
}
class FakeXHR {
  static sent: FakeXHR[] = [];
  static replies: Reply[] = [];
  headers: Record<string, string> = {};
  aborted = false;
  chunk: Blob | null = null;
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
    this.aborted = true;
    this.onabort?.();
  }
  send(chunk: Blob): void {
    this.chunk = chunk;
    FakeXHR.sent.push(this);
    const reply = FakeXHR.replies.shift() ?? { status: 500 };
    const answer = () => {
      if (this.aborted) return;
      this.status = reply.status;
      this.responseText = reply.body ?? '';
      for (const [k, v] of Object.entries(reply.headers ?? {})) this.resp[k.toLowerCase()] = v;
      this.onload?.();
    };
    if (reply.held) void reply.held.then(answer);
    else queueMicrotask(answer);
  }
}

// rec is a stored record in the shape the client writes.
function rec(user: string, name: string, size: number, head: string, url = '/api/v1/uploads/upl_1') {
  return { user, name, size, lastModified: LM, mime: 'text/plain', target: { folder: FLD }, url, onConflict: 'fail', head };
}
function putRecords(list: unknown[]): void {
  mem.set(KEY, JSON.stringify(list));
}
function storedRecords(): Array<{ user: string; url: string; name: string; cleanedFolder?: unknown }> {
  return JSON.parse(mem.get(KEY) ?? '[]');
}

function signOut(m: InstanceType<Uploads['UploadManager']>): void {
  session.beginSignOut();
  try {
    m.bind(null);
  } finally {
    session.endSignOut();
  }
}

function stubFetch(handler: (method: string, url: string) => Response): string[] {
  const calls: string[] = [];
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const method = init?.method ?? 'GET';
    calls.push(`${method} ${url}`);
    return handler(method, url);
  });
  return calls;
}

beforeAll(async () => {
  vi.stubGlobal('window', { localStorage: undefined, addEventListener() {}, removeEventListener() {}, location: { href: 'http://localhost/' } });
  U = await import('./uploads');
  session = await import('../session');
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
    location: { href: 'http://localhost/' },
  });
  FakeXHR.sent = [];
  FakeXHR.replies = [];
  vi.stubGlobal('XMLHttpRequest', FakeXHR);
});

afterEach(() => vi.unstubAllGlobals());

describe('stored records', () => {
  it('keeps only records of the shape the client writes, for the user who owns them', async () => {
    const good = rec(USER_A, 'a.txt', 4, HEAD);
    putRecords([
      good,
      rec(USER_A, 'bad-url.txt', 4, HEAD, '/api/v1/uploads/../../admin'),
      rec(USER_A, 'absolute.txt', 4, HEAD, 'https://evil.example/api/v1/uploads/upl_1'),
      rec(USER_A, 'encoded.txt', 4, HEAD, '/api/v1/uploads/..%2Fadmin'),
      { ...rec(USER_A, 'bad-folder.txt', 4, HEAD), target: { folder: '../fld' } },
      { ...rec(USER_A, 'bad-parent.txt', 4, HEAD), target: { folder: FLD, parent: 'nod_<script>' } },
      { ...rec(USER_A, 'bad-path.txt', 4, HEAD), target: { folder: FLD, path: 'relative' } },
      rec(USER_A, 'negative.txt', -1, HEAD),
      rec(USER_A, 'fraction.txt', 1.5, HEAD),
      rec(USER_A, 'empty-head.txt', 4, ''),
      rec(USER_A, 'bad-head.txt', 4, 'not-hex'),
      { ...rec(USER_A, 'bad-mode.txt', 4, HEAD), onConflict: 'overwrite' },
      { ...rec(USER_A, 'control\u0007.txt', 4, HEAD) },
      rec(USER_B, 'theirs.txt', 4, HEAD),
      'not a record',
      null,
    ]);
    expect(U.readRecords(USER_A).map((r) => r.name)).toEqual(['a.txt']);
    expect(U.readRecords(USER_B).map((r) => r.name)).toEqual(['theirs.txt']);
    expect(U.readRecords(null)).toEqual([]);
  });

  it('a record without a fingerprint is not kept: its file starts a fresh upload', () => {
    putRecords([rec(USER_A, 'no-head.txt', 4, '')]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    expect(U.readRecords(USER_A)).toEqual([]);
    expect(get(U.uploads)).toEqual([]);
  });

  it('shows only the signed-in user\'s uploads, and a sign-out removes them from this browser', () => {
    putRecords([rec(USER_A, 'a.txt', 1, HEAD), rec(USER_B, 'b.txt', 1, HEAD, '/api/v1/uploads/upl_b')]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    expect(get(U.uploads).map((u) => u.name)).toEqual(['a.txt']);
    expect(get(U.uploads)[0].status).toBe('interrupted');

    signOut(m);
    expect(get(U.uploads)).toEqual([]);
    expect(storedRecords().map((r) => r.name)).toEqual(['b.txt']);
  });
});

describe('resuming', () => {
  it('an upload whose bytes are all in resumes as awaiting_name, never done', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    putRecords([rec(USER_A, 'a.txt', file.size, await headFingerprint(file))]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    const id = get(U.uploads)[0].id;
    const calls = stubFetch(
      () =>
        new Response(null, {
          status: 200,
          headers: { 'Upload-Offset': String(file.size), 'Selfcloud-Upload-State': 'awaiting_commit' },
        }),
    );

    expect(await m.attach(id, file)).toBe(true);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('awaiting_name'));
    expect(get(U.uploads)[0].status).not.toBe('done');
    expect(get(U.uploads)[0].nodeID).toBeNull();
    expect(calls).toEqual(['HEAD /api/v1/uploads/upl_1']);
    expect(FakeXHR.sent).toEqual([]);
  });

  it('a HEAD that says the upload completed ends it done with the file, and sends no piece', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    putRecords([rec(USER_A, 'a.txt', file.size, await headFingerprint(file))]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    const id = get(U.uploads)[0].id;
    const calls = stubFetch(
      () =>
        new Response(null, {
          status: 200,
          headers: { 'Upload-Offset': String(file.size), 'Selfcloud-Upload-State': 'completed', 'Selfcloud-Node-ID': 'nod_made' },
        }),
    );

    expect(await m.attach(id, file)).toBe(true);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    expect(get(U.uploads)[0].nodeID).toBe('nod_made');
    expect(calls).toEqual(['HEAD /api/v1/uploads/upl_1']);
    expect(FakeXHR.sent).toEqual([]);
    expect(storedRecords()).toEqual([]);
  });

  it('an interrupted cleaned upload accepts the picked file whose raw name still holds the invisible character', async () => {
    const file = new File(['hello world'], 'a\u200bb.txt', { lastModified: LM });
    putRecords([rec(USER_A, 'ab.txt', file.size, await headFingerprint(file))]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    const id = get(U.uploads)[0].id;
    const calls = stubFetch(() => new Response(null, { status: 200, headers: { 'Upload-Offset': '0' } }));
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': '11', 'Selfcloud-Node-ID': 'nod_res00001' } }];

    expect(await m.attach(id, file)).toBe(true);
    expect(calls).toEqual(['HEAD /api/v1/uploads/upl_1']);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
  });

  it('an interrupted cleaned upload still refuses a file of another name', async () => {
    const other = new File(['hello world'], 'zz.txt', { lastModified: LM });
    putRecords([rec(USER_A, 'ab.txt', other.size, await headFingerprint(other))]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    const id = get(U.uploads)[0].id;
    const calls = stubFetch(() => new Response(null, { status: 200, headers: { 'Upload-Offset': '0' } }));

    expect(await m.attach(id, other)).toBe(false);
    expect(calls).toEqual([]);
  });

  it('a file whose first MiB differs from the stored upload starts a new upload, and the old one is dropped', async () => {
    const old = new File(['hello world'], 'a.txt', { lastModified: LM });
    putRecords([rec(USER_A, 'a.txt', old.size, await headFingerprint(old))]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    const id = get(U.uploads)[0].id;
    const other = new File(['HELLO WORLD'], 'a.txt', { lastModified: LM });
    const calls = stubFetch((method) =>
      method === 'POST'
        ? new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_new' } })
        : new Response(null, { status: 204 }),
    );
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': '11', 'Selfcloud-Node-ID': 'nod_new00001' } }];

    expect(await m.attach(id, other)).toBe(true);
    expect(calls).toContain('DELETE /api/v1/uploads/upl_1');
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    expect(calls).toContain('POST /api/v1/uploads');
    expect(storedRecords().some((r) => r.url === '/api/v1/uploads/upl_1')).toBe(false);
  });

  it('a file with the stored fingerprint resumes the stored upload', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    putRecords([rec(USER_A, 'a.txt', file.size, await headFingerprint(file))]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    const id = get(U.uploads)[0].id;
    stubFetch(() => new Response(null, { status: 200, headers: { 'Upload-Offset': '0' } }));
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': '11', 'Selfcloud-Node-ID': 'nod_res00001' } }];

    expect(await m.attach(id, file)).toBe(true);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    expect(get(U.uploads)[0].url).toBe('/api/v1/uploads/upl_1');
  });
});

describe('sending pieces', () => {
  it('a piece carries its SHA-256, and the answer with a node ID makes the upload done', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch(() => new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_new' } }));
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': '11', 'Selfcloud-Node-ID': 'nod_done0001' } }];

    m.add([{ file, target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    expect(get(U.uploads)[0].nodeID).toBe('nod_done0001');
    expect(FakeXHR.sent[0].headers['Upload-Checksum']).toBe(`sha256 ${await sha256Base64(file)}`);
    expect(FakeXHR.sent[0].headers['Upload-Checksum']).toBe(
      'sha256 uU0nuZNNPgilLlLX2n2r+sSE7+N6U4DukIj3rOLvzek=',
    );
    expect(storedRecords()).toEqual([]);
  });

  it('all bytes in without a node ID ends in awaiting_name, not done', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch(() => new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_new' } }));
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': '11' } }];

    m.add([{ file, target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('awaiting_name'));
    expect(get(U.uploads)[0].nodeID).toBeNull();
    expect(storedRecords().map((r) => r.url)).toEqual(['/api/v1/uploads/upl_new']);
  });

  it('a piece refused for its checksum is read again once, then sent again', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    const calls = stubFetch((method) =>
      method === 'POST'
        ? new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_new' } })
        : new Response(null, { status: 200, headers: { 'Upload-Offset': '0' } }),
    );
    FakeXHR.replies = [
      { status: 460, body: JSON.stringify({ error: { code: 'checksum_mismatch', message: 'x' } }) },
      { status: 204, headers: { 'Upload-Offset': '11', 'Selfcloud-Node-ID': 'nod_ret00001' } },
    ];

    m.add([{ file, target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    expect(FakeXHR.sent).toHaveLength(2);
    expect(calls.filter((c) => c.startsWith('HEAD'))).toHaveLength(1);
  });

  it('a piece refused twice fails the upload', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch((method) =>
      method === 'POST'
        ? new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_new' } })
        : new Response(null, { status: 200, headers: { 'Upload-Offset': '0' } }),
    );
    const refused = { status: 460, body: JSON.stringify({ error: { code: 'checksum_mismatch', message: 'x' } }) };
    FakeXHR.replies = [refused, refused];

    m.add([{ file, target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('failed'));
    expect(get(U.uploads)[0].error?.code).toBe('checksum_mismatch');
  });

  it('a piece the server saw the client leave (499) is sent again from its offset', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch((method) =>
      method === 'POST'
        ? new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_new' } })
        : new Response(null, { status: 200, headers: { 'Upload-Offset': '0' } }),
    );
    FakeXHR.replies = [
      { status: 499, body: JSON.stringify({ error: { code: 'internal', message: 'client went away' } }) },
      { status: 204, headers: { 'Upload-Offset': '11', 'Selfcloud-Node-ID': 'nod_t4990001' } },
    ];

    m.add([{ file, target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'), { timeout: 5000 });
    expect(FakeXHR.sent).toHaveLength(2);
  });

  it('a piece refused as locked is sent again from the server\'s offset', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch((method) =>
      method === 'POST'
        ? new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_new' } })
        : new Response(null, { status: 200, headers: { 'Upload-Offset': '0' } }),
    );
    FakeXHR.replies = [
      {
        status: 409,
        body: JSON.stringify({ error: { code: 'locked', message: 'another request is writing this upload' } }),
      },
      { status: 204, headers: { 'Upload-Offset': '11', 'Selfcloud-Node-ID': 'nod_lock0001' } },
    ];

    m.add([{ file, target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'), { timeout: 5000 });
    expect(FakeXHR.sent).toHaveLength(2);
  });
});

describe('a name taken at creation (fu4)', () => {
  const taken = { error: { code: 'conflict', message: 'taken', details: {} } };

  it('asks the question, and sends no piece', async () => {
    const file = new File(['hello world'], 'q4-clear-111327.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch(() => new Response(JSON.stringify(taken), { status: 409 }));

    m.add([{ file, target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('conflict'));
    expect(get(U.conflictAsk)).toBe('q4-clear-111327.txt');
    expect(FakeXHR.sent).toHaveLength(0);
  });

  it('cancelling that row ends its question, so no dialog is left with nothing to answer', async () => {
    const file = new File(['hello world'], 'q4-clear-111327.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch(() => new Response(JSON.stringify(taken), { status: 409 }));

    m.add([{ file, target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('conflict'));
    await m.cancel(get(U.uploads)[0].id);
    expect(get(U.uploads)[0].status).toBe('cancelled');
    expect(get(U.conflictAsk)).toBeNull();
  });
});

describe('one resume record for each target', () => {
  it('two uploads of one name, size and time into two folders keep two records, and finishing one keeps the other', async () => {
    const FLD2 = 'fld_87654321';
    const m = new U.UploadManager();
    m.bind(USER_A);
    let made = 0;
    stubFetch((method) =>
      method === 'POST'
        ? new Response(null, { status: 201, headers: { Location: `/api/v1/uploads/upl_n${++made}` } })
        : new Response(null, { status: 204 }),
    );
    m.add([
      { file: new File(['hello world'], 'same.txt', { lastModified: LM }), target: { folder: FLD } },
      { file: new File(['hello world'], 'same.txt', { lastModified: LM }), target: { folder: FLD2 } },
    ]);
    await vi.waitFor(() => expect(storedRecords()).toHaveLength(2));
    const [first, second] = get(U.uploads);
    expect(first.target.folder).toBe(FLD);

    await m.cancel(first.id);
    const left = storedRecords();
    expect(left).toHaveLength(1);
    expect((left[0] as unknown as { target: { folder: string } }).target.folder).toBe(second.target.folder);
    m.halt();
  });
});

describe('resume records when a session ends', () => {
  const record = rec(USER_A, 'a.txt', 1, HEAD);
  let m: InstanceType<Uploads['UploadManager']>;

  beforeEach(() => {
    m = new U.UploadManager();
    m.bind(USER_A);
    putRecords([record]);
  });

  it('keeps the upload for the same user to resume after the server ends the session', () => {
    m.bind(null);
    expect(mem.get(LAST_KEY)).toBe(USER_A);
    expect(storedRecords()).toEqual([record]);
    expect(get(U.uploads)).toEqual([]);

    m.bind(USER_A);
    expect(storedRecords()).toEqual([record]);
    expect(get(U.uploads)).toMatchObject([{ name: record.name, url: record.url, status: 'interrupted' }]);
  });

  it('removes the record on explicit sign-out', () => {
    expect(mem.get(LAST_KEY)).toBe(USER_A);
    signOut(m);
    expect(mem.has(LAST_KEY)).toBe(false);
    expect(storedRecords()).toEqual([]);
  });

  it('removes the record when another user signs in after the server ends the session', () => {
    m.bind(null);
    expect(storedRecords()).toEqual([record]);

    m.bind(USER_B);
    expect(storedRecords()).toEqual([]);
    expect(get(U.uploads)).toEqual([]);
  });
});

describe('resume records after a reload', () => {
  const record = rec(USER_A, 'a.txt', 1, HEAD);

  beforeEach(() => {
    mem.set(LAST_KEY, USER_A);
    putRecords([record]);
  });

  it('removes the previous record when someone else signs in', () => {
    const m = new U.UploadManager();
    m.bind(USER_B);
    expect(storedRecords()).toEqual([]);
    expect(mem.get(LAST_KEY)).toBe(USER_B);
  });

  it('shows the interrupted upload when the same user signs in', () => {
    const m = new U.UploadManager();
    m.bind(USER_A);
    expect(storedRecords()).toEqual([record]);
    expect(get(U.uploads)).toMatchObject([{ name: record.name, url: record.url, status: 'interrupted' }]);
  });

  it.each(['junk', 'junk!'])('keeps unrelated records when the stored user is %s', (user) => {
    mem.set(LAST_KEY, user);
    const m = new U.UploadManager();
    m.bind(USER_B);
    expect(storedRecords()).toEqual([record]);
  });
});

describe('a change of user', () => {
  it('drops the previous user\'s records, and keeps them when the same user binds again', () => {
    putRecords([rec(USER_A, 'a.txt', 1, HEAD), rec(USER_B, 'b.txt', 1, HEAD, '/api/v1/uploads/upl_b')]);
    const m = new U.UploadManager();
    m.bind(USER_A);
    m.bind(USER_A);
    expect(storedRecords().map((r) => r.name)).toEqual(['a.txt', 'b.txt']);
    m.bind(USER_B);
    expect(storedRecords().map((r) => r.name)).toEqual(['b.txt']);
    expect(get(U.uploads).map((u) => u.name)).toEqual(['b.txt']);
  });
});

describe.each([
  ['replace', 'replace'],
  ['skip', 'skipped'],
] as const)('"do this for the rest" with %s belongs to its own add call', (choice, after) => {
  const taken = { error: { code: 'conflict', message: 'taken', details: {} } };
  const mk = (name: string) => new File(['hello world'], name, { lastModified: LM });
  // The manager is halted after each test: a row re-driven after its answer must not publish into the next test's store.
  let mgr: InstanceType<Uploads['UploadManager']> | null = null;
  afterEach(() => mgr?.halt());
  const setup = () => {
    const m = new U.UploadManager();
    mgr = m;
    m.bind(USER_A);
    stubFetch(() => new Response(JSON.stringify(taken), { status: 409 }));
    return m;
  };
  const row = (name: string) => get(U.uploads).find((u) => u.name === name)!;
  const settled = (name: string) => (choice === 'replace' ? row(name).onConflict === 'replace' : row(name).status === after);

  it('applies to the rest of the same add call', async () => {
    const m = setup();
    m.add([{ file: mk('a1.txt'), target: { folder: FLD } }, { file: mk('a2.txt'), target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.conflictAsk)).toBe('a1.txt'), { timeout: 5000 });
    await vi.waitFor(() => expect(row('a2.txt').status).toBe('conflict'), { timeout: 5000 });
    m.answerConflict(choice, true);
    expect(get(U.conflictAsk)).toBeNull();
    expect(settled('a2.txt')).toBe(true);
  });

  it('is not applied to a second add call made while the first runs', async () => {
    const m = setup();
    m.add([{ file: mk('a1.txt'), target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.conflictAsk)).toBe('a1.txt'), { timeout: 5000 });
    m.add([{ file: mk('b1.txt'), target: { folder: FLD } }]);
    await vi.waitFor(() => expect(row('b1.txt').status).toBe('conflict'), { timeout: 5000 });
    m.answerConflict(choice, true);
    expect(get(U.conflictAsk)).toBe('b1.txt');
    expect(row('b1.txt').status).toBe('conflict');
  });

  it('is not applied to an add call made after the batch finished', async () => {
    const m = setup();
    m.add([{ file: mk('a1.txt'), target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.conflictAsk)).toBe('a1.txt'), { timeout: 5000 });
    m.answerConflict(choice, true);
    await vi.waitFor(() => expect(get(U.conflictAsk)).toBeNull(), { timeout: 5000 });
    m.clearFinished();
    m.add([{ file: mk('c1.txt'), target: { folder: FLD } }]);
    await vi.waitFor(() => expect(get(U.conflictAsk)).toBe('c1.txt'), { timeout: 5000 });
  });
});

describe('a drop link transport', () => {
  it('a drop upload is done when its last piece is taken, though the server names no node to a visitor', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    let list: Array<{ status: string; nodeID: string | null }> = [];
    const m = new U.UploadManager(() => Date.now(), {
      bearer: () => 'scl_visitor',
      metadata: () => ({ name: 'a.txt' }),
      fresh: async () => {},
      sink: (items) => {
        list = items;
      },
    });
    stubFetch((method) =>
      method === 'POST'
        ? new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_drop' } })
        : new Response(null, { status: 204 }),
    );
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': '11' } }];

    m.add([{ file, target: { folder: '' } }]);
    await vi.waitFor(() => expect(list[0]?.status).toBe('done'));
    expect(list[0].nodeID).toBeNull();
  });
});

describe('a pause then a resume while the upload runs', () => {
  it('makes one upload on the server when the first run still waits on its credential', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    let reached!: () => void;
    const atFresh = new Promise<void>((r) => (reached = r));
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    let list: UploadItem[] = [];
    let finished = 0;
    const m = new U.UploadManager(() => Date.now(), {
      bearer: () => 'scl_visitor',
      metadata: () => ({ name: 'a.txt' }),
      fresh: async () => {
        reached();
        await held;
      },
      sink: (items) => {
        if (items[0]?.status === 'done' && list[0]?.status !== 'done') finished++;
        list = items;
      },
    });
    const calls = stubFetch(() => new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_one' } }));
    FakeXHR.replies = [
      { status: 204, headers: { 'Upload-Offset': '11' } },
      { status: 204, headers: { 'Upload-Offset': '11' } },
    ];
    m.add([{ file, target: { folder: '' } }]);
    await atFresh;
    m.pause(list[0].id);
    m.resume(list[0].id);
    release();
    await vi.waitFor(() => expect(list[0].status).toBe('done'));
    await new Promise((r) => setTimeout(r, 50)); // a second run would send its own requests by now
    expect(calls).toEqual(['POST /api/v1/uploads']);
    expect(FakeXHR.sent).toHaveLength(1);
    expect(finished).toBe(1);
    expect(list[0].status).toBe('done');
  });

  it('sends a piece once when the first run still waits on its credential before that piece', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    let asked = 0;
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    let list: UploadItem[] = [];
    const m = new U.UploadManager(() => Date.now(), {
      bearer: () => 'scl_visitor',
      metadata: () => ({ name: 'a.txt' }),
      // The first ask is before the creation, the second before the piece.
      fresh: async () => {
        if (++asked === 2) await held;
      },
      sink: (items) => {
        list = items;
      },
    });
    const calls = stubFetch((method) =>
      method === 'POST'
        ? new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_one' } })
        : new Response(null, { status: 200, headers: { 'Upload-Offset': '0' } }),
    );
    // The piece stays in flight long enough for both runs to reach it.
    let answer!: () => void;
    const slow = new Promise<void>((r) => (answer = r));
    FakeXHR.replies = [
      { status: 204, headers: { 'Upload-Offset': '11' }, held: slow },
      { status: 204, headers: { 'Upload-Offset': '11' }, held: slow },
    ];
    m.add([{ file, target: { folder: '' } }]);
    await vi.waitFor(() => expect(asked).toBe(2));
    m.pause(list[0].id);
    m.resume(list[0].id);
    release();
    await new Promise((r) => setTimeout(r, 100));
    answer();
    await vi.waitFor(() => expect(list[0].status).toBe('done'));
    await new Promise((r) => setTimeout(r, 50));
    expect(calls).toEqual(['POST /api/v1/uploads', 'HEAD /api/v1/uploads/upl_one']);
    expect(FakeXHR.sent.map((x) => x.headers['Upload-Offset'])).toEqual(['0']);
  });

  it('goes on with one stream of pieces when a piece was in flight', async () => {
    const text = 'a'.repeat(1024) + 'b'.repeat(1024) + 'c'.repeat(10);
    const file = new File([text], 'a.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.setChunkSize(1024);
    m.bind(USER_A);
    const calls = stubFetch((method) =>
      method === 'POST'
        ? new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_new' } })
        : new Response(null, { status: 200, headers: { 'Upload-Offset': '1024' } }),
    );
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    FakeXHR.replies = [
      { status: 204, headers: { 'Upload-Offset': '1024' } },
      { status: 204, headers: { 'Upload-Offset': '2048' }, held },
      { status: 204, headers: { 'Upload-Offset': '2048' } },
      { status: 204, headers: { 'Upload-Offset': '2058', 'Selfcloud-Node-ID': 'nod_done0001' } },
    ];
    m.add([{ file, target: { folder: FLD } }]);
    await vi.waitFor(() => expect(FakeXHR.sent).toHaveLength(2));
    const id = get(U.uploads)[0].id;
    m.pause(id);
    m.resume(id);
    release();
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    await new Promise((r) => setTimeout(r, 50));
    expect(calls).toEqual(['POST /api/v1/uploads', 'HEAD /api/v1/uploads/upl_new']);
    // The paused piece was aborted; every other piece went out once, in order, and together they are the file.
    expect(FakeXHR.sent.map((x) => x.aborted)).toEqual([false, true, false, false]);
    const taken = FakeXHR.sent.filter((x) => !x.aborted);
    expect(taken.map((x) => x.headers['Upload-Offset'])).toEqual(['0', '1024', '2048']);
    expect(await new Blob(taken.map((x) => x.chunk!)).text()).toBe(text);
  });
});

describe('a creation request still under way', () => {
  // heldCreation starts one upload whose first POST waits for answer; later requests are answered at once.
  async function heldCreation() {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    let answer!: (res: Response) => void;
    const first = new Promise<Response>((r) => (answer = r));
    const calls: string[] = [];
    let made = 0;
    vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET';
      calls.push(`${method} ${url}`);
      if (method !== 'POST') return Promise.resolve(new Response(null, { status: 204 }));
      made++;
      return made === 1 ? first : Promise.resolve(created(`upl_${made}`));
    });
    const last = { status: 204, headers: { 'Upload-Offset': '11', 'Selfcloud-Node-ID': 'nod_done0001' } };
    FakeXHR.replies = [last, { ...last }];
    m.add([{ file, target: { folder: FLD } }]);
    await vi.waitFor(() => expect(calls).toEqual(['POST /api/v1/uploads']));
    return { m, id: get(U.uploads)[0].id, calls, answer };
  }
  const created = (id: string) => new Response(null, { status: 201, headers: { Location: `/api/v1/uploads/${id}` } });
  const settle = () => new Promise((r) => setTimeout(r, 100));

  it('is shared by the run a pause and a resume start: one upload is made', async () => {
    const { m, id, calls, answer } = await heldCreation();
    m.pause(id);
    m.resume(id);
    await settle(); // the second run reaches the creation too
    answer(created('upl_1'));
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    await settle();
    expect(calls).toEqual(['POST /api/v1/uploads']);
    expect(FakeXHR.sent).toHaveLength(1);
    expect(storedRecords()).toEqual([]);
  });

  it('ends the upload it makes when the item was cancelled meanwhile', async () => {
    const { m, id, calls, answer } = await heldCreation();
    const cancelled = m.cancel(id);
    answer(created('upl_1'));
    await cancelled;
    await settle();
    expect(calls).toEqual(['POST /api/v1/uploads', 'DELETE /api/v1/uploads/upl_1']);
    expect(FakeXHR.sent).toEqual([]);
    expect(get(U.uploads)[0].status).toBe('cancelled');
    expect(storedRecords()).toEqual([]);
  });

  it('leaves a paused item paused when it fails, and a resume makes one new upload', async () => {
    const { m, id, calls, answer } = await heldCreation();
    m.pause(id);
    answer(new Response(null, { status: 500 }));
    await settle();
    expect(get(U.uploads)[0].status).toBe('paused');
    m.resume(id);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    expect(calls).toEqual(['POST /api/v1/uploads', 'POST /api/v1/uploads']);
    expect(FakeXHR.sent).toHaveLength(1);
  });
});

describe('a halted manager', () => {
  it('sends nothing more: an upload waiting on its credential is not created after halt', async () => {
    const file = new File(['hello world'], 'a.txt', { lastModified: LM });
    let reached!: () => void;
    const atFresh = new Promise<void>((r) => (reached = r));
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    const m = new U.UploadManager(() => Date.now(), {
      bearer: () => 'scl_visitor',
      metadata: () => ({ name: 'a.txt' }),
      fresh: async () => {
        reached();
        await held;
      },
      sink: () => {},
    });
    const calls = stubFetch(() => new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_late' } }));
    m.add([{ file, target: { folder: '' } }]);
    await atFresh; // the upload is on its way to its creation request
    m.halt();
    release();
    await new Promise((r) => setTimeout(r, 50));
    expect(calls).toEqual([]);
    expect(FakeXHR.sent).toEqual([]);
  });
});

describe('a changed list reaches the store at once', () => {
  it('a refused name publishes a new list holding its failed row', () => {
    const m = new U.UploadManager();
    m.bind(USER_A);
    const seen: UploadItem[][] = [];
    const stop = U.uploads.subscribe((v) => seen.push(v));
    try {
      const before = seen[seen.length - 1];
      const file = new File(['x'], '..\u200b');
      m.refuseName(file, FLD, { at: '..<U+200B>', folder: true, problem: 'dot' });
      const after = seen[seen.length - 1];
      expect(seen).toHaveLength(2);
      expect(after).not.toBe(before);
      expect(after.filter((r) => r.nameRefusal)).toHaveLength(1);
      expect(after[0].nameRefusal?.problem).toBe('dot');
    } finally {
      stop();
    }
  });

  it('add publishes a new list holding the queued rows', async () => {
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch(() => new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_new' } }));
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': '11', 'Selfcloud-Node-ID': 'nod_add00001' } }];
    const seen: UploadItem[][] = [];
    const stop = U.uploads.subscribe((v) => seen.push(v));
    try {
      const before = seen[seen.length - 1];
      const file = new File(['hello world'], 'a.txt', { lastModified: LM });
      m.add([{ file, target: { folder: FLD } }]);
      const after = seen[seen.length - 1];
      expect(after).not.toBe(before);
      expect(after.map((r) => r.name)).toContain('a.txt');
      await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('done'));
    } finally {
      stop();
    }
  });
});

describe('a local name refused before any request', () => {
  it('is a failed row with its reason, no error and no retry, and is never stored', () => {
    const m = new U.UploadManager();
    m.bind(USER_A);
    const file = new File(['x'], '..\u200b');
    m.refuseName(file, FLD, { at: '..<U+200B>', folder: true, problem: 'dot' });
    const row = get(U.uploads)[0];
    expect(row.status).toBe('failed');
    expect(row.nameRefusal).toEqual({ at: '..<U+200B>', folder: true, problem: 'dot' });
    expect(row.error).toBeNull();
    expect(row.target).toEqual({ folder: FLD });
    expect(row.name).toBe(file.name);
    expect(row.size).toBe(file.size);
    expect(storedRecords()).toEqual([]);

    m.retry(row.id);
    expect(get(U.uploads)[0].status).toBe('failed');
  });
});

describe('a cleaned name flag in the store', () => {
  it('keeps true and drops any other value', () => {
    putRecords([
      { ...rec(USER_A, 'a.txt', 4, HEAD), cleaned: true },
      { ...rec(USER_A, 'b.txt', 4, HEAD, '/api/v1/uploads/upl_2'), cleaned: 'x' },
    ]);
    const records = U.readRecords(USER_A);
    expect(records.find((r) => r.name === 'a.txt')?.cleaned).toBe(true);
    expect(records.find((r) => r.name === 'b.txt')?.cleaned).toBeUndefined();
  });
});

describe('a cleaned folder name in the store', () => {
  it('survives the round trip through the store', async () => {
    const file = new File(['hello world'], 'ab.txt', { lastModified: LM });
    const m = new U.UploadManager();
    m.bind(USER_A);
    stubFetch(() => new Response(null, { status: 201, headers: { Location: '/api/v1/uploads/upl_new' } }));
    FakeXHR.replies = [{ status: 204, headers: { 'Upload-Offset': '11' } }];

    m.add([{ file, target: { folder: FLD }, name: 'ab.txt', cleaned: true, cleanedFolder: 'cd' }]);
    await vi.waitFor(() => expect(get(U.uploads)[0].status).toBe('awaiting_name'));
    expect(storedRecords()[0].cleanedFolder).toBe('cd');

    const again = new U.UploadManager();
    again.bind(USER_A);
    expect(get(U.uploads)[0].cleanedFolder).toBe('cd');
  });

  it('drops an empty folder name, one holding a control character, and one longer than 255', () => {
    putRecords([
      { ...rec(USER_A, 'a.txt', 4, HEAD), cleanedFolder: '' },
      { ...rec(USER_A, 'b.txt', 4, HEAD, '/api/v1/uploads/upl_2'), cleanedFolder: 'x\u0001y' },
      { ...rec(USER_A, 'c.txt', 4, HEAD, '/api/v1/uploads/upl_3'), cleanedFolder: 'a'.repeat(256) },
      { ...rec(USER_A, 'd.txt', 4, HEAD, '/api/v1/uploads/upl_4'), cleanedFolder: 'd'.repeat(255) },
    ]);
    const records = U.readRecords(USER_A);
    expect(records.find((r) => r.name === 'a.txt')?.cleanedFolder).toBeUndefined();
    expect(records.find((r) => r.name === 'b.txt')?.cleanedFolder).toBeUndefined();
    expect(records.find((r) => r.name === 'c.txt')?.cleanedFolder).toBeUndefined();
    expect(records.find((r) => r.name === 'd.txt')?.cleanedFolder).toBe('d'.repeat(255));
  });
});
