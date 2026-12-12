// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice sr1: the desktop sidebar's edge is dragged to widen it, the width is kept for the person in this browser, a double click
// puts it back to 264 and forgets it, and the arrow keys move it (the arrow toward the content widens, so Hebrew mirrors them).
// A folder whose name is wider than the sidebar scrolls the sidebar's middle sideways: the whole name shows, and the current
// row's fill reaches the end of the scrolled row in both directions. Dragging the middle's own scrollbar scrolls it and never
// moves the edge (the edge lies outside the sider). The rail and the phone have no edge. The kept width is cleared at the end,
// so d1's 264 check holds. With the long name in the tree, Team A's options button stays at the visible end of the sidebar and
// takes a real click, at 264 and at a wider kept width, and in Hebrew (sr1b). When SELFCLOUD_SR1_SHOTS names a folder (1 is the
// run's own e2e-out/shots-sr1), the sidebar is pictured with the long name, light and dark, at 264 and at the kept width.
import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { click, dblClick, setLanguage, setPhone, setTheme, shot, sleep } from './media.mjs';

const q = (v) => JSON.stringify(v);
const repo = fileURLToPath(new URL('../../', import.meta.url));
const LONG = 'SR1 The Donnas -1998- American Teenage Rock N Roll Machine and every bonus track from the reissue';
const EDGE = '.side-resize';
const TOL = 1;

async function pressKey(page, key, code, vk) {
  const base = { key, code, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk };
  await page.send('Input.dispatchKeyEvent', { type: 'keyDown', ...base });
  await page.send('Input.dispatchKeyEvent', { type: 'keyUp', ...base });
}

// drag presses the left button at one point, moves to another in steps, and lets go.
async function drag(page, from, to) {
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: from.x, y: from.y });
  await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: from.x, y: from.y, button: 'left', buttons: 1, clickCount: 1 });
  for (let i = 1; i <= 8; i++) {
    const x = from.x + ((to.x - from.x) * i) / 8;
    const y = from.y + ((to.y - from.y) * i) / 8;
    await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y, button: 'left', buttons: 1 });
    await sleep(20);
  }
  await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: to.x, y: to.y, button: 'left', buttons: 0, clickCount: 1 });
  await sleep(300);
}

// state reads the sider's width, the edge's middle and value, and the kept width (any person's key on this browser).
const state = (page) =>
  page.evaluate(`(() => {
    const sider = document.querySelector('.shell-sider');
    const edge = document.querySelector(${q(EDGE)});
    const kept = Object.keys(localStorage).filter((k) => k.startsWith('selfcloud.side.v1.')).map((k) => localStorage.getItem(k));
    const e = edge?.getBoundingClientRect();
    return {
      side: sider ? sider.getBoundingClientRect().width : null,
      edge: e ? { x: e.left + e.width / 2, y: e.top + e.height / 2 } : null,
      inside: !!(sider && edge && sider.contains(edge)),
      now: edge ? Number(edge.getAttribute('aria-valuenow')) : null,
      max: edge ? Number(edge.getAttribute('aria-valuemax')) : null,
      kept,
    };
  })()`);

// reload loads the page again and waits for the new document's sidebar: a mark set on the old window tells the two apart.
async function reload(page) {
  await page.evaluate(`(window.__sr1Old = true)`);
  await page.send('Page.reload', { ignoreCache: true });
  await page.waitFor(`!window.__sr1Old && document.readyState === 'complete' && !!document.body && !!document.querySelector('.shell-sider')`, 20000);
}

// shotsDir is the folder for the pictures, or null when the run does not ask for them (as x2's SELFCLOUD_X2_SHOTS).
async function shotsDir() {
  const v = process.env.SELFCLOUD_SR1_SHOTS;
  if (!v) return null;
  const dir = v === '1' ? join(repo, 'e2e-out', 'shots-sr1') : v;
  await mkdir(dir, { recursive: true });
  return dir;
}

// rest puts the page at rest for a picture: the pointer off the sidebar, nothing focused (the options button keeps the focus of
// the click check, and its ring would show), and no animation running (antd's click wave, a theme's fade), waited for at most 2 s.
async function rest(page) {
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 1270, y: 790 });
  await page.evaluate(`(document.activeElement?.blur(), true)`);
  await page.waitFor(`document.getAnimations().every((a) => a.playState !== 'running')`, 2000).catch(() => undefined);
}

// shots pictures the page light and dark under the names sr1b-light-<width>.png and sr1b-dark-<width>.png, each at rest, and
// leaves it light.
async function shots(page, dir, width) {
  if (!dir) return;
  await sleep(300);
  await rest(page);
  await shot(page, dir, `sr1b-light-${width}.png`);
  await setTheme(page, 'Dark');
  await sleep(500);
  await rest(page);
  await shot(page, dir, `sr1b-dark-${width}.png`);
  await setTheme(page, 'Light');
  await sleep(300);
}

const longShown = `!!document.querySelector('.shell-sider .tree-row[data-drop-name=' + ${q(JSON.stringify(LONG))} + ']')`;
const menuShown = `!!document.querySelector('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')`;

// teamEnd reads a team's options button (the end control of the team's own row, found by the space's key, so it reads the same in
// every language) with the middle scrolled back to its start: whether the whole button is inside the middle's shown area (inside
// its borders and scrollbar) and the window, and whether the point at its centre is the button.
const teamEnd = (page, team) =>
  page.evaluate(`(() => {
    const scroll = document.querySelector('.shell-sider .shell-scroll');
    const b = document.querySelector(${q(`.shell-sider [role="tree"] > [data-tree-key=${q(team)}] > .tree-row > .tree-row-end button`)});
    if (!scroll || !b) return null;
    b.closest('.tree-row').scrollIntoView({ block: 'nearest' });
    scroll.scrollLeft = 0;
    const r = b.getBoundingClientRect();
    const s = scroll.getBoundingClientRect();
    const left = s.left + scroll.clientLeft;
    const top = s.top + scroll.clientTop;
    const area = { left, right: left + scroll.clientWidth, top, bottom: top + scroll.clientHeight };
    const x = r.left + r.width / 2;
    const y = r.top + r.height / 2;
    const at = document.elementFromPoint(x, y);
    return {
      overflow: scroll.scrollWidth - scroll.clientWidth,
      inside: r.width > 0 && r.left >= Math.max(area.left, 0) - ${TOL} && r.right <= Math.min(area.right, innerWidth) + ${TOL} && r.top >= Math.max(area.top, 0) - ${TOL} && r.bottom <= Math.min(area.bottom, innerHeight) + ${TOL},
      hit: !!at && (at === b || b.contains(at)),
      under: at ? at.tagName.toLowerCase() + '.' + String(at.className).slice(0, 40) : null,
      x,
      y,
      button: [r.left, r.right, r.top, r.bottom].map(Math.round),
      area: [area.left, area.right, area.top, area.bottom].map(Math.round),
    };
  })()`);

// teamEndChecks: with the long name in the tree, Team A's options button is wholly in the sidebar's shown area, the point at its
// centre is the button, and a real click there opens the team's options menu, which Escape closes again (sr1b).
async function teamEndChecks(h, page, teamA, label) {
  const { check } = h;
  await page.waitFor(`!(${menuShown})`, 5000).catch(() => undefined);
  const e = await teamEnd(page, teamA);
  check(e !== null, `${label}: Team A's row has its options button`);
  if (!e) return;
  check(e.overflow > 0, `${label}: the long name scrolls the middle sideways (${e.overflow})`);
  check(e.inside, `${label}: Team A's options button is wholly inside the sidebar's shown area (${JSON.stringify(e)})`);
  check(e.hit, `${label}: the point at the centre of Team A's options button is the button (${JSON.stringify(e)})`);
  await click(page, e);
  const opened = await page.waitFor(menuShown, 5000).then(() => true, () => false);
  check(opened, `${label}: a click on Team A's options button opens the team's options menu`);
  if (opened) {
    await sleep(300);
    await pressKey(page, 'Escape', 'Escape', 27);
    const closed = await page.waitFor(`!(${menuShown})`, 5000).then(() => true, () => false);
    check(closed, `${label}: Escape closes the team's options menu again`);
  }
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 1270, y: 790 });
  await sleep(300);
}

const clearKept = (page) =>
  page.evaluate(`(() => { for (const k of Object.keys(localStorage)) if (k.startsWith('selfcloud.side.v1.')) localStorage.removeItem(k); return true; })()`);

// longRow reads the long folder's row in the sidebar after scrolling the middle to its far end: the middle overflows, the name
// is not cut, and the row (whose fill marks the current folder) holds the whole name and ends at or past it.
const longRow = (page) =>
  page.evaluate(`(() => {
    const scroll = document.querySelector('.shell-sider .shell-scroll');
    const row = document.querySelector('.shell-sider .tree-row[data-drop-name=' + ${q(JSON.stringify(LONG))} + ']');
    const name = row?.querySelector('bdi');
    if (!scroll || !row || !name) return null;
    const rtl = document.documentElement.dir === 'rtl';
    const overflow = scroll.scrollWidth - scroll.clientWidth;
    scroll.scrollLeft = rtl ? -scroll.scrollWidth : scroll.scrollWidth;
    const r = row.getBoundingClientRect();
    const n = name.getBoundingClientRect();
    const s = scroll.getBoundingClientRect();
    const st = getComputedStyle(name);
    return {
      rtl,
      overflow,
      cut: st.textOverflow === 'ellipsis' || name.scrollWidth > name.clientWidth + 1,
      holds: r.left <= n.left + ${TOL} && r.right >= n.right - ${TOL},
      endShown: rtl ? n.left >= s.left - ${TOL} : n.right <= s.right + ${TOL},
      filled: getComputedStyle(row).backgroundColor !== 'rgba(0, 0, 0, 0)',
      scrolled: scroll.scrollLeft !== 0,
    };
  })()`);

async function sr1Body(h, { page, base, accountKey, teamA }, leftover) {
  const { check, api, navigateTo } = h;
  const dir = await shotsDir();
  const size = (w, hgt, mobile) => page.send('Emulation.setDeviceMetricsOverride', { width: w, height: hgt, deviceScaleFactor: 1, mobile });
  await setPhone(page, false);
  await size(1280, 800, false);
  await clearKept(page);
  const made = await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: `/${LONG}`, parents: false });
  leftover.id = made.id;
  await setLanguage(page, 'English');
  await reload(page);
  // The long folder is the one shown, so the tree opens the way to it and fills its row as the current folder.
  await navigateTo(page, `/files/${teamA}/${made.id}`);
  await page.waitFor(`!!document.querySelector(${q(EDGE)}) && ${longShown}`, 20000);

  // ---- English, light, 264: the long name does not push Team A's options off the sidebar (sr1b).
  await setTheme(page, 'Light');
  await teamEndChecks(h, page, teamA, 'English, 264');
  await shots(page, dir, 264);

  // ---- English: drag, keep, reset.
  let s = await state(page);
  check(s.side !== null && Math.abs(s.side - 264) <= TOL && s.now === 264 && s.kept.length === 0, `English: the sidebar starts at 264 with nothing kept (${JSON.stringify(s)})`);
  check(!s.inside, 'English: the edge lies outside the sider');
  await drag(page, s.edge, { x: s.edge.x + 80, y: s.edge.y });
  s = await state(page);
  check(Math.abs(s.side - 344) <= TOL && s.now === Math.round(s.side) && s.kept.length === 1 && Math.abs(Number(s.kept[0]) - 344) <= TOL, `English: dragging the edge 80 px out widens the sidebar to 344 and keeps it (${JSON.stringify(s)})`);
  await reload(page);
  await page.waitFor(`!!document.querySelector(${q(EDGE)})`, 20000);
  await sleep(300);
  const kept = await state(page);
  check(Math.abs(kept.side - s.side) <= TOL, `English: a reload keeps the width (${kept.side} after ${s.side})`);
  // ---- English, light, the kept width: Team A's options stay in view there too (sr1b).
  await page.waitFor(longShown, 20000).catch(() => undefined);
  await sleep(300);
  await teamEndChecks(h, page, teamA, `English, ${Math.round(kept.side)}`);
  await shots(page, dir, Math.round(kept.side));
  await dblClick(page, kept.edge);
  await sleep(400);
  s = await state(page);
  check(Math.abs(s.side - 264) <= TOL && s.kept.length === 0, `English: a double click on the edge puts the sidebar back to 264 and forgets the width (${JSON.stringify(s)})`);

  // ---- English: the keys.
  await page.evaluate(`document.querySelector(${q(EDGE)}).focus(), true`);
  await pressKey(page, 'ArrowRight', 'ArrowRight', 39);
  await sleep(300);
  s = await state(page);
  check(s.now === 280 && Math.abs(s.side - 280) <= TOL, `English: ArrowRight widens by 16 (${s.now}, ${s.side})`);
  await pressKey(page, 'End', 'End', 35);
  await sleep(300);
  s = await state(page);
  check(s.now === s.max && s.max === 560 && Math.abs(s.side - 560) <= TOL, `English: End takes the widest the window allows, 560 at 1280 (${JSON.stringify(s)})`);
  await pressKey(page, 'Home', 'Home', 36);
  await sleep(300);
  s = await state(page);
  check(s.now === 264 && Math.abs(s.side - 264) <= TOL, `English: Home takes 264 (${s.now}, ${s.side})`);

  // ---- English: the long name scrolls the middle sideways.
  await navigateTo(page, `/files/${teamA}/${made.id}`);
  await sleep(800);
  let row = await longRow(page);
  check(row !== null, 'English: the long folder is in the sidebar');
  if (row) {
    check(row.overflow > 0 && row.scrolled, `English: the middle scrolls sideways for the long name (${JSON.stringify(row)})`);
    check(!row.cut, 'English: the long name is not cut');
    check(row.holds && row.endShown && row.filled, `English: scrolled to the end, the current row's fill holds the whole name and its end shows (${JSON.stringify(row)})`);
  }

  // ---- The middle's own scrollbar: a short window makes the middle scroll; dragging its thumb scrolls and does not resize.
  await size(1280, 420, false);
  await sleep(500);
  const bar = await page.evaluate(`(() => {
    const sc = document.querySelector('.shell-sider .shell-scroll');
    if (!sc) return null;
    sc.scrollTop = 0;
    const r = sc.getBoundingClientRect();
    const w = sc.offsetWidth - sc.clientWidth;
    const rtl = document.documentElement.dir === 'rtl';
    const x = rtl ? r.left + w / 2 : r.right - w / 2;
    const y = r.top + 12;
    const at = document.elementFromPoint(x, y);
    return { w, tall: sc.scrollHeight - sc.clientHeight, x, y, bottom: r.bottom - 12, hit: at === sc ? 'scroll' : at ? at.tagName + '.' + at.className : null };
  })()`);
  if (bar && bar.w > 0 && bar.tall > 0) {
    const before = await state(page);
    check(bar.hit === 'scroll', `the point on the middle's scrollbar belongs to the middle, not the edge (${JSON.stringify(bar)})`);
    await drag(page, { x: bar.x, y: bar.y }, { x: bar.x, y: bar.y + 60 });
    let top = await page.evaluate(`document.querySelector('.shell-sider .shell-scroll').scrollTop`);
    if (top === 0) {
      // The thumb did not take the drag: a press on the track below it pages the middle down instead.
      console.log(`INFO sr1: the thumb drag left scrollTop 0; pressing the track at ${bar.bottom}`);
      await drag(page, { x: bar.x, y: bar.bottom }, { x: bar.x, y: bar.bottom });
      top = await page.evaluate(`document.querySelector('.shell-sider .shell-scroll').scrollTop`);
    }
    const after = await state(page);
    check(top > 0, `the middle's scrollbar scrolls the middle (scrollTop ${top}, bar ${JSON.stringify(bar)})`);
    check(Math.abs(after.side - before.side) <= TOL && JSON.stringify(after.kept) === JSON.stringify(before.kept), `pressing the middle's scrollbar does not move the edge or change the kept width (${before.side} -> ${after.side}, kept ${JSON.stringify(before.kept)} -> ${JSON.stringify(after.kept)})`);
  } else {
    console.log(`INFO sr1: no classic scrollbar in the middle (${JSON.stringify(bar)}), the thumb check is skipped`);
  }
  await size(1280, 800, false);
  await sleep(300);

  // ---- Hebrew: the edge is on the sider's left; dragging left widens, ArrowLeft widens, the long name scrolls the other way.
  await setLanguage(page, 'עברית');
  await page.waitFor(`document.documentElement.dir === 'rtl'`, 10000);
  await sleep(400);
  s = await state(page);
  await drag(page, s.edge, { x: s.edge.x - 80, y: s.edge.y });
  s = await state(page);
  check(Math.abs(s.side - 344) <= TOL && s.kept.length === 1, `Hebrew: dragging the edge 80 px left widens the sidebar to 344 (${JSON.stringify(s)})`);
  await page.evaluate(`document.querySelector(${q(EDGE)}).focus(), true`);
  await pressKey(page, 'ArrowLeft', 'ArrowLeft', 37);
  await sleep(300);
  s = await state(page);
  check(s.now === 360, `Hebrew: ArrowLeft, toward the content, widens by 16 (${s.now})`);
  await pressKey(page, 'ArrowRight', 'ArrowRight', 39);
  await sleep(300);
  s = await state(page);
  check(s.now === 344, `Hebrew: ArrowRight narrows by 16 (${s.now})`);
  await dblClick(page, s.edge);
  await sleep(400);
  s = await state(page);
  check(Math.abs(s.side - 264) <= TOL && s.kept.length === 0, `Hebrew: a double click puts the sidebar back to 264 (${JSON.stringify(s)})`);
  // ---- Hebrew, 264: Team A's options sit at the sidebar's visible end, its left (sr1b).
  await teamEndChecks(h, page, teamA, 'Hebrew, 264');
  row = await longRow(page);
  if (row) {
    check(row.rtl && row.overflow > 0 && row.scrolled && !row.cut, `Hebrew: the long name scrolls the middle sideways and is not cut (${JSON.stringify(row)})`);
    check(row.holds && row.endShown && row.filled, `Hebrew: scrolled to the end, the current row's fill holds the whole name and its end shows (${JSON.stringify(row)})`);
  } else {
    check(false, 'Hebrew: the long folder is in the sidebar');
  }
  await setLanguage(page, 'English');
  await page.waitFor(`document.documentElement.dir === 'ltr'`, 10000);

  // ---- No edge on the rail or on the phone.
  await page.evaluate(`document.querySelector('[data-testid="rail-toggle"]').click(), true`);
  await page.waitFor(`!!document.querySelector('.ant-layout-sider-collapsed')`, 10000);
  check(await page.evaluate(`!document.querySelector(${q(EDGE)})`), 'the rail has no edge');
  await page.evaluate(`document.querySelector('[data-testid="rail-toggle"]').click(), true`);
  await page.waitFor(`!document.querySelector('.ant-layout-sider-collapsed')`, 10000);
  await setPhone(page, true);
  await size(390, 800, true);
  await sleep(600);
  check(await page.evaluate(`!document.querySelector(${q(EDGE)})`), 'the phone has no edge');
  await setPhone(page, false);
  await size(1280, 800, false);
}

// The kept width and the language are put back whatever happens, so later sections see the 264 sidebar in English. The long
// folder is removed too, Trash included: its row keeps its full width in the tree, so left behind it would move every later
// section's tree-row points outside the 264 px sidebar.
export async function sr1Checks(h, args) {
  const { page, base, accountKey } = args;
  const leftover = { id: null };
  try {
    await sr1Body(h, args, leftover);
  } finally {
    await clearKept(page).catch(() => undefined);
    await setPhone(page, false).catch(() => undefined);
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false }).catch(() => undefined);
    const lang = await page.evaluate(`document.documentElement.lang`).catch(() => 'en');
    if (!String(lang).startsWith('en')) await setLanguage(page, 'English').catch(() => undefined);
    // The pictures take the dark theme for a moment: a failure there must not leave it on.
    if ((await page.evaluate(`document.documentElement.dataset.theme`).catch(() => 'light')) === 'dark') await setTheme(page, 'Light').catch(() => undefined);
    if (leftover.id) {
      // The page leaves the long folder before it is removed. Reloaded at the folder's own address, the app would read a folder
      // that is gone, and the 404s of that read would be counted against the next section that reads the page's errors (xs).
      const root = `/files/${args.teamA}`;
      await h.navigateTo(page, root).catch(() => undefined);
      await page.waitFor(`location.pathname === ${q(root)}`, 15000).catch(() => undefined);
      await h.api(base, 'DELETE', `/api/v1/nodes/${leftover.id}`, accountKey).catch(() => undefined);
      await h.api(base, 'DELETE', `/api/v1/trash/${leftover.id}`, accountKey).catch(() => undefined);
    }
    // The reload is waited for, so the next section starts on the new document and not on one still loading.
    await reload(page).catch(() => undefined);
  }
}
