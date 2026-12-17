// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice wp1 (decision 269): a video the browser cannot play plays in the sandboxed decoder frame. An .avi with MPEG-4
// Part 2 video and MP3 sound opens in the viewer and plays in the frame: the frame is sandboxed to scripts alone and may
// autoplay, its time moves, a seek lands, the playlist's Next makes a new frame, and closing the viewer removes it. An
// MPEG-PS file with MPEG-2 video and MP2 sound, which the vendored build has no audio decoder for, shows the player's
// message at once, with no video element. With the admin switch off, the .avi shows the player's message and no frame is made.
//
// The fixtures are committed (web/e2e/media/wp1-*), so the section never depends on the encoders a machine's ffmpeg has.
// They were made with ffmpeg 7.1, about 28 KB each:
//   wp1-xvid.avi:  ffmpeg -f lavfi -i testsrc=size=320x240:rate=8:duration=2 -f lavfi -i sine=frequency=440:duration=2
//                    -map_metadata -1 -fflags +bitexact -flags:v +bitexact -flags:a +bitexact
//                    -c:v mpeg4 -vtag xvid -q:v 31 -g 8 -c:a libmp3lame -b:a 16k -ac 1 -ar 22050 -shortest wp1-xvid.avi
//   wp1-mpeg2.mpg: ffmpeg -f lavfi -i testsrc=size=320x240:rate=25:duration=2 -f lavfi -i sine=frequency=440:duration=2
//                    -map_metadata -1 -fflags +bitexact -flags:v +bitexact -flags:a +bitexact
//                    -c:v mpeg2video -q:v 31 -g 25 -c:a mp2 -b:a 32k -ac 1 -ar 32000 -shortest -f mpeg wp1-mpeg2.mpg
import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const media = fileURLToPath(new URL('./media/', import.meta.url));
const q = (value) => JSON.stringify(value);
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function until(page, expression, ms, label) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (await page.evaluate(`!!(${expression})`).catch(() => false)) return;
    await sleep(100);
  }
  throw new Error(`timed out waiting for ${label}`);
}

const SCREEN = '[data-testid="media-screen"]';
const FRAME = `${SCREEN} [data-testid="media-decoder"] iframe`;
const HANDLE = `${SCREEN} .media-seek .ant-slider-handle`;
// now is the place the bar shows, which the frame's reports keep (the seek bar's value, in seconds).
const now = `Number(document.querySelector(${q(HANDLE)})?.getAttribute('aria-valuenow') ?? NaN)`;
const button = (label) => `document.querySelector(${q(`${SCREEN} [data-testid="media-controls"] button[aria-label="${label}"]`)})`;
const viewerShown = `(() => { const v = document.querySelector('[data-testid="preview"]'); if (!v) return false; const w = v.querySelector('.ant-modal-wrap') ?? v; return getComputedStyle(w).display !== 'none'; })()`;
const UNPLAYABLE = "This browser can't play this format.";
const message = `[...document.querySelectorAll(${q(`${SCREEN} .ant-alert`)})].map((a) => a.textContent).join(' | ')`;

async function openFolder(page, url, name) {
  await page.goto(url);
  await page.evaluate(`localStorage.setItem('selfcloud.files', JSON.stringify({ view: 'list', sort: { key: 'name', dir: 'asc' } }))`);
  await page.goto(url);
  await until(page, `!!document.querySelector('button[data-view]')`, 15000, 'the view toggle');
  await page.evaluate(`(() => { const b = document.querySelector('button[data-view]'); if (b.dataset.view === 'list') b.click(); })()`);
  await until(page, `!!document.querySelector('[role="row"][aria-label=${q(name)}]')`, 15000, `row ${name}`);
}

// open double-clicks a row the way a person does, and waits for the viewer.
async function open(page, name) {
  const p = await page.evaluate(`(() => {
    const row = document.querySelector('[role="row"][aria-label=${q(name)}]');
    if (!row) return null;
    row.scrollIntoView({ block: 'center' });
    const r = (row.querySelector('bdi') ?? row).getBoundingClientRect();
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
  })()`);
  if (!p) throw new Error(`no row named ${name}`);
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: p.x, y: p.y });
  for (const clickCount of [1, 2]) {
    await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: p.x, y: p.y, button: 'left', buttons: 1, clickCount });
    await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: p.x, y: p.y, button: 'left', buttons: 0, clickCount });
    await sleep(100);
  }
  await until(page, viewerShown, 15000, `the viewer for ${name}`);
}

async function closeViewer(page) {
  await page.evaluate(`document.querySelector('[data-testid="preview"] header button')?.click()`);
  await until(page, `!(${viewerShown})`, 10000, 'the viewer closes');
}

async function key(page, name, vk) {
  await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: name, code: name, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk });
  await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: name, code: name, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk });
}

export async function wp1Checks(h, { page, base, accountKey, adminKey, teamA }) {
  const { api, rawPut, check } = h;
  const setDecoder = (on) => api(base, 'PATCH', '/api/v1/settings', adminKey, { set: { 'browser_decoder.enabled': on } });
  const errorsBefore = page.errors.length;
  try {
    await setDecoder(true);
    // Two copies of the .avi in a folder of their own, so the playlist's Next reaches the second and nothing else; the
    // MPEG-2 file in another, so it never follows them.
    const avi = await readFile(join(media, 'wp1-xvid.avi'));
    for (const dir of ['/wp1-decoder', '/wp1-mpeg2']) {
      await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: dir, parents: false }).catch(() => undefined);
    }
    const put = (path, bytes, type) => rawPut(base, `/api/v1/folders/${teamA}/files?path=${encodeURIComponent(path)}`, accountKey, bytes, type);
    await put('/wp1-decoder/wp1-a.avi', avi, 'video/x-msvideo');
    await put('/wp1-decoder/wp1-b.avi', avi, 'video/x-msvideo');
    await put('/wp1-mpeg2/wp1-mpeg2.mpg', await readFile(join(media, 'wp1-mpeg2.mpg')), 'video/mpeg');
    const root = (await api(base, 'GET', `/api/v1/folders/${teamA}/children?path=%2F`, accountKey)).items;
    const aviURL = `${base}/files/${teamA}/${root.find((n) => n.name === 'wp1-decoder').id}`;
    const mpegURL = `${base}/files/${teamA}/${root.find((n) => n.name === 'wp1-mpeg2').id}`;

    // ---- the .avi plays in the frame ----
    await openFolder(page, aviURL, 'wp1-a.avi');
    await open(page, 'wp1-a.avi');
    await until(page, `!!document.querySelector(${q(FRAME)})`, 15000, 'the decoder frame');
    const attrs = await page.evaluate(`(() => { const f = document.querySelector(${q(FRAME)}); return { sandbox: f.getAttribute('sandbox'), allow: f.getAttribute('allow'), video: !!document.querySelector(${q(`${SCREEN} video`)}) }; })()`);
    check(attrs.sandbox === 'allow-scripts', `the frame's sandbox is exactly allow-scripts (${attrs.sandbox})`);
    check(attrs.allow === 'autoplay', `the frame's allow is exactly autoplay (${attrs.allow})`);
    check(!attrs.video, 'the player shows the frame in place of a video element');
    try {
      await until(page, `${now} >= 0.5`, 25000, 'the frame playing past 0.5 s');
    } catch (err) {
      const state = await page.evaluate(`({ now: ${now}, message: ${message}, frames: document.querySelectorAll('iframe.decoder-frame').length })`);
      throw new Error(`${err.message}; ${JSON.stringify(state)}`);
    }
    check(true, 'the frame plays: the time moves on');
    // Paused, the place moves only by the seek. Home takes the bar to the start, ArrowRight one step (1 s) on; the frame's
    // own reports then keep the bar where the seek landed.
    await page.evaluate(`${button('Pause')}?.click()`);
    await until(page, `!!${button('Play')}`, 5000, 'the frame paused');
    await page.evaluate(`document.querySelector(${q(HANDLE)}).focus()`);
    await key(page, 'Home', 36);
    await until(page, `${now} < 0.35`, 5000, 'the seek to the start');
    await key(page, 'ArrowRight', 39);
    await until(page, `Math.abs(${now} - 1) < 0.01`, 5000, 'the seek one step on');
    await sleep(1500);
    const landed = await page.evaluate(now);
    check(Math.abs(landed - 1) < 0.35, `a seek in the frame lands near its target (1 s, the frame reports ${landed.toFixed(2)} s)`);

    // ---- Next makes a new frame; closing the viewer removes it ----
    await page.evaluate(`document.querySelector(${q(FRAME)}).dataset.e2eFirst = '1'`);
    const clicked = await page.evaluate(`(() => { const b = ${button('Next file')}; b?.click(); return !!b; })()`);
    try {
      await until(page, `!document.querySelector('iframe[data-e2e-first]') && !!document.querySelector(${q(FRAME)})`, 15000, 'a new frame for the next file');
    } catch (err) {
      const state = await page.evaluate(`({ clicked: ${clicked}, first: !!document.querySelector('iframe[data-e2e-first]'), frames: document.querySelectorAll('iframe.decoder-frame').length, title: document.querySelector('[data-testid="preview"] header')?.textContent, buttons: [...document.querySelectorAll(${q(`${SCREEN} [data-testid="media-controls"] button`)})].map((b) => b.getAttribute('aria-label')), message: ${message} })`);
      throw new Error(`${err.message}; ${JSON.stringify(state)}`);
    }
    check(true, "the playlist's Next removes the frame and makes a new one for the next file");
    await closeViewer(page);
    await until(page, `!document.querySelector('iframe.decoder-frame')`, 5000, 'no frame after the viewer closes');
    check(true, 'closing the viewer removes the frame');
    await open(page, 'wp1-a.avi');
    await until(page, `!!document.querySelector(${q(FRAME)})`, 15000, 'a frame for the reopened file');
    check(await page.evaluate(`document.querySelectorAll('iframe.decoder-frame').length === 1`), 'opening a file again makes one new frame');
    await closeViewer(page);

    // ---- MPEG-2 video with MP2 sound: the build has no MP2 decoder, so the frame says so at once ----
    // The message must come within 10 s, well before the frame's 20 s wait for its first load: the frame reports a stream
    // nothing can decode as soon as libmedia knows. The time is counted from the viewer showing.
    await openFolder(page, mpegURL, 'wp1-mpeg2.mpg');
    await open(page, 'wp1-mpeg2.mpg');
    const opened = Date.now();
    let frameSeen = false;
    let shown = '';
    while (Date.now() - opened < 10000) {
      const seen = await page.evaluate(`({ frame: !!document.querySelector(${q(FRAME)}), message: ${message} })`);
      frameSeen ||= seen.frame;
      if (seen.message) {
        shown = seen.message;
        break;
      }
      await sleep(50);
    }
    const waited = Date.now() - opened;
    const video = await page.evaluate(`!!document.querySelector(${q(`${SCREEN} video`)})`);
    check(
      shown.includes(UNPLAYABLE) && !video,
      `MPEG-2 video with MP2 sound shows the player's message and no video element, ${waited} ms after the viewer opened (frame ${frameSeen ? 'made' : 'never made'}; message ${q(shown || 'none')}; video element ${video ? 'shown' : 'none'})`,
    );
    await closeViewer(page);

    // ---- with the admin switch off: the player's message, and no frame ----
    await setDecoder(false);
    await openFolder(page, aviURL, 'wp1-a.avi');
    await open(page, 'wp1-a.avi');
    await until(page, `${message}.includes(${q(UNPLAYABLE)})`, 20000, "the player's message with the decoder off");
    check(await page.evaluate(`!document.querySelector('iframe.decoder-frame')`), 'with the decoder off the .avi shows the message and no frame');
    await closeViewer(page);

    const added = page.errors.slice(errorsBefore);
    check(added.length === 0, `no console errors while the frame played (${added.join(' | ') || 'none'})`);
  } finally {
    await setDecoder(true).catch(() => undefined);
  }
}
