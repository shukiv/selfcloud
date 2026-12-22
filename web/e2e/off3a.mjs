// SPDX-License-Identifier: AGPL-3.0-or-later

import { readFile } from 'node:fs/promises';
import { minimalPDF } from './convertFake.mjs';
import { workerNetwork } from './pwa.mjs';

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

// The offline start page (slice off3a): with the network cut, the installed app's start page lists the audio and PDF kept on
// the device, plays the audio through the worker and opens the PDF through it.
export async function off3aChecks(h, { page, base, accountKey, accountID, memberID, adminKey, wsUrl }) {
  const { api, check } = h;
  const folder = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'Offline start page' })).id;
  const grant = `/api/v1/accounts/${accountID}/folders/${folder}/grants/${memberID}`;
  await api(base, 'PUT', grant, accountKey, { level: 'read' });
  const put = (name, bytes, type) => h.rawPut(base, `/api/v1/folders/${folder}/files?path=%2F${name}`, accountKey, bytes, type);
  await put('a-tone.ogg', await readFile(new URL('./media/tone-long.ogg', import.meta.url)), 'audio/ogg');
  await put('b-page.pdf', minimalPDF(), 'application/pdf');
  const items = (await api(base, 'GET', `/api/v1/folders/${folder}/children?path=%2F`, accountKey)).items;
  const path = name => '/offline/' + items.find(n => n.name === name).id;
  const network = offline => page.send('Network.emulateNetworkConditions', { offline, latency: 0, downloadThroughput: -1, uploadThroughput: -1 });
  const panel = '[data-testid="selection-panel"]';
  const keep = async (name, first = false) => {
    await h.selectRow(page, name);
    await h.clickOn(page, panel + ' button[aria-label="Keep offline"]');
    if (first) {
      await page.waitFor(`document.querySelector('.ant-modal-confirm')?.textContent.includes("Files kept offline stay on this device until you sign out. Don't use this on a shared computer.")`);
      await h.clickOn(page, '.ant-modal-confirm .ant-btn-primary');
    }
    await page.waitFor(`!!document.querySelector('${panel} button[aria-label="Remove offline copy"]')`, 15000);
    await h.clickOn(page, '[data-testid="selection-clear"]');
    await page.waitFor(`(${state}).then((s) => s.files.some((f) => f.complete && f.name === '${name}') && s.chunks === s.files.length)`, 15000);
  };
  let cutWorker = null;
  try {
    await api(base, 'PATCH', '/api/v1/settings', adminKey, { set: { 'offline.enabled': true } });
    await page.goto(base + '/files/' + folder + '?lang=en');
    // The consent question is asked once per device, and an earlier section may have answered it.
    await page.evaluate(`localStorage.removeItem('selfcloud.offline.consent')`);
    await h.rowAppears(page, 'a-tone.ogg');
    await page.waitFor('!!navigator.serviceWorker.controller');
    await keep('a-tone.ogg', true);
    await keep('b-page.pdf');
    await network(true);
    await page.waitFor('!navigator.onLine');
    cutWorker = await workerNetwork(wsUrl, true);
    await page.goto(base + '/');
    await page.waitFor(`document.querySelectorAll('#kept-list li').length === 2`);
    const listed = await page.evaluate(`[...document.querySelectorAll('#kept-list li .kept-name')].map((n) => n.textContent).join('\\n')`);
    check(listed.includes('a-tone.ogg') && listed.includes('b-page.pdf'), 'the offline start page lists both kept files by name');
    await page.send('Runtime.evaluate', {
      expression: `document.querySelector('#kept-list li:first-child button').click()`,
      userGesture: true,
      awaitPromise: true,
      returnByValue: true,
    });
    await page.waitFor(`!!document.querySelector('#player audio')`);
    await page.waitFor(`document.querySelector('#player audio').currentTime > 0.1 && !document.querySelector('#player audio').paused`, 15000);
    check(await page.evaluate(`new URL(document.querySelector('#player audio').currentSrc).pathname === '${path('a-tone.ogg')}'`),
      'Play plays the kept audio through the worker with no network');
    const opened = await page.evaluate(`fetch(document.querySelector('#kept-list li:last-child a').href).then((r) => ({ status: r.status, type: r.headers.get('content-type') }))`);
    check(opened.status === 200 && opened.type === 'application/pdf', 'Open answers 200 application/pdf from the worker');
  } finally {
    await cutWorker?.restore().catch(() => undefined);
    await network(false).catch(() => undefined);
    await api(base, 'PATCH', '/api/v1/settings', adminKey, { reset: ['offline.enabled'] }).catch(() => undefined);
    await api(base, 'DELETE', grant, accountKey).catch(() => undefined);
    await page.goto(base + '/files?lang=en').catch(() => undefined);
  }
}
