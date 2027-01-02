// SPDX-License-Identifier: AGPL-3.0-or-later

// The browser smoke test of the React interface. It starts a server on a temporary data directory,
// makes an account with an owner and a member, and drives headless Chrome through the pages built so
// far: sign-in, the shell at desktop and phone width, the language and theme choices, the placeholder
// of a page not built yet, and a sign-in link. Every content-policy violation counts as an error.
//
// Run with make e2e, which builds the binary and the interface first.
import { execFile, spawn } from 'node:child_process';
import { createServer } from 'node:http';
import { access, constants, mkdir, mkdtemp, readFile, rm, statfs, writeFile } from 'node:fs/promises';
import { randomBytes } from 'node:crypto';
import { tmpdir } from 'node:os';
import { delimiter, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { sweepStaleRuns } from './sweep.mjs';
import { promisify } from 'node:util';
import { formatCrashDumps, freePort, keepCrashFiles, killAllBrowsers, killBrowser, launchBrowser, listCrashDumps, memoryLine, openTab, Page, readCrashKeys, targetLines, watchTargetCrashes } from './cdp.mjs';
import { linkChecks } from './sharePublic.mjs';
import { peopleFocusChecks, sharingChecks } from './shareDialog.mjs';
import * as owner from './owner.mjs';
import * as p3 from './p3.mjs';
import * as p4 from './p4.mjs';
import * as p5 from './p5.mjs';
import * as s4a from './s4a.mjs';
import * as s4b from './s4b.mjs';
import { startConvertFake } from './convertFake.mjs';
import { refusedOnPurpose, restrictedOnPurpose } from './refusals.mjs';
import { sortChecks } from './sort.mjs';
import { accountName, E2E_ACCENT, mediaChecks, setTheme, shortLinkRefused, tooltipsClosed } from './media.mjs';
import { mailSink, waitForMail } from './mailsink.mjs';
import { w1Checks } from './w1.mjs';
import { w2Checks } from './w2.mjs';
import { sd1Checks } from './sd1.mjs';
import { x2Checks } from './x2.mjs';
import { mp1Checks } from './mp1.mjs';
import { mu3Checks } from './mu3.mjs';
import { mtvChecks } from './mtv.mjs';
import { mp3Checks } from './mp3.mjs';
import { mp7Checks } from './mp7.mjs';
import { pf3mChecks } from './pf3m.mjs';
import { mp6bChecks } from './mp6b.mjs';
import { mp2bChecks } from './mp2b.mjs';
import { tr2Checks } from './tr2.mjs';
import { wp1Checks } from './wp1.mjs';
import { cast2bChecks } from './cast2b.mjs';
import { pk1Checks } from './pk1.mjs';
import { q4Checks } from './q4.mjs';
import { r7Checks } from './r7.mjs';
import { r7bChecks } from './r7b.mjs';
import { im2bChecks } from './im2b.mjs';
import { pwaChecks } from './pwa.mjs';
import { off2Checks } from './off2.mjs';
import { off3aChecks } from './off3a.mjs';
import { off3bChecks } from './off3b.mjs';
import { brandIconPng } from './icon.mjs';
import { pwa2Checks } from './pwa2.mjs';
import { x3Checks } from './x3.mjs';
import { x4Checks } from './x4.mjs';
import { x6Checks } from './x6.mjs';
import { d1Checks } from './d1.mjs';
import { vr1Checks } from './vr1.mjs';
import { d2Checks } from './d2.mjs';
import { i1Checks } from './i1.mjs';
import { d3Checks } from './d3.mjs';
import { l1Checks } from './l1.mjs';
import { ic2Checks } from './ic2.mjs';
import { sbChecks } from './sb.mjs';
import { sr1Checks } from './sr1.mjs';
import { zr1eChecks } from './zr1e.mjs';
import { fu7Checks } from './fu7.mjs';
import { an2Checks } from './an2.mjs';
import { l4Checks } from './l4.mjs';
import { l6Checks } from './l6.mjs';
import { ksChecks } from './ks.mjs';
import { fu3aChecks } from './fu3a.mjs';
import { fu3bChecks } from './fu3b.mjs';
import { wn1Checks } from './wn1.mjs';
import { oe1Checks } from './oe1.mjs';
import { ip1Checks } from './ip1.mjs';
import { nt2MenuChecks } from './nt2menu.mjs';
import { nt2GalleryChecks } from './nt2gallery.mjs';
import { ks1Checks } from './ks1.mjs';
import { fu5Checks } from './fu5.mjs';
import { sel3iChecks } from './sel3i.mjs';
import { sec2Checks } from './sec2.mjs';
import { eb4Checks } from './eb4.mjs';
import { eb2aChecks } from './eb2a.mjs';
import { eb2bChecks } from './eb2b.mjs';
import { ps1Checks } from './ps1.mjs';
import { apw1Checks } from './apw1.mjs';
import { stChecks } from './st.mjs';
import { em1Checks } from './em1.mjs';
import { ce1Checks } from './ce1.mjs';
import { ce2b1Checks } from './ce2b1.mjs';
import { ce2b2Checks } from './ce2b2.mjs';
import { ce3Checks } from './ce3.mjs';
import { bk1Checks } from './bk1.mjs';
import { bk2Checks } from './bk2.mjs';
import { et1Checks } from './et1.mjs';
import { sof1Checks } from './sof1.mjs';
import { pf3tChecks } from './pf3t.mjs';
import { tl1Checks } from './tl1.mjs';
import { se3Checks } from './se3.mjs';
import { tl3Checks } from './tl3.mjs';
import { tl5Checks } from './tl5.mjs';
import { menuHeaderText, pickMenuEntry } from './menu.mjs';
import { saveFailure } from './diag.mjs';
import { createSectionRunner } from './sections.mjs';
import { cli4Checks } from './cli4.mjs';
import { xsChecks } from './xs.mjs';
import { im2Checks } from './im2.mjs';

const execFileP = promisify(execFile);
const repo = fileURLToPath(new URL('../../', import.meta.url));
const bin = process.env.SELFCLOUD_BIN ?? join(repo, 'bin', 'selfcloud');

const OWNER = { email: 'olivia@example.com', name: 'Olivia Owner', password: 'correct horse battery staple' };
const MEMBER = { email: 'mateo@example.com', name: 'Mateo Member', password: 'correct horse battery staple' };
const ADMIN = { email: 'ada@example.com', name: 'Ada Admin', password: 'correct horse battery staple' };
const BRAND = { name: 'E2E Drive', accent: E2E_ACCENT };
const INVITEE = { email: 'dana@example.com', name: 'Dana Invited', password: 'correct horse battery staple' };
const TENANT = { name: 'Acme Ltd', owner: { email: 'owen@example.com', name: 'Owen Owner' } };

// cgroupMemory reads the cgroup (v2) memory figures of a process and of every cgroup above it, for a crash report: current,
// peak, high and max in MiB, and the counts of throttles, limit hits and kills. The browser can run in a cgroup of its own (a
// desktop session puts it in an app scope), so the figures are the browser's, read while it still runs. A machine without
// them says so.
async function cgroupMemory(pid) {
  const of = async (who) => (await readFile(`/proc/${who}/cgroup`, 'utf8').catch(() => '')).match(/^0::(.*)$/m)?.[1];
  // A sandbox with its own process numbers can hide the browser's entry; the run's own cgroup is then the best there is.
  let own = await of(pid);
  let note = '';
  if (own === undefined) {
    own = await of('self');
    note = " (the browser's cgroup was not readable; these are the run's)";
  }
  if (own === undefined) return 'no cgroup v2';
  const mib = (v) => (/^\d+$/.test(v) ? `${Math.round(Number(v) / 2 ** 20)} MiB` : v);
  const lines = [];
  for (let path = own; ; path = path.slice(0, path.lastIndexOf('/'))) {
    const base = join('/sys/fs/cgroup', path);
    const read = (f) => readFile(join(base, f), 'utf8').then((s) => s.trim()).catch(() => '?');
    const events = (await read('memory.events')).replace(/\n/g, ', ');
    lines.push(
      `  ${path || '/'}: current ${mib(await read('memory.current'))}, peak ${mib(await read('memory.peak'))}, ` +
        `high ${mib(await read('memory.high'))}, max ${mib(await read('memory.max'))}, events: ${events}`,
    );
    if (path === '' || path === '/') break;
  }
  return `${note}\n${lines.join('\n')}`;
}

const results = [];
let lastCheck = '';
let activeServer = null;
function check(ok, what) {
  results.push({ ok, what });
  lastCheck = `${ok ? 'PASS' : 'FAIL'} ${what}`;
  console.log(lastCheck);
  if (!ok) throw new Error(`check failed: ${what}`);
}

// The node IDs the s4b section refuses on purpose. The section fills it right before each refusal, so a 415 counts as
// expected only for a node the section refused.
const s4bRefused = new Set();
// The node IDs the ce1 section locks with the no-download rule. The section fills it before the read the server refuses, so an
// inline 403 counts as expected only for a node the section locked.
const ce1Locked = new Set();
// The node IDs the ce2b-1 section saves against a file changed on the server. The server answers 412 to that save on purpose; the
// section fills the set before the save, so a 412 counts as expected only for a node the section made stale.
const ce2b1Stale = new Set();
// The node IDs the ce2b-2 section saves against a file changed on the server (decision 130), and the encoded copy paths whose
// copy the section makes with a name already taken: the server answers 412 to those on purpose.
const ce2b2Stale = new Set();
const ce2b2Taken = new Set();
// ce3Ended collects the files whose save is answered 401 on purpose: the section ends the session on the server (ce3Checks, decision 133).
const ce3Ended = new Set();
// The refusals the se3 section causes on purpose and has not yet seen logged: the 400 of a logo upload that is not a picture.
const se3Refused = { logo: 0 };

function bk1PolicyLogMatch(entry, page, directive) {
  if (!page?.bk1ExpectedPolicy || entry.source !== 'security') return false;
  const document = entry.url ?? '';
  const knownContext = ['', 'about:srcdoc'].includes(document) ||
    document.startsWith(`blob:${page.bk1ReaderOrigin}/`) || (() => {
      try {
        const url = new URL(document);
        return url.origin === page.bk1ReaderOrigin && url.pathname.startsWith('/reader/');
      } catch { return false; }
    })();
  const text = entry.text ?? '';
  const policy = /Content Security Policy directive:?\s*['"]([^'"]+)/.exec(text);
  if (!knownContext || !policy || policy[1].split(/\s/, 1)[0] !== directive) return false;
  let blocked;
  const resource = /^(?:Loading the script|Loading the image|Framing) '([^']+)'/.exec(text);
  if (resource) blocked = resource[1];
  else if (/^Executing inline (?:script|event handler)/.test(text)) blocked = 'inline';
  else return false;
  try { blocked = new URL(blocked).href; } catch { /* preserve inline and other non-URL sources */ }
  if (['', 'about:srcdoc'].includes(document)) {
    page.bk1PendingPolicyLogs ??= [];
    page.bk1PendingPolicyLogs.push({ entry, directive, blocked });
  }
  return true;
}

// The answers the run causes on purpose: the start-up probe of an anonymous visitor, and a sign-in link
// used a second time. The browser logs each as a failed request; the run counts them instead.
const EXPECTED = [
  ...['script-src', 'img-src', 'frame-src'].map((directive) => ({
    name: `bk1 CSP ${directive}`,
    matches: (entry, page) => bk1PolicyLogMatch(entry, page, directive),
  })),
  // A share link the visitor cannot open: a dead link is a 404, a wrong or missing password a 401 (both counted by name).
  {
    name: 'dead link',
    matches: (e) => e.source === 'network' && /\/api\/v1\/share\/open$/.test(e.url ?? '') && /status of 404\b/.test(e.text ?? ''),
  },
  {
    name: 'password refused',
    matches: (e) => e.source === 'network' && /\/api\/v1\/share\/open$/.test(e.url ?? '') && /status of 401\b/.test(e.text ?? ''),
  },
  // The sharing checks refuse a dead, removed, password-protected or wrong link on purpose, and a node a caller
  // cannot reach: each refusal is logged as a failed request, and counted here.
  {
    name: 'refused share link',
    matches: (e) => e.source === 'network' && /\/api\/v1\/share\/open$/.test(e.url ?? '') && /status of (401|404|429)\b/.test(e.text ?? ''),
  },
  {
    name: 'node the caller cannot reach',
    matches: (e) => e.source === 'network' && /\/api\/v1\/nodes\/[^/]+$/.test(e.url ?? '') && /status of 404\b/.test(e.text ?? ''),
  },
  // An audio file without a cover answers 404 when the player or a tile asks for its cover (decision 56); the icon stays.
  {
    name: 'no cover',
    matches: (e) => e.source === 'network' && /\/api\/v1\/nodes\/[^/]+\/thumbnail\b/.test(e.url ?? '') && /status of 404\b/.test(e.text ?? ''),
  },
  // A cover the server cannot start now answers 429 with Retry-After: its queue is full, or the caller asked for more new
  // thumbnails than a minute allows. The page waits that long and asks again (lib/files/thumbnail.ts). The run's playlists ask
  // for the covers of fifty tracks at once while earlier checks still fill the queue, so some runs meet it.
  {
    name: 'thumbnail busy',
    matches: (e) => e.source === 'network' && /\/api\/v1\/nodes\/[^/]+\/thumbnail\b/.test(e.url ?? '') && /status of 429\b/.test(e.text ?? ''),
  },
  {
    name: 'start-up probe',
    matches: (e) => e.source === 'network' && /\/api\/v1\/me$/.test(e.url ?? '') && /status of 401\b/.test(e.text ?? ''),
  },
  {
    name: 'used sign-in link',
    matches: (e) =>
      e.source === 'network' && /\/api\/v1\/auth\/sign-in-link$/.test(e.url ?? '') && /status of 400\b/.test(e.text ?? ''),
  },
  // A link for another user: the browser is asked before it signs in as that user, and the page logs the 409 it got.
  {
    name: 'switch prompt',
    matches: (e) => e.source === 'network' && /\/api\/v1\/auth\/sign-in-link$/.test(e.url ?? '') && /status of 409\b/.test(e.text ?? ''),
  },
  // A signed link after its end: the browser's next range for it is refused, and the viewer asks for a new link (mediaChecks).
  {
    name: 'link ended',
    matches: (e) => e.source === 'network' && /\/api\/v1\/links\//.test(e.url ?? '') && /status of 410\b/.test(e.text ?? ''),
  },
  // The expiry check refuses a link request for more than six seconds with 400 and max_ttl_seconds, and the app asks again
  // (mediaChecks). Only as many 400s as the check gave are expected; any other 400 on a link request fails the run.
  {
    name: 'link ttl over the maximum',
    matches: (e) => {
      if (e.source !== 'network' || !/\/api\/v1\/nodes\/[^/]+\/links$/.test(e.url ?? '') || !/status of 400\b/.test(e.text ?? '') || shortLinkRefused.n < 1) return false;
      shortLinkRefused.n--;
      return true;
    },
  },
  // The search page's limit: the run sends more searches than the server allows a minute, on purpose (q4Checks).
  {
    name: 'rate limited search',
    matches: (e) => e.source === 'network' && /\/api\/v1\/search/.test(e.url ?? '') && /status of 429\b/.test(e.text ?? ''),
  },
  // A 403 from the comments or the who-viewed route is the answer a switch gives on purpose: the panel
  // reads it to hide the tab, and the run turns the switch off to check that.
  {
    name: 'comments switch off',
    matches: (e) => e.source === 'network' && /\/api\/v1\/nodes\/[^/]+\/comments(\?[^/]*)?$/.test(e.url ?? '') && /status of 403\b/.test(e.text ?? ''),
  },
  {
    name: 'who-viewed switch off',
    matches: (e) => e.source === 'network' && /\/api\/v1\/nodes\/[^/]+\/viewers(\?[^/]*)?$/.test(e.url ?? '') && /status of 403\b/.test(e.text ?? ''),
  },
  // A demoted maker's "Download again" checks the zip first, and the server refuses it with 403 (zr1eChecks).
  {
    name: 'zip refused',
    matches: (e) => e.source === 'network' && /\/api\/v1\/zips\/[^/?]+$/.test(e.url ?? '') && /status of 403\b/.test(e.text ?? ''),
  },
  // A visitor's zip still being made answers 409 zip_not_ready until it is ready; the share page waits the Retry-After
  // and asks again (pz1b). The browser logs each refusal, and the run counts them instead.
  {
    name: 'zip not ready',
    matches: (e) => e.source === 'network' && /\/api\/v1\/zips\/[^/]+\/links$/.test(e.url ?? '') && /status of 409\b/.test(e.text ?? ''),
  },
  // A text read the no-download rule refuses: the code viewer sniffs a file stored as octet-stream, the server answers 403, and
  // the viewer says the file is restricted (ce1Checks, decision 115). Only a node the section locked counts.
  {
    name: 'restricted read',
    matches: (e) => restrictedOnPurpose(e, ce1Locked),
  },
  // The editor's save against a file changed on the server is refused with 412 (ce2b1Checks, decision 124). Only a node the
  // section made stale counts.
  {
    name: 'stale save',
    matches: (e) => {
      const m = /\/api\/v1\/nodes\/([^/]+)\/content$/.exec(e.url ?? '');
      return e.source === 'network' && m !== null && (ce2b1Stale.has(m[1]) || ce2b2Stale.has(m[1])) && /status of 412\b/.test(e.text ?? '');
    },
  },
  // The editor's save after the session ended on the server is answered 401 once (ce3Checks, decision 133). Only a file the section
  // ended the session for counts.
  {
    name: 'ended sign-in',
    matches: (e) => {
      const m = /\/api\/v1\/nodes\/([^/]+)\/content$/.exec(e.url ?? '');
      return e.source === 'network' && m !== null && ce3Ended.has(m[1]) && /status of 401\b/.test(e.text ?? '');
    },
  },
  // A copy that meets a taken name is refused with 412 once, and the next name is tried (ce2b2Checks, decision 130). Only a path the
  // section made taken counts.
  {
    name: 'copy name taken',
    matches: (e) =>
      e.source === 'network' &&
      /\/api\/v1\/folders\/[^/]+\/files\?path=/.test(e.url ?? '') &&
      /status of 412\b/.test(e.text ?? '') &&
      [...ce2b2Taken].some((p) => (e.url ?? '').includes(p)),
  },
  // The member's upload over its limit is refused by the server.
  {
    name: 'over the limit',
    matches: (e) => e.source === 'network' && /\/api\/v1\/uploads$/.test(e.url ?? '') && /status of (403|413|507)\b/.test(e.text ?? ''),
  },
  // The upload that meets a taken name is refused once, and asked about; the connection the run drops is refused
  // by the browser while it is down.
  {
    name: 'taken name',
    matches: (e) => e.source === 'network' && /\/api\/v1\/uploads$/.test(e.url ?? '') && /status of 409\b/.test(e.text ?? ''),
  },
  {
    name: 'dropped connection',
    matches: (e) => e.source === 'network' && /ERR_INTERNET_DISCONNECTED/.test(e.text ?? ''),
  },
  // The Branding card's check sends a file that is not a picture, and the server refuses it with 400 (se3Checks, decision 152). The
  // section names the one refusal right before it, and the first matching entry takes it: a second 400 on a picture upload fails the run.
  {
    name: 'picture refused',
    matches: (e) => {
      if (e.source !== 'network' || !/\/api\/v1\/settings\/brand\/logo$/.test(e.url ?? '') || !/status of 400\b/.test(e.text ?? '') || se3Refused.logo < 1) return false;
      se3Refused.logo--;
      return true;
    },
  },
  // The conversions the s4b checks refuse on purpose: a refused preview or export, and a file type the converter does not
  // take. Only a 415 on a node s4b refused is expected; any other 415 on a preview or an export fails the run.
  {
    name: 'conversion refused',
    matches: (e) => refusedOnPurpose(e, s4bRefused),
  },
];

async function findBrowser() {
  const candidates = [process.env.SELFCLOUD_E2E_BROWSER, 'chromium', 'chromium-browser', 'google-chrome-stable', 'google-chrome'];
  for (const c of candidates.filter(Boolean)) {
    if (c.includes('/')) {
      try {
        await access(c, constants.X_OK);
        return c;
      } catch {
        continue;
      }
    }
    for (const dir of (process.env.PATH ?? '').split(delimiter)) {
      try {
        await access(join(dir, c), constants.X_OK);
        return join(dir, c);
      } catch {
        // not here
      }
    }
  }
  throw new Error('no browser found: set SELFCLOUD_E2E_BROWSER to a Chrome or Chromium binary');
}

const FAKE_RELEASE_GROUP = '11111111-1111-1111-1111-111111111111';

async function startAlbumCoversFake(jpeg) {
  const server = createServer((req, res) => {
    const url = new URL(req.url ?? '/', 'http://127.0.0.1');
    if (url.pathname === '/ws/2/release-group') {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ 'release-groups': [{ id: FAKE_RELEASE_GROUP, score: 99 }] }));
    } else if (url.pathname === `/release-group/${FAKE_RELEASE_GROUP}/front-500`) {
      res.writeHead(200, { 'Content-Type': 'image/jpeg' });
      res.end(jpeg);
    } else {
      res.writeHead(404);
      res.end();
    }
  });
  const port = await freePort();
  await new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(port, '127.0.0.1', resolve);
  });
  return {
    origin: `http://127.0.0.1:${port}`,
    close: () => new Promise((resolve, reject) => server.close((err) => err ? reject(err) : resolve())),
  };
}

async function waitForServer(base) {
  for (let i = 0; ; i++) {
    try {
      if ((await fetch(base + '/healthz')).ok) return;
    } catch {
      // not up yet
    }
    if (i > 100) throw new Error('the server did not start');
    await new Promise((r) => setTimeout(r, 100));
  }
}

async function api(base, method, path, key, body) {
  const headers = {};
  if (key) headers.Authorization = `Bearer ${key}`;
  if (body) headers['Content-Type'] = 'application/json';
  const res = await fetch(base + path, { method, headers, body: body ? JSON.stringify(body) : undefined });
  const text = await res.text();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${text}`);
  return text ? JSON.parse(text) : null;
}

const q = (v) => JSON.stringify(v);

// clickOn waits for the element the selector names, then clicks it.
async function clickOn(page, selector, timeout = 10000) {
  await page.waitFor(
    `(() => { const e = document.querySelector(${q(selector)}); if (!e) return false; e.click(); return true; })()`,
    timeout,
  );
}

// clickAt sends a mouse click at a point, so pointer-specific row behavior follows a real mouse event.
async function clickAt(page, { x, y }) {
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y, button: 'none', buttons: 0 });
  await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button: 'left', buttons: 1, clickCount: 1 });
  await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button: 'left', buttons: 0, clickCount: 1 });
}

async function centreOf(page, selector) {
  return page.evaluate(`(() => { const e = document.querySelector(${q(selector)}); if (!e) return null; e.scrollIntoView({ block: 'center' }); const r = e.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; })()`);
}

// clickText clicks the first element of the selector whose text is exactly text.
async function clickText(page, selector, text, timeout = 10000) {
  await page.waitFor(
    `(() => { const e = [...document.querySelectorAll(${q(selector)})].find((x) => x.textContent.trim() === ${q(text)}); if (!e) return false; e.click(); return true; })()`,
    timeout,
  );
}

async function signIn(page, who) {
  await page.goto(page.base + '/login');
  await page.waitFor(`!!document.getElementById('login-email')`);
  await page.setInput('#login-email', who.email);
  await page.setInput('#login-password', who.password);
  await clickOn(page, 'form button[type="submit"]');
  await page.waitFor(`!!document.querySelector('[data-testid="account-menu"]')`, 15000);
}

async function readSignOut(page, expression) {
  try { return await page.evaluate(expression, 3000); } catch { return null; }
}

async function signOutMenuState(page) {
  const trigger = `document.querySelector('[data-testid="account-menu"]')`;
  const describe = `(el) => el && ({
    tag: el.tagName, class: el.getAttribute('class'), 'data-testid': el.getAttribute('data-testid')
  })`;
  const [triggerInfo, expanded, centre, open, active, path, items] = await Promise.all([
    readSignOut(page, `(${describe})(${trigger})`),
    readSignOut(page, `${trigger}?.getAttribute('aria-expanded') ?? null`),
    readSignOut(page, `(() => {
      const r = ${trigger}?.getBoundingClientRect();
      if (!r) return null;
      return (${describe})(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2));
    })()`),
    readSignOut(page, `[...document.querySelectorAll('.ant-dropdown, .ant-modal-mask, .ant-message, .ant-notification')]
      .filter((el) => el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })).map(${describe})`),
    readSignOut(page, `(${describe})(document.activeElement)`),
    readSignOut(page, `location.pathname`),
    readSignOut(page, `Array.from(document.querySelectorAll('.ant-dropdown-menu-item'),
      (item) => ({ text: item.textContent.trim(), id: item.getAttribute('data-menu-id') }))`),
  ]);
  return { trigger: triggerInfo, expanded, centre, open, active, path, items };
}

async function signOut(page) {
  const atStep = async (step, action) => {
    try {
      return await action();
    } catch (error) {
      let pathname = 'unknown path';
      try { pathname = await page.evaluate(`location.pathname`); } catch {}
      const detail = error instanceof Error ? error.message : String(error);
      throw new Error(`sign-out: ${step} at ${pathname}: ${detail}`);
    }
  };
  const location = await atStep('open the drive before sign-out', () => page.evaluate(`({ origin: location.origin, protocol: location.protocol })`));
  if (location.origin !== new URL(page.base).origin || !['http:', 'https:'].includes(location.protocol)) {
    await atStep('open the drive before sign-out', () => page.goto(page.base + '/'));
    await atStep('open the drive before sign-out', () => page.waitFor(`document.readyState === 'complete'`, 15000));
  }
  const status = await atStep('/api/v1/me check', () => page.evaluate(`fetch('/api/v1/me', { credentials: 'same-origin' }).then((r) => r.status)`));
  if (status === 401 || status === 403) {
    if (!(await atStep('/login after sign-out', () => page.evaluate(`location.pathname === '/login'`)))) {
      await atStep('/login after sign-out', () => page.goto(page.base + '/login'));
    }
    await atStep('/login after sign-out', () => page.waitFor(`!!document.getElementById('login-email')`, 15000));
    console.log(`DIAG sign-out: nothing to sign out of (first check) at ${await atStep('/login after sign-out', () => page.evaluate(`location.pathname`))}`);
    return;
  }
  if (status !== 200) {
    const pathname = await atStep('/api/v1/me check', () => page.evaluate(`location.pathname`));
    throw new Error(`sign-out: /api/v1/me check at ${pathname}: unexpected status ${status}`);
  }

  // A signed-in visitor on a public page has no account menu: open the shell and wait only for its menu.
  if (!(await atStep('account menu after opening the shell', () => page.evaluate(`!!document.querySelector('[data-testid="account-menu"]')`)))) {
    await atStep('account menu after opening the shell', () => navigateTo(page, '/'));
    await atStep('account menu after opening the shell', () => page.waitFor(`!!document.querySelector('[data-testid="account-menu"]')`, 15000));
  }
  await atStep('account menu after opening the shell', () => clickOn(page, '[data-testid="account-menu"]'));
  await atStep('Sign out menu item', async () => {
    await page.evaluate(`window.__e2eSignOutClicked = false`);
    // A closed dropdown can still have items in the DOM. Check visibility and click in the same poll.
    const clickSignOut = () => page.waitFor(`(() => {
      const items = [...document.querySelectorAll('.ant-dropdown-menu-item')]
        .filter((el) => el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true }));
      const item = items.find((el) => el.matches('[data-menu-id$="-signout"]'))
        ?? items.find((el) => el.textContent.trim() === 'Sign out');
      if (!item) return false;
      window.__e2eSignOutClicked = true;
      item.click();
      return true;
    })()`, 5000);
    try {
      await clickSignOut();
      return;
    } catch {
      // The click may have run with its answer lost. A second try would then fail on /login.
      let clicked = false;
      try { clicked = await page.evaluate(`window.__e2eSignOutClicked === true || location.pathname === '/login'`); } catch {}
      if (clicked) return;
      const first = await signOutMenuState(page);
      try {
        const escape = { key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27 };
        await page.send('Input.dispatchKeyEvent', { type: 'keyDown', ...escape });
        await page.send('Input.dispatchKeyEvent', { type: 'keyUp', ...escape });
        await new Promise((resolve) => setTimeout(resolve, 300));
        await clickOn(page, '[data-testid="account-menu"]');
        await clickSignOut();
      } catch (error) {
        const second = await signOutMenuState(page);
        const detail = error instanceof Error ? error.message : String(error);
        throw new Error(`${detail}; menu captures: ${JSON.stringify({ first, second })}`);
      }
      console.log(`DIAG sign-out menu needed a second click: ${JSON.stringify(first)}`);
    }
  });
  await atStep('/login after sign-out', () => page.waitFor(`location.pathname === '/login' && !!document.getElementById('login-email')`, 15000));
  try {
    await atStep('session still active after sign-out', () => page.waitFor(`fetch('/api/v1/me', { credentials: 'same-origin' }).then((r) => r.status === 401)`, 5000));
  } catch {
    let pathname = 'unknown path';
    try { pathname = await page.evaluate(`location.pathname`); } catch {}
    throw new Error(`sign-out: session still active after sign-out at ${pathname}: sign-out did not end the session`);
  }
}

// Leave the next sign-in to check the session, but keep the step and request state that explain a failure.
async function signOutOrSay(page, where) {
  let start;
  try { start = page.sent.length; } catch {}
  try {
    await signOut(page);
  } catch (error) {
    const prefix = `DIAG sign-out (${where})`;
    const detail = error instanceof Error ? error.message : String(error);
    console.log(`${prefix} failed: ${detail.replace(/[\r\n]+/g, ' ')}`);

    let logout = null;
    try {
      if (start !== undefined) {
        const requests = page.sent.slice(start).filter((r) =>
          r.method === 'POST' && new URL(r.url, page.base).pathname === '/api/v1/auth/logout');
        logout = requests.length ? requests.map(({ requestId }) => {
          const flight = page.inflight.get(requestId);
          if (flight) return { state: 'inflight', ageMs: Date.now() - flight.at, status: flight.status };
          const failure = page.failed.find((r) => r.requestId === requestId);
          if (failure) return { state: 'failed', errorText: failure.errorText, canceled: failure.canceled };
          return { state: 'finished' };
        }) : 'none';
      }
    } catch {}

    const [dialog, me, path, menu, lang] = await Promise.all([
      readSignOut(page, `[...document.querySelectorAll('[role="dialog"], [role="alertdialog"], dialog[open]')]
        .some((d) => d.getClientRects().length > 0 && d.textContent.includes('You are still signed in'))`),
      readSignOut(page, `fetch('/api/v1/me', { credentials: 'same-origin' }).then((r) => r.status)`),
      readSignOut(page, `location.pathname`),
      readSignOut(page, `!!document.querySelector('[data-testid="account-menu"]')`),
      readSignOut(page, `document.documentElement.lang`),
    ]);
    console.log(`${prefix} state: ${JSON.stringify({ logout, dialog, me, path, menu, lang })}`);
  }
}

// rawPut uploads a small file as the account key, for setup the browser does not do.
async function rawPut(base, path, key, body, type = 'text/plain') {
  const res = await fetch(base + path, {
    method: 'POST',
    headers: { Authorization: `Bearer ${key}`, 'Content-Type': type },
    body,
  });
  if (!res.ok) throw new Error(`POST ${path}: ${res.status} ${await res.text()}`);
}

// rowSel selects the listing row of the item with this name.
const rowSel = (name) => `[role="row"][aria-label="${name.replace(/["\\]/g, '\\$&')}"]`;

// clickMenu clicks the sidebar entry with exactly this text, once it is on the page.
async function clickMenu(page, text) {
  await page.waitFor(
    `(() => { const i = [...document.querySelectorAll('[role="menuitem"], ul[aria-label] > li > a, [data-testid="folder-tree"] .tree-row a')].find((x) => x.textContent.trim() === ${q(text)}); if (!i) return false; i.click(); return true; })()`,
    10000,
  );
}

// clickButton clicks the enabled button whose text is exactly text, once it is on the page.
async function clickButton(page, text) {
  // The selection panel's icons carry their names as labels: one that is there is pressed directly.
  const panelButton = `[...document.querySelectorAll('[data-testid="selection-panel"] button')].find((x) => x.getAttribute('aria-label') === ${q(text)} && !x.disabled)`;
  if (await page.evaluate(`!!${panelButton}`)) {
    await page.evaluate(`${panelButton}.click()`);
    return;
  }
  // Some toolbar actions live in the New and More menus: those are chosen from the menu that holds them. Any other button
  // is waited for on the page, as before (a dialog's, or a row's).
  const NEW_MENU = ['New folder', 'Upload files', 'Upload folder'];
  const MENU_ONLY = [...NEW_MENU, 'Details', 'Versions', 'Add shortcut', 'Cut', 'Copy', 'Paste', 'Move to…', 'Copy to…', 'Download as zip'];
  if (!MENU_ONLY.includes(text)) {
    await page.waitFor(
      // An icon button has its name as the label (the picture viewer's Close).
      `(() => { const all = [...document.querySelectorAll('button')].filter((x) => !x.disabled); const b = all.find((x) => x.textContent.trim() === ${q(text)}) ?? all.find((x) => x.getAttribute('aria-label') === ${q(text)}); if (!b) return false; b.click(); return true; })()`,
      10000,
    );
    return;
  }
  const holder = NEW_MENU.includes(text) ? 'New' : 'More';
  // The panel's More is an icon with its name as the label; the toolbar's New and More are words.
  const toolbarButton = `[...document.querySelectorAll('[data-testid="browser-toolbar"] button, [data-testid="selection-panel"] button, [data-testid="new-button"]')].find((x) => x.textContent.trim() === ${q(holder)} || x.getAttribute('aria-label') === ${q(holder)})`;
  await page.waitFor(`!!${toolbarButton}`, 10000);
  await page.evaluate(`${toolbarButton}.click()`);
  // The entry is picked by its label; one in a submenu (decision 70) opens its submenu first.
  await pickMenuEntry(page, text);
}

// rowAppears and rowGone wait for a row of the listing.
async function rowAppears(page, name, timeout = 15000) {
  await page.waitFor(`!!document.querySelector(${q(rowSel(name))})`, timeout);
}

async function rowGone(page, name, timeout = 15000) {
  await page.waitFor(`!document.querySelector(${q(rowSel(name))})`, timeout);
}

// selectRow clears the old selection, then uses the row's mark to select only that row.
async function selectRow(page, name) {
  await rowAppears(page, name);
  await page.evaluate(`document.querySelector('[data-testid="selection-clear"]')?.click(), true`);
  await page.waitFor(`document.querySelector(${q(rowSel(name))})?.getAttribute('aria-selected') !== 'true'`);
  await page.evaluate(`(() => { const el = document.querySelector(${q(rowSel(name))}); el.focus(); const mark = el.querySelector('.row-mark'); if (!mark) return false; mark.click(); return true; })()`);
  await page.waitFor(`document.querySelector(${q(rowSel(name))})?.getAttribute('aria-selected') === 'true'`);
}

// openRow opens a folder or a preview by double click.
async function openRow(page, name) {
  await rowAppears(page, name);
  await page.evaluate(`document.querySelector(${q(rowSel(name))}).dispatchEvent(new MouseEvent('dblclick', { bubbles: true })), true`);
}

// press sends a key to the element the selector names, as the page's own key handlers see it.
async function press(page, selector, key) {
  // keyCode is set too: the dialogs' Escape handler reads it.
  const keyCode = key === 'Escape' ? 27 : 0;
  await page.evaluate(`(() => { const el = document.querySelector(${q(selector)}); el.focus(); el.dispatchEvent(new KeyboardEvent('keydown', { key: ${q(key)}, keyCode: ${keyCode}, bubbles: true })); return true; })()`);
}

// buttonTexts lists the text of every button on the page.
async function buttonTexts(page) {
  // An icon button has no text: its name (aria-label) is read too (decision 68), so a check for a missing button still reads it.
  return page.evaluate(`[...document.querySelectorAll('button')].flatMap((b) => [b.textContent.trim(), b.getAttribute('aria-label')]).filter(Boolean)`);
}

// sizeCell reads the size column of a row. The column is found by its header: the name cell holds the row's mark and icon, and
// there is no separate selection column on any pointer.
const sizeCell = (name) =>
  `(() => { const row = document.querySelector(${q(rowSel(name))}); const heads = [...(row.closest('.ant-table')?.querySelectorAll('thead th') ?? [])]; const i = heads.findIndex((h) => h.textContent.trim().startsWith('Size')); return i < 0 ? null : row.querySelectorAll('td')[i].textContent.trim(); })()`;

// chooseLanguage picks a language from the language menu of the top bar.
async function chooseLanguage(page, name) {
  await clickOn(page, '[data-testid="language"]');
  await clickText(page, '.ant-dropdown-menu-item', name);
}

// fileBrowserChecks is the file browser's end-to-end path, as the member signed in. Its check descriptions are the
// Svelte suite's, which this one replaced, word for word, so the PASS lists before and after the flip match.
async function fileBrowserChecks(page, { base, dir, teamA, teamB }) {
  const small = join(dir, 'hello.txt');
  const bigPath = join(dir, 'big.bin');
  // The replacement has the same name as the file it replaces, in a folder of its own.
  await mkdir(join(dir, 'second'), { recursive: true });
  const replacement = join(dir, 'second', 'hello.txt');
  const png = join(dir, 'pic.png');
  await writeFile(small, 'hello from the e2e\n');
  await writeFile(replacement, 'a second version, longer than the first one\n');
  await writeFile(bigPath, randomBytes(3 * 1024 * 1024));
  await writeFile(png, Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=', 'base64'));
  const UPLOAD = '[role="toolbar"] input[type="file"]:not([webkitdirectory])';

  // The language is English for this part.
  await chooseLanguage(page, 'English');
  await page.waitFor(`document.documentElement.lang === 'en'`);

  // My files opens the personal folder; then Team A, where the member can edit.
  await clickMenu(page, 'My files');
  await page.waitFor(`/^\\/files\\/fld_/.test(location.pathname)`);
  check(true, 'My files opens the personal folder');
  await clickMenu(page, 'Team A');
  await page.waitFor(`location.pathname === '/files/${teamA}'`);
  // Wide windows: the sidebar holds New (decision 66), and the toolbar has none.
  await page.waitFor(`document.querySelector('#browser-title')?.textContent === 'Team A' && !!document.querySelector('.shell-sider [data-testid="new-button"]:not([disabled])')`);
  const buttons = await buttonTexts(page);
  check(buttons.includes('New'), `an editor sees the New menu in the sidebar (${JSON.stringify(buttons)})`);
  // The label alone says nothing about what the menu holds: it is opened, its items are read, and it is closed again.
  await page.evaluate(`document.querySelector('.shell-sider [data-testid="new-button"]').click()`);
  await page.waitFor(`[...document.querySelectorAll('.ant-dropdown-menu-item')].some((i) => i.textContent.trim() === 'New folder')`, 10000);
  const newItems = await page.evaluate(`[...document.querySelectorAll('.ant-dropdown-menu-item')].map((i) => i.textContent.trim())`);
  check(newItems.includes('New folder') && newItems.includes('Upload files'), `the New menu holds New folder and Upload files (${JSON.stringify(newItems)})`);
  await press(page, 'body', 'Escape');
  await page.waitFor(`![...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden)')].length`, 10000);

  // New folder, with the server's name checks.
  await clickButton(page, 'New folder');
  await page.waitFor(`!!document.getElementById('newfolder-name')`);
  await page.setInput('#newfolder-name', 'Reports');
  await page.evaluate(`document.querySelector('#newfolder-name').form.requestSubmit(), true`);
  await rowAppears(page, 'Reports');
  check(true, 'a new folder is created and listed');

  // Open it. Upload a small file, then the 3 MiB file, which must go up in pieces.
  await openRow(page, 'Reports');
  // The folder is settled when its title shows and the list is no longer busy: until then an upload is refused (fu3b).
  await page.waitFor(`location.pathname.split('/').length === 4 && document.title.startsWith('Reports') && !document.querySelector('[aria-busy="true"]')`);
  await page.setFiles(UPLOAD, [small]);
  await rowAppears(page, 'hello.txt');
  check(true, 'a small file uploads and is listed');

  const before = page.sent.filter((r) => r.method === 'PATCH' && r.url.includes('/api/v1/uploads/')).length;
  await page.setFiles(UPLOAD, [bigPath]);
  await rowAppears(page, 'big.bin', 30000);
  const pieces = page.sent.filter((r) => r.method === 'PATCH' && r.url.includes('/api/v1/uploads/')).length - before;
  check(pieces >= 3, `the 3 MiB file went up in ${pieces} pieces of 1 MiB`);

  await clickOn(page, '[data-testid="view-toggle"]');
  await page.waitFor(`!!document.querySelector('[role="option"][aria-label="hello.txt"]')`);
  const idleTile = `[role="option"][aria-label="hello.txt"]`;
  const tilePoint = await page.evaluate(`(() => { const r = document.querySelector(${q(idleTile)}); const b = r.getBoundingClientRect(); return { x: b.x + b.width / 2, y: b.y + 70 }; })()`);
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', ...tilePoint, button: 'none', buttons: 0 });
  await page.waitFor(`document.querySelector(${q(idleTile)})?.matches(':hover')`);
  await page.waitFor(`(() => { const m = document.querySelector(${q(idleTile)})?.querySelector('.row-mark'); return !!m && getComputedStyle(m).opacity === '1' && getComputedStyle(m).pointerEvents !== 'none'; })()`);
  await clickAt(page, tilePoint);
  check(await page.evaluate(`document.querySelector(${q(idleTile)})?.getAttribute('aria-selected') !== 'true'`), 'a plain click on a tile leaves selection empty');
  await clickAt(page, await centreOf(page, `${idleTile} .row-mark`));
  check(await page.evaluate(`document.querySelector(${q(idleTile)})?.getAttribute('aria-selected') === 'true'`), 'the idle circle selects a tile');
  const secondTile = `[role="option"][aria-label="big.bin"]`;
  await clickAt(page, await centreOf(page, secondTile));
  await page.waitFor(`document.querySelectorAll('.files-grid [aria-selected="true"]').length === 2`);
  check(await page.evaluate(`document.querySelectorAll('.files-grid [aria-selected="true"]').length === 2`), 'a plain click adds a second tile in selection mode');
  await page.evaluate(`document.querySelector('[data-testid="selection-clear"]')?.click(), true`);
  await clickOn(page, '[data-testid="view-toggle"]');
  await page.waitFor(`!!document.querySelector(${q(rowSel('hello.txt'))})`);

  // Rename, then undo the rename.
  await selectRow(page, 'hello.txt');
  await press(page, rowSel('hello.txt'), 'F2');
  await page.waitFor(`!!document.querySelector('input.rename')`);
  await page.setInput('input.rename', 'greeting.txt');
  await press(page, 'input.rename', 'Enter');
  await rowAppears(page, 'greeting.txt');
  check(true, 'rename works');
  await clickButton(page, 'Undo');
  await rowAppears(page, 'hello.txt');
  await rowGone(page, 'greeting.txt');
  check(true, 'undo puts the name back');

  // Delete, then undo the delete.
  await selectRow(page, 'hello.txt');
  await press(page, rowSel('hello.txt'), 'Delete');
  await clickButton(page, 'Move to trash');
  await rowGone(page, 'hello.txt');
  await clickButton(page, 'Undo');
  await rowAppears(page, 'hello.txt');
  check(true, 'delete goes to the trash and undo brings it back');

  // Delete again, then restore from the trash.
  await selectRow(page, 'hello.txt');
  await press(page, rowSel('hello.txt'), 'Delete');
  await clickButton(page, 'Move to trash');
  await rowGone(page, 'hello.txt');
  await clickMenu(page, 'Trash');
  await page.waitFor(`location.pathname === '/trash' && [...document.querySelectorAll('.trash-item .name')].some((n) => n.textContent.includes('hello.txt'))`);
  await page.evaluate(`(() => { const item = [...document.querySelectorAll('.trash-item')].find((li) => li.textContent.includes('hello.txt')); [...item.querySelectorAll('button')].find((b) => b.textContent.trim() === 'Restore' || b.getAttribute('aria-label') === 'Restore: hello.txt').click(); return true; })()`);
  await page.waitFor(`document.querySelector('.ant-alert-success') && document.querySelector('.ant-alert-success').textContent.includes('hello.txt')`);
  check(true, 'the trash restores a deleted file');
  await page.evaluate(`history.back(), true`);
  await page.waitFor(`location.pathname === '/files/${teamA}/' + location.pathname.split('/')[3]`);
  await rowAppears(page, 'hello.txt');

  // Replace the content by uploading under the same name: the batch question says replace, and the old
  // content is kept as a version.
  await selectRow(page, 'hello.txt');
  await page.evaluate(`(window.__oldSize = ${sizeCell('hello.txt')}, true)`);
  await page.setFiles(UPLOAD, [replacement]);
  await clickButton(page, 'Replace it');
  await page.waitFor(`(() => { const r = document.querySelector(${q(rowSel('hello.txt'))}); return !!r && ${sizeCell('hello.txt')} !== window.__oldSize; })()`, 20000);
  check(true, 'an upload with replace replaces the content');

  // Versions: the old content is listed, and restoring it makes it current again.
  await selectRow(page, 'hello.txt');
  await clickButton(page, 'Versions');
  await page.waitFor(`document.querySelectorAll('[data-testid="version"]').length >= 2`);
  // A version's buttons are icons named "verb: version" (decision 72), so the old version's Restore is found by that name.
  await page.waitFor(`(() => { const b = [...document.querySelectorAll('[data-testid="version"] button')].find((x) => !x.disabled && (x.getAttribute('aria-label') ?? '').startsWith('Restore this version: ')); if (!b) return false; b.click(); return true; })()`, 10000);
  await page.waitFor(`document.body.textContent.includes('Restored.')`);
  await page.waitFor(`(() => { const r = document.querySelector(${q(rowSel('hello.txt'))}); return !!r && ${sizeCell('hello.txt')} === window.__oldSize; })()`, 20000);
  check(true, 'restoring an earlier version makes it current again');
  // The drawer's own X is the only close control (Versions has no footer button).
  await page.waitFor(`(() => { const b = document.querySelector('[data-testid="versions"] .ant-drawer-close'); if (!b) return false; b.click(); return true; })()`, 10000);
  await page.waitFor(`!document.querySelector('[data-testid="versions"]')`);

  // An image opens in the preview, loaded from a short signed link.
  await page.setFiles(UPLOAD, [png]);
  await rowAppears(page, 'pic.png');
  await selectRow(page, 'pic.png');
  await press(page, rowSel('pic.png'), 'Enter');
  await page.waitFor(`(() => { const i = document.querySelector('[data-testid="preview"] img'); return !!i && i.complete && i.naturalWidth > 0; })()`, 15000);
  check(true, 'an image opens in the preview');
  await clickButton(page, 'Close');
  await page.waitFor(`!document.querySelector('[data-testid="preview"]')`);

  // Hebrew: the list turns right to left and the actions are translated. The selection is dropped first: while one is
  // selected the selection panel takes the toolbar's row, and the New button is not there.
  await page.evaluate(`document.querySelector('[data-testid="selection-clear"]')?.click()`);
  await page.waitFor(`!document.querySelector('[data-testid="selection-panel"]')`, 10000);
  await chooseLanguage(page, 'עברית');
  await page.waitFor(`document.documentElement.dir === 'rtl' && [...document.querySelectorAll('button')].some((b) => b.textContent.trim() === 'חדש')`);
  const rtlRows = await page.evaluate(`!!document.querySelector('.ant-table') && getComputedStyle(document.querySelector('.ant-table')).direction === 'rtl' || document.documentElement.dir === 'rtl'`);
  check(rtlRows, 'in Hebrew the list is right to left and the actions are translated');
  await chooseLanguage(page, 'English');
  await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.textContent.trim() === 'New' || b.getAttribute('aria-label') === 'New')`);

  // A viewer of Team B: no rename, no delete, no upload.
  await clickMenu(page, 'Team B');
  await page.waitFor(`location.pathname === '/files/${teamB}'`);
  await rowAppears(page, 'readme.txt');
  await selectRow(page, 'readme.txt');
  // The panel's icons have no text: their names (aria-label) are read too.
  const viewer = [...(await buttonTexts(page)), ...(await page.evaluate(`[...document.querySelectorAll('[data-testid="selection-panel"] button')].map((b) => b.getAttribute('aria-label'))`))];
  for (const hidden of ['Rename', 'Delete']) {
    check(!viewer.includes(hidden), `a viewer of Team B has no ${hidden}`);
  }
  check(viewer.includes('Download'), 'a viewer of Team B can download');
  // The sidebar's New is on the folder shown: a viewer's three entries are disabled, with the reason, and not hidden (decision 66).
  await page.evaluate(`document.querySelector('.shell-sider [data-testid="new-button"]').click()`);
  await page.waitFor(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].some((i) => i.textContent.trim() === 'New folder')`, 10000);
  const viewerNew = await page.evaluate(`[...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden) .ant-dropdown-menu-item')].map((i) => ({ text: i.textContent.trim(), disabled: i.classList.contains('ant-dropdown-menu-item-disabled') }))`);
  const viewerEntries = viewerNew.filter((i) => ['New folder', 'Upload files', 'Upload folder'].includes(i.text));
  check(viewerEntries.length === 3 && viewerEntries.every((i) => i.disabled), `a viewer of Team B sees New folder, Upload files and Upload folder disabled (${JSON.stringify(viewerNew)})`);
  // Decision 95: the reason is the menu's header, not one of its items.
  const viewerHeader = await menuHeaderText(page);
  check(viewerHeader === 'You cannot add to this folder.', `the viewer is told why, in the menu's header: the folder takes no additions (header ${JSON.stringify(viewerHeader)}, items ${JSON.stringify(viewerNew)})`);
  await press(page, 'body', 'Escape');
  await page.waitFor(`![...document.querySelectorAll('.ant-dropdown:not(.ant-dropdown-hidden)')].length`, 10000);
}

// fileBrowserExtraChecks covers what the Svelte suite does not: a connection that drops in the middle of an upload,
// starring from the listing, and the listing at phone width. Its descriptions are the React suite's own.
async function fileBrowserExtraChecks(page, { dir, teamA }) {
  const UPLOAD = '[role="toolbar"] input[type="file"]:not([webkitdirectory])';
  const resumable = join(dir, 'resume.bin');
  await writeFile(resumable, randomBytes(3 * 1024 * 1024));
  await clickMenu(page, 'Team A');
  await page.waitFor(`location.pathname === '/files/${teamA}' && !!document.querySelector('[role="toolbar"]')`);
  const sentPieces = () => page.sent.filter((r) => r.method === 'PATCH' && r.url.includes('/api/v1/uploads/')).length;
  // The Fetch domain pauses the upload's requests, so the run decides what reaches the server. The first piece goes through
  // whole. The second is held and does not reach the server until the connection drops: then it is failed, and so is every
  // request the uploader makes while the connection is down. Throttling did not do this: the second piece reached the server
  // whole on CI (run 42433153116). piecesThrough counts the pieces this run let through, not the requests the page sent.
  let state = 'through'; // 'through': a request goes on; 'down': every request fails
  let patches = 0;
  let piecesThrough = 0;
  let held = null;
  const onPaused = (p) => {
    if (state === 'down') {
      page.send('Fetch.failRequest', { requestId: p.requestId, errorReason: 'InternetDisconnected' }).catch(() => undefined);
      return;
    }
    if (p.request.method === 'PATCH') {
      patches++;
      if (patches === 1) {
        piecesThrough++;
        page.send('Fetch.continueRequest', { requestId: p.requestId }).catch(() => undefined);
        return;
      }
      held = p.requestId;
      return;
    }
    page.send('Fetch.continueRequest', { requestId: p.requestId }).catch(() => undefined);
  };
  // However the section ends, the listener goes and Fetch is switched off, so no later section meets a held request.
  try {
    page.on('Fetch.requestPaused', onPaused);
    await page.send('Fetch.enable', { patterns: [{ urlPattern: '*/api/v1/uploads/*', requestStage: 'Request' }] });
    await page.setFiles(UPLOAD, [resumable]);
    // The first piece has gone through when the second one is held (pieces go one at a time). A missing second piece fails
    // here, clearly, rather than at the tray's timeout.
    for (let i = 0; i < 3000 && held === null; i++) {
      await new Promise((r) => setTimeout(r, 20));
    }
    check(piecesThrough === 1 && held !== null, `one piece reaches the server before the connection drops (${piecesThrough} through, the next one held: ${held !== null})`);
    // The connection drops: the held piece is failed, and so is every request while it is down.
    state = 'down';
    await page.send('Fetch.failRequest', { requestId: held, errorReason: 'InternetDisconnected' });
    held = null;
    // The tray reports the failure. The uploader tries the dropped piece again after a second, and each try fails too, so the
    // failure is reported at once, not after a long wait. Nothing is checked about the pieces during the outage: a request that
    // is failed is never counted as through, so a count taken here could not fail. The retry's count below covers it instead:
    // exactly two pieces after the retry means the server held exactly one piece when the retry began.
    await page.waitFor(`document.querySelector('[data-testid="upload-tray"]')?.innerText.includes('resume.bin failed to upload.')`, 60000);
    // Back online: the interception ends, so the retry is an ordinary one.
    state = 'through';
    page.off('Fetch.requestPaused', onPaused);
    await page.send('Fetch.disable');
    // Retry sends the rest of the file from the offset the server has, not from the start.
    const beforeRetry = sentPieces();
    await clickButton(page, 'Retry: resume.bin');
    await rowAppears(page, 'resume.bin', 60000);
    const afterRetry = sentPieces() - beforeRetry;
    // The first piece is kept and the second was failed before any of its bytes reached the server, so exactly two remain.
    check(afterRetry === 2, `an interrupted upload resumes and finishes, sending ${afterRetry} of its 3 pieces after the retry`);
  } finally {
    page.off('Fetch.requestPaused', onPaused);
    await page.send('Fetch.disable').catch(() => undefined);
  }

  // Star is one of the icons at the end of a selected row (decision 70); once starred, the same icon says Unstar.
  await page.waitFor(`!!document.querySelector(${q(rowSel('Reports'))})`);
  await selectRow(page, 'Reports');
  await page.waitFor(
    `(() => { const b = document.querySelector(${q(rowSel('Reports'))})?.querySelector('.row-acts button[aria-label^="Star"]'); if (!b) return false; b.click(); return true; })()`,
    10000,
  );
  await page.waitFor(`!!document.querySelector(${q(rowSel('Reports'))})?.querySelector('.row-acts button[aria-label^="Unstar"]')`, 10000);
  check(true, 'a file can be starred from the listing');
  // Escape on the row clears the selection, so the steps after this one see the listing as before.
  await press(page, rowSel('Reports'), 'Escape');
  await page.waitFor(`!document.querySelector('[role="row"][aria-selected="true"]')`, 10000);
  // The tooltip's box is laid out for the width it opened at: wait until it has gone before the phone width is measured.
  await tooltipsClosed(page);

  await page.send('Emulation.setDeviceMetricsOverride', { width: 375, height: 812, deviceScaleFactor: 1, mobile: true });
  await page.waitFor(`document.querySelectorAll('.ant-table-thead th').length === 3`, 10000);
  // The widths go into the message, so a failure says whether the phone width had applied (gate fu5c e2e-4: 818 px).
  const pw = await page.evaluate(`(() => {
    const d = document.documentElement;
    const t = document.querySelector('.files-list table, .ant-table table');
    const overflow = d.scrollWidth - d.clientWidth;
    const widest = overflow > 0 ? [...document.querySelectorAll('*')].map((e) => {
      const r = e.getBoundingClientRect();
      const s = getComputedStyle(e);
      return { e, r, s };
    }).filter(({ r }) => r.right > d.clientWidth).sort((a, b) => b.r.right - a.r.right).slice(0, 5).map(({ e, r, s }) => ({
      tag: e.tagName.toLowerCase(), id: e.id, class: (typeof e.className === 'string' ? e.className : e.getAttribute('class') || '').slice(0, 80),
      testid: e.getAttribute('data-testid'), role: e.getAttribute('role'), width: Math.round(r.width), left: Math.round(r.left), right: Math.round(r.right),
      fixed: s.position === 'fixed', absolute: s.position === 'absolute', display: s.display, visibility: s.visibility, opacity: s.opacity,
      visible: s.display !== 'none' && s.visibility !== 'hidden' && Number(s.opacity) > 0,
    })) : [];
    return { overflow, inner: innerWidth, scroll: d.scrollWidth, client: d.clientWidth, table: t ? Math.round(t.getBoundingClientRect().width) : null, drawer: !!document.querySelector('.ant-drawer-open'), cols: document.querySelectorAll('.ant-table-thead th').length, ...(overflow > 0 ? { widest } : {}) };
  })()`);
  const overflow = pw.overflow;
  check(overflow <= 0, `at phone width, with the tooltips waited for, the listing keeps the name and the size, and the page does not scroll sideways (overflow ${overflow}px${overflow > 0 ? `; ${JSON.stringify(pw)}` : ''})`);
  await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
}

// menuTexts lists the entries of the sidebar menu, open or in the drawer.
const menuTexts = (page) => page.evaluate(`[...document.querySelectorAll('[role="menuitem"]')].map((i) => i.textContent.trim())`);

// clickMenuItemText clicks the sidebar entry whose text starts with this text (the Requests entry carries a count).
async function clickMenuItemText(page, text) {
  await page.waitFor(
    `(() => { const b = [...document.querySelectorAll('[role="menu"] [role="menuitem"], [data-testid="folder-tree"] .tree-row a')].find((x) => x.textContent.trim().startsWith(${q(text)})); if (!b) return false; b.click(); return true; })()`,
    10000,
  );
}

// navigateTo moves inside the app by a link click, so the router (not a page load) shows the page.
async function navigateTo(page, path) {
  await page.evaluate(
    `(() => { const a = document.createElement('a'); a.href = ${q(path)}; document.body.append(a); a.click(); a.remove(); return true; })()`,
  );
}

async function main() {
  const tempRoot = tmpdir();
  try {
    await sweepStaleRuns(tempRoot);
  } catch (e) {
    console.error(`e2e stale-run sweep failed; continuing run: ${e?.stack ?? e}`);
  }
  const dir = await mkdtemp(join(tempRoot, 'selfcloud-e2e-'));
  const procStat = await readFile('/proc/self/stat', 'utf8');
  const procPid = procStat.slice(0, procStat.indexOf(' '));
  console.log(`e2e pid check: /proc/self pid ${procPid}, process.pid ${process.pid}`);
  const procFields = procStat.slice(procStat.lastIndexOf(')') + 1).trim().split(/\s+/);
  await writeFile(join(dir, 'run.pid'), `${procPid}\n${procFields[19]}\n${resolve(process.argv[1])}\n`);
  const port = await freePort();
  const base = `http://127.0.0.1:${port}`;
  const cfg = join(dir, 'selfcloud.yaml');
  const iconFile = join(dir, 'icon.png');
  await writeFile(iconFile, brandIconPng());
  const sink = await mailSink();
  // The document converter is a fake HTTPS server on this host (convertFake.mjs). The server trusts its certificate through
  // SSL_CERT_FILE, which is set for the server process only.
  const fake = await startConvertFake(dir, await freePort());
  const coversFake = await startAlbumCoversFake(await readFile(join(repo, 'web/e2e/media/cover.jpg')));
  await writeFile(
    cfg,
    [
      `listen: "127.0.0.1:${port}"`,
      `public_url: "${base}"`,
      `data_dir: "${join(dir, 'data')}"`,
      'log:',
      '  level: warn',
      'rate_limit:',
      '  per_ip_per_minute: 1000',
      '  per_email_per_minute: 1000',
      // Pieces are 1 MiB, so the 3 MiB file below must go up in several requests. The temporary directory
      // may be small, so the free-space floor is kept low (the default is 1 GiB).
      'upload:',
      '  max_chunk_size: "1MiB"',
      // im2 holds two archives to fill the cap on purpose, so the dialog's third archive is refused.
      'imports:',
      '  max_archive_uploads_per_user: 2',
      'storage:',
      '  min_free: "1MiB"',
      // Mail goes to the sink above, with no TLS and no login, as the server's smtp_tls none allows on localhost.
      'mail:',
      '  smtp_host: "127.0.0.1"',
      `  smtp_port: ${sink.port}`,
      '  smtp_tls: "none"',
      '  from: "Selfcloud <drive@example.com>"',
      // The admin's link for a new tenant's owner needs admin.tenant_access (decision 41); adminChecks makes one.
      'admin:',
      '  tenant_access: true',
      // Document previews and exports go to the fake converter (decision 37).
      'office:',
      '  enabled: true',
      `  discovery_url: "${fake.origin}/hosting/discovery"`,
      'album_covers:',
      '  allow_http: true',
      '  allow_networks: ["127.0.0.1/32"]',
      `  musicbrainz_url: "${coversFake.origin}"`,
      `  cover_art_url: "${coversFake.origin}"`,
      'ui:',
      '  brand:',
      `    name: "${BRAND.name}"`,
      `    accent: "${BRAND.accent}"`,
      // The icon file (decision 119): the app icons and the favicon are drawn from it, and nothing else changes.
      `    icon_file: "${iconFile}"`,
      '',
    ].join('\n'),
  );

  const adminKey = (await execFileP(bin, ['admin', 'create-key', '-name', 'e2e', '-config', cfg])).stdout.trim();
  const made = await execFileP(bin, ['admin', 'create-account', '-name', 'E2E Company', '-config', cfg]);
  const accountID = /account_id=(\S+)/.exec(made.stdout)?.[1];
  const accountKey = /account_key=(\S+)/.exec(made.stdout)?.[1];
  if (!accountID || !accountKey || !adminKey) throw new Error('the CLI did not print the account');
  const adminMade = await execFileP(bin, ['admin', 'create-admin', '-email', ADMIN.email, '-name', ADMIN.name, '-config', cfg]);
  const adminToken = /^token=(\S+)/m.exec(adminMade.stdout)?.[1];
  if (!adminToken) throw new Error('the CLI did not print the admin token');

  const server = spawn(bin, ['serve', '-config', cfg], {
    stdio: ['ignore', 'pipe', 'pipe'],
    env: { ...process.env, SSL_CERT_FILE: fake.certFile },
  });
  activeServer = server;
  let serverLog = '';
  server.stdout.on('data', (d) => (serverLog += d));
  server.stderr.on('data', (d) => (serverLog += d));
  let browser = null;
  // crashWatch hears the browser's own report of a crashed process (its reason and exit code); see watchTargetCrashes.
  let crashWatch = null;
  // browserWsUrl is the main browser's own socket address, for the per-target memory lines after each section.
  let browserWsUrl = null;
  // l1Browser is the list's own browser, while its checks run (see the l1 call).
  let l1Browser = null;
  let ic2Browser = null;
  // ksBrowser is the sign-in box's own browser, while its checks run (see the ks call).
  let ksBrowser = null;
  // sec2Browser is the new-browser confirmation's own browser, while its checks run (see the sec2 call).
  let sec2Browser = null;
  // eb4Browser is the outside sign-in's own browser, while its checks run (see the eb4 call).
  let eb4Browser = null;
  // eb2aBrowser is the host application frame's own browser, while its checks run (see the eb2a call).
  let eb2aBrowser = null;
  // ps1Browser is the page scripts' own browser, while its checks run (see the ps1 call).
  let ps1Browser = null;
  // apw1Browser is the app passwords' own browser, while its checks run (see the apw1 call).
  let apw1Browser = null;
  let page = null;
  // runner records the failed sections and names them at the end (decision 190); it is made once the page is up.
  let runner = null;
  // A stopped gate run names where it stood and the server's last words, so a silent hang is not left a mystery.
  const stop = (signal, code) => {
    const c = runner?.current;
    if (signal === 'SIGTERM') {
      if (c) console.log(`STOPPED by SIGTERM in section ${c.name} after ${c.seconds} s; last check: ${lastCheck || 'none'}`);
      else console.log(`STOPPED by SIGTERM outside any section; last check: ${lastCheck || 'none'}`);
      console.log('server log, last 40 lines:');
      console.log(serverLog.trimEnd().split('\n').slice(-40).join('\n'));
    } else {
      console.log(`STOPPED by ${signal}${c ? ` in section ${c.name} after ${c.seconds} s` : ''}; last check: ${lastCheck || 'none'}`);
    }
    killAllBrowsers();
    activeServer?.kill();
    process.exit(code);
  };
  process.once('SIGTERM', () => stop('SIGTERM', 143));
  process.once('SIGINT', () => stop('SIGINT', 130));
  process.once('SIGHUP', () => stop('SIGHUP', 129));
  let passed = false;
  try {
    await waitForServer(base);
    await api(base, 'POST', '/api/v1/auth/verify', null, { token: adminToken, password: ADMIN.password });

    let memberID = null;
    let ownerID = null;
    for (const u of [
      { ...OWNER, role: 'owner' },
      { ...MEMBER, role: 'member' },
    ]) {
      const created = await api(base, 'POST', `/api/v1/accounts/${accountID}/users`, accountKey, {
        email: u.email,
        display_name: u.name,
        role: u.role,
        verification: 'link',
      });
      if (u.role === 'member') memberID = created.id;
      if (u.role === 'owner') ownerID = created.id;
      await api(base, 'POST', '/api/v1/auth/verify', null, { token: created.verification.token, password: u.password });
    }
    check(true, 'account, owner and member created and verified through the API');
    const teamA = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'Team A' })).id;
    await api(base, 'PUT', `/api/v1/accounts/${accountID}/folders/${teamA}/grants/${memberID}`, accountKey, { level: 'write' });
    // Team B: the member only reads it, and it holds one file.
    const teamB = (await api(base, 'POST', `/api/v1/accounts/${accountID}/folders`, accountKey, { name: 'Team B' })).id;
    await api(base, 'PUT', `/api/v1/accounts/${accountID}/folders/${teamB}/grants/${memberID}`, accountKey, { level: 'read' });
    await rawPut(base, `/api/v1/folders/${teamB}/files?path=%2Freadme.txt`, accountKey, 'read me\n');
    check(true, 'two team spaces made; the member edits one and reads the other');
    await owner.p1Setup({ api, rawPut }, base, accountKey, memberID, randomBytes);
    const p3ids = await p3.p3Setup({ api, rawPut }, base, accountKey, { accountID, teamA, teamB });
    const p4ids = await p4.p4Setup({ api }, base, accountKey, { accountID, teamA });

    const launched = await launchBrowser(await findBrowser(), join(dir, 'chrome-profile'), { mouse: true, ignoreCertificateErrors: true });
    browser = launched.proc;
    crashWatch = watchTargetCrashes(launched.browserWsUrl, { pid: launched.proc.pid });
    browserWsUrl = launched.browserWsUrl;
    page = new Page(launched.wsUrl);
    page.base = base;
    await page.start(EXPECTED);
    // The log names the browser, so a run on another host (CI's Chrome) shows which version it drove.
    const browserVersion = await page.send('Browser.getVersion');
    console.log(`e2e browser: ${browserVersion.product} (revision ${browserVersion.revision}, protocol ${browserVersion.protocolVersion})`);
    // Performance is enabled once, so every section can name the page's heap; a refusal is not the run's to fail.
    await page.send('Performance.enable').catch(() => {});
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
    // The helpers the share modules take as h. Their own helpers stay in their own files.
    const h = {
      check,
      api,
      rawPut,
      clickOn,
      clickButton,
      rowAppears,
      selectRow,
      openRow,
      press,
      signIn,
      signOut,
      signOutOrSay,
      // signInHere signs in on the sign-in page already open, so its ?next= goes on being used.
      signInHere: async (p, who) => {
        await p.waitFor(`!!document.getElementById('login-email')`);
        await p.setInput('#login-email', who.email);
        await p.setInput('#login-password', who.password);
        await clickOn(p, 'form button[type="submit"]');
        await p.waitFor(`!!document.querySelector('[data-testid="account-menu"]')`, 15000);
      },
      navigateTo,
      // clickNav opens a sidebar entry by its text, as a person would.
      clickNav: (p, text) => clickMenuItemText(p, text),
      setInput: (p, id, value) => p.setInput(`#${id}`, value),
      OWNER,
      MEMBER,
    };

    // The section runner (decision 190): a failed section is recorded and the run goes on. The bookkeeping is
    // sections.mjs's, so node --test can exercise it without a browser; the recovery and the diagnostics are the run's.
    // browserGone says the browser cannot carry on: a crashed renderer, a detached page or a closed socket. Such a run
    // stops at once, with no recovery, as today.
    const browserGone = () =>
      page.ws.readyState !== 1 ||
      Boolean(crashWatch?.crashes.length) ||
      page.errors.some((e) => e.includes('renderer crashed') || e.includes('the page was detached'));
    runner = createSectionRunner({
      stopFirst: process.env.SELFCLOUD_E2E_STOP_FIRST === '1',
      fakeFail: process.env.SELFCLOUD_E2E_FAKE_FAIL || null,
      lastStep: () => lastCheck,
      saveDiagnostics: async (name) => {
        if (!browserGone()) await saveFailure(page, name);
      },
      // recover puts the page back as the next section expects it: the run's desktop size, no finger, no media
      // emulation, no download path, no paused request, at the base URL and signed in as the section's user. A
      // recovery that fails ends the run: the throw goes on to the run's own catch.
      recover: async (as) => {
        if (browserGone()) throw new Error('the browser is gone; the run stops');
        // Two Escape presses close what a dialog or a menu left open, as the run's own presses do (keyCode too).
        for (let i = 0; i < 2; i++) {
          await page
            .evaluate(`document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', keyCode: 27, bubbles: true })), true`)
            .catch(() => undefined);
        }
        await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
        await page.send('Emulation.setTouchEmulationEnabled', { enabled: false });
        await page.send('Emulation.setEmulatedMedia', { media: '', features: [] });
        // The offline probe of the pwa section cuts the page's network; a failure there must not hold the next one.
        await page.send('Network.emulateNetworkConditions', { offline: false, latency: 0, downloadThroughput: -1, uploadThroughput: -1 });
        await page.send('Page.setDownloadBehavior', { behavior: 'default' });
        await page.send('Fetch.disable');
        await page.goto(page.base + '/');
        // Right after the load the app is still reading its session and can stand at /login for a moment before it moves
        // a signed-in user on. Wait for it to settle: the account menu is present, or the page is at /login with the
        // sign-in form and still is 500 ms later, so a momentary /login is not read as signed out.
        await page.waitFor(
          `(async () => {
            if (document.querySelector('[data-testid="account-menu"]')) return true;
            if (location.pathname === '/login' && document.getElementById('login-email')) {
              await new Promise((r) => setTimeout(r, 500));
              return location.pathname === '/login' && !!document.getElementById('login-email');
            }
            return false;
          })()`,
          15000,
        );
        // The sign-in page turns a signed-in visitor away, so the page is signed out first; signOut returns at once when
        // it is already signed out. 'none' leaves it there, for the sections that sign themselves in.
        await signOut(page);
        // Confirm the sign-out took: a signed-in app moves away from /login, so the form being there is what says the
        // visitor is signed out. If the app moved away, sign out once more through the account menu and check again.
        await page.goto(page.base + '/login');
        await page.waitFor(`!!document.getElementById('login-email') || !!document.querySelector('[data-testid="account-menu"]')`, 15000);
        if (!(await page.evaluate(`location.pathname === '/login' && !!document.getElementById('login-email')`))) {
          await signOut(page);
          await page.goto(page.base + '/login');
          await page.waitFor(`!!document.getElementById('login-email') || !!document.querySelector('[data-testid="account-menu"]')`, 15000);
          if (!(await page.evaluate(`location.pathname === '/login' && !!document.getElementById('login-email')`))) {
            throw new Error('recovery could not sign out');
          }
        }
        if (as !== 'none') await signIn(page, { owner: OWNER, member: MEMBER, admin: ADMIN }[as]);
      },
    });
    // section wraps one section call. The listeners the section leaves behind are removed from the page's own
    // bookkeeping before the failure is recorded: a snapshot taken before the section names what it added, and the
    // listeners page.start added stay. A section that ends well removes its own listeners, as it must today.
    // SELFCLOUD_E2E_MEMORY_GC sets the gc rounds per target after each section: unset (or any other value) is three, 1 is
    // one, and 0 turns the gc off. One round left 10-11 documents after w2 and mp1 where three leave 2-3 (a detached
    // document can need more than one), and the extra rounds cost about nothing: measured over w2,q4,mp1,r7, one round
    // took 0.87 s in all and three 0.96-1.11 s (largest 0.44 s), so about 20-25 s for the 85 sections of a full run,
    // about 1% of a 35-minute run.
    const memoryGcRounds = { 0: 0, 1: 1 }[process.env.SELFCLOUD_E2E_MEMORY_GC] ?? 3;
    // The main page's target id is the last part of its socket address (/devtools/page/<id>).
    const mainTargetId = page.ws.url.split('/').pop();
    const section = async (name, fn, opts = {}) => {
      const before = new Map([...page.listeners].map(([m, fns]) => [m, [...fns]]));
      try {
        return await runner.section(
          name,
          async () => {
            try {
              return await fn();
            } catch (err) {
              for (const [method, fns] of page.listeners) {
                const keep = before.get(method) ?? [];
                page.listeners.set(method, fns.filter((f) => keep.includes(f)));
              }
              throw err;
            }
          },
          opts,
        );
      } finally {
        // The first line is read before any forced gc: the garbage the section made (with the gc off, also what the
        // sections before it left).
        console.log(await memoryLine(page, name, { browserPid: browser?.pid }));
        // Then one line for each page, frame and worker of the browser, each after its own forced gc, in every run (gates
        // and CI too). The run polls its page every 100 ms, so the page gets no idle-time gc, and the app's render
        // garbage piles up to 1-2 GB between sections; a forced gc here may reduce that memory pressure. It is the
        // harness's own step and changes nothing in the product. The collected figures also tell what a section left
        // behind, in which target, apart from garbage, and the main page's are checked against memoryWarning's limits.
        for (const line of await targetLines(name, { browserWsUrl, mainTargetId, gcRounds: memoryGcRounds })) console.log(line);
      }
    };

    // Sign in as the owner, at desktop width.
    await signIn(page, OWNER);
    const who = await accountName(page);
    check(who.includes(OWNER.name), `the shell shows the signed-in name (${who.trim()})`);
    // The configured name is in the browser tab. With no logo file, the sidebar's top shows the SelfCloud wordmark, labelled with
    // the configured name, and not the name as text (decision 126); the top bar draws no brand name (decision 69).
    const tabTitle = await page.evaluate(`document.title`);
    check(tabTitle.includes(BRAND.name), 'the browser tab carries the configured brand name');
    const siderBrand = await page.evaluate(`(() => { const img = document.querySelector('[data-testid="sidebar-brand"] img'); return { src: img?.getAttribute('src') ?? '', alt: img?.getAttribute('alt') ?? '', text: document.querySelector('[data-testid="sidebar-brand"]')?.textContent ?? '' }; })()`);
    check(siderBrand.src === '/brand/wordmark.svg' && siderBrand.alt === BRAND.name && siderBrand.text === '', `the sidebar's top shows the wordmark labelled with the configured name (decision 126; ${JSON.stringify(siderBrand)})`);
    const barNames = await page.evaluate(`document.querySelector('header')?.textContent ?? ''`);
    check(!barNames.includes(BRAND.name), 'the top bar draws no brand name');
    const sider = await page.evaluate(`getComputedStyle(document.querySelector('.ant-layout-sider')).backgroundColor`);
    check(sider === 'rgb(15, 118, 110)', `the accent is the configured colour (${sider})`);
    // The shell's menu is antd items, not links: the owner's Manage section is its Overview entry and its people entry.
    const ownerItems = await menuTexts(page);
    check(ownerItems.includes('Overview') && ownerItems.includes('People'), 'an owner sees the Manage link');
    check(!ownerItems.includes('Tenants') && !ownerItems.includes('Admins'), 'an owner sees no Admin link: an owner is not an installation admin');
    const items = await menuTexts(page);
    check(items.includes('People'), 'an owner sees the owner pages in the menu');
    check(!items.includes('Tenants'), 'an owner sees no Tenants page: an owner is not an installation admin');

    // Hebrew: the page turns right to left, the navigation is translated, and the choice goes to the account.
    await clickOn(page, '[data-testid="language"]');
    await clickText(page, '.ant-dropdown-menu-item', 'עברית');
    await page.waitFor(`document.documentElement.dir === 'rtl' && document.documentElement.lang === 'he'`);
    check(true, 'Hebrew sets lang="he" and dir="rtl"');
    // My files is the first row of the folder tree in the sidebar (slice d1), and the menu holds the other pages.
    await page.waitFor(`[...document.querySelectorAll('[data-testid="folder-tree"] .tree-row bdi')].some((i) => i.textContent.includes('הקבצים שלי'))`);
    check(true, 'the navigation is translated into Hebrew');
    // The browser's saved choice is cleared first, so the reload can only learn Hebrew from the account.
    await page.evaluate(`localStorage.clear(), true`);
    await page.send('Page.reload');
    await page.waitFor(`document.documentElement.dir === 'rtl' && !!document.querySelector('[data-testid="account-menu"]')`, 15000);
    check(true, 'the Hebrew choice is kept after a reload, from the account');
    await clickOn(page, '[data-testid="language"]');
    await clickText(page, '.ant-dropdown-menu-item', 'English');
    await page.waitFor(`document.documentElement.dir === 'ltr'`);

    // Theme: dark paints the dark page and sets the attribute.
    await setTheme(page, 'Dark');
    await page.waitFor(`document.documentElement.dataset.theme === 'dark'`);
    const bg = await page.evaluate(`getComputedStyle(document.querySelector('.ant-layout')).backgroundColor`);
    check(bg === 'rgb(7, 21, 49)', `dark theme applies its background (${bg})`);
    await setTheme(page, 'Light');
    await page.waitFor(`document.documentElement.dataset.theme === 'light'`);
    check(true, 'the theme switch changes the page and the attribute');

    // Phone width: no horizontal scroll, and the sidebar opens as a drawer.
    await page.send('Emulation.setDeviceMetricsOverride', { width: 375, height: 812, deviceScaleFactor: 1, mobile: true });
    await page.waitFor(`!!document.querySelector('[data-testid="nav-open"]')`, 10000);
    const overflow = await page.evaluate(`document.documentElement.scrollWidth - document.documentElement.clientWidth`);
    check(overflow <= 0, `no horizontal scroll at 375px (overflow ${overflow}px)`);
    await clickOn(page, '[data-testid="nav-open"]');
    await page.waitFor(`!!document.querySelector('.ant-drawer-open [role="menuitem"]')`);
    check(true, 'at phone width the sidebar opens as a drawer');
    await clickOn(page, '.ant-drawer-close');
    // Every style element carries the page's nonce: the check that catches an unnonced style in any state.
    const unnonced = await page.evaluate(`[...document.querySelectorAll('style')].filter((s) => !s.nonce).length`);
    check(unnonced === 0, `every style element carries the page's nonce (${unnonced} without)`);
    await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });

    await signOut(page);
    check(true, 'sign out returns to the sign-in page');

    // A member sees no admin pages; a page not built yet shows its placeholder inside the shell.
    await signIn(page, MEMBER);
    const memberItems = await menuTexts(page);
    check(!memberItems.some((t) => t === 'Tenants' || t === 'Admins'), 'a member sees no admin pages');
    check(!memberItems.includes('Overview') && !memberItems.some((t) => t === 'Tenants' || t === 'Admins'), 'a member sees no Admin link');
    // SELFCLOUD_E2E_ONLY=fb (the file browser's checks, the New menu's read-only reason among them), media, w1, w2, sd1, x2, mp1, mp3, mp7, pf3m, mp6b, mp2b, tr2, wp1, cast2b, pk1, q4, im2b, r7, r7b, sel3i, d1, d2, i1, l1, vr1, l4, l6, d3, x3, x4, x6, ks, ks1, fu3a, fu3b, wn1, st, ce1, sb, zr1e, pwa, ip1, sec2, eb4, eb2a, eb2b, ps1, apw1, admin, tl1, se3, an2, cli4, pb1, xs, pf3t or myfiles runs that slice's checks alone, to work on them quickly; a full run never sets it.
    // SELFCLOUD_E2E_STOP_FIRST=1 stops the run at the first failed section, as it did before decision 190, for a
    // builder's quick local run; the default records the failure, recovers the page and runs the rest, and the end of
    // the run names every failed section at once (the run still fails).
    // SELFCLOUD_E2E_FAKE_FAIL=<section> makes that one section fail before its checks run: it is how the gate machinery
    // is tested without a broken build.
    const only = process.env.SELFCLOUD_E2E_ONLY;
    // SELFCLOUD_E2E_ONLY takes one section or a comma list (d2,d3); the sections run in the order of the run.
    const onlySet = only ? new Set(only.split(',').map((x) => x.trim()).filter(Boolean)) : null;
    // fb runs the file browser's checks alone (the section that owns the read-only New menu, decision 95); a full run runs them in order.
    if (!only || onlySet.has('fb')) await section('fb', () => fileBrowserChecks(page, { base, dir, teamA, teamB }), { as: 'member' });
    // fbx runs the dropped-connection and resume checks alone (fileBrowserExtraChecks), so a subset can leave the same uploads a full run does.
    if (!only || onlySet.has('fbx')) await section('fbx', () => fileBrowserExtraChecks(page, { dir, teamA }), { as: 'member' });
    if (!only) {
      await section('s4a', () => s4a.s4aChecks(h, { page, base, accountKey, teamA, dir }), { as: 'member' });
      await section('sort', () => sortChecks(h, { page, base, accountKey, teamA }), { as: 'member' });
    }
    if (!only || onlySet.has('s4b')) await section('s4b', () => s4b.s4bChecks(h, { page, base, accountKey, teamA, dir, fake, refused: s4bRefused }), { as: 'member' });
    if (!only || onlySet.has('x2')) await section('x2', () => x2Checks(h, { page, base, accountKey, accountID, memberID, dir }), { as: 'member' });
    if (!only || onlySet.has('media')) await section('media', () => mediaChecks(h, { page, base, accountKey, teamA }), { as: 'member', timeLimitMs: 20 * 60 * 1000 });
    // Slice pf3t: a thumbnail seen once is not asked of the server again on the way back to a folder.
    if (!only || onlySet.has('pf3t')) await section('pf3t', () => pf3tChecks(h, { page, base, accountKey, teamA }), { as: 'member' });
    if (!only || onlySet.has('w1')) await section('w1', async () => w1Checks(h, { page, base, accountKey, teamA, teamB, dir, browserBinary: await findBrowser() }), { as: 'member' });
    if (!only || onlySet.has('w2')) await section('w2', () => w2Checks(h, { page, base, accountKey, accountID, memberID, teamA, teamB, dir }), { as: 'member' });
    if (!only || onlySet.has('sd1')) await section('sd1', () => sd1Checks(h, { page, base, accountKey, teamA, teamB }), { as: 'member' });
    // Slice mp1 (decision 186): the Media page hosts the running session, the same element moving to its stage. It runs
    // on the shared page after x2, and ends signed in as the member, as x2 does.
    if (!only || onlySet.has('mp1')) await section('mp1', () => mp1Checks(h, { page, base, accountKey, accountID }), { as: 'member' });
    // Slice mu3a: the Music tab's Songs, Artists, Albums and Genres views. It runs on the shared page after mp1, and
    // ends signed in as the member, as mp1 does.
    if (!only || onlySet.has('mu3')) await section('mu3', () => mu3Checks(h, { page, base, accountKey, accountID }), { as: 'member' });
    // Slice mtv2: the Videos tab's All, Movies and TV shows views. It runs on the shared page after mu3, and ends signed in as
    // the member, as mu3 does.
    if (!only || onlySet.has('mtv')) await section('mtv', () => mtvChecks(h, { page, base, accountKey, accountID }), { as: 'member' });
    // Slice mp3: the Media page's Playlists tab, the saved playlists and the automatic Continue watching. It runs on the
    // shared page after mp1, and ends signed in as the member, as mp1 does.
    if (!only || onlySet.has('mp3')) await section('mp3', () => mp3Checks(h, { page, base }), { as: 'member' });
    if (!only || onlySet.has('mp7')) await section('mp7', () => mp7Checks(h, { page, base, accountKey, accountID }), { as: 'member' });
    // Slice pf3m: a song played again reuses its link (no POST .../links, no whole body again). It runs on the shared page after
    // mp7, and ends signed in as the member, as mp7 does.
    if (!only || onlySet.has('pf3m')) await section('pf3m', () => pf3mChecks(h, { page, base, accountKey, accountID }), { as: 'member' });
    // Slice mp6b (decision 226): bookmarks in the media player. It runs on the shared page after mp7, and ends signed in as
    // the member, as mp7 does.
    if (!only || onlySet.has('mp6b')) await section('mp6b', () => mp6bChecks(h, { page, base, accountKey, accountID }), { as: 'member' });
    // Slice mp2b (decision 229): choosing a subtitle file from the drive in the player's Subtitles menu. It runs on the
    // shared page after mp6b, and ends signed in as the member, as mp6b does.
    if (!only || onlySet.has('mp2b')) await section('mp2b', () => mp2bChecks(h, { page, base }), { as: 'member' });
    if (!only || onlySet.has('tr2')) await section('tr2', () => tr2Checks(h, { page, base }), { as: 'member', timeLimitMs: 3 * 60 * 1000 });
    // Slice wp1 (decision 269): a video the browser cannot play plays in the sandboxed decoder frame, with committed
    // fixtures. It turns the admin switch off and on again, and ends signed in as the member, as tr2 does.
    if (!only || onlySet.has('wp1')) await section('wp1', () => wp1Checks(h, { page, base, accountKey, adminKey, teamA }), { as: 'member', timeLimitMs: 5 * 60 * 1000 });
    // Slice cast2b (decision 283): Chromecast in an opaque sandboxed frame. It turns media.chromecast on and leaves it off, and
    // ends signed in as the member, as wp1 does.
    if (!only || onlySet.has('cast2b')) await section('cast2b', () => cast2bChecks(h, { page, base, accountKey, adminKey, teamA }), { as: 'member', timeLimitMs: 3 * 60 * 1000 });
    // Slice pk1: the Playlists tab's New playlist and Add files, the file picker on My files. It runs on the shared page
    // after mp7, and ends signed in as the member, as mp7 does.
    if (!only || onlySet.has('pk1')) await section('pk1', () => pk1Checks(h, { page, base }), { as: 'member' });
    if (!only || onlySet.has('q4')) await section('q4', () => q4Checks(h, { page, base, accountKey, teamA }), { as: 'member' });
    // Slice im2b (decision 98): an import that ends tells the member who started it. It runs before r7, whose comment mails
    // would use the member's one notification mail of the hour.
    if (!only || onlySet.has('im2b')) await section('im2b', () => im2bChecks(h, { page, base, accountKey, accountID, memberID, MEMBER, sink }), { as: 'member' });
    if (!only || onlySet.has('r7')) await section('r7', () => r7Checks(h, { page, base, accountKey, accountID, memberID, teamA, dir }), { as: 'member' });
    if (!only || onlySet.has('r7b')) await section('r7b', () => r7bChecks(h, { page, base, accountKey, accountID, memberID, teamA, dir }), { as: 'member' });
    if (!only || onlySet.has('d1')) await section('d1', () => d1Checks(h, { page, base, accountKey, teamA }), { as: 'member' });
    // Slice sb: the sidebar's tree rows have the menu row's metrics (decision 81). It runs on the shared page, after d1.
    if (!only || onlySet.has('sb')) await section('sb', () => sbChecks(h, { page, base, accountKey, teamA, accountID, memberID }), { as: 'member' });
    if (!only || onlySet.has('sr1')) await section('sr1', () => sr1Checks(h, { page, base, accountKey, teamA }), { as: 'member' });
    // Slice zr1: a demoted maker's zip link shows the no-download refusal (decision 117). It runs on the shared page.
    if (!only || onlySet.has('zr1e')) await section('zr1e', async () => {
      // In long runs the page reaches zr1e holding about a gigabyte of uncollected garbage, and on one test machine the
      // service worker that zr1e's sign-in starts died of a V8 out-of-memory error in that same renderer process, taking the
      // page with it. So the collection is forced here: if zr1e still crashes, the garbage is ruled out.
      console.log(await memoryLine(page, 'the sections before zr1e', { browserPid: browser?.pid, gc: true }));
      return zr1eChecks(h, { page, base, accountKey, accountID, memberID, dir });
    }, { as: 'member' });
    if (!only || onlySet.has('fu7')) await section('fu7', () => fu7Checks(h, { page, base, accountKey, teamA, accountID, memberID }), { as: 'member' });
    // Decision 140: a folder more than 64 levels down keeps its trail, marked with "…" (SELFCLOUD_E2E_ONLY=an2).
    if (!only || onlySet.has('an2')) await section('an2', () => an2Checks(h, { page, base, accountKey, teamA }), { as: 'member' });
    if (!only || onlySet.has('d2')) await section('d2', () => d2Checks(h, { page, base, accountKey, teamA, teamB, dir, accountID, memberID }), { as: 'member' });
    if (!only || onlySet.has('i1')) await section('i1', () => i1Checks(h, { page, base, accountKey, teamA, dir }), { as: 'member' });
    // The list's checks need a mouse's hover, which a headless browser has only from its launch (see launchBrowser), and an earlier
    // section's touch emulation resets it. So l1 runs in its own browser, launched with a mouse, signed in as the member the shared page is signed in as before the sections (an editor), with the same
    // content-policy listening as the shared page; its errors count in this run.
    if (!only || onlySet.has('l1')) await section('l1', async () => {
      const l1Launch = await launchBrowser(await findBrowser(), join(dir, 'l1-profile'), { mouse: true });
      l1Browser = l1Launch.proc;
      const l1Page = new Page(l1Launch.wsUrl);
      l1Page.base = base;
      try {
        await l1Page.start(EXPECTED);
        await l1Page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
        await signIn(l1Page, MEMBER);
        await l1Checks(h, { page: l1Page, base, accountKey, teamA, dir });
        check(l1Page.errors.length === 0, `the list's browser has no console errors or policy violations (${l1Page.errors.join(' | ') || 'none'})`);
        const l1Foreign = l1Page.requests.filter((u) => !u.startsWith(base + '/') && u !== base && !u.startsWith('data:') && !u.startsWith('blob:' + base + '/'));
        check(l1Foreign.length === 0, `the list's browser made no request to another origin (${l1Foreign.length} foreign)`);
      } finally {
        l1Page.close();
        killBrowser(l1Browser);
        l1Browser = null;
      }
    }, { as: 'member' });
    // Slice vr1 (decision 183): above 150 loaded rows the list draws only the rows near the screen. Its own browser with a
    // mouse, signed in as the member.
    if (!only || onlySet.has('vr1')) await section('vr1', async () => {
      const vr1Launch = await launchBrowser(await findBrowser(), join(dir, 'vr1-profile'), { mouse: true });
      const vr1Page = new Page(vr1Launch.wsUrl);
      vr1Page.base = base;
      try {
        await vr1Page.start(EXPECTED);
        await vr1Page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
        await signIn(vr1Page, MEMBER);
        await vr1Checks(h, { page: vr1Page, base, accountKey, teamA });
        check(vr1Page.errors.length === 0, `the windowed list's browser has no console errors or policy violations (${vr1Page.errors.join(' | ') || 'none'})`);
        const vr1Foreign = vr1Page.requests.filter((u) => !u.startsWith(base + '/') && u !== base && !u.startsWith('data:') && !u.startsWith('blob:' + base + '/'));
        check(vr1Foreign.length === 0, `the windowed list's browser made no request to another origin (${vr1Foreign.length} foreign)`);
      } finally {
        vr1Page.close();
        killBrowser(vr1Launch.proc);
      }
    }, { as: 'member' });
    // Slice fu5 (decision 85, the hover fault): the list's rows do not move on hover. Its own browser with a mouse, signed in as the member.
    if (!only || onlySet.has('fu5')) await section('fu5', async () => {
      const fu5Launch = await launchBrowser(await findBrowser(), join(dir, 'fu5-profile'), { mouse: true });
      const fu5Page = new Page(fu5Launch.wsUrl);
      fu5Page.base = base;
      try {
        await fu5Page.start(EXPECTED);
        await fu5Page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
        await signIn(fu5Page, MEMBER);
        await fu5Checks(h, { page: fu5Page, base, accountKey, teamA });
        check(fu5Page.errors.length === 0, `the hover check's browser has no console errors or policy violations (${fu5Page.errors.join(' | ') || 'none'})`);
      } finally {
        fu5Page.close();
        killBrowser(fu5Launch.proc);
      }
    }, { as: 'member' });
    // Slice sel3i: an idle row's type icon is visible with a mouse, only the empty circle is hidden. Own mouse browser, signed in as the member.
    if (!only || onlySet.has('sel3i')) await section('sel3i', async () => {
      const sel3iLaunch = await launchBrowser(await findBrowser(), join(dir, 'sel3i-profile'), { mouse: true });
      const sel3iPage = new Page(sel3iLaunch.wsUrl);
      sel3iPage.base = base;
      try {
        await sel3iPage.start(EXPECTED);
        await sel3iPage.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
        await signIn(sel3iPage, MEMBER);
        await sel3iChecks(h, { page: sel3iPage, base, accountKey, teamA });
        check(sel3iPage.errors.length === 0, `the idle-icon check's browser has no console errors or policy violations (${sel3iPage.errors.join(' | ') || 'none'})`);
      } finally {
        sel3iPage.close();
        killBrowser(sel3iLaunch.proc);
      }
    }, { as: 'member' });
    // Slice ic2 runs in its own browser with a mouse too (the tooltips open on hover), signed in as the owner for the trash.
    if (!only || onlySet.has('ic2')) await section('ic2', async () => {
      const ic2Launch = await launchBrowser(await findBrowser(), join(dir, 'ic2-profile'), { mouse: true });
      ic2Browser = ic2Launch.proc;
      const ic2Page = new Page(ic2Launch.wsUrl);
      ic2Page.base = base;
      try {
        await ic2Page.start(EXPECTED);
        await ic2Page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
        await ic2Checks(h, { page: ic2Page, base, accountKey, teamA, dir, signIn: (p, who) => signIn(p, who), OWNER });
        check(ic2Page.errors.length === 0, `the icon browser has no console errors or policy violations (${ic2Page.errors.join(' | ') || 'none'})`);
      } finally {
        ic2Page.close();
        killBrowser(ic2Browser);
        ic2Browser = null;
      }
    }, { as: 'member' });
    // l4 (decision 73): the editor from the member's menu, in the member's own browser, then the owner's break of the lock in the
    // owner's browser. The owner signs in on the shared page, and the run signs the member back in afterwards.
    if (!only || onlySet.has('l4')) {
      await section('l4', () => l4Checks(h, { page, base, accountKey, teamA, teamB, fake, dir, ownerPage: page, signInAs: async (p) => { await signOut(p); await signIn(p, OWNER); } }), { as: 'owner' });
      await signOut(page);
      await signIn(page, MEMBER);
    }
    // l6 (decision 91): New -> Document in a team folder makes a blank file and opens it in the editor, in this tab. The member
    // is an editor on Team A, so a new file there is allowed.
    if (!only || onlySet.has('l6')) await section('l6', () => l6Checks(h, { page, base, accountKey, teamA, fake }), { as: 'member' });
    // The sign-in box's checks (ks) run in their own browser with their own profile, so the first sign-in there is a fresh browser's.
    if (!only || onlySet.has('ks')) await section('ks', async () => {
      const ksLaunch = await launchBrowser(await findBrowser(), join(dir, 'ks-profile'));
      ksBrowser = ksLaunch.proc;
      const ksPage = new Page(ksLaunch.wsUrl);
      ksPage.base = base;
      try {
        await ksPage.start(EXPECTED);
        await ksChecks(h, { page: ksPage, base, MEMBER });
        check(ksPage.errors.length === 0, `the sign-in box's browser has no console errors or policy violations (${ksPage.errors.join(' | ') || 'none'})`);
      } finally {
        ksPage.close();
        killBrowser(ksBrowser);
        ksBrowser = null;
      }
    }, { as: 'member' });
    // The web follow-ups of fu3a (decision 76): the invitation dialog's focus, in its own browser.
    if (!only || onlySet.has('fu3a')) await section('fu3a', async () => {
      const fuLaunch = await launchBrowser(await findBrowser(), join(dir, 'fu3a-profile'));
      const fuPage = new Page(fuLaunch.wsUrl);
      fuPage.base = base;
      try {
        await fuPage.start(EXPECTED);
        await fu3aChecks(h, { page: fuPage, base, OWNER });
        check(fuPage.errors.length === 0, `the fu3a browser has no console errors or policy violations (${fuPage.errors.join(' | ') || 'none'})`);
      } finally {
        fuPage.close();
        killBrowser(fuLaunch.proc);
      }
    }, { as: 'member' });
    // Slice fu3b (decision 77): the list's first frames and place changes, sampled frame by frame in its own browser.
    if (!only || onlySet.has('fu3b')) await section('fu3b', async () => fu3bChecks(h, { base, accountKey, teamA, dir, browserBinary: await findBrowser(), MEMBER }), { as: 'member' });
    // Slice wn1 (decision 253): the web upload drops the invisible characters the server refuses from local names, says so
    // in the tray, and refuses a name that is not valid once they are gone.
    if (!only || onlySet.has('wn1')) await section('wn1', () => wn1Checks(h, { page, base, accountKey, teamA, dir, shots: process.env.SELFCLOUD_E2E_SHOTS || null }), { as: 'member' });
    // Slice oe1 (decision 102): a finger opens an office file in the same tab, full page, and Close goes back.
    if (!only || onlySet.has('oe1')) await section('oe1', async () => oe1Checks(h, { base, accountKey, teamA, dir, browserBinary: await findBrowser(), MEMBER, EXPECTED, signIn, navigateTo }), { as: 'member' });
    // Slice nt2 (decision 108): the template gallery at a phone's width, a reload, a tap on a built-in and the file it makes.
    // Slice nt2 (decision 108): the New menu at a desktop width, Blank opens its file, and the chord Alt+C then F makes a folder.
    if (!only || onlySet.has('nt2menu')) await section('nt2menu', async () => nt2MenuChecks(h, { base, accountKey, teamA, dir, browserBinary: await findBrowser(), MEMBER, EXPECTED, signIn, navigateTo, fake }), { as: 'member' });
    if (!only || onlySet.has('nt2gallery')) await section('nt2gallery', async () => nt2GalleryChecks(h, { base, accountKey, teamA, dir, browserBinary: await findBrowser(), MEMBER, EXPECTED, signIn, navigateTo }), { as: 'member' });
    // Slice ks1 (decision 174): the shell's global keys and the keyboard shortcuts list, in its own browser with a mouse.
    if (!only || onlySet.has('ks1')) await section('ks1', async () => ks1Checks(h, { base, accountKey, teamA, dir, browserBinary: await findBrowser(), MEMBER, EXPECTED, signIn, navigateTo }), { as: 'member' });
    // The Storage page (slice st, decision 79): the member's My files, read in light, dark, Hebrew and at phone width.
    // The page is signed in as the member here (the sections above sign the member in last).
    if (!only || onlySet.has('st')) await section('st', () => stChecks(h, { page, base, accountKey, accountID, memberID, MEMBER, dir }), { as: 'member' });
    // Slice cli4 (decision 125): a terminal's device sign-in is approved on /cli-approve, listed on Signed-in devices, and signed out.
    if (!only || onlySet.has('cli4')) await section('cli4', () => cli4Checks(h, { page, base, MEMBER }), { as: 'member' });
    // Slice em1 (decision 111): the empty states are antd's Empty. The member's empty pages and one compact case.
    if (!only || onlySet.has('em1')) await section('em1', () => em1Checks(h, { page, base, accountKey, accountID, MEMBER, dir }), { as: 'member' });
    // The read-only code viewer (slice ce1, decision 115): the member's own files, in light, dark, Hebrew and at 375 px.
    if (!only || onlySet.has('ce1')) await section('ce1', () => ce1Checks(h, { page, base, accountKey, MEMBER, teamB, locked: ce1Locked }), { as: 'member' });
    // The code editor and its save (slice ce2b-1, decision 124): the pencil, the editor page, Ctrl+S, the conflict and Hebrew.
    if (!only || onlySet.has('ce2b-1')) await section('ce2b-1', () => ce2b1Checks(h, { page, base, accountKey, teamB, stale: ce2b1Stale }), { as: 'member' });
    if (!only || onlySet.has('ce2b-2')) await section('ce2b-2', () => ce2b2Checks(h, { page, base, accountKey, stale: ce2b2Stale, taken: ce2b2Taken }), { as: 'member' });
    if (!only || onlySet.has('ce3')) await section('ce3', () => ce3Checks(h, { page, base, accountKey, ended: ce3Ended }), { as: 'member' });
    // The editor takes a file's version from the node's answer when a proxy drops the content's ETag (slice et1, decision 135).
    if (!only || onlySet.has('et1')) await section('et1', () => et1Checks(h, { page, base, accountKey }), { as: 'member' });
    if (!only || onlySet.has('sof1')) await section('sof1', () => sof1Checks(h, { page, base, MEMBER }), { as: 'member' });
    if (!only || onlySet.has('bk1')) await section('bk1', () => bk1Checks(h, { page, base, accountKey }), { as: 'member' });
    if (!only || onlySet.has('bk2')) await section('bk2', () => bk2Checks(h, { page, base, accountKey, teamA, signIn, signOut, MEMBER, OWNER }), { as: 'member' });
    if (!only || onlySet.has('d3')) await section('d3', () => d3Checks(h, { page, ADMIN, MEMBER }), { as: 'member' });
    if (!only || onlySet.has('x3')) await section('x3', () => x3Checks(h, { page, base, accountKey, accountID, memberID, adminKey, admin: ADMIN }), { as: 'member' });
    // x4 signs the page out at its end; x6 signs the member in itself.
    if (!only || onlySet.has('x4')) await section('x4', () => x4Checks(h, { page, base, accountKey, accountID, memberID }), { as: 'none' });
    if (!only || onlySet.has('x6')) await section('x6', () => x6Checks(h, { page, base, accountKey, accountID, memberID }), { as: 'member' });
    if (!only || onlySet.has('pwa')) await section('pwa', () => pwaChecks(h, { page, base, brand: { name: BRAND.name, accentUpper: BRAND.accent.toUpperCase(), member: MEMBER }, check, wsUrl: launched.wsUrl }), { as: 'member' });
    // The share target (slice pwa2, decision 82): the manifest, the share post with and without the worker, and the page.
    // openProbe opens a tab in the shared browser for a cross-site probe. It shares the profile, so the service worker and the
    // member's sign-in are there, and its requests go to its own list, not the shared page's, which the end of the run checks
    // for same-origin.
    const openProbe = async () => {
      const tab = await openTab(page);
      try {
        tab.page.base = base;
        await tab.page.start(EXPECTED);
      } catch (err) {
        await tab.close();
        throw err;
      }
      return tab;
    };
    if (!only || onlySet.has('pwa2')) await section('pwa2', () => pwa2Checks(h, { page, base, check, MEMBER, openProbe }), { as: 'member' });
    if (!only || onlySet.has('off2')) await section('off2', () => off2Checks(h, { page, base, accountKey, accountID, memberID, adminKey }), { as: 'member' });
    // Slice off3a: the offline start page lists and plays the files kept on this device, with the network cut.
    if (!only || onlySet.has('off3a')) await section('off3a', () => off3aChecks(h, { page, base, accountKey, accountID, memberID, adminKey, wsUrl: launched.wsUrl }), { as: 'member' });
    // Slice off3b: the Offline place lists the kept file, plays it, and removes all of them.
    if (!only || onlySet.has('off3b')) await section('off3b', () => off3bChecks(h, { page, base, accountKey, accountID, memberID, adminKey }), { as: 'member' });
    // Slice ip1 (decision 179): the phone's install card, its dismissals and the offer it uses, in its own browser with a finger.
    if (!only || onlySet.has('ip1')) await section('ip1', async () => ip1Checks(h, { base, dir, browserBinary: await findBrowser(), MEMBER, EXPECTED, signIn, brandName: BRAND.name }), { as: 'member' });
    // The new-browser confirmation (sec2, decision 86): its own user, its own browser with its own profile. It comes after the
    // sections above, which hold no sign-ins for its user, and before the full run's own checks.
    if (!only || onlySet.has('sec2')) await section('sec2', async () => {
      const sec2Launch = await launchBrowser(await findBrowser(), join(dir, 'sec2-profile'));
      sec2Browser = sec2Launch.proc;
      const sec2Page = new Page(sec2Launch.wsUrl);
      sec2Page.base = base;
      try {
        await sec2Page.start(EXPECTED);
        await sec2Checks(h, { page: sec2Page, base, sink, accountID, accountKey });
        check(sec2Page.errors.length === 0, `the new browser's page has no console errors or policy violations (${sec2Page.errors.join(' | ') || 'none'})`);
      } finally {
        sec2Page.close();
        killBrowser(sec2Browser);
        sec2Browser = null;
      }
    }, { as: 'member' });
    // Slice eb4 (decision 204): the interface follows the installation's outside sign-in page. Its own browser, so the
    // shared page's same-origin check never sees the outside addresses; a local server plays them.
    if (!only || onlySet.has('eb4')) await section('eb4', async () => {
      const eb4Launch = await launchBrowser(await findBrowser(), join(dir, 'eb4-profile'));
      eb4Browser = eb4Launch.proc;
      const eb4Page = new Page(eb4Launch.wsUrl);
      eb4Page.base = base;
      try {
        await eb4Page.start(EXPECTED);
        await eb4Checks(h, { page: eb4Page, base, adminKey, accountID, accountKey, memberID, teamA });
        check(eb4Page.errors.length === 0, `the outside sign-in browser has no console errors or policy violations (${eb4Page.errors.join(' | ') || 'none'})`);
      } finally {
        eb4Page.close();
        killBrowser(eb4Browser);
        eb4Browser = null;
      }
    }, { as: 'member' });
    // Slice eb2a (decision 214): the drive inside a host application's frame keeps to the frame's rules. Its own
    // browser, so the shared page never sees the host's origin; a local server plays the host application.
    if (!only || onlySet.has('eb2a')) await section('eb2a', async () => {
      const eb2aLaunch = await launchBrowser(await findBrowser(), join(dir, 'eb2a-profile'));
      eb2aBrowser = eb2aLaunch.proc;
      const eb2aPage = new Page(eb2aLaunch.wsUrl);
      eb2aPage.base = base;
      try {
        await eb2aPage.start(EXPECTED);
        await eb2aChecks(h, { page: eb2aPage, base, accountID, accountKey, memberID, teamB });
        check(eb2aPage.errors.length === 0, `the frame browser has no console errors or policy violations (${eb2aPage.errors.join(' | ') || 'none'})`);
      } finally {
        eb2aPage.close();
        killBrowser(eb2aBrowser);
        eb2aBrowser = null;
      }
    }, { as: 'member' });
    // Slice ps1 (decision 219): the installation's page scripts. Its own browser, so the shared page's requests stay
    // same-origin; a local server on 127.0.0.1 serves the one script the admin lists through the settings API.
    if (!only || onlySet.has('ps1')) await section('ps1', async () => {
      const ps1Launch = await launchBrowser(await findBrowser(), join(dir, 'ps1-profile'));
      ps1Browser = ps1Launch.proc;
      const ps1Page = new Page(ps1Launch.wsUrl);
      ps1Page.base = base;
      try {
        await ps1Page.start(EXPECTED);
        await ps1Checks(h, { page: ps1Page, base, adminKey, MEMBER, ADMIN });
        check(ps1Page.errors.length === 0, `the page scripts browser has no console errors or policy violations (${ps1Page.errors.join(' | ') || 'none'})`);
      } finally {
        ps1Page.close();
        killBrowser(ps1Browser);
        ps1Browser = null;
      }
    }, { as: 'member' });
    // Slice apw1 (decision 236): the App passwords page and the drive mount's sign-in. Its own browser, as ps1 has, so the
    // member's session and the mount's Basic credential stay apart from the shared page.
    if (!only || onlySet.has('apw1')) await section('apw1', async () => {
      const apw1Launch = await launchBrowser(await findBrowser(), join(dir, 'apw1-profile'));
      apw1Browser = apw1Launch.proc;
      const apw1Page = new Page(apw1Launch.wsUrl);
      apw1Page.base = base;
      try {
        await apw1Page.start(EXPECTED);
        await apw1Page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
        await apw1Checks(h, { page: apw1Page, base, adminKey, MEMBER });
        check(apw1Page.errors.length === 0, `the app passwords browser has no console errors or policy violations (${apw1Page.errors.join(' | ') || 'none'})`);
      } finally {
        apw1Page.close();
        killBrowser(apw1Browser);
        apw1Browser = null;
      }
    }, { as: 'member' });
    // Slice myfiles: the member's star, open and recent checks, run alone (SELFCLOUD_E2E_ONLY=myfiles), signed in as the
    // member the run leaves the shared page as. The full run reaches the same checks below.
    if (only && onlySet.has('myfiles')) await section('myfiles', () => owner.myFilesChecks(page, h, { base, accountKey, memberID, ownerID, teamA }), { as: 'member' });
    // Slice im2 (decision 92): the archive import's web part, alone (SELFCLOUD_E2E_ONLY=im2), signed in as the member.
    if (only && onlySet.has('im2')) await section('im2', () => im2Checks(h, { page, base, accountID, accountKey, memberID, teamA, dir, MEMBER, OWNER, EXPECTED }), { as: 'member' });
    // Slice fu10 (decision 96): the sections that use the people field, run on their own (SELFCLOUD_E2E_ONLY=share, owner-group
    // or fu10). Each one signs in itself; the full run reaches the same checks in its own order below.
    if (only && onlySet.has('share')) await section('share', () => sharingChecks(page, { base, dir, accountID, accountKey, memberID, teamB, sink, check, OWNER, MEMBER, waitForMail }), { as: 'owner' });
    if (only && onlySet.has('owner-group')) {
      await signOut(page);
      await signIn(page, OWNER);
      await section('owner-group', () => owner.ownerChecks(page, h, { base, sink, waitForMail, INVITEE }), { as: 'owner' });
    }
    if (only && onlySet.has('fu10')) await section('fu10', () => peopleFocusChecks(page, { base, accountID, accountKey, MEMBER, OWNER, check }), { as: 'owner' });
    // The installation admin's checks (admin: the tenants list, a new tenant and its key) and slice tl1's tables, each on its
    // own as the admin (SELFCLOUD_E2E_ONLY=admin, tl1 or admin,tl1). The full run reaches both below, in its own order. Slice se3's
    // Settings page runs the same way (SELFCLOUD_E2E_ONLY=se3).
    if (only && (onlySet.has('admin') || onlySet.has('tl1') || onlySet.has('se3'))) {
      await signOut(page);
      await signIn(page, ADMIN);
      if (onlySet.has('admin')) await section('admin', () => owner.adminChecks(page, h, { base, adminKey, adminPassword: ADMIN.password, TENANT }), { as: 'admin' });
      if (onlySet.has('tl1')) await section('tl1', () => tl1Checks(h, { page, base, adminKey, accountID, accountKey }), { as: 'admin' });
      if (onlySet.has('se3')) await section('se3', () => se3Checks(h, { page, base, adminKey, ADMIN, refused: se3Refused }), { as: 'admin' });
    }
    // Slice tl3 (decision 122): the owner's tables, on their own as the owner (SELFCLOUD_E2E_ONLY=tl3). The full run reaches
    // them after the owner's management pages.
    if (only && onlySet.has('tl3')) {
      await signOut(page);
      await signIn(page, OWNER);
      await section('tl3', () => tl3Checks(h, { page, shots: process.env.SELFCLOUD_E2E_SHOTS || null }), { as: 'owner' });
    }
    // Slice tl5 (decision 138): the requests and the notifications are tables, checked as the owner (SELFCLOUD_E2E_ONLY=tl5).
    if (only && onlySet.has('tl5')) {
      await signOut(page);
      await signIn(page, OWNER);
      await section('tl5', () => tl5Checks(h, { page }), { as: 'owner' });
    }
    // Slice eb2b: the owner's embedding page, on its own as the owner (SELFCLOUD_E2E_ONLY=eb2b). The full run
    // reaches it among the owner's management pages.
    if (only && onlySet.has('eb2b')) {
      await signOut(page);
      await signIn(page, OWNER);
      await section('eb2b', () => eb2bChecks(h, { page, base, accountID, accountKey }), { as: 'owner' });
    }
    // Slice pb1 (decision 184): the share page's visitor listing and share layout, on their own (SELFCLOUD_E2E_ONLY=pb1).
    // linkChecks signs in itself; the full run reaches the same checks in the sharing part below.
    if (only && onlySet.has('pb1')) await section('pb1', () => linkChecks(page, { base, accountID, accountKey }, h), { as: 'member' });
    // Slice xs (decisions 187-189): sharing with people in other accounts, on its own (SELFCLOUD_E2E_ONLY=xs). It signs in
    // itself and leaves the shared page as the member. The full run reaches the same checks last, below.
    if (only && onlySet.has('xs')) await section('xs', () => xsChecks(h, { page, base, accountID, accountKey, adminKey, sink, waitForMail, dir }), { as: 'member' });
    if (only) {
      check(page.errors.length === 0, `no console errors or policy violations (${page.errors.join(' | ') || 'none'})`);
      if (runner.failures.length === 0) {
        console.log(`only ${only}: passed`);
        passed = true;
      }
      return;
    }
    // myFilesChecks answers the ids the owner's Shared with me checks need; if it failed, they fail too and are reported.
    const mine = await section('myfiles', () => owner.myFilesChecks(page, h, { base, accountKey, memberID, ownerID, teamA }), { as: 'member' });
    await section('share', () => sharingChecks(page, { base, dir, accountID, accountKey, memberID, teamB, sink, check, OWNER, MEMBER, waitForMail }), { as: 'owner' });

    // The owner's management pages, then the installation admin's, then a member who opens the owner's pages.
    await signOut(page);
    await signIn(page, OWNER);
    await section('owner-shared', () => owner.sharedWithOwnerChecks(page, h, mine), { as: 'owner' });
    await section('owner-group', () => owner.ownerChecks(page, h, { base, sink, waitForMail, INVITEE }), { as: 'owner' });
    await section('owner-p1', () => owner.p1OwnerChecks(page, h, { base, accountID, accountKey, memberID, MEMBER }), { as: 'owner' });
    await section('p3-owner', () => p3.p3OwnerChecks(page, h, { teamA, projectsID: p3ids.projectsID }), { as: 'owner' });
    await section('p4-owner', () => p4.p4OwnerChecks(page, h, { api, base, accountKey, teamA, reportID: p4ids.reportID }), { as: 'owner' });
    await section('tl3', () => tl3Checks(h, { page, shots: process.env.SELFCLOUD_E2E_SHOTS || null }), { as: 'owner' });
    await section('tl5', () => tl5Checks(h, { page }), { as: 'owner' });
    await section('eb2b', () => eb2bChecks(h, { page, base, accountID, accountKey }), { as: 'owner' });
    await signOut(page);
    await signIn(page, ADMIN);
    await section('admin', () => owner.adminChecks(page, h, { base, adminKey, adminPassword: ADMIN.password, TENANT }), { as: 'admin' });
    // Slice tl1: the admin's lists are tables. Checked on the admin's pages, while the admin is still signed in.
    await section('tl1', () => tl1Checks(h, { page, base, adminKey, accountID, accountKey }), { as: 'admin' });
    // Slice se3 (decision 143): the Settings page, on the admin's session.
    await section('se3', () => se3Checks(h, { page, base, adminKey, ADMIN, refused: se3Refused }), { as: 'admin' });
    await signOut(page);
    await signIn(page, MEMBER);
    await section('member-notfound', () => owner.memberNotFound(page, h), { as: 'member' });
    await section('owner-p1-member', () => owner.p1MemberChecks(page, h, { dir, writeFile, randomBytes, join }), { as: 'member' });
    await section('p3-member', () => p3.p3MemberChecks(page, h, { teamA, teamB, ...p3ids }), { as: 'member' });
    await section('p4-member', () => p4.p4MemberChecks(page, h, { teamA, teamB }), { as: 'member' });
    // The sign-in link's section ends signed out; the switch section ends as the owner it switched to.
    await section('signin-link', () => owner.signInLinkChecks(page, h, { base, accountID, accountKey, memberID, teamA, MEMBER }), { as: 'none' });
    await section('switch', () => owner.switchChecks(page, h, { base, accountID, accountKey, OWNER, MEMBER, signIn }), { as: 'owner' });
    await section('pb1', () => linkChecks(page, { base, accountID, accountKey }, h), { as: 'member' });
    // Last, through the API: a restricted label and a move between team spaces. No page sees the moved file.
    await section('p5', () => p5.p5Checks(h, { base, accountKey, memberID, accountID, teamA, teamB }), { as: 'member' });
    // Slice xs (decisions 187-189): sharing with people in other accounts. Last, so its second account and its removed
    // grants cannot meet the tenant, admin or member lists above; it leaves the shared page as the member.
    await section('xs', () => xsChecks(h, { page, base, accountID, accountKey, adminKey, sink, waitForMail, dir }), { as: 'member' });
    // Slice im2 (decision 92): the archive import's web part, last, after the sections whose account, teams or folders it
    // writes could change. It leaves the page as the member, light and at desktop width.
    await section('im2', () => im2Checks(h, { page, base, accountID, accountKey, memberID, teamA, dir, MEMBER, OWNER, EXPECTED }), { as: 'member' });

    // Policy: no console error and no content-policy violation (the nonce policy is enforced here),
    // and no request to another origin.
    check(page.errors.length === 0, `no console errors or policy violations (${page.errors.join(' | ') || 'none'})`);
    check(page.expectedAnswers.get('taken name')?.length === 1, 'exactly one upload met a taken name, and was asked about it');
    check(page.expectedAnswers.get('dead link')?.length === 4, 'the four dead links were refused once each: a signed-out open of a members\' link, a removed link, a deleted anyone link and a deleted drop link');
    check(page.expectedAnswers.get('password refused')?.length === 2, 'the password link was refused twice: asked for, then a wrong one');
    check(owner.switchPrompts() === 2, 'the two links for another user were each asked about, on a browser signed in as another');
    check(page.expectedAnswers.get('over the limit')?.length === 1, "the member's upload over its limit was refused once, by the server");
    check((page.expectedAnswers.get('node the caller cannot reach')?.length ?? 0) >= 2, 'the not-found views asked for access, and the browser logged their 404s');
    check(page.expectedAnswers.get('dropped connection')?.length >= 1, 'the connection the run dropped was refused while it was down, and counted');
    check(page.expectedAnswers.get('start-up probe')?.length >= 1, 'the start-up probe of an anonymous visitor was refused, and counted');
    check(page.expectedAnswers.get('used sign-in link')?.length === 1, 'the used sign-in link was refused once, on the second visit');
    // A blob: address is the page's own object (a thumbnail the page made from a same-origin answer), not a request elsewhere.
    // The browser's own PDF viewer is an extension inside the browser: a PDF in a frame loads its files from there, and nothing leaves the machine.
    const pdfViewer = 'chrome-extension://mhjfbmdgcfjbbpaeojofohoefgiehjai/';
    // The office editor is another server by design (decision 73): its page opens in a frame, posted to from this origin, and it
    // reaches this server back only through WOPISrc. Such a request is let through only when it names this server's WOPI address.
    const editorPage = (u) => {
      if (!u.startsWith(fake.origin + '/browser/')) return false;
      const src = new URL(u).searchParams.get('WOPISrc') ?? '';
      return src.startsWith(base + '/wopi/files/');
    };
    const foreign = page.requests.filter((u) => !u.startsWith(base + '/') && u !== base && !u.startsWith('data:') && !u.startsWith('blob:' + base + '/') && !u.startsWith(pdfViewer) && !editorPage(u));
    check(foreign.length === 0, `every request is same-origin (${foreign.length} foreign: ${foreign.join(' ')})`);
    console.log(`requests seen: ${page.requests.length}, all on ${base}`);
    if (runner.failures.length === 0) {
      console.log('e2e passed');
      passed = true;
    }
  } finally {
    // Every failed section is named at the end, in the order they failed (decision 190). The block is printed even when a
    // later check threw or a recovery ended the run, and the exit code says the run failed even when the checks after the
    // failed sections all passed.
    runner?.printSummary();
    if (runner?.exitCode) process.exitCode = runner.exitCode;
    // The page as the failure left it, kept for CI (diag.mjs). Only a failed run keeps it.
    if (!passed) await saveFailure(page, 'run');
    // A crash is explained with the browser's own memory figures, read before the browser is stopped and its cgroup goes.
    const crashed = Boolean(crashWatch?.crashes.length || page?.errors?.some((e) => e.includes('renderer crashed')));
    const crashMemory = crashed && browser ? await cgroupMemory(browser.pid) : '';
    sink.close();
    page?.close();
    killBrowser(browser);
    killBrowser(l1Browser);
    killBrowser(ic2Browser);
    killBrowser(ksBrowser);
    killBrowser(sec2Browser);
    killBrowser(eb4Browser);
    killBrowser(eb2aBrowser);
    killBrowser(ps1Browser);
    killBrowser(apw1Browser);
    server.kill();
    activeServer = null;
    await fake.close();
    await coversFake.close();
    crashWatch?.close();
    let crashReport = '';
    if (crashed) {
      const profile = join(dir, 'chrome-profile');
      const crashesDir = `${profile}.crashes`;
      const log = await readFile(`${profile}.stderr.log`, 'utf8').catch(() => '');
      const dumps = await listCrashDumps(crashesDir);
      const dumpLines = [`browser crash dumps: ${formatCrashDumps(dumps)}`];
      for (const dump of dumps.filter((entry) => entry.path.endsWith('.dmp'))) {
        // The keys a dump carries say which process died, what ran out of memory and on which page.
        let keys = '(unreadable)';
        if (dump.size !== null) {
          try {
            const found = readCrashKeys(await readFile(join(crashesDir, dump.path)));
            const text = Object.entries(found).map(([key, value]) => `${key}=${String(value).replace(/\s+/g, ' ')}`).join(' ');
            keys = text || '(no crash keys)';
          } catch {
            // the listing already names the file; its keys stay unreadable
          }
        }
        dumpLines.push(`  ${dump.path}: ${keys}`);
      }
      // A test machine sets SELFCLOUD_E2E_CRASH_DIR to a folder that outlives the run, because the run's folder is removed below.
      const crashFilesLine = await keepCrashFiles(profile, process.env.SELFCLOUD_E2E_CRASH_DIR);
      const processLines = crashWatch ? await crashWatch.processes() : [];
      const cgroupLine = processLines.find((line) => line.startsWith('cgroup pids:')) ?? 'cgroup pids: unreadable (?)';
      const processes = processLines.filter((line) => !line.startsWith('cgroup pids:'));
      crashReport = [
        `browser crashes: ${crashWatch?.crashes.join(' | ') || '(the browser reported none)'}`,
        `browser stderr, last 40 lines:\n${log.trimEnd().split('\n').slice(-40).join('\n')}`,
        ...dumpLines,
        crashFilesLine,
        `free disk where the profile lives: ${await statfs(dir).then((s) => `${((s.bavail * s.bsize) / 2 ** 30).toFixed(2)} GiB`).catch((e) => e.code)}`,
        `memory of the browser's cgroup and those above it: ${crashMemory}`,
        `target events, last 50:\n${crashWatch?.targetEvents.join('\n') || '(none)'}`,
        `processes:\n${processes.join('\n') || '(none)'}`,
        cgroupLine,
      ].join('\n');
    }
    if (process.env.SELFCLOUD_E2E_KEEP !== '1') {
      await new Promise((r) => setTimeout(r, 200));
      // Chrome can still be writing its profile after the kill (gates d3d and fu1b failed a passed run on ENOTEMPTY), so
      // the removal tries again for a few seconds.
      await rm(dir, { recursive: true, force: true, maxRetries: 20, retryDelay: 250 });
    }
    if (runner?.timedOut || !passed || results.some((r) => !r.ok)) {
      console.error(serverLog);
      if (page?.errors?.length) console.error(`browser errors: ${page.errors.join(' | ')}`);
      // A crashed process is explained here, while the run's folder is still there: the browser's own report, the last lines of
      // its stderr (a CHECK failure, a shared-memory or GPU fault) and the crash dumps it wrote.
      if (crashReport) console.error(crashReport);
    }
    // The abandoned section body can keep the event loop alive, so a timed-out run leaves here.
    if (runner?.timedOut) process.exit(1);
  }
}

function fatal(error, source) {
  console.error(`${source}: ${error?.stack ?? error}`);
  killAllBrowsers();
  activeServer?.kill();
  process.exit(1);
}

process.once('uncaughtException', (error) => fatal(error, 'uncaught exception'));
process.once('unhandledRejection', (reason) => fatal(reason, 'unhandled rejection'));

main().catch((err) => {
  console.error(err.message);
  killAllBrowsers();
  activeServer?.kill();
  process.exit(1);
});
