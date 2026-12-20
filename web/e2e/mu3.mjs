// SPDX-License-Identifier: AGPL-3.0-or-later

// The Music tab's views (slice mu3a): the antd Segmented switch above the Songs list, which keeps today's flat list, and
// the three grouped views — Artists, Albums and Genres — read from the server's music library. The fixtures are tagged
// files of the owner's own: two albums (one of two performers under one album artist, one of one performer with no
// album-artist tag) and a file with no tags at all. The albums view draws a tile per album and the album's tracks in the
// server's order; the group's Play starts the first one and the player shows its title; the artists view lists the album
// artist once, not each performer; the genres view lists the tagged genre. Run it alone with SELFCLOUD_E2E_ONLY=mu3.
// The checks end signed in as the member, which the rest of the run expects; the interface's language and theme are put
// back afterwards.
import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const media = fileURLToPath(new URL('./media/', import.meta.url));
const PASSWORD = 'correct horse battery staple';
// The same people as the shared run's owner and member (run.mjs), who sign in with these.
const OWNER = { email: 'olivia@example.com', name: 'Olivia Owner', password: PASSWORD };
const MEMBER = { email: 'mateo@example.com', name: 'Mateo Member', password: PASSWORD };
const q = (v) => JSON.stringify(v);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function step(name, fn) {
  console.log(`-- ${name}`);
  await fn();
}

// until polls a page expression with a bound, and returns when it is true.
async function until(page, expr, ms = 15000, what = expr) {
  const deadline = Date.now() + ms;
  for (;;) {
    if (await page.evaluate(`!!(${expr})`).catch(() => false)) return;
    if (Date.now() > deadline) {
      const st = await page.evaluate(`JSON.stringify({ path: location.pathname, search: location.search, text: document.body.innerText.slice(0, 400) })`).catch((e) => `state-unavailable ${e}`);
      throw new Error(`timed out (${ms} ms) waiting for: ${what} | DIAG ${st}`);
    }
    await sleep(100);
  }
}

// stripID3 removes an ID3v2 tag from the front of an MP3, syncsafe size and all, leaving its frames.
function stripID3(b) {
  if (b.subarray(0, 3).toString('latin1') !== 'ID3') return b;
  const s = b.subarray(6, 10);
  const size = (s[0] << 21) | (s[1] << 14) | (s[2] << 7) | s[3];
  return b.subarray(10 + size);
}

// textFrame makes an ID3v2.3 text frame: the ISO-8859-1 encoding byte, then the text.
function textFrame(id, text) {
  const body = Buffer.concat([Buffer.from([0]), Buffer.from(text, 'latin1')]);
  const head = Buffer.alloc(10);
  head.write(id, 'latin1');
  head.writeUInt32BE(body.length, 4);
  return Buffer.concat([head, body]);
}

// withTags puts an ID3v2.3 tag of these frames in front of the file's audio frames.
function withTags(b, frames) {
  const body = Buffer.concat(frames);
  const head = Buffer.alloc(10);
  head.write('ID3', 'latin1');
  head[3] = 3;
  head[4] = 0;
  head[5] = 0;
  head[6] = (body.length >> 21) & 0x7f;
  head[7] = (body.length >> 14) & 0x7f;
  head[8] = (body.length >> 7) & 0x7f;
  head[9] = body.length & 0x7f;
  return Buffer.concat([head, body, stripID3(b)]);
}

// waitListed waits until the search has indexed a file, as the library groups are made of its candidates.
async function waitListed(api, base, accountKey, type, name) {
  const deadline = Date.now() + 45000;
  const stem = name.replace(/\.[^.]+$/, '');
  for (;;) {
    if (Date.now() > deadline) throw new Error(`${name} was not listed in the ${type} search in 45 seconds`);
    let found;
    try {
      found = await api(base, 'GET', `/api/v1/search?type=${type}&kind=file&limit=50&q=${encodeURIComponent(stem)}`, accountKey);
    } catch (e) {
      if (!/: 429\b/.test(e.message)) throw e;
      await sleep(10000);
      continue;
    }
    if (found.items.some((n) => n.name === name)) return;
    await sleep(2000);
  }
}

// libraryRest waits until the tags are read and both albums are grouped, so the page's first answer is complete.
async function libraryRest(api, base, accountKey) {
  const deadline = Date.now() + 120000;
  for (;;) {
    if (Date.now() > deadline) throw new Error('the music library did not finish reading the tags in 120 seconds');
    let a;
    try {
      a = await api(base, 'GET', '/api/v1/media/library?group=albums', accountKey);
    } catch (e) {
      if (!/: (429|503)\b/.test(e.message)) throw e;
      await sleep(2000);
      continue;
    }
    const names = (a.groups ?? []).map((g) => g.name);
    if (!a.truncated && a.pending === 0 && names.includes('MU3 Album A') && names.includes('MU3 Album B')) return;
    await sleep(2000);
  }
}

// clickSeg presses one of the Music tab's view labels.
async function clickSeg(page, label) {
  const sel = `[...document.querySelectorAll('.ant-segmented-item-label')].find((e) => e.textContent.trim() === ${q(label)})`;
  await until(page, sel, 15000, `the ${label} view label`);
  await page.evaluate(`(${sel}).click()`);
  await until(page, `[...document.querySelectorAll('.ant-segmented-item-selected')].some((e) => e.textContent.trim() === ${q(label)})`, 10000, `the ${label} view chosen`);
}

// pressAt clicks an element with a real mouse event, so a media start gets the page's user activation.
async function pressAt(page, selector) {
  const pt = await page.evaluate(`(() => {
    const e = document.querySelector(${q(selector)});
    if (!e) return null;
    e.scrollIntoView({ block: 'center' });
    const r = e.getBoundingClientRect();
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
  })()`);
  if (!pt) throw new Error(`no element for ${selector}`);
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: pt.x, y: pt.y, button: 'none', buttons: 0 });
  await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: pt.x, y: pt.y, button: 'left', buttons: 1, clickCount: 1 });
  await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: pt.x, y: pt.y, button: 'left', buttons: 0, clickCount: 1 });
}

// clickTab presses one of the Media page's tabs by its label.
async function clickTab(page, label) {
  await page.evaluate(`[...document.querySelectorAll('[role="tab"]')].find((t) => t.textContent.trim() === ${q(label)})?.click()`);
}

// clickAria clicks the one button whose aria-label holds this text.
async function clickAria(page, text) {
  const sel = `[...document.querySelectorAll('button[aria-label]')].find((b) => b.getAttribute('aria-label').includes(${q(text)}))`;
  await until(page, sel, 15000, `the button labelled with ${text}`);
  await page.evaluate(`(${sel}).click()`);
}

export async function mu3Checks(h, { page, base, accountKey, accountID }) {
  const { api, rawPut, check } = h;
  const signIn = (who) => h.signIn(page, who);
  const signOut = () => h.signOut(page);
  // The shared run's interface settings, put back when the checks end.
  const kept = await page.evaluate(`(() => ({ lang: localStorage.getItem('selfcloud.lang'), theme: localStorage.getItem('selfcloud.theme') }))()`);

  // The fixtures: the run's tagged song without its own tag, retagged into two albums and one untagged file.
  const base24 = await readFile(join(media, 'tag24.mp3'));
  const albumA = [
    textFrame('TIT2', 'MU3 First Song'),
    textFrame('TPE1', 'MU3 Singer One'),
    textFrame('TPE2', 'MU3 Album Artist A'),
    textFrame('TALB', 'MU3 Album A'),
    textFrame('TCON', 'MU3 Rock'),
    textFrame('TRCK', '1/2'),
    textFrame('TPOS', '1/1'),
  ];
  const albumA2 = [
    textFrame('TIT2', 'MU3 Second Song'),
    textFrame('TPE1', 'MU3 Singer Two'),
    textFrame('TPE2', 'MU3 Album Artist A'),
    textFrame('TALB', 'MU3 Album A'),
    textFrame('TCON', 'MU3 Rock'),
    textFrame('TRCK', '2/2'),
    textFrame('TPOS', '1/1'),
  ];
  // Album B carries no album-artist tag; the server groups it under its performer.
  const albumB = (title, track) => [
    textFrame('TIT2', title),
    textFrame('TPE1', 'MU3 Artist B'),
    textFrame('TALB', 'MU3 Album B'),
    textFrame('TRCK', `${track}/2`),
    textFrame('TPOS', '1/1'),
  ];
  const files = [
    ['mu3-a1.mp3', withTags(base24, albumA)],
    ['mu3-a2.mp3', withTags(base24, albumA2)],
    ['mu3-b1.mp3', withTags(base24, albumB('MU3 B First', 1))],
    ['mu3-b2.mp3', withTags(base24, albumB('MU3 B Second', 2))],
    ['mu3-untagged.mp3', stripID3(base24)],
  ];
  const folder = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'MU3 music' })).id;
  for (const [name, body] of files) {
    await rawPut(base, `/api/v1/folders/${folder}/files?path=${encodeURIComponent(`/${name}`)}`, accountKey, body, 'audio/mpeg');
  }
  for (const [name] of files) await waitListed(api, base, accountKey, 'audio', name);
  await libraryRest(api, base, accountKey);

  await signOut();
  try {
    await signIn(OWNER);
    // The words these checks read are the English ones; the theme is the light one.
    await page.goto(base + '/');
    await page.evaluate(`localStorage.setItem('selfcloud.lang', 'en'); localStorage.setItem('selfcloud.theme', 'light'); true`);
    await page.goto(base + '/');

    await step('the Music tab offers the four views and starts on Songs', async () => {
      // A view choice kept by an earlier run is not this check's.
      await page.evaluate(`Object.keys(localStorage).filter((k) => k.startsWith('selfcloud.media.music.view.')).forEach((k) => localStorage.removeItem(k)); true`);
      await page.goto(base + '/media?tab=music');
      await until(page, `[...document.querySelectorAll('.ant-segmented-item-label')].map((e) => e.textContent.trim()).join(',') === 'Songs,Artists,Albums,Genres'`, 20000, 'the four view labels');
      check(await page.evaluate(`[...document.querySelectorAll('.ant-segmented-item-selected')].some((e) => e.textContent.trim() === 'Songs')`), 'the Songs view is chosen first');
    });

    await step('Albums draws a tile per album, opened at Album A with its tracks in order, and Play starts the first', async () => {
      await clickSeg(page, 'Albums');
      await until(page, `[...document.querySelectorAll('button[aria-label]')].some((b) => b.getAttribute('aria-label') === 'MU3 Album A - MU3 Album Artist A')`, 20000, 'the Album A tile');
      check(await page.evaluate(`[...document.querySelectorAll('button[aria-label]')].filter((b) => b.getAttribute('aria-label').startsWith('MU3 Album A')).length === 1`), 'Album A has one tile');
      check(await page.evaluate(`[...document.querySelectorAll('button[aria-label]')].filter((b) => b.getAttribute('aria-label').startsWith('MU3 Album B')).length === 1`), 'Album B has one tile');
      check(await page.evaluate(`[...document.querySelectorAll('button[aria-label]')].every((b) => !b.getAttribute('aria-label').includes('mu3-untagged.mp3'))`), 'the untagged file makes no album');
      await clickAria(page, 'MU3 Album A');
      await until(page, `!!document.querySelector('[role="region"][aria-label="MU3 Album A"]')`, 15000, 'the open album');
      const rows = await page.evaluate(`[...document.querySelectorAll('[role="region"][aria-label="MU3 Album A"] [role="row"][aria-label]')].map((r) => r.getAttribute('aria-label'))`);
      check(rows.length === 2 && rows[0] === 'mu3-a1.mp3' && rows[1] === 'mu3-a2.mp3', `Album A lists its two tracks in track order (${rows.join(', ')})`);
      check(await page.evaluate(`document.querySelector('[role="region"][aria-label="MU3 Album A"]').innerText.includes('MU3 Singer One')`), 'the rows name their performers');
      await pressAt(page, 'button[aria-label="Play"]');
      await until(page, `document.querySelector('[data-testid="media-page-stage"] .media-art-name bdi')?.textContent === 'MU3 First Song'`, 20000, "the player's title");
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] audio')`, 15000, 'the player on the page stage');
      check(await page.evaluate(`document.querySelector('[data-testid="media-page-stage"] audio').getAttribute('aria-label') === 'mu3-a1.mp3'`), 'Play started the first track');
    });

    await step('Artists lists the album artist once, not each performer', async () => {
      await clickTab(page, 'Music');
      await until(page, `document.querySelector('.ant-segmented-item-selected')?.textContent.trim() === 'Albums'`, 10000, 'the Albums view still chosen');
      await clickSeg(page, 'Artists');
      const row = (name) => `document.querySelector('[role="region"][aria-label="Artists"] [role="row"][aria-label=${q(name)}]')`;
      await until(page, row('MU3 Album Artist A'), 20000, 'the album artist row');
      check(await page.evaluate(`!document.querySelector('[role="region"][aria-label="Artists"] [role="row"][aria-label="MU3 Singer One"]')`), 'a performer of Album A has no artist row of its own');
      check(await page.evaluate(`!document.querySelector('[role="region"][aria-label="Artists"] [role="row"][aria-label="MU3 Singer Two"]')`), 'the other performer has none either');
      check(await page.evaluate(`(${row('MU3 Album Artist A')}).innerText.includes('2')`), 'the album artist row counts its two tracks');
      check(await page.evaluate(`!!(${row('MU3 Artist B')})`), 'Album B is grouped under its performer');
    });

    await step('Genres lists the tagged genre with its tracks, and the untagged file is absent', async () => {
      await clickSeg(page, 'Genres');
      const rock = `document.querySelector('[role="region"][aria-label="Genres"] [role="row"][aria-label="MU3 Rock"]')`;
      await until(page, rock, 20000, 'the genre row');
      check(await page.evaluate(`(${rock}).innerText.includes('2')`), 'the genre counts its two tracks');
      check(await page.evaluate(`![...document.querySelectorAll('[role="region"][aria-label="Genres"] [role="row"][aria-label]')].some((r) => r.getAttribute('aria-label') === '')`), 'no unnamed genre row appears');
    });
  } finally {
    await stopOnPage(page).catch(() => undefined);
    // The interface settings are the run's, put back for the sections after.
    await page.evaluate(`localStorage.setItem('selfcloud.lang', ${q(kept.lang ?? 'en')}); localStorage.setItem('selfcloud.theme', ${q(kept.theme ?? 'light')}); true`).catch(() => undefined);
    await signOut();
    await signIn(MEMBER);
  }
}

// stopOnPage presses the page's Stop and close, the X of the session's header on the page's stage.
async function stopOnPage(page) {
  const stop = `[...document.querySelectorAll('[data-testid="media-page-stage"] button')].find((b) => b.getAttribute('aria-label') === 'Stop and close')`;
  if (!(await page.evaluate(`!!(${stop})`).catch(() => false))) return;
  await page.evaluate(`(${stop}).click()`);
}
