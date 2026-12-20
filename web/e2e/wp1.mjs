// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice wp1 (decision 269): a video the browser cannot play plays in the sandboxed decoder frame. An .avi with MPEG-4
// Part 2 video and MP3 sound opens in the viewer and plays in the frame: the frame is sandboxed to scripts alone and may
// autoplay, its time moves, a seek lands, the playlist's Next makes a new frame, and closing the viewer removes it. An
// MPEG-PS file with MPEG-2 video and MP2 sound, which the vendored build has no audio decoder for, shows the player's
// message at once, with no video element. With the admin switch off, the .avi shows the player's message and no frame is made.
//
// The fixtures are committed (web/e2e/media/wp1-*), so the section never depends on the encoders a machine's ffmpeg has.
// They were made with ffmpeg 7.1:
//   wp1-xvid.avi:  ffmpeg -f lavfi -i testsrc=size=320x240:rate=15:duration=12 -f lavfi -i sine=frequency=440:duration=12
//                    -c:v mpeg4 -vtag XVID -q:v 10 -c:a libmp3lame -ac 1 -ar 22050 -b:a 32k wp1-xvid.avi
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
const ROW = (name) => `[role="row"][aria-label=${q(name)}]`;
const MEDIA_ITEM = '[role="menuitem"]';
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
  await until(page, `!!document.querySelector(${q(ROW(name))})`, 15000, `row ${name}`);
}

// open double-clicks a row the way a person does, and waits for the viewer.
async function open(page, name) {
  const p = await page.evaluate(`(() => {
    const row = document.querySelector(${q(ROW(name))});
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
    const timeline = [];
    const tracker = { clickAt: null, readyAt: null, statusTimes: [], loadedAt: null, loadedStatuses: [], errors: [], playAt: null, playStatuses: [] };
    const frameRef = { current: null };
    const record = (entry) => timeline.push(entry);
    window.__wp1Move = timeline;
    window.__wp1MoveTracker = tracker;
    window.__wp1MoveRecord = record;
    window.__wp1MoveFrameRef = frameRef;
    window.addEventListener('message', (event) => {
      if (tracker.clickAt === null) return;
      if (event.source !== frameRef.current?.contentWindow) {
        if (event.data?.type !== 'ready') return;
        frameRef.current = { contentWindow: event.source };
      }
      if (event.data?.type === 'ready') {
        tracker.readyAt = Date.now() - tracker.clickAt;
        tracker.statusTimes = [];
      }
      record({ ms: Date.now() - tracker.clickAt, channel: 'window', type: event.data?.type, version: event.data?.v });
    });
    const recorder = (event) => {
      const data = event.data;
      if (data?.type === 'status') {
        tracker.statusT = data.t;
        tracker.statusSeen = true;
        if (tracker.playAt !== null) tracker.playStatuses.push({ at: Date.now(), t: data.t });
        if (tracker.readyAt !== null) tracker.statusTimes.push({ ms: Date.now() - tracker.clickAt, t: data.t });
        if (tracker.loadedAt !== null) tracker.loadedStatuses.push({ ms: Date.now() - tracker.clickAt, t: data.t });
      } else if (tracker.clickAt !== null) {
        record({ ms: Date.now() - tracker.clickAt, channel: 'port', type: data?.type, name: data?.name, code: data?.code });
        if (data?.type === 'event' && data.name === 'loaded') {
          tracker.loadedAt = Date.now() - tracker.clickAt;
          tracker.loadedStatuses = [];
        } else if (data?.type === 'error') {
          tracker.errors.push({ ms: Date.now() - tracker.clickAt, code: data.code });
        }
      }
    };
    const C = window.MessageChannel;
    window.__wp1MessageChannelConstructor = C;
    window.MessageChannel = class extends C {
      constructor() {
        super();
        this.port1.addEventListener('message', recorder);
      }
    };
  })()`);
}

async function probeFrameLoad(page, url, seekMs) {
  return page.evaluate(`new Promise((resolve) => {
    const iframe = document.createElement('iframe');
    iframe.setAttribute('sandbox', 'allow-scripts');
    iframe.setAttribute('allow', 'autoplay');
    iframe.src = '/player/frame.html';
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
      channel.port1.onmessage = (message) => {
        const data = message.data;
        events.push(data);
        if (data?.type === 'event' && data.name === 'loaded') loadedAt ??= Date.now();
        if (data?.type === 'error') errors.push({ code: data.code });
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
  const browser = await page.evaluate(`(() => { let webgl = false; try { const gl = document.createElement('canvas').getContext('webgl'); if (gl) { gl.getExtension('WEBGL_lose_context')?.loseContext(); webgl = true; } } catch {} return { userAgent: navigator.userAgent, webgl }; })()`);
  const browserName = browser.userAgent.match(/(?:Chrome\/[\d.]+|Firefox\/\d+)/)?.[0] ?? 'unknown';
  console.log(`wp1 browser: ${browserName} webgl: ${browser.webgl}`);
  if (!browser.webgl) check(false, 'browser has no WebGL, so the decoder frame cannot use its WebAssembly player');
  else check(true, 'browser has WebGL for the decoder frame WebAssembly player');
  const setDecoder = (on) => api(base, 'PATCH', '/api/v1/settings', adminKey, { set: { 'browser_decoder.enabled': on } });
  const restoreMoveProbes = async () => {
    await page.evaluate(`(() => {
      if (Object.prototype.hasOwnProperty.call(window, '__wp1MoveBeforeDescriptor')) {
        const descriptor = window.__wp1MoveBeforeDescriptor;
        if (descriptor) Object.defineProperty(Element.prototype, 'moveBefore', descriptor);
        else delete Element.prototype.moveBefore;
        delete window.__wp1MoveBeforeDescriptor;
      }
      if (window.__wp1MessageChannelConstructor) {
        window.MessageChannel = window.__wp1MessageChannelConstructor;
        delete window.__wp1MessageChannelConstructor;
      }
      if (window.__wp1RestoreFetch) window.__wp1RestoreFetch();
      if (window.__wp1MoveSampleTimer !== undefined) clearInterval(window.__wp1MoveSampleTimer);
      delete window.__wp1MoveSampleTimer;
    })()`).catch(() => undefined);
  };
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
    if (readResume.body?.position_seconds !== resumePlaceMs / 1000) throw new Error(`saved playback place was not readable (${JSON.stringify(readResume.body)})`);
    const link = await apiIn(page, 'POST', `/api/v1/nodes/${resumeNode.id}/links`, { disposition: 'inline', ttl: 7200 });
    if (!link.body?.url) throw new Error(`could not make a link for the saved-place frame (${link.status})`);
    const savedLoad = await probeFrameLoad(page, link.body.url, readResume.body.position_seconds * 1000);
    console.log(`DIAG wp1 saved-place load: ${JSON.stringify(savedLoad)}`);
    const savedLoadCheckErrors = [];
    for (const [passed, text] of [
      [savedLoad.firstStatus >= resumePlaceMs - 500 && savedLoad.firstStatus <= resumePlaceMs + 1500, `loading at the saved place seeks before playing (${String(savedLoad.firstStatus)} ms vs ${resumePlaceMs} ms)`],
      [savedLoad.errors.length === 0, `the saved-place load emits no error event (${JSON.stringify(savedLoad.errors)})`],
    ]) {
      try { check(passed, text); } catch (err) { savedLoadCheckErrors.push(err.message); }
    }
    if (savedLoadCheckErrors.length) throw new Error(savedLoadCheckErrors.join('; '));
    await page.evaluate(`(() => { const tracker = window.__wp1MoveTracker; tracker.clickAt = Date.now(); tracker.loadedAt = null; tracker.loadedStatuses = []; tracker.errors = []; })()`);
    await open(page, 'wp1-a.avi');
    await until(page, `!!document.querySelector(${q(FRAME)})`, 15000, 'the decoder frame');
    const attrs = await page.evaluate(`(() => { const f = document.querySelector(${q(FRAME)}); return { sandbox: f.getAttribute('sandbox'), allow: f.getAttribute('allow'), video: !!document.querySelector(${q(`${SCREEN} video`)}) }; })()`);
    check(attrs.sandbox === 'allow-scripts', `the frame's sandbox is exactly allow-scripts (${attrs.sandbox})`);
    check(attrs.allow === 'autoplay', `the frame's allow is exactly autoplay (${attrs.allow})`);
    check(!attrs.video, 'the player shows the frame in place of a video element');
    await page.evaluate(`window.__wp1MoveTracker.clickAt = null`);
    const recorderDeadline = Date.now() + 15000;
    while (!(await page.evaluate(`window.__wp1MoveTracker?.statusSeen === true`)) && Date.now() < recorderDeadline) await sleep(100);
    if (!(await page.evaluate(`window.__wp1MoveTracker?.statusSeen === true`))) throw new Error('recorder saw no frame messages');
    try {
      await until(page, `${now} >= 0.5`, 25000, 'the frame playing past 0.5 s');
    } catch (err) {
      const state = await page.evaluate(`({ now: ${now}, message: ${message}, frames: document.querySelectorAll('iframe.decoder-frame').length })`);
      throw new Error(`${err.message}; ${JSON.stringify(state)}`);
    }
    check(true, 'the frame plays: the time moves on');

    // The Media page takes the session box out of the viewer and puts it on its own stage; the frame must keep playing there.
    await page.evaluate(`${button('Pause')}?.click()`);
    await until(page, `!!${button('Play')}`, 5000, 'the frame paused before the Media move');
    await page.evaluate(`document.querySelector(${q(HANDLE)}).focus()`);
    await key(page, 'Home', 36);
    await until(page, `${now} < 0.35`, 5000, 'the seek to the start before the Media move');
    await page.evaluate(`${button('Play')}?.click()`);
    let mediaPlayRead1 = await page.evaluate(`window.__wp1MoveTracker?.statusT ?? NaN`);
    let mediaPlayRead2 = mediaPlayRead1;
    const mediaPlayDeadline = Date.now() + 5000;
    while (!(mediaPlayRead2 > mediaPlayRead1) && Date.now() < mediaPlayDeadline) {
      await sleep(250);
      mediaPlayRead2 = await page.evaluate(`window.__wp1MoveTracker?.statusT ?? NaN`);
      if (!(mediaPlayRead2 > mediaPlayRead1)) mediaPlayRead1 = mediaPlayRead2;
    }
    check(mediaPlayRead2 > mediaPlayRead1, `the frame advances after replaying from the start (${mediaPlayRead1} to ${mediaPlayRead2} ms)`);
    const beforeMediaMove = mediaPlayRead2 / 1000;
    const openedMedia = await page.evaluate(`(() => {
      const frame = document.querySelector(${q(FRAME)});
      const tracker = window.__wp1MoveTracker;
      const record = window.__wp1MoveRecord;
      window.__wp1MoveBeforeDescriptor = Object.getOwnPropertyDescriptor(Element.prototype, 'moveBefore');
      const moveBefore = Element.prototype.moveBefore;
      if (typeof moveBefore === 'function') {
        Element.prototype.moveBefore = function (...args) {
          const entry = { ms: Date.now() - tracker.clickAt, channel: 'moveBefore', threw: false };
          try { return moveBefore.apply(this, args); }
          catch (error) { entry.threw = true; entry.errorName = error?.name ?? 'unknown'; throw error; }
          finally { record(entry); }
        };
      }
      if (frame) {
        frame.dataset.e2eBeforeMedia = '1';
        window.__wp1MoveFrameRef.current = frame;
        window.__wp1MoveFrame = frame;
        frame.addEventListener('load', () => record({ ms: Date.now() - tracker.clickAt, channel: 'iframe', type: 'load' }));
      }
      window.__wp1MoveSampleTimer = setInterval(() => record({
        ms: Date.now() - tracker.clickAt,
        channel: 'sample',
        now: Number(document.querySelector(${q(HANDLE)})?.getAttribute('aria-valuenow') ?? NaN),
        frameTime: tracker.statusT ?? null,
        screen: !!document.querySelector(${q(SCREEN)}),
      }), 250);
      const a = [...document.querySelectorAll(${q(MEDIA_ITEM)})].find((item) => item.textContent?.trim() === 'Media');
      tracker.clickAt = Date.now();
      window.__wp1MoveClickAt = tracker.clickAt;
      a?.click();
      return !!a;
    })()`);
    if (!openedMedia) throw new Error('the Media page link was not found');
    await until(page, `location.pathname === '/media' && !!document.querySelector('[data-testid="media-page-stage"]')`, 10000, 'the Media page stage');
    try {
      await until(page, `${now} > ${beforeMediaMove}`, 5000, 'playback after moving the box to Media');
    } catch (err) {
      await page.evaluate(`clearInterval(window.__wp1MoveSampleTimer); delete window.__wp1MoveSampleTimer`).catch(() => undefined);
      const state = await page.evaluate(`({ now: ${now}, before: ${beforeMediaMove}, frames: document.querySelectorAll('iframe.decoder-frame').length, sameFrame: !!document.querySelector('iframe.decoder-frame[data-e2e-before-media="1"]'), message: ${message}, controls: [...document.querySelectorAll(${q(`${SCREEN} [data-testid="media-controls"] button`)})].map((button) => button.getAttribute('aria-label')).filter((name) => name === 'Play' || name === 'Pause'), pathname: location.pathname, hasMoveBefore: typeof Element.prototype.moveBefore === 'function', timeline: window.__wp1Move ?? [] })`);
      throw new Error(`${err.message}; ${JSON.stringify(state)}`);
    }
    await page.evaluate(`clearInterval(window.__wp1MoveSampleTimer); delete window.__wp1MoveSampleTimer`).catch(() => undefined);
    const moveTimeline = await page.evaluate(`window.__wp1Move ?? []`);
    console.log(`DIAG wp1 media move: ${JSON.stringify(moveTimeline)}`);
    await page.evaluate(`window.__wp1MoveClickAt = null; window.__wp1MoveTracker && (window.__wp1MoveTracker.clickAt = null); window.__wp1MoveFrame = null`);
    const moveBefore = moveTimeline.find((entry) => entry.channel === 'moveBefore');
    if (moveBefore) {
      check(!moveBefore.threw, 'moveBefore succeeds without throwing during the Media move');
      check(!moveTimeline.some((entry) => entry.channel === 'iframe' && entry.type === 'load'), 'the Media move causes no iframe load');
      check(!moveTimeline.some((entry) => entry.channel === 'window' && entry.type === 'ready'), 'the Media move sends no second ready');
    }
    check(true, 'the seek bar advances on the Media page after moving the box');
    check(await page.evaluate(`!${message}.includes(${q(UNPLAYABLE)})`), 'the player shows no cannot-play message after moving to Media');

    await openFolder(page, aviURL, 'wp1-a.avi');
    await installFrameRecorder(page);
    await open(page, 'wp1-a.avi');

    // Restart at the start so the fallback move can be checked for position and continued playback.
    await page.evaluate(`${button('Pause')}?.click()`);
    await until(page, `!!${button('Play')}`, 5000, 'the frame paused before the fallback move');
    await page.evaluate(`document.querySelector(${q(HANDLE)}).focus()`);
    await key(page, 'Home', 36);
    await until(page, `${now} < 0.35`, 5000, 'the seek to the start before the fallback move');
    await page.evaluate(`window.__wp1MoveTracker.playStatuses = []; window.__wp1MoveTracker.playAt = Date.now()`);
    await page.evaluate(`${button('Play')}?.click()`);
    await until(page, `!!${button('Pause')}`, 5000, 'the frame playing before the fallback move');
    let fallbackRead1 = await page.evaluate(`window.__wp1MoveTracker?.playStatuses.at(-1)?.t ?? NaN`);
    let fallbackRead2 = fallbackRead1;
    const fallbackBaselineDeadline = Date.now() + 10000;
    while (!(typeof fallbackRead2 === 'number' && fallbackRead2 >= 3000 && fallbackRead2 > fallbackRead1) && Date.now() < fallbackBaselineDeadline) {
      await sleep(250);
      fallbackRead2 = await page.evaluate(`window.__wp1MoveTracker?.playStatuses.at(-1)?.t ?? NaN`);
      if (!(typeof fallbackRead2 === 'number' && fallbackRead2 >= 3000 && fallbackRead2 > fallbackRead1)) fallbackRead1 = fallbackRead2;
    }
    const beforeFallback = fallbackRead2;
    if (!Number.isFinite(beforeFallback)) throw new Error(`no frame status before the fallback move (${String(beforeFallback)})`);
    if (!(typeof beforeFallback === 'number' && beforeFallback >= 3000)) throw new Error(`no frame status before the fallback move (${String(beforeFallback)})`);
    await page.evaluate(`document.querySelector(${q(FRAME)}).dataset.e2eBeforeFallback = '1'`);
    const removedMoveBefore = await page.evaluate(`(() => {
      if (!window.__wp1MoveBeforeDescriptor) window.__wp1MoveBeforeDescriptor = Object.getOwnPropertyDescriptor(Element.prototype, 'moveBefore');
      const removed = delete Element.prototype.moveBefore;
      const frame = document.querySelector(${q(FRAME)});
      const tracker = window.__wp1MoveTracker;
      const record = window.__wp1MoveRecord;
      tracker.readyAt = null;
      tracker.statusTimes = [];
      if (frame) {
        window.__wp1MoveFrameRef.current = frame;
        frame.addEventListener('load', () => record({ ms: Date.now() - tracker.clickAt, channel: 'iframe', type: 'load' }));
      }
      const a = [...document.querySelectorAll(${q(MEDIA_ITEM)})].find((item) => item.textContent?.trim() === 'Media');
      tracker.clickAt = Date.now();
      window.__wp1MoveClickAt = tracker.clickAt;
      if (a) a.click();
      return removed && typeof Element.prototype.moveBefore === 'undefined' && !!a;
    })()`);
    if (!removedMoveBefore) throw new Error('could not remove moveBefore or find the Media page link for the appendChild move');
    const minAdvanceMs = 200;
    try {
      await until(page, `location.pathname === '/media' && !!document.querySelector('[data-testid="media-page-stage"]')`, 10000, 'the Media page after the appendChild move');
      await until(page, `!document.querySelector('iframe[data-e2e-before-fallback]') && document.querySelectorAll('iframe.decoder-frame').length === 1`, 10000, 'one recovered frame after the appendChild move');
      try {
        await until(page, `(() => {
          const timeline = window.__wp1Move ?? [];
          const ready = timeline.filter((entry) => entry.channel === 'window' && entry.type === 'ready').at(-1);
          const played = timeline.find((entry) => entry.channel === 'port' && entry.type === 'event' && entry.name === 'played' && ready && entry.ms > ready.ms);
          const statuses = window.__wp1MoveTracker?.statusTimes ?? [];
          const first = statuses[0]?.t;
          const resumes = typeof first === 'number' && first >= ${beforeFallback} - 500 && first <= ${beforeFallback} + 1500;
          const advances = statuses.some((entry) => entry.t - first >= ${minAdvanceMs});
          return !!played && resumes && advances;
        })()`, 10000, 'the reloaded frame resumes and plays on after the appendChild move');
      } catch (err) {
        const state = await page.evaluate(`(() => {
          const timeline = window.__wp1Move ?? [];
          const ready = timeline.filter((entry) => entry.channel === 'window' && entry.type === 'ready').at(-1);
          const played = timeline.find((entry) => entry.channel === 'port' && entry.type === 'event' && entry.name === 'played' && ready && entry.ms > ready.ms);
          const statusTimes = window.__wp1MoveTracker?.statusTimes ?? [];
          const first = statusTimes[0]?.t;
          const later = statusTimes.find((entry) => entry.t - first >= ${minAdvanceMs})?.t;
          return { now: ${now}, before: String(${beforeFallback}), firstStatusT: String(statusTimes[0]?.t), firstStatusTime: String(first), laterStatusTime: String(later), frames: document.querySelectorAll('iframe.decoder-frame').length, message: ${message}, controls: [...document.querySelectorAll(${q(`${SCREEN} [data-testid="media-controls"] button`)})].map((b) => b.getAttribute('aria-label')), timeline, statusTimes };
        })()`);
        const first = Number(state.firstStatusTime);
        const later = Number(state.laterStatusTime);
        const baseline = Number(state.before);
        console.log(`DIAG wp1 fallback move: ${JSON.stringify(state.timeline)}`);
        const checkErrors = [];
        for (const [passed, text] of [
          [first >= baseline - 500 && first <= baseline + 1500, `the reloaded frame resumes at the same place (${state.firstStatusTime} ms vs ${state.before} ms)`],
          [Number.isFinite(later), `the reloaded frame advances at least ${minAdvanceMs} ms after the appendChild move`],
        ]) {
          try { check(passed, text); } catch (checkErr) { checkErrors.push(checkErr.message); }
        }
        throw new Error(`${err.message}; ${JSON.stringify(state)}${checkErrors.length ? `; ${checkErrors.join('; ')}` : ''}`);
      }
      const fallbackTimes = await page.evaluate(`window.__wp1MoveTracker?.statusTimes ?? []`);
      const firstFallbackTime = fallbackTimes[0]?.t;
      const laterFallbackTime = fallbackTimes.find((entry) => entry.t - firstFallbackTime >= minAdvanceMs)?.t;
      check(firstFallbackTime >= beforeFallback - 500 && firstFallbackTime <= beforeFallback + 1500, `the reloaded frame resumes at the same place (${String(firstFallbackTime)} ms vs ${String(beforeFallback)} ms)`);
      check(Number.isFinite(laterFallbackTime), 'the reloaded frame plays on after the appendChild move');
      const fallbackTimeline = await page.evaluate(`window.__wp1Move ?? []`);
      console.log(`DIAG wp1 fallback move: ${JSON.stringify(fallbackTimeline)}`);
      check(await page.evaluate(`!${message}.includes(${q(UNPLAYABLE)})`), 'the player shows no cannot-play message after the appendChild move');
      check(await page.evaluate(`document.querySelectorAll('iframe.decoder-frame').length === 1`), 'the appendChild reload recovery leaves exactly one decoder frame');
    } finally {
      await page.evaluate(`window.__wp1MoveClickAt = null; window.__wp1MoveTracker && (window.__wp1MoveTracker.clickAt = null)`).catch(() => undefined);
      await restoreMoveProbes();
    }

    await openFolder(page, aviURL, 'wp1-a.avi');
    await installFrameRecorder(page);
    await open(page, 'wp1-a.avi');
    await until(page, `!!document.querySelector(${q(FRAME)})`, 15000, 'the frame before the remaining playlist checks');
    await until(page, `${now} >= 0.5`, 25000, 'playback before the remaining playlist checks');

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
    await installFrameRecorder(page);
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
    await restoreMoveProbes();
    await setDecoder(true).catch(() => undefined);
  }
}
