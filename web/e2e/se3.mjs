// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice se3 (decision 143): the installation admin's Settings page replaces Installation. Checked as the signed-in admin:
//  1. The sidebar's Settings entry opens /admin/settings, and the old /admin/installation address lands there.
//  2. The trash retention is changed and saved: the server holds the new value, a reload shows it as "Set here", its Reset puts
//     the default back, and the server holds no value after.
//  3. A key the e2e config file writes (the piece size) is read-only and marked as set in the config file, with no Reset.
//  4. Unsaved changes ask before the sidebar leaves the page; Stay keeps the page and the change.
//  5. At 375 and 360 px the sections are stacked cards, every one reachable, with no tabs and nothing scrolling sideways
//     (mob4); in Hebrew the page is right to left, the section list sits at the right of the cards and nothing scrolls
//     sideways at 375 px; and dark mode draws the page. None logs a page error.
//  6. The label column is readable at 768, 992, 1000, 1150 and 1280 px (the layout follows the content's width).
//  7. Signed out, the old address goes to sign-in and back to Settings; so does /login?next= the old address, and the address
//     with a trailing slash lands on Settings.
//  8. Branding (decision 152): the name and the accent, which the e2e config file writes, are read-only and marked; a sidebar
//     colour is picked (the preview follows, the page's sidebar does not), saved, and read again after a reload; a logo is
//     uploaded, drawn in the preview and the sidebar at the start edge (decision 225), drawn alone on the signed-out /login page
//     (decision 245), the folded rail draws the icon while the logo is set, and the logo is removed; a file that is not a picture
//     is refused in the page's own words for a logo; an app
//     icon is uploaded, draws the app icons while the favicon keeps the icon file's and the folded rail keeps the artwork's mark
//     (decision 225), refuses an SVG in the page's own words, and is removed, the icons byte for byte as before; no page error
//     or policy violation.
// Run alone with SELFCLOUD_E2E_ONLY=se3: run.mjs signs the admin in first.
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setLanguage, setTheme, sleep } from './media.mjs';
import { brandIconPng, pngPixel, ICON_INNER } from './icon.mjs';

const q = (v) => JSON.stringify(v);
const sideways = (page) => page.evaluate(`document.documentElement.scrollWidth > document.documentElement.clientWidth`);

async function setWidth(page, width) {
  await page.send('Emulation.setDeviceMetricsOverride', { width, height: 800, deviceScaleFactor: 1, mobile: width < 800 });
  await sleep(300);
}

const row = (key) => `document.querySelector('[data-setting=${q(key)}]')`;
const box = (key) => `[data-setting=${q(key)}] input[role="spinbutton"]`;

// open waits for the Settings page itself: its path, and the cards drawn (a wide window), or its tabs (a phone).
async function open(page) {
  await page.waitFor(`location.pathname === '/admin/settings' && !!document.getElementById('settings-uploads')`, 20000);
}

// stored reads what the server holds for a setting.
async function stored(h, base, adminKey, key) {
  const got = await h.api(base, 'GET', '/api/v1/settings', adminKey);
  return got.settings.find((s) => s.key === key);
}

const brandRow = (key) => `[data-setting=${q(key)}]`;

// pictureState reads what the server says of a picture.
async function pictureState(h, base, adminKey, kind) {
  const got = await h.api(base, 'GET', '/api/v1/settings', adminKey);
  return got.pictures.find((p) => p.key === `ui.brand.${kind}`);
}

// brandingChecks drives the Branding card as the signed-in admin and leaves the brand as it found it.
async function brandingChecks(h, { page, base, adminKey, ADMIN, refused }) {
  const { check } = h;
  const errorsBefore = page.errors.length;
  await page.waitFor(`!!document.getElementById('settings-branding') && !!document.querySelector('${brandRow('ui.brand.accent')} input[type="color"]')`, 15000);
  check(await page.evaluate(`!!document.querySelector('[role="group"][aria-label="Preview of unsaved branding"]')`), 'the Branding card draws the preview');
  // The e2e config file writes the name and the accent, so they are read-only and marked.
  const locked = await page.evaluate(`(() => {
    const name = document.querySelector('${brandRow('ui.brand.name')}');
    const accent = document.querySelector('${brandRow('ui.brand.accent')}');
    return { nameOff: name.querySelector('input').disabled, nameText: name.textContent, accentOff: accent.querySelector('input[type="color"]').disabled, nameValue: name.querySelector('input').value };
  })()`);
  check(
    locked.nameOff && locked.accentOff && locked.nameText.includes("Set in the server's config file") && locked.nameValue === 'E2E Drive',
    `the name and the accent, which the config file writes, are read-only and marked (${locked.nameValue})`,
  );

  // The sidebar colour is not in the file: the preview follows what is picked, and the page's own sidebar does not until Save.
  const sideBg = () => `(() => {
    let el = document.querySelector('[data-testid="sidebar-brand"]');
    let bg = 'rgba(0, 0, 0, 0)';
    while (el && bg === 'rgba(0, 0, 0, 0)') { bg = getComputedStyle(el).backgroundColor; el = el.parentElement; }
    return bg;
  })()`;
  const before = await page.evaluate(sideBg());
  await page.evaluate(`[...document.querySelectorAll('#settings-branding .ant-collapse-header')].find((x) => x.textContent.includes('Advanced')).click()`);
  await page.waitFor(`!!document.querySelector('${brandRow('ui.brand.sidebar.bg')} input[type="color"]')`, 10000);
  await page.setInput(`${brandRow('ui.brand.sidebar.bg')} input[type="color"]`, '#112233');
  await page.waitFor(`document.querySelector('[data-preview="sidebar"]')?.style.background === 'rgb(17, 34, 51)'`, 10000);
  check(before !== 'rgb(17, 34, 51)' && (await page.evaluate(sideBg())) === before, `the preview draws the picked sidebar colour while the page's own sidebar keeps ${before}`);
  await h.clickOn(page, '#settings-branding .ant-btn-primary');
  await page.waitFor(`!!document.querySelector('#settings-branding [role="status"]')`, 15000);
  const got = await h.api(base, 'GET', '/api/v1/settings', adminKey);
  const bgSetting = got.settings.find((s) => s.key === 'ui.brand.sidebar.bg');
  check(bgSetting.value.toUpperCase() === '#112233' && bgSetting.source === 'settings', `the server holds the sidebar colour (${bgSetting.value}, ${bgSetting.source})`);
  await page.waitFor(`${sideBg()} === 'rgb(17, 34, 51)'`, 10000);
  check(true, "the page's own sidebar follows the saved colour at once");

  // Read again after a reload, the sidebar has the colour.
  await page.send('Page.reload');
  await page.waitFor(`!!document.getElementById('settings-branding') && !!document.querySelector('[data-testid="sidebar-brand"] img')`, 20000);
  const after = await page.evaluate(sideBg());
  check(after === 'rgb(17, 34, 51)', `after a reload the sidebar shows the saved colour (${after})`);

  // The logo: upload, see it, remove it.
  const dir = mkdtempSync(join(tmpdir(), 'se3-logo-'));
  try {
    const logo = join(dir, 'logo.svg');
    writeFileSync(logo, '<svg xmlns="http://www.w3.org/2000/svg" width="120" height="30" viewBox="0 0 120 30"><rect width="120" height="30" fill="#c00000"/></svg>');
    await page.setFiles('[data-picture="ui.brand.logo"] input[type="file"]', [logo]);
    await page.waitFor(`!!document.querySelector('[data-picture="ui.brand.logo"] button[aria-label="Remove logo"]')`, 15000);
    const held = await pictureState(h, base, adminKey, 'logo');
    check(held.state === 'uploaded' && held.type === 'image/svg+xml', `the server holds the uploaded logo (${held.state}, ${held.type})`);
    await page.waitFor(`document.querySelector('[data-preview="sidebar"] img')?.src.includes('/brand/logo?v=')`, 10000);
    // The page's own sidebar changes only when refreshBrand()'s own GET /api/v1/info lands, which may be after the preview
    // has drawn: wait for it, up to the same 10 s as the colour check above. A wait that fails falls through to the check,
    // which then prints the src it saw.
    await page.waitFor(`/^\\/brand\\/logo\\?v=/.test(document.querySelector('[data-testid="sidebar-brand"] img')?.getAttribute('src') ?? '')`, 10000).catch(() => undefined);
    const shown = await page.evaluate(`(async () => {
      const img = document.querySelector('[data-preview="sidebar"] img');
      await img.decode().catch(() => undefined);
      return { src: img.getAttribute('src'), w: img.naturalWidth, side: document.querySelector('[data-testid="sidebar-brand"] img')?.getAttribute('src') };
    })()`);
    check(shown.w > 0 && shown.src.includes('/brand/logo?v='), `the preview draws the uploaded logo (${shown.src}, ${shown.w} px wide)`);
    check(/^\/brand\/logo\?v=/.test(shown.side ?? ''), `the page's own sidebar draws the uploaded logo at once (${shown.side})`);
    // Decision 225 replaces decision 193's centring: the uploaded logo sits at the start edge of the brand's block (the end edge
    // in Hebrew and Arabic), not centred. The logo is narrower than the block, so the edge it starts at is a real measurement.
    const atEdge = await page.evaluate(`(() => {
      const block = document.querySelector('[data-testid="sidebar-brand"]');
      const img = block?.querySelector('img');
      if (!block || !img) return null;
      const b = block.getBoundingClientRect();
      const r = img.getBoundingClientRect();
      const rtl = document.documentElement.dir === 'rtl';
      return { gap: Math.abs(rtl ? b.right - r.right : r.left - b.left), width: r.width, blockWidth: b.width };
    })()`);
    check(atEdge !== null && atEdge.gap <= 0.5 && atEdge.width < atEdge.blockWidth, `the uploaded logo sits at the start edge, not centred (${JSON.stringify(atEdge)})`);
    // Decision 225: while the installation has a logo of its own (the artwork off), the folded rail draws the icon, the
    // picture the favicon is drawn from, at 28 px kept in shape — not the logo. The rail's saved choice is put back afterwards.
    const railWas = await page.evaluate(`window.localStorage.getItem('selfcloud.navRail')`);
    await h.clickOn(page, '[data-testid="rail-toggle"]');
    await page.waitFor(`!!document.querySelector('.ant-layout-sider-collapsed [data-testid="sidebar-brand"] img')`, 15000);
    const railIcon = await page.evaluate(`(() => {
      const img = document.querySelector('.ant-layout-sider-collapsed [data-testid="sidebar-brand"] img');
      const r = img.getBoundingClientRect();
      return { src: img.getAttribute('src'), alt: img.getAttribute('alt'), w: Math.round(r.width), h: Math.round(r.height), fit: getComputedStyle(img).objectFit };
    })()`);
    check(
      /^\/favicon\.svg/.test(railIcon.src ?? '') && railIcon.alt === 'E2E Drive' && railIcon.w === 28 && railIcon.h === 28 && railIcon.fit === 'contain',
      `the folded rail draws the icon at 28 px while the logo is set (${JSON.stringify(railIcon)})`,
    );
    await h.clickOn(page, '[data-testid="rail-toggle"]');
    await page.waitFor(`!document.querySelector('.ant-layout-sider-collapsed')`, 15000);
    await page.evaluate(railWas === null ? `window.localStorage.removeItem('selfcloud.navRail')` : `window.localStorage.setItem('selfcloud.navRail', ${q(railWas)})`);
    // Decision 245: signed out at 390 px, /login draws the uploaded logo alone, labelled with the name, at most 72 px high, with
    // no sideways scroll. The sign-in page reads the logo from the same server answer as the sidebar.
    await h.signOut(page);
    await setWidth(page, 390);
    await page.waitFor(`!!document.querySelector('.auth-form-brand img')`, 15000);
    const signInBrand = await page.evaluate(`(() => {
      const block = document.querySelector('.auth-form-brand');
      const img = block.querySelector('img');
      const r = img.getBoundingClientRect();
      return { src: img.getAttribute('src'), alt: img.getAttribute('alt'), h: r.height, name: !!block.querySelector('.auth-brand-name'), over: document.documentElement.scrollWidth - document.documentElement.clientWidth };
    })()`);
    check(
      /^\/brand\/logo\?v=/.test(signInBrand.src ?? '') && signInBrand.alt === 'E2E Drive' && signInBrand.h > 0 && signInBrand.h <= 72 && !signInBrand.name && signInBrand.over <= 0,
      `at 390 px the sign-in page draws the uploaded logo alone, labelled with the name, at most 72 px high, with no sideways scroll (${JSON.stringify(signInBrand)})`,
    );
    await setWidth(page, 1280);
    await h.signIn(page, ADMIN);
    await page.goto(`${base}/admin/settings`);
    await page.waitFor(`!!document.getElementById('settings-branding') && !!document.querySelector('[data-picture="ui.brand.logo"] button[aria-label="Remove logo"]')`, 20000);
    await h.clickOn(page, '[data-picture="ui.brand.logo"] button[aria-label="Remove logo"]');
    await page.waitFor(`!document.querySelector('[data-picture="ui.brand.logo"] button[aria-label="Remove logo"]')`, 15000);
    check((await pictureState(h, base, adminKey, 'logo')).state === 'none', 'Remove puts the logo back to none');

    // A file the server refuses is told in the page's own words: the rule for a logo. The run expects the one 400 this sends, and
    // only this one: it is named to the run right before and must have been taken by the time the answer is shown.
    const bad = join(dir, 'bad.svg');
    writeFileSync(bad, 'plain text, not a picture');
    refused.logo = 1;
    await page.setFiles('[data-picture="ui.brand.logo"] input[type="file"]', [bad]);
    await page.waitFor(`!!document.querySelector('[data-picture="ui.brand.logo"] [role="alert"]')`, 15000);
    const said = await page.evaluate(`document.querySelector('[data-picture="ui.brand.logo"] [role="alert"]').textContent`);
    check(
      said.startsWith('The file is not a PNG or an SVG the server can use. A PNG logo is at most 4096 pixels') && (await pictureState(h, base, adminKey, 'logo')).state === 'none',
      `a file that is not a picture is refused with the logo's rule (${said})`,
    );
    for (let i = 0; i < 50 && refused.logo !== 0; i++) await sleep(100);
    check(refused.logo === 0, 'the one expected 400 of the refused upload was logged, and no other');
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }

  // The app icon: the picture of the installed app's icons alone. Upload a square PNG, see the icons take its colours while
  // the favicon keeps the icon file's, refuse an SVG in the page's own words, and remove it.
  const appDir = mkdtempSync(join(tmpdir(), 'se3-appicon-'));
  try {
    const iconUrl = new URL('/brand/icon-512.png', base);
    const beforeBytes = Buffer.from(await (await fetch(iconUrl)).arrayBuffer());
    const faviconBefore = await (await fetch(new URL('/favicon.svg', base))).text();
    check(pngPixel(beforeBytes, 256, 256).slice(0, 3).join(',') === ICON_INNER.join(','), 'the icons start from the config icon file');
    const appFile = join(appDir, 'app.png');
    writeFileSync(appFile, brandIconPng(512, [0, 0, 220], [220, 170, 0]));
    await page.setFiles('[data-picture="ui.brand.app_icon"] input[type="file"]', [appFile]);
    await page.waitFor(`!!document.querySelector('[data-picture="ui.brand.app_icon"] button[aria-label="Remove app icon"]')`, 15000);
    const held = await pictureState(h, base, adminKey, 'app_icon');
    check(held.state === 'uploaded' && held.type === 'image/png', `the server holds the uploaded app icon (${held.state}, ${held.type})`);
    const afterBytes = Buffer.from(await (await fetch(iconUrl)).arrayBuffer());
    const middle = pngPixel(afterBytes, 256, 256);
    const corner = pngPixel(afterBytes, 0, 0);
    check(
      middle[0] === 0 && middle[1] === 0 && middle[2] === 220 && corner[0] === 220 && corner[1] === 170 && corner[2] === 0,
      `the app icons are drawn from the app icon (${middle} / ${corner})`,
    );
    const faviconAfter = await (await fetch(new URL('/favicon.svg', base))).text();
    check(faviconAfter === faviconBefore, 'the favicon keeps the icon file while the app icon is set');
    await page.waitFor(`[...document.querySelectorAll('[data-preview="icons"] img')].some((i) => i.src.includes('/brand/icon-512.png?v=${held.sha256}'))`, 10000);
    check(true, 'the preview draws the app tiles from the app icon');
    // The folded rail keeps the artwork's mark while the app icon is set: the installation has no logo of its own here, so the
    // artwork keeps its mark at 32 even with the icon file — never the icon and never the app icon (decisions 119, 220 and 225).
    // The rail's saved choice is put back afterwards.
    const railWas = await page.evaluate(`window.localStorage.getItem('selfcloud.navRail')`);
    await h.clickOn(page, '[data-testid="rail-toggle"]');
    await page.waitFor(`!!document.querySelector('.ant-layout-sider-collapsed [data-testid="sidebar-brand"] [role="img"]')`, 15000);
    const railMark = await page.evaluate(`(() => {
      const block = document.querySelector('.ant-layout-sider-collapsed [data-testid="sidebar-brand"]');
      const mark = block.querySelector('[role="img"]');
      const r = mark.getBoundingClientRect();
      return { img: !!block.querySelector('img'), style: mark.getAttribute('style'), label: mark.getAttribute('aria-label'), w: Math.round(r.width), h: Math.round(r.height) };
    })()`);
    check(
      !railMark.img && (railMark.style ?? '').includes('/brand/mark.svg') && railMark.label === 'E2E Drive' && railMark.w === 32 && railMark.h === 32,
      `the folded rail keeps the artwork's mark at 32 px while the app icon is set (${JSON.stringify(railMark)})`,
    );
    await h.clickOn(page, '[data-testid="rail-toggle"]');
    await page.waitFor(`!document.querySelector('.ant-layout-sider-collapsed')`, 15000);
    await page.evaluate(railWas === null ? `window.localStorage.removeItem('selfcloud.navRail')` : `window.localStorage.setItem('selfcloud.navRail', ${q(railWas)})`);
    // An SVG is refused in the page's own words before any request: the app icon is a PNG only.
    const svgFile = join(appDir, 'app.svg');
    writeFileSync(svgFile, '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"></svg>');
    await page.setFiles('[data-picture="ui.brand.app_icon"] input[type="file"]', [svgFile]);
    await page.waitFor(`!!document.querySelector('[data-picture="ui.brand.app_icon"] [role="alert"]')`, 15000);
    const said = await page.evaluate(`document.querySelector('[data-picture="ui.brand.app_icon"] [role="alert"]').textContent`);
    check(
      said === 'The app icon is a PNG file.' && (await pictureState(h, base, adminKey, 'app_icon')).state === 'uploaded',
      `an SVG is refused for the app icon in the page's own words (${said})`,
    );
    await h.clickOn(page, '[data-picture="ui.brand.app_icon"] button[aria-label="Remove app icon"]');
    await page.waitFor(`!document.querySelector('[data-picture="ui.brand.app_icon"] button[aria-label="Remove app icon"]')`, 15000);
    check((await pictureState(h, base, adminKey, 'app_icon')).state === 'none', 'Remove puts the app icon back to none');
    const backBytes = Buffer.from(await (await fetch(iconUrl)).arrayBuffer());
    check(backBytes.equals(beforeBytes), 'the icons are byte for byte what they were before the app icon');
  } finally {
    rmSync(appDir, { recursive: true, force: true });
  }
  const unexpected = page.errors.slice(errorsBefore);
  check(unexpected.length === 0, `the Branding checks log no page error or policy violation (${unexpected.join(' | ') || 'none'})`);
}

export async function se3Checks(h, { page, base, adminKey, ADMIN, refused }) {
  const { check, navigateTo } = h;
  const errorsBefore = page.errors.length;
  try {
    // 1. The sidebar entry, and the old address.
    await setWidth(page, 1280);
    await navigateTo(page, '/admin/tenants');
    await page.waitFor(`location.pathname === '/admin/tenants'`, 15000);
    await h.clickNav(page, 'Settings');
    await open(page);
    check(await page.evaluate(`document.querySelector('h1')?.textContent === 'Settings'`), 'the sidebar entry Settings opens the Settings page');
    check(
      await page.evaluate(`[...document.querySelectorAll('[role="menuitem"]')].every((x) => x.textContent.trim() !== 'Installation')`),
      'the sidebar has no Installation entry',
    );
    // A bookmark of the old address is a page load of it.
    await page.goto(`${base}/admin/installation`);
    await open(page);
    check(true, 'the old Installation address lands on /admin/settings');
    const sections = await page.evaluate(`[...document.querySelectorAll('nav[aria-label="Sections"] button')].map((b) => b.textContent.trim())`);
    check(
      sections.join('|') === 'Branding|Uploads and storage|Sharing, trash and versions|Sign-in, search, office and administration|Outside services|Page scripts|About',
      `the section list names the seven sections, Branding first (${sections.join(' | ')})`,
    );

    // 2. Change the trash retention, save, reload, reset.
    await page.waitFor(`!!${row('trash.retention')}`, 10000);
    check((await page.evaluate(`document.querySelector(${q(box('trash.retention'))}).value`)) === '30', 'the trash retention starts at the default, 30 days');
    await page.setInput(box('trash.retention'), '45');
    await page.waitFor(`!!${row('trash.retention')}.querySelector('[role="img"][aria-label="Changed"]')`, 5000);
    await h.clickOn(page, '#settings-sharing .ant-btn-primary');
    await page.waitFor(`!!document.querySelector('#settings-sharing [role="status"]')`, 15000);
    const held = await stored(h, base, adminKey, 'trash.retention');
    check(held.value === '1080h0m0s' && held.source === 'settings', `the server holds 45 days as a value set here (${held.value}, ${held.source})`);
    await page.send('Page.reload');
    await open(page);
    await page.waitFor(`!!${row('trash.retention')}`, 10000);
    const shown = await page.evaluate(`({ n: document.querySelector(${q(box('trash.retention'))}).value, tags: [...${row('trash.retention')}.querySelectorAll('.ant-tag')].map((t) => t.textContent.trim()) })`);
    check(shown.n === '45' && shown.tags.includes('Set here'), `after a reload the retention shows 45 and Set here (${shown.n}, ${shown.tags.join(', ')})`);
    await h.clickOn(page, `[data-setting="trash.retention"] button[aria-label="Back to the default (30 days)"]`);
    await page.waitFor(`document.querySelector(${q(box('trash.retention'))}).value === '30'`, 5000);
    await h.clickOn(page, '#settings-sharing .ant-btn-primary');
    await page.waitFor(`!!document.querySelector('#settings-sharing [role="status"]') && ${row('trash.retention')}.querySelector('.ant-tag')?.textContent.trim() === 'Default'`, 15000);
    const after = await stored(h, base, adminKey, 'trash.retention');
    check(after.value === '720h0m0s' && after.source === 'default', `after Reset the server holds no value, the default 30 days (${after.value}, ${after.source})`);
    check(!(await page.evaluate(`!!${row('trash.retention')}.querySelector('button[aria-label^="Back to the default"]')`)), 'a default row has no Reset');

    // 3. A key the config file writes is read-only.
    const lockedRow = await page.evaluate(`(() => {
      const r = ${row('upload.max_chunk_size')};
      return { disabled: r.querySelector('input[role="spinbutton"]').disabled, text: r.textContent, reset: !!r.querySelector('button[aria-label^="Back to the default"]') };
    })()`);
    check(lockedRow.disabled && lockedRow.text.includes("Set in the server's config file") && !lockedRow.reset, 'the piece size, which the config file writes, is read-only, marked as set in the config file, with no Reset');
    check(await page.evaluate(`${row('admin.tenant_access')}.querySelector('button[role="switch"]').disabled`), 'the sign-in-as switch, which the config file writes, is read-only');

    // 4. Unsaved changes ask before the sidebar leaves the page.
    await page.setInput(box('versions.max_count'), '50');
    await page.waitFor(`!!${row('versions.max_count')}.querySelector('[role="img"][aria-label="Changed"]')`, 5000);
    await h.clickNav(page, 'Tenants');
    await page.waitFor(`[...document.querySelectorAll('.ant-modal-title')].some((x) => x.textContent.trim() === 'Leave without saving?')`, 10000);
    check(true, 'leaving with an unsaved change asks first');
    await page.evaluate(`[...document.querySelectorAll('.ant-modal-footer button')].find((b) => b.textContent.trim() === 'Stay').click()`);
    await sleep(500);
    check(
      (await page.evaluate(`location.pathname`)) === '/admin/settings' && (await page.evaluate(`document.querySelector(${q(box('versions.max_count'))}).value`)) === '50',
      'Stay keeps the page and the unsaved change',
    );
    await page.evaluate(`document.querySelector('#settings-sharing .ant-btn:not(.ant-btn-primary)').click()`);
    await page.waitFor(`document.querySelector(${q(box('versions.max_count'))}).value === '100'`, 5000);
    check(true, 'Discard puts the section back as the server has it');

    // 4a. Branding: the sidebar colour is changed, saved and read again; a logo is uploaded, seen and removed.
    await brandingChecks(h, { page, base, adminKey, ADMIN, refused });

    // 4b. The label column keeps a readable width at every window width, with the sidebar docked from 992 px: either at least
    //     200 px, or the row is one stacked column.
    for (const width of [768, 992, 1000, 1150, 1280]) {
      await setWidth(page, width);
      await page.waitFor(`!!${row('upload.max_file_size')}`, 10000);
      await sleep(400);
      const col = await page.evaluate(`(() => {
        const r = ${row('upload.max_file_size')};
        return { label: r.firstElementChild.getBoundingClientRect().width, columns: getComputedStyle(r).gridTemplateColumns.split(' ').length, sideways: document.documentElement.scrollWidth > document.documentElement.clientWidth };
      })()`);
      check((col.label >= 200 || col.columns === 1) && !col.sideways, `at ${width} px the label column is ${Math.round(col.label)} px wide in ${col.columns} column(s), with no sideways scroll`);
    }
    await setWidth(page, 1280);

    // 5. A phone, Hebrew and the dark theme. A phone stacks every section (mob4): antd's tabs cut the third one under its
    //    "···" at these widths, so a section could not be reached. Every card is on the page and scrolls into view.
    const SECTIONS = ['branding', 'uploads', 'sharing', 'signin', 'outside', 'scripts', 'about'];
    for (const width of [375, 360]) {
      await setWidth(page, width);
      await page.waitFor(`!!document.getElementById('settings-uploads') && !document.querySelector('[role="tablist"]')`, 10000);
      const stacked = await page.evaluate(`(() => {
        const ids = ${q(SECTIONS.map((s) => `settings-${s}`))};
        return {
          tabs: !!document.querySelector('[role="tablist"]'),
          more: !!document.querySelector('.ant-tabs-nav-more'),
          nav: !!document.querySelector('nav[aria-label="Sections"]'),
          cards: ids.map((id) => { const el = document.getElementById(id); if (!el) return { id, there: false }; el.scrollIntoView({ block: 'start' }); const r = el.getBoundingClientRect(); return { id, there: true, w: r.width, top: r.top }; }),
        };
      })()`);
      check(!stacked.tabs && !stacked.more && !stacked.nav && stacked.cards.every((c) => c.there && c.w > 0),
        `at ${width} px the seven sections are stacked cards, each reachable (${JSON.stringify(stacked.cards.map((c) => c.id))}; tabs ${stacked.tabs}, more ${stacked.more})`);
      check(!(await sideways(page)), `at ${width} px the Settings page has no sideways scroll`);
    }
    await setWidth(page, 375);
    await page.waitFor(`!!document.getElementById('settings-branding') && document.getElementById('settings-branding').getBoundingClientRect().width > 0`, 10000);
    check(!(await sideways(page)), 'at 375 px the Branding card, with its preview, has no sideways scroll');

    await setWidth(page, 1280);
    await setLanguage(page, 'עברית');
    await page.waitFor(`document.documentElement.dir === 'rtl' && document.querySelector('h1')?.textContent === 'הגדרות'`, 15000);
    await page.waitFor(`!!document.querySelector('nav') && !!document.getElementById('settings-uploads')`, 10000);
    const sides = await page.evaluate(`(() => {
      // The section list is the nav beside the cards: its next sibling holds the first card.
      const nav = [...document.querySelectorAll('nav')].find((n) => n.querySelectorAll('button').length === 7 && n.nextElementSibling?.querySelector('#settings-uploads'));
      const card = document.getElementById('settings-uploads');
      return { nav: nav.getBoundingClientRect().left, card: card.getBoundingClientRect().left };
    })()`);
    check(sides.nav > sides.card, `in Hebrew the section list is at the right of the cards (${Math.round(sides.nav)} against ${Math.round(sides.card)})`);
    await setWidth(page, 375);
    await page.waitFor(`!!document.getElementById('settings-uploads') && !document.querySelector('[role="tablist"]')`, 10000);
    check(!(await sideways(page)), 'in Hebrew at 375 px the Settings page has no sideways scroll');
    await setWidth(page, 1280);
    await setLanguage(page, 'English');
    await page.waitFor(`document.documentElement.dir === 'ltr' && document.querySelector('h1')?.textContent === 'Settings'`, 15000);

    await setTheme(page, 'Dark');
    await page.waitFor(`document.documentElement.dataset.theme === 'dark'`, 10000);
    await page.waitFor(`!!document.getElementById('settings-uploads')`, 10000);
    const dark = await page.evaluate(`getComputedStyle(document.querySelector('.ant-layout')).backgroundColor`);
    check(dark === 'rgb(7, 21, 49)', `in the dark theme the page has the dark background (${dark})`);
    await setTheme(page, 'Light');
    await page.waitFor(`document.documentElement.dataset.theme === 'light'`, 10000);
    check(page.errors.length === errorsBefore, `the Settings checks log no page error (${page.errors.slice(errorsBefore).join(' | ') || 'none'})`);

    // 6. A window whose content straddles the tabs boundary settles once and does not oscillate. At 635 px less the 28 px page
    //    padding the content is 607 px, over the 600 px boundary, so the cards stay stacked — unless they are taller than the
    //    window: then a classic scrollbar appears and takes the content under the boundary (592 px with a 15 px scrollbar), and
    //    the page settles on the tabs instead. Whether the stacked cards overflow depends on the machine's fonts and scrollbar,
    //    so either layout is right and the check does not assert which one. It waits for the About card (drawn in either layout),
    //    then for the tablist's presence to hold unchanged for a second (eight seconds to settle), then two seconds with no
    //    tablist change: the layout settles once and never oscillates.
    await page.send('Emulation.setDeviceMetricsOverride', { width: 635, height: 2400, deviceScaleFactor: 1, mobile: false });
    await page.waitFor(`!!document.getElementById('settings-about')`, 10000);
    const settled = await page.evaluate(`new Promise((resolve) => {
      const root = document.querySelector('h1').parentElement;
      let last = !!document.querySelector('[role="tablist"]');
      let stableSince = Date.now();
      const started = Date.now();
      const mo = new MutationObserver(() => {
        const now = !!document.querySelector('[role="tablist"]');
        if (now !== last) { last = now; stableSince = Date.now(); }
      });
      mo.observe(root, { childList: true, subtree: true });
      const timer = setInterval(() => {
        if (Date.now() - stableSince >= 1000) { clearInterval(timer); mo.disconnect(); resolve({ ok: true, tabs: last }); }
        else if (Date.now() - started >= 8000) { clearInterval(timer); mo.disconnect(); resolve({ ok: false, tabs: last }); }
      }, 100);
    })`);
    check(settled.ok, 'at 635 px the layout settles within eight seconds');
    const changes = await page.evaluate(`new Promise((resolve) => {
      const root = document.querySelector('h1').parentElement;
      let last = !!document.querySelector('[role="tablist"]');
      let count = 0;
      const mo = new MutationObserver(() => {
        const now = !!document.querySelector('[role="tablist"]');
        if (now !== last) { last = now; count += 1; }
      });
      mo.observe(root, { childList: true, subtree: true });
      setTimeout(() => { mo.disconnect(); resolve(count); }, 2000);
    })`);
    check(changes === 0, `at 635 px the layout settles with no tablist change over two seconds (${changes})`);
    console.log(`INFO at 635 px the page settled on ${settled.tabs ? 'tabs' : 'stacked cards'}`);
    await setWidth(page, 1280);

    // 7. The old address when signed out, with a trailing slash, and through the sign-in's ?next=.
    const onSettings = async (what) => {
      await page.waitFor(`location.pathname === '/admin/settings' && document.querySelector('h1')?.textContent === 'Settings' && !!document.getElementById('settings-uploads')`, 20000);
      check(true, what);
    };
    await h.signOut(page);
    await page.goto(`${base}/admin/installation`);
    await page.waitFor(`location.pathname === '/login'`, 15000);
    const next = await page.evaluate(`new URLSearchParams(location.search).get('next')`);
    check(next === '/admin/installation', `a signed-out load of the old address goes to sign-in, which returns to it (next=${next})`);
    await h.signInHere(page, ADMIN);
    await onSettings('signing in from the old address lands on Settings, not on a blank page');
    await page.goto(`${base}/admin/installation/`);
    await onSettings('the old address with a trailing slash lands on Settings');
    await h.signOut(page);
    await page.goto(`${base}/login?next=%2Fadmin%2Finstallation`);
    await h.signInHere(page, ADMIN);
    await onSettings('signing in through /login?next= the old address lands on Settings');
    check(page.errors.length === errorsBefore, `the old-address checks log no page error (${page.errors.slice(errorsBefore).join(' | ') || 'none'})`);
  } finally {
    // The window comes back whatever happened, and a retention left set is cleared.
    await setWidth(page, 1280).catch(() => undefined);
    await h.api(base, 'PATCH', '/api/v1/settings', adminKey, { reset: ['trash.retention', 'ui.brand.sidebar.bg'] }).catch(() => undefined);
    await h.api(base, 'DELETE', '/api/v1/settings/brand/logo', adminKey).catch(() => undefined);
  }
}
