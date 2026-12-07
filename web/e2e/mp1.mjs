// SPDX-License-Identifier: AGPL-3.0-or-later

// The Media page checks (slice mp1, decision 186), run inside the shared end-to-end run (run.mjs) on the shared page,
// server and accounts: the sidebar's Media entry right after Starred, the page's empty state with its way back to My
// files, a file played from My files that goes on in the mini player and then on the Media page — the same element,
// marked, never made again — with the queue table below it (mp1b: a click on row 2 plays it in the page's one player)
// and no mini player beside it, the mini player back on My files, the page's Stop and close that ends the session, the
// More menu's A-B loop and its sleep timer's End of this file, the More menu's Equalizer on an audio file (the choice
// kept across a reload while the sound plays on), and the page fitting a phone with no sideways scroll. Run it
// alone with SELFCLOUD_E2E_ONLY=mp1. The checks end signed in as the member, which the rest of the run expects; the
// interface's language and theme and the listing's view are put back afterwards.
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

// viewerShown says the viewer's dialog is on screen (its test id is only borne while it is the dialog).
const viewerShown = `(() => { const v = document.querySelector('[data-testid="preview"]'); return !!v && getComputedStyle(v).display !== 'none'; })()`;

async function closeViewer(page) {
  await page.evaluate(`document.querySelector('[data-testid="preview"] header button').click()`);
  await until(page, `!(${viewerShown})`, 10000, 'the viewer closes');
}

// setPhone is the phone these checks measure: 390 by 844, a touch screen.
async function setPhone(page, on) {
  if (on) {
    await page.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 1, mobile: true });
    await page.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 1 });
  } else {
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
    await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
  }
}

// stopOnPage presses the page's Stop and close, the X of the session's header on the page's stage. The wide header
// returns only after a width change reaches the player, so wait for the button before pressing it; a miss is named.
async function stopOnPage(page) {
  const stop = `[...document.querySelectorAll('[data-testid="media-page-stage"] button')].find((b) => b.getAttribute('aria-label') === 'Stop and close')`;
  await until(page, `!!(${stop})`, 5000, "the page's Stop and close");
  await page.evaluate(`(${stop}).click()`);
}

// clickTab presses one of the Media page's tabs by its label.
async function clickTab(page, label) {
  await page.evaluate(`[...document.querySelectorAll('[role="tab"]')].find((t) => t.textContent.trim() === ${q(label)})?.click()`);
}

// clickRow presses a library row by its name, the way a person's single click plays it. The row is found inside its tab's
// region: a tab already opened keeps its rows mounted (hidden), so a bare name search could find another tab's row.
const rowSel = (region, name) => `[role="region"][aria-label=${JSON.stringify(region)}] [role="row"][aria-label=${JSON.stringify(name)}]`;
async function clickRow(page, region, name) {
  await page.evaluate(`document.querySelector(${q(rowSel(region, name))})?.click()`);
}

// revealRow pages the library tab until the row named is drawn, the way a person does: the tab's Load more button while
// one shows, else the region's last row scrolled into view, which brings the sentinel that asks the next page. The
// search lists oldest first, so a new file sits past the first page of a big library; the row is sought inside its
// tab's region, for a tab already opened keeps its rows mounted (hidden).
async function revealRow(page, region, name, ms = 30000) {
  const deadline = Date.now() + ms;
  for (;;) {
    if (await page.evaluate(`!!document.querySelector(${q(rowSel(region, name))})`)) return;
    if (Date.now() > deadline) throw new Error(`the ${region} tab did not reveal the row ${name} in ${ms} ms`);
    await page.evaluate(`(() => {
      const r = document.querySelector(${q(`[role="region"][aria-label=${JSON.stringify(region)}]`)});
      if (!r) return;
      const pane = r.closest('.ant-tabs-tabpane') ?? r.parentElement;
      const more = [...pane.querySelectorAll('button')].find((b) => b.textContent.trim() === 'Load more' && !b.disabled && b.offsetParent !== null);
      if (more) more.click();
      else {
        const rows = r.querySelectorAll('[role="row"]');
        if (rows.length > 0) rows[rows.length - 1].scrollIntoView({ block: 'end' });
      }
    })()`);
    await sleep(500);
  }
}

// waitListed waits until the search lists the file under its type: the search indexes a file by a job after the upload.
// It asks by the file's name as well (q, the name without its extension), for the search lists hits oldest first and a
// big library's first page cannot hold a new file; the name narrows the hits to a page the file is on, and the exact
// name is still matched. It asks every 2 s, well under the search's sixty a minute per caller, so a slow index on a
// loaded machine cannot spend the account key's minute and refuse the later sections' searches. A 429 is not a failure:
// it waits 10 s and asks again, within the deadline.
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

// waitResumeSaved waits until a resume place written after the pause has left for the server and the answer came back.
// The mark is sampled with the before count, just before the pause: only a request still in flight that started at or
// after it can be this save, for an earlier section's request can outlive its end event in the flight record.
export async function waitResumeSaved(page, before, mark, ms = 15000) {
  const isResume = (r) => r.method === 'PUT' && r.url.includes('/resume');
  const deadline = Date.now() + ms;
  for (;;) {
    const sent = page.sent.filter(isResume).length;
    const pending = [...(page.inflight?.values() ?? [])].some((r) => r.url.includes('/resume') && r.at >= mark);
    if (sent > before && !pending) return;
    if (Date.now() > deadline) throw new Error(`the resume place was not saved in ${ms} ms`);
    await sleep(100);
  }
}

// moreNode names a visible More-menu entry by its text: a menu item or a submenu title. Submenu popups carry their own
// class, so match any menuitem that is not inside a hidden dropdown or submenu.
const moreNode = (text) => `[...document.querySelectorAll('[role="menuitem"]')].find((x) => x.textContent.trim() === ${q(text)} && !x.closest('.ant-dropdown-hidden, .ant-dropdown-menu-submenu-hidden'))`;

async function openMore(page) {
  await page.evaluate(`document.querySelector('[data-testid="media-controls"] button[aria-label="More options"]').click()`);
  await until(page, `!!(${moreNode('A-B loop')})`, 5000, 'the More menu');
}

async function moreItem(page, text) {
  await until(page, `!!(${moreNode(text)})`, 5000, `the menu item ${text}`);
}

// The submenus open on hover, as antd's do; a mouseover is what the browser sends for it.
async function openMoreSub(page, name) {
  await moreItem(page, name);
  await page.evaluate(`(${moreNode(name)}).dispatchEvent(new MouseEvent('mouseover', { bubbles: true }))`);
}

async function pickMore(page, text) {
  await moreItem(page, text);
  await page.evaluate(`(${moreNode(text)}).click()`);
}

export async function mp1Checks(h, { page, base, accountKey, accountID }) {
  const { api, rawPut, check } = h;
  const signIn = (who) => h.signIn(page, who);
  const signOut = () => h.signOut(page);
  // The shared run's interface settings and listing view, put back when the checks end.
  const kept = await page.evaluate(`(() => ({ lang: localStorage.getItem('selfcloud.lang'), theme: localStorage.getItem('selfcloud.theme'), files: localStorage.getItem('selfcloud.files') }))()`);
  // The picture choices the person already kept, put back the same way: the Picture step writes its own.
  const keptPicture = await page.evaluate(`Object.fromEntries(Object.keys(localStorage).filter((k) => k.startsWith('selfcloud.picture.')).map((k) => [k, localStorage.getItem(k)]))`);
  // The equalizer choices the person already kept, put back the same way: the Equalizer step writes its own.
  const keptEq = await page.evaluate(`Object.fromEntries(Object.keys(localStorage).filter((k) => k.startsWith('selfcloud.equalizer.')).map((k) => [k, localStorage.getItem(k)]))`);
  // The fixtures: a folder of the owner's own with two audio files, one of them played and marked.
  const folder = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'MP1 media' })).id;
  const tone = await readFile(join(media, 'tone.ogg'));
  for (const name of ['mp1-one.ogg', 'mp1-two.ogg']) {
    await rawPut(base, `/api/v1/folders/${folder}/files?path=${encodeURIComponent(`/${name}`)}`, accountKey, tone, 'audio/ogg');
  }
  // A tagged song and a video, for the library tabs (mp4): the Music tab reads the tags, the Videos tab lists the video.
  const tagged = await readFile(join(media, 'tag24.mp3'));
  await rawPut(base, `/api/v1/folders/${folder}/files?path=${encodeURIComponent('/tag24.mp3')}`, accountKey, tagged, 'audio/mpeg');
  const clip = await readFile(join(media, 'clip.webm'));
  await rawPut(base, `/api/v1/folders/${folder}/files?path=${encodeURIComponent('/mp1-clip.webm')}`, accountKey, clip, 'video/webm');
  const folderURL = `${base}/files/${folder}`;

  await signOut();
  try {
    await signIn(OWNER);
    // The words these checks read are the English ones; the theme is the light one.
    await page.goto(base + '/');
    await page.evaluate(`localStorage.setItem('selfcloud.lang', 'en'); localStorage.setItem('selfcloud.theme', 'light'); true`);
    await page.goto(base + '/');

    await step('Media sits right after Starred in the sidebar', async () => {
      await until(page, `!!document.querySelector('[data-testid="account-menu"]')`, 15000, 'the shell');
      const texts = await page.evaluate(`[...document.querySelectorAll('[role="menu"] [role="menuitem"]')].map((x) => x.textContent.trim())`);
      const i = texts.indexOf('Starred');
      check(i >= 0 && texts[i + 1] === 'Media', `Media is right after Starred (${texts.join(', ')})`);
    });

    await step('the Media page with no session offers the way back to My files', async () => {
      await h.clickNav(page, 'Media');
      await until(page, `location.pathname === '/media'`, 10000, 'the Media page');
      await until(page, `document.body.innerText.includes('Nothing is playing')`, 15000, 'the empty state');
      check(await page.evaluate(`document.body.innerText.includes('Play a video or a song from your files and it shows here.')`), 'the empty state says what to do');
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.textContent.trim() === 'Go to My files').click()`);
      // My files opens at /files and settles on the root folder's own address.
      await until(page, `location.pathname === '/files' || location.pathname.startsWith('/files/')`, 10000, 'My files');
    });

    await step('a file played from the folder starts in the mini player without a viewer, marked', async () => {
      await openFolder(page, folderURL, 'mp1-one.ogg');
      await dblClick(page, await rowPoint(page, 'mp1-one.ogg'));
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 15000, 'the mini player');
      check(await page.evaluate(`!document.querySelector('[data-testid="preview"]')`), 'desktop audio does not open the viewer');
      await playing(page);
      await page.evaluate(`(() => { const el = document.querySelector('audio'); el.__mp1 = 1; window.__mp1el = el; return true; })()`);
    });

    await step('the Media page hosts the same element, with the queue below and no mini player', async () => {
      await h.clickNav(page, 'Media');
      await until(page, `location.pathname === '/media'`, 10000, 'the Media page');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] audio')`, 15000, 'the player on the page stage');
      check(await page.evaluate(`document.querySelector('[data-testid="media-page-stage"] audio') === window.__mp1el && window.__mp1el.__mp1 === 1`), 'the same marked element is on the page stage');
      // The table is lazy (mp1b), so it arrives a tick after the page's host is given.
      await until(page, `!!document.querySelector('[data-testid="media-page-queue"] [data-testid="media-queue-table"]')`, 15000, 'the queue table in the page host');
      check(await page.evaluate(`!!document.querySelector('[data-testid="media-page-queue"] [data-testid="media-queue-table"]')`), 'the queue table is in the page queue host');
      check(await page.evaluate(`!document.querySelector('[data-testid="media-mini"]') && !document.querySelector('[data-testid="preview"]')`), 'no mini player and no dialog beside the page');
      check(await page.evaluate(`!window.__mp1el.paused`), 'the file plays on');
      const t1 = await page.evaluate(`window.__mp1el.currentTime`);
      await sleep(1200);
      const t2 = await page.evaluate(`window.__mp1el.currentTime`);
      check(t2 > t1 + 0.5, `the place goes on (${t1.toFixed(2)} s, then ${t2.toFixed(2)} s), not restarted`);
    });

    await step('the page queue is a table, and a click on row 2 plays it in the page player', async () => {
      // The folder holds four playable files (mp4 adds a tagged song and a video for the library tabs), so the queue
      // lists four rows; the two tracks are found by name, not by their place in the list.
      const qrow = (name) => `[data-testid="media-page-queue"] [data-testid="media-qrow"][aria-label=${JSON.stringify(name)}]`;
      await until(page, `document.querySelectorAll('[data-testid="media-page-queue"] [data-testid="media-qrow"]').length === 4`, 15000, 'the four queue rows');
      check(await page.evaluate(`!!document.querySelector('[data-testid="media-page-queue"] [data-testid="media-queue-table"]') && !document.querySelector('[data-testid="media-page-queue"] [data-testid="media-row"]')`), 'the queue is the table, with no drawer rows');
      check(await page.evaluate(`(() => { const on = document.querySelector(${q(qrow('mp1-one.ogg'))}); const off = document.querySelector(${q(qrow('mp1-two.ogg'))}); return !!on && !!off && on.classList.contains('media-qrow--on') && !off.classList.contains('media-qrow--on'); })()`), 'the playing row is marked');
      // A click on mp1-two's name plays it through the session's one player, on the page's stage.
      const p = await page.evaluate(`(() => {
        const row = document.querySelector(${q(qrow('mp1-two.ogg'))});
        row.scrollIntoView({ block: 'center' });
        const r = (row.querySelector('bdi') ?? row).getBoundingClientRect();
        return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
      })()`);
      await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: p.x, y: p.y, button: 'left', buttons: 1, clickCount: 1 });
      await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: p.x, y: p.y, button: 'left', buttons: 0, clickCount: 1 });
      await until(page, `(() => { const v = ${MEDIA}; return !!v && v.getAttribute('aria-label') === 'mp1-two.ogg' && v.readyState >= 2; })()`, 20000, 'row 2 has data');
      await playing(page);
      check(await page.evaluate(`document.querySelectorAll('audio').length === 1 && document.querySelector('[data-testid="media-page-stage"] audio') === document.querySelector('audio')`), 'one player, in the page stage, plays row 2');
      check(await page.evaluate(`(() => { const on = document.querySelector(${q(qrow('mp1-two.ogg'))}); const off = document.querySelector(${q(qrow('mp1-one.ogg'))}); return !!on && !!off && on.classList.contains('media-qrow--on') && !off.classList.contains('media-qrow--on'); })()`), 'the mark moves to row 2');
      // The element is made once for the file that plays (decision 186): carry the identity mark to the session's current
      // element, so the checks that follow judge the same one.
      await page.evaluate(`(() => { const el = document.querySelector('audio'); el.__mp1 = 1; window.__mp1el = el; return true; })()`);
    });

    await step('My files brings the mini player back with the same element', async () => {
      await h.clickNav(page, 'My files');
      await until(page, `location.pathname === '/files' || location.pathname.startsWith('/files/')`, 10000, 'My files');
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 10000, 'the mini player');
      check(await page.evaluate(`document.querySelector('audio') === window.__mp1el && window.__mp1el.__mp1 === 1 && !window.__mp1el.paused`), 'the same marked element plays on in the mini player');
    });

    await step("the page's Stop and close ends the session and shows the empty state", async () => {
      await h.clickNav(page, 'Media');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] audio')`, 15000, 'the player on the page');
      await stopOnPage(page);
      await until(page, `!document.querySelector('audio') && document.body.innerText.includes('Nothing is playing')`, 10000, 'the session ends and the empty state shows');
      check(await page.evaluate(`!document.querySelector('[data-testid="media-mini"]')`), 'no mini player is left');
    });

    // The library tabs (mp4): the search indexes the uploads by a job, so wait for them to be listed before opening a tab.
    await waitListed(api, base, accountKey, 'audio', 'tag24.mp3');
    await waitListed(api, base, accountKey, 'video', 'mp1-clip.webm');

    await step('the Music tab lists the songs with their tags', async () => {
      await h.clickNav(page, 'Media');
      await until(page, `location.pathname === '/media'`, 10000, 'the Media page');
      await clickTab(page, 'Music');
      await until(page, `location.search.includes('tab=music')`, 10000, 'the Music tab');
      await revealRow(page, 'Music', 'tag24.mp3');
      const taggedText = await page.evaluate(`document.querySelector(${q(rowSel('Music', 'tag24.mp3'))}).textContent`);
      check(taggedText.includes('Artist One'), `the Music tab shows the artist (${taggedText})`);
      check(taggedText.includes('שלום עולם'), 'the Music tab shows the tag title');
      check(taggedText.includes('Album X'), 'the Music tab shows the album');
      await revealRow(page, 'Music', 'mp1-one.ogg');
      check(await page.evaluate(`!!document.querySelector(${q(rowSel('Music', 'mp1-one.ogg'))})`), 'the untagged song is listed by its name');
    });

    await step('clicking a song plays it in the page’s one player, on Now playing', async () => {
      await revealRow(page, 'Music', 'mp1-one.ogg');
      await clickRow(page, 'Music', 'mp1-one.ogg');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] audio')`, 15000, 'the player on the page stage');
      await until(page, `!location.search.includes('tab=')`, 10000, 'back to Now playing');
      // The address turns first and the tab's own mark follows in the next draw, so wait for the mark before judging it.
      const nowTab = `[...document.querySelectorAll('[role="tab"]')].find((t) => t.textContent.trim() === 'Now playing')?.getAttribute('aria-selected') === 'true'`;
      await until(page, nowTab, 10000, 'Now playing is the active tab');
      check(await page.evaluate(nowTab), 'Now playing is the active tab');
      await page.evaluate(`(() => { const el = document.querySelector('[data-testid="media-page-stage"] audio'); el.__mp4 = 1; window.__mp4el = el; return true; })()`);
      await playing(page);
      check(await page.evaluate(`document.querySelectorAll('audio').length === 1`), 'one audio element on the page');
      check(await page.evaluate(`!document.querySelector('[data-testid="media-mini"]') && !document.querySelector('[data-testid="preview"]')`), 'no mini player and no dialog beside the page');
    });

    await step('after a few seconds and a pause, Recently played lists the place stopped at', async () => {
      await until(page, `window.__mp4el.currentTime > 5`, 15000, 'a few seconds played');
      const before = page.sent.filter((r) => r.method === 'PUT' && r.url.includes('/resume')).length;
      const mark = Date.now();
      await page.evaluate(`window.__mp4el.pause()`);
      await waitResumeSaved(page, before, mark);
      await clickTab(page, 'Recently played');
      await until(page, `location.search.includes('tab=recent')`, 10000, 'the Recently played tab');
      await revealRow(page, 'Recently played', 'mp1-one.ogg');
      const prog = await page.evaluate(`document.querySelector(${q(rowSel('Recently played', 'mp1-one.ogg'))}).textContent`);
      check(/0:0[5-9] of 0:08/.test(prog), `Recently played shows the place stopped at (${prog})`);
      check(await page.evaluate(`document.querySelector('[data-testid="media-page-stage"] audio') === window.__mp4el && window.__mp4el.paused`), 'the same paused element stays on the hidden stage');
      check(await page.evaluate(`!!document.querySelector('[data-testid="media-page-queue"] [data-testid="media-queue-table"]')`), 'the queue table stays in its host across the tab change');
    });

    await step('the Videos tab lists the uploaded video', async () => {
      await clickTab(page, 'Videos');
      await until(page, `location.search.includes('tab=videos')`, 10000, 'the Videos tab');
      // Wait for the tab's read to settle: a row, or the empty state inside the table's frame.
      await until(page, `(() => { const r = document.querySelector('[role="region"][aria-label="Videos"]'); return !!r && (!!r.querySelector('[role="row"]') || !!r.querySelector('.empty-title')); })()`, 15000, 'the Videos tab settles');
      await revealRow(page, 'Videos', 'mp1-clip.webm');
      const hasVideo = await page.evaluate(`!!document.querySelector(${q(rowSel('Videos', 'mp1-clip.webm'))})`);
      // waitListed already proved the search lists the video, so a missing row here is a bug, not a reason to skip.
      check(hasVideo, 'the Videos tab lists the uploaded video');
      const vidText = await page.evaluate(`document.querySelector(${q(rowSel('Videos', 'mp1-clip.webm'))}).textContent`);
      check(vidText.includes('MP1 media'), `the Videos tab shows the folder (${vidText})`);
      // End the session so the phone check below starts from the empty state, as it expects.
      await stopOnPage(page);
      await until(page, `!document.querySelector('audio')`, 10000, 'the session ends');
    });

    // The More menu's A-B loop: A at about a second and B at two and a half, both set paused so the places are exact.
    // Once B is set the place must return below B after it reaches B, with a second's slack for the element's own
    // timeupdate pace, and play on from A.
    await step("the More menu's A-B loop returns the place to A at B", async () => {
      await openFolder(page, folderURL, 'mp1-one.ogg');
      await dblClick(page, await rowPoint(page, 'mp1-one.ogg'));
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 15000, 'the mini player');
      await playing(page);
      await h.clickNav(page, 'Media');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] audio')`, 15000, 'the player on the page');
      await page.evaluate(`(() => { const v = ${MEDIA}; v.pause(); v.currentTime = 1; return true; })()`);
      await openMore(page);
      await openMoreSub(page, 'A-B loop');
      await pickMore(page, 'Set start (A)');
      await page.evaluate(`(() => { const v = ${MEDIA}; v.currentTime = 2.5; return true; })()`);
      await openMore(page);
      await openMoreSub(page, 'A-B loop');
      await pickMore(page, 'Set end (B)');
      await page.evaluate(`(() => { const v = ${MEDIA}; v.play(); return true; })()`);
      await until(page, `(() => { const v = ${MEDIA}; return !!v && v.currentTime < 2.5; })()`, 2500, 'the place returns below B');
      check(await page.evaluate(`(() => { const v = ${MEDIA}; return v.currentTime >= 0.9 && v.currentTime < 2.5; })()`), 'the place is back at A, below B');
      await until(page, `(() => { const v = ${MEDIA}; return v.currentTime > 1.6; })()`, 5000, 'the loop plays on from A');
      await openMore(page);
      await openMoreSub(page, 'A-B loop');
      await pickMore(page, 'Clear loop');
    });

    // End of this file: the file ends near its own end, and the queue does not move to the next track. The element
    // stays ended, the playing name is unchanged, and the choice is spent (the menu shows Off again).
    await step("the sleep timer's End of this file keeps the ended file on screen", async () => {
      await openMore(page);
      await openMoreSub(page, 'Sleep timer');
      await pickMore(page, 'End of this file');
      await page.evaluate(`(() => { const v = ${MEDIA}; v.__mp5 = 1; v.currentTime = Math.max(0, (v.duration || 8) - 0.8); return true; })()`);
      await until(page, `(() => { const v = ${MEDIA}; return !!v && v.ended; })()`, 10000, 'the file ends');
      await sleep(1500);
      const st = await page.evaluate(`(() => { const v = ${MEDIA}; return { same: !!v && v.__mp5 === 1, ended: !!v && v.ended, name: v ? v.getAttribute('aria-label') : null, row: (document.querySelector('[data-testid="media-page-queue"] .media-qrow--on') || {}).textContent || '' }; })()`);
      check(st.same && st.ended, 'the same element stays ended');
      check(st.name === 'mp1-one.ogg' && st.row.includes('mp1-one.ogg'), `the playing name is unchanged (${st.name}; row ${st.row.slice(0, 40)})`);
      await openMore(page);
      await openMoreSub(page, 'Sleep timer');
      await moreItem(page, 'Off');
      check(await page.evaluate(`(${moreNode('Off')}).classList.contains('ant-dropdown-menu-item-selected')`), 'the sleep timer is Off again');
      await page.evaluate(`document.querySelector('[data-testid="media-controls"] button[aria-label="More options"]').click()`);
      await stopOnPage(page);
      await until(page, `!document.querySelector('audio')`, 10000, 'the session ends');
    });

    // The More menu's Picture: Brightness to 120 styles the video at once, the choice survives a reload and a fresh
    // open of the same video, and Reset returns the filter to none. The fixture video is the one these checks already
    // uploaded; nothing new is left in the owner's space, and the kept choice is put back at the end.
    await step("the More menu's Picture keeps the video's look across a reload", async () => {
      const brightness = `[role="slider"][aria-label="Brightness"]`;
      const panelButton = (name) => `[...document.querySelectorAll('.ant-modal button')].find((b) => b.textContent.trim() === ${q(name)})`;
      const openPanel = async () => {
        await openMore(page);
        await pickMore(page, 'Picture…');
        await until(page, `!!document.querySelector(${q(brightness)})`, 5000, 'the Picture panel');
      };
      const filterOf = `(() => { const v = ${MEDIA}; return v ? getComputedStyle(v).filter : null; })()`;
      await openFolder(page, folderURL, 'mp1-clip.webm');
      await dblClick(page, await rowPoint(page, 'mp1-clip.webm'));
      await until(page, viewerShown, 15000, 'the viewer opens');
      await playing(page);
      // The page takes the session from the open viewer: closing the viewer would end a video's session.
      await h.clickNav(page, 'Media');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] video')`, 15000, 'the video on the page');
      await openPanel();
      // Four steps of 5 up from 100: the handle takes the arrow keys, as antd's sliders do. Each press is its own task,
      // so the slider's re-render lands between them and the next press reads the new value.
      for (let i = 0; i < 4; i++) {
        await page.evaluate(`(() => { const h = document.querySelector(${q(brightness)}); h.focus(); h.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp', keyCode: 38, bubbles: true })); return true; })()`);
      }
      await until(page, `(${filterOf} || '').includes('brightness(1.2)')`, 5000, 'the video at brightness 1.2');
      check(await page.evaluate(`(${filterOf} || '').includes('brightness(1.2)')`), `the video's filter carries brightness(1.2) (${await page.evaluate(filterOf)})`);
      await page.evaluate(`${panelButton('Close')}.click()`);
      // A reload and a fresh open of the same video: the kept choice styles the new element.
      await page.goto(base + '/');
      await openFolder(page, folderURL, 'mp1-clip.webm');
      await dblClick(page, await rowPoint(page, 'mp1-clip.webm'));
      await until(page, viewerShown, 15000, 'the viewer opens again');
      await playing(page);
      await h.clickNav(page, 'Media');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] video')`, 15000, 'the video on the page again');
      await until(page, `(${filterOf} || '').includes('brightness(1.2)')`, 5000, 'the kept brightness on the new element');
      check(await page.evaluate(`(${filterOf} || '').includes('brightness(1.2)')`), 'the kept brightness survives the reload');
      await openPanel();
      await page.evaluate(`${panelButton('Reset')}.click()`);
      await until(page, `${filterOf} === 'none'`, 5000, 'the filter back to none');
      check(await page.evaluate(`${filterOf} === 'none'`), 'Reset returns the filter to none');
      await page.evaluate(`${panelButton('Close')}.click()`);
      await stopOnPage(page);
      await until(page, `!document.querySelector('video')`, 10000, 'the session ends');
    });

    // The More menu's Save frame: the picture on screen at 1.2 s goes to the top of the owner's My files as a PNG,
    // named for the file and the place, through the shared upload queue as any upload. The checks read the owner's
    // used bytes first, judge the saved frame through the API (its PNG signature and its IHDR size against the
    // video's own), and delete it for good in a finally, so the used bytes are as the step found them.
    await step("the More menu's Save frame keeps the picture on screen in My files", async () => {
      const pngName = 'mp1-clip 0-01.png';
      // The owner's personal folder and used bytes, through the account key as the section's other reads.
      const storage = await api(base, 'GET', `/api/v1/accounts/${accountID}/storage?users_limit=50`, accountKey);
      const ownerUser = (storage.users ?? []).find((u) => u.email === OWNER.email);
      check(!!ownerUser, 'the owner is in the account storage listing');
      const spaces = await api(base, 'GET', '/api/v1/folders', accountKey);
      const pf = (spaces.items ?? []).find((f) => f.kind === 'personal' && f.owner_user_id === ownerUser.id)?.id ?? null;
      check(!!pf, 'the owner has a personal folder');
      const rootOf = () => api(base, 'GET', `/api/v1/folders/${pf}/children?path=%2F&limit=200`, accountKey);
      // A frame an earlier run of this step left is this step's own to remove: the name is fixed by the place.
      const leftover = ((await rootOf()).items ?? []).find((n) => n.name === pngName);
      if (leftover) {
        await api(base, 'DELETE', `/api/v1/nodes/${leftover.id}`, accountKey).catch(() => {});
        await api(base, 'DELETE', `/api/v1/trash/${leftover.id}`, accountKey).catch(() => {});
      }
      const usedBefore = ownerUser.used_bytes;
      check(typeof usedBefore === 'number', `the owner's used bytes are read (${usedBefore})`);
      let frameId = null;
      let failed = false;
      try {
        await openFolder(page, folderURL, 'mp1-clip.webm');
        await dblClick(page, await rowPoint(page, 'mp1-clip.webm'));
        await until(page, viewerShown, 15000, 'the viewer opens');
        await playing(page);
        // The page takes the session from the open viewer: closing the viewer would end a video's session.
        await h.clickNav(page, 'Media');
        await until(page, `!!document.querySelector('[data-testid="media-page-stage"] video')`, 15000, 'the video on the page');
        // The place is exact: paused at 1.2 s, so the floored name carries 0-01.
        await page.evaluate(`(() => { const v = ${MEDIA}; v.pause(); v.currentTime = 1.2; return true; })()`);
        await until(page, `(() => { const v = ${MEDIA}; return !!v && Math.abs(v.currentTime - 1.2) < 0.05 && v.readyState >= 2; })()`, 5000, 'the place at 1.2 s');
        const dims = await page.evaluate(`(() => { const v = ${MEDIA}; return { w: v.videoWidth, h: v.videoHeight }; })()`);
        await openMore(page);
        await pickMore(page, 'Save frame');
        // The frame reaches the top of My files through the shared upload queue; the API listing is the judge.
        const deadline = Date.now() + 30000;
        for (;;) {
          const found = ((await rootOf()).items ?? []).find((n) => n.name === pngName);
          if (found) { frameId = found.id; break; }
          if (Date.now() > deadline) throw new Error(`${pngName} did not reach the top of My files in 30 seconds`);
          await sleep(500);
        }
        check(true, `${pngName} is at the top of the owner's My files`);
        const res = await fetch(base + `/api/v1/nodes/${frameId}/content`, { headers: { Authorization: `Bearer ${accountKey}` } });
        if (!res.ok) throw new Error(`the frame's content read: ${res.status}`);
        const bytes = new Uint8Array(await res.arrayBuffer());
        const signature = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a];
        check(signature.every((b, i) => bytes[i] === b), 'the saved frame carries the PNG signature');
        const ihdr = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
        const w = ihdr.getUint32(16);
        const hh = ihdr.getUint32(20);
        check(w === dims.w && hh === dims.h, `the frame's IHDR size is the video's (${w}x${hh} of ${dims.w}x${dims.h})`);
      } catch (err) {
        failed = true;
        throw err;
      } finally {
        // The frame goes to the trash and then out of it for good, as mp2b cleans up, so the owner's used bytes
        // come down even when a check failed mid-step.
        if (frameId !== null) {
          await api(base, 'DELETE', `/api/v1/nodes/${frameId}`, accountKey).catch(() => {});
          await api(base, 'DELETE', `/api/v1/trash/${frameId}`, accountKey).catch(() => {});
        }
        const after = await api(base, 'GET', `/api/v1/accounts/${accountID}/storage?users_limit=50`, accountKey).catch(() => null);
        const usedAfter = (after?.users ?? []).find((u) => u.email === OWNER.email)?.used_bytes ?? null;
        if (failed) console.log(`INFO the owner's used bytes: ${usedBefore} before, ${usedAfter} after the failed checks`);
        else check(usedAfter === usedBefore, `the owner's used bytes are as the step found them (${usedBefore} before, ${usedAfter} after)`);
      }
      await stopOnPage(page);
      await until(page, `!document.querySelector('video')`, 10000, 'the session ends');
    });

    // The More menu's Equalizer: On and the Bass preset on the audio fixture these checks already uploaded; the panel
    // shows the choice, the sound path plays on while it is applied, a reload and a fresh open still show it, and Reset
    // and Off spend it. Nothing new is left in the owner's space, and the kept choice is put back at the end.
    await step("the More menu's Equalizer keeps its choice across a reload while the sound plays on", async () => {
      const panelButton = (name) => `[...document.querySelectorAll('.ant-modal button')].find((b) => b.textContent.trim() === ${q(name)})`;
      const presetItem = (name) => `[...document.querySelectorAll('.ant-modal .ant-segmented-item')].find((x) => x.textContent.trim() === ${q(name)})`;
      const eqSwitch = `document.querySelector('.ant-modal [role="switch"]')`;
      const bassOn = `(() => { const s = ${eqSwitch}; const b = ${presetItem('Bass')}; return !!s && !!b && s.getAttribute('aria-checked') === 'true' && b.classList.contains('ant-segmented-item-selected'); })()`;
      const openPanel = async () => {
        await openMore(page);
        await pickMore(page, 'Equalizer…');
        await until(page, `!!document.querySelector('.ant-modal [role="slider"][aria-label="31 Hz"]')`, 5000, 'the Equalizer panel');
      };
      await openFolder(page, folderURL, 'mp1-one.ogg');
      await dblClick(page, await rowPoint(page, 'mp1-one.ogg'));
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 15000, 'the mini player');
      await playing(page);
      await h.clickNav(page, 'Media');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] audio')`, 15000, 'the player on the page');
      // Paused at the start while the panel is used, so the short fixture cannot end and move the queue on.
      await page.evaluate(`(() => { const v = ${MEDIA}; v.pause(); v.currentTime = 0; return true; })()`);
      await openPanel();
      await page.evaluate(`${eqSwitch}.click()`);
      await until(page, `${eqSwitch}.getAttribute('aria-checked') === 'true'`, 5000, 'the switch on');
      await page.evaluate(`${presetItem('Bass')}.click()`);
      await until(page, bassOn, 5000, 'the panel shows Bass and the switch on');
      check(await page.evaluate(bassOn), 'the panel shows Bass and the switch on');
      // The sound path still runs: the place goes on at least a second within three, with the graph applied.
      await page.evaluate(`(() => { const v = ${MEDIA}; v.play(); return true; })()`);
      const t0 = await page.evaluate(`${MEDIA}.currentTime`);
      await until(page, `${MEDIA}.currentTime >= ${t0 + 1}`, 3000, 'the place goes on a second');
      check(await page.evaluate(`${MEDIA}.currentTime >= ${t0 + 1}`), 'the sound path plays on with the equalizer on');
      await page.evaluate(`${panelButton('Close')}.click()`);
      // A reload and a fresh open of the same file: the kept choice meets the new element, and the panel still shows it.
      await page.goto(base + '/');
      await openFolder(page, folderURL, 'mp1-one.ogg');
      await dblClick(page, await rowPoint(page, 'mp1-one.ogg'));
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 15000, 'the mini player after reload');
      await playing(page);
      await h.clickNav(page, 'Media');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] audio')`, 15000, 'the player on the page again');
      await openPanel();
      await until(page, bassOn, 5000, 'the kept Bass and On after the reload');
      check(await page.evaluate(bassOn), 'the kept choice survives the reload');
      await page.evaluate(`${panelButton('Reset')}.click()`);
      const flat = `document.querySelector('.ant-modal [role="slider"][aria-label="31 Hz"]').getAttribute('aria-valuenow') === '0'`;
      await until(page, flat, 5000, 'Reset returns the first band to 0');
      check(await page.evaluate(flat), 'Reset returns the gains to flat');
      await page.evaluate(`${eqSwitch}.click()`);
      await until(page, `${eqSwitch}.getAttribute('aria-checked') === 'false'`, 5000, 'the switch off');
      check(await page.evaluate(`${eqSwitch}.getAttribute('aria-checked') === 'false'`), 'the switch turns off');
      await page.evaluate(`${panelButton('Close')}.click()`);
      await stopOnPage(page);
      await until(page, `!document.querySelector('audio')`, 10000, 'the session ends');
    });

    await step('the Media page fits a phone with no sideways scroll', async () => {
      await openFolder(page, folderURL, 'mp1-one.ogg');
      await dblClick(page, await rowPoint(page, 'mp1-one.ogg'));
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 15000, 'the mini player');
      await playing(page);
      await h.clickNav(page, 'Media');
      await until(page, `!!document.querySelector('[data-testid="media-page-stage"] audio')`, 15000, 'the player on the page');
      await setPhone(page, true);
      await until(page, `!!document.querySelector('.media-box--album')`, 5000, 'the album layout at phone width');
      const over = await page.evaluate(`Math.max(document.documentElement.scrollWidth, document.body.scrollWidth) - window.innerWidth`);
      check(over <= 0, `no horizontal overflow at 390x844 (overflow ${over}px)`);
      // The album-page header has no back at phone width, so widen to reach the page's Stop and close.
      await setPhone(page, false);
      await until(page, `!document.querySelector('.media-box--album')`, 5000, 'the album layout goes at the wide width');
      await stopOnPage(page);
      await until(page, `!document.querySelector('audio')`, 10000, 'the session ends');
    });
  } finally {
    await setPhone(page, false);
    const restore = [['selfcloud.lang', kept.lang], ['selfcloud.theme', kept.theme], ['selfcloud.files', kept.files]];
    await page.evaluate(`(() => { for (const [k, v] of ${q(restore)}) { if (v === null) localStorage.removeItem(k); else localStorage.setItem(k, v); } return true; })()`);
    await page.evaluate(`(() => { for (const k of Object.keys(localStorage).filter((x) => x.startsWith('selfcloud.picture.'))) localStorage.removeItem(k); for (const [k, v] of Object.entries(${q(keptPicture)})) localStorage.setItem(k, v); return true; })()`);
    await page.evaluate(`(() => { for (const k of Object.keys(localStorage).filter((x) => x.startsWith('selfcloud.equalizer.'))) localStorage.removeItem(k); for (const [k, v] of Object.entries(${q(keptEq)})) localStorage.setItem(k, v); return true; })()`);
  }
  // The phone size was just left: a fresh load of the shell lets the account menu open at the desktop size.
  await page.goto(base + '/');
  await until(page, `!!document.querySelector('[data-testid="account-menu"]') || location.pathname === '/login'`, 15000, 'the shell after the phone size');
  await signOut();
  await signIn(MEMBER);
  console.log('mp1 checks passed');
}
