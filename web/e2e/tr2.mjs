// SPDX-License-Identifier: AGPL-3.0-or-later

// Embedded subtitles and chapters in the video player (decision 278 web half). A short Matroska fixture is generated at
// run time so the check needs no checked-in media file. The section always returns to /files and removes its upload.
import { execFile } from 'node:child_process';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { promisify } from 'node:util';
import { hoverMenuTitle } from './menu.mjs';

const run = promisify(execFile);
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

export async function tr2Checks(h, { page, base }) {
  const { check } = h;
  let dir;
  let nodeId;
  try {
    try {
      await run('ffmpeg', ['-version'], { timeout: 5000 });
    } catch (error) {
      if (error?.code === 'ENOENT') {
        console.log('-- tr2 skipped: ffmpeg is not available on PATH');
        return;
      }
      throw error;
    }
    dir = await mkdtemp(join(tmpdir(), 'selfcloud-tr2-'));
    const english = join(dir, 'english.srt');
    const hebrew = join(dir, 'hebrew.srt');
    const metadata = join(dir, 'chapters.ffmeta');
    const fixture = join(dir, 'embedded.mkv');
    await writeFile(english, '1\n00:00:00,500 --> 00:00:02,000\nEnglish embedded cue\n');
    await writeFile(hebrew, '1\n00:00:00,500 --> 00:00:02,000\nכתוביות בעברית\n');
    await writeFile(metadata, ';FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=20000\ntitle=Opening\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=20000\nEND=40000\ntitle=Second\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=40000\nEND=60000\ntitle=Ending\n');
    await run('ffmpeg', [
      '-hide_banner', '-loglevel', 'error', '-y',
      '-f', 'lavfi', '-i', 'testsrc=size=320x240:rate=10:duration=60',
      '-f', 'lavfi', '-i', 'sine=frequency=440:duration=60',
      '-i', english, '-i', hebrew, '-i', metadata,
      '-map', '0:v:0', '-map', '1:a:0', '-map', '2:s:0', '-map', '3:s:0', '-map_metadata', '4', '-map_chapters', '4',
      '-c:v', 'mpeg4', '-q:v', '8', '-c:a', 'aac', '-c:s', 'srt',
      '-metadata:s:s:0', 'language=eng', '-metadata:s:s:1', 'language=heb', '-metadata:s:s:1', 'title=Hebrew',
      '-disposition:s:1', 'forced', fixture,
    ], { timeout: 30000 });

    const bytes = await readFile(fixture);
    const b64 = bytes.toString('base64');
    const upload = await page.evaluate(`(async () => {
      const me = await fetch('/api/v1/me', { credentials: 'same-origin', headers: { Accept: 'application/json' } }).then((r) => r.json());
      const body = Uint8Array.from(atob(${q(b64)}), (c) => c.charCodeAt(0));
      const r = await fetch('/api/v1/folders/' + encodeURIComponent(me.personal_folder_id) + '/files?path=%2Fembedded-tr2.mkv', { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'video/x-matroska', 'X-CSRF-Token': me.csrf_token ?? '' }, body });
      return { status: r.status, body: await r.json().catch(() => null) };
    })()`);
    check(upload.status === 201 || upload.status === 200, `the test MKV uploads (${upload.status})`);
    nodeId = upload.body?.id;
    check(typeof nodeId === 'string', 'the uploaded MKV has a node id');
    if (!nodeId) return;

    await page.goto(`${base}/files`);
    await until(page, `!!document.querySelector('[role="row"][aria-label="embedded-tr2.mkv"]')`, 20000, 'the uploaded video row');
    const point = await page.evaluate(`(() => { const row = document.querySelector('[role="row"][aria-label="embedded-tr2.mkv"]'); const box = row.getBoundingClientRect(); return { x: box.left + box.width / 2, y: box.top + box.height / 2 }; })()`);
    await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: point.x, y: point.y });
    for (const clickCount of [1, 2]) {
      await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: point.x, y: point.y, button: 'left', buttons: 1, clickCount });
      await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: point.x, y: point.y, button: 'left', buttons: 0, clickCount });
      await sleep(100);
    }
    await until(page, `!!document.querySelector('[data-testid="media-subs"]')`, 15000, 'the player Subtitles button');
    await page.evaluate(`document.querySelector('[data-testid="media-screen"] video')?.pause()`);
    await page.evaluate(`document.querySelector('[data-testid="media-subs"]').click()`);
    await until(page, `[...document.querySelectorAll('.ant-dropdown-menu-item')].some((x) => x.textContent.includes('English (in the file)'))`, 20000, 'the English embedded subtitle');
    const menuNames = await page.evaluate(`[...document.querySelectorAll('.ant-dropdown-menu-item')].map((x) => x.textContent.trim())`);
    check(menuNames.some((name) => name.includes('English (in the file)')) && menuNames.some((name) => name.includes('Hebrew (in the file)') && name.includes('forced')), 'the Subtitles menu lists English and forced Hebrew embedded tracks');
    await page.evaluate(`(() => [...document.querySelectorAll('.ant-dropdown-menu-item')].find((x) => x.textContent.includes('English (in the file)'))?.click())()`);
    try {
      await until(page, `(() => { const v = document.querySelector('[data-testid="media-screen"] video'); return !!v && [...v.textTracks].some((t) => [...(t.cues ?? [])].some((cue) => cue.text === 'English embedded cue')); })()`, 30000, 'the selected English cue in the video text track');
    } catch (error) {
      const diagnostic = await page.evaluate(`(async () => { const stages = [...document.querySelectorAll('.media-stage')].map((x) => ({ kind: x.dataset.kind, text: x.innerText, media: [...x.querySelectorAll('video,audio')].map((m) => ({ tag: m.tagName, paused: m.paused, time: m.currentTime, tracks: m.textTracks ? [...m.textTracks].map((t) => ({ label: t.label, mode: t.mode, cues: [...(t.cues ?? [])].map((cue) => cue.text) })) : [] })) })); const list = await fetch('/api/v1/nodes/${nodeId}/subtitles', { credentials: 'same-origin' }).then((r) => r.json()).catch((e) => String(e)); const index = list?.embedded?.tracks?.find((t) => t.language === 'eng')?.index; const response = index === undefined ? null : await fetch('/api/v1/nodes/${nodeId}/subtitles/embedded/' + index, { credentials: 'same-origin' }); const body = response ? await response.text() : ''; return { url: location.href, stages, mediaScreens: document.querySelectorAll('[data-testid="media-screen"]').length, embedded: list?.embedded, status: response?.status, body }; })()`);
      throw new Error(`${error.message}; cue diagnostic ${JSON.stringify(diagnostic)}`);
    }
    check(true, 'selecting English adds its cue to the video text track');
    await until(page, `document.querySelectorAll('[data-testid="media-chapter-tick"]').length === 3`, 30000, 'three chapter seek marks');
    const positions = await page.evaluate(`[...document.querySelectorAll('[data-testid="media-chapter-tick"]')].map((x) => x.style.insetInlineStart)`);
    check(positions.length === 3 && Math.abs(parseFloat(positions[0]) - 0) < 0.1 && Math.abs(parseFloat(positions[1]) - 33.3333) < 0.1 && Math.abs(parseFloat(positions[2]) - 66.6667) < 0.1, `three chapter marks use their chapter starts (${positions.join(', ')})`);
    await page.evaluate(`document.querySelector('[data-testid="media-controls"] button[aria-label="More options"]')?.click()`);
    await until(page, `[...document.querySelectorAll('.ant-dropdown-menu-submenu-title')].some((x) => x.textContent.trim() === 'Chapters')`, 5000, 'the Chapters menu item');
    await hoverMenuTitle(page, 'Chapters');
    try {
      await until(page, `[...document.querySelectorAll('.ant-dropdown-menu-item')].some((x) => x.textContent.includes('Second · 0:20'))`, 5000, 'chapter 2 in the menu');
    } catch (error) {
      const diagnostic = await page.evaluate(`(() => ({ submenus: [...document.querySelectorAll('.ant-dropdown-menu-submenu-title')].map((x) => x.textContent.trim()), items: [...document.querySelectorAll('.ant-dropdown-menu-item')].map((x) => x.textContent.trim()), media: [...document.querySelectorAll('video')].map((v) => ({ time: v.currentTime, duration: v.duration, paused: v.paused })) }))()`);
      throw new Error(`${error.message}; chapter diagnostic ${JSON.stringify(diagnostic)}`);
    }
    await page.evaluate(`(() => [...document.querySelectorAll('.ant-dropdown-menu-item')].find((x) => x.textContent.includes('Second · 0:20'))?.click())()`);
    await until(page, `Math.abs(document.querySelector('[data-testid="media-screen"] video')?.currentTime - 20) < 0.3`, 5000, 'the player jumping to chapter 2');
    check(true, 'choosing chapter 2 seeks to its start');
  } finally {
    await page.goto(`${base}/files`).catch(() => undefined);
    if (nodeId) {
      await page.evaluate(`(async () => { const me = await fetch('/api/v1/me', { credentials: 'same-origin', headers: { Accept: 'application/json' } }).then((r) => r.json()).catch(() => null); if (me) await fetch('/api/v1/nodes/${nodeId}', { method: 'DELETE', credentials: 'same-origin', headers: { 'X-CSRF-Token': me.csrf_token ?? '' } }); })()`).catch(() => undefined);
    }
    if (dir) await rm(dir, { recursive: true, force: true });
  }
}
