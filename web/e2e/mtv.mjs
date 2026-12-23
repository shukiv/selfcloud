// SPDX-License-Identifier: AGPL-3.0-or-later

// The Videos tab's Movies and TV shows views (slice mtv2): the Segmented switch above the flat list (All, Movies, TV
// shows), the show tiles and a show's page with its seasons (Specials last), an episode that opens the player with the rest
// of its season in the queue, a movie with its copies button, and one Hebrew pass at 375 px. The fixtures are small files
// named the way releases are, uploaded under the names the server parses: one show with a season folder and a Specials
// folder, one loose episode, one movie with a copy and an extra, and a clip no rule matches. Run it alone with
// SELFCLOUD_E2E_ONLY=mtv. The checks end signed in as the member, which the rest of the run expects; the interface's
// language and theme are put back.
import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { setLanguage, tooltipsClosed } from './media.mjs';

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

// waitGrouped waits until the server's video library has grouped the fixtures, so the page's first answer is complete.
async function waitGrouped(api, base, accountKey) {
  const deadline = Date.now() + 90000;
  let last = 'no answer';
  for (;;) {
    if (Date.now() > deadline) throw new Error(`the video library did not group the fixtures in 90 seconds (last: ${last})`);
    try {
      const shows = await api(base, 'GET', '/api/v1/media/videos?group=shows', accountKey);
      const movies = await api(base, 'GET', '/api/v1/media/videos?group=movies', accountKey);
      const s = (shows.groups ?? []).map((g) => g.name);
      const m = (movies.groups ?? []).map((g) => g.name);
      last = `shows ${JSON.stringify(s)}${shows.truncated ? ' truncated' : ''}, movies ${JSON.stringify(m)}`;
      if (!shows.truncated && s.includes('Show A') && s.includes('Show B') && m.includes('Film')) return;
    } catch (e) {
      if (!/: (429|503)\b/.test(e.message)) throw e;
      last = e.message;
    }
    await sleep(2000);
  }
}

// clickSeg presses one of the Videos tab's view labels.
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

// TILES lists the aria-labels of the tile buttons of the view (a tile is a button with a poster box in it).
const TILES = `[...document.querySelectorAll('button[aria-label]')].filter((b) => b.querySelector('[data-testid="tag-cover"]')).map((b) => b.getAttribute('aria-label'))`;
const tile = (name) => `button[aria-label=${q(name)}]`;

// viewport is a phone-sized touch screen of this width, or the desktop window again when the width is null.
async function viewport(page, width) {
  if (width === null) {
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
    await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
  } else {
    await page.send('Emulation.setDeviceMetricsOverride', { width, height: 844, deviceScaleFactor: 1, mobile: true });
    await page.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 1 });
  }
}

export async function mtvChecks(h, { page, base, accountKey, accountID }) {
  const { api, rawPut, check } = h;
  const signIn = (who) => h.signIn(page, who);
  const signOut = () => h.signOut(page);
  const kept = await page.evaluate(`(() => ({ lang: localStorage.getItem('selfcloud.lang'), theme: localStorage.getItem('selfcloud.theme') }))()`);

  // The fixtures are tiny files of the run's own clip; only their names matter to the grouping.
  const clip = await readFile(join(media, 'clip.webm'));
  const folder = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'MTV videos' })).id;
  const names = [
    'Show A/Season 1/Show A.S01E01.mkv',
    'Show A/Season 1/Show A.S01E02.mkv',
    'Show A/Specials/Show A.S00E01.mkv',
    'Show B.S02E05.mkv',
    'Film (2019)/Film (2019).mkv',
    'Film (2019)/Film (2019).2160p.mkv',
    'Film (2019)/Extras/Making of.mkv',
    'clip.mp4',
  ];
  for (const dir of ['/Show A', '/Show A/Season 1', '/Show A/Specials', '/Film (2019)', '/Film (2019)/Extras']) {
    await api(base, 'POST', `/api/v1/folders/${folder}/directories`, accountKey, { path: dir, parents: false });
  }
  for (const name of names) {
    await rawPut(base, `/api/v1/folders/${folder}/files?path=${encodeURIComponent('/' + name)}`, accountKey, clip, name.endsWith('.mp4') ? 'video/mp4' : 'video/x-matroska');
  }
  await waitGrouped(api, base, accountKey);

  await signOut();
  try {
    await signIn(OWNER);
    await page.goto(base + '/');
    await page.evaluate(`localStorage.setItem('selfcloud.lang', 'en'); localStorage.setItem('selfcloud.theme', 'light'); true`);
    await page.goto(base + '/');

    await step('the Videos tab offers All, Movies and TV shows, and All lists every video', async () => {
      await page.evaluate(`Object.keys(localStorage).filter((k) => k.startsWith('selfcloud.media.videos.view.')).forEach((k) => localStorage.removeItem(k)); true`);
      await page.goto(base + '/media?tab=videos');
      await until(page, `[...document.querySelectorAll('.ant-segmented-item-label')].map((e) => e.textContent.trim()).join(',') === 'All,Movies,TV shows'`, 20000, 'the three view labels');
      check(await page.evaluate(`[...document.querySelectorAll('.ant-segmented-item-selected')].some((e) => e.textContent.trim() === 'All')`), 'All is chosen first');
      await until(page, `!!document.querySelector('[role="row"][aria-label="clip.mp4"]')`, 20000, 'clip.mp4 in All');
      check(await page.evaluate(`!!document.querySelector('[role="row"][aria-label="Making of.mkv"]')`), 'Making of.mkv is in All');
    });

    await step('TV shows lists Show A and Show B, and neither the clip nor the extra', async () => {
      await clickSeg(page, 'TV shows');
      await until(page, `${TILES}.length === 2`, 20000, 'two show tiles');
      const got = await page.evaluate(TILES);
      check(got.join(',') === 'Show A,Show B', `the shows are Show A and Show B in order (${got.join(', ')})`);
      check(await page.evaluate(`!document.body.innerText.includes('clip.mp4') && !document.body.innerText.includes('Making of')`), 'the clip and the extra are not among the shows');
    });

    await step('Movies lists Film once, with a copies button, and not the clip or the extra', async () => {
      await clickSeg(page, 'Movies');
      await until(page, `${TILES}.length === 1`, 20000, 'one movie tile');
      check((await page.evaluate(TILES))[0] === 'Film', 'the movie is Film');
      check(await page.evaluate(`document.querySelectorAll('button[aria-label="Other copies"]').length === 1`), 'Film has one copies button');
      const films = ((await api(base, 'GET', '/api/v1/media/videos?group=movies', accountKey)).groups ?? []).filter((g) => g.name === 'Film');
      check(films.length === 1 && films[0].copy_ids.length === 1, `one Film card holds two files, the main one and one copy (${JSON.stringify(films)})`);
      check(await page.evaluate(`!document.body.innerText.includes('clip.mp4') && !document.body.innerText.includes('Making of')`), 'the clip and the extra are not among the movies');
    });

    await step("Show A's page has Season 1 then Specials, and an episode opens the player with its season in the queue", async () => {
      await clickSeg(page, 'TV shows');
      await until(page, `!!document.querySelector(${q(tile('Show A'))})`, 20000, 'the Show A tile');
      await page.evaluate(`document.querySelector(${q(tile('Show A'))}).click()`);
      await until(page, `document.querySelectorAll('h3').length === 2`, 15000, 'two season headings');
      const heads = await page.evaluate(`[...document.querySelectorAll('h3')].map((e) => e.textContent.trim())`);
      check(heads.join(',') === 'Season 1,Specials', `the seasons are Season 1, then Specials (${heads.join(', ')})`);
      const crumb = await page.evaluate(`document.querySelector('.ant-breadcrumb')?.textContent.trim()`);
      check(crumb === 'TV showsShow A' || crumb === 'TV shows/Show A', `the breadcrumb is TV shows, then Show A (${crumb})`);
      await pressAt(page, '[role="row"][aria-label="Show A.S01E01.mkv"]');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"]')`, 20000, 'the player on the page stage');
      await until(page, `document.querySelectorAll('[data-testid="media-page-queue"] [data-testid="media-qrow"]').length === 2`, 20000, 'two queue rows');
      const rows = await page.evaluate(`[...document.querySelectorAll('[data-testid="media-page-queue"] [data-testid="media-qrow"]')].map((r) => r.getAttribute('aria-label'))`);
      check(rows.join(',') === 'Show A.S01E01.mkv,Show A.S01E02.mkv', `the queue holds the season's episodes in order (${rows.join(', ')})`);
      await stopOnPage(page);
    });

    await step('every new button is a 44 px target on a touch screen', async () => {
      await tooltipsClosed(page);
      await viewport(page, 390);
      try {
        await page.goto(base + '/media?tab=videos');
        await until(page, `${TILES}.length === 2`, 20000, 'the show tiles on a phone');
        const big = (sel) => `(() => { const e = document.querySelector(${q(sel)}); const r = e && e.getBoundingClientRect(); return r ? Math.min(r.width, r.height) >= 43.5 : false; })()`;
        check(await page.evaluate(big(tile('Show A'))), 'a show tile is at least 44 px');
        await page.evaluate(`document.querySelector(${q(tile('Show A'))}).click()`);
        await until(page, `document.querySelectorAll('h3').length === 2`, 15000, 'the show page on a phone');
        check(await page.evaluate(big('.ant-breadcrumb button')), 'the breadcrumb button is at least 44 px');
        await page.evaluate(`document.querySelector('.ant-breadcrumb button').click()`);
        await clickSeg(page, 'Movies');
        await until(page, `${TILES}.length === 1`, 20000, 'the movie tile on a phone');
        check(await page.evaluate(big(tile('Film'))), 'the movie tile is at least 44 px');
        check(await page.evaluate(big('button[aria-label="Other copies"]')), 'the copies button is at least 44 px');
      } finally {
        await tooltipsClosed(page).catch(() => undefined);
        await viewport(page, null);
      }
    });

    await step('Hebrew: the show page reads right to left at 375 px with no sideways scroll', async () => {
      await clickSeg(page, 'TV shows');
      await tooltipsClosed(page);
      await setLanguage(page, 'עברית');
      try {
        await tooltipsClosed(page);
        await viewport(page, 375);
        await page.goto(base + '/media?tab=videos');
        await until(page, `${TILES}.length === 2`, 20000, 'the show tiles in Hebrew');
        await page.evaluate(`document.querySelector(${q(tile('Show A'))}).click()`);
        await until(page, `document.querySelectorAll('h3').length === 2`, 15000, 'the show page in Hebrew');
        check(await page.evaluate(`document.documentElement.dir === 'rtl'`), 'the page is right to left');
        // The interpolated number is wrapped in bidi isolate marks; they are not part of the words.
        const heads = await page.evaluate(`[...document.querySelectorAll('h3')].map((e) => e.textContent.replace(/[\\u2066-\\u2069]/g, '').trim())`);
        check(heads[0] === 'עונה 1' && heads[1] === 'מיוחדים', `the season headings are in Hebrew (${heads.join(', ')})`);
        const order = await page.evaluate(`[...document.querySelectorAll('.ant-breadcrumb li:not(.ant-breadcrumb-separator)')].map((li) => li.getBoundingClientRect().left)`);
        check(order.length === 2 && order[0] > order[1], `the breadcrumb runs right to left: the root is to the right of the show (${order.join(', ')})`);
        const over = await page.evaluate(`document.documentElement.scrollWidth - window.innerWidth`);
        check(over <= 0, `no sideways scroll at 375 px (${over}px over)`);
      } finally {
        await tooltipsClosed(page).catch(() => undefined);
        await viewport(page, null);
        await setLanguage(page, 'English');
      }
    });
  } finally {
    await viewport(page, null).catch(() => undefined);
    await stopOnPage(page).catch(() => undefined);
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
