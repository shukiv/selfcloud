// SPDX-License-Identifier: AGPL-3.0-or-later

// The link cache on the wire (slice pf3m), run inside the shared end-to-end run (run.mjs) on the shared page, server and
// accounts: a song is played, the session is stopped, and the same song is played again. The second play must make no
// POST /api/v1/nodes/{id}/links (the web reuses the file's link while it is fresh), and no answer to the link's address may
// be a 200 that sends the whole body again (a 304, a range answer or a browser cache hit is fine). Run it alone with
// SELFCLOUD_E2E_ONLY=pf3m. The checks end signed in as the member, which the rest of the run expects; the interface's
// language, theme and listing view are put back afterwards.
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
      const st = await page.evaluate(`JSON.stringify({ path: location.pathname, text: document.body.innerText.slice(0, 300) })`).catch((e) => `state-unavailable ${e}`);
      const unended = [...(page.inflight?.values() ?? [])].map((r) => `${r.url.startsWith(page.base) ? r.url.slice(page.base.length) : r.url.slice(0, 80)} status ${r.status} for ${Date.now() - r.at} ms`).join(' ; ') || 'none';
      throw new Error(`timed out (${ms} ms) waiting for: ${what} | DIAG ${st} | requests not ended: ${unended}`);
    }
    await sleep(100);
  }
}

// dblClick sends a real mouse double click at a point, the way Chrome sends it for a person.
async function dblClick(page, { x, y }) {
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y });
  for (const clickCount of [1, 2]) {
    await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button: 'left', buttons: 1, clickCount });
    await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button: 'left', buttons: 0, clickCount });
    await sleep(100);
  }
}

async function rowPoint(page, name) {
  const p = await page.evaluate(`(() => {
    const row = document.querySelector(${q(`[role="row"][aria-label=${JSON.stringify(name)}]`)});
    if (!row) return null;
    row.scrollIntoView({ block: 'center' });
    const r = (row.querySelector('bdi') ?? row).getBoundingClientRect();
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
  })()`);
  if (!p) throw new Error(`no row named ${name}`);
  return p;
}

// openFolder shows a folder's listing in List view, with nothing selected.
async function openFolder(page, url, firstName) {
  await page.goto(url);
  await page.evaluate(`localStorage.setItem('selfcloud.files', JSON.stringify({ view: 'list', sort: { key: 'name', dir: 'asc' } }))`);
  await page.goto(url);
  await until(page, `!!document.querySelector('button[data-view]')`, 15000, 'the view toggle');
  await page.evaluate(`(() => { const b = document.querySelector('button[data-view]'); if (b.dataset.view === 'list') b.click(); })()`);
  await until(page, `!!document.querySelector('[role="row"][aria-label=${JSON.stringify(firstName)}]')`, 15000, `row ${firstName}`);
}

// The element the session plays, wherever its box is: the viewer's screen, the page's stage or the hidden viewer.
const MEDIA = `document.querySelector('[data-testid="media-screen"] video, [data-testid="media-screen"] audio')`;

async function playing(page, ms = 20000) {
  await until(page, `(() => { const v = ${MEDIA}; return !!v && v.readyState >= 2; })()`, ms, 'the file has data');
  await until(page, `(() => { const v = ${MEDIA}; return !!v && !v.paused && v.currentTime > 0.2; })()`, 15000, 'the file plays');
}

// stopOnPage presses the page's Stop and close, the X of the session's header on the page's stage. The wide header
// returns only after a width change reaches the player, so wait for the button before pressing it; a miss is named.
async function stopOnPage(page) {
  const stop = `[...document.querySelectorAll('[data-testid="media-page-stage"] button')].find((b) => b.getAttribute('aria-label') === 'Stop and close')`;
  await until(page, `!!(${stop})`, 5000, "the page's Stop and close");
  await page.evaluate(`(${stop}).click()`);
}


export async function pf3mChecks(h, { page, base, accountKey, accountID }) {
  const { api, rawPut, check } = h;
  const kept = await page.evaluate(`(() => ({ lang: localStorage.getItem('selfcloud.lang'), theme: localStorage.getItem('selfcloud.theme'), files: localStorage.getItem('selfcloud.files') }))()`);
  const folder = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'PF3M media' })).id;
  const tone = await readFile(join(media, 'tone-long.ogg'));
  await rawPut(base, `/api/v1/folders/${folder}/files?path=${encodeURIComponent('/pf3m-song.ogg')}`, accountKey, tone, 'audio/ogg');
  const folderURL = `${base}/files/${folder}`;
  // Every answer the page receives, with whether the browser's own cache gave it: the content of a link is read from them.
  const answers = [];
  const onAnswer = (p) => answers.push({ url: p.response.url, status: p.response.status, cached: Boolean(p.response.fromDiskCache || p.response.fromServiceWorker || p.response.fromPrefetchCache), type: p.type });
  const linkPosts = () => page.sent.filter((r) => r.method === 'POST' && /\/api\/v1\/nodes\/[^/]+\/links$/.test(r.url));

  await h.signOut(page);
  page.on('Network.responseReceived', onAnswer);
  try {
    await h.signIn(page, OWNER);
    await page.goto(base + '/');
    await page.evaluate(`localStorage.setItem('selfcloud.lang', 'en'); localStorage.setItem('selfcloud.theme', 'light'); true`);
    await page.goto(base + '/');

    // The first play loads the folder's page; the second goes back to it inside the app (no reload, so the page's link cache
    // is the one that was filled).
    const play = async (back) => {
      if (back) {
        await page.evaluate(`history.back()`);
        await until(page, `!!document.querySelector('[role="row"][aria-label="pf3m-song.ogg"]')`, 15000, 'the folder again');
      } else {
        await openFolder(page, folderURL, 'pf3m-song.ogg');
      }
      await dblClick(page, await rowPoint(page, 'pf3m-song.ogg'));
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 15000, 'the mini player');
      await playing(page);
    };
    const stop = async () => {
      await h.clickNav(page, 'Media');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] audio')`, 15000, 'the player on the page');
      await stopOnPage(page);
      await until(page, `!document.querySelector('audio')`, 10000, 'the session ends');
    };
    // media is the answers for the file's content: a link's address names the node, and the bytes come from it.
    const contentAnswers = (from) => answers.slice(from).filter((a) => a.url.includes('/links/') || a.type === 'Media');

    const first = { sent: 0, answers: 0 };
    await step('the first play asks for one link and reads the file', async () => {
      first.sent = page.sent.length;
      first.answers = answers.length;
      await play();
      check(linkPosts().length >= 1, 'the first play asked for a link');
      check(contentAnswers(first.answers).length >= 1, 'the first play read the file through its link');
    });

    await step('the same song played again asks for no link and loads no body again', async () => {
      await stop();
      const sent = page.sent.length;
      const seen = answers.length;
      const posts = linkPosts().length;
      await play(true);
      check(linkPosts().length === posts, `the second play made no POST .../links (${linkPosts().slice(posts).map((r) => `${r.url.replace(base, '')} from ${r.initiator}`).join(' ; ')})`);
      const fresh = page.sent.slice(sent).filter((r) => r.method === 'POST' && r.url.includes('/links'));
      check(fresh.length === 0, `no link request after the stop (${fresh.map((r) => r.url).join(', ')})`);
      const again = contentAnswers(seen);
      // A file the browser holds in memory gives no answer event at all, which is the best case.
      const whole = again.filter((a) => a.status === 200 && !a.cached);
      check(whole.length === 0, `no 200 with the whole body again (${again.map((a) => `${a.status}${a.cached ? ' cached' : ''}`).join(', ') || 'no network answer'})`);
    });
  } finally {
    page.off('Network.responseReceived', onAnswer);
    const restore = [['selfcloud.lang', kept.lang], ['selfcloud.theme', kept.theme], ['selfcloud.files', kept.files]];
    await page.evaluate(`(() => { for (const [k, v] of ${q(restore)}) { if (v === null) localStorage.removeItem(k); else localStorage.setItem(k, v); } return true; })()`);
  }
  await page.goto(base + '/');
  await until(page, `!!document.querySelector('[data-testid="account-menu"]') || location.pathname === '/login'`, 15000, 'the shell');
  await h.signOut(page);
  await h.signIn(page, MEMBER);
  console.log('pf3m checks passed');
}
