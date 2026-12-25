// SPDX-License-Identifier: AGPL-3.0-or-later

// The media checks of the file browser: a double click opens the file under the pointer whatever was selected, one
// tap on a phone opens a file or a folder, a selection leaves the listing where it was, the play marks and the actions
// they name, real playback of a video, an audio file and a picture, a long video that keeps playing when its signed
// link expires, and a file this browser cannot play. Mouse and touch go through the browser's own input events.
import { mkdir, readFile, writeFile, mkdtemp, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { fileURLToPath } from 'node:url';
import { pngOf } from './s4a.mjs';
import { playerChecks, stopMini, MEDIA_NAME } from './player.mjs';
import { hoverMenuTitle, pickMenuEntry, TITLE_SEL } from './menu.mjs';

const media = fileURLToPath(new URL('./media/', import.meta.url));
const q = (v) => JSON.stringify(v);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
// The language names and their codes are the app's own list (web/src/lib/i18n.ts, NATIVE_NAMES), read from the
// source so a language added there is picked up here without a second copy. The right-to-left ones are read from the
// same file's directionOf.
const i18nSource = await readFile(fileURLToPath(new URL('../src/lib/i18n.ts', import.meta.url)), 'utf8');
const languageCode = (() => {
  const start = i18nSource.indexOf('export const NATIVE_NAMES');
  if (start < 0) throw new Error('web/src/lib/i18n.ts has no export const NATIVE_NAMES');
  const block = i18nSource.slice(start, i18nSource.indexOf('};', start));
  const byName = new Map();
  for (const match of block.matchAll(/^\s*(\w+):\s*'([^']*)'/gm)) byName.set(match[2], match[1]);
  if (byName.size === 0) throw new Error('could not read the language names from NATIVE_NAMES in web/src/lib/i18n.ts');
  return byName;
})();
const RTL_LANGUAGES = (() => {
  const start = i18nSource.indexOf('export function directionOf');
  if (start < 0) throw new Error('web/src/lib/i18n.ts has no export function directionOf');
  const block = i18nSource.slice(start, i18nSource.indexOf('\n}', start));
  const codes = [...block.matchAll(/(\w+)\s*===\s*'([^']+)'/g)].map((match) => match[2]);
  if (codes.length === 0) throw new Error('could not read the right-to-left languages from directionOf in web/src/lib/i18n.ts');
  return new Set(codes);
})();
// The picture viewer's zoom steps, as in web/src/lib/files/zoom.ts (ZOOM_STEPS): Zoom in goes to the next one above the level.
const ZOOM_STEPS = [10, 25, 50, 75, 100, 150, 200, 300, 400, 600, 800];
const execFileP = promisify(execFile);

// The file that is not media, though its name says it is: an MP4 box header, then bytes no decoder reads.
const BROKEN = Buffer.concat([
  Buffer.from([0, 0, 0, 16, 0x66, 0x74, 0x79, 0x70, 0x69, 0x73, 0x6f, 0x6d, 0, 0, 2, 0]),
  Buffer.from(Array.from({ length: 4096 }, (_, i) => (i * 131 + 7) & 255)),
]);

// itemSel selects the listing's row (list view) or tile (tiles view) of the item with this name.
const itemSel = (name) => `[role="row"][aria-label=${q(name)}], [role="option"][aria-label=${q(name)}]`;

// point gives the centre of an item's name, scrolled into view, in viewport coordinates.
async function point(page, name) {
  const p = await page.evaluate(`(() => {
    const row = document.querySelector(${q(itemSel(name))});
    if (!row) return null;
    row.scrollIntoView({ block: 'center' });
    const r = (row.querySelector('bdi') ?? row).getBoundingClientRect();
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
  })()`);
  if (!p) throw new Error(`no item named ${name}`);
  return p;
}

// dblClick sends a mouse double click the way Chrome does: press and release, then press and release again with the
// click count at two, a tenth of a second apart unless gap says otherwise. The browser picks the target under the pointer,
// as it does for a person.
async function dblClick(page, { x, y }, gap = 100) {
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y });
  for (const clickCount of [1, 2]) {
    await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button: 'left', buttons: 1, clickCount });
    await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button: 'left', buttons: 0, clickCount });
    await sleep(gap);
  }
}

// click is one mouse click.
async function click(page, { x, y }) {
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y });
  await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button: 'left', buttons: 1, clickCount: 1 });
  await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button: 'left', buttons: 0, clickCount: 1 });
}

// tap is one touch on a phone: a finger down and up. The browser makes the click from it.
async function tap(page, { x, y }) {
  await page.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y }] });
  await sleep(60);
  await page.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
}

// longPress is one finger's hold on a phone: down, held past the listing's long-press time, then up. The row is selected at the
// hold, and the tap that ends it opens nothing.
async function longPress(page, { x, y }, hold = 650) {
  await page.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y }] });
  await sleep(hold);
  await page.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
}

async function selectByMark(page, name) {
  const at = await page.evaluate(`(() => { const m = document.querySelector(${q(itemSel(name))})?.querySelector('.row-mark'); if (!m) return null; const r = m.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
  if (!at) throw new Error(`no selection mark for ${name}`);
  await click(page, at);
  await page.waitFor(`document.querySelector(${q(itemSel(name))})?.getAttribute('aria-selected') === 'true'`, 8000);
}

async function selectByLongPress(page, name) {
  await longPress(page, await point(page, name));
  await page.waitFor(`document.querySelector(${q(itemSel(name))})?.getAttribute('aria-selected') === 'true'`, 8000);
}

// The install offer card (decision 179) appears after a delay and sits over the listing's lower rows, so a tap on a tile's More
// button can land on it. Answer it the way the landing branch does: keep the app's own dismissal and close the card if it is up.
async function answerInstallCard(page) {
  await page.evaluate(`(() => { window.localStorage.setItem('selfcloud.installPrompt', JSON.stringify({ at: Date.now(), forever: false })); const c = document.querySelector('[data-testid="install-prompt"]'); if (c) c.querySelector('button')?.click(); })()`).catch(() => undefined);
  await page.waitFor(`!document.querySelector('[data-testid="install-prompt"]')`, 5000).catch(() => undefined);
}

// openedName waits for the preview to open and returns the name it shows, or null when none opens.
async function openedName(page) {
  await sleep(900);
  return page.evaluate(MEDIA_NAME);
}

// browserTitle is the name of the folder the browser shows.
const browserTitle = (page) => page.evaluate(`document.querySelector('#browser-title')?.textContent ?? ''`);
const previewShown = `(() => { const d = document.querySelector('[data-testid="preview"]'); const w = d?.querySelector('.ant-modal-wrap') ?? d; return !!d && getComputedStyle(w).display !== 'none'; })()`;

async function closePreview(page) {
  if (!(await page.evaluate(`!!document.querySelector('[data-testid="preview"]')`))) {
    return;
  }
  // The header's first button is Close, in every language.
  const clicked = await page.evaluate(`(() => { const b = document.querySelector('[data-testid="preview"] header button'); if (!b) return 'no Close button'; b.click(); return 'clicked the first header button'; })()`);
  try {
    await page.waitFor(`!document.querySelector('[data-testid="preview"]')`, 10000);
  } catch (err) {
    const state = await page.evaluate(`(() => ({ previews: document.querySelectorAll('[data-testid="preview"]').length, width: innerWidth, title: ${MEDIA_NAME}, buttons: [...document.querySelectorAll('[data-testid="preview"] button')].map((b) => b.textContent.trim()) }))()`);
    throw new Error(`${err.message}; ${clicked}; ${JSON.stringify(state)}`);
  }
}

// The selection actions are in the selection panel, which takes the toolbar's row while something is selected (testid
// selection-panel), at every width.
const ACTIONS = `[data-testid="selection-panel"] button`;

// barButtons is the text of the enabled selection actions. The bars are found by their test ids, so the check reads the
// same in every language.
const barButtons = (page) =>
  page.evaluate(`[...document.querySelectorAll(${q(ACTIONS)})].filter((b) => !b.disabled && !b.hasAttribute("aria-haspopup")).map((b) => b.textContent.trim() || b.getAttribute('aria-label') || '').filter(Boolean)`);

// allActions is the labels of the selection panel's enabled icons, and the items of its More menu, opened and closed again.
async function allActions(page) {
  const icons = await page.evaluate(`[...document.querySelectorAll('[data-testid="selection-panel"] button')].filter((b) => !b.disabled && !['More', 'Clear selection'].includes(b.getAttribute('aria-label'))).map((b) => b.getAttribute('aria-label'))`);
  await page.evaluate(`[...document.querySelectorAll('[data-testid="selection-panel"] button')].find((b) => b.getAttribute('aria-label') === 'More').click()`);
  await page.waitFor(`document.querySelectorAll('.ant-dropdown-menu-item').length > 0`, 10000);
  await sleep(200);
  const items = await page.evaluate(`[...document.querySelectorAll('.ant-dropdown-menu-item')].map((x) => x.textContent.trim())`);
  await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 });
  await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 });
  await sleep(300);
  return [...icons, ...items];
}

// clearSelection drops the selection, through the last selection action (Clear selection) by a real mouse click.
async function clearSelection(page) {
  if ((await barButtons(page)).length === 0) return;
  // Notices float over the top of the page and stack, so one can sit over the Clear button for the seconds it stays; the click waits for them to go.
  await page.waitFor(`!document.querySelector('.ant-message-notice')`, 10000).catch(() => undefined);
  const at = await page.evaluate(`(() => { const b = document.querySelector('[data-testid="selection-clear"]'); b.scrollIntoView({ block: 'nearest' }); const r = b.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
  await click(page, at);
  // Clear is disabled once nothing is selected: that is the sign the selection has gone.
  try {
    await page.waitFor(`document.querySelector('[data-testid="selection-clear"]')?.disabled !== false`, 10000);
  } catch (err) {
    const seen = await page.evaluate(`(() => { const el = document.elementFromPoint(${at.x}, ${at.y}); return (el ? el.tagName + '.' + el.className : 'nothing') + ' at ' + ${at.x} + ',' + ${at.y} + ' notices=' + document.querySelectorAll('.ant-message-notice').length + ' scrollY=' + scrollY + ' gesture=' + document.documentElement.classList.contains('sc-gesture') + ' selected=' + document.querySelectorAll('[aria-selected="true"]').length; })()`);
    throw new Error(`${err.message}; under the Clear click: ${seen}`);
  }
}

// moreMoveCentre opens the selection panel's More menu and gives the centre of its Move to… entry, read only once the menu has
// finished opening: the open dropdown carries no motion class (none holding -enter, -appear or -active) and the entry's rectangle
// is the same in two reads 100 ms apart. A tap on a menu still in its open motion lands where the entry is not yet, and opens nothing.
async function moreMoveCentre(page) {
  await page.evaluate(`document.querySelector('[data-testid="selection-panel"] button[aria-haspopup="menu"]').click()`);
  await page.waitFor(`(() => { const d = [...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden)')].find((x) => [...x.querySelectorAll('.ant-dropdown-menu-item')].some((i) => i.textContent.trim() === 'Move to…')); if (!d) return false; if ([...d.classList].some((c) => c.includes('-enter') || c.includes('-appear') || c.includes('-active'))) return false; const m = [...d.querySelectorAll('.ant-dropdown-menu-item')].find((x) => x.textContent.trim() === 'Move to…'); const r = m.getBoundingClientRect(); if (!(r.height > 0)) return false; const was = m.__stillRect; if (was && was.left === r.left && was.top === r.top && was.width === r.width && was.height === r.height && Date.now() - was.at >= 100) return true; m.__stillRect = { left: r.left, top: r.top, width: r.width, height: r.height, at: Date.now() }; return false; })()`, 10000);
  return page.evaluate(`(() => { const m = [...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].find((x) => x.textContent.trim() === 'Move to…'); if (!m) return null; const r = m.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
}

// visibleCentre gives the centre of the part of an element a pointer can reach, or null when no part of it shows: its box cut to
// its nearest ancestor that scrolls sideways (overflow-x auto or scroll; that ancestor's box inside its borders and scrollbar) and
// to the window. A tree row is as wide as the tree's widest name (sr1), so with one long name in the tree the middle of every row
// is off the 264 px sidebar; the middle of its shown part is not. It runs in the page: a check writes (${visibleCentre})(el)
// inside the text it evaluates.
export function visibleCentre(el) {
  const r = el.getBoundingClientRect();
  let left = Math.max(r.left, 0);
  let right = Math.min(r.right, window.innerWidth);
  let top = Math.max(r.top, 0);
  let bottom = Math.min(r.bottom, window.innerHeight);
  for (let p = el.parentElement; p; p = p.parentElement) {
    if (!/^(auto|scroll)$/.test(getComputedStyle(p).overflowX)) continue;
    const s = p.getBoundingClientRect();
    const x = s.left + p.clientLeft;
    const y = s.top + p.clientTop;
    left = Math.max(left, x);
    right = Math.min(right, x + p.clientWidth);
    top = Math.max(top, y);
    bottom = Math.min(bottom, y + p.clientHeight);
    break;
  }
  return right > left && bottom > top ? { x: (left + right) / 2, y: (top + bottom) / 2 } : null;
}

// The selection actions can be read by a check as one list of buttons, whatever the width.
export { accountName, barButtons, browserTitle, click, closePreview, clearSelection, dblClick, docTop, itemSel, longPress, openedName, point, q, setLanguage, setPhone, setTheme, setWidth, shot, sleep, tap };

// E2E_ACCENT is the brand accent the e2e server runs with (run.mjs BRAND). onActiveInk is the text colour the page draws on the
// sidebar's active highlight, worked out from the sources the page itself uses, so a change there moves the expected colour too:
// for a custom accent lib/brand.ts sets it to textOn(SIDEBAR.active), black or white, whichever reads better on the highlight;
// for the default accent it keeps SIDEBAR.onActive (theme/tokens.ts). The e2e brand is custom, so its ink is textOn(yellow).
export const E2E_ACCENT = '#0F766E';
export async function onActiveInk(accent = E2E_ACCENT) {
  const src = fileURLToPath(new URL('../src/', import.meta.url));
  const tokens = await readFile(join(src, 'theme', 'tokens.ts'), 'utf8');
  const sidebarStart = tokens.indexOf('export const SIDEBAR');
  const sidebar = tokens.slice(sidebarStart, tokens.indexOf('} as const', sidebarStart));
  const hexOf = (text, re) => {
    const m = text.match(re);
    if (!m) throw new Error(`no ${re} in the source`);
    return m[1].toUpperCase();
  };
  const active = hexOf(sidebar, /\bactive:\s*"(#[0-9A-Fa-f]{6})"/);
  const onActive = hexOf(sidebar, /\bonActive:\s*"(#[0-9A-Fa-f]{6})"/);
  const defaultAccent = hexOf(tokens, /DEFAULT_ACCENT\s*=\s*"(#[0-9A-Fa-f]{6})"/);
  // The same contrast formula as lib/brand.ts (luminance, contrast), used to pick black or white.
  const lum = (hex) => {
    const c = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((x) => (x <= 0.03928 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4));
    return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2];
  };
  const contrast = (a, b) => {
    const x = lum(a);
    const y = lum(b);
    return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
  };
  const ink = accent.toUpperCase() === defaultAccent ? onActive : contrast(active, '#FFFFFF') >= contrast(active, '#000000') ? '#FFFFFF' : '#000000';
  const n = parseInt(ink.slice(1), 16);
  return `rgb(${(n >> 16) & 255}, ${(n >> 8) & 255}, ${n & 255})`;
}

// wideElements lists the elements whose right edge is past a phone's 390 px width, widest first, with the page's
// scrollWidth and innerWidth. A page wider than its window is shrunk by a phone browser, and taps then miss.
async function wideElements(page) {
  return page.evaluate(`JSON.stringify((() => {
    const rows = [];
    for (const e of document.querySelectorAll('*')) {
      const r = e.getBoundingClientRect();
      if (r.right > 390.5 && r.width > 0) {
        const cs = getComputedStyle(e);
        rows.push({ right: Math.round(r.right), width: Math.round(r.width), tag: e.tagName, testid: e.getAttribute('data-testid'), cls: String(e.className?.baseVal ?? e.className).slice(0, 60), position: cs.position, visibility: cs.visibility, text: (e.textContent || '').trim().slice(0, 24) });
      }
    }
    rows.sort((a, b) => b.right - a.right);
    return { innerWidth: window.innerWidth, scrollWidth: document.documentElement.scrollWidth, count: rows.length, top: rows.slice(0, 12) };
  })())`).then((s) => JSON.parse(s));
}

// hitAt says what the element under a point is (its tag, role, label and text), for a failure message.
const hitAt = (page, { x, y }) =>
  page.evaluate(`(() => { const el = document.elementFromPoint(${x}, ${y}); if (!el) return 'nothing'; return ${q('')} + el.tagName + ' role=' + (el.getAttribute('role') ?? '-') + ' label=' + (el.getAttribute('aria-label') ?? el.closest('[aria-label]')?.getAttribute('aria-label') ?? '-') + ' text=' + (el.textContent ?? '').trim().slice(0, 40) + ' url=' + location.pathname; })()`);

// docTop is the top of an item's row or tile in the document, so a scroll does not read as a move.
const docTop = (page, name) =>
  page.evaluate(`(() => { const el = document.querySelector(${q(itemSel(name))}); return el ? el.getBoundingClientRect().top + window.scrollY : null; })()`);

// setPhone turns the phone emulation on or off: a 390 pixel touch screen, or the desktop window.
async function setPhone(page, on) {
  if (on) {
    await page.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 800, deviceScaleFactor: 1, mobile: true });
    await page.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 1 });
  } else {
    await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
  }
}

// setWidth gives the page a touch phone's window of the given width, 800 pixels tall.
async function setWidth(page, width) {
  await page.send('Emulation.setDeviceMetricsOverride', { width, height: 800, deviceScaleFactor: 1, mobile: true });
  await sleep(300);
}

// languageLabel reads the language button's own name in code from the app's catalogue (its 'lang.label').
const languageLabels = new Map();
async function languageLabel(code) {
  let label = languageLabels.get(code);
  if (label === undefined) {
    label = JSON.parse(await readFile(fileURLToPath(new URL(`../src/i18n/${code}.json`, import.meta.url)), 'utf8'))['lang.label'];
    if (label === undefined) throw new Error(`web/src/i18n/${code}.json has no lang.label`);
    languageLabels.set(code, label);
  }
  return label;
}

// setLanguage picks a language from the top bar's menu, then waits until the page is really in it. The switch sets
// <html> lang and dir first and React draws the new messages afterwards (App.tsx Direction, lib/i18n.ts setLang), so the
// language button's own translated name is waited for too: a section that reads text after the switch would otherwise
// read the old words. antd's own locale (dialogs, pagination) comes from an async import after that, and sections read
// its words too, so a short settle follows.
async function setLanguage(page, name) {
  const code = languageCode.get(name);
  if (!code) throw new Error(`no language named ${JSON.stringify(name)} in web/src/lib/i18n.ts`);
  const dir = RTL_LANGUAGES.has(code) ? 'rtl' : 'ltr';
  if (await page.evaluate(`document.documentElement.lang === ${q(code)} && document.documentElement.dir === ${q(dir)}`)) return;
  await page.waitFor(`!!document.querySelector('[data-testid="language"]')`, 10000);
  await page.evaluate(`document.querySelector('[data-testid="language"]').click()`);
  await page.waitFor(`[...document.querySelectorAll('.ant-dropdown-menu-item')].some((x) => x.textContent.trim() === ${q(name)})`, 10000);
  await page.evaluate(`[...document.querySelectorAll('.ant-dropdown-menu-item')].find((x) => x.textContent.trim() === ${q(name)}).click()`);
  const clickedAt = Date.now();
  try {
    await page.waitFor(`document.documentElement.lang === ${q(code)} && document.documentElement.dir === ${q(dir)}`, 10000);
  } catch (err) {
    const seen = await page.evaluate(`({ lang: document.documentElement.lang, dir: document.documentElement.dir })`);
    throw new Error(`setLanguage(${name}): the page did not become ${code}/${dir} in 10 s (lang ${seen.lang}, dir ${seen.dir}); ${err.message}`);
  }
  const label = await languageLabel(code);
  try {
    await page.waitFor(`document.querySelector('[data-testid="language"]')?.getAttribute('aria-label') === ${q(label)}`, 10000);
  } catch (err) {
    const seen = await page.evaluate(`document.querySelector('[data-testid="language"]')?.getAttribute('aria-label') ?? null`);
    throw new Error(`setLanguage(${name}): the messages did not become ${code} in 10 s (language button says ${JSON.stringify(seen)}); ${err.message}`);
  }
  // antd's locale is an async import after the switch, so keep the old 800 ms floor: a caller that starts an interaction at
  // once must not race that re-render.
  await sleep(Math.max(200, 800 - (Date.now() - clickedAt)));
}

// The expiry check asks for links that live six seconds, and throttles the connection so the browser does not finish
// the file before the link ends. The rewrite happens in the browser's network layer; the server still checks the link
// it signed, and the run counts the links asked for.
const SHORT_TTL = 6;

// shortLinkRefused counts the 400s the expiry check gives a link request that asks for more than SHORT_TTL, not yet seen
// logged. The browser logs each as a failed request; the run counts them instead (run.mjs, EXPECTED).
export const shortLinkRefused = { n: 0 };

// setTheme picks System, Light or Dark from the top bar's theme menu (decision 68): the icon opens it, and its items carry the
// words. The menu's words are read in the page's language, so the choice is made by the English words the page is in.
async function setTheme(page, name) {
  await page.waitFor(`!!document.querySelector('[data-testid="theme"]')`, 15000);
  await page.evaluate(`document.querySelector('[data-testid="theme"]').click(), true`);
  const items = `[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')]`;
  await page.waitFor(`${items}.some((x) => x.textContent.trim() === ${q(name)})`, 10000);
  await page.evaluate(`${items}.find((x) => x.textContent.trim() === ${q(name)}).click(), true`);
  if (name !== 'System') await page.waitFor(`document.documentElement.dataset.theme === ${q(name.toLowerCase())}`, 10000);
}

// setThemeByPlace is setTheme for a language whose words are not the English ones: the menu's items are System, Light and Dark
// in that order whatever the language, so the choice is made by its place (0, 1 or 2).
export async function setThemeByPlace(page, place, name) {
  await page.waitFor(`!!document.querySelector('[data-testid="theme"]')`, 15000);
  await page.evaluate(`document.querySelector('[data-testid="theme"]').click(), true`);
  const items = `[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')]`;
  await page.waitFor(`${items}.length === 3`, 10000);
  await page.evaluate(`${items}[${place}].click(), true`);
  if (name !== 'system') await page.waitFor(`document.documentElement.dataset.theme === ${q(name)}`, 10000);
}

// hoverOver moves the pointer over the element the selector names, as a person does, so its tooltip opens (decision 68).
export async function hoverOver(page, selector) {
  const at = await page.evaluate(`(() => { const el = document.querySelector(${q(selector)}); if (!el) return null; const r = el.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
  if (!at) throw new Error(`nothing matches ${selector}`);
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: at.x, y: at.y, button: 'none', buttons: 0 });
  await sleep(300);
}

// tooltipsClosed moves the pointer to a neutral point and drops the focus, then waits until every tooltip has closed, its leave
// animation included. A tooltip's box is laid out for the width it opened at, so a viewport change must not be measured while one
// is still on its way out: on CI that read 813 px from a tooltip opened at 1280 px before the page became 375 px wide. A wait that
// times out is not caught: the stuck tooltip is not hidden, and the run fails naming the wait.
export async function tooltipsClosed(page) {
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 1, y: 1, button: 'none', buttons: 0 });
  await page.evaluate(`(document.activeElement && document.activeElement.blur()), true`);
  await page.waitFor(`document.querySelectorAll('.ant-tooltip:not(.ant-tooltip-hidden)').length === 0`, 5000);
}

// accountName reads the name the top bar's account button stands for. The button shows one letter (decision 68), and its name
// is its tooltip, so the name is read by hovering it: the tooltip is the name, or the email when there is no name.
async function accountName(page) {
  await hoverOver(page, '[data-testid="account-menu"]');
  await page.waitFor(`[...document.querySelectorAll('.ant-tooltip:not(.ant-tooltip-hidden)')].some((t) => t.textContent.trim() !== '')`, 5000).catch(() => undefined);
  const name = await page.evaluate(`[...document.querySelectorAll('.ant-tooltip:not(.ant-tooltip-hidden)')].map((t) => t.textContent.trim()).filter(Boolean).join('|')`);
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 0, y: 0, button: 'none', buttons: 0 });
  return name;
}

// shot saves the page as a PNG, in dir.
async function shot(page, dir, name) {
  const { data } = await page.send('Page.captureScreenshot', { format: 'png' });
  await writeFile(join(dir, name), Buffer.from(data, 'base64'));
}

// shots saves the pictures of the browser the owner sees: the listing with a selection (its bar in place), and a
// video playing, for each width, theme and language.
async function shots(page, { folderURL, dir }) {
  await mkdir(dir, { recursive: true });
  for (const theme of ['Light', 'Dark']) {
    await page.goto(folderURL);
    await setTheme(page, theme);
    for (const lang of ['English', 'עברית']) {
      await setLanguage(page, lang);
      for (const width of ['desktop', 'phone']) {
        if (width === 'phone') await setPhone(page, true);
        const tag = `${width}-${theme.toLowerCase()}-${lang === 'English' ? 'en' : 'he'}`;
        await page.goto(folderURL);
        await page.waitFor(`!!document.querySelector('[role="row"][aria-label="clip.webm"]')`, 15000);
        if (width === 'phone') await selectByLongPress(page, 'clip.webm');
        else await selectByMark(page, 'clip.webm');
        await page.waitFor(`!!document.querySelector('[data-testid="selection-panel"]')`, 10000);
        await sleep(400);
        await shot(page, dir, `listing-${tag}.png`);
        await clearSelection(page);
        await dblClick(page, await point(page, 'clip.webm'));
        await page.waitFor(`(() => { const v = document.querySelector('[data-testid="preview"] video'); return !!v && v.readyState >= 2; })()`, 20000);
        await page.evaluate(`document.querySelector('[data-testid="preview"] video').play().then(() => true, () => false)`);
        await sleep(2000);
        await shot(page, dir, `video-${tag}.png`);
        await closePreview(page);
        if (width === 'phone') await setPhone(page, false);
      }
      await setLanguage(page, 'English').catch(() => undefined);
    }
  }
  await setTheme(page, 'Light');
}

export async function mediaChecks(h, { page, base, accountKey, teamA }) {
  const { check, api, rawPut, clickButton } = h;
  const failures = [];
  // step runs one group of checks. A failed check is recorded and the rest still run, so one run shows every gap.
  const step = async (name, fn) => {
    try {
      await fn();
    } catch (err) {
      failures.push(`${name}: ${err.message}`);
      console.log(`FAIL ${name}: ${err.message}`);
    }
  };

  // linkHook, when set, answers the browser's paused requests for links: the expiry check sets it, and every other
  // request goes on unchanged.
  let linkHook = null;
  page.mintTimes = [];
  // pausedHook, when a check sets it, answers every paused request in its place (the retry check fails the English file).
  page.pausedHook = null;
  // The listener is removed at the end of the section, so it cannot answer a request that a later section holds.
  const onPaused = (p) => {
    if (page.pausedHook) return page.pausedHook(p);
    if (linkHook) return linkHook(p);
    return page.send('Fetch.continueRequest', { requestId: p.requestId });
  };
  page.on('Fetch.requestPaused', onPaused);
  const linkMints = () => page.sent.filter((r) => r.method === 'POST' && /\/api\/v1\/nodes\/[^/]+\/links$/.test(r.url)).length;

  // ---- the files: a folder with a video, an audio file, a picture, a text file, a broken video and a folder ----
  await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: '/media-test', parents: false });
  await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: '/media-test/Sub', parents: false });
  const put = (name, body, type) =>
    rawPut(base, `/api/v1/folders/${teamA}/files?path=${encodeURIComponent(`/media-test/${name}`)}`, accountKey, body, type);
  await put('clip.webm', await readFile(join(media, 'clip.webm')), 'video/webm');
  await put('tone.ogg', await readFile(join(media, 'tone.ogg')), 'audio/ogg');
  await put('pic.png', pngOf(120, 80, (x, y) => [x * 2, y * 3, 180]), 'image/png');
  await put('notes.txt', Buffer.from('plain text, shown as text\n'), 'text/plain');
  await put('broken.mp4', BROKEN, 'video/mp4');
  // A file inside the folder Sub: a double tap that opens Sub must not open this one, which the second tap would reach.
  await rawPut(base, `/api/v1/folders/${teamA}/files?path=${encodeURIComponent('/media-test/Sub/inside.txt')}`, accountKey, Buffer.from('inside Sub\n'), 'text/plain');
  const root = (await api(base, 'GET', `/api/v1/folders/${teamA}/children?path=%2F`, accountKey)).items;
  const folderID = root.find((n) => n.name === 'media-test').id;
  const folderURL = `${page.base}/files/${teamA}/${folderID}`;
  const mediaKids = (await api(base, 'GET', `/api/v1/folders/${teamA}/children?path=%2Fmedia-test`, accountKey)).items;
  const clipID = mediaKids.find((n) => n.name === 'clip.webm').id;
  // Decision 185: the phone-fit step runs as the member, who may change pic.png but by default not share it. Letting editors
  // share it gives the bar its full ordered set (Share, Copy link, Download, Move, Delete) to fit.
  const picID = mediaKids.find((n) => n.name === 'pic.png').id;
  await api(base, 'PATCH', `/api/v1/nodes/${picID}`, accountKey, { editors_can_share: true });

  // open loads the folder afresh, in the view asked for, with nothing selected.
  const open = async (view) => {
    await page.goto(folderURL);
    // The phone's install card (decision 179) is not part of these checks; a fixed card over the listing would cover a row's More
    // button. Answer it on every fresh load, and again right before a tile's More tap, since it can appear after a delay.
    await answerInstallCard(page);
    // The view toggle shows the view it switches to (data-view): it is clicked when that is the view asked for.
    const want = view === 'List' ? 'list' : 'grid';
    await page.waitFor(`!!document.querySelector('[data-testid="view-toggle"]')?.dataset.view`, 15000);
    await page.evaluate(`(() => { const b = document.querySelector('[data-testid="view-toggle"]'); if (b.dataset.view === ${q(want)}) b.click(); })()`);
    await page.waitFor(`!!document.querySelector(${q(itemSel('pic.png'))})`, 15000);
    await clearSelection(page);
  };

  // vth: exercise server thumbnails in grid tiles. The fixtures are generated outside the checkout.
  try {
    await execFileP('ffmpeg', ['-version']);
    const tmp = await mkdtemp(join(tmpdir(), 'selfcloud-vth-'));
    try {
      const mp4 = join(tmp, 'generated.mp4');
      const webp = join(tmp, 'generated.webp');
      await execFileP('ffmpeg', ['-v', 'error', '-f', 'lavfi', '-i', 'testsrc=size=320x180:rate=24', '-t', '1', '-c:v', 'libx264', '-pix_fmt', 'yuv420p', '-y', mp4]);
      await execFileP('ffmpeg', ['-v', 'error', '-f', 'lavfi', '-i', 'testsrc=size=320x180', '-frames:v', '1', '-c:v', 'libwebp', '-y', webp]);
      await put('vth-generated.mp4', await readFile(mp4), 'video/mp4');
      await put('vth-generated.webp', await readFile(webp), 'image/webp');
      for (const name of ['vth-generated.mp4', 'vth-generated.webp']) {
        const node = mediaKids.find((n) => n.name === name) ?? (await api(base, 'GET', `/api/v1/folders/${teamA}/children?path=%2Fmedia-test`, accountKey)).items.find((n) => n.name === name);
        if (!node) throw new Error(`uploaded ${name} is missing from the listing`);
        for (let n = 0; n < 40; n++) {
          const response = await fetch(`${base}/api/v1/nodes/${node.id}/thumbnail`, { headers: { Authorization: `Bearer ${accountKey}` } });
          if (response.status === 200) break;
          if (response.status !== 202) throw new Error(`${name} thumbnail answered ${response.status}`);
          await sleep(250);
          if (n === 39) throw new Error(`${name} thumbnail did not finish`);
        }
      }
      await open('Tiles');
      for (const name of ['vth-generated.mp4', 'vth-generated.webp']) {
        await page.waitFor(`(() => { const item = document.querySelector(${q(itemSel(name))}); return !!item?.querySelector('img') && (${q(name)} !== 'vth-generated.mp4' || !!item.querySelector('[data-testid="play-mark"]')); })()`, 15000);
        check(true, `${name} shows a thumbnail${name.endsWith('.mp4') ? ' and play mark' : ''} in grid view`);
      }
    } finally { await rm(tmp, { recursive: true, force: true }); }
  } catch (err) {
    if (err.code === 'ENOENT' || err.code === 127) {
      if (process.env.CI === 'true') check(false, 'ffmpeg is required for the video thumbnail check in CI');
      else console.log('SKIP vth: no ffmpeg');
    }
    else throw err;
  }

  // ---- 1. a double click with nothing selected: the first row, a lower row, and a folder, in both views ----
  for (const view of ['List', 'Tiles']) {
    for (const name of ['broken.mp4', 'tone.ogg']) {
      await step(`double-click ${name} in ${view}`, async () => {
        await open(view);
        await dblClick(page, await point(page, name));
        const got = await openedName(page);
        check(got === name, `double-click on ${name} with nothing selected, in ${view}, opens ${name} (opened ${got ?? 'nothing'})`);
        await closePreview(page);
        if (name === 'tone.ogg' && view === 'List') {
          check(await page.evaluate(`(() => { const a = document.querySelector('body > div[style*="display: none"] audio'); return !!a && !a.paused && !!document.querySelector('[data-testid="media-mini"]'); })()`), 'closePreview leaves desktop audio playing in the bar');
          await stopMini(page);
        }
      });
    }
    await step(`double-click the folder in ${view}`, async () => {
      await open(view);
      const at = await point(page, 'Sub');
      await dblClick(page, at);
      await sleep(600);
      const title = await browserTitle(page);
      // On a miss, the element under the pointer says what took the clicks.
      const hit = title === 'Sub' ? '' : await hitAt(page, at);
      check(title === 'Sub', `double-click on the folder Sub, in ${view}, opens it (shows ${title || 'nothing'}; at ${JSON.stringify(at)} the page had ${hit})`);
    });
  }

  // ---- 2. on a phone one tap opens a file or a folder, and a long press selects ----
  // Decision 185: the selection bar shows as many of its ordered actions as fit its own width; the rest are the first entries
  // of its More menu, in order. The file picked here (pic.png in media-test) is one the signed-in member may change and share,
  // so its actions are Share, Copy link, Download, Move and Delete. At 375 and 360 Move and Delete are in More; at 320
  // Download is too; at 390 only Delete is.
  const escapeKey = async () => {
    await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 });
    await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 });
    await sleep(300);
  };
  await step('a phone window of 390, 375, 360 and 320 pixels fits its page, in both views, with and without a selection, in English and Hebrew, and the bar keeps More inside the window', async () => {
    await setPhone(page, true);
    try {
      for (const lang of ['English', 'עברית']) {
        await open('List');
        await setLanguage(page, lang);
        for (const width of [390, 375, 360, 320]) {
          await setWidth(page, width);
          for (const view of ['List', 'Tiles']) {
            await open(view);
            const bare = await wideElements(page);
            check(bare.scrollWidth <= width, `${lang}, ${width} px, ${view}, nothing selected: the page fits its window (scrollWidth ${bare.scrollWidth}; wider: ${JSON.stringify(bare.top.slice(0, 2))})`);
            // A finger selects the row by a long press on it; there is no checkbox.
            const at = await point(page, 'pic.png');
            await longPress(page, at);
            await page.waitFor(`!!document.querySelector('[data-testid="selection-panel"]')`, 10000).catch(() => undefined);
            // Decision 185: the bar fits its icons before paint and keeps one fixed-height row, so drawing it changes neither
            // its own height nor the page's scroll. Read both as the selection appears and again 500 ms later: both equal.
            const fitA = await page.evaluate(`({ bar: Math.round(document.querySelector('[data-testid="selection-panel"]')?.getBoundingClientRect().height ?? -1), sy: window.scrollY })`);
            await sleep(500);
            const fitB = await page.evaluate(`({ bar: Math.round(document.querySelector('[data-testid="selection-panel"]')?.getBoundingClientRect().height ?? -1), sy: window.scrollY })`);
            check(fitA.bar === fitB.bar && fitA.sy === fitB.sy, `${lang}, ${width} px, ${view}: the selection bar keeps its height and the page its scroll as the icons fit (bar ${fitA.bar} -> ${fitB.bar} px; scrollY ${fitA.sy} -> ${fitB.sy})`);
            const picked = await wideElements(page);
            check(picked.scrollWidth <= width, `${lang}, ${width} px, ${view}, with a selection: the page fits its window (scrollWidth ${picked.scrollWidth}; wider: ${JSON.stringify(picked.top.slice(0, 2))})`);
            const moreBox = await page.evaluate(`(() => { const b = document.querySelector('[data-testid="selection-panel"] button[aria-haspopup="menu"]'); if (!b) return null; const r = b.getBoundingClientRect(); return { left: Math.round(r.left), right: Math.round(r.right) }; })()`);
            check(moreBox !== null && moreBox.left >= 0 && moreBox.right <= width, `${lang}, ${width} px, ${view}, with a selection: More is inside the window (${JSON.stringify(moreBox)})`);
            // The hidden actions are read in English, where their labels are known: the first entries of More, in the bar's
            // order, enabled, and Move runs from there (the destination picker opens).
            if (lang === 'English' && view === 'List') {
              const icons = await page.evaluate(`[...document.querySelectorAll('[data-testid="selection-panel"] button')].map((b) => b.getAttribute('aria-label')).filter((n) => n && n !== 'Clear selection' && n !== 'More')`);
              await page.evaluate(`document.querySelector('[data-testid="selection-panel"] button[aria-haspopup="menu"]').click()`);
              await page.waitFor(`document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item').length > 0`, 10000);
              await sleep(200);
              const entries = await page.evaluate(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].map((x) => ({ name: x.textContent.trim(), disabled: x.classList.contains('ant-dropdown-menu-item-disabled') }))`);
              const first = entries.slice(0, 3).map((x) => x.name);
              // Decision 68's rule: Copy link leaves first, then Move and Delete; Share and Download stay longest. So at 390
              // Delete keeps its icon and only Copy link is hidden; the hidden entries keep the display order in More.
              const want = width === 320 ? ['Copy link', 'Move to…', 'Move to trash'] : width === 390 ? ['Copy link'] : ['Copy link', 'Move to…'];
              check(JSON.stringify(first.slice(0, want.length)) === JSON.stringify(want), `${width} px: the bar's hidden actions are the first entries of More, in display order (wanted ${JSON.stringify(want)}, got ${JSON.stringify(first)}; icons ${JSON.stringify(icons)})`);
              const move = entries.find((x) => x.name === 'Move to…');
              const del = entries.find((x) => x.name === 'Move to trash');
              const moveReachable = (move !== undefined && !move.disabled) || icons.includes('Move to…');
              const delReachable = (del !== undefined && !del.disabled) || icons.includes('Delete');
              check(moveReachable && delReachable, `${width} px: Move and Delete are reachable and enabled, from an icon or from More (move ${JSON.stringify(move)}, delete ${JSON.stringify(del)}, icons ${JSON.stringify(icons)})`);
              if (width === 360 && move !== undefined) {
                await page.evaluate(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].find((x) => x.textContent.trim() === 'Move to…').click()`);
                const pickOpened = await page.waitFor(`!!document.querySelector('[data-testid="pick"]')`, 10000).then(() => true).catch(() => false);
                check(pickOpened, '360 px: Move runs from More (the destination picker opens)');
                await page.evaluate(`[...document.querySelectorAll('.ant-modal button')].find((b) => b.textContent.trim() === 'Cancel')?.click()`);
                await page.waitFor(`!document.querySelector('[data-testid="pick"]')`, 10000).catch(() => undefined);
                await sleep(300);
              } else {
                await escapeKey();
              }
            }
            await clearSelection(page);
          }
        }
      }
    } finally {
      // Leave the page as the next step finds it on a fresh visit: load the folder again, so no press, menu or selection
      // carries over. An open dropdown would otherwise swallow the next step's first tap to close itself.
      await setWidth(page, 390);
      await setLanguage(page, 'English').catch(() => undefined);
      await setPhone(page, false);
      await open('List');
      await sleep(400);
    }
  });

  await step('one tap on a phone', async () => {
    await setPhone(page, true);
    await open('List');
    await tap(page, await point(page, 'tone.ogg'));
    const got = await openedName(page);
    check(got === 'tone.ogg' && await page.evaluate(previewShown), `one tap on tone.ogg on a phone opens its viewer (opened ${got ?? 'nothing'})`);
    await closePreview(page);
    await open('List');
    await tap(page, await point(page, 'Sub'));
    // The folder opens when its listing is drawn, which a busy machine can take longer than a fixed pause: wait for the
    // folder's title (a lost tap still fails, at the end of the wait).
    await page.waitFor(`document.querySelector('#browser-title')?.textContent === 'Sub'`, 10000).catch(() => undefined);
    const title = await browserTitle(page);
    check(title === 'Sub', `one tap on the folder Sub on a phone opens it (shows ${title || 'nothing'})`);
    await open('Tiles');
    // The tiles lay out again as their pictures load: the point is taken once the layout has settled.
    await sleep(800);
    const tilesWide = await wideElements(page);
    check(tilesWide.scrollWidth <= 390, `the page fits a 390 px phone in Tiles with nothing selected (scrollWidth ${tilesWide.scrollWidth}; wider: ${JSON.stringify(tilesWide.top.slice(0, 3))})`);
    // The whole tile is the target, its centre included: the star sits in the tile's corner, a tap on it stars the file.
    const tilePoint = await page.evaluate(`(() => { const t = document.querySelector(${q(itemSel('tone.ogg'))}); t.scrollIntoView({ block: 'center' }); const r = t.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
    const tileHit = await hitAt(page, tilePoint);
    await page.evaluate(`(() => { window.__tap = []; for (const n of ['pointerdown', 'pointerup', 'click', 'mousedown']) document.addEventListener(n, (e) => window.__tap.push(n + ':' + e.target.tagName + ':' + (e.target.closest('[data-id]')?.getAttribute('data-id') ?? '-')), true); })()`);
    const geom = await page.evaluate(`JSON.stringify({ iw: window.innerWidth, ih: window.innerHeight, vvScale: window.visualViewport?.scale, sw: document.documentElement.scrollWidth, sy: window.scrollY, tilePoint: ${JSON.stringify(tilePoint)}, atPoint: (() => { const e = document.elementFromPoint(${tilePoint.x}, ${tilePoint.y}); return e ? e.tagName + ':' + (e.getAttribute('data-id') ?? e.className) + ' html=' + e.outerHTML.slice(0, 160) : 'none'; })() })`);
    await tap(page, tilePoint);
    const tapLog = await page.evaluate(`JSON.stringify(window.__tap.slice(0, 12))`);
    const tile = await openedName(page);
    await closePreview(page);
    // A finger selects the tile by a long press; there is no checkbox. The page is measured with the selection, then without.
    await longPress(page, await point(page, 'tone.ogg'));
    await sleep(800);
    const tilesSel = await wideElements(page);
    check(tilesSel.scrollWidth <= 390, `the page fits a 390 px phone in Tiles with a selection (scrollWidth ${tilesSel.scrollWidth}; wider: ${JSON.stringify(tilesSel.top.slice(0, 3))})`);
    await longPress(page, await point(page, 'tone.ogg'));
    await sleep(300);
    check(tile === 'tone.ogg', `one tap on a tile on a phone opens the file (opened ${tile ?? 'nothing'}; the tap hit ${tileHit}; geometry ${geom}; events ${tapLog})`);
    // The tile's More button is the one target on a tile (decision 70: the star is a mark, changed in the menu). A tap on it opens the
    // item's menu, and opens nothing. A tile is taller in the tile view (slice d1): the button is brought into the window first.
    // The install offer (decision 179) is a card lifted above the mini-player; on this listing it can sit over the tile's More button
    // and take a tap meant for it. The person answers Not now, so the card is closed if it is up and does not come back: the choice is
    // kept under the browser key, exactly as the close icon keeps it.
    const dismissInstallCard = async () => {
      await page.evaluate(`window.localStorage.setItem('selfcloud.installPrompt', JSON.stringify({ at: Date.now(), forever: false }))`);
      if (await page.evaluate(`!!document.querySelector('[data-testid="install-prompt"]')`)) {
        await page.evaluate(`document.querySelector('[data-testid="install-prompt"] button')?.click()`);
        await page.waitFor(`!document.querySelector('[data-testid="install-prompt"]')`, 5000);
      }
    };
    // The More button is measured again right before each tap: brought into the window and its centre read fresh, so a tap lands on the
    // button as it is now, not where it was.
    const morePoint = () => page.evaluate(`(() => { const b = document.querySelector(${q(itemSel('tone.ogg'))})?.querySelector('button[aria-haspopup="menu"]'); if (!b) return null; b.scrollIntoView({ block: 'center' }); const r = b.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height }; })()`);
    // After a tap the menu is waited for by its Rename entry, up to five seconds: a busy machine can take longer than a fixed pause to
    // draw it, and a lost tap still fails at the end of the wait.
    const RENAME = `[...document.querySelectorAll(${q(TITLE_SEL)})].some((x) => x.textContent.trim() === 'Rename')`;
    const waitMenu = () => page.waitFor(RENAME, 5000).catch(() => undefined);
    await dismissInstallCard();
    const more = await morePoint();
    check(more !== null && more.w >= 44 && more.h >= 44, `the More button of a tile is a 44 pixel target on a phone (${JSON.stringify(more)})`);
    const scrollBefore = await page.evaluate(`window.scrollY`);
    await tap(page, more);
    await waitMenu();
    const menuOpened = await page.evaluate(RENAME);
    const moreOpened = await page.evaluate(previewShown);
    check(menuOpened && !moreOpened, `a tap on the More button opens the item's menu and opens no viewer (menu ${menuOpened}; viewer ${moreOpened})`);
    // The star is changed from the menu on a phone: Star in Organize stars the tile, and Unstar takes the mark away.
    await pickMenuEntry(page, 'Star');
    await page.waitFor(`!!document.querySelector(${q(itemSel('tone.ogg'))})?.textContent.includes('Starred')`, 5000).catch(() => undefined);
    const starredOn = await page.evaluate(`!!document.querySelector(${q(itemSel('tone.ogg'))})?.textContent.includes('Starred')`);
    check(starredOn, `on a phone the tile's menu stars the file, and its mark shows (${starredOn})`);
    // Starring from the menu must not move the view: the More button stays where it was and the page does not scroll, so a person's next
    // tap on it lands. The rect is read in place, without bringing it into view, so a jump is not hidden.
    const still = await page.evaluate(`(() => { const b = document.querySelector(${q(itemSel('tone.ogg'))})?.querySelector('button[aria-haspopup="menu"]'); const r = b?.getBoundingClientRect(); return r ? { x: r.left + r.width / 2, y: r.top + r.height / 2 } : null; })()`);
    const scrollAfter = await page.evaluate(`window.scrollY`);
    check(still !== null && Math.abs(still.x - more.x) <= 1 && Math.abs(still.y - more.y) <= 1 && scrollAfter === scrollBefore, `starring from the menu leaves the More button and the scroll where they were (button ${JSON.stringify(still)} vs ${JSON.stringify({ x: more.x, y: more.y })}; scroll ${scrollBefore} to ${scrollAfter})`);
    await dismissInstallCard();
    const moreAgain = await morePoint();
    await tap(page, moreAgain);
    await waitMenu();
    const menuAgain = await page.evaluate(RENAME);
    check(menuAgain, `a second tap on the More button opens the item's menu again (menu ${menuAgain})`);
    await pickMenuEntry(page, 'Unstar');
    await page.waitFor(`!document.querySelector(${q(itemSel('tone.ogg'))})?.textContent.includes('Starred')`, 5000).catch(() => undefined);
    const starredOff = await page.evaluate(`!document.querySelector(${q(itemSel('tone.ogg'))})?.textContent.includes('Starred')`);
    check(starredOff, `on a phone the tile's menu unstars the file, and its mark goes (${starredOff})`);
    await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 });
    await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 });
    await sleep(500);
    await open('List');
    const listWide = await wideElements(page);
    check(listWide.scrollWidth <= 390, `the page fits a 390 px phone in List (scrollWidth ${listWide.scrollWidth}; wider: ${JSON.stringify(listWide.top.slice(0, 3))})`);
    // A finger selects a row by a long press on it; the list has no checkbox.
    check(await page.evaluate(`!document.querySelector(${q(itemSel('pic.png'))})?.querySelector('.ant-checkbox')`), 'a phone list row has no checkbox');
    await longPress(page, await point(page, 'pic.png'));
    await sleep(300);
    const picked = await page.evaluate(`!!document.querySelector('[data-testid="selection-panel"]') && document.querySelector('[data-testid="selection-panel"]').textContent.includes('1 selected')`);
    check(picked, 'a long press selects the row on a phone');
    await clearSelection(page);
    // A tile is selected by a long press too; it has no checkbox on any pointer.
    await open('Tiles');
    check(await page.evaluate(`!document.querySelector('[role="option"][aria-label="pic.png"] .ant-checkbox')`), 'a phone tile has no checkbox');
    await longPress(page, await point(page, 'pic.png'));
    await sleep(300);
    check(await page.evaluate(`!!document.querySelector('[data-testid="selection-panel"]') && document.querySelector('[data-testid="selection-panel"]').textContent.includes('1 selected')`), 'a long press selects the tile on a phone');
    await clearSelection(page);
    await setPhone(page, false);
  });

  // ---- 2a-bis. A finger's targets in the list (mob3): the sort header is tall enough, a tap in the select cell toggles the row
  // without opening it, the Move dialog's close button is a finger's size, and its disabled primary reads in the dark theme. ----
  await step("a finger's targets in the list", async () => {
    const themeWas = await page.evaluate(`document.documentElement.dataset.theme ?? 'light'`);
    await setPhone(page, true);
    await open('List');
    // The sortable column header's button is at least 44 px tall on a finger.
    const headBtn = await page.evaluate(`(() => { const b = document.querySelector('.files-list .ant-table-thead th button'); if (!b) return null; const r = b.getBoundingClientRect(); return { h: r.height }; })()`);
    check(headBtn !== null && headBtn.h >= 43.5, `on a finger the sort header's button is at least 44 px tall (${JSON.stringify(headBtn)})`);
    // A long press on the row toggles it and opens nothing. The point is taken fresh each time: the selection panel takes the
    // toolbar's row, so the rows can shift between presses.
    const rowPoint = () =>
      page.evaluate(`(() => {
        const row = document.querySelector(${q(itemSel('pic.png'))});
        if (!row) return null;
        row.scrollIntoView({ block: 'center' });
        const r = (row.querySelector('bdi') ?? row).getBoundingClientRect();
        return { x: r.left + r.width / 2, y: r.top + r.height / 2, url: location.pathname };
      })()`);
    const first = await rowPoint();
    check(first !== null && await page.evaluate(`!document.querySelector(${q(itemSel('pic.png'))})?.querySelector('.ant-checkbox')`), 'a phone list row has no checkbox');
    await longPress(page, first);
    await sleep(400);
    const cellSel = await page.evaluate(`(() => { const p = document.querySelector('[data-testid="selection-panel"]'); return { sel: !!p && p.textContent.includes('1 selected'), opened: !!document.querySelector('[data-testid="preview"]'), url: location.pathname }; })()`);
    check(cellSel.sel && !cellSel.opened && cellSel.url === first.url, `a long press selects the row, opens nothing, and stays put (${JSON.stringify(cellSel)})`);
    const second = await rowPoint();
    await longPress(page, second);
    await sleep(400);
    check(await page.evaluate(`!document.querySelector('[data-testid="selection-panel"]')`), 'a second long press clears the selection');
    // Select the row, switch to the dark theme, and open the Move dialog from the selection panel.
    await longPress(page, await rowPoint());
    await sleep(400);
    await setTheme(page, 'Dark');
    // Decision 242: the count reserves its measured width, so on a 390 px phone Move may sit in More rather than on the bar
    // (decision 68's hide order). The dialog opens from Move's icon or from its More entry; every check below is the same.
    let moveBtn = await page.evaluate(`(() => { const b = document.querySelector('[data-testid="selection-panel"] button[aria-label="Move to…"]'); if (!b) return null; b.scrollIntoView({ block: 'center' }); const r = b.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
    const fromMore = moveBtn === null;
    if (fromMore) {
      moveBtn = await moreMoveCentre(page);
    }
    console.log(`INFO a finger's targets in the list: Move opens from ${fromMore ? 'More' : 'its icon on the bar'}`);
    check(moveBtn !== null, 'the selection panel on a phone offers Move, as an icon or in More');
    await tap(page, moveBtn);
    await page.waitFor(`!!document.querySelector('[data-testid="pick"]')`, 10000);
    await sleep(500);
    // The dialog's close button is a finger's target: at least 44 x 44 px. The pick test id is on the modal or inside it.
    const modalClose = await page.evaluate(`(() => { const pick = document.querySelector('[data-testid="pick"]'); if (!pick) return null; const modal = pick.closest('.ant-modal') || pick; const b = modal.querySelector('.ant-modal-close'); if (!b) return null; const r = b.getBoundingClientRect(); return { w: r.width, h: r.height }; })()`);
    check(modalClose !== null && modalClose.w >= 43.5 && modalClose.h >= 43.5, `on a finger the Move dialog's close button is at least 44 x 44 px (${JSON.stringify(modalClose)})`);
    // The disabled primary ("Move here") reads at 4.5 to 1 in the dark theme.
    const contrast = await page.evaluate(`(() => {
      const pick = document.querySelector('[data-testid="pick"]'); if (!pick) return null;
      const modal = pick.closest('.ant-modal') || pick;
      const b = [...modal.querySelectorAll('.ant-modal-footer button')].find((x) => x.textContent.trim() === 'Move here');
      if (!b || !b.disabled) return null;
      const cs = getComputedStyle(b);
      const lum = (c) => { const m = c.match(/rgba?\\(([^)]+)\\)/); if (!m) return null; const [r, g, bl] = m[1].split(',').slice(0, 3).map((v) => parseFloat(v) / 255); const f = (v) => (v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4)); return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(bl); };
      const fg = lum(cs.color); const bg = lum(cs.backgroundColor);
      if (fg === null || bg === null) return null;
      const hi = Math.max(fg, bg), lo = Math.min(fg, bg);
      return (hi + 0.05) / (lo + 0.05);
    })()`);
    check(contrast !== null && contrast >= 4.5, `in the dark theme the Move dialog's disabled primary reads at 4.5 to 1 (${contrast === null ? 'not found' : contrast.toFixed(2)})`);
    // Close the dialog with its close button (which also proves the bigger button works), then restore the theme and the width.
    await page.evaluate(`(() => { const pick = document.querySelector('[data-testid="pick"]'); const modal = pick.closest('.ant-modal') || pick; modal.querySelector('.ant-modal-close').click(); })()`);
    await page.waitFor(`!document.querySelector('[data-testid="pick"]')`, 10000);
    await clearSelection(page);
    await setTheme(page, themeWas === 'dark' ? 'Dark' : 'Light');
    await setPhone(page, false);
  });

  // ---- 2a-ter. On a narrower phone Move opens from More: at 340 px the bar cannot fit Move, so the More path runs on every
  // machine, not only where the count's measured width happens to push Move off the bar at 390 px. ----
  await step('on a narrower phone Move opens from More', async () => {
    await setPhone(page, true);
    await open('List');
    await setWidth(page, 340);
    await longPress(page, await point(page, 'pic.png'));
    await page.waitFor(`!!document.querySelector('[data-testid="selection-panel"]')`, 10000);
    await sleep(300);
    // Decision 68's hide order is monotonic in width: Move is already in More at 360 px, so at 340 px it cannot be on the bar.
    const onBar = await page.evaluate(`!!document.querySelector('[data-testid="selection-panel"] button[aria-label="Move to…"]')`);
    check(!onBar, 'at 340 px Move leaves the bar for More');
    const at = await moreMoveCentre(page);
    check(at !== null, 'at 340 px More offers Move to…');
    await tap(page, at);
    const pickOpened = await page.waitFor(`!!document.querySelector('[data-testid="pick"]')`, 10000).then(() => true).catch(() => false);
    check(pickOpened, "at 340 px a tap on More's Move to… opens the destination picker");
    // Close the picker with its Cancel, then restore the 390 px phone and the desktop the next step finds.
    await page.evaluate(`[...document.querySelectorAll('.ant-modal button')].find((b) => b.textContent.trim() === 'Cancel')?.click()`);
    await page.waitFor(`!document.querySelector('[data-testid="pick"]')`, 10000);
    await clearSelection(page);
    await setWidth(page, 390);
    await setPhone(page, false);
  });

  // ---- 2b. a finger's double tap on a folder opens the folder, and not a row the second tap reaches inside it ----
  await step('a double tap on a folder opens the folder only', async () => {
    await setPhone(page, true);
    await open('List');
    const at = await point(page, 'Sub');
    await tap(page, at);
    await sleep(120);
    await tap(page, at);
    const got = await openedName(page);
    const title = await browserTitle(page);
    check(title === 'Sub', `a double tap on the folder Sub opens it (shows ${title || 'nothing'})`);
    check(got === null, `the second tap of a double tap opens no file inside the folder (opened ${got ?? 'nothing'})`);
    if (got !== null) await closePreview(page);
    await setPhone(page, false);
  });

  // ---- 2c. the selection panel on a phone: the count on one line, Clear by name, and Delete in More, marked as destructive ----
  await step('the selection panel is one row on a phone', async () => {
    await setPhone(page, true);
    await open('List');
    await selectByLongPress(page, 'clip.webm');
    await page.waitFor(`!!document.querySelector('[data-testid="selection-panel"]')`, 10000);
    await sleep(300);
    const lines = await page.evaluate(`(() => { const r = document.createRange(); r.selectNodeContents(document.querySelector('[data-testid="selection-panel"] span[aria-live]')); return new Set([...r.getClientRects()].map((x) => Math.round(x.top))).size; })()`);
    check(lines === 1, `the count on a phone's selection panel is one line, with no word split (${lines} lines)`);
    check(await page.evaluate(`!!document.querySelector('[data-testid="selection-panel"] button[aria-label="Clear selection"]')`), "a phone's Clear button keeps its name for a screen reader");
    // Delete is an icon in the panel, in the neutral colour of the others (decision 68); More holds the rest.
    const danger = await page.evaluate(`(() => { const d = [...document.querySelectorAll('[data-testid="selection-panel"] button')].find((b) => b.getAttribute('aria-label') === 'Delete'); return d ? d.classList.contains('ant-btn-dangerous') : null; })()`);
    check(danger === false, `Delete is an icon in the selection panel, not marked as destructive (${danger})`);
    await page.evaluate(`[...document.querySelectorAll('[data-testid="selection-panel"] button')].find((b) => b.getAttribute('aria-label') === 'More').click()`);
    // Details is in the Information submenu (decision 70): the submenu opens on a hover of its title.
    await page.waitFor(`[...document.querySelectorAll('.ant-dropdown-menu-title-content')].some((x) => x.textContent.trim() === 'Information')`, 10000);
    await hoverMenuTitle(page, 'Information');
    await page.waitFor(`[...document.querySelectorAll('.ant-dropdown-menu-title-content')].some((x) => x.textContent.trim() === 'Details')`, 10000);
    await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 });
    await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 });
    await clearSelection(page);
    await setPhone(page, false);
  });

  // ---- 2d. a double click on a row opens it while the selection panel is up, on a short phone window: the panel is on top
  // now, so it covers no row, and the second click reaches the row ----
  await step('a double click on a row opens it on a short phone', async () => {
    await page.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 460, deviceScaleFactor: 1, mobile: true });
    await open('List');
    for (const [name, gap] of [['tone.ogg', 100], ['pic.png', 300]]) {
      const box = await page.evaluate(`(() => {
        const row = document.querySelector(${q(itemSel(name))});
        row.scrollIntoView({ block: 'end' });
        const r = (row.querySelector('bdi') ?? row).getBoundingClientRect();
        return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
      })()`);
      await dblClick(page, box, gap);
      await sleep(900);
      const got = await openedName(page);
      const dialog = await page.evaluate(`[...document.querySelectorAll('.ant-modal-content')].map((d) => d.innerText.split(String.fromCharCode(10))[0]).join('|')`);
      check(got === name, `a double click on ${name}, ${gap} ms apart, opens it (opened ${got ?? 'nothing'}; dialog "${dialog}")`);
      if (got) await closePreview(page);
      // The audio's bar stays after its viewer closes: it sits over the bottom row of this short window, so it ends here.
      await stopMini(page);
      await clearSelection(page);
    }
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
  });

  // ---- 3. a selection moves nothing: the rows keep their place, at desktop and phone width, in English and Hebrew ----
  const layoutCheck = async (label) => {
    for (const view of ['List', 'Tiles']) {
      await step(`selecting keeps the listing still (${label}, ${view})`, async () => {
        await open(view);
        const before = await docTop(page, 'pic.png');
        if (label === 'phone') await selectByLongPress(page, 'clip.webm');
        else await selectByMark(page, 'clip.webm');
        await sleep(300);
        const after = await docTop(page, 'pic.png');
        check(before !== null && after !== null && Math.abs(before - after) < 0.5, `a row does not move when selected (${label}, ${view}: ${before} to ${after})`);
        check(await page.evaluate(`!!document.querySelector('[data-testid="selection-panel"]')`), `the selection panel is on the page (${label}, ${view})`);
      });
    }
  };
  await layoutCheck('desktop');
  await setPhone(page, true);
  await layoutCheck('phone');
  await setPhone(page, false);
  await step('the selection bar in Hebrew', async () => {
    await page.goto(folderURL);
    await setLanguage(page, 'עברית');
    await layoutCheck('Hebrew');
    await setLanguage(page, 'English');
  });

  // ---- 4. the play marks, and the actions they name ----
  await step('the marks and the action labels', async () => {
    await open('List');
    const mark = (name) =>
      page.evaluate(`(() => { const m = document.querySelector(${q(itemSel(name))})?.querySelector('[data-testid="play-mark"]'); return m ? { kind: m.dataset.kind, label: m.textContent.trim(), w: m.getBoundingClientRect().width } : null; })()`);
    const video = await mark('clip.webm');
    check(video && video.kind === 'video' && video.w > 0 && /Video/.test(video.label), `a video's row shows the play mark with its label (${JSON.stringify(video)})`);
    const audio = await mark('tone.ogg');
    check(audio && audio.kind === 'audio', `an audio file's row shows the play mark (${JSON.stringify(audio)})`);
    check((await mark('pic.png')) === null, 'a picture shows no play mark');
    await selectByMark(page, 'clip.webm');
    await sleep(200);
    const videoActs = await allActions(page);
    check(videoActs.includes('Play'), `a selected video offers Play (${videoActs.join(' / ')})`);
    await clearSelection(page);
    await selectByMark(page, 'pic.png');
    await sleep(200);
    check((await allActions(page)).includes('View'), 'a selected picture offers View');
    await clearSelection(page);
    await selectByMark(page, 'notes.txt');
    await sleep(200);
    check((await allActions(page)).includes('Preview'), 'a selected text file offers Preview');
    await clearSelection(page);
  });

  // ---- 5. Enter on a focused row opens it ----
  await step('Enter opens the focused row', async () => {
    await open('List');
    await page.evaluate(`(() => { document.querySelector(${q(itemSel('tone.ogg'))}).focus(); return true; })()`);
    await sleep(100);
    await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13 });
    await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13 });
    const got = await openedName(page);
    check(got === 'tone.ogg', `Enter on the focused row opens tone.ogg (opened ${got ?? 'nothing'})`);
    await closePreview(page);
  });

  // ---- 5b. a mouse's click on a row's mark selects the row, and a second click clears it ----
  // The click is a real one (the browser's own events). Between the capture and the bubble phases of such a click React draws what
  // was changed in the capture phase, and a control it draws then loses the click: a listing must not change state there (decision 128).
  await step('a mouse click on a row mark selects the row and clears it', async () => {
    await open('List');
    const row = itemSel('pic.png');
    // The mark is the row's icon wrapped in a button, always drawn; the click on it is the real one.
    const rect = () => page.evaluate(`(() => { const m = document.querySelector(${q(row)}).querySelector('button.row-mark'); m.scrollIntoView({ block: 'center' }); const r = m.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
    await click(page, await rect());
    const selected = () => page.evaluate(`document.querySelector(${q(row)}).getAttribute('aria-selected') === 'true'`);
    await page.waitFor(`document.querySelector(${q(row)}).getAttribute('aria-selected') === 'true'`, 5000).catch(() => undefined);
    check(await selected(), 'a real mouse click on a row mark selects the row');
    await click(page, await rect());
    await page.waitFor(`document.querySelector(${q(row)}).getAttribute('aria-selected') !== 'true'`, 5000).catch(() => undefined);
    check(!(await selected()), 'a second real mouse click on the mark clears the row');
  });

  // ---- 6. real playback: a video, an audio file and a picture ----
  await step('a video plays', async () => {
    await open('List');
    await dblClick(page, await point(page, 'clip.webm'));
    await page.waitFor(`(() => { const v = document.querySelector('[data-testid="preview"] video'); return !!v && v.readyState >= 2; })()`, 20000);
    await page.evaluate(`document.querySelector('[data-testid="preview"] video').play().then(() => true, () => false)`);
    const first = await page.evaluate(`document.querySelector('[data-testid="preview"] video').currentTime`);
    await page.waitFor(`(() => { const v = document.querySelector('[data-testid="preview"] video'); return !!v && !v.paused && v.currentTime > ${first} + 0.5 && (v.error?.code ?? null) === null; })()`, 10000);
    const v = await page.evaluate(`(() => { const e = document.querySelector('[data-testid="preview"] video'); return { t: e.currentTime, paused: e.paused, err: e.error?.code ?? null }; })()`);
    check(!v.paused && v.t > first + 0.5 && v.err === null, `the video plays: its time moves from ${first.toFixed(2)} to ${v.t.toFixed(2)}`);
    await closePreview(page);
  });
  await step('an audio file plays', async () => {
    await open('List');
    await dblClick(page, await point(page, 'tone.ogg'));
    await page.waitFor(`!!document.querySelector('[data-testid="media-mini"]')`, 20000);
    check(await page.evaluate(`!document.querySelector('[data-testid="preview"]')`), 'desktop audio plays without opening a viewer');
    await page.waitFor(`(() => { const a = document.querySelector('body > div[style*="display: none"] audio'); return !!a && a.readyState >= 2; })()`, 20000);
    await page.evaluate(`document.querySelector('body > div[style*="display: none"] audio').play().then(() => true, () => false)`);
    const first = await page.evaluate(`document.querySelector('body > div[style*="display: none"] audio').currentTime`);
    await page.waitFor(`document.querySelector('body > div[style*="display: none"] audio').currentTime > ${first + 0.5}`, 20000);
    const a = await page.evaluate(`(() => { const e = document.querySelector('body > div[style*="display: none"] audio'); return { t: e.currentTime, paused: e.paused }; })()`);
    check(!a.paused && a.t > first + 0.5, `the audio file plays: its time moves from ${first.toFixed(2)} to ${a.t.toFixed(2)}`);
    await stopMini(page);
  });
  await step('a picture shows', async () => {
    await open('List');
    await dblClick(page, await point(page, 'pic.png'));
    await page.waitFor(`(() => { const i = document.querySelector('[data-testid="preview"] img'); return !!i && i.complete; })()`, 20000);
    const w = await page.evaluate(`document.querySelector('[data-testid="preview"] img').naturalWidth`);
    check(w === 120, `the picture shows at its own width (${w})`);
    await closePreview(page);
  });

  // ---- 6a. Play media (decision 61): the toolbar's button plays the folder on screen, and a folder's right-click menu plays
  // that folder, each from its first audio or video file; a folder with none says so.
  await step('play media', async () => {
    const mkdirIn = (path) => api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path, parents: false });
    await mkdirIn('/media-play');
    await mkdirIn('/media-play/Album');
    await mkdirIn('/media-play/Papers');
    const putIn = async (path, body, type) => rawPut(base, `/api/v1/folders/${teamA}/files?path=${encodeURIComponent(path)}`, accountKey, body, type);
    const tone = await readFile(join(media, 'tone.ogg'));
    const clip = await readFile(join(media, 'clip.webm'));
    await putIn('/media-play/aaa-notes.txt', Buffer.from('not media\n'), 'text/plain');
    await putIn('/media-play/here-1.ogg', tone, 'audio/ogg');
    await putIn('/media-play/here-2.webm', clip, 'video/webm');
    await putIn('/media-play/Album/aaa-cover.txt', Buffer.from('not media\n'), 'text/plain');
    await putIn('/media-play/Album/song-1.ogg', tone, 'audio/ogg');
    await putIn('/media-play/Album/song-2.ogg', tone, 'audio/ogg');
    await putIn('/media-play/Papers/paper.txt', Buffer.from('not media\n'), 'text/plain');
    const playDir = (await api(base, 'GET', `/api/v1/folders/${teamA}/children?path=%2F`, accountKey)).items.find((n) => n.name === 'media-play').id;
    const playURL = `${page.base}/files/${teamA}/${playDir}`;
    const BUTTON = `[data-testid="browser-toolbar"] button[aria-label="Play media"]`;
    const openPlay = async () => {
      await page.evaluate(`localStorage.setItem('selfcloud.files', JSON.stringify({ view: 'list', sort: { key: 'name', dir: 'asc' } }))`);
      await page.goto(playURL);
      await page.waitFor(`!!document.querySelector(${q(itemSel('here-1.ogg'))})`, 15000);
      await clearSelection(page);
    };
    const playing = () => page.evaluate(`(() => {
      const d = document.querySelector('[data-testid="preview"]');
      const mini = document.querySelector('[data-testid="media-mini"]');
      // Videos stay in the viewer; desktop audio starts in the bar, whose queue drawer uses the same playlist.
      return d ? { name: ${MEDIA_NAME}, text: d.querySelector('[data-testid="media-playlist"]')?.textContent ?? '' } : mini ? { name: ${MEDIA_NAME}, text: document.querySelector('.media-mini-drawer [data-testid="media-queue"]')?.textContent ?? '' } : null;
    })()`);
    const openBarQueue = async () => {
      await page.evaluate(`document.querySelector('[data-testid="media-mini"] .media-mini-right .icon-btn-wrap button')?.click()`);
      await page.waitFor(`!!document.querySelector('[data-testid="media-queue"]')`, 10000);
    };
    const menuPlay = async (name) => {
      const at = await point(page, name);
      await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: at.x, y: at.y, button: 'right', buttons: 2, clickCount: 1 });
      await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: at.x, y: at.y, button: 'right', buttons: 0, clickCount: 1 });
      await page.waitFor(`[...document.querySelectorAll('.ant-dropdown-menu-item')].some((i) => i.textContent.trim() === 'Play media')`, 10000);
      await page.evaluate(`[...document.querySelectorAll('.ant-dropdown-menu-item')].find((i) => i.textContent.trim() === 'Play media').click()`);
    };

    await openPlay();
    // Decision 68: Play media is the icon at every width; its name is the label (aria-label) and the tooltip.
    check(await page.evaluate(`(() => { const b = document.querySelector(${q(BUTTON)}); return !!b && b.textContent.trim() === '' && b.getAttribute('aria-label') === 'Play media'; })()`), 'the toolbar shows Play media as an icon, its name as the label, on a wide window');
    if (process.env.SELFCLOUD_E2E_SHOTS) await shot(page, process.env.SELFCLOUD_E2E_SHOTS, 'play-media-desktop-en.png');
    await page.evaluate(`document.querySelector(${q(BUTTON)}).click()`);
    await page.waitFor(`!!document.querySelector('[data-testid="preview"] audio, [data-testid="preview"] video, [data-testid="media-mini"]')`, 20000);
    if (await page.evaluate(`!!document.querySelector('[data-testid="media-mini"]')`)) await openBarQueue();
    const here = await playing();
    // The first on screen, not the first by name: a full run comes here with the sort the sort checks chose, largest first.
    const firstOnScreen = await page.evaluate(`[...document.querySelectorAll('[role="row"][aria-label], [role="option"][aria-label]')].map((e) => e.getAttribute('aria-label')).find((n) => n === 'here-1.ogg' || n === 'here-2.webm')`);
    check(here.name === firstOnScreen, `Play media starts at the first audio or video file on screen (${here.name}, on screen ${firstOnScreen})`);
    check(here.text.includes('here-1.ogg') && here.text.includes('here-2.webm'), `the playlist holds the folder's audio and video (${here.text.slice(0, 120)})`);
    check(!here.text.includes('aaa-notes.txt') && !here.text.includes('Album'), `the playlist holds nothing else (${here.text.slice(0, 120)})`);
    check(firstOnScreen === 'here-1.ogg', `the fixture order starts with audio (${firstOnScreen})`);
    check(await page.evaluate(`!document.querySelector('[data-testid="preview"]')`), 'the mixed folder starts its audio in the bar');
    await page.evaluate(`document.querySelector('.media-mini-drawer [data-testid="media-row"] button.media-title[title="here-2.webm"]')?.click()`);
    await page.waitFor(`!!document.querySelector('[data-testid="preview"] video')`, 15000);
    check(await page.evaluate(`!!document.querySelector('[data-testid="preview"] video')`), 'the mixed queue opens the viewer when it reaches video');
    await closePreview(page);

    await openPlay();
    await menuPlay('Album');
    await page.waitFor(`!!document.querySelector('[data-testid="preview"] audio, [data-testid="preview"] video, [data-testid="media-mini"]')`, 20000);
    if (await page.evaluate(`!!document.querySelector('[data-testid="media-mini"]')`)) await openBarQueue();
    const album = await playing();
    // The two songs are the same size, and a full run comes here sorted by size, so their order is the server's tie order.
    const firstListed = ['song-1.ogg', 'song-2.ogg'].sort((x, y) => album.text.indexOf(x) - album.text.indexOf(y))[0];
    check(album.name === firstListed, `a folder's menu plays that folder from its first audio or video file (${album.name}, first listed ${firstListed})`);
    check(album.text.includes('song-2.ogg') && !album.text.includes('here-1.ogg') && !album.text.includes('aaa-cover.txt'), `the playlist holds that folder's audio and video only (${album.text.slice(0, 120)})`);
    if (await page.evaluate(`!!document.querySelector('[data-testid="media-mini"]')`)) await stopMini(page);
    else await closePreview(page);

    await openPlay();
    await menuPlay('Papers');
    await page.waitFor(`[...document.querySelectorAll('.ant-message-notice')].some((x) => x.textContent.includes('No audio or video in this folder.'))`, 10000);
    check(!(await page.evaluate(`!!document.querySelector('[data-testid="preview"]')`)), 'a folder with no audio or video opens no player');

    // No button where there is nothing to play.
    await page.goto(`${page.base}/files/${teamA}/${(await api(base, 'GET', `/api/v1/folders/${teamA}/children?path=%2Fmedia-play`, accountKey)).items.find((n) => n.name === 'Papers').id}`);
    await page.waitFor(`!!document.querySelector(${q(itemSel('paper.txt'))})`, 15000);
    check(!(await page.evaluate(`!!document.querySelector(${q(BUTTON)})`)), 'a folder with no audio or video has no Play media button');

    // On a phone the button is a 44 pixel icon, and the row still fits at 390 and 320, in English and Hebrew.
    for (const [lang, label] of [['English', 'Play media'], ['עברית', 'הפעלת מדיה']]) {
      await openPlay();
      await setLanguage(page, lang);
      await setPhone(page, true);
      for (const width of [390, 320]) {
        await setWidth(page, width);
        await sleep(400);
        const sel = `[data-testid="browser-toolbar"] button[aria-label=${q(label)}]`;
        const b = await page.evaluate(`(() => { const e = document.querySelector(${q(sel)}); if (!e) return null; const r = e.getBoundingClientRect(); return { w: r.width, h: r.height, l: r.left, r: r.right, text: e.textContent.trim(), scroll: document.documentElement.scrollWidth, inner: innerWidth }; })()`);
        check(b !== null && b.w >= 44 && b.h >= 44, `${lang} at ${width}: Play media is a 44 pixel target (${JSON.stringify(b)})`);
        check(b !== null && b.text === '', `${lang} at ${width}: Play media is an icon on a phone (${b?.text})`);
        check(b !== null && b.l >= 0 && b.r <= b.inner && b.scroll <= b.inner, `${lang} at ${width}: the row fits (${JSON.stringify(b)})`);
        if (process.env.SELFCLOUD_E2E_SHOTS) await shot(page, process.env.SELFCLOUD_E2E_SHOTS, `play-media-phone-${width}-${lang === 'English' ? 'en' : 'he'}.png`);
      }
      await setPhone(page, false);
      await setLanguage(page, 'English');
    }
  });

  // ---- 6b. the picture viewer (decision 60): the page dimmed behind, the picture in the middle and inside the window, its
  // corners rounded, the steps in the bottom's middle, the way out at the top's end. Measured at both widths, in English and
  // Hebrew, in both themes; a click outside closes nothing. Two pictures, one far larger than the window.
  await step('the picture viewer', async () => {
    await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: '/media-pictures', parents: false });
    const putPicture = (name, body) =>
      rawPut(base, `/api/v1/folders/${teamA}/files?path=${encodeURIComponent(`/media-pictures/${name}`)}`, accountKey, body, 'image/png');
    await putPicture('first-wide.png', pngOf(1800, 1100, (x, y) => [(x >> 3) & 255, (y >> 3) & 255, 120]));
    await putPicture('second-tall.png', pngOf(300, 1400, (x, y) => [200, (y >> 3) & 255, (x >> 1) & 255]));
    const pictureDir = (await api(base, 'GET', `/api/v1/folders/${teamA}/children?path=%2F`, accountKey)).items.find((n) => n.name === 'media-pictures').id;
    const measure = () => page.evaluate(`(() => {
      const box = (el) => { if (!el) return null; const r = el.getBoundingClientRect(); return { l: r.left, r: r.right, t: r.top, b: r.bottom, w: r.width, h: r.height }; };
      const root = document.querySelector('.lightbox');
      const img = root?.querySelector('.lightbox-picture img:not(.lightbox-placeholder)');
      const stage = root?.querySelector('.lightbox-stage');
      const close = root?.querySelector('header button');
      return {
        w: innerWidth, h: innerHeight, scroll: document.documentElement.scrollWidth,
        img: box(img), picture: box(root?.querySelector('.lightbox-picture')), natural: img ? { w: img.naturalWidth, h: img.naturalHeight } : null,
        layout: { stage: stage ? { w: stage.clientWidth, h: stage.clientHeight } : null, picture: root?.querySelector('.lightbox-picture') ? { w: root.querySelector('.lightbox-picture').clientWidth, h: root.querySelector('.lightbox-picture').clientHeight, ow: root.querySelector('.lightbox-picture').offsetWidth, oh: root.querySelector('.lightbox-picture').offsetHeight } : null },
        loaded: !!img && img.complete && img.naturalWidth > 0, radius: img ? parseFloat(getComputedStyle(img).borderRadius) : 0,
        close: box(close), steps: box(root?.querySelector('.lightbox-edge')), count: (root?.querySelector('.lightbox-count')?.textContent ?? '').replace(/[\\u2066-\\u2069]/g, ''),
        countBox: box(root?.querySelector('.lightbox-count')), name: box(root?.querySelector('.lightbox-name')), nameText: root?.querySelector('.lightbox-name')?.textContent ?? '',
        zoom: (root?.querySelector('.lightbox-zoom-level')?.textContent ?? '').replace(/[\u2066-\u2069]/g, ''),
        mask: root?.querySelector('.ant-modal-mask') ? getComputedStyle(root.querySelector('.ant-modal-mask')).backgroundColor : '',
        buttons: [...(root?.querySelectorAll('.lightbox-btn') ?? [])].filter((b) => b.getClientRects().length > 0).map((b) => { const r = b.getBoundingClientRect(); return { w: r.width, h: r.height }; }),
      };
    })()`);
    // A wait on the zoom level names the level it saw when it timed out, with the picture's size and the full screen state.
    const waitForZoom = (expression, timeoutMs) => page.waitFor(expression, timeoutMs).catch(async (err) => {
      const seen = await page.evaluate(`(() => {
        const picture = document.querySelector('.lightbox-picture');
        return { level: (document.querySelector('.lightbox-zoom-level')?.textContent ?? '').replace(/[\\u2066-\\u2069]/g, ''), picture: picture ? picture.clientWidth + 'x' + picture.clientHeight : null, fullscreen: !!document.fullscreenElement };
      })()`, 5000).catch((e) => `unknown (${e.message})`);
      throw new Error(`${err.message}; the zoom level was ${JSON.stringify(seen)}`);
    });
    // The level reads the fit of the picture as it is laid out now. The viewer refits a render after its layout changes (the
    // comments closing), so a step taken before that starts from the old fit.
    const atFit = `(() => {
      const root = document.querySelector('.lightbox');
      const image = root?.querySelector('.lightbox-picture img:not(.lightbox-placeholder)');
      const picture = root?.querySelector('.lightbox-picture')?.getBoundingClientRect();
      if (!image?.naturalWidth || !picture) return false;
      const expected = Math.round(Math.min(picture.width / image.naturalWidth, (picture.height - 32) / image.naturalHeight) * 100);
      return Number.parseInt((root.querySelector('.lightbox-zoom-level')?.textContent ?? '').replace(/[\\u2066-\\u2069]/g, ''), 10) === expected;
    })()`;
    const measureCommentArrows = () => page.evaluate(`(() => {
      const box = (el) => { if (!el) return null; const r = el.getBoundingClientRect(); return { l: r.left, r: r.right, t: r.top, b: r.bottom }; };
      const root = document.querySelector('.lightbox');
      const stage = root?.querySelector('.lightbox-stage');
      const main = root?.querySelector('.lightbox-main');
      const picture = root?.querySelector('.lightbox-picture');
      const panel = root?.querySelector('.lightbox-comments');
      const previous = root?.querySelector('.lightbox-prev');
      const next = root?.querySelector('.lightbox-next');
      const arrows = [previous, next].map(box);
      const ordered = arrows.slice().sort((a, b) => a.l - b.l);
      const overlaps = (a, b) => a.l < b.r && a.r > b.l && a.t < b.b && a.b > b.t;
      const stageBox = box(stage), mainBox = box(main), pictureBox = box(picture), panelBox = box(panel);
      return {
        stage: stageBox, main: mainBox, picture: pictureBox, panel: panelBox, arrows,
        offsetParentIsMain: previous?.parentElement?.offsetParent?.classList?.contains('lightbox-main') === true,
        containerIncludesPanel: !!mainBox && !!panelBox && mainBox.l <= panelBox.l && mainBox.r >= panelBox.r,
        insideStage: arrows.every((a) => a && a.l >= stageBox.l && a.r <= stageBox.r && a.t >= stageBox.t && a.b <= stageBox.b),
        outsidePanel: arrows.every((a) => a && !overlaps(a, panelBox)),
        insidePicture: arrows.every((a) => a && a.l >= pictureBox.l && a.r <= pictureBox.r),
        edgeGaps: [ordered[0].l - pictureBox.l, pictureBox.r - ordered[1].r],
      };
    })()`);
    const pictureReady = (name) =>
      page.waitFor(`(() => { const r = document.querySelector('.lightbox'); const i = r?.querySelector('.lightbox-picture img:not(.lightbox-placeholder)'); return !!i && i.complete && i.naturalWidth > 0 && r.querySelector('.lightbox-name')?.textContent === ${q(name)}; })()`, 20000);
    // Antd's own transitions move and size things for 0.2 seconds, so nothing is measured or pictured during them. The wait is for
    // the viewer's own animations to end (fu3b: a fixed 400 ms could end before a slow transition did, under load).
    const settle = () =>
      page.waitFor(
        `document.getAnimations().every((a) => a.playState !== 'running' || !a.effect?.target?.closest?.('.ant-modal-root, .lightbox, .ant-drawer'))`,
        10000,
      );
    const shotDir = process.env.SELFCLOUD_E2E_SHOTS;
    if (shotDir) await mkdir(shotDir, { recursive: true });
    for (const [lang, theme, oneOfTwo, twoOfTwo, rtl, phone] of [
      ['English', 'Light', '1 of 2', '2 of 2', false, false],
      ['English', 'Light', '1 of 2', '2 of 2', false, true],
      ['עברית', 'Dark', '1 מתוך 2', '2 מתוך 2', true, false],
      ['עברית', 'Dark', '1 מתוך 2', '2 מתוך 2', true, true],
    ]) {
          const tag = `${lang === 'English' ? 'en' : 'he'}-${theme.toLowerCase()}-${phone ? 'phone' : 'desktop'}`;
          // The theme switch is read in English and is on the desktop's top bar, so both are set before the window narrows.
          await page.goto(`${page.base}/files/${teamA}/${pictureDir}`);
          await page.waitFor(`!!document.querySelector(${q(itemSel('first-wide.png'))})`, 15000);
          await setLanguage(page, 'English');
          await setTheme(page, theme);
          await setLanguage(page, lang);
          await setPhone(page, phone);
          await sleep(400);
          await clearSelection(page);
          const at = await point(page, 'first-wide.png');
          if (phone) await tap(page, at);
          else await dblClick(page, at);
          await pictureReady('first-wide.png');
          await settle();
          await waitForZoom(atFit, 5000).catch(() => undefined);
          const a = await measure();
          const initialFit = Math.round(Math.min(a.picture.w / a.natural.w, (a.picture.h - 32) / a.natural.h) * 100);
          check(Number.parseInt(a.zoom, 10) === initialFit, `${tag}: opens at fit (${a.zoom}; expected ${initialFit}% from ${a.picture.w}x${a.picture.h} and ${a.natural.w}x${a.natural.h}; layout ${JSON.stringify(a.layout)})`);
          check(a.loaded, `${tag}: the picture has loaded`);
          check(a.mask.startsWith('rgba(0, 0, 0, 0.9'), `${tag}: the page behind is dimmed (${a.mask})`);
          check(a.radius > 0, `${tag}: the picture's corners are rounded (${a.radius})`);
          check(a.scroll <= a.w, `${tag}: the page is no wider than its window (${a.scroll} of ${a.w})`);
          check(a.img.l >= 0 && a.img.r <= a.w && a.img.t >= 0 && a.img.b <= a.h, `${tag}: a picture larger than the window stays inside it (${JSON.stringify(a.img)})`);
          check(Math.abs((a.img.l + a.img.r) / 2 - a.w / 2) <= 1, `${tag}: the picture is centred (${JSON.stringify({ img: a.img, picture: a.picture, natural: a.natural })} in ${a.w})`);
          check(a.count === oneOfTwo, `${tag}: the count reads ${oneOfTwo} (${a.count})`);
          check(Math.abs((a.countBox.l + a.countBox.r) / 2 - a.w / 2) <= 2, `${tag}: the count is in the bottom's middle (${JSON.stringify(a.countBox)} in ${a.w})`);
          check(a.close.b <= a.img.b && a.close.t >= 0, `${tag}: the way out stays in the viewer (${JSON.stringify(a.close)} and ${JSON.stringify(a.img)})`);
          check(a.steps.t >= 0 && a.steps.b <= a.h, `${tag}: the edge steps stay in the viewer (${JSON.stringify(a.steps)} in ${a.h})`);
          check(a.name.b <= a.h && a.name.l >= 0 && a.name.r <= a.w, `${tag}: the name is in the window (${JSON.stringify(a.name)})`);
          check(rtl ? a.close.r >= a.w - 80 : a.close.l <= 80, `${tag}: the close button is at the toolbar's start (${JSON.stringify(a.close)} in ${a.w})`);
          if (phone) {
            // Measured idle and again with the focus on each: antd moves things in those states.
            for (const b of a.buttons) check(b.w >= 44 && b.h >= 44, `${tag}: each button is a 44 pixel target (${JSON.stringify(a.buttons)})`);
            await page.evaluate(`document.querySelector('.lightbox header button').focus()`);
            await settle();
            const focused = await measure();
            for (const b of focused.buttons) check(b.w >= 44 && b.h >= 44, `${tag}: a button stays a 44 pixel target with the focus on it (${JSON.stringify(focused.buttons)})`);
            await page.evaluate(`document.activeElement?.blur()`);
          }
          if (shotDir) await shot(page, shotDir, `lightbox-${tag}.png`);
          if (shotDir && tag === 'en-light-desktop') await shot(page, shotDir, 'iv1-desktop-en-light-fit.png');
          if (tag === 'en-light-desktop') {
            const expectedInitialFit = Math.round(Math.min(a.picture.w / a.natural.w, (a.picture.h - 32) / a.natural.h) * 100);
            check(Number.parseInt(a.zoom, 10) === expectedInitialFit, `iv1: opens at fit (${a.zoom}; expected ${expectedInitialFit}% from picture ${a.picture.w}x${a.picture.h} and image ${a.natural.w}x${a.natural.h})`);
            const zoomPoint = { x: Math.round((a.img.l + a.img.r) / 2), y: Math.round((a.img.t + a.img.b) / 2) };
            await page.send('Input.dispatchMouseEvent', { type: 'mouseWheel', ...zoomPoint, deltaX: 0, deltaY: -100 });
            await waitForZoom(`document.querySelector('.lightbox-zoom-level')?.textContent !== ${q(a.zoom)}`, 5000);
            const wheeled = await measure();
            check(Number.parseInt(wheeled.zoom, 10) > Number.parseInt(a.zoom, 10) && wheeled.img.w > a.img.w, `iv1: wheel zoom raises the level and grows the image (${a.zoom} -> ${wheeled.zoom})`);
            check(Math.abs((wheeled.img.l + wheeled.img.r) / 2 - zoomPoint.x) <= 2 && Math.abs((wheeled.img.t + wheeled.img.b) / 2 - zoomPoint.y) <= 2, `iv1: wheel zoom stays around the pointer (${JSON.stringify(wheeled.img)} around ${JSON.stringify(zoomPoint)})`);
            for (let n = 0; n < 12; n += 1) {
              if (await page.evaluate(`(() => { if (document.querySelector('.lightbox-zoom-level')?.textContent === '200%') return true; document.querySelector('[aria-label="Zoom in"]')?.click(); return false; })()`)) break;
            }
            await waitForZoom(`document.querySelector('.lightbox-zoom-level')?.textContent === '200%'`, 5000);
            const beforeDrag = await measure();
            await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: zoomPoint.x, y: zoomPoint.y });
            await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: zoomPoint.x, y: zoomPoint.y, button: 'left', buttons: 1 });
            await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: zoomPoint.x + 50, y: zoomPoint.y + 30, button: 'left', buttons: 1 });
            await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: zoomPoint.x + 50, y: zoomPoint.y + 30, button: 'left' });
            await page.waitFor(`(() => { const r = document.querySelector('.lightbox-picture img:not(.lightbox-placeholder)')?.getBoundingClientRect(); return !!r && (Math.abs(r.left - ${beforeDrag.img.l}) > 5 || Math.abs(r.top - ${beforeDrag.img.t}) > 5); })()`, 5000);
            const afterDrag = await measure();
            check(Math.abs(afterDrag.img.l - beforeDrag.img.l) > 5 || Math.abs(afterDrag.img.t - beforeDrag.img.t) > 5, `iv1: drag pans the zoomed picture (${beforeDrag.img.l},${beforeDrag.img.t} -> ${afterDrag.img.l},${afterDrag.img.t})`);
            if (shotDir) await shot(page, shotDir, 'iv1-desktop-en-light-200-corner.png');
            await page.evaluate(`document.querySelector('.lightbox-stage')?.focus()`);
            await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: '0', code: 'Digit0', windowsVirtualKeyCode: 48 });
            await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: '0', code: 'Digit0', windowsVirtualKeyCode: 48 });
            await waitForZoom(`document.querySelector('.lightbox-zoom-level')?.textContent !== '200%'`, 5000);
            const fitted = await measure();
            const expectedFit = Math.round(Math.min(fitted.picture.w / fitted.natural.w, (fitted.picture.h - 32) / fitted.natural.h) * 100);
            check(Number.parseInt(fitted.zoom, 10) === expectedFit, `iv1: 0 returns to fit (${fitted.zoom}; expected ${expectedFit}% from picture ${fitted.picture.w}x${fitted.picture.h} and image ${fitted.natural.w}x${fitted.natural.h})`);
            await page.evaluate(`(() => { const root = document.documentElement; window.print = () => { root.dataset.iv1PrintClass = String(root.classList.contains('lightbox-print')); window.dispatchEvent(new Event('afterprint')); }; })()`);
            await page.evaluate(`document.querySelector('[aria-label="Print"]')?.click()`);
            const print = await page.evaluate(`({ set: document.documentElement.dataset.iv1PrintClass, removed: !document.documentElement.classList.contains('lightbox-print') })`);
            check(print.set === 'true' && print.removed, `iv1: print set and removed the print class (${JSON.stringify(print)})`);
            const fullscreenAllowed = await page.evaluate(`document.fullscreenEnabled === true && typeof document.querySelector('.lightbox-stage')?.requestFullscreen === 'function'`);
            if (fullscreenAllowed) {
              await page.evaluate(`(() => { const stage = document.querySelector('.lightbox-stage'); const request = stage.requestFullscreen.bind(stage); stage.requestFullscreen = () => { document.documentElement.dataset.iv1FullscreenTarget = String(stage.classList.contains('lightbox-stage')); return request(); }; })()`);
              await page.evaluate(`document.querySelector('[aria-label="Full screen"]')?.click()`);
              await page.waitFor(`document.documentElement.dataset.iv1FullscreenTarget === 'true' || document.fullscreenElement === document.querySelector('.lightbox-stage')`, 5000);
              const enteredFullscreen = await page.evaluate(`document.fullscreenElement === document.querySelector('.lightbox-stage')`);
              check(await page.evaluate(`document.documentElement.dataset.iv1FullscreenTarget === 'true'`), 'iv1: Full screen requests the stage');
              if (enteredFullscreen) {
                await page.waitFor(`!!document.querySelector('[aria-label="Exit full screen"]')`, 5000);
                await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
                await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
                await page.waitFor(`document.fullscreenElement === null`, 5000);
                check(await page.evaluate(`!!document.querySelector('[data-testid="preview"]')`), 'iv1: Escape leaves full screen before closing the viewer');
              }
            } else check(!(await page.evaluate(`!!document.querySelector('[aria-label="Full screen"]')`)), 'iv1: Full screen is hidden when unsupported');
            const beforeComments = await measure();
            await page.evaluate(`document.querySelector('.lightbox-comment')?.click()`);
            await page.waitFor(`!!document.querySelector('.lightbox-comments .comments-panel')`, 10000);
            await settle();
            const withComments = await measure();
            check(withComments.img.w < beforeComments.img.w, `iv1: comments reserve room beside the picture (${beforeComments.img.w} -> ${withComments.img.w})`);
            const commentArrows = await measureCommentArrows();
            check(commentArrows.offsetParentIsMain && commentArrows.containerIncludesPanel, `iv1: the browser confirms the arrows' containing block includes the comments panel (${JSON.stringify(commentArrows)})`);
            check(commentArrows.insideStage && commentArrows.outsidePanel, `iv1: both arrows stay inside the stage and outside the comments panel (${JSON.stringify(commentArrows)})`);
            check(commentArrows.insidePicture && commentArrows.edgeGaps.every((gap) => Math.abs(gap - 8) <= 2) && Math.abs(commentArrows.edgeGaps[0] - commentArrows.edgeGaps[1]) <= 2, `iv1: the arrows mirror each other 8 px inside the picture edges (${JSON.stringify(commentArrows)})`);
            if (shotDir) await shot(page, shotDir, 'iv1-desktop-en-light-comments.png');
            await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
            await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
            await page.waitFor(`!document.querySelector('.lightbox-comments')`, 5000);
            check(await page.evaluate(`document.activeElement?.classList?.contains('lightbox-comment') === true`), 'iv1: Escape closes comments and returns focus to Comment');
            await page.evaluate(`document.querySelector('.lightbox-stage')?.focus()`);
            if (shotDir) await shot(page, shotDir, 'iv1-desktop-en-light-comments-closed.png');
          }
          if (phone && ((lang === 'English' && theme === 'Light') || (lang === 'עברית' && theme === 'Dark'))) {
            await page.evaluate(`document.querySelector('.lightbox-comment')?.click()`);
            await page.waitFor(`!!document.querySelector('.lightbox-comments-sheet .ant-drawer-content .comments-panel')`, 10000);
            await settle();
            if (shotDir) await shot(page, shotDir, `iv1-phone-${lang === 'English' ? 'en-light' : 'he-dark'}-comments.png`);
            await page.evaluate(`document.querySelector('.lightbox-comments-sheet [data-sentinel="end"]')?.focus()`);
            await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 });
            await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 });
            await page.waitFor(`document.activeElement?.classList?.contains('lightbox-comment')`, 5000);
            check(await page.evaluate(`document.activeElement?.classList?.contains('lightbox-comment') === true`), 'iv1: Tab can leave the comments sheet and return to the toolbar');
            await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
            await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
            await page.waitFor(`!document.querySelector('.lightbox-comments-sheet .ant-drawer-content')`, 5000);
          }
          if (!phone && lang === 'עברית' && theme === 'Dark') {
            await page.evaluate(`document.querySelector('.lightbox-comment')?.click()`);
            await page.waitFor(`!!document.querySelector('.lightbox-comments .comments-panel')`, 10000);
            await settle();
            const commentArrows = await measureCommentArrows();
            check(commentArrows.offsetParentIsMain && commentArrows.containerIncludesPanel, `iv1: the browser confirms the Hebrew arrows' containing block includes the comments panel (${JSON.stringify(commentArrows)})`);
            check(commentArrows.insideStage && commentArrows.outsidePanel, `iv1: Hebrew arrows stay inside the stage and outside the comments panel (${JSON.stringify(commentArrows)})`);
            check(commentArrows.insidePicture && commentArrows.edgeGaps.every((gap) => Math.abs(gap - 8) <= 2) && Math.abs(commentArrows.edgeGaps[0] - commentArrows.edgeGaps[1]) <= 2, `iv1: Hebrew arrows mirror each other 8 px inside the picture edges (${JSON.stringify(commentArrows)})`);
            if (shotDir) await shot(page, shotDir, 'iv1-desktop-he-dark-comments.png');
            await page.evaluate(`document.querySelector('.lightbox-comment')?.click()`);
            await page.waitFor(`!document.querySelector('.lightbox-comments')`, 5000);
            await settle();
            if (shotDir) await shot(page, shotDir, 'iv1-desktop-he-dark-comments-closed.png');
          }
          // A click on the dimmed page outside the picture closes nothing.
          await click(page, { x: Math.round(a.w / 2), y: 30 });
          await settle();
          check((await measure()).nameText === 'first-wide.png', `${tag}: a click outside the picture closes nothing`);
          // A step resets zoom to the new picture's fit.
          if (!phone) {
            await waitForZoom(atFit, 5000);
            for (let n = 0; n < 2; n += 1) {
              // The level is read and Zoom in clicked in one go, so nothing changes the level between the two.
              const level = await page.evaluate(`(() => {
                const level = Number.parseInt((document.querySelector('.lightbox-zoom-level')?.textContent ?? '').replace(/[\\u2066-\\u2069]/g, ''), 10);
                [...document.querySelectorAll('.lightbox-toolbar .desktop-control')].at(-1)?.click();
                return level;
              })()`);
              const expected = ZOOM_STEPS.find((step) => step > level) ?? 800;
              await waitForZoom(`Number.parseInt((document.querySelector('.lightbox-zoom-level')?.textContent ?? '').replace(/[\\u2066-\\u2069]/g, ''), 10) === ${expected}`, 5000);
            }
          }
          await page.evaluate(`document.querySelector('.lightbox-next').click()`);
          await pictureReady('second-tall.png');
          await settle();
          const b = await measure();
          check(b.count === twoOfTwo, `${tag}: the count reads ${twoOfTwo} after a step (${b.count})`);
          const expectedStepFit = Math.round(Math.min(b.picture.w / b.natural.w, (b.picture.h - 32) / b.natural.h) * 100);
          check(Number.parseInt(b.zoom, 10) === expectedStepFit, `${tag}: stepping resets zoom to fit (${b.zoom}; expected ${expectedStepFit}% from ${b.picture.w}x${b.picture.h} and ${b.natural.w}x${b.natural.h}; layout ${JSON.stringify(b.layout)})`);
          check(b.img.t >= 0 && b.img.b <= b.h && b.img.l >= 0 && b.img.r <= b.w, `${tag}: a tall picture stays inside the window (${JSON.stringify(b.img)})`);
          const disabled = await page.evaluate(`[...document.querySelectorAll('.lightbox-edge')].map((x) => x.disabled)`);
          check(disabled[0] === false && disabled[1] === true, `${tag}: the last picture has no next step (${JSON.stringify(disabled)})`);
          if (shotDir) await shot(page, shotDir, `lightbox-${tag}-2.png`);
          // Escape closes.
          await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
          await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
          await page.waitFor(`!document.querySelector('[data-testid="preview"]')`, 10000);
          if (phone) await setPhone(page, false);
    }
    await setTheme(page, 'Light').catch(() => undefined);
    await setLanguage(page, 'English').catch(() => undefined);
  });

  // ---- 7. a long video keeps playing when its link ends. The browser's first range is answered from this run, with the
  // start of the file, so the browser needs the rest after the link has ended. Its next range for that link is held
  // until the link is over, and the server refuses it; the player then asks for a new link and goes on from where it was.
  // The app is told the short life through the server's max_ttl_seconds answer, as with a lower maximum: a request for
  // more than SHORT_TTL is refused with 400, and the app asks again for SHORT_TTL. So it knows the link lives 6 s, the
  // link is not fresh (isFresh needs 60 s or more), and the renewal path runs.
  await step('a video keeps playing past its link', async () => {
    await open('List');
    const bytes = await readFile(join(media, 'clip.webm'));
    const PIECE = 24 * 1024;
    let piece = false;
    let heldLink = null;
    let heldEnd = 0;
    linkHook = async (p) => {
      const req = p.request;
      if (req.method === 'POST' && /\/api\/v1\/nodes\/[^/]+\/links$/.test(req.url)) {
        const body = JSON.parse(req.postData || '{}');
        if (body.ttl > SHORT_TTL) {
          const refusal = {
            error: { code: 'invalid_request', message: `ttl may be at most ${SHORT_TTL} seconds`, details: { max_ttl_seconds: SHORT_TTL } },
          };
          shortLinkRefused.n++;
          await page.send('Fetch.fulfillRequest', {
            requestId: p.requestId,
            responseCode: 400,
            responseHeaders: [{ name: 'Content-Type', value: 'application/json' }],
            body: Buffer.from(JSON.stringify(refusal)).toString('base64'),
          });
          return;
        }
        body.ttl = SHORT_TTL;
        page.mintTimes.push(Date.now());
        await page.send('Fetch.continueRequest', { requestId: p.requestId, postData: Buffer.from(JSON.stringify(body)).toString('base64') });
        return;
      }
      const range = req.headers?.Range ?? req.headers?.range ?? '';
      if (req.method === 'GET' && !piece && range === 'bytes=0-') {
        piece = true;
        heldLink = req.url;
        heldEnd = page.mintTimes[page.mintTimes.length - 1] + SHORT_TTL * 1000;
        await page.send('Fetch.fulfillRequest', {
          requestId: p.requestId,
          responseCode: 206,
          responseHeaders: [
            { name: 'Content-Type', value: 'video/webm' },
            { name: 'Accept-Ranges', value: 'bytes' },
            { name: 'Content-Range', value: `bytes 0-${PIECE - 1}/${bytes.length}` },
            { name: 'Content-Length', value: String(PIECE) },
          ],
          body: bytes.subarray(0, PIECE).toString('base64'),
        });
        return;
      }
      if (req.method === 'GET' && req.url === heldLink && Date.now() < heldEnd + 1500) {
        await sleep(heldEnd + 1500 - Date.now());
      }
      await page.send('Fetch.continueRequest', { requestId: p.requestId });
    };
    try {
      await page.send('Fetch.enable', {
        patterns: [
          { urlPattern: '*/api/v1/links/*', requestStage: 'Request' },
          { urlPattern: '*/api/v1/nodes/*/links', requestStage: 'Request' },
        ],
      });
      const before = page.mintTimes.length;
      await dblClick(page, await point(page, 'clip.webm'));
      await page.waitFor(`(() => { const v = document.querySelector('[data-testid="preview"] video'); return !!v && v.readyState >= 1; })()`, 30000);
      await page.evaluate(`document.querySelector('[data-testid="preview"] video').play().then(() => true, () => false)`);
      // Playback runs on past the first link's end.
      await page.waitFor(`(() => { const v = document.querySelector('[data-testid="preview"] video'); return !!v && v.currentTime > ${SHORT_TTL + 2}; })()`, 30000);
      check(page.mintTimes.length > before, `the player asked for a new link once the first one had ended (${page.mintTimes.length - before} asked)`);
      const a = await page.evaluate(`(() => { const v = document.querySelector('[data-testid="preview"] video'); return { t: v.currentTime, paused: v.paused, err: v.error?.code ?? null }; })()`);
      await page.waitFor(`(() => { const v = document.querySelector('[data-testid="preview"] video'); return !!v && !v.paused && v.currentTime > ${a.t} + 0.5 && v.currentTime > ${SHORT_TTL} && (v.error?.code ?? null) === null; })()`, 10000);
      const b = await page.evaluate(`(() => { const v = document.querySelector('[data-testid="preview"] video'); return { t: v.currentTime, paused: v.paused, err: v.error?.code ?? null }; })()`);
      check(a.err === null && !b.paused && b.t > a.t + 0.5 && b.t > SHORT_TTL, `the video keeps playing past its link: ${a.t.toFixed(2)} to ${b.t.toFixed(2)}`);
      check(!(await page.evaluate(`!!document.querySelector('[data-testid="preview"] [role="alert"]')`)), 'no error is shown while the link is renewed');
      check((page.expectedAnswers.get('link ended')?.length ?? 0) >= 1, 'the server refused the request for the ended link, and the browser logged it');
    } finally {
      linkHook = null;
      await page.send('Fetch.disable');
    }
    await closePreview(page);
  });

  // ---- 8. a file this browser cannot play says so, offers Download, and is not asked for again ----
  await step('a file the browser cannot play says so', async () => {
    await open('List');
    const before = linkMints();
    await dblClick(page, await point(page, 'broken.mp4'));
    try {
      await page.waitFor(`!!document.querySelector('[data-testid="preview"] [role="alert"]')`, 20000);
    } catch (err) {
      const state = await page.evaluate(`(() => { const v = document.querySelector('[data-testid="preview"] video'); return { video: v ? { src: v.getAttribute('src'), err: v.error?.code ?? null, ready: v.readyState, network: v.networkState } : null, text: (document.querySelector('[data-testid="preview"]')?.innerText ?? '').slice(0, 200) }; })()`);
      throw new Error(`${err.message}; mints ${linkMints() - before}; ${JSON.stringify(state)}`);
    }
    await sleep(1500);
    const msg = await page.evaluate(`document.querySelector('[data-testid="preview"] [role="alert"]')?.textContent ?? ''`);
    check(/can.?t play this format/i.test(msg), `a broken video says this browser cannot play it (${msg})`);
    check((await page.evaluate(`[...document.querySelectorAll('[data-testid="preview"] button')].map((b) => b.textContent.trim() || b.getAttribute('aria-label'))`)).includes('Download'), 'the card offers Download');
    // One link in all: the preview's link fails as a format well within half its life, so it has not ended, and the format
    // is the cause. No renewal is asked for (isFresh in lib/files/media.ts).
    check(linkMints() - before === 1, `the broken file asked for ${linkMints() - before} links, not the one it should (no renewal)`);
    await closePreview(page);
  });

  // ---- 9. the address a share mail uses opens the video too ----
  await step('the node address opens a video', async () => {
    await page.goto(`${page.base}/n/${clipID}`);
    await page.waitFor(`!!document.querySelector('[data-testid="preview"] video')`, 20000);
    await page.evaluate(`document.querySelector('[data-testid="preview"] video').pause()`);
  });

  // The player and its playlist (slice x1): own controls, keys, queue, paging, skips and the link count.
  await playerChecks(h, { page, base, accountKey, teamA, linkMints, setTheme });

  // With SELFCLOUD_E2E_SHOTS set to a folder, the run also saves the listing with a selection and a playing video, at
  // desktop and phone width, in light and dark, in English and Hebrew. Nothing is checked in this step.
  if (process.env.SELFCLOUD_E2E_SHOTS) {
    await shots(page, { folderURL, dir: process.env.SELFCLOUD_E2E_SHOTS });
  }

  // The checks after this one expect the desktop window and no selection, and no listener of this section on paused requests.
  page.off('Fetch.requestPaused', onPaused);
  await setPhone(page, false);
  await page.goto(folderURL).catch(() => undefined);
  if (failures.length > 0) throw new Error(`${failures.length} media check(s) failed: ${failures.join(' | ')}`);
}
