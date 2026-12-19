// SPDX-License-Identifier: AGPL-3.0-or-later

// Firefox checks the opaque-origin decoder handshake and playback after the session box moves. It uses Node's WebSocket
// and Firefox's WebDriver BiDi endpoint, so the check needs no browser automation package.
import { execFile, spawn } from 'node:child_process';
import { access, constants, mkdir, mkdtemp, readFile, realpath, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { createServer } from 'node:net';

const execFileP = promisify(execFile);
const repo = fileURLToPath(new URL('../../', import.meta.url));
const bin = process.env.SELFCLOUD_BIN ?? join(repo, 'bin', 'selfcloud');
const FIXTURE = new URL('./media/wp1-xvid.avi', import.meta.url);
const results = [];
const SCREEN = '[data-testid="media-screen"]';
const FRAME = `${SCREEN} [data-testid="media-decoder"] iframe`;
const HANDLE = `${SCREEN} .media-seek .ant-slider-handle`;
const ROW = (name) => `[role="row"][aria-label=${JSON.stringify(name)}]`;
const MEDIA_ITEM = '[role="menuitem"]';
const VIEWER = `(() => { const v = document.querySelector('[data-testid="preview"]'); if (!v) return false; const w = v.querySelector('.ant-modal-wrap') ?? v; return getComputedStyle(w).display !== 'none'; })()`;

function check(ok, what) {
  results.push(ok === true);
  console.log(`${ok === true ? 'PASS' : 'FAIL'} ${what}`);
}

async function findFirefox() {
  const candidates = [process.env.SELFCLOUD_FIREFOX, 'firefox', 'firefox-esr'];
  for (const candidate of candidates.filter(Boolean)) {
    if (candidate.includes('/')) {
      try { await access(candidate, constants.X_OK); return candidate; } catch { continue; }
    }
    for (const dir of (process.env.PATH ?? '').split(delimiter)) {
      try { const path = join(dir, candidate); await access(path, constants.X_OK); return path; } catch { /* try next directory */ }
    }
  }
  return null;
}

const firefox = await findFirefox();
if (!firefox) {
  if (process.env.CI === 'true') {
    console.error('FAIL Firefox is required in CI but firefox was not found on PATH');
    process.exit(1);
  }
  console.log('SKIP Firefox is not installed on PATH');
  process.exit(0);
}
const resolvedFirefox = await realpath(firefox);
try {
  const { stdout } = await execFileP(firefox, ['--version'], { timeout: 10_000 });
  console.log(`firefoxFrame: ${resolvedFirefox} ${stdout.trim()}`);
} catch (error) {
  console.log(`firefoxFrame: ${resolvedFirefox} ${error.message}`);
}

function freePort() {
  return new Promise((resolve, reject) => {
    const server = createServer();
    server.unref();
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const address = server.address();
      server.close((err) => err ? reject(err) : resolve(address.port));
    });
  });
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function api(base, method, path, { key, cookie, csrf, body, headers = {} } = {}) {
  const h = { ...headers };
  if (key) h.Authorization = `Bearer ${key}`;
  if (cookie) h.Cookie = cookie;
  if (csrf) { h.Origin = base; h['X-CSRF-Token'] = csrf; }
  if (body !== undefined) h['Content-Type'] = 'application/json';
  const response = await fetch(base + path, { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body) });
  const text = await response.text();
  if (!response.ok) throw new Error(`${method} ${path}: ${response.status} ${text}`);
  return text ? JSON.parse(text) : null;
}

async function waitForServer(base) {
  for (let i = 0; i < 150; i++) {
    try { if ((await fetch(base + '/healthz')).ok) return; } catch { /* server is still starting */ }
    await sleep(100);
  }
  throw new Error('the server did not start');
}

function base64Metadata(metadata) {
  return Object.entries(metadata).map(([name, value]) => `${name} ${Buffer.from(value).toString('base64')}`).join(',');
}

function bidiClient(socket) {
  let nextId = 0;
  const waiting = new Map();
  socket.addEventListener('message', (event) => {
    const message = JSON.parse(event.data);
    if (message.id === undefined) return;
    const pending = waiting.get(message.id);
    if (!pending) return;
    waiting.delete(message.id);
    if (message.type === 'error') pending.reject(new Error(`${message.error}: ${message.message}`));
    else pending.resolve(message.result);
  });
  return (method, params = {}) => new Promise((resolve, reject) => {
    const id = ++nextId;
    waiting.set(id, { resolve, reject });
    socket.send(JSON.stringify({ id, method, params }));
  });
}

function remoteValue(result) {
  if (result.type !== 'success') throw new Error(`script.evaluate failed: ${JSON.stringify(result)}`);
  return result.result?.value;
}

async function main() {
  const dir = await mkdtemp(join(process.env.TMPDIR ?? tmpdir(), 'selfcloud-firefox-frame-'));
  const port = await freePort();
  const base = `http://127.0.0.1:${port}`;
  const cfg = join(dir, 'selfcloud.yaml');
  await writeFile(cfg, [
    `listen: "127.0.0.1:${port}"`,
    `public_url: "${base}"`,
    `data_dir: "${join(dir, 'data')}"`,
    'log:',
    '  level: warn',
    'rate_limit:',
    '  per_ip_per_minute: 1000',
    '  per_email_per_minute: 1000',
    'storage:',
    '  min_free: "1MiB"',
    '',
  ].join('\n'));

  const made = await execFileP(bin, ['admin', 'create-account', '-name', 'Firefox Frame', '-config', cfg]);
  const accountID = /account_id=(\S+)/.exec(made.stdout)?.[1];
  const accountKey = /account_key=(\S+)/.exec(made.stdout)?.[1];
  if (!accountID || !accountKey) throw new Error('the CLI did not print the account');

  const server = spawn(bin, ['serve', '-config', cfg], { stdio: ['ignore', 'pipe', 'pipe'] });
  let serverLog = '';
  server.stdout.on('data', (chunk) => { serverLog += chunk; });
  server.stderr.on('data', (chunk) => { serverLog += chunk; });
  let browser;
  let socket;
  let passed = false;
  try {
    await waitForServer(base);
    const email = 'firefox@example.com';
    const password = 'firefox frame passphrase 2026';
    const user = await api(base, 'POST', `/api/v1/accounts/${accountID}/users`, {
      key: accountKey,
      body: { email, display_name: 'Firefox Viewer', role: 'owner', verification: 'link' },
    });
    await api(base, 'POST', '/api/v1/auth/verify', { body: { token: user.verification.token, password } });
    const loginResponse = await fetch(base + '/api/v1/auth/login', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ email, password }),
    });
    const login = await loginResponse.json();
    if (!loginResponse.ok) throw new Error(`POST /api/v1/auth/login: ${loginResponse.status} ${JSON.stringify(login)}`);
    const setCookies = loginResponse.headers.getSetCookie?.() ?? [loginResponse.headers.get('set-cookie')].filter(Boolean);
    const secureCookies = new URL(base).protocol === 'https:';
    const sessionCookieName = secureCookies ? '__Host-selfcloud_session' : 'selfcloud_session';
    const deviceCookieName = secureCookies ? '__Host-selfcloud_device' : 'selfcloud_device';
    const cookiePairFor = (name) => setCookies
      .map((setCookie) => setCookie.split(';', 1)[0])
      .find((pair) => pair.startsWith(`${name}=`));
    const sessionCookiePair = cookiePairFor(sessionCookieName);
    const deviceCookiePair = cookiePairFor(deviceCookieName);
    if (!sessionCookiePair) throw new Error('sign in did not return a session cookie');
    if (!deviceCookiePair || typeof login.csrf_token !== 'string') throw new Error('sign in did not return a device cookie and CSRF token');
    console.log(`firefoxFrame: login set ${setCookies.map((setCookie) => setCookie.split(';', 1)[0].split('=', 1)[0]).join(', ')}; using ${sessionCookieName}`);
    const cookie = `${sessionCookiePair}; ${deviceCookiePair}`;
    const me = await api(base, 'GET', '/api/v1/me', { cookie });
    if (!me.personal_folder_id) throw new Error('the new user has no personal folder');

    const bytes = await readFile(FIXTURE);
    const create = await fetch(base + '/api/v1/uploads', {
      method: 'POST',
      headers: {
        Cookie: cookie, Origin: base, 'X-CSRF-Token': login.csrf_token,
        'Tus-Resumable': '1.0.0', 'Upload-Length': String(bytes.length),
        'Upload-Metadata': base64Metadata({ folder: me.personal_folder_id, name: 'wp1-xvid.avi', mime_type: 'video/x-msvideo', on_conflict: 'fail' }),
      },
    });
    if (create.status !== 201) throw new Error(`POST /api/v1/uploads: ${create.status} ${await create.text()}`);
    const uploadUrl = create.headers.get('location');
    if (!uploadUrl) throw new Error('upload creation did not return Location');
    const sent = await fetch(new URL(uploadUrl, base), {
      method: 'PATCH',
      headers: {
        Cookie: cookie, Origin: base, 'X-CSRF-Token': login.csrf_token,
        'Tus-Resumable': '1.0.0', 'Upload-Offset': '0', 'Content-Type': 'application/offset+octet-stream',
      },
      body: bytes,
    });
    if (sent.status !== 204) throw new Error(`PATCH upload: ${sent.status} ${await sent.text()}`);

    const profile = join(dir, 'firefox-profile');
    await mkdir(profile, { mode: 0o700 });
    // These preferences apply only to this temporary test profile.
    await writeFile(join(profile, 'user.js'), [
      "user_pref('webgl.force-enabled', true);",
      "user_pref('webgl.disabled', false);",
      "user_pref('gfx.webrender.software', true);",
      "user_pref('media.autoplay.default', 0);",
      "user_pref('media.autoplay.blocking_policy', 0);",
      '',
    ].join('\n'));
    const browserArgs = ['--no-remote', '--remote-debugging-port=0', '-profile', profile, 'about:blank'];
    if (!process.env.DISPLAY) browserArgs.unshift('--headless');
    browser = spawn(firefox, browserArgs, { detached: true, stdio: ['ignore', 'pipe', 'pipe'] });
    let browserOutput = '';
    browser.stdout.on('data', (chunk) => { browserOutput += chunk; });
    browser.stderr.on('data', (chunk) => { browserOutput += chunk; });
    const addressUntil = Date.now() + 30_000;
    let address;
    while (Date.now() < addressUntil) {
      const printedAddress = /ws:\/\/[^\s"']+/.exec(browserOutput)?.[0]?.replace(/[.,;]+$/, '');
      if (printedAddress) {
        const endpoint = new URL(printedAddress);
        if (endpoint.pathname === '/') endpoint.pathname = '/session';
        address = endpoint.href;
        break;
      }
      if (browser.exitCode !== null || browser.signalCode !== null) {
        throw new Error(`Firefox exited before opening BiDi (code ${browser.exitCode}, signal ${browser.signalCode}): ${browserOutput.slice(-4000)}`);
      }
      await sleep(100);
    }
    if (!address) throw new Error(`Firefox did not print its BiDi address: ${browserOutput.slice(-4000)}`);
    socket = new WebSocket(address);
    await new Promise((resolve, reject) => {
      socket.addEventListener('open', resolve, { once: true });
      socket.addEventListener('error', reject, { once: true });
    });
    const send = bidiClient(socket);
    await send('session.new', { capabilities: { alwaysMatch: {} } });
    const tree = await send('browsingContext.getTree', {});
    const context = tree.contexts?.[0]?.context;
    if (!context) throw new Error('Firefox BiDi did not return a top level context');
    await send('browsingContext.navigate', { context, url: `${base}/login`, wait: 'complete' });
    for (const cookiePair of [sessionCookiePair, deviceCookiePair]) {
      const separator = cookiePair.indexOf('=');
      await send('storage.setCookie', {
        cookie: {
          name: cookiePair.slice(0, separator),
          value: { type: 'string', value: cookiePair.slice(separator + 1) },
          domain: '127.0.0.1', path: '/', httpOnly: true,
        },
        partition: { type: 'context', context },
      });
    }
    await send('browsingContext.navigate', { context, url: `${base}/files/${me.personal_folder_id}?lang=en`, wait: 'complete' });

    const evaluate = async (expression, userActivation = false) => remoteValue(await send('script.evaluate', {
      expression, target: { context }, awaitPromise: true, userActivation,
    }));
    await evaluate(`(() => {
      const NativeMessageChannel = window.MessageChannel;
      if (typeof NativeMessageChannel !== 'function') return false;
      window.__decoderFrameMessages = [];
      window.__decoderFrameCommands = [];
      window.MessageChannel = class extends NativeMessageChannel {
        constructor(...args) {
          super(...args);
          const nativePostMessage = this.port1.postMessage.bind(this.port1);
          this.port1.postMessage = (...postArgs) => {
            const command = postArgs[0];
            if (command && typeof command === 'object') {
              let entry;
              if (command.type === 'load') entry = { type: 'load', seekMs: command.seekMs };
              else if (command.type === 'seek' && Number.isFinite(command.ms)) entry = { type: 'seek', ms: command.ms };
              else if (command.type === 'play' || command.type === 'pause') entry = { type: command.type };
              if (entry) {
                window.__decoderFrameCommands.push(entry);
                if (window.__decoderFrameCommands.length > 32) window.__decoderFrameCommands.shift();
              }
            }
            return nativePostMessage(...postArgs);
          };
          this.port1.addEventListener('message', (event) => {
            const message = event.data;
            if (!message || typeof message !== 'object') return;
            let entry;
            if (message.type === 'status') {
              entry = { type: 'status', currentTime: message.t / 1000, duration: message.d / 1000, paused: message.paused, buffering: message.buffering };
            } else if (message.type === 'event' && typeof message.name === 'string') {
              entry = { type: 'event', name: message.name };
            } else if (message.type === 'error' && typeof message.code === 'string') {
              entry = { type: 'error', code: message.code };
            }
            if (entry) {
              window.__decoderFrameMessages.push(entry);
              if (window.__decoderFrameMessages.length > 32) window.__decoderFrameMessages.shift();
            }
          });
        }
      };
      return true;
    })()`);
    const frameDiagnostics = async () => evaluate(`JSON.stringify({
      captureInstalled: Array.isArray(window.__decoderFrameMessages),
      commands: (window.__decoderFrameCommands ?? []).slice(-8),
      messages: (window.__decoderFrameMessages ?? []).slice(-8),
    })`).then(JSON.parse).catch(() => ({ captureInstalled: false, commands: [], messages: [] }));
    const probe = JSON.parse(await evaluate(`JSON.stringify((() => {
      const webglCanvas = document.createElement('canvas');
      const webgl2Canvas = document.createElement('canvas');
      const autoplayPolicy = navigator.getAutoplayPolicy;
      return {
        webgl: !!webglCanvas.getContext('webgl'),
        webgl2: !!webgl2Canvas.getContext('webgl2'),
        autoplayAudioContext: typeof autoplayPolicy === 'function' ? autoplayPolicy.call(navigator, 'audiocontext') : 'n/a',
        autoplayMediaElement: typeof autoplayPolicy === 'function' ? autoplayPolicy.call(navigator, 'mediaelement') : 'n/a',
      };
    })())`));
    if (typeof probe.webgl !== 'boolean') {
      check(false, 'the WebGL probe did not return a boolean');
      throw new Error('the WebGL probe did not return a boolean');
    }
    console.log(`firefoxFrame: env ${JSON.stringify(probe)}`);
    const waitUntil = async (expression, label, timeout = 20_000) => {
      const end = Date.now() + timeout;
      while (Date.now() < end) {
        if (await evaluate(expression).catch(() => false)) return;
        await sleep(100);
      }
      throw new Error(`timed out waiting for ${label}`);
    };
    const now = `Number(document.querySelector(${JSON.stringify(HANDLE)})?.getAttribute('aria-valuenow') ?? NaN)`;
    await waitUntil(`!!document.querySelector('[data-testid="account-menu"]')`, 'the signed-in shell');
    await waitUntil(`!!document.querySelector(${JSON.stringify(ROW('wp1-xvid.avi'))})`, 'the uploaded AVI');
    await evaluate(`(() => { const row = document.querySelector(${JSON.stringify(ROW('wp1-xvid.avi'))}); row?.dispatchEvent(new MouseEvent('dblclick', { bubbles: true })); })()`, true);
    await waitUntil(VIEWER, 'the viewer for wp1-xvid.avi');
    await waitUntil(`!!document.querySelector(${JSON.stringify(FRAME)})`, 'the decoder frame');
    const sandbox = await evaluate(`document.querySelector(${JSON.stringify(FRAME)})?.getAttribute('sandbox')`);
    check(sandbox === 'allow-scripts', `the iframe.decoder-frame sandbox is exactly allow-scripts (${sandbox})`);
    if (!probe.webgl && !probe.webgl2) {
      if (process.env.CI === 'true') {
        check(false, "WebGL is required for the Firefox decoder check in CI (" + JSON.stringify(probe) + ")");
      } else {
        console.log(`SKIP no WebGL in this Firefox: ${JSON.stringify(probe)}`);
        const messageSelector = `${SCREEN} .ant-alert`;
        const message = `([...document.querySelectorAll(${JSON.stringify(messageSelector)})].map((alert) => alert.textContent).join(' | '))`;
        try {
          await waitUntil(`${message}.includes("This browser can't play this format.")`, "the player's cannot-play message", 20_000);
          check(true, "without WebGL the frame handshake reaches the player's cannot-play message");
        } catch (error) {
          check(false, `the Firefox check stopped: ${error instanceof Error ? error.message : String(error)}`);
        }
      }
    } else {
      try {
        await waitUntil(`${now} > 0.25`, 'decoder playback advancing', 25_000);
      } catch (error) {
        const messageSelector = `${SCREEN} .ant-alert`;
        const state = JSON.parse(await evaluate(`JSON.stringify((() => ({
          now: document.querySelector(${JSON.stringify(HANDLE)})?.getAttribute('aria-valuenow') ?? null,
          frame: !!document.querySelector(${JSON.stringify(FRAME)}),
          message: [...document.querySelectorAll(${JSON.stringify(messageSelector)})].map((alert) => alert.textContent).join(' | ').slice(0, 300),
        }))())`).catch(() => JSON.stringify({ now: null, frame: false, message: '' })));
        console.log(`firefoxFrame: state ${JSON.stringify(state)}`);
        console.log(`firefoxFrame: decoder messages ${JSON.stringify(await frameDiagnostics())}`);
        throw error;
      }
      const before = await evaluate(now);
      let after = before;
      try {
        await waitUntil(`${now} > ${before}`, 'the seek bar to advance', 5_000);
        after = await evaluate(now);
        check(true, `the frame played and the seek bar advanced (${before.toFixed(2)} s to ${after.toFixed(2)} s)`);
      } catch {
        after = await evaluate(now).catch(() => Number.NaN);
        check(false, `the frame played and the seek bar advanced (${before.toFixed(2)} s to ${after.toFixed(2)} s)`);
        console.log(`firefoxFrame: decoder messages ${JSON.stringify(await frameDiagnostics())}`);
      }

      const moved = await evaluate(`(() => { const link = [...document.querySelectorAll(${JSON.stringify(MEDIA_ITEM)})].find((item) => item.textContent?.trim() === 'Media'); if (!link) return false; link.click(); return true; })()`);
      if (!moved) throw new Error('the Media page link was not found');
      await waitUntil(`location.pathname === '/media' && !!document.querySelector('[data-testid="media-page-stage"]')`, 'the Media page box move');
      try {
        await waitUntil(`${now} > ${after}`, 'playback after moving the box', 15_000);
      } catch (error) {
        console.log(`firefoxFrame: decoder messages ${JSON.stringify(await frameDiagnostics())}`);
        throw error;
      }
      const movedBefore = await evaluate(now);
      let movedAfter = movedBefore;
      try {
        await waitUntil(`${now} > ${movedBefore}`, 'the seek bar to advance after moving the box', 5_000);
        movedAfter = await evaluate(now);
        check(true, `the seek bar advanced again after moving the box (${movedBefore.toFixed(2)} s to ${movedAfter.toFixed(2)} s)`);
      } catch {
        movedAfter = await evaluate(now).catch(() => Number.NaN);
        check(false, `the seek bar advanced again after moving the box (${movedBefore.toFixed(2)} s to ${movedAfter.toFixed(2)} s)`);
        console.log(`firefoxFrame: decoder messages ${JSON.stringify(await frameDiagnostics())}`);
      }
      const cannotPlay = await evaluate(`document.body.innerText.includes("This browser can't play this format.")`);
      check(!cannotPlay, 'the player shows no cannot-play message after moving the box');
    }
    passed = results.every(Boolean);
  } catch (error) {
    check(false, `the Firefox check stopped: ${error instanceof Error ? error.message : String(error)}`);
    console.error(serverLog.slice(-4000));
  } finally {
    if (socket?.readyState === WebSocket.OPEN) socket.close();
    if (browser && browser.exitCode === null) {
      try { process.kill(-browser.pid, 'SIGKILL'); } catch (error) { if (error?.code !== 'ESRCH') browser.kill('SIGKILL'); }
    }
    if (server.exitCode === null) server.kill('SIGTERM');
    await sleep(300);
    await rm(dir, { recursive: true, force: true, maxRetries: 20, retryDelay: 250 });
  }
  if (!passed) process.exitCode = 1;
}

await main();
