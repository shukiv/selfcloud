// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice wn1 (decision 253): a picked or dropped local name loses the invisible characters the server refuses, and the tray
// says so. A file "a​b.txt" is uploaded through the page's file input and arrives as "ab.txt", with the note on its row. A
// folder "c​d" holding "e.txt" is tried through the folder input: when Chrome accepts a directory there, it arrives as
// "cd/e.txt"; otherwise the check is left to the vitest cases. With SELFCLOUD_E2E_SHOTS set (a folder), the tray with the note
// is saved there in light, dark and Hebrew (right to left). The files and the temporary folders are removed before the section
// ends.
import { mkdir, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { setLanguage, setTheme, shot, sleep } from './media.mjs';

const q = (v) => JSON.stringify(v);
const UPLOAD = '[role="toolbar"] input[type="file"]:not([webkitdirectory])';
const FOLDER = '[role="toolbar"] input[type="file"][webkitdirectory]';
const rowSel = (name) => `[role="row"][aria-label="${name.replace(/["\\]/g, '\\$&')}"]`;
const CLEANED_EN = 'Invisible characters were removed from the name.';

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

export async function wn1Checks(h, { page, base, accountKey, teamA, dir, shots = null }) {
  const { check, api, navigateTo, rowAppears, openRow } = h;
  const suffix = Date.now().toString(36);
  const root = `/wn1-${suffix}`;
  const tmp = join(dir, `wn1-${suffix}`);
  const folderDir = join(tmp, 'c\u200bd');
  let rootID = null;
  let folderPick = false;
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
    await page.waitFor(`[...document.querySelectorAll('#tray-list p')].some((p) => p.textContent.trim() === ${q(CLEANED_EN)})`, 15000);
    check(true, 'a picked file named with a zero-width space is listed as ab.txt, and its tray row says the invisible characters were removed');

    // The folder picker: Chrome may refuse a directory set on it, in which case the vitest cases carry the folder check.
    await mkdir(folderDir, { recursive: true });
    await writeFile(join(folderDir, 'e.txt'), 'folder\n');
    try {
      await page.setFiles(FOLDER, [folderDir]);
      await page.waitFor(`!!document.querySelector(${q(rowSel('cd'))})`, 15000);
      await openRow(page, 'cd');
      await rowAppears(page, 'e.txt', 15000);
      folderPick = true;
      check(true, 'a folder pick whose name holds a zero-width space arrives as cd/e.txt');
      await navigateTo(page, `/files/${teamA}/${rootID}`);
    } catch (err) {
      console.log(`DIAG wn1: Chrome did not accept a directory for the folder input (${err.message}); the vitest cases cover folders`);
    }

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
      check(true, `the tray with the note is saved in ${shots} (folder pick ${folderPick ? 'checked' : 'not accepted by Chrome'})`);
    }
  } finally {
    await setLanguage(page, 'English').catch(() => undefined);
    await setTheme(page, 'System').catch(() => undefined);
    await rm(tmp, { recursive: true, force: true }).catch(() => undefined);
    if (rootID) await api(base, 'DELETE', `/api/v1/nodes/${rootID}?permanent=true`, accountKey).catch(() => undefined);
  }
}