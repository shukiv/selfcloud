// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice wp1 (decision 269): a video the browser cannot play plays in the sandboxed decoder frame. An .avi with MPEG-4
// Part 2 video and MP3 sound opens in the viewer and plays in the frame: the frame is sandboxed to scripts alone and may
// autoplay, its time moves, a seek lands, the playlist's Next makes a new frame, and closing the viewer removes it. An
// MPEG-PS file with MPEG-2 video and MP2 sound, which the vendored build has no audio decoder for, shows the player's
// message at once, with no video element. With the admin switch off, the .avi shows the player's message and no frame is made.
//
// The fixtures are committed (web/e2e/media/wp1-*), so the section never depends on the encoders a machine's ffmpeg has.
// They were made with ffmpeg 7.1:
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

async function apiIn(page, method, path, body) {
  return page.evaluate(`(async () => {
    const me = await fetch('/api/v1/me', { credentials: 'same-origin', headers: { Accept: 'application/json' } }).then((r) => r.json());
    const headers = { Accept: 'application/json', 'Content-Type': 'application/json', 'X-CSRF-Token': me.csrf_token ?? '' };
    const response = await fetch(${q(path)}, { method: ${q(method)}, credentials: 'same-origin', headers, body: ${body === undefined ? 'undefined' : q(JSON.stringify(body))} });
    return { status: response.status, body: response.status === 204 ? null : await response.json().catch(() => null) };
  })()`);
}

async function installFrameRecorder(page) {
  await page.evaluate(`(() => {
    const records = [];
    const Channel = window.MessageChannel;
    window.MessageChannel = class extends Channel {
      constructor() {
        super();
        this.port1.addEventListener('message', ({ data }) => {
          records.push({ type: data?.type, name: data?.name, t: data?.t, d: data?.d, w: data?.w, h: data?.h });
        });
      }
    };
    window.__wp1FrameRecords = records;
  })()`);
}

async function probeFrameLoad(page, url, seekMs) {
  return page.evaluate(`new Promise((resolve) => {
    const iframe = document.createElement('iframe');
    iframe.setAttribute('sandbox', 'allow-scripts');
    iframe.setAttribute('allow', 'autoplay');
    iframe.src = '/player/frame.html';
    const startedAt = Date.now();
    const events = [];
    const errors = [];
    let loadedAt = null;
    let firstStatus = null;
    let channel = null;
    let timer;
    const finish = () => {
      clearTimeout(timer);
      window.removeEventListener('message', ready);
      channel?.port1.close();
      iframe.remove();
      resolve({ loadedAt, firstStatus, errors, events });
    };
    const ready = (event) => {
      if (event.source !== iframe.contentWindow || event.origin !== 'null' || event.data?.type !== 'ready' || event.data?.v !== 1) return;
      window.removeEventListener('message', ready);
      channel = new MessageChannel();
      channel.port1.onmessage = ({ data }) => {
        const record = { ms: Date.now() - startedAt, type: data?.type };
        if (data?.type === 'event') record.name = data.name;
        if (data?.type === 'status') { record.t = data.t; record.d = data.d; }
        if (data?.type === 'size') { record.w = data.w; record.h = data.h; }
        events.push(record);
        if (data?.type === 'event' && data.name === 'loaded') loadedAt ??= record.ms;
        if (data?.type === 'error') errors.push({ ms: record.ms, name: 'error' });
        if (data?.type === 'status' && loadedAt !== null && firstStatus === null) {
          firstStatus = data.t;
          setTimeout(finish, 500);
        }
        if (data?.type === 'error') setTimeout(finish, 500);
      };
      channel.port1.start();
      iframe.contentWindow.postMessage({ type: 'port', v: 1 }, '*', [channel.port2]);
      channel.port1.postMessage({ type: 'load', url: ${q(url)}, seekMs: ${seekMs} });
      channel.port1.postMessage({ type: 'play' });
    };
    window.addEventListener('message', ready);
    timer = setTimeout(finish, 20000);
    document.body.append(iframe);
  })`);
}

export async function wp1Checks(h, { page, base, accountKey, adminKey, teamA }) {
  const { api, rawPut, check } = h;
  const setDecoder = (on) => api(base, 'PATCH', '/api/v1/settings', adminKey, { set: { 'browser_decoder.enabled': on } });
  const errorsBefore = page.errors.length;
  try {
    await setDecoder(true);
    // Two copies of the .avi in a folder of their own, so the playlist's Next reaches the second and nothing else; the
    // MPEG-2 file in another, so it never follows them.
    // Regenerate with: ffmpeg -y -f lavfi -i testsrc=size=320x240:rate=15:duration=12 -f lavfi -i sine=frequency=440:duration=12 -c:v mpeg4 -vtag XVID -q:v 10 -c:a libmp3lame -ac 1 -ar 22050 -b:a 32k web/e2e/media/wp1-xvid.avi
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
    await installFrameRecorder(page);
    const resumeItems = await apiIn(page, 'GET', `/api/v1/folders/${teamA}/children?path=%2Fwp1-decoder`);
    const resumeNode = resumeItems.body?.items?.find((item) => item.name === 'wp1-a.avi');
    if (!resumeNode) throw new Error('could not find wp1-a.avi to set a saved playback place');
    const resumePlaceMs = 6000;
    const savedResume = await apiIn(page, 'PUT', `/api/v1/nodes/${resumeNode.id}/resume`, { position_seconds: resumePlaceMs / 1000, duration_seconds: 12 });
    if (savedResume.status !== 204) throw new Error(`could not set the saved playback place (${savedResume.status})`);
    const readResume = await apiIn(page, 'GET', `/api/v1/nodes/${resumeNode.id}/resume`);
    if (readResume.body?.position_seconds !== resumePlaceMs / 1000) throw new Error('saved playback place was not readable');
    const link = await apiIn(page, 'POST', `/api/v1/nodes/${resumeNode.id}/links`, { disposition: 'inline', ttl: 7200 });
    if (!link.body?.url) throw new Error(`could not make a link for the saved-place frame (${link.status})`);
    const savedLoad = await probeFrameLoad(page, link.body.url, readResume.body.position_seconds * 1000);
    console.log(`DIAG wp1 saved-place load: ${JSON.stringify(savedLoad)}`);
    const savedEventNames = savedLoad.events.filter((event) => event.type === 'event').map((event) => event.name);
    check(savedLoad.firstStatus >= resumePlaceMs - 500 && savedLoad.firstStatus <= resumePlaceMs + 1500, `loading at the saved place seeks before playing (${String(savedLoad.firstStatus)} ms vs ${resumePlaceMs} ms)`);
    check(savedEventNames.indexOf('seeked') !== -1 && savedEventNames.indexOf('played') > savedEventNames.indexOf('seeked'), 'saved-place events report seeked before played');
    check(savedLoad.errors.length === 0, 'the saved-place load emits no error event');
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
