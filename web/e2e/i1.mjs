// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice i1: icons first, without borders (decision 68). A member's browser, at 1280 wide in English and light, is checked for:
// the file and folder icons take their colours by type (a folder grey, a PDF, an image, audio and video red, a text file
// blue, a spreadsheet green); the selection bar is a borderless pill, its clear icon first, then the count, with the action
// icons started right after the count, then More, and each icon names itself and shows its tooltip on hover; the viewer's
// header and the desktop audio bar has borderless icons with names without opening a viewer; the top bar is the language, theme and account icons, and
// their menus open with their words; at 390 px the bar's icons are 44 pixels, with no sideways scroll; in Hebrew the bar is
// mirrored; in dark the colours hold. The folder and its files are removed before the section ends, and the language, theme,
// viewport and view are put back. With SELFCLOUD_E2E_SHOTS set (a folder), the run also saves the pictures named in the brief.
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { accountName, hoverOver, longPress, point, setLanguage, setPhone, setTheme, shot, sleep, tooltipsClosed } from './media.mjs';
import { accountKeyboardChecks, longAddressChecks } from './accountKeys.mjs';

const q = (v) => JSON.stringify(v);
// The song is a real Ogg file, so the player keeps its controls: a file the browser cannot play shows a message in their place.
const MEDIA = fileURLToPath(new URL('./media/', import.meta.url));
// A 1 by 1 PNG: enough for the picture's icon; the thumbnail may fail, and nothing here reads it.
const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==', 'base64');
const RED = 'rgb(225, 89, 80)';
const BLUE = 'rgb(55, 133, 235)';
const GREEN = 'rgb(63, 149, 90)';
const GREY = 'rgb(129, 134, 139)';
const SELECTION = '[data-testid="selection-panel"]';

// rowSel is the listing row of a name.
const rowSel = (name) => `[role="row"][aria-label="${name.replace(/["\\]/g, '\\$&')}"]`;

// tipAfter moves the pointer over the element and returns the text of the tooltip that opens (empty when none does).
async function tipAfter(page, selector) {
  await hoverOver(page, selector);
  await page.waitFor(`[...document.querySelectorAll('.ant-tooltip:not(.ant-tooltip-hidden)')].some((t) => t.textContent.trim() !== '')`, 5000).catch(() => undefined);
  const text = await page.evaluate(`[...document.querySelectorAll('.ant-tooltip:not(.ant-tooltip-hidden)')].map((t) => t.textContent.trim()).filter(Boolean).join('|')`);
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 0, y: 0, button: 'none', buttons: 0 });
  await sleep(250);
  return text;
}

// boxes reads the window's boxes of the elements a selector finds, in order, with their names and computed borders.
// A disabled icon is wrapped in a span (IconButton), so the wrapper's button is the one measured.
const boxes = (page, selector) =>
  page.evaluate(`[...document.querySelectorAll(${q(selector)})].map((wrap) => {
    const el = wrap.matches('span.icon-btn-wrap') ? wrap.querySelector('button') : wrap;
    const r = el.getBoundingClientRect();
    const s = getComputedStyle(el);
    return { slot: wrap.getAttribute('data-slot'), name: el.getAttribute('aria-label') ?? el.textContent.trim(), text: el.textContent.trim(), l: r.left, r: r.right, t: r.top, w: r.width, h: r.height, color: s.color, bw: [s.borderTopWidth, s.borderRightWidth, s.borderBottomWidth, s.borderLeftWidth], bc: s.borderTopColor, disabled: el.disabled === true || el.getAttribute('aria-disabled') === 'true' };
  })`);

// tileColour reads the background of a file's coloured square in its row, or null when the row has none.
const tileColour = (page, name) =>
  page.evaluate(`(() => {
    const row = document.querySelector(${q(rowSel(name))}) ?? document.querySelector(${q(`[role="option"][aria-label="${name}"]`)});
    const sq = row?.querySelector('.icon-tile');
    return sq ? getComputedStyle(sq).backgroundColor : null;
  })()`);
const folderColour = (page, name) =>
  page.evaluate(`(() => { const row = document.querySelector(${q(rowSel(name))}); const svg = row?.querySelector('svg.kind-folder'); return svg ? getComputedStyle(svg).color : null; })()`);

// menuItems is the text of the open menu's items, with the menu closed again.
const openMenuItems = (page) => page.evaluate(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].map((x) => x.textContent.trim())`);
async function closeMenus(page) {
  await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 });
  await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 });
  await sleep(300);
}

// Decision 95: the account menu's "Signed in as" is a header, not a disabled item. accountHeaderInfo reads, from the open account menu,
// the header's label and email colours, the colour it is drawn on, the menu's own ground, the disabled items, the focusable parts of
// the header, the menu's name, and the email's bdi and ellipsis.
const accountHeaderInfo = (page) => page.evaluate(`(() => {
  const pop = '.ant-dropdown:not(.ant-dropdown-hidden)';
  const email = document.querySelector(pop + ' .account-menu-who');
  if (!email) return null;
  const label = email.previousElementSibling;
  // The header is the group's title: its focusable parts are counted inside the title, not in the group's items.
  const frame = email.closest('.ant-dropdown-menu-item-group-title') || email.parentElement;
  const menu = document.querySelector(pop + ' ul[role="menu"]');
  const named = menu ? (menu.getAttribute('aria-labelledby') || '').split(' ').map((id) => (document.getElementById(id) || {}).textContent || '').join(' ') : '';
  return {
    label: getComputedStyle(label).color,
    email: getComputedStyle(email).color,
    ground: menu ? getComputedStyle(menu).backgroundColor : '',
    groupGround: getComputedStyle(frame).backgroundColor,
    hidden: !!email.closest('[aria-hidden="true"]'),
    labelAt: (() => { const r = label.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })(),
    disabledItems: document.querySelectorAll(pop + ' [role="menuitem"][aria-disabled="true"]').length,
    headerFocusable: frame.querySelectorAll('a, button, input, [tabindex]').length,
    bdi: !!email.querySelector('bdi'),
    named,
    text: label.textContent.trim() + ' ' + email.textContent.trim(),
    title: email.title,
    overflow: getComputedStyle(email).textOverflow,
  };
})()`);

// contrastOf is the WCAG ratio of two colours as the browser reports them (rgb() or rgba()).
function contrastOf(a, b) {
  const lum = (css) => {
    const [r, g, bl] = css.match(/[\d.]+/g).slice(0, 3).map((v) => {
      const c = Number(v) / 255;
      return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
    });
    return 0.2126 * r + 0.7152 * g + 0.0722 * bl;
  };
  const [hi, lo] = [lum(a), lum(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

// keyPress sends one key to the page as a keyboard does.
async function keyPress(page, key, code, vk) {
  const text = key === 'Enter' ? '\r' : undefined;
  await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key, code, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk, text });
  await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key, code, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk });
  await sleep(250);
}

// checkAccountHeader measures the open account menu's header in the current theme and language.
async function checkAccountHeader(page, check, where) {
  // The popup slides in: its header's place is read once it has settled, so the click below lands on the header.
  await sleep(500);
  const info = await accountHeaderInfo(page);
  if (!info) {
    check(false, `the account menu shows its Signed in as header (${where})`);
    return;
  }
  const cl = contrastOf(info.label, info.ground);
  const ce = contrastOf(info.email, info.ground);
  check(cl >= 4.5 && ce >= 4.5, `the account header reads 4.5:1 or more ${where}: label ${info.label} ${cl.toFixed(2)}:1, email ${info.email} ${ce.toFixed(2)}:1 on the menu's ground ${info.ground}`);
  check(info.disabledItems === 0 && info.headerFocusable === 0 && info.bdi && info.overflow === 'ellipsis' && info.title === info.text.split(' ').slice(-1)[0], `the account header is not a disabled item, is focusable nowhere, and its email is in a bdi, cut with an ellipsis and titled (${where})`);
  check(!info.hidden && info.named === info.text, `the header is not hidden from a screen reader, and the account menu is named by it (${where}: "${info.named}")`);
  // A click on the header is not a choice: the menu stays open (the group's title is not an item). What is under the point is read
  // first, so that a closed menu says why (the point may be outside the popup, or on the title's own element).
  const under = await page.evaluate(`(() => { const el = document.elementFromPoint(${info.labelAt.x}, ${info.labelAt.y}); if (!el) return 'nothing'; const pop = el.closest('.ant-dropdown'); return (el.className || el.tagName) + ' in ' + (pop ? pop.className : 'no popup'); })()`);
  await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: info.labelAt.x, y: info.labelAt.y, button: 'left', clickCount: 1 });
  await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: info.labelAt.x, y: info.labelAt.y, button: 'left', clickCount: 1 });
  await sleep(400);
  const stillOpen = await page.evaluate(`!!document.querySelector('.ant-dropdown:not(.ant-dropdown-hidden) ul[role="menu"]')`);
  check(stillOpen, `a click on the header leaves the account menu open (${where}; under the point: ${under})`);
}

// The top bar's icons, and the rest of the bar, as the page draws them.
const TOP = { language: '[data-testid="language"]', theme: '[data-testid="theme"]', account: '[data-testid="account-menu"]' };

export async function i1Checks(h, { page, base, accountKey, teamA, dir }) {
  const { check, api, navigateTo, rowAppears, selectRow, openRow } = h;
  const suffix = Date.now().toString(36);
  const folderName = `I1 Icons ${suffix}`;
  const files = {
    photo: `i1-photo-${suffix}.png`,
    report: `i1-report-${suffix}.pdf`,
    video: `i1-video-${suffix}.webm`,
    song: `i1-song-${suffix}.ogg`,
    notes: `i1-notes-${suffix}.txt`,
    sheet: `i1-sheet-${suffix}.xlsx`,
  };
  const shotsDir = process.env.SELFCLOUD_E2E_SHOTS
    ? await (async () => {
        await mkdir(process.env.SELFCLOUD_E2E_SHOTS, { recursive: true });
        return process.env.SELFCLOUD_E2E_SHOTS;
      })()
    : null;
  const snap = (name) => (shotsDir ? shot(page, shotsDir, name) : null);
  const size = (w, hgt, mobile = false) => page.send('Emulation.setDeviceMetricsOverride', { width: w, height: hgt, deviceScaleFactor: 1, mobile });
  const themeWas = await page.evaluate(`document.documentElement.dataset.theme`);
  const folderPath = `/${folderName}`;
  let folderID = null;
  try {
    // ---- Desktop, 1280 wide, English, light: the files area with its icons.
    await size(1280, 800);
    await setLanguage(page, 'English');
    await setTheme(page, 'Light');
    const made = await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: folderPath, parents: false });
    folderID = made?.id ?? null;
    // The section before this one may have shown Team A a moment ago, and the app keeps a listing fresh for 30 seconds
    // (lib/query.ts): the folder made above, through the API, would not be listed. The page is loaded again, so it reads Team A.
    await navigateTo(page, `/files/${teamA}`);
    await page.waitFor(`location.pathname === ${q(`/files/${teamA}`)}`, 15000);
    await page.send('Page.reload', { ignoreCache: true });
    await rowAppears(page, folderName);
    check((await folderColour(page, folderName)) === GREY, `a folder's icon is grey (${await folderColour(page, folderName)})`);

    // The files, uploaded into the folder: five kinds, each with its own square.
    await openRow(page, folderName);
    await page.waitFor(`document.querySelector('#browser-title')?.textContent.trim() === ${q(folderName)}`, 15000);
    const local = [];
    for (const [key, name] of Object.entries(files)) {
      const body = key === 'photo' ? PNG : key === 'song' ? await readFile(join(MEDIA, 'tone.ogg')) : key === 'video' ? await readFile(join(MEDIA, 'clip.webm')) : Buffer.from(`${key} for the i1 check\n`);
      const path = join(dir, name);
      await writeFile(path, body);
      local.push(path);
    }
    // The upload goes where the sidebar's New says (Upload files in this folder): the menu's item sets the place, then the picker
    // takes the files (as d2 does).
    await page.waitFor(`!!document.querySelector('.shell-sider [data-testid="new-button"]:not([disabled])')`, 15000);
    await page.evaluate(`document.querySelector('.shell-sider [data-testid="new-button"]').click(), true`);
    await page.waitFor(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].some((i) => i.textContent.trim() === 'Upload files')`, 10000);
    await page.evaluate(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].find((i) => i.textContent.trim() === 'Upload files').click(), true`);
    await sleep(300);
    await page.setFiles('[data-testid="sidebar-file-input"]', local);
    try {
      for (const name of Object.values(files)) await rowAppears(page, name);
    } catch (err) {
      // A diagnosis for a run that stops here: what the server holds, and what the page shows.
      const kids = await api(base, 'GET', `/api/v1/folders/${teamA}/children?path=${encodeURIComponent(folderPath)}`, accountKey).catch((e) => ({ error: String(e) }));
      const shown = await page.evaluate(`({ rows: [...document.querySelectorAll('[role="row"][aria-label], [role="option"][aria-label]')].map((e) => e.getAttribute('aria-label')), text: (document.querySelector('main')?.innerText ?? '').slice(0, 300) })`);
      throw new Error(`${err.message}; server: ${JSON.stringify(kids.items?.map((n) => n.name) ?? kids)}; page: ${JSON.stringify(shown)}`);
    }

    const colours = {
      photo: await tileColour(page, files.photo),
      report: await tileColour(page, files.report),
      song: await tileColour(page, files.song),
      notes: await tileColour(page, files.notes),
      sheet: await tileColour(page, files.sheet),
    };
    check(colours.photo === RED, `an image's square is red (${colours.photo})`);
    check(colours.report === RED, `a PDF's square is red (${colours.report})`);
    check(colours.song === RED, `an audio file's square is red (${colours.song})`);
    check(colours.notes === BLUE, `a text file's square is blue (${colours.notes})`);
    check(colours.sheet === GREEN, `a spreadsheet's square is green (${colours.sheet})`);
    await snap('i1-list-light.png');

    // Tiles: the toggle's data-view names the view a click switches to, so 'grid' means the list is shown now.
    const toggle = `document.querySelector('[data-testid="view-toggle"]')`;
    const inList = `${toggle}.dataset.view === 'grid'`;
    if (!(await page.evaluate(inList))) {
      await page.evaluate(`${toggle}.click(), true`);
      await page.waitFor(inList, 10000);
    }
    await rowAppears(page, files.photo);
    await page.evaluate(`${toggle}.click(), true`);
    await page.waitFor(`!(${inList})`, 10000);
    await page.waitFor(`!!document.querySelector('[role="option"][aria-label="${files.report}"]')`, 10000);
    check((await tileColour(page, files.report)) === RED, 'the tiles keep the squares by type');
    await snap('i1-tiles.png');
    await page.evaluate(`${toggle}.click(), true`);
    await page.waitFor(inList, 10000);
    await rowAppears(page, files.photo);

    // ---- The selection bar: a borderless pill, clear, the count, the actions, More.
    await selectRow(page, files.photo);
    await page.waitFor(`!!document.querySelector(${q(SELECTION)})`, 10000);
    await sleep(300);
    const bar = (await boxes(page, `${SELECTION} > *`)).filter((b) => b.slot !== 'spacer');
    const [clear, count, ...rest] = bar;
    const actions = rest.filter((b) => b.name !== 'More' && b.text === '');
    const more = rest.find((b) => b.name === 'More');
    check(clear && clear.name === 'Clear selection', `the bar starts with the clear icon, named (${clear?.name})`);
    check(count && /1/.test(count.text), `the count follows the clear icon (${count?.text})`);
    check(actions.length >= 2 && actions.every((b) => b.bw.every((w) => w === '0px')), `the action icons have no border (${actions.map((b) => b.name).join(', ')})`);
    check(clear.bw.every((w) => w === '0px') && (!more || more.bw.every((w) => w === '0px')), 'the clear icon and More have no border');
    const after = actions[0] ? actions[0].l - count.r : null;
    check(after !== null && after >= 0 && after <= 24, `the first action starts right after the count (${after?.toFixed(1)} px from its end)`);
    const liveActions = actions.filter((b) => !b.disabled);
    check(new Set(liveActions.map((b) => b.color)).size === 1, `the actions and Trash are one neutral colour (${[...new Set(liveActions.map((b) => b.color))].join(', ')})`);
    check(!bar.some((b) => b.name === 'Delete' && b.color === 'rgb(225, 29, 72)'), 'Trash is not drawn in the error colour in the bar');
    const tipText = await tipAfter(page, `${SELECTION} button[aria-label="${actions[0].name}"]`);
    check(tipText === actions[0].name, `the first action shows its name as its tooltip (${tipText})`);
    await snap('i1-selection.png');
    check((await tileColour(page, files.report)) === RED, 'the PDF keeps its red square with a selection');

    // ---- The top bar: the language, theme and account icons, with names and tooltips; each menu opens with its words.
    const top = await boxes(page, `${TOP.language}, ${TOP.theme}, ${TOP.account}`);
    check(top.length === 3 && top.every((b) => b.bw.every((w) => w === '0px')), 'the top bar icons (language, theme, account) have no border');
    check(top[0].text === '' && top[1].text === '', 'language and theme show no words on the bar');
    check(top[2].text.length === 1 && top[2].text === (await accountName(page)).trim().charAt(0).toUpperCase(), `the account is one letter, the first of the name (${top[2].text})`);
    check((await tipAfter(page, TOP.language)) === 'Language', 'the language icon shows its tooltip, Language');
    check((await tipAfter(page, TOP.theme)) === 'Theme: Light', 'the theme icon shows its tooltip, Theme: Light (the current choice)');
    await page.evaluate(`document.querySelector(${q(TOP.language)}).click(), true`);
    await page.waitFor(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].length === 7`, 10000);
    check((await openMenuItems(page)).length === 7, 'the language menu lists the seven languages');
    await closeMenus(page);
    await page.evaluate(`document.querySelector(${q(TOP.theme)}).click(), true`);
    await page.waitFor(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].length === 3`, 10000);
    const themeItems = await openMenuItems(page);
    const themeIcons = await page.evaluate(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item svg')].length`);
    check(JSON.stringify(themeItems) === JSON.stringify(['System', 'Light', 'Dark']) && themeIcons === 3, `the theme menu has System, Light and Dark, each with an icon (${themeItems.join(', ')}; ${themeIcons} icons)`);
    await snap('i1-topbar-theme-menu.png');
    await closeMenus(page);
    await page.evaluate(`document.querySelector(${q(TOP.account)}).click(), true`);
    await page.waitFor(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].length > 0`, 10000);
    await snap('i1-account-menu.png');
    check((await openMenuItems(page)).length > 0, 'the account menu opens with its items');
    await closeMenus(page);
    // Real key presses from the top of the page, no script focus (accountKeys.mjs). It runs before any pointer use of
    // the menu: a mouse click on an item or the header leaves rc-menu's last active item, and the first Tab would reach that item.
    await accountKeyboardChecks(page, check);
    await closeMenus(page);
    await page.evaluate(`document.querySelector(${q(TOP.account)}).click(), true`);
    await page.waitFor(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].length > 0`, 10000);
    await checkAccountHeader(page, check, 'in light, English');
    await closeMenus(page);

    // Dark: the colours hold and the bar is a dark pill.
    await setTheme(page, 'Dark');
    await sleep(300);
    check((await tileColour(page, files.report)) === RED && (await tileColour(page, files.notes)) === BLUE, 'in dark the squares keep their colours');
    await snap('i1-list-dark.png');
    await page.evaluate(`document.querySelector(${q(TOP.account)}).click(), true`);
    await page.waitFor(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].length > 0`, 10000);
    await checkAccountHeader(page, check, 'in dark, English');
    await snap('i1-account-menu-dark.png');
    await closeMenus(page);
    await setTheme(page, 'Light');

    // ---- The viewer's header and controls: a video keeps these in the viewer on desktop.
    await openRow(page, files.video);
    await page.waitFor(`!!document.querySelector('[data-testid="preview"] header')`, 15000);
    const viewerHead = await boxes(page, '[data-testid="preview"] header button');
    check(viewerHead.length >= 2 && viewerHead.every((b) => b.bw.every((w) => w === '0px') && b.name), `the viewer's header icons have no border and a name (${viewerHead.map((b) => b.name).join(', ')})`);
    check(['Close', 'Playlist', 'Download'].every((name) => viewerHead.some((b) => b.name === name)), `the video viewer header has Close, Playlist and Download (${viewerHead.map((b) => b.name).join(', ')})`);
    check((await tipAfter(page, '[data-testid="preview"] header button')) !== '', 'the viewer header icon shows its tooltip');
    const viewerControls = await boxes(page, '[data-testid="preview"] [data-testid="media-controls"] button');
    check(viewerControls.length > 0 && viewerControls.every((b) => b.bw.every((w) => w === '0px')), `the video viewer controls have no border (${viewerControls.length})`);
    await snap('i1-viewer-video.png');
    await page.evaluate(`document.querySelector('[data-testid="preview"] header button').click(), true`);
    await page.waitFor(`!document.querySelector('[data-testid="preview"]')`, 10000);

    await openRow(page, files.song);
    await page.waitFor(`!!document.querySelector('[data-testid="media-mini"]')`, 15000);
    check(await page.evaluate(`!document.querySelector('[data-testid="preview"]')`), 'desktop audio starts without opening a viewer');
    const playHead = await boxes(page, '[data-testid="media-mini"] .media-mini-right button');
    const names = playHead.map((b) => b.name);
    check(names.includes('Now playing') && names.includes('Mute') && names.includes('More options') && names.includes('Stop and close'), `the desktop audio bar has queue, volume, More and Close icons (${names.join(', ')})`);
    check(playHead.every((b) => b.bw.every((w) => w === '0px') && b.text === ''), `the desktop audio bar icons have no border and no words (${JSON.stringify(playHead.map((b) => ({ n: b.name, bw: b.bw, t: b.text })))})`);
    const controls = await boxes(page, '[data-testid="media-mini"] button');
    check(controls.length > 0 && controls.every((b) => b.bw.every((w) => w === '0px')), `the desktop audio bar controls have no border (${controls.length})`);
    await snap('i1-player-header.png');
    // Stop the audio so the checks after this one see the page without the mini player.
    await page.evaluate(`document.querySelector('[data-testid="media-mini"] button[aria-label="Stop and close"]')?.click(), true`);
    await page.waitFor(`!document.querySelector('[data-testid="media-mini"]')`, 10000);

    // ---- Phone, 390 wide, touch: 44 pixel targets, the bar fits, no sideways scroll.
    await tooltipsClosed(page);
    await setPhone(page, true);
    await sleep(500);
    await longPress(page, await point(page, files.photo));
    await page.waitFor(`!!document.querySelector(${q(SELECTION)})`, 10000);
    const coarseBar = await boxes(page, `${SELECTION} > button, ${SELECTION} > span.icon-btn-wrap`);
    check(coarseBar.every((b) => b.h >= 43.5 && b.w >= 43.5), `on a finger the bar's icons are 44 pixels (${coarseBar.map((b) => Math.round(b.h)).join(', ')})`);
    const coarseTop = await boxes(page, `${TOP.language}, ${TOP.theme}, ${TOP.account}`);
    check(coarseTop.every((b) => b.h >= 43.5 && b.w >= 43.5), `on a finger the top bar's icons are 44 pixels (${coarseTop.map((b) => Math.round(b.h)).join(', ')})`);
    const phone = await page.evaluate(`({ over: document.documentElement.scrollWidth - document.documentElement.clientWidth, right: document.querySelector('[data-testid="theme"]')?.getBoundingClientRect().right ?? null, inner: innerWidth })`);
    check(phone.over <= 0, `at 390 px there is no sideways scroll (${phone.over} px over)`);
    check(phone.right !== null && phone.right <= phone.inner, `at 390 px the theme icon fits in the bar (right ${phone.right} of ${phone.inner})`);
    await snap('i1-phone-390.png');
    // A long address in the account menu at 390 px, in English: cut at its end, with the full address as the title.
    await longAddressChecks(page, check, 'English, 390 px', snap);
    await setPhone(page, false);
    await size(1280, 800);
    await sleep(400);

    // ---- Hebrew: mirrored. The clear icon is on the right, the count beside it, the actions to its left.
    await setLanguage(page, 'עברית');
    await sleep(500);
    const rtl = await page.evaluate(`document.documentElement.dir === 'rtl'`);
    check(rtl, 'Hebrew is right to left');
    const heBar = (await boxes(page, `${SELECTION} > *`)).filter((b) => b.slot !== 'spacer');
    const [heClear, heCount, ...heRest] = heBar;
    const heActions = heRest.filter((b) => b.text === '' && b.name !== 'More');
    check(heClear && heCount && heClear.l > heCount.r - 1 && heActions.every((b) => b.r <= heCount.l + 1), 'in Hebrew the bar is mirrored: the clear icon on the right, the actions on the left');
    await snap('i1-hebrew.png');
    await page.evaluate(`document.querySelector(${q(TOP.account)}).click(), true`);
    await page.waitFor(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].length > 0`, 10000);
    await checkAccountHeader(page, check, 'in Hebrew');
    await snap('i1-account-menu-he.png');
    await closeMenus(page);
    // The same long address at 390 px, in Hebrew (a right-to-left page). The cut still falls at the end of the address.
    await setPhone(page, true);
    await size(390, 800);
    await sleep(400);
    await longAddressChecks(page, check, 'Hebrew, 390 px', snap);
    await setPhone(page, false);
    await size(1280, 800);
    await sleep(400);
    await setLanguage(page, 'English');

    // Each new rule has a check above; the section ends by putting back what it changed.
  } finally {
    await setLanguage(page, 'English').catch(() => undefined);
    await setTheme(page, themeWas === 'dark' ? 'Dark' : 'Light').catch(() => undefined);
    await setPhone(page, false).catch(() => undefined);
    await size(1280, 800).catch(() => undefined);
    await page.evaluate(`document.querySelector('[data-testid="selection-clear"]')?.click(), true`).catch(() => undefined);
    if (folderID) await api(base, 'DELETE', `/api/v1/nodes/${folderID}?permanent=true`, accountKey).catch(() => undefined);
  }
}
