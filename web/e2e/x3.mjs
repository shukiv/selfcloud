// SPDX-License-Identifier: AGPL-3.0-or-later

// The tags and covers checks of the player (slice x3, decision 56), run inside the shared end-to-end run (run.mjs) on the
// shared page and server: a phone viewer and the desktop mini bar show an audio file's title and artist, in Hebrew with dir="auto";
// its cover shows once the server has made it, and the cover's box keeps its size while the tags and the cover arrive; a file
// with no tags shows its file name and a plain icon; a corrupt file shows its name and does not stop the player from playing the
// next file. With SELFCLOUD_X3_SHOTS set to a folder, the screenshots of desktop and phone, light and dark, English and Hebrew
// are written there. Run it alone with SELFCLOUD_E2E_ONLY=x3. The checks end signed in as the member, as the shared run expects.
import { readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const media = fileURLToPath(new URL('./media/', import.meta.url));
const shots = process.env.SELFCLOUD_X3_SHOTS;
const PASSWORD = 'correct horse battery staple';
const MEMBER = { email: 'mateo@example.com', name: 'Mateo Member', password: PASSWORD };
const q = (v) => JSON.stringify(v);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const stripBidi = (value) => typeof value === 'string' ? value.replace(/[\u2066-\u2069]/g, '') : value;
const STRIP_BIDI_JS = '(value) => typeof value === "string" ? value.replace(/[\\u2066-\\u2069]/g, "") : value';
const stripBidiExpr = (expr) => `(${STRIP_BIDI_JS})(${expr})`;
// The title the Hebrew fixture carries (internal/audio/testdata/tag24.mp3, made with ffmpeg).
const HEBREW_TITLE = 'שלום עולם';
function syncsafe(n) {
  return Buffer.from([(n >> 21) & 0x7f, (n >> 14) & 0x7f, (n >> 7) & 0x7f, n & 0x7f]);
}

function id3TextFrame(id, value) {
  const body = Buffer.concat([Buffer.from([3]), Buffer.from(value, 'utf8')]);
  return Buffer.concat([Buffer.from(id), syncsafe(body.length), Buffer.from([0, 0]), body]);
}

function taggedWithoutPicture(source) {
  const tagSize = source.subarray(0, 3).toString() === 'ID3'
    ? (source[6] << 21) | (source[7] << 14) | (source[8] << 7) | source[9]
    : 0;
  const oldTag = tagSize === 0 ? 0 : 10 + tagSize;
  const frames = Buffer.concat([
    id3TextFrame('TIT2', HEBREW_TITLE),
    id3TextFrame('TPE1', 'Artist One'),
    id3TextFrame('TALB', 'Album X'),
  ]);
  return Buffer.concat([Buffer.from('ID3\x04\x00\x00'), syncsafe(frames.length), frames, source.subarray(oldTag)]);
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
    if (Date.now() > deadline) throw new Error(`timed out (${ms} ms) waiting for: ${what}`);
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

// openDrawer opens the viewer's playlist or the bar's queue drawer, as the matching toggle does.
async function openDrawer(page) {
  await page.evaluate(`(() => {
    const mini = document.querySelector('[data-testid="media-mini"]');
    if (mini) mini.querySelector('.media-mini-right .icon-btn-wrap button')?.click();
    else { const t = document.querySelector('.media-playlist-toggle'); if (t && t.getAttribute('aria-expanded') !== 'true') t.click(); }
  })()`);
  await until(page, `document.querySelector('[data-testid="media-mini"]') ? !!document.querySelector('.media-mini-drawer [data-testid="media-queue"]') : document.querySelector('[data-media-drawer]')?.dataset.open === 'true'`, 5000, 'the queue drawer');
  // The drawer slides in over 200 ms: positions read before it has settled are stale.
  await until(page, `(() => { const root = document.querySelector('[data-testid="media-mini"]') ? document.querySelector('.media-mini-drawer-root') : document.querySelector('[data-media-drawer]'); const wrapper = root?.querySelector('.ant-drawer-content-wrapper'); return !!wrapper && Math.abs(new DOMMatrixReadOnly(getComputedStyle(wrapper).transform).m41) < 0.5; })()`, 3000, 'the drawer has settled');
}

// openFolder shows a folder's listing in List view, with the first row given.
async function openFolder(page, url, firstName) {
  await page.goto(url);
  await page.evaluate(`localStorage.setItem('selfcloud.files', JSON.stringify({ view: 'list', sort: { key: 'name', dir: 'asc' } }))`);
  await page.goto(url);
  await until(page, `!!document.querySelector('button[data-view]')`, 15000, 'the view toggle');
  await page.evaluate(`(() => { const b = document.querySelector('button[data-view]'); if (b.dataset.view === 'list') b.click(); })()`);
  await until(page, `!!document.querySelector('[role="row"][aria-label=${JSON.stringify(firstName)}]')`, 15000, `row ${firstName}`);
}

// setPrefs sets the interface language and theme the way the page keeps them, then reloads the page to take them.
async function setPrefs(page, url, lang, theme) {
  await page.goto(url);
  await page.evaluate(`localStorage.setItem('selfcloud.lang', ${q(lang)}); localStorage.setItem('selfcloud.theme', ${q(theme)}); true`);
  await page.goto(url);
}

// setPhone sets the phone's size and touch, or puts the desktop back.
async function setPhone(page, on) {
  if (on) {
    await page.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 800, deviceScaleFactor: 1, mobile: true });
    await page.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 1 });
  } else {
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
    await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
  }
}

async function shot(page, name) {
  if (!shots) return;
  const { data } = await page.send('Page.captureScreenshot', { format: 'png' });
  await writeFile(join(shots, `${name}.png`), Buffer.from(data, 'base64'));
  console.log(`shot ${join(shots, `${name}.png`)}`);
}

// BAR_GEOMETRY measures the painted slider dot, not antd's enlarged touch target. The dot is the handle's ::after; its
// computed inset and size turn the handle rect into the visible circle's rect.
const BAR_GEOMETRY = `(() => {
  const box = (e) => { const r = e.getBoundingClientRect(); return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height }; };
  const seek = document.querySelector('.media-mini-seek');
  const slider = seek?.querySelector('.ant-slider');
  const rail = slider?.querySelector('.ant-slider-rail');
  const handle = slider?.querySelector('.ant-slider-handle');
  const dotStyle = handle && getComputedStyle(handle, '::after');
  if (!seek || !slider || !rail || !handle || !dotStyle) return null;
  const h = box(handle), r = box(rail), left = parseFloat(dotStyle.left) || 0, top = parseFloat(dotStyle.top) || 0;
  const dot = { left: h.left + left, right: h.left + left + parseFloat(dotStyle.width), top: h.top + top, bottom: h.top + top + parseFloat(dotStyle.height) };
  const times = [...seek.querySelectorAll('.media-mini-time')].map(box);
  const min = Number(handle.getAttribute('aria-valuemin')) || 0, max = Number(handle.getAttribute('aria-valuemax')) || 100;
  return { dot, handle: h, after: { left: dotStyle.left, right: dotStyle.right, top: dotStyle.top, bottom: dotStyle.bottom, width: dotStyle.width, height: dotStyle.height, transform: dotStyle.transform, transformOrigin: dotStyle.transformOrigin }, rail: r, times, value: Number(handle.getAttribute('aria-valuenow')), percent: (Number(handle.getAttribute('aria-valuenow')) - min) / (max - min) * 100 };
})()`;
const VOLUME_GEOMETRY = `(() => {
  const box = (e) => { const r = e.getBoundingClientRect(); return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height }; };
  const bar = document.querySelector('.media-mini'), slider = bar?.querySelector('.media-mini-volume .ant-slider');
  const rail = slider?.querySelector('.ant-slider-rail'), handle = slider?.querySelector('.ant-slider-handle');
  const style = handle && getComputedStyle(handle, '::after');
  if (!bar || !slider || !rail || !handle || !style) return null;
  const h = box(handle), min = Number(handle.getAttribute('aria-valuemin')) || 0, max = Number(handle.getAttribute('aria-valuemax')) || 100;
  const value = Number(handle.getAttribute('aria-valuenow'));
  return { bar: box(bar), slider: box(slider), rail: box(rail), dot: { left: h.left + (parseFloat(style.left) || 0), right: h.left + (parseFloat(style.left) || 0) + parseFloat(style.width), top: h.top + (parseFloat(style.top) || 0), bottom: h.top + (parseFloat(style.top) || 0) + parseFloat(style.height) }, value, percent: (value - min) / (max - min) * 100, viewportWidth: innerWidth };
})()`;

function assertTouchDot(check, geometry, label) {
  const x = geometry.dot.left + (geometry.dot.right - geometry.dot.left) / 2;
  const y = geometry.dot.top + (geometry.dot.bottom - geometry.dot.top) / 2;
  const expectedX = geometry.rail.left + geometry.percent / 100 * geometry.rail.width;
  const dy = y - (geometry.rail.top + geometry.rail.height / 2);
  const dx = x - expectedX;
  check(Math.abs(dy) <= 2 && Math.abs(dx) <= 2, `${label} painted dot offset from value/rail centre: dx ${dx.toFixed(1)} px, dy ${dy.toFixed(1)} px (dot ${x.toFixed(1)},${y.toFixed(1)}; rail ${geometry.rail.left.toFixed(1)}..${geometry.rail.right.toFixed(1)} at ${(geometry.rail.top + geometry.rail.height / 2).toFixed(1)}; value ${geometry.value}; handle ${JSON.stringify(geometry.handle)}, ::after ${JSON.stringify(geometry.after)})`);
}

function assertTimeClearance(check, geometry, label) {
  const leftGap = geometry.rail.left - geometry.times[0].right;
  const rightGap = geometry.times[1].left - geometry.rail.right;
  check(leftGap >= 6 && rightGap >= 6, `${label} time labels keep 6 px from rail ends (left ${leftGap.toFixed(1)} px, right ${rightGap.toFixed(1)} px)`);
  const dotX = geometry.dot.left + (geometry.dot.right - geometry.dot.left) / 2;
  const dotRadius = (geometry.dot.right - geometry.dot.left) / 2;
  const labelGap = dotX - dotRadius - geometry.times[0].right;
  check(geometry.value !== 0 || labelGap >= 0, `${label} 0% dot clears the 0:00 label (${labelGap.toFixed(1)} px)`);
}

// COVER reads the cover box of the player on screen: its size, and whether a picture is in it.
const COVER = `(() => { const c = document.querySelector('[data-testid="preview"] [data-testid="media-cover"], [data-testid="media-mini"] [data-testid="tag-cover"]'); if (!c) return null; const r = c.getBoundingClientRect(); return { w: Math.round(r.width), h: Math.round(r.height), cover: c.dataset.cover, img: !!c.querySelector('img'), icon: !!c.querySelector('svg') }; })()`;
// SAMPLER records the header at every change of the page while the viewer is open: the title, the cover box, the header's height
// and where the title line sits in it. The window keeps the samples for the check to read.
const SAMPLER = `(() => {
  window.__x3Samples = [];
  const take = () => {
    const v = document.querySelector('[data-testid="preview"] header');
    const wrap = v?.closest('.ant-modal-wrap, .ant-drawer-content') ?? v;
    const c = document.querySelector('[data-testid="preview"] [data-testid="media-cover"]');
    const t = document.querySelector('[data-testid="preview"] .media-art-name bdi');
    // Ignore the viewer's opening animation, then keep sampling so metadata that arrives without another DOM mutation is seen.
    if (!v || !wrap || !c || !t || wrap.getAnimations().length) return;
    const r = c.getBoundingClientRect();
    const hr = v.getBoundingClientRect();
    // The cover's box is the stage's room: its size is what must not move while the tags and the cover arrive.
    window.__x3Samples.push({ title: t.textContent, cover: c.dataset.cover, box: Math.round(r.width) + 'x' + Math.round(r.height), header: Math.round(hr.height), top: Math.round(t.getBoundingClientRect().top - hr.top) });
  };
  window.__x3Watch = new MutationObserver(take);
  window.__x3Timer = setInterval(take, 25);
  window.__x3Watch.observe(document.documentElement, { subtree: true, childList: true, characterData: true, attributes: true });
  return true;
})()`;
// The phone head's bdi names the album or the folder, not the playing file, so it is excluded: the title is the stage's name
// (mp7). At desktop there is no phone head, so this reads exactly as before.
const VIEW_TITLE = `document.querySelector('[data-testid="preview"] header bdi:not([data-testid="media-phone-head"] bdi), [data-testid="preview"] .media-art-name bdi, [data-testid="media-mini"] .media-mini-title bdi')?.textContent ?? null`;


// lineUp checks the viewer's title and artist against the playlist shape at this width: the desktop drawer has a title and artist
// row, while the phone album page keeps its compact, title-only rows and shows the artist in the player line.
async function lineUp(page, check, what, h) {
  if (what.startsWith('phone ')) {
    await until(page, `!!document.querySelector('[data-testid="media-qrow"] .media-qname-line bdi')`, 15000, 'the phone playlist row');
    const m = await page.evaluate(`(() => {
      const line = document.querySelector('[data-testid="media-phone-line"] bdi');
      const artist = document.querySelector('[data-testid="media-artist"]');
      const playlist = document.querySelector('[data-testid="media-queue-table"]');
      return {
        rows: [...(playlist?.querySelectorAll('[data-testid="media-qrow"]') ?? [])].map((row) => ({
          id: row.dataset.id,
          title: row.querySelector('.media-qname-line bdi')?.textContent,
          artist: row.querySelector('.media-row-artist')?.textContent ?? null,
          html: row.outerHTML,
        })),
        phoneLine: line?.textContent ?? null,
        artist: artist?.textContent ?? null,
        playlistHTML: playlist?.outerHTML ?? null,
        tagCoverCount: playlist?.querySelectorAll('[data-testid="tag-cover"]').length ?? 0,
        resources: performance.getEntriesByType('resource').map((e) => e.name).filter((name) =>
          name.includes('/api/v1/media/tags') || name.includes('/api/v1/folders/') || name.includes('/api/v1/nodes/') && name.includes('/album-cover')),
      };
    })()`);
    const rowIDs = m.rows.map((row) => row.id).filter(Boolean);
    const tags = rowIDs.length > 0
      ? (await h.api(h.base, 'GET', `/api/v1/media/tags?ids=${rowIDs.map(encodeURIComponent).join(',')}`, h.accountKey)).items ?? {}
      : {};
    m.getTagsByRowId = tags;
    const rowSummary = m.rows.map(({ id, title, artist }) => ({ id, title: stripBidi(title), artist: stripBidi(artist) }));
    const checkPhone = (ok, message) => {
      if (!ok) console.log(`phone playlist DOM ${what} ${q(m)}`);
      check(ok, message);
    };
    checkPhone(m.rows.some((row) => stripBidi(row.title) === HEBREW_TITLE), `${what}: the phone playlist row shows the tagged title (${q(rowSummary)})`);
    checkPhone(stripBidi(m.phoneLine)?.includes('Artist One') && stripBidi(m.phoneLine).includes(HEBREW_TITLE), `${what}: the phone player line shows the artist and title (${q(m.phoneLine)})`);
    checkPhone(stripBidi(m.artist) === 'Artist One - Album X', `${what}: the artist and album remain under the cover (${q(m.artist)})`);
    return;
  }
  await until(page, `!!document.querySelector('[data-testid="media-row"] .media-row-artist')`, 15000, 'the playlist artist');
  const m = await page.evaluate(`(() => {
    const rtl = document.documentElement.dir === 'rtl';
    const mini = !!document.querySelector('[data-testid="media-mini"]');
    const t = document.querySelector(mini ? '.media-mini-title bdi' : '[data-testid="preview"] header bdi:not([data-testid="media-phone-head"] bdi), [data-testid="preview"] .media-art-name bdi').getBoundingClientRect();
    const a = document.querySelector(mini ? '.media-mini-artist bdi' : '[data-testid="media-artist"]').getBoundingClientRect();
    const row = [...document.querySelectorAll(mini ? '.media-mini-drawer [data-testid="media-row"]' : '[data-testid="media-row"]')].find((x) => x.querySelector('.media-row-artist'));
    const rt = row.querySelector('.media-title bdi').getBoundingClientRect();
    const ra = row.querySelector('.media-row-artist').getBoundingClientRect();
    // The viewer centers both lines under the cover; in the bar, both begin at the same side of the name column.
    const lineUp = mini ? t.left - a.left : (t.left + t.right - a.left - a.right) / 2;
    return { rtl, apart: Math.round(lineUp), gap: Math.round(rtl ? rt.left - ra.right : ra.left - rt.right), titleCut: row.querySelector('.media-title bdi').scrollWidth > row.querySelector('.media-title bdi').clientWidth };
  })()`);
  check(m.apart === 0, `${what}: the title and the artist start at the same edge (${q(m)})`);
  check(m.gap >= 6, `${what}: the row's title and artist have a gap (${q(m)})`);
  check(!m.titleCut, `${what}: the artist gives way before a short title is cut (${q(m)})`);
}

// rowFit checks the playlist rows at this width. The playing row keeps its state mark and its More button inside the row and
// apart from each other, so neither is clipped at an edge. The long row's title keeps at least MIN_TITLE px of room, so a long
// artist does not squeeze it to a few letters; a cut title ends in an ellipsis; and the whole title and artist are in their
// title attributes, so the cut is not the only way to read them.
const MIN_TITLE = 96;
const MIN_MARK_GAP = 8;
const MIN_ARTIST = 60;
// The failures are collected in fits and reported once the matrix is done, so one run shows every size's measures.
const fits = [];
async function rowFit(page, what, check) {
  const rowScope = await page.evaluate(`document.querySelector('[data-testid="media-mini"]') ? '.media-mini-drawer' : document.querySelector('[data-testid="media-phone-head"]') ? '[data-testid="media-screen"]' : '[data-testid="media-screen"]'`);
  if (await page.evaluate(`!!document.querySelector('[data-testid="media-phone-head"]')`)) {
    await until(page, `document.querySelectorAll('[data-testid="media-qrow"]').length >= 3`, 15000, 'phone queue rows');
    const phoneFit = await page.evaluate(`(() => {
      const stripBidi = ${STRIP_BIDI_JS};
      const rows = [...document.querySelectorAll('[data-testid="media-qrow"]')];
      const titles = rows.map((row) => row.querySelector('.media-qname-line bdi')).filter(Boolean);
      return {
        rowsFit: rows.every((row) => row.getBoundingClientRect().height <= 56.5 && !row.querySelector('[data-testid="tag-cover"]')),
        titles: titles.map((title) => ({
          cut: title.scrollWidth > title.clientWidth,
          ellipsis: getComputedStyle(title).textOverflow === 'ellipsis',
          full: stripBidi(title.title) === stripBidi(title.textContent),
        })),
      };
    })()`);
    check(phoneFit.rowsFit, `${what}: phone rows fit within 56 px and have no cover`);
    check(phoneFit.titles.length > 0 && phoneFit.titles.every((title) => !title.cut || title.ellipsis), `${what}: every cut phone title ends in an ellipsis`);
    check(phoneFit.titles.every((title) => title.full), `${what}: every phone title remains available in its title attribute`);
    return;
  }
  await until(page, `!!document.querySelector(${q(rowScope + ' [data-testid="media-row"] .media-title[title="zz-long.mp3"]')})`, 15000, 'the long row in the playlist');
  await until(page, `!!document.querySelector(${q(rowScope + ' [data-testid="media-row"] .media-title[title="tag24.mp3"]')})`, 15000, 'the Hebrew row in the playlist');
  const m = await page.evaluate(`(() => {
    const stripBidi = ${STRIP_BIDI_JS};
    const inside = (el, row) => { const a = el.getBoundingClientRect(), b = row.getBoundingClientRect(); return a.left >= b.left - 0.5 && a.right <= b.right + 0.5; };
    const apart = (a, b) => { const x = a.getBoundingClientRect(), y = b.getBoundingClientRect(); return x.right <= y.left + 0.5 || y.right <= x.left + 0.5; };
    const root = document.querySelector(${q(rowScope)});
    const rowNamed = (name) => [...root.querySelectorAll('[data-testid="media-row"]')].find((r) => r.querySelector('.media-title')?.title === name);
    const on = root.querySelector('[data-testid="media-row"][aria-current="true"]');
    const state = on.querySelector('.media-state');
    const menu = on.querySelector('.media-row-buttons .ant-btn');
    const long = rowNamed('zz-long.mp3');
    const short = rowNamed('tag24.mp3');
    const lt = long.querySelector('.media-title bdi');
    const la = long.querySelector('.media-row-artist');
    const st = short.querySelector('.media-title bdi');
    // The painted text of the label and of the short title, not only their boxes: a clipped glyph is outside its box's text.
    const painted = (el) => { const rg = document.createRange(); rg.selectNodeContents(el); return rg.getBoundingClientRect(); };
    const lab = painted(state);
    const shortNatural = painted(st).width;
    return {
      rowW: Math.round(on.getBoundingClientRect().width),
      stateIn: inside(state, on),
      labelTextIn: lab.left >= on.getBoundingClientRect().left - 0.5 && lab.right <= on.getBoundingClientRect().right + 0.5,
      menuIn: inside(menu, on),
      apart: apart(state, menu),
      markGap: Math.round(Math.min(Math.abs(menu.getBoundingClientRect().left - state.getBoundingClientRect().right), Math.abs(state.getBoundingClientRect().left - menu.getBoundingClientRect().right))),
      labelW: Math.round(lab.width),
      longTitleBox: Math.round(lt.getBoundingClientRect().width),
      longCut: lt.scrollWidth > lt.clientWidth,
      longEllipsis: getComputedStyle(lt).textOverflow === 'ellipsis',
      titleFull: stripBidi(lt.title) === stripBidi(lt.textContent),
      artistFull: la !== null && stripBidi(la.title) === stripBidi(la.textContent),
      shortTitleBox: Math.round(st.getBoundingClientRect().width),
      shortNatural: Math.round(shortNatural),
      artistBox: Math.round(on.querySelector('.media-row-artist')?.getBoundingClientRect().width ?? 0),
      artistNatural: Math.round(on.querySelector('.media-row-artist') ? painted(on.querySelector('.media-row-artist')).width : 0),
    };
  })()`);
  console.log(`fit ${what} ${q(m)}`);
  const fail = (ok, msg) => {
    if (!ok) fits.push(`${what}: ${msg} (${q(m)})`);
  };
  fail(m.stateIn && m.labelTextIn && m.menuIn && m.apart, "the playing row's mark, its text and More button are inside the row and apart");
  fail(m.markGap >= MIN_MARK_GAP, `the playing mark keeps ${MIN_MARK_GAP} px from the More button`);
  fail(m.longTitleBox >= MIN_TITLE, `a long artist leaves the long title at least ${MIN_TITLE} px`);
  fail(!m.longCut || m.longEllipsis, 'a cut long title ends in an ellipsis');
  fail(m.titleFull && m.artistFull, 'the whole title and artist are in their title attributes');
  fail(m.shortTitleBox >= Math.min(m.shortNatural, MIN_TITLE), 'a short title keeps its whole width while its row has room');
  fail(m.artistBox >= Math.min(m.artistNatural, MIN_ARTIST), `the playing row's artist keeps ${MIN_ARTIST} px (or its whole width)`);
}

// holdPlaying makes the file on screen repeat: the fixture is one second long, and the playlist would otherwise move on from it.
async function holdPlaying(page) {
  await until(page, `(() => { const v = document.querySelector('[data-testid="media-screen"] audio, body > div[style*="display: none"] audio'); if (!v) return false; v.loop = true; return true; })()`, 15000, 'the audio element');
}

// x3Checks runs the checks. h is the shared run's helpers (api, rawPut, check, signIn, signOut); base and accountKey as in run.mjs.
export async function x3Checks(h, { page, base, accountKey, accountID, memberID, adminKey, admin }) {
  const { api, rawPut, check } = h;
  const signIn = (who) => h.signIn(page, who);
  const signOut = () => h.signOut(page);
  // The page's errors before x3: the ones x3 adds are checked, and cleared, at its end.
  const errorsBefore = page.errors.length;
  const kept = await page.evaluate(`(() => ({ lang: localStorage.getItem('selfcloud.lang'), theme: localStorage.getItem('selfcloud.theme'), files: localStorage.getItem('selfcloud.files') }))()`);
  // A folder of its own for the run's member (write): the Hebrew tagged song, an untagged track, and a corrupt file.
  const shared = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'X3 music' })).id;
  await api(base, 'PUT', `/api/v1/accounts/${accountID}/folders/${shared}/grants/${memberID}`, accountKey, { level: 'write' });
  await api(base, 'POST', `/api/v1/folders/${shared}/directories`, accountKey, { path: '/songs', parents: false });
  const put = (name, bytes, type) =>
    rawPut(base, `/api/v1/folders/${shared}/files?path=${encodeURIComponent(`/songs/${name}`)}`, accountKey, bytes, type);
  await put('tag24.mp3', await readFile(join(media, 'tag24.mp3')), 'audio/mpeg');
  await put('online.mp3', taggedWithoutPicture(await readFile(join(media, 'tag24.mp3'))), 'audio/mpeg');
  await put('plain.ogg', await readFile(join(media, 'tone.ogg')), 'audio/ogg');
  await put('broken.flac', Buffer.from('fLaC\x80\x00\x00\x10' + '\x00'.repeat(16) + 'not audio'), 'audio/flac');
  // A long title and a long artist: the name sorts last, so the other rows keep their places in the playlist.
  await put('zz-long.mp3', await readFile(join(media, 'zz-long.mp3')), 'audio/mpeg');
  const children = (await api(base, 'GET', `/api/v1/folders/${shared}/children?path=%2F`, accountKey)).items;
  const dirID = children.find((n) => n.name === 'songs')?.id;
  const songsURL = `${base}/files/${shared}/${dirID}`;

  await signOut();
  try {
    await step('the member signs in', async () => {
      await signIn(MEMBER);
    });

    await step('the Hebrew title and artist show in the player, with dir="auto", and nothing moves while they arrive', async () => {
      await setPrefs(page, songsURL + '?lang=en', 'en', 'light');
      // Audio at phone width still opens the viewer, which is where the large cover and playlist layout are checked.
      await setPhone(page, true);
      await openFolder(page, songsURL + '?lang=en', 'tag24.mp3');
      // The sampler reads the header at every change of the page, from the moment the viewer opens, so the state before the tags
      // is measured too.
      await page.evaluate(SAMPLER);
      await dblClick(page, await rowPoint(page, 'tag24.mp3'));
      await holdPlaying(page);
      await until(page, `${stripBidiExpr(VIEW_TITLE)} === ${q(HEBREW_TITLE)}`, 20000, 'the Hebrew title in the player');
      await until(page, `!!document.querySelector('[data-testid="preview"] [data-testid="media-cover"][data-cover="yes"] img')`, 25000, 'the cover picture');
      await sleep(300);
      const samples = await page.evaluate(`(() => { window.__x3Watch.disconnect(); clearInterval(window.__x3Timer); return window.__x3Samples; })()`);
      const distinct = (k) => [...new Set(samples.map((s) => s[k]))];
      const titles = distinct('title');
      const covers = distinct('cover');
      // The listing already carries the tags read at upload, so the name-first state no longer happens.
      const titled = samples.length > 0 && samples.every((s) => {
        const title = stripBidi(s.title);
        return title !== '' && (title === 'tag24.mp3' || title === HEBREW_TITLE);
      });
      check(titled && samples[0].cover === 'no' && samples.at(-1).cover === 'yes', `the player shows a title from its first frame and the icon before the cover (${samples.length} samples, titles ${q(titles)}, covers ${q(covers)})`);
      check(distinct('title').some((title) => stripBidi(title) === HEBREW_TITLE) && samples.at(-1).cover === 'yes', `the title and the cover arrive (covers ${q(distinct('cover'))})`);
      // The box and the title line are measured in whole pixels, and each is one size and one top for every sample: the cover
      // box does not move when the text arrives, and the name's line keeps its height (x6 restored its fixed line height).
      const dims = samples.map((s) => s.box.split('x').map(Number));
      check(dims.every((d) => d[0] > 0 && d[1] > 0) && distinct('box').length === 1, `the cover box keeps its size throughout (${q(distinct('box'))})`);
      check(distinct('header').length === 1, `the header keeps its height throughout (${q(distinct('header'))})`);
      check(distinct('top').length === 1, `the title line does not move in the header (${q(distinct('top'))})`);
      const dirAuto = await page.evaluate(`document.querySelector('[data-testid="preview"] header bdi:not([data-testid="media-phone-head"] bdi), [data-testid="preview"] .media-art-name bdi')?.getAttribute('dir')`);
      check(dirAuto === 'auto', 'the title is set with dir="auto"');
      const artist = await page.evaluate(`(() => { const a = document.querySelector('[data-testid="media-artist"]'); return a ? { text: a.textContent, dir: a.getAttribute('dir') } : null; })()`);
      check(stripBidi(artist?.text) === 'Artist One - Album X' && artist?.dir === 'auto', `the artist and the album show under the title with dir="auto" (${q(artist)})`);
      // The phone queue is the album page's numbered table: it has one title line per row and no cover or separate artist line.
      const row = await page.evaluate(`(() => { const r = [...document.querySelectorAll('[data-testid="media-qrow"]')].find((x) => x.querySelector('.media-qname-line bdi')?.textContent === ${q(HEBREW_TITLE)}); return r ? { title: r.querySelector('.media-qname-line bdi')?.textContent, artist: r.querySelector('.media-row-artist')?.textContent ?? null } : null; })()`);
      check(row?.title === HEBREW_TITLE && row?.artist === null, `the phone playlist row shows the title on one line (${q(row)})`);
      await rowFit(page, 'the phone album queue', check);
      const plainRow = await page.evaluate(`(() => { const r = [...document.querySelectorAll('[data-testid="media-qrow"]')].find((x) => x.querySelector('.media-qname bdi')?.title === 'plain.ogg'); return r ? { title: r.querySelector('.media-qname bdi')?.textContent, artist: r.querySelector('.media-row-artist')?.textContent ?? null } : null; })()`);
      check(plainRow?.title === 'plain.ogg' && plainRow?.artist === null, `a phone queue row without tags shows its file name (${q(plainRow)})`);
      await until(page, `navigator.mediaSession?.metadata?.title === ${q(HEBREW_TITLE)} && navigator.mediaSession.metadata.artwork.length === 1`, 10000, 'the Media Session with the cover');
      const lock = await page.evaluate(`(() => { const m = navigator.mediaSession?.metadata; return m ? { title: m.title, artist: m.artist, album: m.album, art: m.artwork.length } : null; })()`);
      check(stripBidi(lock?.title) === HEBREW_TITLE && stripBidi(lock?.artist) === 'Artist One' && stripBidi(lock?.album) === 'Album X' && lock?.art === 1, `the Media Session has the title, artist, album and cover (${q(lock)})`);
      await setPhone(page, true);
      await lineUp(page, check, 'phone tag24.mp3', { api, base, accountKey });
      await rowFit(page, 'phone tag24.mp3', check);
      await setPhone(page, false);
    });

    await step('a tagged file with no embedded or folder art shows the online cover', async () => {
      await api(base, 'PATCH', '/api/v1/settings', adminKey, { set: { 'album_covers.enabled': true } });
      await page.goto(base + '/');
      await until(page, `!!document.querySelector('[data-testid="account-menu"]')`, 15000, 'the shell and its refreshed /api/v1/info');
      await openFolder(page, songsURL + '?lang=en', 'online.mp3');
      const coversBefore = await page.evaluate(`performance.getEntriesByType('resource').filter((e) => e.name.includes('/album-cover')).length`);
      await dblClick(page, await rowPoint(page, 'online.mp3'));
      await holdPlaying(page);
      await until(page, `performance.getEntriesByType('resource').filter((e) => e.name.includes('/album-cover')).length > ${coversBefore}`, 30000, 'the online album-cover request');
      await until(page, `document.querySelector('[data-testid="media-mini"] [data-testid="tag-cover"]')?.dataset.cover === 'yes'`, 30000, 'the online cover in the desktop bar');
      const cover = await page.evaluate(`(() => { const c = document.querySelector('[data-testid="media-mini"] [data-testid="tag-cover"]'); return { image: !!c?.querySelector('img'), width: Math.round(c?.getBoundingClientRect().width ?? 0) }; })()`);
      check(cover.image && cover.width === 48, `the bottom bar shows the online cover in its 48 px cover box (${q(cover)})`);
      await openDrawer(page);
      const taggedRow = await page.evaluate(`(() => { const r = [...document.querySelectorAll('.media-mini-drawer [data-testid="media-row"]')].find((x) => x.querySelector('button.media-title')?.title === 'tag24.mp3'); return r ? { title: r.querySelector('button.media-title bdi')?.textContent, artist: r.querySelector('.media-row-artist')?.textContent, cover: r.querySelector('[data-testid="tag-cover"]')?.dataset.cover, image: !!r.querySelector('[data-testid="tag-cover"] img') } : null; })()`);
      check(stripBidi(taggedRow?.title) === HEBREW_TITLE && stripBidi(taggedRow?.artist) === 'Artist One' && taggedRow?.cover === 'yes' && taggedRow?.image, `the bar queue keeps the tagged title, artist and cover (${q(taggedRow)})`);
      const plainRow = await page.evaluate(`(() => { const r = [...document.querySelectorAll('.media-mini-drawer [data-testid="media-row"]')].find((x) => x.querySelector('button.media-title')?.title === 'plain.ogg'); return r ? { title: r.querySelector('button.media-title bdi')?.textContent, cover: r.querySelector('[data-testid="tag-cover"]')?.dataset.cover, icon: !!r.querySelector('[data-testid="tag-cover"] svg') } : null; })()`);
      check(stripBidi(plainRow?.title) === 'plain.ogg' && plainRow?.cover === 'no' && plainRow?.icon, `the bar queue keeps the untagged name and plain icon (${q(plainRow)})`);
      await openDrawer(page);
    });

    await step('the phone mini player keeps the title and the cover after the viewer closes', async () => {
      await setPhone(page, true);
      await page.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 1, mobile: true });
      await openFolder(page, songsURL + '?lang=en', 'online.mp3');
      await tap(page, await rowPoint(page, 'online.mp3'));
      await until(page, `!!document.querySelector('[data-testid="preview"]')`, 15000, 'the phone viewer for the online-cover track');
      await holdPlaying(page);
      await until(page, `${stripBidiExpr(VIEW_TITLE)} === ${q(HEBREW_TITLE)}`, 20000, 'the title in the phone viewer');
      await until(page, `document.querySelector('[data-testid="preview"] [data-testid="media-cover"]')?.dataset.source === 'online'`, 30000, 'the online cover in the phone viewer');
      await page.evaluate(`document.querySelector('[data-testid="preview"] header button').click()`);
      await until(page, `!!document.querySelector('[data-testid="media-mini"] .media-mini-name')`, 10000, 'the mini player');
      await until(page, `${stripBidiExpr("document.querySelector('[data-testid=\"media-mini\"] .media-mini-name bdi')?.textContent")} === ${q(HEBREW_TITLE)}`, 10000, 'the title in the mini player');
      await until(page, `${stripBidiExpr("document.querySelector('[data-testid=\"media-mini\"] .media-mini-artist')?.textContent")} === 'Artist One - Album X'`, 10000, 'the artist and the album in the mini player');
      const artist = await page.evaluate(`document.querySelector('[data-testid="media-mini"] .media-mini-artist')?.textContent ?? null`);
      check(stripBidi(artist) === 'Artist One - Album X', `the mini player shows the artist and the album (${artist})`);
      await until(page, `!!document.querySelector('[data-testid="media-mini"] [data-testid="tag-cover"]')`, 10000, 'the mini cover');
      await page.evaluate(`[...document.querySelectorAll('.media-mini .media-mini-btn')].pop().click()`);
      await setPhone(page, false);
      // Leave the app before covers go off: a row that the resize mounts after the switch would ask for its cover and
      // be answered 404, an error on the page.
      await page.goto('about:blank');
      await api(base, 'PATCH', '/api/v1/settings', adminKey, { set: { 'album_covers.enabled': false } });
      await page.goto(base + '/');
      await until(page, `!!document.querySelector('[data-testid="account-menu"]')`, 15000, 'the shell and its refreshed /api/v1/info after disabling album covers');
    });

    await step('an untagged file shows its name and a plain icon', async () => {
      await openFolder(page, songsURL + '?lang=en', 'plain.ogg');
      await dblClick(page, await rowPoint(page, 'plain.ogg'));
      await until(page, `${stripBidiExpr(VIEW_TITLE)} === 'plain.ogg'`, 15000, 'the file name for an untagged file');
      await until(page, `document.querySelector('[data-testid="media-mini"] [data-testid="tag-cover"]')?.dataset.cover === 'no'`, 15000, 'no cover');
      const box = await page.evaluate(COVER);
      check(box.icon && !box.img && box.w === 48 && box.h === 48, `an untagged desktop track has its 48 px bar icon (${JSON.stringify(box)})`);
      check(await page.evaluate(`!document.querySelector('[data-testid="preview"]')`), 'desktop audio remains in the bar');
      await openDrawer(page);
      const closeHit = await page.evaluate(`(() => { const b = document.querySelector('.media-mini-drawer .ant-drawer-close'); const r = b?.getBoundingClientRect(); const root = document.querySelector('.media-mini-drawer-root'); const wrapper = document.querySelector('.media-mini-drawer-root .ant-drawer-content-wrapper'); const rect = (e) => { const x = e?.getBoundingClientRect(); return x ? { left: x.left, top: x.top, right: x.right, bottom: x.bottom, width: x.width, height: x.height } : null; }; const x = r ? r.left + r.width / 2 : -1, y = r ? r.top + r.height / 2 : -1; const hit = r ? document.elementFromPoint(x, y) : null; return { same: !!b && hit === b, hitTag: hit?.tagName, hitClass: typeof hit?.className === 'string' ? hit.className : '', x, y, width: innerWidth, height: innerHeight, docWidth: document.documentElement.scrollWidth, button: rect(b), root: rect(root), rootClass: root?.className, wrapper: rect(wrapper), wrapperClass: wrapper?.className, wrapperTransform: wrapper ? getComputedStyle(wrapper).transform : null }; })()`);
      check(closeHit.same, `the bar drawer close button is the element at its centre and can be clicked (${q(closeHit)})`);
      const last = await page.evaluate(`(() => { const rows = [...document.querySelectorAll('.media-mini-drawer [data-testid="media-row"]')]; const r = rows.at(-1); const b = r?.querySelector('button.media-title'); if (!b) return null; b.scrollIntoView({ block: 'center' }); const x = b.getBoundingClientRect(); return { x: x.left + x.width / 2, y: x.top + x.height / 2, title: b.title }; })()`);
      if (!last) throw new Error('the bar queue has no last playable row');
      await rowFit(page, 'the desktop bar queue', check);
      await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: last.x, y: last.y, button: 'left', buttons: 1, clickCount: 1 });
      await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: last.x, y: last.y, button: 'left', buttons: 0, clickCount: 1 });
      await until(page, `document.querySelector('.media-mini-drawer [data-testid="media-row"][aria-current="true"] .media-title')?.title === ${q(last.title)}`, 10000, 'the last queue row to play');
      check(true, `the last queue row scrolls into view and plays (${last.title})`);
      await page.evaluate(`[...document.querySelectorAll('.media-mini .media-mini-btn')].find((b) => b.getAttribute('aria-label') === 'Now playing')?.click()`);
      await page.evaluate(`document.querySelector('[data-testid="media-mini"] [aria-label="Stop and close"]')?.click()`);
    });

    await step('a corrupt file never blocks playback: the player moves on and plays the next file', async () => {
      await openFolder(page, songsURL + '?lang=en', 'broken.flac');
      await dblClick(page, await rowPoint(page, 'broken.flac'));
      // The playlist skips a file that cannot play, and the next one is plain.ogg, sorted after it.
      await until(page, `${stripBidiExpr(VIEW_TITLE)} === 'plain.ogg'`, 20000, 'the next file after the corrupt one');
      await until(page, `(() => { const v = document.querySelector('[data-testid="media-screen"] audio, body > div[style*="display: none"] audio'); return !!v && v.readyState >= 2 && !v.paused && v.currentTime > 0.2; })()`, 20000, 'the next file plays');
      check(true, 'a corrupt file does not stop the player: the next file plays');
      await openDrawer(page);
      const none = await page.evaluate(`(() => { const r = [...document.querySelectorAll('.media-mini-drawer [data-testid="media-row"]')].find((x) => x.querySelector('.media-title')?.title === 'broken.flac'); return r ? { title: r.querySelector('.media-title bdi')?.textContent, cover: r.querySelector('[data-testid="tag-cover"]')?.dataset.cover } : null; })()`);
      check(none?.title === 'broken.flac' && none?.cover === 'no', `the corrupt file's row keeps its name and the icon (${q(none)})`);
      await page.evaluate(`document.querySelector('[data-testid="media-mini"] [aria-label="Stop and close"]')?.click()`);
    });

    let desktopTimeGeometry;
    // The screenshot matrix (SELFCLOUD_X3_SHOTS set): the player and the mini bar on the desktop and the phone, in English and
    // Hebrew, light and dark. The URL carries ?lang= because the owner's account locale outranks the saved choice.
    if (shots) {
      await step('the screenshot matrix: desktop and phone, light and dark, English and Hebrew', async () => {
        for (const [lang, theme] of [['en', 'light'], ['en', 'dark'], ['he', 'light'], ['he', 'dark']]) {
          const tag = `${lang}-${theme}`;
          const u = songsURL + `?lang=${lang}`;
          await page.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
          await setPrefs(page, base + '/', lang, theme);
          await openFolder(page, u, 'online.mp3');
          await dblClick(page, await rowPoint(page, 'online.mp3'));
          await holdPlaying(page);
          await until(page, `${stripBidiExpr(VIEW_TITLE)} === ${q(HEBREW_TITLE)}`, 20000, 'the Hebrew title');
          await until(page, `!!document.querySelector('[data-testid="media-mini"] [data-testid="tag-cover"][data-cover="yes"] img')`, 25000, 'the cover in the desktop bar');
          await shot(page, `desktop-${tag}`);
          if (tag === 'en-light' || tag === 'he-dark') {
            await page.send('Emulation.setDeviceMetricsOverride', { width: 800, height: 900, deviceScaleFactor: 1, mobile: false });
            await shot(page, `desktop-800-${tag}`);
            await page.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
          }
          if (tag === 'en-light') {
            await page.evaluate(`(() => { const m = document.querySelector('audio'); if (m) { m.pause(); m.currentTime = 0; } })()`);
            await until(page, `document.querySelector('.media-mini-seek .ant-slider-handle')?.getAttribute('aria-valuenow') === '0'`, 5000, 'the desktop seek at zero');
            desktopTimeGeometry = await page.evaluate(BAR_GEOMETRY);
            await page.evaluate(`document.querySelector('audio')?.play()`);
          }
          if (tag === 'en-light') {
            await page.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 1300, deviceScaleFactor: 1, mobile: false });
            await shot(page, 'desktop-1440x1300-en-light');
            await page.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
          }
          await openDrawer(page);
          await rowFit(page, `desktop ${tag}`, check);
          await lineUp(page, check, `desktop ${tag}`);
          if (tag === 'en-light' || tag === 'he-dark') await shot(page, `desktop-${tag}-drawer`);
          await shot(page, `mini-desktop-${tag}`);
          await page.evaluate(`[...document.querySelectorAll('.media-mini .media-mini-btn')].pop().click()`);
          await setPhone(page, true);
          await page.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 1, mobile: true });
          await openFolder(page, u, 'tag24.mp3');
          await tap(page, await rowPoint(page, 'tag24.mp3'));
          await until(page, `!!document.querySelector('[data-testid="preview"]')`, 15000, 'the phone viewer');
          await holdPlaying(page);
          await until(page, `${stripBidiExpr(VIEW_TITLE)} === ${q(HEBREW_TITLE)}`, 20000, 'the Hebrew title on the phone');
          await sleep(500);
          if (tag === 'en-light' || tag === 'he-dark') await shot(page, `phone-${tag}`);
          await shot(page, `player-phone-${tag}`);
          await page.evaluate(`document.querySelector('[data-testid="preview"] header button').click()`);
          await until(page, `!!document.querySelector('[data-testid="media-mini"]')`, 10000, 'the phone mini player');
          await sleep(300);
          await shot(page, `mini-phone-${tag}`);
          await page.evaluate(`[...document.querySelectorAll('.media-mini .media-mini-btn')].pop().click()`);
          await setPhone(page, false);
        }
        await setPrefs(page, songsURL + '?lang=en', 'en', 'light');
        await page.send('Emulation.setDeviceMetricsOverride', { width: 1024, height: 768, deviceScaleFactor: 1, mobile: false });
        await page.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 1 });
        await openFolder(page, songsURL + '?lang=en', 'tag24.mp3');
        await dblClick(page, await rowPoint(page, 'tag24.mp3'));
        await holdPlaying(page);
        await until(page, `${stripBidiExpr(VIEW_TITLE)} === ${q(HEBREW_TITLE)}`, 20000, 'the tagged title on the touch desktop');
        await until(page, `!!document.querySelector('[data-testid="media-mini"] [data-testid="tag-cover"][data-cover="yes"] img')`, 25000, 'the cover on the touch desktop');
        await shot(page, 'desktop-1024-touch-en-light');
        await setPrefs(page, songsURL + '?lang=he', 'he', 'dark');
        await openFolder(page, songsURL + '?lang=he', 'tag24.mp3');
        await dblClick(page, await rowPoint(page, 'tag24.mp3'));
        await holdPlaying(page);
        await until(page, `${stripBidiExpr(VIEW_TITLE)} === ${q(HEBREW_TITLE)}`, 20000, 'the Hebrew title on the Hebrew touch desktop');
        await until(page, `!!document.querySelector('[data-testid="media-mini"] [data-testid="tag-cover"][data-cover="yes"] img')`, 25000, 'the cover on the Hebrew touch desktop');
        await shot(page, 'desktop-1024-touch-he-dark');
        await page.evaluate(`[...document.querySelectorAll('.media-mini .media-mini-btn')].pop().click()`);
        await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
        await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
        check(fits.length === 0, `the playlist rows fit: ${fits.join(' | ')}`);
        await setPrefs(page, base + '/?lang=en', 'en', 'light');
        await signOut();
        await signIn(admin);
        const settingsURL = base + '/admin/settings?lang=en';
        await setPrefs(page, settingsURL, 'en', 'light');
        await until(page, `!!document.querySelector('[data-setting="album_covers.enabled"]')`, 20000, 'the album cover switch');
        await page.evaluate(`(() => {
          const section = document.querySelector('#settings-outside');
          const title = section?.querySelector('h2')?.textContent.trim();
          const entry = [...document.querySelectorAll('nav button')].find((button) => button.textContent.trim() === title);
          if (!entry) throw new Error('the Outside services section entry is missing');
          entry.click();
          const row = document.querySelector('[data-setting="album_covers.enabled"]');
          if (!row) throw new Error('the album cover setting is missing');
          row.scrollIntoView({ block: 'center' });
        })()`);
        await until(page, `(() => { const r = document.querySelector('[data-setting="album_covers.enabled"]')?.getBoundingClientRect(); return !!r && r.top >= 0 && r.bottom <= innerHeight; })()`, 10000, 'the album cover setting row in view');
        await shot(page, 'settings-album-covers-en-light');
        const hebrewSettingsURL = base + '/admin/settings?lang=he';
        await setPrefs(page, hebrewSettingsURL, 'he', 'dark');
        await until(page, `!!document.querySelector('[data-setting="album_covers.enabled"]')`, 20000, 'the album cover switch in Hebrew');
        await page.evaluate(`(() => {
          const section = document.querySelector('#settings-outside');
          const title = section?.querySelector('h2')?.textContent.trim();
          const entry = [...document.querySelectorAll('nav button')].find((button) => button.textContent.trim() === title);
          if (!entry) throw new Error('the Outside services section entry is missing');
          entry.click();
          const row = document.querySelector('[data-setting="album_covers.enabled"]');
          if (!row) throw new Error('the album cover setting is missing');
          row.scrollIntoView({ block: 'center' });
        })()`);
        await until(page, `(() => { const r = document.querySelector('[data-setting="album_covers.enabled"]')?.getBoundingClientRect(); return !!r && r.top >= 0 && r.bottom <= innerHeight; })()`, 10000, 'the album cover setting row in view');
        await shot(page, 'settings-album-covers-he-dark');
        await setPrefs(page, settingsURL, 'en', 'light');
        await signOut();
        await signIn(MEMBER);
      });
    }
    await step('the mini-player dot follows the seek value on touch, and time labels clear the rail', async () => {
      await setPrefs(page, songsURL + '?lang=en', 'en', 'light');
      await page.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
      await openFolder(page, songsURL + '?lang=en', 'tag24.mp3');
      await dblClick(page, await rowPoint(page, 'tag24.mp3'));
      await holdPlaying(page);
      await until(page, `${stripBidiExpr(VIEW_TITLE)} === ${q(HEBREW_TITLE)}`, 20000, 'the tagged title on desktop');
      await page.evaluate(`(() => { const m = document.querySelector('audio'); if (m) { m.pause(); m.currentTime = 0; } })()`);
      await until(page, `document.querySelector('.media-mini-seek .ant-slider-handle')?.getAttribute('aria-valuenow') === '0'`, 5000, 'the desktop seek at zero');
      await page.evaluate(`document.querySelector('.media-mini-seek .ant-slider-handle')?.focus()`);
      await sleep(300);
      desktopTimeGeometry = await page.evaluate(BAR_GEOMETRY);
      await page.send('Emulation.setDeviceMetricsOverride', { width: 1024, height: 768, deviceScaleFactor: 1, mobile: false });
      await page.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 1 });
      await page.evaluate(`(() => { const m = document.querySelector('audio'); if (m) { m.pause(); m.currentTime = 0; } })()`);
      await until(page, `document.querySelector('.media-mini-seek .ant-slider-handle')?.getAttribute('aria-valuenow') === '0'`, 5000, 'the touch seek at zero');
      await page.evaluate(`document.querySelector('.media-mini-seek .ant-slider-handle')?.focus()`);
      const seekPoint = await page.evaluate(`(() => { const r = document.querySelector('.media-mini-seek .ant-slider-handle').getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
      await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: seekPoint.x, y: seekPoint.y });
      await sleep(300);
      const touchGeometry = await page.evaluate(BAR_GEOMETRY);
      assertTouchDot(check, touchGeometry, '1024 px touch seek');
      const volumeGeometry = await page.evaluate(VOLUME_GEOMETRY);
      assertTouchDot(check, volumeGeometry, '1024 px touch volume');
      check(volumeGeometry.slider.bottom <= volumeGeometry.bar.bottom - 8 && volumeGeometry.slider.right <= volumeGeometry.viewportWidth - 8, `the stacked touch volume slider stays inside the bar and 8 px from the viewport edge (bar ${volumeGeometry.bar.bottom}, slider ${volumeGeometry.slider.right},${volumeGeometry.slider.bottom})`);
      assertTimeClearance(check, desktopTimeGeometry, 'desktop 0:00');
      await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
      await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
    });
  } finally {
    await setPhone(page, false);
    const restore = [['selfcloud.lang', kept.lang], ['selfcloud.theme', kept.theme], ['selfcloud.files', kept.files]];
    await page.evaluate(`(() => { for (const [k, v] of ${q(restore)}) { if (v === null) localStorage.removeItem(k); else localStorage.setItem(k, v); } return true; })()`);
  }
  await page.goto(base + '/');
  await until(page, `!!document.querySelector('[data-testid="account-menu"]') || location.pathname === '/login'`, 15000, 'the shell after the phone size');
  await signOut();
  await signIn(MEMBER);
  const own = page.errors.splice(errorsBefore);
  check(own.length === 0, `x3 leaves no console errors or policy violations on the page (${own.join(' | ') || 'none'})`);
  console.log('x3 checks passed');
}

