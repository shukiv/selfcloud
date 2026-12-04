// SPDX-License-Identifier: AGPL-3.0-or-later

// The web part of the archive import (decision 92, slice im2), run inside the shared end-to-end run (run.mjs) on its shared page,
// signed in as the member, or alone with SELFCLOUD_E2E_ONLY=im2. The member imports archives through the Import dialog: a zip into
// My files, and a tar.gz into a team space. The progress page reaches done, and Open folder lists what was written. A paused
// import is resumed, a cancelled one leaves nothing behind, a second import of an archive already written reports what it
// skipped, and the archive cap refuses the next dialog archive with its sentence. The owner's switch off hides Import, and the
// phone width, Hebrew, dark and Escape are checked on the same pages.
//
// The archives are made here, in the run's temporary directory. The steps the browser does not need to show (the uploads of the
// held archives, the pause) go through the member's own session from Node, with the CSRF token the session carries.
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { gzipSync } from 'node:zlib';
import { setLanguage, setPhone, setTheme } from './media.mjs';

// The tus chunk limit the run sets (upload.max_chunk_size is 1MiB).
const CHUNK = 1024 * 1024;

const TABLE = Array.from({ length: 256 }, (_, n) => {
  let c = n;
  for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
  return c >>> 0;
});
function crc32(buf) {
  let crc = 0xffffffff;
  for (const b of buf) crc = TABLE[(crc ^ b) & 0xff] ^ (crc >>> 8);
  return (crc ^ 0xffffffff) >>> 0;
}

// makeZip writes a zip of stored entries: each local header with its bytes, then the central directory.
export function makeZip(entries) {
  const parts = [];
  const central = [];
  let offset = 0;
  for (const e of entries) {
    const name = Buffer.from(e.name, 'utf8');
    const data = Buffer.from(e.data, 'utf8');
    const crc = crc32(data);
    const lh = Buffer.alloc(30);
    lh.writeUInt32LE(0x04034b50, 0);
    lh.writeUInt16LE(20, 4);
    lh.writeUInt16LE(0x21, 12);
    lh.writeUInt32LE(crc, 14);
    lh.writeUInt32LE(data.length, 18);
    lh.writeUInt32LE(data.length, 22);
    lh.writeUInt16LE(name.length, 26);
    parts.push(lh, name, data);
    const ch = Buffer.alloc(46);
    ch.writeUInt32LE(0x02014b50, 0);
    ch.writeUInt16LE(20, 4);
    ch.writeUInt16LE(20, 6);
    ch.writeUInt16LE(0x21, 14);
    ch.writeUInt32LE(crc, 16);
    ch.writeUInt32LE(data.length, 20);
    ch.writeUInt32LE(data.length, 24);
    ch.writeUInt16LE(name.length, 28);
    ch.writeUInt32LE(offset, 42);
    central.push(ch, name);
    offset += 30 + name.length + data.length;
  }
  const cdir = Buffer.concat(central);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(entries.length, 8);
  end.writeUInt16LE(entries.length, 10);
  end.writeUInt32LE(cdir.length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...parts, cdir, end]);
}

// tarHeader is one 512-byte ustar header for a regular file.
function tarHeader(name, size) {
  const h = Buffer.alloc(512);
  h.write(name, 0, 100, 'utf8');
  h.write('0000644\0', 100);
  h.write('0000000\0', 108);
  h.write('0000000\0', 116);
  h.write(size.toString(8).padStart(11, '0') + '\0', 124);
  h.write('00000000000\0', 136);
  h.fill(0x20, 148, 156);
  h.write('0', 156);
  h.write('ustar\0', 257);
  h.write('00', 263);
  let sum = 0;
  for (const b of h) sum += b;
  h.write(sum.toString(8).padStart(6, '0') + '\0 ', 148);
  return h;
}

// makeTarGz writes the entries as a ustar archive, under gzip.
export function makeTarGz(entries) {
  const blocks = [];
  for (const e of entries) {
    const data = Buffer.from(e.data, 'utf8');
    blocks.push(tarHeader(e.name, data.length), data, Buffer.alloc((512 - (data.length % 512)) % 512));
  }
  blocks.push(Buffer.alloc(1024));
  return gzipSync(Buffer.concat(blocks));
}

// manyEntries is n files of 16 KiB each: a zip big enough that a pause lands while the import runs.
function manyEntries(prefix, n) {
  const out = [];
  const body = 'x'.repeat(16 * 1024);
  for (let i = 0; i < n; i++) out.push({ name: `${prefix}/f${String(i).padStart(4, '0')}.txt`, data: body });
  return out;
}

// memberSession signs a user in from Node. It answers the cookie and the CSRF token the signed-in user's calls carry.
async function memberSession(base, who) {
  const res = await fetch(`${base}/api/v1/auth/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Origin: base },
    body: JSON.stringify({ email: who.email, password: who.password }),
  });
  if (!res.ok) throw new Error(`sign-in for the import check was refused: ${res.status}`);
  const body = await res.json();
  if (typeof body.csrf_token !== 'string' || body.csrf_token === '') throw new Error('sign-in gave no csrf_token');
  const cookie = res.headers
    .getSetCookie()
    .map((c) => c.split(';')[0])
    .join('; ');
  return { base, cookie, csrf: body.csrf_token };
}

// send makes one call with a session: a body is JSON unless it is bytes, and an unsafe method carries the CSRF token.
async function send(s, method, path, body, extra = {}) {
  const headers = { Cookie: s.cookie, Origin: s.base, ...extra };
  if (method !== 'GET') headers['X-CSRF-Token'] = s.csrf;
  let payload;
  if (Buffer.isBuffer(body)) payload = body;
  else if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    payload = JSON.stringify(body);
  }
  const res = await fetch(s.base + path, { method, headers, body: payload });
  const text = await res.text();
  let json = null;
  try {
    json = text ? JSON.parse(text) : null;
  } catch {
    json = null;
  }
  return { status: res.status, headers: res.headers, json, text };
}

// archiveUpload makes an import archive's upload and sends its bytes in pieces, as the browser's tray does. It answers the upload's ID.
async function archiveUpload(s, name, data) {
  const meta = `kind ${Buffer.from('import').toString('base64')},name ${Buffer.from(name).toString('base64')}`;
  const made = await send(s, 'POST', '/api/v1/uploads', undefined, {
    'Tus-Resumable': '1.0.0',
    'Upload-Length': String(data.length),
    'Upload-Metadata': meta,
  });
  if (made.status !== 201) throw new Error(`the archive upload was refused: ${made.status} ${made.text}`);
  // Location is the absolute URL the server was given (its public address), so only its path is sent to the session.
  const path = new URL(made.headers.get('location')).pathname;
  for (let off = 0; off < data.length; ) {
    const part = data.subarray(off, off + CHUNK);
    const sent = await send(s, 'PATCH', path, part, {
      'Tus-Resumable': '1.0.0',
      'Upload-Offset': String(off),
      'Content-Type': 'application/offset+octet-stream',
    });
    if (sent.status !== 204) throw new Error(`the archive bytes were refused: ${sent.status} ${sent.text}`);
    off += part.length;
  }
  return path.slice(path.lastIndexOf('/') + 1);
}

// startImport asks for the import of an uploaded archive into a folder.
async function startImport(s, upload, folder) {
  // The member runs one import of a source at a time. The page can say an import is done a moment before the list does, so a
  // start that meets the named blocker waits for it to end and asks once more, rather than reading that race as a refusal.
  for (let attempt = 0; attempt < 2; attempt++) {
    const res = await send(s, 'POST', '/api/v1/imports', { source: 'archive', upload, folder, on_conflict: 'rename' });
    if (res.status === 202) return res.json;
    const blocker = res.json?.details?.import;
    if (attempt === 0 && res.status === 409 && res.json?.details?.reason === 'too_many_imports' && typeof blocker === 'string') {
      const ended = await waitFor(async () => {
        const r = await send(s, 'GET', `/api/v1/imports/${blocker}`);
        return r.status === 200 && ['done', 'failed', 'cancelled'].includes(r.json?.state);
      }, 180000);
      if (ended) continue;
    }
    // Name the member's imports as the list reads them, so a refusal says which import is open and in what state.
    const r = await send(s, 'GET', '/api/v1/imports?limit=200');
    const rows = (r.json?.imports ?? []).map((i) => `${i.id} ${i.state} ${i.source} ${i.created_at}`);
    throw new Error(`the import was refused: ${res.status} ${res.text}; the list (${r.status}): ${rows.join(' | ') || 'none'}`);
  }
  throw new Error('the import was refused after waiting for the blocking import');
}

// waitFor polls an async read until it answers true, or fails after the time given.
async function waitFor(read, ms = 30000) {
  const until = Date.now() + ms;
  while (Date.now() < until) {
    if (await read()) return true;
    await new Promise((r) => setTimeout(r, 300));
  }
  return false;
}

// clickText presses the button, link or menu item whose text (or aria-label, or aria-label prefix) is the one given. It answers
// whether one was found and enabled.
function clickText(page, text, { prefix = false } = {}) {
  return page.evaluate(
    `(() => { const els = [...document.querySelectorAll('button,a,[role="menuitem"],.ant-dropdown-menu-item')]; const hit = els.find((x) => { const a = x.getAttribute('aria-label') || ''; return ${prefix} ? a.startsWith(${JSON.stringify(text)}) : (x.textContent.trim() === ${JSON.stringify(text)} || a === ${JSON.stringify(text)}); }); if (!hit || hit.disabled) return false; hit.click(); return true; })()`,
  );
}

// clickMenuItem presses the item with the text given in an open menu. A menu that closed stays in the page, hidden, with its
// items, so a search of every menu could press an item of a closed one.
function clickMenuItem(page, text) {
  return page.evaluate(
    `(() => { const hit = [...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].find((x) => x.textContent.trim() === ${JSON.stringify(text)}); if (!hit) return false; hit.click(); return true; })()`,
  );
}

// openNewMenu opens the sidebar's New menu on the page as it is, and answers once its items are there.
async function openNewMenu(page) {
  // The sidebar's New button (the same one the New-menu checks of run.mjs press), and its menu's items.
  await page.waitFor(`!!document.querySelector('.shell-sider [data-testid="new-button"]:not([disabled])')`, 15000);
  // The press can land while the sidebar is still settling, and a menu that did not open is pressed again.
  let opened = false;
  for (let attempt = 0; attempt < 3 && !opened; attempt++) {
    await page.evaluate(`document.querySelector('.shell-sider [data-testid="new-button"]').click(), true`);
    opened = await waitFor(() =>
      page.evaluate(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].some((x) => x.textContent.trim() === 'New folder')`),
      4000,
    );
  }
  if (!opened) {
    // Say what the page shows instead, so a failure names its cause.
    const state = await page.evaluate(
      `JSON.stringify({ path: location.pathname, buttons: document.querySelectorAll('.shell-sider [data-testid="new-button"]').length, dropdowns: document.querySelectorAll('.ant-dropdown').length, items: [...document.querySelectorAll('.ant-dropdown-menu-item')].map((x) => x.textContent.trim()) })`,
    );
    throw new Error(`the New menu did not list New folder: ${state}`);
  }
}

// waitForOpenImport waits for the tray's links to import pages to reach count, since an earlier finished import keeps its row.
// On a failure it says what the page shows instead, so a refusal or a stall names itself.
async function waitForOpenImport(page, count = 1) {
  const ok = await waitFor(() => page.evaluate(`document.querySelectorAll('a[aria-label^="Open import"]').length >= ${count}`), 20000);
  if (!ok) {
    const state = await page.evaluate(
      `JSON.stringify({ path: location.pathname, dialog: document.querySelector('[role="dialog"]')?.innerText?.slice(0, 300) ?? null, messages: [...document.querySelectorAll('.ant-message-notice')].map((x) => x.textContent.trim()), rows: [...document.querySelectorAll('#tray-list li')].map((li) => li.dataset.status + ' | ' + li.innerText.slice(0, 160)), page: document.body.innerText.slice(0, 400) })`,
    );
    throw new Error(`the import did not start: ${state}`);
  }
}

// paintedContrast runs in the page. It reads the colour of the element's text and the first opaque background above it (the
// paint a person sees: a transparent element or body is passed over), and answers the contrast ratio of the two (WCAG 2.x).
// It is sent to the page as source, so it names nothing from this file.
function paintedContrast(selector) {
  const channels = (css) => {
    const m = /rgba?\(([^)]+)\)/.exec(css);
    if (!m) return null;
    const v = m[1].split(',').map((x) => parseFloat(x));
    return { r: v[0], g: v[1], b: v[2], a: v.length > 3 ? v[3] : 1 };
  };
  const lum = (c) => {
    const f = (x) => {
      const s = x / 255;
      return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
    };
    return 0.2126 * f(c.r) + 0.7152 * f(c.g) + 0.0722 * f(c.b);
  };
  const el = document.querySelector(selector);
  if (!el) return { ratio: 0, reason: 'no element' };
  const fg = channels(getComputedStyle(el).color);
  let bg = null;
  let bgCss = null;
  for (let e = el; e && !bg; e = e.parentElement) {
    const c = channels(getComputedStyle(e).backgroundColor);
    if (c && c.a >= 1) {
      bg = c;
      bgCss = getComputedStyle(e).backgroundColor;
    }
  }
  if (!fg || !bg) return { ratio: 0, reason: 'no opaque background above the text' };
  const a = lum(fg);
  const b = lum(bg);
  // The background is the opaque one that was found above the text, not the element's own (which may be transparent).
  return { ratio: (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05), color: getComputedStyle(el).color, background: bgCss };
}

// contrastOf reads paintedContrast on the page for the selector given.
async function contrastOf(page, selector) {
  return page.evaluate(`(${paintedContrast.toString()})(${JSON.stringify(selector)})`);
}

// chooseArchive gives the dialog the archive file, the way the browser's picker does.
async function chooseArchive(page, path) {
  // The input draws once the dialog's texts are loaded, so the lookup waits for the input itself. A missing input names
  // what the page shows instead, so a stall says which dialog was open.
  const drawn = await waitFor(() => page.evaluate(`!!document.querySelector('input[aria-label="Choose a file"]')`), 15000);
  if (!drawn) {
    const shown = await page.evaluate(`(document.querySelector('[role="dialog"]')?.innerText ?? 'no dialog').slice(0, 300)`);
    throw new Error(`no file input in the import dialog; the dialog shows: ${shown}`);
  }
  return page.setFiles('input[aria-label="Choose a file"]', [path]);
}

// chooseImport picks Import from the open New menu. The entry is listed only once its source read has answered, which can be after the
// menu opened, so the item is waited for and the press is retried; a press that never lands names what the menu shows.
async function chooseImport(page) {
  for (let attempt = 0; attempt < 3; attempt++) {
    if (await waitFor(() => clickMenuItem(page, 'Import'), 5000)) break;
    if (attempt === 2) {
      const items = await page.evaluate(
        `JSON.stringify([...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].map((x) => x.textContent.trim()))`,
      );
      throw new Error(`the open New menu does not list Import: ${items}`);
    }
  }
  // The press must open the import dialog (its sentence names the place); a press that opens nothing is named, with the open dialogs.
  const opened = await waitFor(
    () => page.evaluate(`[...document.querySelectorAll('[role="dialog"]')].some((d) => d.innerText.includes('Import into'))`),
    10000,
  );
  if (!opened) {
    const dialogs = await page.evaluate(
      `JSON.stringify([...document.querySelectorAll('[role="dialog"]')].map((d) => d.innerText.slice(0, 120)))`,
    );
    throw new Error(`Import was pressed and no import dialog opened; the open dialogs are: ${dialogs}`);
  }
}

// im2 may run last on a shared account, after sections that leave the member's own quota nearly full. The section raises
// the member's limit for its imports and puts the original back, even when a step throws, so a later section sees what it
// saw before.
export async function im2Checks(h, args) {
  const { api } = h;
  const { base, accountID, accountKey, memberID } = args;
  const before = await api(base, 'GET', `/api/v1/accounts/${accountID}/storage?users_limit=200`, accountKey);
  const person = before.users?.find((u) => u.id === memberID);
  const original = person?.quota_bytes ?? null;
  const room = (person?.used_bytes ?? 0) + (person?.reserved_bytes ?? 0) + 128 * 1024 ** 2;
  try {
    await api(base, 'PATCH', `/api/v1/accounts/${accountID}/users/${memberID}`, accountKey, { quota_bytes: Math.max(original ?? 0, room) });
    await im2Run(h, args);
  } finally {
    await api(base, 'PATCH', `/api/v1/accounts/${accountID}/users/${memberID}`, accountKey, { quota_bytes: original });
  }
}

async function im2Run(h, { page, base, accountID, teamA, dir, MEMBER, OWNER, EXPECTED }) {
  const { check, navigateTo, press } = h;
  const zipPath = join(dir, 'im2-photos.zip');
  const tgzPath = join(dir, 'im2-pics.tar.gz');
  const photosEntries = [
    { name: 'a.txt', data: 'alpha' },
    { name: 'sub/b.txt', data: 'bravo bravo' },
  ];
  await writeFile(zipPath, makeZip(photosEntries));
  await writeFile(join(dir, 'im2-pics.tar.gz'), makeTarGz([{ name: 'pics/c.txt', data: 'charlie' }]));

  // The member's session, from Node, for the setup and the pause. The shared page is already signed in as the member.
  const s = await memberSession(base, MEMBER);
  const me = await send(s, 'GET', '/api/v1/me');
  const personal = me.json?.personal_folder_id;
  check(typeof personal === 'string' && personal.startsWith('fld_'), 'the member has a My files folder to import into');

  // ---- The entry: the New menu lists Import, and the dialog names the place it writes into.
  await navigateTo(page, '/files');
  // The New menu reads the address when it opens, so the listing must have drawn My files before it does: a press that meets
  // the page the person came from would target that folder. The breadcrumb's current place names the personal folder and no
  // directory, which only the My files listing draws.
  await page.waitFor(`(location.pathname === '/files' || location.pathname === ${JSON.stringify(`/files/${personal}`)}) && (() => { const p = document.querySelector('#main [aria-current="location"][data-drop-folder]'); return p?.getAttribute('data-drop-folder') === ${JSON.stringify(personal)} && p.getAttribute('data-drop-dir') === ''; })()`, 15000);
  await openNewMenu(page);
  check(true, 'the sidebar New menu lists Import for a member of My files');
  await chooseImport(page);
  await page.waitFor(`!!document.querySelector('[role="dialog"]') && document.querySelector('[role="dialog"]').textContent.includes('Import into')`, 10000);
  check(true, 'Import opens its dialog, which names the place it writes into');

  // ---- A zip into My files: the dialog starts it, the tray links to the progress page, and the import reaches done.
  await chooseArchive(page, zipPath);
  await clickText(page, 'Start import');
  await waitForOpenImport(page);
  check(true, 'a zip chosen in the dialog starts an import, and its tray row links to it');
  await page.evaluate(`document.querySelector('a[aria-label^="Open import"]').click(), true`);
  await page.waitFor(`location.pathname.startsWith('/imports/imp_')`, 10000);
  await page.waitFor(`document.querySelector('[data-testid="import-state"]')?.textContent.trim() === 'Done'`, 30000);
  check(true, 'the progress page reaches done');
  await page.waitFor(`[...document.querySelectorAll('button,a')].some((x) => x.textContent.trim() === 'Open folder')`, 10000);
  await clickText(page, 'Open folder');
  await page.waitFor(`location.pathname.startsWith('/files/') && !!document.querySelector('#main [role="row"][aria-label="a.txt"]')`, 15000);
  check(true, 'Open folder lists the file the import wrote');

  // ---- A tar.gz into a team space: the dialog is opened there, and the archive's folder lands in that team space.
  await navigateTo(page, `/files/${teamA}`);
  // The New menu reads the address when it opens, so the page must have drawn the team space before it does: a press that
  // meets the page the person came from would target that folder. The team's setup puts p3-projects at its root, so its row
  // in the main listing says this render is the team space and not the folder drawn before; the sidebar tree can hold the
  // same name, so its text alone would not.
  await page.waitFor(`location.pathname === ${JSON.stringify(`/files/${teamA}`)} && !!document.querySelector('#main [role="row"][aria-label="p3-projects"]')`, 15000);
  await openNewMenu(page);
  await chooseImport(page);
  await page.waitFor(`!!document.querySelector('[role="dialog"]')`, 10000);
  await chooseArchive(page, join(dir, 'im2-pics.tar.gz'));
  await clickText(page, 'Start import');
  await waitForOpenImport(page, 2);
  const teamImport = await page.evaluate(`[...document.querySelectorAll('a[aria-label^="Open import"]')].at(-1)?.getAttribute('href') || ''`);
  const teamID = teamImport.slice(teamImport.lastIndexOf('/') + 1);
  const landed = await waitFor(async () => {
    const r = await send(s, 'GET', `/api/v1/folders/${teamA}/children?path=%2F&limit=500`);
    return (r.json?.items ?? []).some((n) => n.name === 'pics');
  }, 60000);
  if (!landed) {
    // Say what the import did instead, so a failure names its state and its code, not only the missing folder.
    const r = await send(s, 'GET', `/api/v1/imports/${teamID}`);
    const kids = await send(s, 'GET', `/api/v1/folders/${teamA}/children?path=%2F&limit=500`);
    throw new Error(`the tar.gz import did not write its folder: team ${teamA}; ${r.status} ${r.text}; children ${kids.status} ${kids.text.slice(0, 600)}`);
  }
  check(landed, 'a tar.gz chosen in a team space lands its folder in that team space');

  // ---- A report: the same zip imported again writes nothing twice, and the page says what it skipped and why.
  const again = await startImport(s, await archiveUpload(s, 'im2-photos.zip', makeZip(photosEntries)), personal);
  await navigateTo(page, `/imports/${again.id}`);
  await page.waitFor(`document.querySelector('[data-testid="import-state"]')?.textContent.trim() === 'Done'`, 30000);
  await page.waitFor(`document.body.innerText.includes('Already in this folder from an earlier import')`, 10000);
  check(true, 'a second import of the same archive reports its skipped entries, with the reason');

  // ---- Pause and resume: a large import is paused from the session, the page shows it paused, and Resume carries it to done.
  const big = await startImport(s, await archiveUpload(s, 'im2-many.zip', makeZip(manyEntries('many', 1500))), personal);
  const paused = await send(s, 'POST', `/api/v1/imports/${big.id}/pause`);
  check(paused.status === 200, `the running import was paused (${paused.status} ${paused.text})`);
  await navigateTo(page, `/imports/${big.id}`);
  await page.waitFor(`document.querySelector('[data-testid="import-state"]')?.textContent.trim() === 'Paused'`, 15000);
  check(true, 'a paused import shows that it is paused');
  await clickText(page, 'Resume import');
  await page.waitFor(`document.querySelector('[data-testid="import-state"]')?.textContent.trim() === 'Done'`, 180000);
  check(true, 'Resume carries a paused import to done');

  // The member runs one import from a source at a time, so every earlier import must have ended before the next starts. The
  // team folder's folder shows before its import ends, so the wait is on the state, not on the folder.
  // A list that does not answer 200 with its imports is not an empty list: it is not read as settled (an empty read would pass).
  // The whole list is read, page by page: one page is 50 imports, and an older open import would be on a later page.
  // A walk that runs out of pages, or a page that does not answer, is not read as settled either.
  // listProblem says why the last walk gave no list, so a failure names the page or the limit.
  let listProblem = 'the walk has not run';
  const listed = async () => {
    const all = [];
    let after = '';
    for (let page = 1; page <= 20; page++) {
      const r = await send(s, 'GET', `/api/v1/imports?limit=200${after ? `&after=${encodeURIComponent(after)}` : ''}`);
      if (r.status !== 200 || !Array.isArray(r.json?.imports)) {
        listProblem = `page ${page} answered ${r.status} without its imports`;
        return null;
      }
      all.push(...r.json.imports);
      if (!r.json.next) return all;
      after = r.json.next;
    }
    listProblem = 'the list runs past 20 pages of 200 (the walk limit)';
    return null;
  };
  const settled = await waitFor(async () => {
    const all = await listed();
    return all !== null && all.every((i) => ['done', 'failed', 'cancelled'].includes(i.state));
  }, 60000);
  if (!settled) {
    // Name the imports that have not ended, so a stall says which one and in what state; a list that could not be read says why.
    const all = await listed();
    if (all === null) throw new Error(`earlier imports did not end, and the list could not be read: ${listProblem}`);
    const left = all
      .filter((i) => i.state === 'queued' || i.state === 'running')
      .map((i) => `${i.id} ${i.state} ${i.pause_reason ?? ''} ${i.error_code ?? ''} entries ${i.entries} files ${i.files}`);
    throw new Error(`earlier imports did not end: ${left.join('; ') || 'none listed'}`);
  }
  check(true, 'every earlier import of the member has ended before the next starts');

  // ---- Cancel: an import cancelled while paused removes what it staged, and none of it reaches the folder.
  const doomed = await startImport(s, await archiveUpload(s, 'im2-doomed.zip', makeZip(manyEntries('doomed', 1500))), personal);
  const held = await send(s, 'POST', `/api/v1/imports/${doomed.id}/pause`);
  check(held.status === 200, `the import to cancel was paused (${held.status})`);
  await navigateTo(page, `/imports/${doomed.id}`);
  await page.waitFor(`document.querySelector('[data-testid="import-state"]')?.textContent.trim() === 'Paused'`, 15000);
  await clickText(page, 'Cancel import');
  await page.waitFor(`!!document.querySelector('.ant-modal')`, 10000);
  await clickText(page, 'Cancel the import');
  await page.waitFor(`document.querySelector('[data-testid="import-state"]')?.textContent.trim() === 'Cancelled'`, 30000);
  const leftover = await send(s, 'GET', `/api/v1/folders/${personal}/children?path=%2Fdoomed&limit=500`);
  check(leftover.status !== 200 || (leftover.json?.items ?? []).length === 0, 'a cancelled import leaves none of its staged files in the folder');

  // ---- The list: the member's own imports, each a link to its page.
  await navigateTo(page, '/imports');
  await page.waitFor(`!!document.querySelector('a[href^="/imports/imp_"]')`, 15000);
  check(true, "the imports list shows the member's own imports as links");

  // ---- The archive cap (the run sets it to 2): two archives are held without an import, and the dialog's archive is refused.
  await archiveUpload(s, 'im2-held-1.zip', makeZip([{ name: 'x.txt', data: 'x' }]));
  await archiveUpload(s, 'im2-held-2.zip', makeZip([{ name: 'x.txt', data: 'x' }]));
  const takenBefore = page.expectedAnswers.get('taken name')?.length ?? 0;
  const cap = { name: 'archive cap', matches: (e) => e.source === 'network' && /\/api\/v1\/uploads$/.test(e.url ?? '') && /status of 409\b/.test(e.text ?? '') };
  const takenAt = EXPECTED.findIndex((p) => p.name === 'taken name');
  check(takenAt !== -1, 'the run names a taken upload before the archive cap');
  EXPECTED.splice(takenAt, 0, cap);
  try {
    await navigateTo(page, '/files');
    await openNewMenu(page);
    await chooseImport(page);
    await page.waitFor(`!!document.querySelector('[role="dialog"]')`, 10000);
    await chooseArchive(page, zipPath);
    await clickText(page, 'Start import');
    await page.waitFor(`document.body.innerText.includes('Remove a waiting archive from the upload tray, then try again.')`, 15000);
    check(true, 'a refused archive shows its sentence in the dialog');
    check(!(await page.evaluate(`document.body.innerText.includes('too_many_archives')`)), 'the refusal shows no raw code');
    await press(page, '[role="dialog"]', 'Escape');
    await page.waitFor(`!document.querySelector('[role="dialog"]')`, 10000);
    check(true, 'Escape closes the Import dialog');
  } finally {
    const at = EXPECTED.indexOf(cap);
    if (at !== -1) EXPECTED.splice(at, 1);
  }
  await new Promise((r) => setTimeout(r, 300));
  check(page.expectedAnswers.get('archive cap')?.length === 1, 'the archive cap refusal is counted once, as its own answer');
  check((page.expectedAnswers.get('taken name')?.length ?? 0) === takenBefore, 'the archive cap refusal is not counted as a taken name');

  // ---- The owner's switch: off, Import is not offered; on again, it is. Only the owner may change it, so the owner's session makes the change.
  const owner = await memberSession(base, OWNER);
  const off = await send(owner, 'PUT', `/api/v1/accounts/${accountID}/imports/archive`, { enabled: false });
  check(off.status === 200, `the owner turned the archive switch off (${off.status})`);
  await page.goto(`${page.base}/files`);
  await page.waitFor(`!!document.querySelector('[data-testid="account-menu"]')`, 15000);
  await openNewMenu(page);
  const offered = await page.evaluate(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].some((x) => x.textContent.trim() === 'Import')`);
  check(!offered, 'with the archive switch off, Import is not offered');
  const on = await send(owner, 'PUT', `/api/v1/accounts/${accountID}/imports/archive`, { enabled: true });
  check(on.status === 200, `the owner turned the archive switch back on (${on.status})`);

  // ---- The phone width: the imports list does not scroll sideways.
  await setPhone(page, true);
  await navigateTo(page, '/imports');
  await page.waitFor(`document.querySelector('#main h1')?.textContent.trim() === 'Imports'`, 15000);
  const overflow = await page.evaluate(`document.documentElement.scrollWidth - document.documentElement.clientWidth`);
  check(overflow <= 0, `at 390 px the imports list does not scroll sideways (overflow ${overflow}px)`);
  await setPhone(page, false);

  // ---- Hebrew: the list is right to left. The language is set back to English after.
  await setLanguage(page, 'עברית');
  await navigateTo(page, '/imports');
  await page.waitFor(`document.documentElement.dir === 'rtl'`, 10000);
  check(true, 'in Hebrew the imports list is right to left');
  await setLanguage(page, 'English');

  // ---- Contrast, in dark and in light: the text of the list, the progress page and the dialog is read against the paint under it,
  // and each reading is 4.5 to 1 or more (WCAG AA for body text). The theme is set back to Light after.
  for (const [theme, name] of [['dark', 'Dark'], ['light', 'Light']]) {
    await setTheme(page, name);
    await page.waitFor(`document.documentElement.dataset.theme === ${JSON.stringify(theme)}`, 10000);
    await navigateTo(page, '/imports');
    await page.waitFor(`!!document.querySelector('h1')`, 10000);
    const list = await contrastOf(page, 'h1');
    check(list.ratio >= 4.5, `${theme}: the imports list's title reads ${list.ratio.toFixed(2)} to 1 (${list.color} on ${list.background}; ${list.reason ?? 'measured'})`);
    await navigateTo(page, `/imports/${again.id}`);
    await page.waitFor(`!!document.querySelector('section p')`, 10000);
    const progress = await contrastOf(page, 'section p');
    check(progress.ratio >= 4.5, `${theme}: the progress page's state reads ${progress.ratio.toFixed(2)} to 1 (${progress.color} on ${progress.background}; ${progress.reason ?? 'measured'})`);
    // The shell reads the archive switch when it loads, and the owner changed the switch by the API: the page is loaded again.
    await page.goto(`${page.base}/files`);
    await page.waitFor(`!!document.querySelector('[data-testid="account-menu"]')`, 15000);
    await openNewMenu(page);
    await chooseImport(page);
    const opened = await waitFor(() => page.evaluate(`!!document.querySelector('[role="dialog"] p')`), 10000);
    if (!opened) {
      // Say what the page shows instead, so the step names its cause.
      const state = await page.evaluate(
        `JSON.stringify({ path: location.pathname, theme: document.documentElement.dataset.theme, menus: [...document.querySelectorAll('.ant-dropdown')].map((d) => (d.classList.contains('ant-dropdown-hidden') ? 'hidden' : 'open') + ': ' + [...d.querySelectorAll('.ant-dropdown-menu-item')].map((x) => x.textContent.trim()).join('|')), dialogs: document.querySelectorAll('[role="dialog"]').length })`,
      );
      throw new Error(`the import dialog did not open in ${theme}: ${state}`);
    }
    const dialog = await contrastOf(page, '[role="dialog"] p');
    check(dialog.ratio >= 4.5, `${theme}: the import dialog's text reads ${dialog.ratio.toFixed(2)} to 1 (${dialog.color} on ${dialog.background}; ${dialog.reason ?? 'measured'})`);
    await press(page, '[role="dialog"]', 'Escape');
    await page.waitFor(`!document.querySelector('[role="dialog"]')`, 10000);
  }
  await setTheme(page, 'Light');
}
