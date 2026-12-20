// SPDX-License-Identifier: AGPL-3.0-or-later

// The media checks of the second part of the player (slice x2), run inside the shared end-to-end run (run.mjs) on the
// shared page, server and accounts: a double click that plays with no press, the mini player across a real route change
// and after a sign-out, the mini bar's position slider in contrast with its bar in both themes, a saved place across a
// reload and not for another person, the subtitles beside a video (a WebVTT file and a Windows-1255 SRT file) with their
// cues kept above the bar, the phone's bar that hides while a video plays, and, when SELFCLOUD_X2_SHOTS asks for them,
// the screenshots (1 writes them into e2e-out/shots-x2, any other value is the folder). Run it alone with SELFCLOUD_E2E_ONLY=x2.
// The checks end signed in as the member, which the rest of the run expects; the interface's language and theme and the
// listing's view are put back afterwards.
import { readFileSync } from 'node:fs';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { setTheme } from './media.mjs';

const media = fileURLToPath(new URL('./media/', import.meta.url));
const repo = fileURLToPath(new URL('../../', import.meta.url));
const shots = await shotsDir();
const PASSWORD = 'correct horse battery staple';
// The same people as the shared run's owner and member (run.mjs), who sign in with these.
const OWNER = { email: 'olivia@example.com', name: 'Olivia Owner', password: PASSWORD };
const MEMBER = { email: 'mateo@example.com', name: 'Mateo Member', password: PASSWORD };
const q = (v) => JSON.stringify(v);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
// openSubs clicks the bar's Subtitles button (a programmatic click wakes the bar even while it is hidden on a phone).
// pickOption is the expression for an item in the open Subtitles menu — a track's radio, or a Timing/Size submenu item —
// found by its label; openSub clicks the named submenu's title to draw its items.
const openSubs = `document.querySelector('[data-testid="media-subs"]').click()`;
const pickOption = (name) => `[...document.querySelectorAll('.ant-dropdown-menu-item')].find((x) => x.textContent.trim() === ${q(name)})`;
const openSub = (name) => `[...document.querySelectorAll('.ant-dropdown-menu-submenu-title')].find((x) => x.textContent.trim() === ${q(name)})?.click()`;
// subPick opens the Subtitles menu, opens the named submenu (Timing or Size) and clicks the named item in it.
async function subPick(page, sub, item) {
  await page.evaluate(openSubs);
  await until(page, `!!([...document.querySelectorAll('.ant-dropdown-menu-submenu-title')].find((x) => x.textContent.trim() === ${q(sub)}))`, 5000, `the ${sub} submenu`);
  await page.evaluate(openSub(sub));
  await until(page, `!!${pickOption(item)}`, 5000, `the ${item} item`);
  await page.evaluate(`${pickOption(item)}.click()`);
}
// videoShot captures a PNG of just the video's box, so two captures of the same paused frame line up pixel for pixel.
async function videoShot(page) {
  const box = await page.evaluate(`(() => { const r = ${MEDIA}.getBoundingClientRect(); return { x: r.left, y: r.top, width: r.width, height: r.height }; })()`);
  const { data } = await page.send('Page.captureScreenshot', { format: 'png', clip: { ...box, scale: 1 } });
  return data;
}
// cueTextHeight diffs two captures of one paused frame — the cue hidden, then showing — and returns the vertical span of the
// pixels that differ: the rendered cue text's height. Chromium's getComputedStyle(video, '::cue') does not report the
// author's percentage font size (it answers the video's own 14px for every size), so the rendered pixels are the measure.
async function cueTextHeight(page, hiddenURL, showingURL) {
  return page.evaluate(`(async () => {
    const load = (src) => new Promise((res, rej) => { const i = new Image(); i.onload = () => res(i); i.onerror = () => rej(new Error('decode')); i.src = src; });
    const [ia, ib] = await Promise.all([load(${q(hiddenURL)}), load(${q(showingURL)})]);
    const w = ia.width, h = ia.height;
    const draw = (img) => { const c = document.createElement('canvas'); c.width = w; c.height = h; const x = c.getContext('2d', { willReadFrequently: true }); x.drawImage(img, 0, 0); return x.getImageData(0, 0, w, h).data; };
    const da = draw(ia), db = draw(ib);
    let min = -1, max = -1;
    for (let y = 0; y < h; y++) {
      let n = 0;
      for (let x = 0; x < w; x++) {
        const i = (y * w + x) * 4;
        if (Math.abs(da[i] - db[i]) + Math.abs(da[i + 1] - db[i + 1]) + Math.abs(da[i + 2] - db[i + 2]) > 30) n++;
      }
      if (n > 3) { if (min < 0) min = y; max = y; }
    }
    return max >= 0 ? max - min + 1 : 0;
  })()`);
}

// parseRgb reads a computed colour, "rgb(...)" or "rgba(...)", over the colour it sits on (its alpha blended in).
function blendOver(css, behind) {
  const m = /rgba?\(([^)]+)\)/.exec(css);
  if (!m) throw new Error(`not a colour: ${css}`);
  const [r, g, b, a = 1] = m[1].split(',').map((x) => parseFloat(x));
  return [0, 1, 2].map((i) => [r, g, b][i] * a + behind[i] * (1 - a));
}
// contrast is the WCAG contrast ratio of two colours given as [r, g, b] in 0-255.
function contrast(c1, c2) {
  const lum = (c) => {
    const [r, g, b] = c.map((v) => {
      const x = v / 255;
      return x <= 0.03928 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  const [hi, lo] = [lum(c1), lum(c2)].sort((a, b) => b - a);
  return (hi + 0.05) / (lo + 0.05);
}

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
      // The page's state and its requests not ended, so a listing that never shows says whether its read is still out
      // (gate stfu4d: twice "Loading the folder" in the player sections).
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

// tap is one touch on a phone.
async function tap(page, { x, y }) {
  await page.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y }] });
  await sleep(60);
  await page.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
}

// rowPoint is the centre of a listing row's name, scrolled into view.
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

// media is the element the player plays: in the viewer or the page it is in the media screen, and in the bar it is parked
// outside it (slice pb1). The first match keeps the viewer's element when both could exist.
const MEDIA = `(document.querySelector('[data-testid="media-screen"] video, [data-testid="media-screen"] audio') ?? document.querySelector('body > div[style*="display: none"] audio'))`;

// playing waits until the file on screen has data and plays (a bounded wait).
async function playing(page, ms = 20000) {
  await until(page, `(() => { const v = ${MEDIA}; return !!v && v.readyState >= 2; })()`, ms, 'the file has data');
  await until(page, `(() => { const v = ${MEDIA}; return !!v && !v.paused && v.currentTime > 0.2; })()`, 15000, 'the file plays');
}

// viewerShown says the viewer is on screen. The data-testid sits on the antd modal root; the wrap inside it gets display:none when closed, and the dialog stays in the page.
// BT1_GEOMETRY reads the bar's three groups along its inline direction (decision 273): the gaps from the centre to each side
// group, the room inside the bar, where the one shown Open the player is, the end group's buttons from its inline start, and
// whether the title runs past its box and is moving.
const BT1_GEOMETRY = `(() => {
  const bar = document.querySelector('[data-testid="media-mini"]');
  const rtl = getComputedStyle(bar).direction === 'rtl';
  const rect = (el) => el.getBoundingClientRect();
  const shown = (el) => rect(el).width > 0;
  const l = rect(bar.querySelector('.media-mini-left')), c = rect(bar.querySelector('.media-mini-centre')), r = rect(bar.querySelector('.media-mini-right'));
  const cs = getComputedStyle(bar);
  const opens = [...bar.querySelectorAll('.media-mini-open-start, .media-mini-open-end')].filter(shown);
  const order = [...bar.querySelectorAll('.media-mini-right button')].filter(shown).sort((a, b) => (rect(a).left - rect(b).left) * (rtl ? -1 : 1)).map((b) => b.getAttribute('aria-label'));
  const title = bar.querySelector('.media-mini-title'), bdi = title.querySelector('bdi');
  return {
    rtl,
    inner: bar.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight),
    startGap: rtl ? l.left - c.right : c.left - l.right,
    endGap: rtl ? c.left - r.right : r.left - c.right,
    opens: opens.length,
    openAtEnd: opens.length === 1 && !!opens[0].closest('.media-mini-right'),
    order,
    over: bdi.offsetWidth > title.clientWidth,
    moving: bdi.getAnimations().filter((a) => a.playState === 'running').length,
  };
})()`;
// OPEN_END_FROM is the room inside the bar from which Open the player sits between More and Close (decision 273); GAP is the
// least room between a side group and the centre, less a hair for subpixel layout.
const OPEN_END_FROM = 801;
const GAP = 12 - 0.02;
// BT1_WORDS are the end group's labels in each language the checks use, read from the catalogues, so a Hebrew page is read
// by its own words: More, Open the player, Close, and Now playing (the queue).
const BT1_WORDS = Object.fromEntries(['en', 'he'].map((lang) => {
  const words = JSON.parse(readFileSync(new URL(`../src/i18n/${lang}.json`, import.meta.url), 'utf8'));
  return [lang, { more: words['files.media.moreOptions'], open: words['files.mini.open'], close: words['files.mini.close'], queue: words['files.mini.queue'] }];
}));
// bt1Checks checks one bar reading: both side groups keep 12 px from the centre, one Open the player shows, and it is in the
// end group, between More and Close, exactly when the bar has OPEN_END_FROM px inside. check is the run's own; lang is the
// page's language, whose words the end group's labels are compared with.
function bt1Checks(check, g, label, lang = 'en') {
  const w = BT1_WORDS[lang];
  check(g.startGap >= GAP && g.endGap >= GAP, `${label}: the side groups keep 12 px from the centre (${JSON.stringify(g)})`);
  const atEnd = g.inner >= OPEN_END_FROM;
  check(g.opens === 1 && g.openAtEnd === atEnd, `${label}: one Open the player, ${atEnd ? 'in the end group' : 'after the title'} (${JSON.stringify(g)})`);
  if (atEnd) check(JSON.stringify(g.order.slice(-3)) === JSON.stringify([w.more, w.open, w.close]), `${label}: the end group reads More, Open the player, Close (${g.order.join(', ')})`);
  else check(!g.order.includes(w.open), `${label}: the end group has no Open the player (${g.order.join(', ')})`);
}
// BT1_VOLUME reads the bar's volume slider, 0 px when hidden, and whether the bar shows its queue button.
const BT1_VOLUME = `(() => {
  const bar = document.querySelector('[data-testid="media-mini"]');
  const s = bar.querySelector('.media-mini-volume .ant-slider');
  return {
    slider: getComputedStyle(s).display === 'none' ? 0 : Math.round(s.getBoundingClientRect().width),
    queue: bar.querySelector('.media-mini-queue-btn').getBoundingClientRect().width > 0,
  };
})()`;
// bt1Band is the slider's width and whether the queue button is in the bar, for a pointer and the room inside the bar
// (decision 273): the queue button moves into More first, then the slider narrows, then it hides. null is the finger's grid,
// which keeps its own slider.
function bt1Band(touch, inner) {
  if (touch) {
    if (inner <= 800) return null;
    if (inner < 900) return { slider: 0, queue: true };
    if (inner < 1280) return { slider: 48, queue: false };
    if (inner < 1460) return { slider: 48, queue: true };
    return { slider: 100, queue: true };
  }
  if (inner < 584) return { slider: 0, queue: true };
  if (inner <= 650) return { slider: 40, queue: false };
  if (inner < 900) return { slider: 48, queue: false };
  if (inner < 1340) return { slider: 48, queue: true };
  return { slider: 100, queue: true };
}
// KEPT_VOLUME reads the volume and mute the player keeps in the browser for the next file (selfcloud.player), or the defaults.
const KEPT_VOLUME = `(() => { try { const v = JSON.parse(localStorage.getItem('selfcloud.player') ?? 'null'); if (v && typeof v.volume === 'number' && typeof v.muted === 'boolean') return { volume: v.volume, muted: v.muted }; } catch {} return { volume: 1, muted: false }; })()`;
// keepVolume sets the volume and mute on the playing element, which the player then keeps for the next file through its own
// volumechange handler, and waits until the browser holds them: a section puts back the volume it found.
async function keepVolume(page, kept) {
  await page.evaluate(`(() => { const v = ${MEDIA}; v.muted = ${kept.muted}; v.volume = ${kept.volume}; return true; })()`);
  await until(page, `(() => { const v = ${KEPT_VOLUME}; return Math.abs(v.volume - ${kept.volume}) < 0.001 && v.muted === ${kept.muted}; })()`, 5000, 'the kept volume put back');
}
// LONG_NAME is a 120-character file name, far wider than the bar's title box at every width.
const LONG_NAME = 'A_Long_Artist_Name_-_A_Rather_Long_Album_Title_-_01_-_A_Song_Title_That_Goes_On_And_On_Past_The_Edge_Of_The_Bar_Take.ogg';

const viewerShown = `(() => { const v = document.querySelector('[data-testid="preview"]'); if (!v) return false; const w = v.querySelector('.ant-modal-wrap') ?? v; return getComputedStyle(w).display !== 'none'; })()`;

async function closeViewer(page) {
  await page.evaluate(`document.querySelector('[data-testid="preview"] header button').click()`);
  try {
    await until(page, `!(${viewerShown})`, 10000, 'the viewer closes');
  } catch (err) {
    const info = await page.evaluate(`(() => { const v = document.querySelector('[data-testid="preview"]'); const w = v?.querySelector('.ant-modal-wrap') ?? v; return { found: !!v, wrapStyle: w?.getAttribute('style'), wrapClass: w?.className, mini: !!document.querySelector('[data-testid="media-mini"]'), url: location.pathname }; })()`);
    throw new Error(`${err.message}; ${JSON.stringify(info)}`);
  }
}

// dotOnRail measures the visible dot of a slider against where it belongs: on the rail, at the played part's end. The handle's
// box may be larger than the dot (a 44 px touch target), and nothing else in these checks sees where the dot is drawn.
const dotOnRail = (scope) => `(() => {
  const s = document.querySelector('${scope}');
  const h = s.querySelector('.ant-slider-handle');
  const rail = s.querySelector('.ant-slider-rail').getBoundingClientRect();
  const r = h.getBoundingClientRect();
  const a = getComputedStyle(h, '::after');
  const x = r.left + parseFloat(a.left) + parseFloat(a.width) / 2;
  const y = r.top + parseFloat(a.top) + parseFloat(a.height) / 2;
  const min = Number(h.getAttribute('aria-valuemin'));
  const span = (Number(h.getAttribute('aria-valuemax')) - min) || 1;
  const f = (Number(h.getAttribute('aria-valuenow')) - min) / span;
  return { dx: Math.round(x - (rail.left + rail.width * f)), dy: Math.round(y - (rail.top + rail.height / 2)) };
})()`;

async function setPhone(page, on) {
  if (on) {
    await page.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 800, deviceScaleFactor: 1, mobile: true });
    await page.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 1 });
  } else {
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
    await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
  }
}
async function setDesktopWidth(page, width) {
  await page.send('Emulation.setDeviceMetricsOverride', { width, height: 800, deviceScaleFactor: 1, mobile: false });
  await sleep(200);
}

// signOutHere signs out from the page that is open, without a reload, so the page keeps the audio element it was playing.
async function signOutHere(page) {
  await until(page, `!!document.querySelector('[data-testid="account-menu"]')`, 15000, 'the account menu');
  await page.evaluate(`document.querySelector('[data-testid="account-menu"]').click()`);
  await until(page, `[...document.querySelectorAll('.ant-dropdown-menu-item')].some((x) => x.textContent.includes('Sign out'))`, 10000, 'Sign out');
  await page.evaluate(`[...document.querySelectorAll('.ant-dropdown-menu-item')].find((x) => x.textContent.includes('Sign out')).click()`);
  await until(page, `location.pathname === '/login' && !!document.getElementById('login-email')`, 15000, 'the sign-in page');
}

// arrowKey presses an arrow key on the focused element: ArrowLeft is virtual key 37, ArrowRight 39.
async function arrowKey(page, key) {
  const vk = key === 'ArrowLeft' ? 37 : 39;
  await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key, code: key, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk });
  await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key, code: key, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk });
}

async function shortcut(page, key, modifiers = 2) {
  const code = key === 'Backspace' ? 'Backspace' : `Key${key.toUpperCase()}`;
  const vk = key === 'Backspace' ? 8 : key.toUpperCase().charCodeAt(0);
  await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key, code, modifiers, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk });
  await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key, code, modifiers, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk });
}
// alphaOf reads the alpha of a computed colour: 1 for a colour with no alpha, 0 for transparent.
const alphaOf = (css) => (css.startsWith('rgba(') ? parseFloat(css.slice(0, -1).split(',').pop()) : 1);

// setPrefs sets the interface language and theme the way the page keeps them, then reloads the page to take them.
async function setPrefs(page, url, lang, theme) {
  await page.goto(url);
  await page.evaluate(`localStorage.setItem('selfcloud.lang', ${q(lang)}); localStorage.setItem('selfcloud.theme', ${q(theme)}); true`);
  await page.goto(url);
}

// shotsDir is the folder for the pictures, or null when the run does not ask for them: 1 is the run's own e2e-out/shots-x2.
async function shotsDir() {
  const v = process.env.SELFCLOUD_X2_SHOTS;
  if (!v) return null;
  const dir = v === '1' ? join(repo, 'e2e-out', 'shots-x2') : v;
  await mkdir(dir, { recursive: true });
  return dir;
}

async function shot(page, name) {
  if (!shots) return;
  const { data } = await page.send('Page.captureScreenshot', { format: 'png' });
  await writeFile(join(shots, `${name}.png`), Buffer.from(data, 'base64'));
  console.log(`shot ${join(shots, `${name}.png`)}`);
}

// The subtitle files. The SRT is in Windows-1255 (the Hebrew code page): "שלום" is F9 EC E5 ED there.
const VTT = Buffer.from('WEBVTT\n\n00:00:01.000 --> 00:00:25.000\nHello from the WebVTT file\n');
const SRT = Buffer.from([
  ...Buffer.from('1\n00:00:01,000 --> 00:00:25,000\n'),
  0xf9, 0xec, 0xe5, 0xed, 0x0a,
  ...Buffer.from('\n'),
]);

export async function x2Checks(h, { page, base, accountKey, accountID, memberID, dir }) {
  const { api, rawPut, check } = h;
  const signIn = (who) => h.signIn(page, who);
  const signOut = () => h.signOut(page);
  // The shared run's interface settings and listing view, put back when the checks end.
  const kept = await page.evaluate(`(() => ({ lang: localStorage.getItem('selfcloud.lang'), theme: localStorage.getItem('selfcloud.theme'), files: localStorage.getItem('selfcloud.files') }))()`);
  // The fixtures: a folder of its own for the run's member (write), with audio, a video and the two subtitle files.
  const shared = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'X2 media' })).id;
  await api(base, 'PUT', `/api/v1/accounts/${accountID}/folders/${shared}/grants/${memberID}`, accountKey, { level: 'write' });
  for (const d of ['/media', '/audio']) {
    await api(base, 'POST', `/api/v1/folders/${shared}/directories`, accountKey, { path: d, parents: false });
  }
  const put = (folder, name, bytes, type) =>
    rawPut(base, `/api/v1/folders/${shared}/files?path=${encodeURIComponent(`${folder}/${name}`)}`, accountKey, bytes, type);
  const tone = await readFile(join(media, 'tone.ogg'));
  await put('/audio', 'track-one.ogg', tone, 'audio/ogg');
  await put('/audio', 'track-two.ogg', tone, 'audio/ogg');
  await put('/media', 'clip.webm', await readFile(join(media, 'clip.webm')), 'video/webm');
  await put('/media', 'clip.vtt', VTT, 'text/vtt');
  await put('/media', 'clip.srt', SRT, 'application/x-subrip');
  const children = (await api(base, 'GET', `/api/v1/folders/${shared}/children?path=%2F`, accountKey)).items;
  const dirID = (name) => children.find((n) => n.name === name)?.id;
  const audioURL = `${base}/files/${shared}/${dirID('audio')}`;
  const mediaURL = `${base}/files/${shared}/${dirID('media')}`;

  await signOut();
  try {
    await step('the owner signs in', async () => {
      await signIn(OWNER);
    });

    await step('a real double click plays the first audio file in the bar, with no press and no viewer', async () => {
      await openFolder(page, audioURL, 'track-one.ogg');
      await dblClick(page, await rowPoint(page, 'track-one.ogg'));
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 15000, 'the bar');
      await playing(page);
      check(await page.evaluate(`!document.querySelector('[data-testid="media-press"]')`), 'the file plays by the double click, and no press note shows');
      check(!(await page.evaluate(viewerShown)), 'no viewer opens for desktop audio');
      check(await page.evaluate(`location.pathname === ${q(new URL(audioURL).pathname)}`), 'the folder stays open');
    });

    await step('the bar leaves file-page shortcuts available: Backspace goes up and Ctrl+C copies a row', async () => {
      await page.evaluate(`document.activeElement instanceof HTMLElement && document.activeElement.blur()`);
      await shortcut(page, 'Backspace', 0);
      const parentPath = new URL(audioURL).pathname.split('/').slice(0, -1).join('/');
      await until(page, `location.pathname === ${q(parentPath)}`, 10000, 'the parent folder');
      check(await page.evaluate(`!!document.querySelector('[data-testid="media-mini"]')`), 'the audio keeps playing in the bar after going up');
      await until(page, `!!document.querySelector('[role="row"][aria-label="audio"]')`, 10000, 'the audio folder row in its parent');
      const p = await page.evaluate(`(() => { const mark = document.querySelector('[role="row"][aria-label="audio"] .row-mark'); if (!mark) return null; const r = mark.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
      if (!p) throw new Error('no selection mark for the audio row');
      await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: p.x, y: p.y, button: 'left', buttons: 1, clickCount: 1 });
      await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: p.x, y: p.y, button: 'left', buttons: 0, clickCount: 1 });
      await page.evaluate(`document.activeElement instanceof HTMLElement && document.activeElement.blur()`);
      await shortcut(page, 'c');
      await until(page, `document.body.innerText.includes('Copied. Open a folder and paste it there.')`, 5000, 'the copied notice');
      check(await page.evaluate(`!!document.querySelector('[data-testid="media-mini"]')`), 'Ctrl+C copies while the bar keeps playing');
    });

    await step('the desktop bar is centred, with its buttons above the track, and +10 moves the place forward', async () => {
      await page.evaluate(`(() => { const b = document.querySelector('[data-testid="rail-toggle"]'); if (b?.getAttribute('aria-label') === 'Show sidebar') b.click(); })()`);
      await setTheme(page, 'Light');
      for (const width of [600, 800, 992, 1024, 1280, 1440, 1920]) {
        await setDesktopWidth(page, width);
        const g = await page.evaluate(`(() => {
          const rect = (sel) => document.querySelector(sel).getBoundingClientRect();
          const b = rect('[data-testid="media-mini"]');
          const l = rect('.media-mini-left');
          const c = rect('.media-mini-centre');
          const r = rect('.media-mini-right');
          const btn = rect('.media-mini-buttons');
          const seek = rect('.media-mini-seek');
          const times = [...document.querySelectorAll('.media-mini-time')].map((x) => x.getBoundingClientRect());
          const rail = rect('.media-mini-seek .ant-slider-rail');
          const bookmarks = document.querySelector('.media-mini-bookmarks')?.getBoundingClientRect() ?? null;
          return { barCentre: b.left + b.width / 2, centre: c.left + c.width / 2, buttonsBottom: btn.bottom, seekTop: seek.top, leftRight: l.right, centreLeft: c.left, centreRight: c.right, rightLeft: r.left, timeCurrentLeft: times[0].left, timeCurrentRight: times[0].right, railLeft: rail.left, railRight: rail.right, timeDurationLeft: times[1].left, timeDurationRight: times[1].right, railWidth: rail.width, bookmarksLeft: bookmarks?.left ?? null, bookmarksRight: bookmarks?.right ?? null };
        })()`);
        check(Math.abs(g.barCentre - g.centre) <= 4, `${width}px: the centre group is centred in the bar (${g.centre.toFixed(0)} against ${g.barCentre.toFixed(0)})`);
        check(g.buttonsBottom <= g.seekTop, `${width}px: the buttons row is above the track (${g.buttonsBottom.toFixed(0)} against ${g.seekTop.toFixed(0)})`);
        check(g.leftRight <= g.centreLeft && g.centreRight <= g.rightLeft, `${width}px: the left, centre and right groups do not overlap (${JSON.stringify(g)})`);
        check(g.timeCurrentRight <= g.railLeft + 0.5 && g.timeDurationLeft >= g.railRight - 0.5 && g.railWidth >= 80 && g.timeCurrentLeft >= g.centreLeft && g.timeCurrentRight <= g.centreRight && g.railLeft >= g.centreLeft && g.railRight <= g.centreRight && g.timeDurationLeft >= g.centreLeft && g.timeDurationRight <= g.centreRight, `${width}px: seek labels stay outside the rail and all fit inside the centre (current-right ${g.timeCurrentRight.toFixed(1)}, rail-left ${g.railLeft.toFixed(1)}, rail-right ${g.railRight.toFixed(1)}, duration-left ${g.timeDurationLeft.toFixed(1)}, rail-width ${g.railWidth.toFixed(1)})`);
        if (g.bookmarksLeft !== null && g.bookmarksRight !== null) {
          check(Math.abs(g.railLeft - g.bookmarksLeft) <= 2 && Math.abs(g.railRight - g.bookmarksRight) <= 2, `${width}px: bookmark ticks align with the rail ends (${g.bookmarksLeft.toFixed(1)}–${g.bookmarksRight.toFixed(1)} against ${g.railLeft.toFixed(1)}–${g.railRight.toFixed(1)})`);
        }
        bt1Checks(check, await page.evaluate(BT1_GEOMETRY), `${width}px, a short title`);
      }
      await page.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 1 });
      for (const width of [600, 800, 1024, 1440]) {
        await page.send('Emulation.setDeviceMetricsOverride', { width, height: 768, deviceScaleFactor: 1, mobile: false });
        await sleep(150);
        const touch = await page.evaluate(`(() => {
          const r = (s) => document.querySelector(s).getBoundingClientRect();
          const b = r('[data-testid="media-mini"]'), l = r('.media-mini-left'), c = r('.media-mini-centre'), right = r('.media-mini-right');
          const rail = r('.media-mini-volume .ant-slider-rail');
          return { centreDelta: Math.abs((c.left + c.width / 2) - (b.left + b.width / 2)), overlap: l.right > c.left || c.right > right.left, leftRight: l.right, centreLeft: c.left, centreRight: c.right, rightLeft: right.left, volume: rail.width };
        })()`);
        check(touch.centreDelta <= 4 && !touch.overlap, `${width}px touch: bar groups do not overlap and centre remains centred (${JSON.stringify(touch)})`);
        if (width === 1024) check(touch.volume >= 100, `1024px touch: volume rail is at least 100px (${touch.volume})`);
      }
      await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
      await setDesktopWidth(page, 1280);
      // Open the player (slice pb2): the bar's own icon, between More and Close at this width (decision 273), shows the playing
      // audio full screen, and the viewer's Close brings the bar back. The element is marked, so both checks see the same one,
      // never a new player.
      await page.evaluate(`(() => { ${MEDIA}.dataset.pb2 = 'same'; return true; })()`);
      await page.evaluate(`document.querySelector('[data-testid="media-mini"] .media-mini-right button[aria-label="Open the player"]').click()`);
      await until(page, viewerShown, 10000, 'the viewer opened from the bar');
      check(await page.evaluate(`!document.querySelector('[data-testid="media-mini"]') && ${MEDIA}?.dataset.pb2 === 'same'`), 'Open the player shows the playing audio full screen, the bar hidden, the same element');
      await closeViewer(page);
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 10000, 'the bar after the viewer closes');
      check(await page.evaluate(`${MEDIA}?.dataset.pb2 === 'same'`), 'closing the viewer brings the bar back with the same audio element');
      // The short sample can end during the screenshots and remove the bar's audio element.
      await page.evaluate(`${MEDIA}?.pause()`);
      if (shots) {
        // Slice pb2's pictures (SELFCLOUD_X2_SHOTS set): the bar at 1280 and 600 and the viewer its Open the player icon
        // opens, light then dark, with the theme switched in place from the top bar.
        for (const theme of ['Light', 'Dark']) {
          await setTheme(page, theme);
          const t = theme.toLowerCase();
          for (const width of [1280, 600]) {
            await setDesktopWidth(page, width);
            await sleep(300);
            await shot(page, `pb2-bar-${width}-en-${t}`);
          }
          await setDesktopWidth(page, 1280);
          await page.evaluate(`document.querySelector('[data-testid="media-mini"] .media-mini-right button[aria-label="Open the player"]').click()`);
          await until(page, viewerShown, 10000, 'the viewer opened from the bar');
          await sleep(400);
          await shot(page, `pb2-viewer-1280-en-${t}`);
          await closeViewer(page);
          await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 10000, 'the bar after the viewer closes');
        }
        await setTheme(page, 'Light');
      }
      await page.evaluate(`(() => { const v = ${MEDIA}; v.pause(); v.currentTime = 0; return true; })()`);
      await until(page, `(() => { const v = ${MEDIA}; return !!v && v.paused && v.duration > 5; })()`, 5000, 'the audio file is paused at its start');
      const before = await page.evaluate(`${MEDIA}.currentTime`);
      await page.evaluate(`document.querySelector('[data-testid="media-mini"] button[aria-label="Forward 10 seconds"]').click()`);
      await until(page, `(() => { const v = ${MEDIA}; return !!v && v.currentTime > ${before} + 5; })()`, 10000, 'the forward seek');
      const after = await page.evaluate(`${MEDIA}.currentTime`);
      check(after > before + 5, `+10 moves the place forward (${before.toFixed(2)} s to ${after.toFixed(2)} s)`);
      await page.evaluate(`(async () => { const v = ${MEDIA}; v.currentTime = 1; await v.play(); return true; })()`);
      await until(page, `(() => { const v = ${MEDIA}; return !!v && !v.paused && v.currentTime > 1.2; })()`, 5000, 'the audio playing after the seek check');
    });

    await step('the desktop bar, content, sliders and drawer fit the viewport geometry', async () => {
      const errors = [];
      for (const viewport of [
        { width: 1440, height: 900, touch: false },
        { width: 1440, height: 1300, touch: false },
        { width: 1024, height: 768, touch: true },
      ]) {
        await page.send('Emulation.setDeviceMetricsOverride', { width: viewport.width, height: viewport.height, deviceScaleFactor: 1, mobile: false });
        await page.send('Emulation.setTouchEmulationEnabled', { enabled: viewport.touch, maxTouchPoints: 1 });
        await sleep(200);
        await page.evaluate(`document.querySelector('[data-testid="media-mini"] button[aria-haspopup="dialog"]').click()`);
        await until(page, `!!document.querySelector('.media-mini-drawer-root .ant-drawer-content-wrapper') && getComputedStyle(document.querySelector('.media-mini-drawer-root .ant-drawer-content-wrapper')).visibility !== 'hidden'`, 5000, 'the queue drawer');
        await sleep(350); // let the open transition settle before measuring and closing the drawer
        const g = await page.evaluate(`(() => {
          const rect = (el) => { const r = el.getBoundingClientRect(); return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height }; };
          const bar = document.querySelector('[data-testid="media-mini"]');
          const seekRail = bar.querySelector('.media-mini-seek .ant-slider-rail');
          const seekHandle = bar.querySelector('.media-mini-seek .ant-slider-handle');
          const volumeRail = bar.querySelector('.media-mini-volume .ant-slider-rail');
          const volumeHandle = bar.querySelector('.media-mini-volume .ant-slider-handle');
          const slider = (rail, handle) => {
            if (!rail || !handle) return null;
            const rr = rect(rail), hr = rect(handle);
            const ink = getComputedStyle(handle, '::after');
            const thumb = { left: hr.left + hr.width / 2 - parseFloat(ink.width) / 2, right: hr.left + hr.width / 2 + parseFloat(ink.width) / 2, top: hr.top + hr.height / 2 - parseFloat(ink.height) / 2, bottom: hr.top + hr.height / 2 + parseFloat(ink.height) / 2 };
            const min = Number(handle.getAttribute('aria-valuemin'));
            const max = Number(handle.getAttribute('aria-valuemax'));
            const value = Number(handle.getAttribute('aria-valuenow'));
            return { rail: rr, thumb, dx: Math.abs(hr.left + hr.width / 2 - (rr.left + rr.width * ((value - min) / (max - min || 1)))), dy: Math.abs(hr.top + hr.height / 2 - (rr.top + rr.height / 2)) };
          };
          const b = rect(bar), content = rect(document.querySelector('#main'));
          const left = rect(bar.querySelector('.media-mini-left'));
          const rightButtons = [...bar.querySelectorAll('.media-mini-right button')].filter((el) => el.getBoundingClientRect().height > 0).map(rect);
          const seek = slider(seekRail, seekHandle), volume = slider(volumeRail, volumeHandle);
          const barItems = [...bar.querySelectorAll('button, .ant-slider-rail, .tag-cover, .media-mini-name')]
            .filter((el) => { const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0; })
            .map(rect);
          for (const s of [seek, volume]) if (s) barItems.push(s.thumb);
          const drawer = document.querySelector('.media-mini-drawer-root .ant-drawer-content-wrapper');
          const header = rect(document.querySelector('.ant-layout-header'));
          return {
            bar: b, content, seek, volume,
            sideCentres: { left: Math.abs((left.top + left.bottom) / 2 - (b.top + b.bottom) / 2), right: Math.max(...rightButtons.map((r) => Math.abs((r.top + r.bottom) / 2 - (b.top + b.bottom) / 2))) },
            startGap: Math.min(...barItems.map((r) => r.left)),
            endGap: innerWidth - Math.max(...barItems.map((r) => r.right)),
            overflow: barItems.some((r) => r.left < b.left - 1 || r.right > b.right + 1 || r.top < b.top - 1 || r.bottom > b.bottom + 1),
            headerBottom: header.bottom,
            drawer: drawer ? rect(drawer) : null,
          };
        })()`);
        const minRail = viewport.width === 1440 && !viewport.touch ? 460 : 184;
        const label = `${viewport.width}x${viewport.height}${viewport.touch ? ' touch' : ''}`;
        if (g.bar.height > 96) errors.push(`${label} bar height ${g.bar.height.toFixed(1)}px > 96`);
        if (Math.abs(g.content.bottom - g.bar.top) > 1) errors.push(`${label} content bottom ${g.content.bottom.toFixed(1)}px differs from bar top ${g.bar.top.toFixed(1)}px`);
        if (g.seek.rail.width < minRail - 1 || g.seek.rail.width > 720) errors.push(`${label} seek rail ${g.seek.rail.width.toFixed(1)}px, required ${minRail.toFixed(1)}–720`);
        if (g.seek.dy > 2 || g.seek.dx > 2 || g.volume?.dy > 2 || g.volume?.dx > 2) errors.push(`${label} slider thumb offsets: seek ${g.seek.dx.toFixed(1)},${g.seek.dy.toFixed(1)}px; volume ${g.volume?.dx.toFixed(1)},${g.volume?.dy.toFixed(1)}px`);
        if (g.sideCentres.left > 2 || (!viewport.touch && g.sideCentres.right > 2)) errors.push(`${label} side group centre offsets: left ${g.sideCentres.left.toFixed(1)}px, buttons ${g.sideCentres.right.toFixed(1)}px`);
        if (g.startGap < 8 || g.endGap < 8 || g.overflow) errors.push(`${label} edge gaps ${g.startGap.toFixed(1)}/${g.endGap.toFixed(1)}px, overflow=${g.overflow}`);
        if (!g.drawer || Math.abs(g.drawer.top - g.headerBottom) > 1) errors.push(`${label} drawer top ${g.drawer?.top.toFixed(1)}px, header bottom ${g.headerBottom.toFixed(1)}px`);
        if (!g.drawer || g.drawer.bottom > g.bar.top + 1) errors.push(`${label} drawer bottom ${g.drawer?.bottom.toFixed(1)}px, bar top ${g.bar.top.toFixed(1)}px`);
        console.log(`GEOMETRY ${label}: bar=${g.bar.height.toFixed(1)}px rail=${g.seek.rail.width.toFixed(1)}px`);
        await page.evaluate(`document.querySelector('[data-testid="media-mini"] button[aria-haspopup="dialog"]').click()`);
        await until(page, `!document.querySelector('.media-mini-drawer-root')?.classList.contains('ant-drawer-open')`, 5000, 'the queue drawer to close');
      }
      check(errors.length === 0, errors.length ? errors.join(' | ') : 'bar, page content, seek and volume sliders, and drawer fit at all three desktop viewports');
      await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
      await setDesktopWidth(page, 1280);
    });

    // Slice bt1 (decision 273): a long title stays beside the controls, slides two passes and rests with the ellipsis; a hover
    // plays it again and reduced motion never moves it. Open the player sits between More and Close from OPEN_END_FROM px inside
    // the bar, for a mouse and a finger, left to right and right to left. Where the bar hides its volume slider, the More menu's
    // Volume sets the volume. The long file is a copy in a folder of its own, removed when the step ends, and the bar then plays
    // track-one.ogg again, as the next steps expect.
    await step('a long title stays beside the controls and slides, Open the player sits between More and Close, and More has Volume', async () => {
      await api(base, 'POST', `/api/v1/folders/${shared}/directories`, accountKey, { path: '/long', parents: false });
      await put('/long', LONG_NAME, tone, 'audio/ogg');
      const longID = (await api(base, 'GET', `/api/v1/folders/${shared}/children?path=%2F`, accountKey)).items.find((n) => n.name === 'long')?.id;
      const longURL = `${base}/files/${shared}/${longID}`;
      // The step changes the volume, which the player keeps for the next file; it puts back what it found when it ends.
      const keptVolume = await page.evaluate(KEPT_VOLUME);
      const titleBox = `document.querySelector('[data-testid="media-mini"] .media-mini-title')`;
      const titleText = `document.querySelector('[data-testid="media-mini"] .media-mini-title bdi')`;
      const atRest = `(${titleText}.getAnimations().length === 0 && getComputedStyle(${titleBox}).textOverflow === 'ellipsis' && !${titleBox}.classList.contains('sliding-text-run'))`;
      const moving = `${titleText}.getAnimations().some((a) => a.playState === 'running')`;
      try {
        for (const lang of ['en', 'he']) {
          await setDesktopWidth(page, 1280);
          // ?lang=he, because the owner's account locale outranks the saved choice.
          await openFolder(page, lang === 'he' ? `${longURL}?lang=he` : longURL, LONG_NAME);
          await dblClick(page, await rowPoint(page, LONG_NAME));
          await until(page, `${titleText}?.textContent === ${q(LONG_NAME)}`, 15000, 'the long title in the bar');
          // Paused, so the 8-second file cannot end and move the queue while the bar is measured; the slide does not need it to play.
          // The pause waits for the start: one sent before it is overtaken by the player's own start, and the file plays to its end.
          await until(page, `!!${MEDIA}`, 15000, 'the bar\'s audio element');
          await playing(page);
          await page.evaluate(`(() => { ${MEDIA}.pause(); return true; })()`);
          await until(page, `${MEDIA}.paused`, 5000, 'the bar\'s audio paused');
          await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 1, y: 1 });
          const timing = await page.evaluate(`(() => { const a = ${titleText}.getAnimations()[0]; return a ? a.effect.getComputedTiming() : null; })()`);
          check(timing?.iterations === 2, `${lang}: the long title slides two passes, then stops (${JSON.stringify(timing)})`);
          for (const width of [600, 800, 1024, 1280, 1440, 1920]) {
            await setDesktopWidth(page, width);
            const g = await page.evaluate(BT1_GEOMETRY);
            check(g.rtl === (lang === 'he'), `${width}px ${lang}: the bar runs ${lang === 'he' ? 'right to left' : 'left to right'}`);
            bt1Checks(check, g, `${width}px ${lang}, the long title`, lang);
            check(g.over && g.moving > 0, `${width}px ${lang}: the long title runs past its box and slides (${JSON.stringify(g)})`);
          }
          // The place Open the player moves: OPEN_END_FROM px inside the bar and 1 px less, a mouse and a finger. The window's width
          // for a given room inside is found for each pointer and page, since the shell's sidebar or a scrollbar may take part of
          // it (with a finger, the first runs measured 15 px less inside than with a mouse at the same window): the window is set,
          // the room read, and the window set again from the difference until the bar has exactly the room asked for.
          const roomInside = async (inner) => {
            let width = inner + 32;
            for (let i = 0; i < 3; i++) {
              await setDesktopWidth(page, width);
              const g = await page.evaluate(BT1_GEOMETRY);
              if (g.inner === inner) return { width, g };
              width += inner - g.inner;
            }
            await setDesktopWidth(page, width);
            return { width, g: await page.evaluate(BT1_GEOMETRY) };
          };
          for (const touch of [false, true]) {
            await page.send('Emulation.setTouchEmulationEnabled', { enabled: touch, maxTouchPoints: 1 });
            // Each edge of the volume bands too: the slider's width and the queue button's place, with the 12 px kept.
            const edges = touch ? [899, 900, 1279, 1280, 1459, 1460] : [583, 584, 650, 651, 899, 900, 1339, 1340];
            for (const inner of [OPEN_END_FROM - 1, OPEN_END_FROM, ...edges]) {
              const { width, g } = await roomInside(inner);
              const label = `${width}px${touch ? ' touch' : ''} ${lang}, the long title`;
              check(g.inner === inner, `${label}: the bar has ${inner} px inside (${g.inner})`);
              bt1Checks(check, g, label, lang);
              const want = bt1Band(touch, g.inner);
              if (!want) continue;
              const v = await page.evaluate(BT1_VOLUME);
              check(Math.abs(v.slider - want.slider) <= 1 && v.queue === want.queue, `${label}: ${g.inner} px inside, the volume slider is ${want.slider ? `${want.slider} px` : 'hidden'} and Now playing is ${want.queue ? 'in the bar' : 'in More'} (${JSON.stringify(v)}, end gap ${g.endGap.toFixed(1)} px)`);
            }
          }
          await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
          await setDesktopWidth(page, 1280);
          // Reduced motion: no motion, today's ellipsis.
          await page.send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-reduced-motion', value: 'reduce' }] });
          await until(page, atRest, 5000, 'a still title with its ellipsis under reduced motion');
          check(true, `${lang}: with reduced motion the long title stands still, cut with an ellipsis`);
          await page.send('Emulation.setEmulatedMedia', { features: [] });
          // The passes end (finished here rather than waited for): the title rests at its start, with the ellipsis.
          await until(page, moving, 5000, 'the slide once motion is allowed again');
          await page.evaluate(`${titleText}.getAnimations().forEach((a) => a.finish()), true`);
          await until(page, atRest, 5000, 'the title at rest after its passes');
          const rest = await page.evaluate(`(() => { const box = ${titleBox}.getBoundingClientRect(), t = ${titleText}.getBoundingClientRect(); return getComputedStyle(${titleBox}).direction === 'rtl' ? Math.abs(box.right - t.right) : Math.abs(t.left - box.left); })()`);
          check(rest <= 1, `${lang}: after its passes the title rests at its start, with the ellipsis (${rest.toFixed(1)} px from the start edge)`);
          // A hover over the title's group plays the passes again.
          const at = await page.evaluate(`(() => { const r = ${titleBox}.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
          await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: at.x, y: at.y });
          await until(page, moving, 5000, 'the slide again on a hover');
          check(true, `${lang}: a hover over the title's group plays the slide again`);
          await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 1, y: 1 });
          if (lang !== 'en') continue;
          // The narrowest desktop bar hides its volume slider; the More menu's Volume sets the volume there.
          await setDesktopWidth(page, 600);
          check(await page.evaluate(`getComputedStyle(document.querySelector('[data-testid="media-mini"] .media-mini-volume .ant-slider')).display === 'none'`), '600px: the bar hides its volume slider');
          await page.evaluate(`(() => { ${MEDIA}.volume = 0.5; return true; })()`);
          await page.evaluate(`document.querySelector('[data-testid="media-mini"] .media-mini-right button[aria-label="More options"]').click()`);
          const volumeItem = `[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].find((x) => x.textContent.trim() === 'Volume')`;
          await until(page, `!!${volumeItem}`, 5000, 'Volume in the More menu');
          await page.evaluate(`${volumeItem}.click()`);
          await until(page, `!!document.querySelector('.ant-modal .media-volume-panel .ant-slider-handle')`, 5000, 'the Volume panel');
          await page.evaluate(`document.querySelector('.ant-modal .media-volume-panel .ant-slider-handle').focus()`);
          await arrowKey(page, 'ArrowLeft');
          await until(page, `${MEDIA}.volume < 0.5`, 5000, 'the volume lowered from the panel');
          check(true, `600px: the More menu's Volume sets the volume where the bar hides its slider (${await page.evaluate(`${MEDIA}.volume`)})`);
          await page.evaluate(`document.querySelector('.ant-modal .media-volume-panel').closest('.ant-modal-content').querySelector('.ant-modal-footer .ant-btn-primary').click()`);
          // A phone keeps its own layout: the title stays inside its line.
          await setPhone(page, true);
          await until(page, `!!${titleBox}`, 5000, 'the phone bar');
          const phone = await page.evaluate(`(() => { const b = document.querySelector('[data-testid="media-mini"]').getBoundingClientRect(), n = document.querySelector('[data-testid="media-mini"] .media-mini-name').getBoundingClientRect(); return { inside: n.left >= b.left - 1 && n.right <= b.right + 1, n: n.left + '..' + n.right, b: b.left + '..' + b.right }; })()`);
          check(phone.inside, `phone: the long title stays inside its line (${JSON.stringify(phone)})`);
          await setPhone(page, false);
          if (shots) {
            // Slice bt1's pictures (SELFCLOUD_X2_SHOTS set): the bar with the long title at rest, at 1280 and 600, light and dark.
            for (const theme of ['Light', 'Dark']) {
              await setTheme(page, theme);
              for (const width of [1280, 600]) {
                await setDesktopWidth(page, width);
                await page.evaluate(`document.querySelectorAll('[data-testid="media-mini"] bdi').forEach((b) => b.getAnimations().forEach((a) => a.finish())), true`);
                await sleep(300);
                await shot(page, `bt1-bar-${width}-en-${theme.toLowerCase()}`);
              }
            }
            await setTheme(page, 'Light');
          }
        }
      } finally {
        try {
          await page.send('Emulation.setEmulatedMedia', { features: [] }).catch(() => undefined);
          await page.send('Emulation.setTouchEmulationEnabled', { enabled: false }).catch(() => undefined);
          await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 1, y: 1 }).catch(() => undefined);
          await setDesktopWidth(page, 1280);
          await openFolder(page, audioURL, 'track-one.ogg');
          await dblClick(page, await rowPoint(page, 'track-one.ogg'));
          await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 15000, 'the bar');
          await playing(page);
          await keepVolume(page, keptVolume);
        } finally {
          if (longID) await api(base, 'DELETE', `/api/v1/nodes/${longID}`, accountKey).catch(() => undefined);
        }
      }
    });

    // The volume slider by window width (decision 273), with the sidebar at its default 264 px and at the widest the edge allows
    // (End on the edge: half the window, at most 560 px). Each reading is logged as a table row; the end group keeps 12 px from
    // the centre at every one, and with the default sidebar every window from 1024 px shows the slider at 48 px or wider. Where
    // the bar hides its queue button, More's Now playing opens the drawer; at 1600 px the bar's own slider sets the volume.
    await step('the volume slider by window and sidebar width', async () => {
      const read = `(() => {
        const bar = document.querySelector('[data-testid="media-mini"]');
        const cs = getComputedStyle(bar);
        const s = bar.querySelector('.media-mini-volume .ant-slider');
        const queue = [...bar.querySelectorAll('.media-mini-right button[aria-haspopup="dialog"]')].some((b) => b.getBoundingClientRect().width > 0);
        return {
          side: Math.round(document.querySelector('.shell-sider')?.getBoundingClientRect().width ?? 0),
          inner: bar.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight),
          slider: getComputedStyle(s).display === 'none' ? 0 : Math.round(s.getBoundingClientRect().width),
          queue,
        };
      })()`;
      const clearKept = `(() => { for (const k of Object.keys(localStorage)) if (k.startsWith('selfcloud.side.v1.')) localStorage.removeItem(k); return true; })()`;
      const keptVolume = await page.evaluate(KEPT_VOLUME);
      try {
        for (const sidebar of ['default', 'widest']) {
          if (sidebar === 'widest') {
            await setDesktopWidth(page, 1920);
            await page.evaluate(`document.querySelector('.side-resize').focus(), true`);
            await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'End', code: 'End', windowsVirtualKeyCode: 35, nativeVirtualKeyCode: 35 });
            await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'End', code: 'End', windowsVirtualKeyCode: 35, nativeVirtualKeyCode: 35 });
            await sleep(300);
          }
          for (const width of [1024, 1152, 1280, 1366, 1440, 1536, 1920]) {
            await setDesktopWidth(page, width);
            await sleep(150);
            const v = await page.evaluate(read);
            console.log(`BT1 TABLE window ${width} sidebar ${sidebar} (${v.side} px): ${v.inner} px inside, volume slider ${v.slider ? `${v.slider} px` : 'hidden'}, Now playing ${v.queue ? 'in the bar' : 'in More'}`);
            bt1Checks(check, await page.evaluate(BT1_GEOMETRY), `${width}px, sidebar ${sidebar}`);
            if (sidebar === 'default') check(v.slider >= 48, `${width}px, default sidebar: the bar shows its volume slider at 48 px or wider (${v.slider} px)`);
            if (sidebar === 'default' && width === 1024) {
              // The queue button gives way first: More offers Now playing, which opens the same drawer and gives the focus back.
              check(!v.queue, '1024px, default sidebar: the bar hides its queue button');
              const more = `document.querySelector('[data-testid="media-mini"] .media-mini-right button[aria-label="More options"]')`;
              await page.evaluate(`${more}.click()`);
              const queueItem = `[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].find((x) => x.textContent.trim() === ${q(BT1_WORDS.en.queue)})`;
              await until(page, `!!${queueItem}`, 5000, 'Now playing in the More menu');
              await page.evaluate(`${queueItem}.click()`);
              await until(page, `document.querySelector('[data-testid="media-mini"] .media-mini-queue-btn')?.getAttribute('aria-expanded') === 'true' && !!document.querySelector('.media-mini-drawer [data-testid="media-queue"]')`, 10000, 'the queue drawer from More');
              check(true, "1024px: More's Now playing opens the queue drawer");
              await page.evaluate(`document.querySelector('.media-mini-drawer .ant-drawer-close').click()`);
              await until(page, `document.activeElement === ${more}`, 5000, 'the focus back on More');
              check(true, '1024px: closing the drawer gives the focus back to More');
            }
          }
          if (sidebar === 'default') {
            // The bar's own slider sets the volume where it shows: a wide window, the default sidebar.
            await setDesktopWidth(page, 1600);
            await sleep(150);
            const handle = `document.querySelector('[data-testid="media-mini"] .media-mini-volume .ant-slider-handle')`;
            check(await page.evaluate(`${handle}.getBoundingClientRect().width > 0`), '1600px: the bar shows its volume slider');
            await page.evaluate(`(() => { const v = ${MEDIA}; v.muted = false; v.volume = 0.5; return true; })()`);
            await page.evaluate(`${handle}.focus()`);
            await arrowKey(page, 'ArrowLeft');
            await until(page, `${MEDIA}.volume < 0.5`, 5000, 'the volume lowered from the bar');
            check(true, `1600px: the bar's volume slider sets the volume (${await page.evaluate(`${MEDIA}.volume`)})`);
          }
        }
      } finally {
        try {
          await keepVolume(page, keptVolume);
        } finally {
          await page.evaluate(clearKept);
          await page.evaluate(`document.querySelector('.side-resize')?.focus(), true`);
          await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Home', code: 'Home', windowsVirtualKeyCode: 36, nativeVirtualKeyCode: 36 });
          await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Home', code: 'Home', windowsVirtualKeyCode: 36, nativeVirtualKeyCode: 36 });
          await page.evaluate(clearKept);
          await page.evaluate(`document.activeElement instanceof HTMLElement && document.activeElement.blur()`);
          await setDesktopWidth(page, 1280);
          // The table outlasts the short tracks on a busy host: track-one.ogg plays again from its start, as the step found it.
          await openFolder(page, audioURL, 'track-one.ogg');
          await dblClick(page, await rowPoint(page, 'track-one.ogg'));
          await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 15000, 'the bar');
          await playing(page);
        }
      }
    });

    await step('the mini player keeps the same element playing across a route change', async () => {
      // The step's own start: the bar's audio plays, with time left before its end, whatever the steps before it took.
      await page.evaluate(`(() => { const v = ${MEDIA}; if (v.ended || v.duration - v.currentTime < 3) v.currentTime = 0; if (v.paused) v.play().catch(() => undefined); return true; })()`);
      await playing(page);
      await page.evaluate(`window.__el = document.querySelector('body > div[style*="display: none"] audio'); true`);
      const t1 = await page.evaluate(`window.__el.currentTime`);
      await page.evaluate(`(() => { history.pushState({}, '', '/recent'); dispatchEvent(new PopStateEvent('popstate', { state: {} })); return true; })()`);
      await until(page, `location.pathname === '/recent'`, 10000, 'the recent page');
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 10000, 'the mini player after the change');
      check(await page.evaluate(`document.querySelector('body > div[style*="display: none"] audio') === window.__el`), 'the same audio element is still on the page after the route change');
      await until(page, `!window.__el.paused && window.__el.currentTime > ${t1} + 0.5`, 10000, 'the same audio keeps playing after the route change');
      const t2 = await page.evaluate(`window.__el.currentTime`);
      check(await page.evaluate(`!window.__el.paused`) && t2 > t1 + 0.5, `the audio goes on (${t1.toFixed(2)} s, then ${t2.toFixed(2)} s), not restarted`);
      await shot(page, 'mini-desktop-en-light');
    });

    await step('a sign-out stops the audio and drops the mini player', async () => {
      await signOutHere(page);
      check(await page.evaluate(`!!window.__el && window.__el.paused === true && !document.querySelector('[data-testid="media-mini"]')`), 'after the sign-out the audio is paused and the mini player is gone');
    });

    // The mini bar sits on the sidebar blue in both themes, so its position slider must read against it: the rail and the played part at 3 to 1 or more.
    await step("the mini bar's position slider is 3 to 1 against its bar, in light and dark", async () => {
      await signIn(OWNER);
      for (const theme of ['light', 'dark']) {
        await setPrefs(page, audioURL, 'en', theme);
        await openFolder(page, audioURL, 'track-one.ogg');
        await dblClick(page, await rowPoint(page, 'track-one.ogg'));
        await playing(page);
        await until(page, `!!document.querySelector('.media-mini .ant-slider-track')`, 10000, 'the mini bar slider');
        const c = await page.evaluate(`(() => ({
          bar: getComputedStyle(document.querySelector('[data-testid="media-mini"]')).backgroundColor,
          rail: getComputedStyle(document.querySelector('.media-mini .ant-slider-rail')).backgroundColor,
          fill: getComputedStyle(document.querySelector('.media-mini .ant-slider-track')).backgroundColor,
        }))()`);
        const bar = blendOver(c.bar, [0, 0, 0]);
        const rail = contrast(blendOver(c.rail, bar), bar);
        const fill = contrast(blendOver(c.fill, bar), bar);
        if (rail < 3) {
          await page.send('DOM.enable');
          await page.send('CSS.enable');
          const doc = await page.send('DOM.getDocument', { depth: -1 });
          const { nodeId } = await page.send('DOM.querySelector', { nodeId: doc.root.nodeId, selector: '.media-mini .ant-slider-rail' });
          const m = await page.send('CSS.getMatchedStylesForNode', { nodeId });
          const rules = (m.matchedCSSRules ?? []).map((x) => ({ sel: x.rule.selectorList.text.slice(0, 120), origin: x.rule.origin, bg: (x.rule.style.cssProperties ?? []).filter((p) => /background/.test(p.name)).map((p) => `${p.name}:${p.value}${p.important ? '!important' : ''}`) }));
          const inl = await page.evaluate(`(() => { const r = document.querySelector('.media-mini .ant-slider-rail'); return { style: r.getAttribute('style'), cls: r.className, computed: getComputedStyle(r).backgroundColor, parent: r.parentElement.className }; })()`);
          console.log('DIAG inline ' + JSON.stringify(inl));
          console.log('DIAG matched ' + JSON.stringify(rules.filter((r) => r.bg.length > 0)).slice(0, 1500));
        }
        check(rail >= 3, `${theme}: the slider rail (${c.rail}) is ${rail.toFixed(2)} to 1 against the bar (${c.bar})`);
        check(fill >= 3, `${theme}: the played part (${c.fill}) is ${fill.toFixed(2)} to 1 against the bar`);
        await page.evaluate(`[...document.querySelectorAll('.media-mini .media-mini-btn')].pop().click()`);
        await until(page, `!document.querySelector('[data-testid="media-mini"]')`, 10000, 'the mini bar closes');
      }
      // Signed out again, so the next step signs in as the owner from the sign-in page.
      await signOutHere(page);
    });

    await step('in Hebrew the bar runs left to right: the handle, the played part, a drag, the arrow keys and the volume', async () => {
      await signIn(OWNER);
      // ?lang=he, because the owner's account locale outranks the saved choice.
      const heAudio = audioURL + (audioURL.includes('?') ? '&' : '?') + 'lang=he';
      await openFolder(page, heAudio, 'track-one.ogg');
      await dblClick(page, await rowPoint(page, 'track-one.ogg'));
      await playing(page);
      await until(page, `!!document.querySelector('.media-mini .ant-slider-handle')`, 10000, 'the mini bar slider');
      await page.evaluate(`(() => { const v = ${MEDIA}; v.currentTime = v.duration * 0.25; return true; })()`);
      await until(page, `(() => { const v = ${MEDIA}; return v.currentTime > v.duration * 0.2 && v.currentTime < v.duration * 0.3; })()`, 10000, 'the place at 25 %');
      // The handle and the played part move on a transition: the geometry is read once the played part is where 25 % puts it (fu3b,
      // a fixed 600 ms wait read it mid-transition under load).
      await until(
        page,
        `(() => { const r = document.querySelector('.media-mini .ant-slider-rail')?.getBoundingClientRect(); const t = document.querySelector('.media-mini .ant-slider-track')?.getBoundingClientRect(); return !!r && r.width > 0 && !!t && Math.abs(t.left - r.left) <= 1 && Math.abs(t.width - r.width * 0.25) <= 2; })()`,
        10000,
        'the played part at a quarter of the rail',
      );
      const geo = () => page.evaluate(`(() => {
        const b = (sel) => { const r = document.querySelector(sel).getBoundingClientRect(); return { left: r.left, width: r.width, centre: r.left + r.width / 2, mid: r.top + r.height / 2 }; };
        return { rail: b('.media-mini .ant-slider-rail'), track: b('.media-mini .ant-slider-track'), handle: b('.media-mini .ant-slider-handle') };
      })()`);
      const g = await geo();
      const middle = g.rail.left + g.rail.width / 2;
      check(g.handle.centre < middle, `Hebrew: at 25 % the handle is left of the rail's middle (centre ${g.handle.centre.toFixed(0)}, middle ${middle.toFixed(0)})`);
      check(Math.abs(g.track.left - g.rail.left) <= 1 && Math.abs(g.track.width - g.rail.width * 0.25) <= 2, `Hebrew: the played part starts at the rail's left edge (${g.track.left.toFixed(0)} against ${g.rail.left.toFixed(0)}) and is a quarter wide`);
      // A drag to the right, by a fifth of the rail, moves the place forward.
      const before = await page.evaluate(`${MEDIA}.currentTime`);
      const hx = g.handle.centre, hy = g.handle.mid, dx = g.rail.width * 0.2;
      await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: hx, y: hy });
      await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: hx, y: hy, button: 'left', buttons: 1, clickCount: 1 });
      for (let i = 1; i <= 5; i++) await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: hx + (dx * i) / 5, y: hy, button: 'left', buttons: 1 });
      await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: hx + dx, y: hy, button: 'left', buttons: 0, clickCount: 1 });
      await until(page, `(() => { const v = ${MEDIA}; return !!v && v.currentTime > ${before} + 0.5; })()`, 10000, 'the seek bar drag');
      const dragged = await page.evaluate(`${MEDIA}.currentTime`);
      check(dragged > before + 0.5, `Hebrew: a drag to the right moves the place forward (${before.toFixed(2)} s to ${dragged.toFixed(2)} s)`);
      // The arrow keys on the focused handle: ArrowRight raises the value, ArrowLeft lowers it.
      const valueOf = (sel) => `Number(document.querySelector(${q(sel)}).getAttribute('aria-valuenow'))`;
      const mini = '.media-mini .ant-slider-handle';
      await page.evaluate(`document.querySelector(${q(mini)}).focus()`);
      const v0 = await page.evaluate(valueOf(mini));
      await arrowKey(page, 'ArrowRight');
      await until(page, `${valueOf(mini)} > ${v0}`, 5000, 'ArrowRight to raise the bar position');
      const v1 = await page.evaluate(valueOf(mini));
      check(v1 > v0, `Hebrew: ArrowRight raises the bar (${v0} to ${v1})`);
      await arrowKey(page, 'ArrowLeft');
      await until(page, `${valueOf(mini)} < ${v1}`, 5000, 'ArrowLeft to lower the bar position');
      const v2 = await page.evaluate(valueOf(mini));
      check(v2 < v1, `Hebrew: ArrowLeft lowers the bar (${v1} to ${v2})`);
      // The bar's volume slider takes the same keys.
      for (const [name, sel] of [['the volume', '.media-mini-volume .ant-slider-handle']]) {
        await page.evaluate(`document.querySelector(${q(sel)}).focus()`);
        const a = await page.evaluate(valueOf(sel));
        await arrowKey(page, 'ArrowLeft');
        await until(page, `${valueOf(sel)} < ${a}`, 5000, 'ArrowLeft to lower the volume');
        const b = await page.evaluate(valueOf(sel));
        await arrowKey(page, 'ArrowRight');
        await until(page, `${valueOf(sel)} > ${b}`, 5000, 'ArrowRight to raise the volume');
        const c = await page.evaluate(valueOf(sel));
        check(b < a && c > b, `Hebrew: in ${name} ArrowLeft lowers and ArrowRight raises the value (${a}, ${b}, ${c})`);
      }
      await page.evaluate(`[...document.querySelectorAll('.media-mini .media-mini-btn')].pop().click()`);
      await until(page, `!document.querySelector('[data-testid="media-mini"]')`, 10000, 'the mini bar closes');
      const heVideo = mediaURL + (mediaURL.includes('?') ? '&' : '?') + 'lang=he';
      await openFolder(page, heVideo, 'clip.webm');
      await dblClick(page, await rowPoint(page, 'clip.webm'));
      await until(page, `!!document.querySelector('[data-testid="media-screen"] video')`, 15000, 'the Hebrew video viewer');
      await playing(page);
      const videoHandle = '[data-testid="media-screen"] .media-seek .ant-slider-handle';
      // Paused on a whole second, so each key moves the place by exactly the slider's 1 s step: while playing, the
      // playback itself can undo a 1 s step back before the check reads it.
      const videoEl = `document.querySelector('[data-testid="media-screen"] video')`;
      const videoNow = `Number(document.querySelector(${q(videoHandle)}).getAttribute('aria-valuenow'))`;
      await page.evaluate(`${videoEl}.pause()`);
      await until(page, `(() => { const v = ${videoEl}; return v.paused && v.readyState >= 1 && Number.isFinite(v.duration) && v.duration >= 4; })()`, 10000, 'the paused Hebrew video with its length known');
      const videoBefore = await page.evaluate(`(() => { const v = ${videoEl}; const at = Math.max(1, Math.floor(v.duration * 0.25)); v.currentTime = at; return at; })()`);
      await until(page, `${videoNow} === ${videoBefore}`, 5000, 'the video handle at the paused place');
      await page.evaluate(`document.querySelector(${q(videoHandle)}).focus()`);
      await arrowKey(page, 'ArrowRight');
      await until(page, `${videoNow} === ${videoBefore + 1}`, 5000, 'video ArrowRight to raise the place by one step');
      const videoAfter = await page.evaluate(videoNow);
      check(videoAfter === videoBefore + 1, `Hebrew video viewer: ArrowRight raises the place (${videoBefore} to ${videoAfter})`);
      await arrowKey(page, 'ArrowLeft');
      await until(page, `${videoNow} === ${videoBefore}`, 5000, 'video ArrowLeft to lower the place by one step');
      const videoLower = await page.evaluate(videoNow);
      check(videoLower === videoBefore, `Hebrew video viewer: ArrowLeft lowers the place (${videoAfter} to ${videoLower})`);
      await closeViewer(page);
      // Back to the account's own (English) locale, so the sign-out menu item has the text signOutHere looks for.
      await page.goto(audioURL);
      await signOutHere(page);
    });

    await step('a saved place is kept across a reload, and a second person does not see it', async () => {
      await signIn(OWNER);
      await openFolder(page, mediaURL, 'clip.webm');
      await dblClick(page, await rowPoint(page, 'clip.webm'));
      await playing(page);
      await page.evaluate(`(() => { const v = ${MEDIA}; v.currentTime = 6; return true; })()`);
      await until(page, `(() => { const v = ${MEDIA}; return v.currentTime >= 6 && v.currentTime < 7.5; })()`, 10000, 'the seek to 6 s');
      await page.evaluate(`${MEDIA}.pause()`);
      await until(page, `${MEDIA}.paused`, 5000, 'the pause');
      const putSeen = () => page.sent.some((r) => r.method === 'PUT' && r.url.includes('/resume'));
      const deadline = Date.now() + 10000;
      while (!putSeen() && Date.now() < deadline) await sleep(100);
      check(putSeen(), 'the pause writes the place (a PUT to the resume route)');
      await closeViewer(page);
      await openFolder(page, mediaURL, 'clip.webm');
      await dblClick(page, await rowPoint(page, 'clip.webm'));
      await playing(page);
      const again = await page.evaluate(`${MEDIA}.currentTime`);
      check(again >= 5.5 && again < 7.5, `the reloaded file starts at the saved place (${again.toFixed(2)} s, saved 6 s)`);
      await closeViewer(page);
      await signOut();
      await signIn(MEMBER);
      await openFolder(page, mediaURL, 'clip.webm');
      await dblClick(page, await rowPoint(page, 'clip.webm'));
      await until(page, `(() => { const v = ${MEDIA}; return !!v && v.readyState >= 2; })()`, 20000, 'the member file has data');
      await until(page, `(() => { const v = ${MEDIA}; return !!v && v.currentTime > 0; })()`, 10000, 'the member file starts at the beginning');
      const mine = await page.evaluate(`${MEDIA}.currentTime`);
      check(mine < 1, `the second person starts the same file at the beginning (${mine.toFixed(2)} s), not at the first person's place`);
      await closeViewer(page);
    });

    await step('no PUT leaves for the other person after a change of person', async () => {
      await signOut();
      await signIn(OWNER);
      await openFolder(page, mediaURL, 'clip.webm');
      await dblClick(page, await rowPoint(page, 'clip.webm'));
      await playing(page);
      await sleep(1200);
      await signOut();
      await signIn(MEMBER);
      const mark = page.sent.length;
      await sleep(2000);
      const late = page.sent.slice(mark).filter((r) => r.method === 'PUT' && r.url.includes('/resume'));
      check(late.length === 0, `no place is written after the member signs in (${late.length} writes)`);
      await signOut();
    });

    await step('a subtitle file beside a video shows its cues: WebVTT, and Windows-1255 SRT in a Hebrew interface', async () => {
      await setPrefs(page, base + '/', 'he', 'light');
      await signIn(OWNER);
      // The signed-in person's locale outranks the saved choice, so the Hebrew interface is asked for with ?lang=he.
      const heURL = mediaURL + (mediaURL.includes('?') ? '&' : '?') + 'lang=he';
      await openFolder(page, heURL, 'clip.webm');
      await dblClick(page, await rowPoint(page, 'clip.webm'));
      await playing(page);
      // The Subtitles button is drawn once the file's subtitles are read, which is asynchronous (subtitlesOf): it is waited for.
      await page.waitFor(`!!document.querySelector('[data-testid="media-subs"]')`, 15000);
      await page.evaluate(openSubs);
      await until(page, `!!${pickOption('clip.srt')}`, 5000, 'the SRT in the menu');
      await page.evaluate(`${pickOption('clip.srt')}.click()`);
      await page.evaluate(`(() => { const v = ${MEDIA}; v.pause(); v.currentTime = 2; return true; })()`);
      const hebrewCue = `(() => { const t = [...${MEDIA}.textTracks].find((x) => x.mode === 'showing'); return !!t && [...t.activeCues].some((c) => c.text.includes('שלום')); })()`;
      try {
        await until(page, hebrewCue, 10000, 'the Hebrew cue');
      } catch (err) {
        const info = await page.evaluate(`(() => { const v = ${MEDIA}; const tt = v ? [...v.textTracks].map((t) => ({ kind: t.kind, label: t.label, lang: t.language, mode: t.mode, cues: t.cues?.length ?? -1, active: t.activeCues?.length ?? -1, first: t.cues?.[0] ? String(t.cues[0].text).slice(0, 40) : null })) : null; return { tracks: tt, time: v?.currentTime, showing: tt?.find((x) => x.mode === 'showing')?.label ?? null, lang: localStorage.getItem('selfcloud.lang'), url: location.pathname }; })()`);
        throw new Error(`${err.message}; ${JSON.stringify(info)}`);
      }
      check(await page.evaluate(hebrewCue), 'the Windows-1255 SRT shows its Hebrew cue');
      // The cue sits above the bar: its bottom at 80 % of the picture, and the bar's top below that line.
      const cue = await page.evaluate(`(() => { const t = [...${MEDIA}.textTracks].find((x) => x.mode === 'showing'); const c = t?.cues?.[0]; return c ? { line: c.line, snap: c.snapToLines, align: c.lineAlign } : null; })()`);
      check(cue !== null && cue.line === 80 && cue.snap === false && cue.align === 'end', `the cue sits above the bar (line ${cue?.line}, ${cue?.align})`);
      const geo = await page.evaluate(`(() => { const v = ${MEDIA}.getBoundingClientRect(); const c = document.querySelector('[data-testid="media-controls"]').getBoundingClientRect(); return { top: v.top, height: v.height, bar: c.top }; })()`);
      check(geo.bar >= geo.top + 0.8 * geo.height, `the bar's top (${(((geo.bar - geo.top) / geo.height) * 100).toFixed(0)} % down the picture) is below the cue line (80 %)`);
      await shot(page, 'subtitles-desktop-he-light');
      await page.evaluate(openSubs);
      await until(page, `!!${pickOption('clip.vtt')}`, 5000, 'the WebVTT in the menu');
      await page.evaluate(`${pickOption('clip.vtt')}.click()`);
      const vttCue = `(() => { const t = [...${MEDIA}.textTracks].find((x) => x.mode === 'showing'); return !!t && [...t.activeCues].some((c) => c.text.includes('Hello from the WebVTT file')); })()`;
      await until(page, vttCue, 10000, 'the WebVTT cue');
      check(await page.evaluate(vttCue), 'the WebVTT file shows its cue');
      await closeViewer(page);
    });

    await step('a subtitle file from this device shows its cues and sends nothing; the timing and the size move the cues', async () => {
      // The beside-file step left the owner signed in at the folder in Hebrew: back to English there (so sign-out reads
      // "Sign out"), wait for the account menu, sign out and sign back in, so no stale media request races the sign-out.
      await setPrefs(page, mediaURL, 'en', 'light');
      await page.waitFor(`!!document.querySelector('[data-testid="account-menu"]')`, 15000);
      await signOut();
      await signIn(OWNER);
      await openFolder(page, mediaURL, 'clip.webm');
      await dblClick(page, await rowPoint(page, 'clip.webm'));
      await playing(page);
      await page.waitFor(`!!document.querySelector('[data-testid="media-subs"]')`, 15000);
      // A file with no cues shows the note, and the note sits above the bar (the bar overlays the picture's foot, so the
      // note must not be covered by it). The file goes straight into the input; no request carries it.
      const emptyFile = join(dir, 'empty.srt');
      await writeFile(emptyFile, 'not a subtitle file');
      await page.setFiles(`[data-testid="media-subs-file"]`, [emptyFile]);
      await page.waitFor(`!!document.querySelector('[data-testid="media-subs-none"]')`, 10000);
      const noteGeo = await page.evaluate(`(() => { const n = document.querySelector('[data-testid="media-subs-none"]').getBoundingClientRect(); const c = document.querySelector('[data-testid="media-controls"]').getBoundingClientRect(); return { noteBottom: n.bottom, barTop: c.top, text: document.querySelector('[data-testid="media-subs-none"]').textContent }; })()`);
      check(noteGeo.text === 'No subtitles were found in that file', 'a file with no cues shows the note');
      check(noteGeo.noteBottom <= noteGeo.barTop + 1, `the note sits above the bar, not covered by it (note bottom ${noteGeo.noteBottom.toFixed(0)}, bar top ${noteGeo.barTop.toFixed(0)})`);
      // A WebVTT file on this device, read in the browser only: its text is never sent to the server.
      const localName = 'device.vtt';
      const localFile = join(dir, localName);
      await writeFile(localFile, 'WEBVTT\n\n00:00:01.000 --> 00:00:25.000\nFrom this device\n');
      // The Load item opens the page's picker once; a headless browser cannot show it, so the click is counted and the file
      // goes in through DOM.setFileInputFiles afterwards, which fires the real change event (as fu3b does).
      await page.evaluate(`(() => { window.__subsPicks = 0; const o = HTMLInputElement.prototype.click; HTMLInputElement.prototype.click = function () { if (this.type === 'file') { window.__subsPicks++; return; } return o.call(this); }; return true; })()`);
      const mark = page.sent.length;
      await page.evaluate(openSubs);
      await until(page, `!!${pickOption('Load from this device…')}`, 5000, 'the Load item in the menu');
      await page.evaluate(`${pickOption('Load from this device…')}.click()`);
      check(await page.evaluate(`window.__subsPicks`) === 1, 'the Load item opens the picker once');
      await page.setFiles(`[data-testid="media-subs-file"]`, [localFile]);
      await page.evaluate(`(() => { const v = ${MEDIA}; v.pause(); v.currentTime = 2; return true; })()`);
      const deviceCue = `(() => { const t = [...${MEDIA}.textTracks].find((x) => x.mode === 'showing'); return !!t && [...t.activeCues].some((c) => c.text.includes('From this device')); })()`;
      await until(page, deviceCue, 10000, 'the device cue');
      check(await page.evaluate(deviceCue), 'the file from this device shows its cue');
      check(await page.evaluate(`!document.querySelector('[data-testid="media-subs-none"]')`), 'a file with cues clears the note');
      check(page.sent.slice(mark).every((r) => !r.url.includes(localName)), 'the device file is never sent: no request names it');
      // Later 0.1 s moves the showing track's first cue by 0.1 s.
      const firstStart = `(() => { const t = [...${MEDIA}.textTracks].find((x) => x.mode === 'showing'); return t?.cues?.[0]?.startTime ?? null; })()`;
      const before = await page.evaluate(firstStart);
      await subPick(page, 'Timing', 'Later 0.1 s');
      await until(page, `(() => { const t = [...${MEDIA}.textTracks].find((x) => x.mode === 'showing'); return (t?.cues?.[0]?.startTime ?? 0) >= ${before} + 0.099; })()`, 5000, 'the cue moved later');
      const after = await page.evaluate(firstStart);
      check(Math.abs(after - before - 0.1) < 0.001, `Later 0.1 s moves the cue by 0.1 s (${before} -> ${after})`);
      // The cue size: Small, Medium and Large each set the video's class and scale the browser's cue text. The rendered
      // height is measured from the pixels (getComputedStyle does not report the ::cue percentage): the video is paused on
      // one frame, a capture with the cue hidden is the baseline, and each size's capture is diffed against it — the rows
      // that differ are the cue text. The captures stay in memory for the measurement and are written only when
      // SELFCLOUD_X2_SHOTS asks for them, into the folder it names.
      await page.evaluate(`(() => { const v = ${MEDIA}; v.pause(); v.currentTime = 2; return true; })()`);
      await sleep(300);
      await page.evaluate(`(() => { const t = [...${MEDIA}.textTracks].find((x) => x.mode === 'showing'); window.__cueTrack = t; if (t) t.mode = 'hidden'; return true; })()`);
      await sleep(150);
      const hiddenShot = await videoShot(page);
      await page.evaluate(`(() => { if (window.__cueTrack) window.__cueTrack.mode = 'showing'; return true; })()`);
      const measured = {};
      for (const [label, key] of [['Small', 's'], ['Medium', 'm'], ['Large', 'l']]) {
        await subPick(page, 'Size', label);
        await until(page, `${MEDIA}.className.includes('media-cue-${key}')`, 5000, `the media-cue-${key} class`);
        check(await page.evaluate(`${MEDIA}.className.includes('media-cue-${key}')`), `${label} sets the media-cue-${key} class on the video`);
        await sleep(250);
        const sizeShot = await videoShot(page);
        measured[key] = await cueTextHeight(page, `data:image/png;base64,${hiddenShot}`, `data:image/png;base64,${sizeShot}`);
        if (shots) {
          await writeFile(join(shots, `cue-size-${key}.png`), Buffer.from(sizeShot, 'base64'));
          console.log(`shot ${join(shots, `cue-size-${key}.png`)} (rendered cue text ${measured[key]} px tall)`);
        }
      }
      check(measured.l > measured.m && measured.m > measured.s, `the cue text grows with the size (s ${measured.s}, m ${measured.m}, l ${measured.l} px tall)`);
      // Put the timing and the size back, so the shots that follow read the defaults.
      await subPick(page, 'Timing', 'Reset');
      await subPick(page, 'Size', 'Medium');
      await closeViewer(page);
    });

    await step('on a phone the bar hides while the video plays, and a tap shows it', async () => {
      await setPhone(page, true);
      await openFolder(page, mediaURL, 'clip.webm');
      check(await page.evaluate(`matchMedia('(pointer: coarse)').matches`), 'the emulated phone has a coarse pointer');
      await tap(page, await rowPoint(page, 'clip.webm'));
      await until(page, viewerShown, 15000, 'the phone viewer');
      await playing(page);
      await until(page, `!!document.querySelector('[data-testid="media-controls"].media-controls--hidden')`, 8000, 'the bar hides');
      check(await page.evaluate(`!!document.querySelector('[data-testid="media-controls"].media-controls--hidden')`), 'the bar hides on a phone while the video plays');
      check(await page.evaluate(`(document.querySelector('[data-testid="media-queue"] [aria-current="true"] .media-state')?.textContent ?? '').includes('Playing')`), 'the current row says Playing while the video plays');
      // Subtitles are off until the person picks one, so the phone's step picks the WebVTT file from the bar's menu first.
      await page.evaluate(openSubs);
      await until(page, `!!${pickOption('clip.vtt')}`, 5000, 'the WebVTT in the phone menu');
      await page.evaluate(`${pickOption('clip.vtt')}.click()`);
      await sleep(700); // the bar fades over a short transition; the shot waits for it to finish
      await until(page, `!!([...${MEDIA}.textTracks].find((x) => x.mode === 'showing')?.cues?.[0])`, 10000, 'the cues of the first track');
      const coarse = await page.evaluate(`(() => { const t = [...${MEDIA}.textTracks].find((x) => x.mode === 'showing'); return t?.cues?.[0]?.line ?? null; })()`);
      check(coarse === 66, `on a phone the cue sits higher, above the taller bar (line ${coarse})`);
      await shot(page, 'phone-playing-en-light');
      const box = await page.evaluate(`(() => { const r = ${MEDIA}.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
      await tap(page, box);
      await until(page, `!document.querySelector('[data-testid="media-controls"].media-controls--hidden')`, 5000, 'the bar shows after a tap');
      check(await page.evaluate(`!document.querySelector('[data-testid="media-controls"].media-controls--hidden')`), 'a tap shows the bar again');
      await page.evaluate(`${MEDIA}.pause()`);
      await sleep(600); // the handle moves on a transition
      const seekDot = await page.evaluate(dotOnRail('.media-seek'));
      check(Math.abs(seekDot.dx) <= 1 && Math.abs(seekDot.dy) <= 1, `on a phone the viewer's dot sits on the bar at its position (off by ${seekDot.dx}, ${seekDot.dy} px)`);
      // antd moves the dot in its own rule while the handle has the focus, the hover or a finger on it: the dot must not jump.
      await page.evaluate(`document.querySelector('.media-seek .ant-slider-handle').focus()`);
      await sleep(400);
      const seekHeld = await page.evaluate(dotOnRail('.media-seek'));
      check(Math.abs(seekHeld.dx) <= 1 && Math.abs(seekHeld.dy) <= 1, `on a phone the viewer's dot stays on the bar while the handle is held (off by ${seekHeld.dx}, ${seekHeld.dy} px)`);
      await closeViewer(page);
      await setPhone(page, false);
    });

    await step('on a phone the mini player seek handle is a 44 px touch target', async () => {
      await setPhone(page, true);
      await openFolder(page, audioURL, 'track-one.ogg');
      await sleep(250);
      await tap(page, await rowPoint(page, 'track-one.ogg'));
      await until(page, viewerShown, 15000, 'the phone viewer for audio');
      await playing(page);
      await closeViewer(page);
      await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 10000, 'the mini player on a phone');
      const w = await page.evaluate(`document.querySelector('.media-mini .ant-slider-handle').getBoundingClientRect().width`);
      check(w >= 44, `the mini player handle is ${w.toFixed(1)} px wide on a phone (44 needed)`);
      // The touch target is invisible: the dot drawn on it is at most 20 px, and the 44 px box has no fill.
      const touch = await page.evaluate(`(() => { const h = document.querySelector('.media-mini .ant-slider-handle'); return { hit: h.getBoundingClientRect().width, dot: parseFloat(getComputedStyle(h, '::after').width), bg: getComputedStyle(h).backgroundColor }; })()`);
      check(touch.dot > 0 && touch.dot <= 20 && touch.hit >= 44 && alphaOf(touch.bg) === 0, `on a phone the mini handle's dot is ${touch.dot} px, its hit area ${touch.hit.toFixed(1)} px, and the box has no fill (${touch.bg})`);
      await page.evaluate(`${MEDIA}.pause()`);
      await sleep(600); // the handle moves on a transition
      const miniDot = await page.evaluate(dotOnRail('.media-mini-seek'));
      check(Math.abs(miniDot.dx) <= 1 && Math.abs(miniDot.dy) <= 1, `on a phone the mini bar's dot sits on the bar at its position (off by ${miniDot.dx}, ${miniDot.dy} px)`);
      await page.evaluate(`document.querySelector('.media-mini-seek .ant-slider-handle').focus()`);
      await sleep(400);
      const miniHeld = await page.evaluate(dotOnRail('.media-mini-seek'));
      check(Math.abs(miniHeld.dx) <= 1 && Math.abs(miniHeld.dy) <= 1, `on a phone the mini bar's dot stays on the bar while the handle is held (off by ${miniHeld.dx}, ${miniHeld.dy} px)`);
      await shot(page, 'mini-phone-en-light');
      await page.evaluate(`document.querySelector('.media-mini [aria-label="Stop and close"]').click()`);
    });

    // The screenshot matrix (SELFCLOUD_X2_SHOTS set): mini bar and subtitles on the desktop, the phone playing and the phone's mini bar,
    // in English and Hebrew, light and dark. The URL carries ?lang= because the owner's account locale outranks the saved choice.
    if (shots) {
      await step('the screenshot matrix: desktop and phone, light and dark, English and Hebrew', async () => {
        await setPhone(page, false);
        const pickSubs = async (name) => {
          await page.evaluate(openSubs);
          await until(page, `!!${pickOption(name)}`, 5000, `the ${name} menu entry`);
          await page.evaluate(`${pickOption(name)}.click()`);
        };
        for (const [lang, theme] of [['en', 'light'], ['en', 'dark'], ['he', 'light'], ['he', 'dark']]) {
          const tag = `${lang}-${theme}`;
          const qs = (u) => u + (u.includes('?') ? '&' : '?') + `lang=${lang}`;
          await setPrefs(page, base + '/', lang, theme);
          // A completed navigation can precede the signed-in header mounting after preference changes.
          await page.waitFor(`document.readyState === 'complete' && !!document.querySelector('[data-testid="account-menu"]')`, 15000);
          await signOutHere(page);
          await signIn(OWNER);
          // Desktop mini bar, from audio (a video closes its session when the viewer closes).
          await openFolder(page, qs(audioURL), 'track-one.ogg');
          await dblClick(page, await rowPoint(page, 'track-one.ogg'));
          await playing(page);
          await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 10000, 'the mini player');
          if (tag === 'en-light') {
            const more = await page.evaluate(`(() => {
              const button = document.querySelector('.media-mini .media-btn');
              const volume = document.querySelector('.media-mini-volume .media-mini-btn');
              return button && volume ? { disabled: button.disabled, color: getComputedStyle(button).color, volumeColor: getComputedStyle(volume).color } : null;
            })()`);
            check(more && !more.disabled && more.color === more.volumeColor, `the active English light More button uses the bar button colour (${JSON.stringify(more)})`);
          }
          if (tag === 'he-light') {
            const layout = await page.evaluate(`(() => {
              const close = document.querySelector('.media-mini-right > .icon-btn-wrap:last-child .media-mini-btn')?.getBoundingClientRect();
              const title = document.querySelector('.media-mini-left .media-mini-name')?.getBoundingClientRect();
              const centre = document.querySelector('.media-mini-centre')?.getBoundingClientRect();
              const bar = document.querySelector('.media-mini')?.getBoundingClientRect();
              const direction = document.querySelector('.media-mini-centre') && getComputedStyle(document.querySelector('.media-mini-centre')).direction;
              return {
                close: close && { left: close.left, right: close.right },
                title: title && { left: title.left, right: title.right },
                centre: centre && { left: centre.left, right: centre.right },
                bar: bar && { left: bar.left, right: bar.right },
                direction,
              };
            })()`);
            check(layout.close && layout.title && layout.close.right < layout.title.left, `in Hebrew, the mini bar mirrors its outside layout with Close left of the title (${JSON.stringify(layout)})`);
            check(layout.centre && layout.bar && layout.direction === 'ltr' && Math.abs((layout.centre.left + layout.centre.right) / 2 - (layout.bar.left + layout.bar.right) / 2) <= 1, `in Hebrew, the mini bar keeps its LTR controls centred (${JSON.stringify(layout)})`);
          }
          await shot(page, `mini-desktop-${tag}`);
          if (tag === 'en-light' || tag === 'he-dark') {
            for (const width of [1440, 800]) {
              await setDesktopWidth(page, width);
              await shot(page, `mini-desktop-${width}-${tag}`);
            }
            await page.send('Emulation.setDeviceMetricsOverride', { width: 1024, height: 800, deviceScaleFactor: 1, mobile: false });
            await page.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 1 });
            await sleep(200);
            await shot(page, `mini-touch-1024-${tag}`);
            await setPhone(page, false);
          }
          await page.evaluate(`[...document.querySelectorAll('.media-mini .media-mini-btn')].pop().click()`);
          // Desktop subtitles, on the video beside its subtitle files.
          await openFolder(page, qs(mediaURL), 'clip.webm');
          await dblClick(page, await rowPoint(page, 'clip.webm'));
          await playing(page);
          await page.evaluate(`(() => { const v = ${MEDIA}; v.pause(); v.currentTime = 2; return true; })()`);
          await pickSubs(lang === 'he' ? 'clip.srt' : 'clip.vtt');
          await sleep(400);
          await shot(page, `subtitles-desktop-${tag}`);
          await closeViewer(page);
          // Phone: the playing video with its bar hidden, and the phone's mini bar from audio.
          await setPhone(page, true);
          await openFolder(page, qs(mediaURL), 'clip.webm');
          await tap(page, await rowPoint(page, 'clip.webm'));
          await until(page, viewerShown, 15000, 'the phone viewer');
          await playing(page);
          await pickSubs(lang === 'he' ? 'clip.srt' : 'clip.vtt');
          await until(page, `!!document.querySelector('[data-testid="media-controls"].media-controls--hidden')`, 8000, 'the bar hides');
          await until(page, `!!([...${MEDIA}.textTracks].find((x) => x.mode === 'showing')?.activeCues?.length)`, 10000, 'a cue showing on the phone');
          await sleep(700); // the bar fades over a short transition; the shot waits for it to finish
          await shot(page, `phone-playing-${tag}`);
          await closeViewer(page);
          await openFolder(page, qs(audioURL), 'track-one.ogg');
          await tap(page, await rowPoint(page, 'track-one.ogg'));
          await until(page, viewerShown, 15000, 'the phone viewer for audio');
          await playing(page);
          await closeViewer(page);
          await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 10000, 'the phone mini player');
          await sleep(500); // the dot settles over antd's short transition as the bar appears
          await shot(page, `mini-phone-${tag}`);
          await page.evaluate(`[...document.querySelectorAll('.media-mini .media-mini-btn')].pop().click()`);
          await setPhone(page, false);
        }
      });
    }

  } finally {
    await setPhone(page, false);
    const restore = [['selfcloud.lang', kept.lang], ['selfcloud.theme', kept.theme], ['selfcloud.files', kept.files]];
    await page.evaluate(`(() => { for (const [k, v] of ${q(restore)}) { if (v === null) localStorage.removeItem(k); else localStorage.setItem(k, v); } return true; })()`);
  }
  // The phone size was just left: a fresh load of the shell lets the account menu open at the desktop size.
  await page.goto(base + '/');
  await until(page, `!!document.querySelector('[data-testid="account-menu"]') || location.pathname === '/login'`, 15000, 'the shell after the phone size');
  await signOut();
  await signIn(MEMBER);
  console.log('x2 checks passed');
}
