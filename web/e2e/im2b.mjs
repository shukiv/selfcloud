// SPDX-License-Identifier: AGPL-3.0-or-later

// The slice im2b checks (decision 98): an archive import that ends tells the person who started it. A member uploads a zip
// and starts its import through the API, as the import dialog does; the import finishes in the background; the member's bell
// count rises by one on the next load; the notifications page says how the import went, in English and then in Hebrew, and
// its line goes to the import's report address; and the mail of the finished import, sent by the worker, names the import's
// report. The mail is checked once: a person gets one notification mail an hour, so the Hebrew import is checked in the bell
// only, and its mail is covered by the server's tests.
import { setLanguage, sleep } from './media.mjs';

const q = (v) => JSON.stringify(v);

// crc32 is the zip's checksum of a buffer.
const CRC_TABLE = (() => {
  const t = new Uint32Array(256);
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    t[n] = c >>> 0;
  }
  return t;
})();
function crc32(buf) {
  let c = 0xffffffff;
  for (const b of buf) c = CRC_TABLE[(c ^ b) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

// storedZip builds a zip of uncompressed entries, [name, text] pairs; a name ending in "/" is a folder.
export function storedZip(entries) {
  const locals = [];
  const centrals = [];
  let offset = 0;
  for (const [name, text] of entries) {
    const nameBuf = Buffer.from(name, 'utf8');
    const data = Buffer.from(text, 'utf8');
    const crc = crc32(data);
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(20, 4);
    local.writeUInt16LE(0x21, 12);
    local.writeUInt32LE(crc, 14);
    local.writeUInt32LE(data.length, 18);
    local.writeUInt32LE(data.length, 22);
    local.writeUInt16LE(nameBuf.length, 26);
    const chunk = Buffer.concat([local, nameBuf, data]);
    locals.push(chunk);
    const central = Buffer.alloc(46);
    central.writeUInt32LE(0x02014b50, 0);
    central.writeUInt16LE(20, 4);
    central.writeUInt16LE(20, 6);
    central.writeUInt16LE(0x21, 14);
    central.writeUInt32LE(crc, 16);
    central.writeUInt32LE(data.length, 20);
    central.writeUInt32LE(data.length, 24);
    central.writeUInt16LE(nameBuf.length, 28);
    central.writeUInt32LE(offset, 42);
    centrals.push(Buffer.concat([central, nameBuf]));
    offset += chunk.length;
  }
  const cd = Buffer.concat(centrals);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(entries.length, 8);
  end.writeUInt16LE(entries.length, 10);
  end.writeUInt32LE(cd.length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, cd, end]);
}

// apiIn calls the signed-in member's own API, as the page does, and returns its status and JSON.
async function apiIn(page, method, path, body) {
  return page.evaluate(`(async () => {
    const me = await fetch('/api/v1/me', { credentials: 'same-origin', headers: { Accept: 'application/json' } }).then((x) => x.json());
    const headers = { Accept: 'application/json', 'Content-Type': 'application/json', 'X-CSRF-Token': me.csrf_token ?? '' };
    const r = await fetch(${q(path)}, { method: ${q(method)}, credentials: 'same-origin', headers, body: ${body === undefined ? 'undefined' : q(JSON.stringify(body))} });
    return { status: r.status, body: r.status === 204 ? null : await r.json().catch(() => null) };
  })()`);
}

// uploadIn sends the zip as an import archive, the way the upload tray does (tus: create, then one piece), and returns its ID.
async function uploadIn(page, name, zipBase64) {
  return page.evaluate(`(async () => {
    const csrf = (await fetch('/api/v1/me', { credentials: 'same-origin', headers: { Accept: 'application/json' } }).then((x) => x.json())).csrf_token ?? '';
    const bytes = Uint8Array.from(atob(${q(zipBase64)}), (c) => c.charCodeAt(0));
    const b64 = (s) => btoa(String.fromCharCode(...new TextEncoder().encode(s)));
    const meta = 'kind ' + b64('import') + ',name ' + b64(${q(name)});
    const common = { 'Tus-Resumable': '1.0.0', 'X-CSRF-Token': csrf };
    const created = await fetch('/api/v1/uploads', { method: 'POST', credentials: 'same-origin', headers: { ...common, 'Upload-Length': String(bytes.length), 'Upload-Metadata': meta } });
    if (created.status !== 201) throw new Error('create upload ' + created.status + ' ' + (await created.text()));
    const loc = new URL(created.headers.get('Location'), location.href).pathname;
    const sent = await fetch(loc, { method: 'PATCH', credentials: 'same-origin', headers: { ...common, 'Content-Type': 'application/offset+octet-stream', 'Upload-Offset': '0' }, body: bytes });
    if (sent.status !== 204) throw new Error('send upload ' + sent.status);
    return loc.split('/').pop();
  })()`);
}

// waitImport polls an import until it has ended, and returns it.
async function waitImport(page, impID, timeout = 90000) {
  const until = Date.now() + timeout;
  for (;;) {
    const r = await apiIn(page, 'GET', `/api/v1/imports/${impID}`);
    const state = r.body?.state;
    if (state === 'done' || state === 'failed' || state === 'cancelled') return r.body;
    if (Date.now() > until) throw new Error(`the import ${impID} did not end (state ${state})`);
    await sleep(500);
  }
}

// countOf reads the bell's count of unread notifications, through the API the bell reads.
async function unreadOf(page) {
  const r = await apiIn(page, 'GET', '/api/v1/notifications/unread');
  return r.body?.count ?? 0;
}

// lines are the notifications page's lines, as their text.
const lines = (page) =>
  page.evaluate(`[...document.querySelectorAll('[data-testid="notice"] button')].map((b) => b.textContent)`);

// im2bChecks runs the slice as the member. run.mjs leaves the browser signed in as the member; the checks end signed in as
// the member too, as the next checks of a full run expect.
export async function im2bChecks(h, args) {
  const { page, base, accountKey, accountID, memberID, MEMBER, sink } = { ...args, ...h };
  const failures = [];
  const step = async (label, fn) => {
    try {
      await fn();
    } catch (err) {
      failures.push(`${label}: ${err.message}`);
      console.log(`FAIL ${label}: ${err.message}`);
    }
  };
  const check = h.check;
  const errorsBefore = page.errors.length;

  // A folder the member may write to, where the imports go.
  const folder = (await h.api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'Import target' })).id;
  await h.api(base, 'PUT', `/api/v1/accounts/${accountID}/folders/${folder}/grants/${memberID}`, accountKey, { level: 'write' });

  await h.signOut(page).catch(() => undefined);
  await h.signIn(page, MEMBER);
  await page.goto(`${page.base}/files`);
  await page.waitFor(`!!document.querySelector('[data-testid="notifications-bell"]')`, 15000);
  await sleep(600);

  const archive = (name) => storedZip([[`${name}/`, ''], [`${name}/a.txt`, 'AAA'], ['notes.txt', 'hello']]).toString('base64');
  const started = {};

  await step('the member starts an import of a zip, and it finishes with its counts', async () => {
    started.en = await unreadOf(page);
    const upl = await uploadIn(page, 'photos.zip', archive('photos'));
    const r = await apiIn(page, 'POST', '/api/v1/imports', { source: 'archive', upload: upl, folder, on_conflict: 'rename' });
    check(r.status === 202 && typeof r.body?.id === 'string', `the import is started (${r.status})`);
    started.enID = r.body?.id;
    const done = await waitImport(page, started.enID);
    check(done.state === 'done' && done.files === 2, `the import finishes with its two files (${done.state}, ${done.files})`);
  });

  await step('the bell count rises by one, and the list says the import finished, with its archive and folder', async () => {
    await page.goto(`${page.base}/files`);
    await page.waitFor(`(document.querySelector('[data-testid="notifications-count"]')?.textContent ?? '0') === ${q(String(started.en + 1))}`, 20000);
    await page.evaluate(`document.querySelector('[data-testid="notifications-bell"]')?.click()`);
    await page.waitFor(`!!document.querySelector('[data-testid="notice"]')`, 15000);
    const first = (await lines(page))[0] ?? '';
    check(first.includes('Your import of photos.zip into Import target finished'), `the first line names the import (${first.slice(0, 140)})`);
    const body = await page.evaluate(`document.body.textContent`);
    check(!/imp_|nod_|ntf_/.test(body), 'no raw ID is on the page');
  });

  await step('the line goes to the report of the import', async () => {
    await page.evaluate(`[...document.querySelectorAll('[data-testid="notice"] button')].find((b) => b.textContent.includes('photos.zip'))?.click()`);
    await page.waitFor(`location.pathname === ${q(`/imports/${started.enID}`)}`, 15000);
    const where = await page.evaluate(`location.pathname`);
    check(where === `/imports/${started.enID}`, `the line opens the import's report (${where})`);
  });

  await step('the finished import is mailed to the member, with the link to its report', async () => {
    const until = Date.now() + 150000;
    let found;
    for (;;) {
      found = sink.messages.find((m) => m.to.includes(MEMBER.email) && m.data.includes(`/imports/${started.enID}`));
      if (found || Date.now() > until) break;
      await sleep(1000);
    }
    check(Boolean(found), 'the member is mailed the finished import with its report link');
    if (found) check(found.data.includes('is done'), 'the mail says the import is done');
  });

  // The Hebrew run: the same import, read with the page in Hebrew. Its mail is not checked here (one mail an hour).
  await step('in Hebrew the line reads as a sentence and goes to the same kind of report', async () => {
    await page.goto(`${page.base}/notifications`);
    await setLanguage(page, 'עברית');
    await page.waitFor(`document.documentElement.dir === 'rtl'`, 10000);
    const upl = await uploadIn(page, 'תמונות.zip', archive('תמונות'));
    const r = await apiIn(page, 'POST', '/api/v1/imports', { source: 'archive', upload: upl, folder, on_conflict: 'rename' });
    check(r.status === 202, `the Hebrew import is started (${r.status})`);
    started.heID = r.body?.id;
    const done = await waitImport(page, started.heID);
    check(done.state === 'done', `the Hebrew import finishes (${done.state})`);
    await page.goto(`${page.base}/notifications`);
    await page.waitFor(`(document.querySelectorAll('[data-testid="notice"] button').length) > 0`, 15000);
    // The browser wraps the name in invisible bidi marks, which are taken out before the words are compared.
    const hebrew = ((await lines(page)).find((t) => t.includes('תמונות.zip')) ?? '').replace(/[⁦-⁩]/g, '');
    check(hebrew.includes('הייבוא של תמונות.zip') && hebrew.includes('הסתיים'), `the Hebrew line is a Hebrew sentence (${hebrew.slice(0, 140)})`);
    await page.evaluate(`[...document.querySelectorAll('[data-testid="notice"] button')].find((b) => b.textContent.includes('תמונות.zip'))?.click()`);
    await page.waitFor(`location.pathname === ${q(`/imports/${started.heID}`)}`, 15000);
    await setLanguage(page, 'English');
  });

  await step('no console error was logged during the im2b checks', async () => {
    // A 403 from a route the member may not use is an answer the page reads on purpose: the list then says so in its own way.
    const fresh = page.errors.slice(errorsBefore).filter((e) => !(e.includes('403') && e.includes('/comments')));
    check(fresh.length === 0, `the browser logged no error in the im2b checks (${fresh.join(' | ') || 'none'})`);
  });

  // The run ends signed in as the member, whatever the checks did. The shell is opened first, so the account menu is there to sign out from.
  await page.goto(`${page.base}/files`);
  await h.signOut(page).catch(() => undefined);
  await h.signIn(page, MEMBER);
  if (failures.length > 0) throw new Error(`im2b checks failed: ${failures.join('; ')}`);
}