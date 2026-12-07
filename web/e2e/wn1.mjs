// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice wn1 (decision 253): a picked or dropped local name loses the invisible characters the server refuses, and the tray
// says so. A file "a​b.txt" is uploaded through the page's file input and arrives as "ab.txt", with the note on its row. A
// folder "c​d" holding "e.txt" is picked through the folder input and arrives as "cd/e.txt". A local folder "..​" holding
// "f.txt" is refused: its row shows the folder's name with the invisible character written out and the reason, has no Retry,
// and nothing of it reaches the server. With SELFCLOUD_E2E_SHOTS set (a folder), the tray with the note is saved there in
// light, dark and Hebrew (right to left). The files and the temporary folders are removed before the section ends.
import { mkdir, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { setLanguage, setTheme, shot, sleep } from './media.mjs';

const q = (v) => JSON.stringify(v);
const UPLOAD = '[role="toolbar"] input[type="file"]:not([webkitdirectory])';
const FOLDER = '[role="toolbar"] input[type="file"][webkitdirectory]';
const rowSel = (name) => `[role="row"][aria-label="${name.replace(/["\\]/g, '\\$&')}"]`;
const NAME_EN = 'Invisible or control characters, or spaces at the ends, were replaced or removed from this name.';
const FOLDER_EN = 'Invisible or control characters, or spaces at the ends, were replaced or removed from a folder name: cd';
const DOT_ALERT_EN = 'This folder name cannot be used: ..<U+200B> A name cannot be . or ..';

// openTray opens the upload tray when it folded itself after the uploads ended, so its rows can be read.
async function openTray(page) {
  await page.waitFor(`!!document.querySelector('[data-testid="upload-tray"]')`, 15000);
  await page.evaluate(`(() => {
    const b = document.querySelector('[data-testid="upload-tray"] button[aria-controls="tray-list"][aria-expanded="false"]');
    if (b) b.click();
    return true;
  })()`);
  await page.waitFor(`!!document.querySelector('#tray-list')`, 15000);
}

// dotAlert is the selector of the tray alert for the refused local folder "..​".
const dotAlert = `[...document.querySelectorAll('#tray-list li[data-status="failed"] p[role="alert"]')].find((p) => p.textContent === ${q(DOT_ALERT_EN)})`;

// stopTrayWatch disconnects the toggle observer and drops the flags it set.
const stopTrayWatch = `(() => {
  if (window.__wn1TrayWatch) { window.__wn1TrayWatch.disconnect(); delete window.__wn1TrayWatch; }
  delete window.__wn1TrayToggled;
  return true;
})()`;

export async function wn1Checks(h, { page, base, accountKey, teamA, dir, shots = null }) {
  const { check, api, navigateTo, rowAppears, openRow } = h;
  const suffix = Date.now().toString(36);
  const root = `/wn1-${suffix}`;
  const tmp = join(dir, `wn1-${suffix}`);
  const folderDir = join(tmp, 'c\u200bd');
  const dotDir = join(tmp, '..\u200b');
  let rootID = null;
  try {
    rootID = (await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: root, parents: false })).id;
    await navigateTo(page, `/files/${teamA}/${rootID}`);
    await page.waitFor(`!!document.querySelector(${q(UPLOAD)})`, 15000);

    await mkdir(tmp, { recursive: true });
    const local = join(tmp, 'a\u200bb.txt');
    await writeFile(local, 'cleaned\n');
    await page.setFiles(UPLOAD, [local]);
    await rowAppears(page, 'ab.txt', 20000);
    await openTray(page);
    await page.waitFor(`[...document.querySelectorAll('#tray-list p')].some((p) => p.textContent.trim() === ${q(NAME_EN)})`, 15000);
    check(true, 'a picked file named with a zero-width space is listed as ab.txt, and its tray row says the invisible characters or spaces at the ends were removed from its own name');

    const controlled = join(tmp, 'c\u0092d.txt');
    await writeFile(controlled, 'control\n');
    await page.setFiles(UPLOAD, [controlled]);
    await rowAppears(page, 'c\u2019d.txt', 20000);
    await openTray(page);
    await page.waitFor(`[...document.querySelectorAll('#tray-list p')].some((p) => p.textContent.trim() === ${q(NAME_EN)})`, 15000);
    check(true, 'a picked file named with a Windows-1252 control character is listed as c’d.txt, and its tray row says control characters were replaced or removed from its own name');

    const spaced = join(tmp, 'sp.txt ');
    await writeFile(spaced, 'space\n');
    await page.setFiles(UPLOAD, [spaced]);
    await rowAppears(page, 'sp.txt', 20000);
    await openTray(page);
    await page.waitFor(`[...document.querySelectorAll('#tray-list li')].some((li) => li.querySelector('bdi')?.textContent === 'sp.txt' && [...li.querySelectorAll('p')].some((p) => p.textContent.trim() === ${q(NAME_EN)}))`, 15000);
    check(true, 'a picked file whose local name ends in a space is listed as sp.txt, and its tray row says the spaces at the ends were removed from its own name');

    await mkdir(folderDir, { recursive: true });
    await writeFile(join(folderDir, 'e.txt'), 'folder\n');
    await page.setFiles(FOLDER, [folderDir]);
    await page.waitFor(`!!document.querySelector(${q(rowSel('cd'))})`, 15000);
    await openRow(page, 'cd');
    await rowAppears(page, 'e.txt', 15000);
    await navigateTo(page, `/files/${teamA}/${rootID}`);
    await openTray(page);
    await page.waitFor(`[...document.querySelectorAll('#tray-list li')].some((li) => li.querySelector('bdi')?.textContent === 'e.txt')`, 15000);
    const folderRow = await page.evaluate(`(() => {
      const li = [...document.querySelectorAll('#tray-list li')].find((row) => row.querySelector('bdi')?.textContent === 'e.txt');
      if (!li) return null;
      return {
        ps: [...li.querySelectorAll('p')].map((p) => p.textContent),
        folder: li.querySelector('p bdi')?.textContent ?? null,
      };
    })()`);
    check(
      folderRow !== null &&
        folderRow.ps.includes(FOLDER_EN) &&
        folderRow.folder === 'cd' &&
        !folderRow.ps.includes(NAME_EN),
      `a folder pick whose name holds a zero-width space arrives as cd/e.txt, and its row says a folder name lost the characters, naming cd, and not that the file's name did (${JSON.stringify(folderRow)})`,
    );

    // A local folder "..​" cleans to "..", which no folder may be named: the row is refused, no Retry, and nothing is made.
    await mkdir(dotDir, { recursive: true });
    await writeFile(join(dotDir, 'f.txt'), 'refused\n');
    // The tray is opened before the pick and nothing may still be uploading: an upload that ends folds the tray, and a
    // redraw of the list would hide a refused row that appears only with the next render. The second openTray reopens the
    // tray in case that last upload's end folded it while waiting.
    await openTray(page);
    await page.waitFor(`![...document.querySelectorAll('#tray-list li[data-status="uploading"], #tray-list li[data-status="queued"], #tray-list li[data-status="waiting"]')].length`, 15000);
    // Let that last upload's fold finish, then make sure the tray is open before its toggle is watched.
    await sleep(300);
    await openTray(page);
    // From the pick until the alert is read the toggle must not change: expanding a folded tray would redraw the list and
    // hide the bug this check is for, so the row has to appear with no collapse and no re-expand.
    await page.evaluate(`(() => {
      window.__wn1TrayToggled = false;
      const b = document.querySelector('[data-testid="upload-tray"] button[aria-controls="tray-list"]');
      window.__wn1TrayWatch = new MutationObserver((records) => {
        if (records.some((r) => r.attributeName === 'aria-expanded')) window.__wn1TrayToggled = true;
      });
      window.__wn1TrayWatch.observe(b, { attributes: true, attributeFilter: ['aria-expanded'] });
      return !!b;
    })()`);
    await page.setFiles(FOLDER, [dotDir]);
    await page.waitFor(`!!(${dotAlert})`, 15000);
    const trayToggled = await page.evaluate('window.__wn1TrayToggled');
    const dotRow = await page.evaluate(`(() => {
      const p = ${dotAlert};
      if (!p) return null;
      const li = p.closest('li');
      const buttons = [...li.querySelectorAll('button')];
      return {
        alert: p.textContent,
        retry: buttons.some((b) => (b.getAttribute('aria-label') ?? '').startsWith('Retry')),
        dismiss: buttons.some((b) => (b.getAttribute('aria-label') ?? '').startsWith('Dismiss')),
      };
    })()`);
    const rootKids = (await api(base, 'GET', `/api/v1/nodes/${rootID}/children`, accountKey)).items.map((n) => n.name);
    const teamKids = (await api(base, 'GET', `/api/v1/folders/${teamA}/children`, accountKey)).items.map((n) => n.name);
    const refusedNames = (name) => name === 'f.txt' || name === '..' || name === '..\u200b';
    check(
      dotRow !== null &&
        dotRow.alert === DOT_ALERT_EN &&
        dotRow.retry === false &&
        dotRow.dismiss === true &&
        trayToggled === false &&
        !rootKids.some(refusedNames) &&
        !teamKids.some(refusedNames),
      `a folder pick of a local "..​" is refused with its visible name and the reason, without a Retry, with the tray left open and untouched, and neither the section's root nor Team A's root holds it (${JSON.stringify({ dotRow, trayToggled, rootKids, teamKids })})`,
    );
    await page.evaluate(`(() => {
      const p = ${dotAlert};
      const b = p?.closest('li').querySelector('button[aria-label^="Dismiss"]');
      if (b) b.click();
      return !!b;
    })()`);
    await page.waitFor(`!(${dotAlert})`, 15000);
    await page.evaluate(stopTrayWatch);

    if (shots) {
      await openTray(page);
      await setLanguage(page, 'English');
      await setTheme(page, 'Light');
      await mkdir(shots, { recursive: true });
      await shot(page, shots, 'wn1-tray-light.png');
      await setTheme(page, 'Dark');
      await sleep(400);
      await shot(page, shots, 'wn1-tray-dark.png');
      await setTheme(page, 'Light');
      await setLanguage(page, 'עברית');
      await sleep(400);
      await shot(page, shots, 'wn1-tray-he.png');
      await setLanguage(page, 'English');
      check(true, `the tray with the note is saved in ${shots}`);
    }
  } finally {
    await page.evaluate(stopTrayWatch).catch(() => undefined);
    await setLanguage(page, 'English').catch(() => undefined);
    await setTheme(page, 'System').catch(() => undefined);
    await rm(tmp, { recursive: true, force: true }).catch(() => undefined);
    if (rootID) await api(base, 'DELETE', `/api/v1/nodes/${rootID}?permanent=true`, accountKey).catch(() => undefined);
  }
}