// SPDX-License-Identifier: AGPL-3.0-or-later

import { readFile } from 'node:fs/promises';

// The stored copies, read from the page's own database: one complete record per file, and one piece per copy.
const state = `(async () => {
  const read = r => new Promise((resolve, reject) => {
    r.onsuccess = () => resolve(r.result);
    r.onerror = () => reject(r.error);
  });
  const db = await read(indexedDB.open('selfcloud-offline'));
  try {
    const tx = db.transaction(['files','chunks','meta']);
    const files = await read(tx.objectStore('files').getAll());
    const chunks = await read(tx.objectStore('chunks').count());
    const meta = await read(tx.objectStore('meta').count());
    return { files, chunks, meta };
  } finally { db.close(); }
})()`;

// The Offline place (slice off3b): a kept file is listed as Ready, Play plays it through the worker, and Remove all
// empties both the table and the device's store.
export async function off3bChecks(h, { page, base, accountKey, accountID, memberID, adminKey }) {
  const { api, check } = h;
  const folder = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'Offline place' })).id;
  const grant = `/api/v1/accounts/${accountID}/folders/${folder}/grants/${memberID}`;
  await api(base, 'PUT', grant, accountKey, { level: 'read' });
  await h.rawPut(base, `/api/v1/folders/${folder}/files?path=%2Fa-tone.ogg`, accountKey,
    await readFile(new URL('./media/tone.ogg', import.meta.url)), 'audio/ogg');
  const items = (await api(base, 'GET', `/api/v1/folders/${folder}/children?path=%2F`, accountKey)).items;
  const path = '/offline/' + items.find((n) => n.name === 'a-tone.ogg').id;
  const panel = '[data-testid="selection-panel"]';
  try {
    await api(base, 'PATCH', '/api/v1/settings', adminKey, { set: { 'offline.enabled': true } });
    await page.goto(base + '/files/' + folder + '?lang=en');
    // The consent question is asked once per device, and an earlier section may have answered it.
    await page.evaluate(`localStorage.removeItem('selfcloud.offline.consent')`);
    await h.rowAppears(page, 'a-tone.ogg');
    await page.waitFor('!!navigator.serviceWorker.controller');
    await h.selectRow(page, 'a-tone.ogg');
    await h.clickOn(page, panel + ' button[aria-label="Keep offline"]');
    await page.waitFor(`document.querySelector('.ant-modal-confirm')?.textContent.includes("Files kept offline stay on this device until you sign out. Don't use this on a shared computer.")`);
    await h.clickOn(page, '.ant-modal-confirm .ant-btn-primary');
    await page.waitFor(`!!document.querySelector('${panel} button[aria-label="Remove offline copy"]')`, 15000);
    await h.clickOn(page, '[data-testid="selection-clear"]');
    await page.waitFor(`${state}.then((s) => s.files.some((f) => f.complete && f.name === 'a-tone.ogg') && s.chunks === s.files.length)`, 15000);

    await page.goto(base + '/kept?lang=en');
    await page.waitFor(`document.querySelector('h1')?.textContent === 'Offline'`);
    await page.waitFor(`[...document.querySelectorAll('tbody tr.ant-table-row')].some((r) => r.textContent.includes('a-tone.ogg') && r.textContent.includes('Ready'))`, 15000);
    check(true, 'the Offline place lists the kept audio as Ready');

    await page.send('Runtime.evaluate', {
      expression: `document.querySelector('tbody tr.ant-table-row button[aria-label="Play"]').click()`,
      userGesture: true,
      awaitPromise: true,
      returnByValue: true,
    });
    await page.waitFor(`!!document.querySelector('audio')`);
    await page.waitFor(`document.querySelector('audio').currentTime > 0.1 && !document.querySelector('audio').paused`, 15000);
    check(await page.evaluate(`new URL(document.querySelector('audio').currentSrc).pathname === '${path}'`),
      'Play plays the kept audio through the worker');

    await h.clickButton(page, 'Remove all');
    await page.waitFor(`document.querySelector('.ant-modal-confirm')?.textContent.includes('Remove the 1 offline copies from this device?')`);
    await h.clickOn(page, '.ant-modal-confirm .ant-btn-primary');
    await page.waitFor(`!document.querySelector('tbody tr.ant-table-row')`, 10000);
    await page.waitFor(`${state}.then((s) => !s.files.length && !s.chunks)`);
    check(true, 'Remove all empties the table and the offline store');
  } finally {
    await api(base, 'PATCH', '/api/v1/settings', adminKey, { reset: ['offline.enabled'] }).catch(() => undefined);
    await api(base, 'DELETE', grant, accountKey).catch(() => undefined);
    await page.goto(base + '/files?lang=en').catch(() => undefined);
  }
}
