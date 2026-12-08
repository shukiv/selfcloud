// SPDX-License-Identifier: AGPL-3.0-or-later
// The anyone-link, drop-link and link checks (sharing interface, part v3). The check texts are those of the Svelte
// suite, word for word, so the PASS lists before and after the flip agree for this part. The helpers of run.mjs are
// passed in as h (h.check, h.api, h.signIn, h.signOut, h.navigateTo, h.setInput, h.OWNER, h.MEMBER, and the rest).
// Selectors follow the React DOM: antd alerts (.ant-alert), the share dialog's ids and names, and the visitor page's
// classes (.files-list, .crumbs, .public-preview, .dropzone, and .rows for the drop page's sent files).

import { mkdtemp, readdir, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { publicLinksDeleteAllChecks } from './shareDialog.mjs';

const q = (v) => JSON.stringify(v);

// linkChecks: a share link, end to end. The owner makes an organisation link on a directory in a team space that
// allows links, through the share dialog, and copies its URL once. Signed out, the browser opens the URL: the page
// strips the secret from the address and sends the visitor to sign-in, which returns it to the link page. The member
// is then in the directory, lists it under Shared with me, and the owner removes the link with Restricted. The
// same URL is then refused, and the member loses the directory.
export async function linkChecks(page, { base, accountID, accountKey }, h) {
  const fld = (await h.api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'Link Hall' })).id;
  await h.api(base, 'PATCH', `/api/v1/folders/${fld}/settings`, accountKey, { allow_links: true });
  const plans = await h.api(base, 'POST', `/api/v1/folders/${fld}/directories`, accountKey, { path: '/Plans', parents: false });
  await h.rawPut(base, `/api/v1/folders/${fld}/files?path=%2FPlans%2Fbrief.txt`, accountKey, 'the brief\n');
  // An image, so the visitor's file view has a preview: a real one-pixel PNG, so the browser draws it without an error.
  const pixel = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==', 'base64');
  await h.rawPut(base, `/api/v1/folders/${fld}/files?path=%2FPlans%2Fplan.png`, accountKey, pixel, 'image/png');
  // A subfolder two levels down, so the visitor's path has a button and a separator to line up (pb1).
  await h.api(base, 'POST', `/api/v1/folders/${fld}/directories`, accountKey, { path: '/Plans/Notes', parents: false });
  await h.api(base, 'POST', `/api/v1/folders/${fld}/directories`, accountKey, { path: '/Plans/Notes/Deep', parents: false });

  // The owner shares Plans through an organisation link, and copies the URL the dialog shows once.
  if (await page.evaluate(`!!document.querySelector('[data-testid="account-menu"]')`)) await h.signOut(page);
  else await page.goto(base + '/login');
  await h.signIn(page, h.OWNER);
  await h.navigateTo(page, `/files/${fld}`);
  await page.waitFor(`location.pathname === '/files/${fld}'`);
  await h.rowAppears(page, 'Plans');
  await h.selectRow(page, 'Plans');
  await h.clickButton(page, 'Share');
  await page.waitFor(`!!document.getElementById('share-general')`);
  await h.clickOn(page, `input[name="share-general-access"][value="organisation"]`);
  await h.clickButton(page, 'Create link');
  await page.waitFor(`!!document.querySelector('.made input')`);
  const url = await page.evaluate(`document.querySelector('.made input').value`);
  h.check(url.startsWith(base + '/s#') && url.slice(base.length + 3).length === 43, 'the owner makes an organisation link, and the dialog shows its URL once');
  await h.press(page, '[role="dialog"]', 'Escape');
  await page.waitFor(`!document.querySelector('[role="dialog"]')`);

  // Signed out, the URL leaves the secret out of the address and sends the visitor to sign in.
  await h.signOut(page);
  await page.goto(url);
  await page.waitFor(`location.pathname === '/login' && !!document.getElementById('login-email')`);
  const stripped = await page.evaluate(`location.hash === '' && location.pathname === '/login'`);
  h.check(stripped, 'the link page strips the secret from the address, and sends a signed-out visitor to sign in');
  await h.signInHere(page, h.MEMBER);
  // The item's own address opens its folder with the item selected.
  await page.waitFor(`location.pathname.endsWith('/${plans.id}') && !location.hash`);
  h.check(true, 'a member opens the link, and lands on the item it names, with no secret in the address');
  const kept = await page.evaluate(`sessionStorage.getItem('selfcloud.share.secret')`);
  h.check(kept === null, 'the secret is gone from session storage once used');
  await h.clickNav(page, 'Shared with me');
  await page.waitFor(`location.pathname === '/shared' && !!document.querySelector('.shared a[href="/n/${plans.id}"]')`);
  h.check(true, 'the item the link opened is listed under Shared with me');

  // The owner removes the link with Restricted. The member loses the item at once, and the URL no longer opens it.
  await h.signOut(page);
  await h.signIn(page, h.OWNER);
  await h.navigateTo(page, `/files/${fld}`);
  await page.waitFor(`location.pathname === '/files/${fld}'`);
  await h.rowAppears(page, 'Plans');
  await h.selectRow(page, 'Plans');
  await h.clickButton(page, 'Share');
  await page.waitFor(`!!document.querySelector('input[name="share-general-access"][value="restricted"]')`);
  await h.clickOn(page, `input[name="share-general-access"][value="restricted"]`);
  await page.waitFor(`document.querySelector('input[name="share-general-access"][value="restricted"]').checked`);
  await h.press(page, '[role="dialog"]', 'Escape');
  await page.waitFor(`!document.querySelector('[role="dialog"]')`);
  h.check(true, 'the owner removes the link with Restricted');

  await h.signOut(page);
  await h.signIn(page, h.MEMBER);
  await h.clickNav(page, 'Shared with me');
  await page.waitFor(`location.pathname === '/shared' && !document.querySelector('.shared a[href="/n/${plans.id}"]')`);
  h.check(true, 'the member loses the item when the link is removed');
  await page.goto(url);
  await page.waitFor(`!!document.querySelector('.ant-alert') && !!document.querySelector('.ant-alert').textContent.includes("doesn't work")`, 15000);
  h.check(true, 'the removed link shows the one message a dead link gets');
  await anyoneLinkChecks(page, { base, accountID, accountKey, fld, plans }, h);
  await dropLinkChecks(page, { base, accountID, accountKey, fld, plans }, h);
  // Manage > Links: the anyone link and the drop link go, the organisation link stays.
  await publicLinksDeleteAllChecks(page, { base, accountID, accountKey, fld, check: h.check, OWNER: h.OWNER });
}

// anyoneLinkChecks: the owner turns on links that anyone can open, and makes one on Plans with a password. A
// signed-out visitor opens it, is asked for the password, is refused a wrong one, then sees the folder, previews
// a file, and cannot reach an item outside the link. The owner deletes the link, and the visitor gets the one message.
async function anyoneLinkChecks(page, { base, accountID, accountKey, fld, plans }, h) {
  const PASSWORD = 'open sesame 2026';
  const outside = (await h.api(base, 'POST', `/api/v1/folders/${fld}/directories`, accountKey, { path: '/Other', parents: false })).id;

  // The owner turns the account's switch on in Manage > Overview. The session reads the switch when it starts, so the
  // owner signs in again after the change.
  await h.signOut(page);
  await h.signIn(page, h.OWNER);
  await h.navigateTo(page, '/manage');
  // The switch appears once the policy has loaded; a click that finds no switch yet is tried again.
  await page.waitFor(`(() => { const el = document.getElementById('public-links-switch'); if (!el) return false; el.click(); return true; })()`);
  await page.waitFor(`document.getElementById('public-links-switch').checked`);
  await h.signOut(page);
  await h.signIn(page, h.OWNER);
  h.check(true, 'the owner turns on links that anyone can open in Manage > Overview');

  // The owner makes a link on Plans that anyone can open, with a password, and copies the URL the dialog shows once.
  await h.navigateTo(page, `/files/${fld}`);
  await h.rowAppears(page, 'Plans');
  await h.selectRow(page, 'Plans');
  await h.clickButton(page, 'Share');
  await page.waitFor(`!!document.getElementById('share-general')`);
  await page.waitFor(`!!document.querySelector('input[name="share-general-access"][value="anyone"]')`);
  await h.clickOn(page, `input[name="share-general-access"][value="anyone"]`);
  await page.waitFor(`!!document.getElementById('share-anyone-password')`);
  await h.setInput(page, 'share-anyone-password', PASSWORD);
  await h.clickButton(page, 'Create link');
  await page.waitFor(`!!document.querySelector('.made input')`);
  const url = await page.evaluate(`document.querySelector('.made input').value`);
  h.check(url.startsWith(base + '/s#') && url.slice(base.length + 3).length === 43, 'the owner makes a link that anyone can open, with a password');
  await h.press(page, '[role="dialog"]', 'Escape');
  await page.waitFor(`!document.querySelector('[role="dialog"]')`);

  // A signed-out visitor is asked for the password; a wrong one is refused with the message; the right one opens it.
  await h.signOut(page);
  await page.goto(url);
  await page.waitFor(`!!document.getElementById('share-password')`);
  h.check(true, 'a signed-out visitor is asked for the password of a link that anyone can open');
  await h.setInput(page, 'share-password', 'not the password');
  await h.clickButton(page, 'Open');
  await page.waitFor(`!!document.querySelector('.ant-alert-error') && !!document.querySelector('.ant-alert-error').textContent.includes('not right')`);
  h.check(true, 'a wrong password is refused with its message');
  await h.setInput(page, 'share-password', PASSWORD);
  await h.clickButton(page, 'Open');
  const linksBefore = page.sent.filter((r) => r.method === 'POST' && /\/api\/v1\/nodes\/[^/]+\/links$/.test(r.url)).length;
  await page.waitFor(`!!document.querySelector('.public-browse .files-list') && [...document.querySelectorAll('h1')].some((h) => h.textContent === 'Plans')`, 15000);
  const listed = await page.evaluate(`document.querySelector('.files-list').textContent`);
  h.check(listed.includes('brief.txt') && listed.includes('plan.png'), 'the visitor sees the folder, with no sign-in');
  const kept = await page.evaluate(`location.hash.length > 1`);
  h.check(kept, 'the secret stays in the address, so a reload works');
  const stored = await page.evaluate(`sessionStorage.getItem('selfcloud.share.secret')`);
  h.check(stored === null, 'nothing about the visit is left in session storage');

  // The folder is listed as My files lists it (pb1): the table's headers, no owner columns or checkboxes, and a Download
  // icon on every file row. No file link is asked for before a click.
  const heads = await page.evaluate(`[...document.querySelectorAll('.files-list th')].map((th) => th.textContent)`);
  h.check(heads.some((x) => x.includes('Name')) && heads.some((x) => x.includes('Size')) && heads.some((x) => x.includes('Modified')) && !heads.some((x) => x.includes('Your access')), "the visitor's table has Name, Size and Modified, and no owner columns");
  const boxes = await page.evaluate(`document.querySelectorAll('.files-list input[type="checkbox"], .files-list .ant-checkbox').length`);
  h.check(boxes === 0, "the visitor's table has no checkboxes");
  const marks = await page.evaluate(`({ rowMarks: document.querySelectorAll('.files-list button.row-mark').length, headMark: document.querySelectorAll('.files-list button.head-mark').length, badges: document.querySelectorAll('.files-list .check-badge').length })`);
  h.check(marks.rowMarks === 0 && marks.headMark === 0 && marks.badges === 0, `the visitor's table has no selection marks or badges (${JSON.stringify(marks)})`);
  const rowHasDownload = (name) => `!!([...document.querySelectorAll('.files-list tr[data-id]')].find((r) => r.getAttribute('aria-label') === ${q(name)})?.querySelector('button[aria-label="Download"]'))`;
  const icons = await page.evaluate(`({ brief: ${rowHasDownload('brief.txt')}, pic: ${rowHasDownload('plan.png')}, notes: ${rowHasDownload('Notes')} })`);
  h.check(icons.brief && icons.pic && !icons.notes, 'every file row has a Download icon, and the folder row has none');
  const askedBefore = page.sent.filter((r) => r.method === 'POST' && /\/api\/v1\/nodes\/[^/]+\/links$/.test(r.url)).length - linksBefore;
  h.check(askedBefore === 0, 'the folder view asks for no file link before a click');

  // A file row's Download asks the attachment link on its click, and nothing else. The browser saves the file into a
  // temporary folder, as the other download checks do.
  const downloads = await mkdtemp(join(tmpdir(), 'pb1-downloads-'));
  await page.send('Page.setDownloadBehavior', { behavior: 'allow', downloadPath: downloads });
  const linkBodies = [];
  const watchLinks = (p) => {
    if (p.request.method === 'POST' && /\/api\/v1\/nodes\/[^/]+\/links$/.test(p.request.url)) linkBodies.push(p.request.postData || '');
  };
  page.on('Network.requestWillBeSent', watchLinks);
  await page.evaluate(`[...document.querySelectorAll('.files-list tr[data-id]')].find((r) => r.getAttribute('aria-label') === 'brief.txt').querySelector('button[aria-label="Download"]').click()`);
  for (let i = 0; i < 100 && !linkBodies.some((b) => b.includes('"disposition":"attachment"')); i++) await sleep(100);
  page.off('Network.requestWillBeSent', watchLinks);
  h.check(linkBodies.length === 1 && linkBodies[0].includes('"disposition":"attachment"'), "a file row's Download asks the attachment link on its click");
  // The saved file is waited for, so the temporary folder is gone only once the download is over.
  for (let i = 0; i < 100 && !(await readdir(downloads)).includes('brief.txt'); i++) await sleep(100);
  await rm(downloads, { recursive: true, force: true });

  // Download all (pz1b): the visitor zips the folder on screen. The button sits beside the view and sort controls; the
  // page waits while the link's zip is made, then starts the download through a signed link that needs no credential.
  const zipDownloads = await mkdtemp(join(tmpdir(), 'pz1b-downloads-'));
  await page.send('Page.setDownloadBehavior', { behavior: 'allow', downloadPath: zipDownloads });
  let zipLinkReq = null;
  const watchZipLink = (p) => {
    if (p.response && /\/api\/v1\/zips\/[^/]+\/links$/.test(p.response.url) && p.response.status === 200) zipLinkReq = p.requestId;
  };
  page.on('Network.responseReceived', watchZipLink);
  h.check(await page.evaluate(`!!document.querySelector('[data-testid="download-all"]')`), 'the folder has a Download all button beside the view and sort controls');
  await page.evaluate(`document.querySelector('[data-testid="download-all"]').click()`);
  await page.waitFor(`[...document.querySelectorAll('.public-browse [role="status"]')].some((p) => p.textContent.includes(${q('The zip is ready')}))`, 60000);
  page.off('Network.responseReceived', watchZipLink);
  h.check(true, 'Download all makes the zip and says it is ready');
  // The browser saves the archive through the signed link, as it saves a file's download.
  for (let i = 0; i < 150 && !(await readdir(zipDownloads)).some((f) => f.endsWith('.zip')); i++) await sleep(100);
  h.check((await readdir(zipDownloads)).some((f) => f.endsWith('.zip')), 'the signed link starts the browser download of the zip');
  await rm(zipDownloads, { recursive: true, force: true });
  // The signed link downloads with no credential: the harness fetches it with no cookie and no bearer, and reads the
  // archive's first bytes and its entry names.
  const zipBody = await page.send('Network.getResponseBody', { requestId: zipLinkReq });
  const zipUrl = JSON.parse(zipBody.body).url;
  const zipRes = await fetch(zipUrl);
  const zipBytes = Buffer.from(await zipRes.arrayBuffer());
  h.check(zipRes.status === 200 && (zipRes.headers.get('content-type') ?? '').includes('application/zip'), `the signed zip link answers 200 application/zip with no credential (${zipRes.status}, ${zipRes.headers.get('content-type')})`);
  h.check(zipBytes.subarray(0, 4).equals(Buffer.from([0x50, 0x4b, 0x03, 0x04])) && zipBytes.includes('Plans/brief.txt') && zipBytes.includes('Plans/plan.png'), "the archive holds the folder's files");

  // The view toggle shows tiles, and the choice is kept under the share's own key; the owner's key is left as it was (earlier
  // sections of a full run may have set it, so it is read before the toggle and compared after).
  const ownerBefore = await page.evaluate(`localStorage.getItem('selfcloud.files')`);
  await page.evaluate(`document.querySelector('[data-testid="view-toggle"]').click()`);
  await page.waitFor(`!!document.querySelector('.public-browse [role="listbox"]') && document.querySelector('[data-testid="view-toggle"]').getAttribute('data-view') === 'list'`);
  const keptView = await page.evaluate(`({ share: JSON.parse(localStorage.getItem('selfcloud.share.view') || '{}').view, owner: localStorage.getItem('selfcloud.files') })`);
  h.check(keptView.share === 'grid' && keptView.owner === ownerBefore, `the visitor's view is kept under the share's own key, never the owner's (share ${keptView.share}, owner key unchanged: ${keptView.owner === ownerBefore})`);
  await page.evaluate(`document.querySelector('[data-testid="view-toggle"]').click()`);
  await page.waitFor(`!!document.querySelector('.public-browse .files-list')`);
  h.check(true, 'the view toggle shows the folder as tiles, and back as a table');

  // At 1440x900 the share layout gives the bigger half to the folder: the brand side is narrower than the form, and the
  // card is wider than the sign-in card's 440 px.
  await page.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
  const widths = await page.evaluate(`(() => {
    const w = (sel) => document.querySelector(sel).getBoundingClientRect().width;
    return { side: w('.auth-side'), form: w('.auth-form'), card: w('.auth-card') };
  })()`);
  h.check(widths.side < widths.form && widths.card > 440, `at 1440x900 the folder has the bigger half (side ${Math.round(widths.side)}, form ${Math.round(widths.form)}, card ${Math.round(widths.card)})`);
  await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });

  // Two levels down, the path's buttons and separators sit on one centre line, and a button walks back up.
  const openRow = (name) => `[...document.querySelectorAll('.files-list tr[data-id]')].find((r) => r.getAttribute('aria-label') === ${q(name)}).click()`;
  await page.evaluate(openRow('Notes'));
  await page.waitFor(`[...document.querySelectorAll('h1')].some((h) => h.textContent === 'Notes')`);
  await page.evaluate(openRow('Deep'));
  await page.waitFor(`[...document.querySelectorAll('h1')].some((h) => h.textContent === 'Deep') && !!document.querySelector('.crumbs .crumb-sep')`);
  const crumbGap = await page.evaluate(`(() => {
    const b = document.querySelector('.crumbs button').getBoundingClientRect();
    const s = document.querySelector('.crumbs .crumb-sep').getBoundingClientRect();
    return Math.abs((b.top + b.height / 2) - (s.top + s.height / 2));
  })()`);
  h.check(crumbGap <= 1, `the path's button and its chevron sit on one centre line (${crumbGap.toFixed(2)} px apart)`);
  await page.evaluate(`[...document.querySelectorAll('.crumbs button')].find((b) => b.textContent === 'Plans').click()`);
  await page.waitFor(`[...document.querySelectorAll('h1')].some((h) => h.textContent === 'Plans') && !document.querySelector('.crumbs')`);
  h.check(true, 'a path button walks back to the folder it names');

  // The visitor previews the picture: the preview is a signed link, and it has a Download button.
  await page.evaluate(openRow('plan.png'));
  await page.waitFor(`!!document.querySelector('img.public-preview')`, 15000);
  const src = await page.evaluate(`document.querySelector('img.public-preview').getAttribute('src')`);
  h.check(src.includes('/api/v1/links/'), 'the file opens with a preview from a signed link');
  h.check(!(await page.evaluate(`!!document.querySelector('[aria-label="Comment"]')`)), 'the public share picture keeps its previous no-comments viewer');
  h.check(await page.evaluate(`!!document.querySelector('a.btn[download]')`), 'the file has a Download button');
  h.check(!(await page.evaluate(`!!document.querySelector('[data-testid="download-all"]')`)), 'a file link has no Download all button');
  // The path stops at the link's root: no item above it is named.
  const crumbs = await page.evaluate(`[...document.querySelectorAll('.crumbs button')].map((b) => b.textContent)`);
  h.check(JSON.stringify(crumbs) === JSON.stringify(['Plans']), `the path stops at the link's root (${crumbs.join(' / ')})`);

  // The visitor's credential cannot reach an item outside the link. The check runs on the server, from the harness.
  const secret = url.slice(url.indexOf('#') + 1);
  const opened = await h.api(base, 'POST', '/api/v1/share/open', '', { secret, password: PASSWORD });
  const inside = await fetch(base + `/api/v1/nodes/${plans.id}`, { headers: { Authorization: `Bearer ${opened.token}` } });
  const beside = await fetch(base + `/api/v1/nodes/${outside}`, { headers: { Authorization: `Bearer ${opened.token}` } });
  h.check(inside.status === 200 && beside.status === 404, `a visitor reaches the link's folder, and not the item beside it (${inside.status}, ${beside.status})`);

  // The owner deletes the link. A signed-in member who opens it gets the one dead-link message.
  await h.signOut(page);
  await h.signIn(page, h.OWNER);
  await h.navigateTo(page, `/files/${fld}`);
  await h.rowAppears(page, 'Plans');
  await h.selectRow(page, 'Plans');
  await h.clickButton(page, 'Share');
  await page.waitFor(`!!document.querySelector('input[name="share-general-access"][value="restricted"]')`);
  await h.clickOn(page, `input[name="share-general-access"][value="restricted"]`);
  await page.waitFor(`document.querySelector('input[name="share-general-access"][value="restricted"]').checked`);
  await h.press(page, '[role="dialog"]', 'Escape');
  await page.waitFor(`!document.querySelector('[role="dialog"]')`);
  await h.signOut(page);
  await h.signIn(page, h.MEMBER);
  await page.goto(url);
  await page.waitFor(`!!document.querySelector('.ant-alert') && !!document.querySelector('.ant-alert').textContent.includes("doesn't work")`, 15000);
  h.check(true, 'a deleted link that anyone can open shows the one dead-link message');
}

// dropLinkChecks: the owner asks for files in Plans (Request files, with a name), a signed-out visitor sends two
// files into it, one of them named like a file already there, and sees no listing of the folder. The owner sees both
// files and turns the link off. The visitor who opens the dead link is signed in, as the anyone-link checks above
// do: a signed-out visitor to a dead link is sent to sign in, by design.
async function dropLinkChecks(page, { base, accountID, accountKey, fld, plans }, h) {
  await h.rawPut(base, `/api/v1/folders/${fld}/files?path=%2FPlans%2Freport.txt`, accountKey, 'old report\n');

  await h.signOut(page);
  await h.signIn(page, h.OWNER);
  await h.navigateTo(page, `/files/${fld}`);
  await h.rowAppears(page, 'Plans');
  await h.selectRow(page, 'Plans');
  await h.clickButton(page, 'Share');
  await page.waitFor(`!!document.getElementById('share-request-files')`);
  // Turning Request files on makes the link; the name request is then saved on it. The section shows before its switch does.
  await page.waitFor(`!!document.querySelector('section.request button[role="switch"]')`, 15000);
  await page.evaluate(`(() => { const box = document.querySelector('section.request button[role="switch"]'); box.click(); return true; })()`);
  await page.waitFor(`!!document.querySelector('section.request .made input')`, 15000);
  const url = await page.evaluate(`document.querySelector('section.request .made input').value`);
  h.check(url.startsWith(base + '/s#') && url.slice(base.length + 3).length === 43, 'the owner turns on Request files and gets a link');
  // A refetch of the link can land after a click and reset the form from the link (RequestFiles), so the switch is clicked
  // until it reads checked, not once.
  await page.waitFor(`(() => { const s = [...document.querySelectorAll('section.request span')].find((x) => x.textContent.includes('Ask for name')); const sw = s?.closest('label, div')?.querySelector('button[role="switch"]'); if (!sw) return false; if (sw.getAttribute('aria-checked') !== 'true') { sw.click(); return false; } return true; })()`);
  await h.clickButton(page, 'Save');
  await page.waitFor(`document.querySelector('section.request .hint[role="status"]')?.textContent.includes('Saved')`, 15000);
  const askName = await page.evaluate(`(() => { const s = [...document.querySelectorAll('section.request span')].find((x) => x.textContent.includes('Ask for name')); return s?.closest('label, div')?.querySelector('button[role="switch"]')?.getAttribute('aria-checked') ?? null; })()`);
  h.check(askName === 'true', `the Ask for name switch still reads checked after Save (${askName})`);
  await h.press(page, '[role="dialog"]', 'Escape');
  await page.waitFor(`!document.querySelector('[role="dialog"]')`);

  // A signed-out visitor opens the link: it asks for a name and an email, and offers no listing of the folder.
  await h.signOut(page);
  await page.goto(url);
  await page.waitFor(`!!document.getElementById('drop-name')`, 15000);
  const nameLabel = await page.evaluate(`document.querySelector('label[for="drop-name"]').textContent`);
  h.check(nameLabel === 'Your name', `a signed-out visitor sees the name field as required (${nameLabel})`);
  await h.setInput(page, 'drop-name', 'Vera Visitor');
  await h.setInput(page, 'drop-email', 'vera@example.com');
  for (const [name, body] of [['report.txt', 'new report\n'], ['brief.txt', 'the brief\n']]) {
    await page.evaluate(`(() => {
      const dt = new DataTransfer();
      dt.items.add(new File([${q(body)}], ${q(name)}, { type: 'text/plain' }));
      const input = document.querySelector('.dropzone input[type="file"]');
      input.files = dt.files;
      input.dispatchEvent(new Event('change', { bubbles: true }));
      return true;
    })()`);
  }
  await page.waitFor(
    `[...document.querySelectorAll('.rows li .muted')].filter((x) => x.textContent === 'Sent').length === 2`,
    30000,
  );
  const visit = await page.evaluate(`[...document.querySelectorAll('.rows li .name')].map((x) => x.textContent)`);
  h.check(JSON.stringify(visit) === JSON.stringify(['report.txt', 'brief.txt']), `the visitor sees only the two files it sent (${visit.join(', ')})`);
  const listed = await page.evaluate(`!!document.querySelector('.crumbs') || [...document.querySelectorAll('button')].some((b) => b.textContent.trim() === 'Plans')`);
  h.check(listed === false, 'the visitor sees no listing of the folder');

  // The owner sees both files, and the one whose name was taken arrived renamed.
  await h.signOut(page);
  await h.signIn(page, h.OWNER);
  await h.navigateTo(page, `/files/${fld}`);
  await h.rowAppears(page, 'Plans');
  await h.openRow(page, 'Plans');
  await h.rowAppears(page, 'brief.txt');
  await h.rowAppears(page, 'report (1).txt');
  h.check(true, 'the owner sees both files; the clashing name arrived as report (1).txt');

  // The owner turns Request files off: the link stops working at once.
  await h.navigateTo(page, `/files/${fld}`);
  await h.rowAppears(page, 'Plans');
  await h.selectRow(page, 'Plans');
  await h.clickButton(page, 'Share');
  await page.waitFor(`!!document.getElementById('share-request-files')`);
  await h.clickOn(page, `section.request button[role="switch"]`);
  await page.waitFor(`!document.getElementById('drop-expires')`, 15000);
  await h.press(page, '[role="dialog"]', 'Escape');
  await page.waitFor(`!document.querySelector('[role="dialog"]')`);

  await h.signOut(page);
  await h.signIn(page, h.MEMBER);
  await page.goto(url);
  await page.waitFor(`!!document.querySelector('.ant-alert') && !!document.querySelector('.ant-alert').textContent.includes("doesn't work")`, 15000);
  h.check(true, 'a deleted drop link shows the one dead-link message');
}

