// SPDX-License-Identifier: AGPL-3.0-or-later

import { readFile } from 'node:fs/promises';
import { minimalPDF } from './convertFake.mjs';
import { dblClick, point } from './media.mjs';

// The real page and worker use the same profile. Inspect all three stores, including orphaned chunks.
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
const empty = state + '.then(s => !s.files.length && !s.chunks && !s.meta)';
const panel = '[data-testid="selection-panel"]';
const audio = "document.querySelector('audio, video')";

export async function off2Checks(h, { page, base, accountKey, accountID, memberID, adminKey }) {
  const { api, check } = h;
  const folder = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'Kept files' })).id;
  const grant = `/api/v1/accounts/${accountID}/folders/${folder}/grants/${memberID}`;
  const allow = () => api(base, 'PUT', grant, accountKey, { level: 'read' });
  await allow();
  const put = (name, bytes, type) => h.rawPut(base, `/api/v1/folders/${folder}/files?path=%2F${name}`, accountKey, bytes, type);
  await put('sample.ogg', await readFile(new URL('./media/tone-long.ogg', import.meta.url)), 'audio/ogg');
  await put('sample.pdf', minimalPDF(), 'application/pdf');
  const items = (await api(base, 'GET', `/api/v1/folders/${folder}/children?path=%2F`, accountKey)).items;
  const path = name => '/offline/' + items.find(n => n.name === name).id;
  const responses = [];
  const received = ({ requestId, response }) => responses.push({ ...response, requestId });
  const network = offline => page.send('Network.emulateNetworkConditions', { offline, latency: 0, downloadThroughput: -1, uploadThroughput: -1 });
  const open = async () => {
    await page.goto(base + '/files/' + folder + '?lang=en');
    await h.rowAppears(page, 'sample.ogg');
    await page.waitFor('!!navigator.serviceWorker.controller');
  };
  const keep = async (name, first = false) => {
    await h.selectRow(page, name);
    await h.clickOn(page, panel + ' button[aria-label="Keep offline"]');
    if (first) {
      await page.waitFor(`document.querySelector('.ant-modal-confirm')?.textContent.includes("Files kept offline stay on this device until you sign out. Don't use this on a shared computer.")`);
      await h.clickOn(page, '.ant-modal-confirm .ant-btn-primary');
    }
    await page.waitFor(`!!document.querySelector('${panel} button[aria-label="Remove offline copy"]')`, 15000);
    await h.clickOn(page, '[data-testid="selection-clear"]');
    check(await page.evaluate(state + `.then(s => s.files.some(f => f.complete && f.name === '${name}') && s.chunks === s.files.length)`), name + ' has a complete offline copy');
  };
  // The embedding app's single logout (decision 211): the account's key ends the member's sessions on the server.
  const apiBusy = () => [...page.inflight.values()].some((r) => r.url.startsWith(base + '/api/v1/'));
  // The checks after it need the app to be unaware here: a store that is already empty means a request of the app's own
  // got a 401 first (the folder tree reads again whenever a branch mounts: staleTime 0), and that run would leave the
  // language or boot-401 path untested. So the precondition is set up again with rearm, up to three times, and never passes.
  // A continuous quiet window, not one instant: the folder tree reads one level at a time (each level mounts after its parent's
  // read), so "nothing in flight" can hold between two links of a chain. It waits for QUIET_MS with no API request in flight and
  // no request sent at all, up to 30 s, and fails with the URLs sent in the last QUIET_MS if the app never goes quiet.
  const QUIET_MS = 1500;
  const sentAt = [];
  const settled = async (what) => {
    const cap = Date.now() + 30000;
    let count = page.sent.length;
    let since = Date.now();
    while (Date.now() < cap) {
      const now = Date.now();
      while (sentAt.length < page.sent.length) sentAt.push(now);
      if (page.sent.length !== count || apiBusy()) {
        count = page.sent.length;
        since = now;
      } else if (now - since >= QUIET_MS) return;
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
    const recent = page.sent.filter((q, i) => sentAt[i] >= Date.now() - QUIET_MS).map((q) => `${q.method} ${q.url.replace(base, '')}`);
    check(false, `the open app went quiet for ${QUIET_MS} ms within 30 s before ${what} (sent in the last ${QUIET_MS} ms: ${recent.join(', ') || 'none'})`);
  };
  const revoke = async (what, rearm) => {
    for (let attempt = 1; attempt <= 3; attempt++) {
      // Let the app's own refetches finish first, so the end does not race them.
      await settled('the session end');
      await api(base, 'POST', `/api/v1/accounts/${accountID}/users/${memberID}/sessions/end`, accountKey, {});
      if (!(await page.evaluate(empty))) {
        check(true, `ending the session on the server leaves the open app unaware (${what}, attempt ${attempt})`);
        return;
      }
      await page.waitFor(`!!document.getElementById('login-email')`, 15000).catch(() => undefined);
      await rearm();
    }
    check(false, `ending the session on the server left the open app unaware in none of 3 attempts (${what}): the app's own request was refused first`);
  };
  // The session was ended on the server on purpose, so the requests it refuses are expected. Wait for the API's requests to
  // settle, and answer their 401 URLs, so the log entries they leave can be dropped once the section is over.
  // The step's action must start with no app request of the old page in flight, so none of them can land in its window.
  const quiet = async () => {
    await settled('the step');
    const busy = [...page.inflight.values()].filter((r) => r.url.startsWith(base + '/api/v1/')).map((r) => r.url);
    check(busy.length === 0, `no app API request is in flight before the step starts (in flight: ${busy.join(', ') || 'none'})`);
  };
  // sentFrom is page.sent.length just before the step's action. The first app request refused with a 401 is the one api.ts
  // handles, and it wipes, so it must have been sent by the step (index >= sentFrom). expected is a request the step must
  // have sent and had refused ({ method, path }).
  // observe waits for the requests to settle and lists the refused ones in order, with no check, so the caller can tell the race
  // (the open app's own read refused before the step) from any other failure; verify makes the checks.
  const everRefused = new Set();
  const observe = async (responsesFrom, sentFrom) => {
    const deadline = Date.now() + 10000;
    while (Date.now() < deadline && apiBusy()) await new Promise((resolve) => setTimeout(resolve, 100));
    const busy = [...page.inflight.values()].filter((r) => r.url.startsWith(base + '/api/v1/')).map((r) => r.url);
    const answered = responses.slice(responsesFrom)
      .filter((r) => r.status === 401 && r.url.startsWith(base + '/api/v1/'))
      .map((r) => {
        const index = page.sent.findIndex((q) => q.requestId === r.requestId);
        const url = new URL(r.url);
        const method = page.sent[index]?.method ?? '?';
        const where = r.url === standIn ? 'stand-in' : index >= sentFrom ? 'by step' : 'sent before step';
        return { url: r.url, index, method, path: url.pathname, own: r.url !== standIn, byStep: index >= sentFrom, label: `${method} ${url.pathname}${url.search} [${where}]` };
      });
    const refused = new Set(answered.map((r) => r.url));
    for (const url of refused) everRefused.add(url);
    // Only requests sent through the app's api() can empty the store (web/src/lib/api.ts: a 401 for an authenticated request
    // issued under the current session runs wipe()). The stand-in is a raw fetch, so it never does.
    const first = answered.find((r) => r.own);
    return { busy, answered, refused, first, names: answered.map((r) => r.label).join(', ') || 'none' };
  };
  const verify = ({ busy, answered, refused, first, names }, expected) => {
    check(busy.length === 0, `the ended session's API requests have settled (still in flight: ${busy.join(', ') || 'none'})`);
    check(refused.size >= 1, `the ended session's request is refused with a 401 (${refused.size})`);
    check(answered.some((r) => r.method === expected.method && r.path === expected.path && r.byStep),
      `the step's own ${expected.method} ${expected.path} is among the refused requests (in order: ${names})`);
    check(Boolean(first) && first.byStep, `the first app request refused was sent by the step (in order: ${names})`);
    return refused;
  };
  // It stands in for the open app's own requests, such as the folder tree's, so the cleanup is tested in every run.
  const standIn = base + `/api/v1/folders/${folder}/children?path=%2F&limit=1`;
  const waitLogged = async (url, ms = 5000) => {
    const deadline = Date.now() + ms;
    while (Date.now() < deadline && !page.errors.some((e) => e.includes('status of 401') && e.includes(url))) {
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
  };
  // A play started by the page itself, as a press would, so the browser's autoplay rule does not refuse it.
  const play = () => page.send('Runtime.evaluate', { expression: `${audio}.play().then(() => true, () => false)`, userGesture: true, awaitPromise: true, returnByValue: true });
  // Drops the ended session's 401 log lines (every attempt's refused URLs, and every 401 /api/v1 response in the language
  // window and the boot window, the stand-in's among them) from page.errors, so a failed section cannot fail the sections
  // after it. It makes no check. A window whose end was never set (the section failed inside it) runs to the end of what was
  // recorded. The removal runs at the end of the section, after the later steps have taken seconds, so a 401 log that arrived
  // late is dropped too.
  let languageFrom;
  let languageTo;
  let languageErrorsFrom;
  let bootFrom;
  let bootTo;
  const dropEnded = () => {
    if (languageFrom === undefined) return;
    const refused = new Set(everRefused);
    // A request the app sends while its session is ended, before the person signs in again, belongs to the ended session.
    const windows = [responses.slice(languageFrom, languageTo)];
    if (bootFrom !== undefined) windows.push(responses.slice(bootFrom, bootTo));
    for (const r of windows.flat()) {
      if (r.status === 401 && r.url.startsWith(base + '/api/v1/')) refused.add(r.url);
    }
    const added = page.errors.slice(languageErrorsFrom);
    const kept = added.filter((e) => !(e.includes('status of 401') && [...refused].some((url) => e.includes(url))));
    page.errors.splice(languageErrorsFrom, added.length, ...kept);
  };
  // Earlier sections leave the member a deep saved folder tree that re-opens level by level on each load: start with it empty.
  const treeKey = JSON.stringify(`selfcloud.tree.v2.${memberID}`);
  let savedTree;
  page.on('Network.responseReceived', received);
  try {
    await api(base, 'PATCH', '/api/v1/settings', adminKey, { set: { 'offline.enabled': true } });
    savedTree = await page.evaluate(`localStorage.getItem(${treeKey})`);
    await page.evaluate(`localStorage.setItem(${treeKey}, '{"expanded":[]}')`);
    await open();
    // The consent question is asked once per device, and an earlier section may have answered it.
    await page.evaluate(`localStorage.removeItem('selfcloud.offline.consent')`);
    await keep('sample.ogg', true);
    await keep('sample.pdf');
    await network(true);
    await page.waitFor('!navigator.onLine');
    await dblClick(page, await point(page, 'sample.ogg'));
    await page.waitFor(`${audio}?.readyState >= 2`, 15000);
    await play();
    await page.waitFor(`${audio}.currentTime > 0.1 && !${audio}.paused`);
    check(await page.evaluate(`new URL(${audio}.currentSrc).pathname === '${path('sample.ogg')}'`), 'audio plays through the worker with no network');
    await page.evaluate(`${audio}.currentTime = ${audio}.duration / 2`);
    await page.waitFor(`!${audio}.seeking && ${audio}.currentTime > ${audio}.duration / 2 + 0.1`);
    check(true, 'audio seeks and continues playing');
    await page.evaluate(`${audio}.pause()`);
    await h.openRow(page, 'sample.pdf');
    await page.waitFor(`!!document.querySelector('iframe[title="sample.pdf"][src="${path('sample.pdf')}"]')`);
    await page.waitFor(`performance.getEntriesByName('${base + path('sample.pdf')}').some(e => e.initiatorType === 'iframe')`);
    check(responses.some(r => r.url === base + path('sample.pdf') && r.fromServiceWorker && r.mimeType === 'application/pdf' && r.status === 200),
      'the offline PDF iframe receives the PDF from the service worker');
    await network(false);
    await h.press(page, '[data-preview-stage]', 'Escape');
    await page.waitFor('!document.querySelector("[data-preview-stage]")');
    await h.signOut(page);
    check(await page.evaluate(empty), 'sign-out clears the files, chunks and current user');

    await h.signIn(page, h.MEMBER);
    await open();
    await keep('sample.pdf');
    await api(base, 'DELETE', grant, accountKey);
    await page.goto(base + '/files?lang=en');
    await page.waitFor(state + '.then(s => s.meta === 1 && !s.files.length && !s.chunks)');
    check(true, 'a revoked grant removes the copy at the next start');
    await allow();
    await open();
    await keep('sample.ogg');
    languageFrom = responses.length;
    languageErrorsFrom = page.errors.length;
    // Ends the session on the server with the app open and unaware, then sets the stand-in and waits for quiet.
    let attemptFrom = 0;
    const endLanguageSession = async () => {
      attemptFrom = responses.length;
      await revoke('language path', async () => { await h.signIn(page, h.MEMBER); await open(); await keep('sample.ogg'); });
      await page.evaluate(`fetch('${standIn}').then((r) => r.text()).catch(() => undefined); true`);
      await waitLogged(standIn);
      check(page.errors.some((e) => e.includes('status of 401') && e.includes(standIn)), 'the ended session logs the stand-in request\'s 401');
      await quiet();
    };
    await endLanguageSession();
    // Only the race signature is retried: the open app's own read was refused before the step's request. Any other failure is final.
    for (let attempt = 1; ; attempt++) {
      // quiet() let the app's own requests finish, so a read sent after the session end is already answered here: the store is
      // wiped and the app is on the sign-in page, and the step would send nothing. Detect that before the click.
      const early = await observe(attemptFrom, page.sent.length);
      if (early.first) {
        if (attempt === 3) check(false, `the open app's own read was refused before the step in all 3 attempts (in order: ${early.names})`);
        console.log(`off2 language path raced before the step (attempt ${attempt}): ${early.names}`);
        await h.signIn(page, h.MEMBER);
        await open();
        await keep('sample.ogg');
        await endLanguageSession();
        continue;
      }
      const languageSent = page.sent.length;
      // A language choice in the open app sends PATCH /me.
      await h.clickOn(page, '[data-testid="language"]');
      await h.clickOn(page, '.ant-dropdown-menu-item span[lang="en"]');
      await page.waitFor(`!!document.getElementById('login-email')`);
      const seen = await observe(attemptFrom, languageSent);
      if (attempt < 3 && seen.first && !seen.first.byStep) {
        console.log(`off2 language path raced (attempt ${attempt}): ${seen.names}`);
        await h.signIn(page, h.MEMBER);
        await open();
        await keep('sample.ogg');
        await endLanguageSession();
        continue;
      }
      verify(seen, { method: 'PATCH', path: '/api/v1/me' });
      break;
    }
    check(await page.evaluate(empty), 'the next session call in the open tab clears all offline data');

    await h.signIn(page, h.MEMBER);
    languageTo = responses.length;
    await open();
    await keep('sample.pdf');
    // No app page is open while the session ends, so none of its own reads can be refused before the step. The boot path has
    // no "open app unaware" check (revoke) and no stand-in on purpose: the language path runs both in every run, and keep()
    // above already proves the PDF copy.
    await page.goto('about:blank');
    bootFrom = responses.length;
    await api(base, 'POST', `/api/v1/accounts/${accountID}/users/${memberID}/sessions/end`, accountKey, {});
    const bootSent = page.sent.length;
    await page.goto(base + '/files');
    await page.waitFor(`!!document.getElementById('login-email')`);
    verify(await observe(bootFrom, bootSent), { method: 'GET', path: '/api/v1/me' });
    check(await page.evaluate(empty), 'a boot 401 clears all offline data before sign-in');
    await h.signIn(page, h.MEMBER);
    bootTo = responses.length;
    dropEnded();
    check(page.errors.every((e) => !e.includes(standIn)), 'the ended session\'s 401s are removed from the page errors');
  } finally {
    // The clean-up must not hide the step that failed: the grant may already be gone.
    try { dropEnded(); } catch (e) { console.log(`off2 clean-up of the ended session's 401 lines failed: ${e}`); }
    page.off('Network.responseReceived', received);
    await network(false).catch(() => undefined);
    await api(base, 'PATCH', '/api/v1/settings', adminKey, { reset: ['offline.enabled'] }).catch(() => undefined);
    await api(base, 'DELETE', grant, accountKey).catch(() => undefined);
    await page.goto(base + '/files?lang=en').catch(() => undefined);
    if (savedTree !== undefined) {
      await page.evaluate(savedTree === null ? `localStorage.removeItem(${treeKey})` : `localStorage.setItem(${treeKey}, ${JSON.stringify(savedTree)})`).catch(() => undefined);
    }
  }
}
