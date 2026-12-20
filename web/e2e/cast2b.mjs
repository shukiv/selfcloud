// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice cast2b (decision 283): Chromecast through Google's Cast sender, in an opaque sandboxed frame. While
// media.chromecast is off every /cast/ path is 404, the player makes no frame and the page asks Google for nothing. With
// it on, the frame's files answer with their own exact policy (a 304 too), the app page's policy is unchanged, and the
// player makes the frame, which asks for Google's loader. No device is used: the loader's request is answered here with
// an empty script, so nothing leaves this machine, and no cast is tried.
import { readFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';

const q = (value) => JSON.stringify(value);
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const media = fileURLToPath(new URL('./media/', import.meta.url));

async function until(page, expression, ms, label) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (await page.evaluate(`!!(${expression})`).catch(() => false)) return;
    await sleep(100);
  }
  throw new Error(`timed out waiting for ${label}`);
}

const FILES = ['/cast/frame.html', '/cast/frame.js', '/cast/frame.css'];
const LOADER = 'https://www.gstatic.com/cv/js/sender/v1/cast_sender.js?loadCastFramework=1';
const FRAME = 'iframe.media-cast';
const ROW = (name) => `[role="row"][aria-label=${q(name)}]`;
const viewerShown = `(() => { const v = document.querySelector('[data-testid="preview"]'); if (!v) return false; const w = v.querySelector('.ant-modal-wrap') ?? v; return getComputedStyle(w).display !== 'none'; })()`;
const controls = `!!document.querySelector('[data-testid="media-screen"] [data-testid="media-controls"]')`;

// framePolicy is the exact policy the frame's files carry (decision 283).
function framePolicy(base) {
  return "default-src 'none'; script-src 'self' https://www.gstatic.com/cv/js/sender/v1/ https://www.gstatic.com/cast/sdk/libs/sender/1.0/ " +
    "https://www.gstatic.com/eureka/clank/; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; " +
    `frame-ancestors ${new URL(base).origin}; sandbox allow-scripts allow-presentation`;
}

// appPolicy is the app page's policy with its nonce taken out, so two answers compare.
async function appPolicy(base) {
  const res = await fetch(`${base}/files`);
  const body = await res.text();
  const nonce = body.match(/nonce="([^"]+)"/)?.[1];
  if (!nonce) throw new Error('the app page has no nonce');
  return (res.headers.get('content-security-policy') ?? '').replaceAll(nonce, 'NONCE');
}

async function openVideo(page, url, name) {
  await page.goto(url);
  await page.evaluate(`localStorage.setItem('selfcloud.files', JSON.stringify({ view: 'list', sort: { key: 'name', dir: 'asc' } }))`);
  await page.goto(url);
  await until(page, `!!document.querySelector(${q(ROW(name))})`, 15000, `row ${name}`);
  await page.evaluate(`document.querySelector(${q(ROW(name))}).dispatchEvent(new MouseEvent('dblclick', { bubbles: true }))`);
  await until(page, viewerShown, 15000, `the viewer for ${name}`);
  await until(page, controls, 15000, 'the player controls');
}

async function closeViewer(page) {
  await page.evaluate(`document.querySelector('[data-testid="preview"] header button')?.click()`);
  await until(page, `!(${viewerShown})`, 10000, 'the viewer closes');
}

export async function cast2bChecks(h, { page, base, accountKey, adminKey, teamA }) {
  const { api, rawPut, check } = h;
  const setCast = (on) => api(base, 'PATCH', '/api/v1/settings', adminKey, { set: { 'media.chromecast': on } });
  const errorsBefore = page.errors.length;
  const loaderAsks = [];
  const documents = new Map();
  const children = new Set();
  // sendTo sends a call to a target this page's socket is attached to (flatten mode), and answers its result.
  const sendTo = (sessionId, method, params = {}) => {
    const id = page.nextId++;
    const answer = new Promise((resolve, reject) => page.pending.set(id, { resolve, reject }));
    page.ws.send(JSON.stringify({ id, method, params, sessionId }));
    return answer;
  };
  // The loader's request is answered here, so the frame never reaches Google; every other paused request goes on.
  const onPaused = (p, sessionId) => {
    const call = (method, params) => (sessionId ? sendTo(sessionId, method, params) : page.send(method, params));
    if (p.request.url.startsWith('https://www.gstatic.com/')) {
      loaderAsks.push(p.request.url);
      call('Fetch.fulfillRequest', {
        requestId: p.requestId, responseCode: 200,
        responseHeaders: [{ name: 'Content-Type', value: 'text/javascript' }],
        body: Buffer.from('/* cast2b e2e: no sender */').toString('base64'),
      }).catch(() => undefined);
    } else {
      call('Fetch.continueRequest', { requestId: p.requestId }).catch(() => undefined);
    }
  };
  // The opaque frame runs in a process of its own, so its requests are not the page's: the section attaches to it, answers
  // its requests there, and lets its console errors reach the run's error list. A paused child goes on at once.
  const onAttached = (p) => {
    children.add(p.sessionId);
    const sid = p.sessionId;
    const frame = p.targetInfo?.type === 'iframe';
    Promise.all(frame ? [
      sendTo(sid, 'Fetch.enable', { patterns: [{ urlPattern: 'https://www.gstatic.com/*', requestStage: 'Request' }] }),
      sendTo(sid, 'Log.enable'),
      sendTo(sid, 'Runtime.enable'),
    ] : []).catch(() => undefined).finally(() => sendTo(sid, 'Runtime.runIfWaitingForDebugger').catch(() => undefined));
  };
  // Paused requests are read off the socket, since the page's own listeners do not say which target an event came from.
  const onRaw = (event) => {
    const msg = JSON.parse(event.data);
    if (msg.method === 'Fetch.requestPaused') onPaused(msg.params, msg.sessionId);
  };
  const onResponse = (p) => {
    if (p.type === 'Document' && p.response.url.startsWith(`${base}/cast/`)) {
      documents.set(p.response.url.split('#')[0], { status: p.response.status, headers: p.response.headers });
    }
  };
  try {
    await setCast(false);
    // ---- off: no files, no frame, nothing from Google ----
    for (const path of FILES) {
      const res = await fetch(base + path);
      check(res.status === 404, `${path} answers 404 while media.chromecast is off (${res.status})`);
    }
    const policyOff = await appPolicy(base);
    const info = await (await fetch(`${base}/api/v1/info`)).json();
    check(!info.features?.includes('chromecast'), `/api/v1/info does not list chromecast while it is off (${info.features})`);

    await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: '/cast2b', parents: false }).catch(() => undefined);
    await rawPut(base, `/api/v1/folders/${teamA}/files?path=${encodeURIComponent('/cast2b/cast2b.webm')}`, accountKey,
      await readFile(`${media}clip.webm`), 'video/webm');
    const root = (await api(base, 'GET', `/api/v1/folders/${teamA}/children?path=%2F`, accountKey)).items;
    const url = `${base}/files/${teamA}/${root.find((n) => n.name === 'cast2b').id}`;
    const requestsBefore = page.requests.length;
    await openVideo(page, url, 'cast2b.webm');
    await sleep(500);
    check(!(await page.evaluate(`!!document.querySelector(${q(FRAME)})`)), 'the player makes no Chromecast frame while the switch is off');
    const google = page.requests.slice(requestsBefore).filter((u) => u.includes('gstatic.com') || u.includes('/cast/'));
    check(google.length === 0, `the page asks for no Google script and no /cast/ file while the switch is off (${google.join(' ') || 'none'})`);
    await closeViewer(page);

    // ---- on: the frame's own policy on every answer, the app page's unchanged ----
    await setCast(true);
    const policy = framePolicy(base);
    for (const path of FILES) {
      const first = await fetch(base + path);
      await first.arrayBuffer();
      const etag = first.headers.get('etag');
      const again = await fetch(base + path, { headers: { 'If-None-Match': etag ?? '' } });
      for (const [res, code] of [[first, 200], [again, 304]]) {
        const got = {
          status: res.status,
          csp: res.headers.get('content-security-policy'),
          nosniff: res.headers.get('x-content-type-options'),
          referrer: res.headers.get('referrer-policy'),
          cache: res.headers.get('cache-control'),
        };
        check(got.status === code && got.csp === policy && got.nosniff === 'nosniff' && got.referrer === 'no-referrer' && got.cache === 'no-store',
          `${path} answers ${code} with the frame's exact headers (${JSON.stringify(got)})`);
      }
    }
    const html = await (await fetch(`${base}/cast/frame.html`)).text();
    check(!html.includes('nonce'), 'the frame page carries no nonce');
    check((await appPolicy(base)) === policyOff, 'the app page policy is byte-for-byte the same with media.chromecast on');

    // ---- on: the player makes the frame, and the frame asks for Google's loader ----
    page.on('Network.responseReceived', onResponse);
    page.on('Target.attachedToTarget', onAttached);
    page.ws.addEventListener('message', onRaw);
    await page.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true });
    // A frame in the page's own process asks through the page.
    await page.send('Fetch.enable', { patterns: [{ urlPattern: 'https://www.gstatic.com/*', requestStage: 'Request' }] });
    await openVideo(page, url, 'cast2b.webm');
    await until(page, `!!document.querySelector(${q(FRAME)})`, 15000, 'the Chromecast frame');
    const attrs = await page.evaluate(`(() => { const f = document.querySelector(${q(FRAME)}); return { sandbox: f.getAttribute('sandbox'), src: f.getAttribute('src'), allow: f.getAttribute('allow') }; })()`);
    check(attrs.sandbox === 'allow-scripts allow-presentation', `the frame's sandbox is exactly allow-scripts allow-presentation (${attrs.sandbox})`);
    check(attrs.src.startsWith('/cast/frame.html#') && attrs.allow === null, `the frame loads /cast/frame.html with no allow list (${attrs.src}, ${attrs.allow})`);
    const end = Date.now() + 15000;
    while (!loaderAsks.length && Date.now() < end) await sleep(100);
    console.log(`DIAG cast2b frame documents: ${JSON.stringify([...documents])} loader asks: ${q(loaderAsks)}`);
    check(loaderAsks.length > 0 && loaderAsks[0] === LOADER, `the frame's own script runs and asks for Google's loader, answered here (${loaderAsks.join(' ') || 'none'})`);
    const doc = documents.get(`${base}/cast/frame.html`);
    if (doc) {
      const header = Object.entries(doc.headers).find(([k]) => k.toLowerCase() === 'content-security-policy')?.[1];
      check(doc.status === 200 && header === policy, `the browser received the frame with its exact policy (${doc.status}, ${header})`);
    }
    await closeViewer(page);
    check(!(await page.evaluate(`!!document.querySelector(${q(FRAME)})`)), 'closing the viewer removes the frame');
    const added = page.errors.slice(errorsBefore);
    check(added.length === 0, `no console errors or policy violations in the section (${added.join(' | ') || 'none'})`);
  } finally {
    page.off('Network.responseReceived', onResponse);
    page.off('Target.attachedToTarget', onAttached);
    page.ws.removeEventListener('message', onRaw);
    await page.send('Target.setAutoAttach', { autoAttach: false, waitForDebuggerOnStart: false, flatten: true }).catch(() => undefined);
    for (const sessionId of children) await page.send('Target.detachFromTarget', { sessionId }).catch(() => undefined);
    await page.send('Fetch.disable').catch(() => undefined);
    await setCast(false).catch(() => undefined);
  }
}
