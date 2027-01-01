// SPDX-License-Identifier: AGPL-3.0-or-later

// A minimal Chrome DevTools Protocol client for the smoke test. It uses Node's WebSocket and no
// npm packages, so the test adds no dependency (Playwright is Apache-2.0, outside the licence rule).
import { execFileSync, spawn } from 'node:child_process';
import { closeSync, mkdirSync, openSync } from 'node:fs';
import { cp, mkdir, readdir, readFile, stat } from 'node:fs/promises';
import { createServer } from 'node:net';
import { basename, isAbsolute, join } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';

// PORT_WAIT_MS is how long a browser may take to open its debugging port: a cold start on a busy machine can be slow.
export const PORT_WAIT_MS = 30000;

// printable makes text safe for a one-line report: every control character (tab included), ESC, DEL and the C1 range
// becomes a question mark, so a log line cannot move the cursor or hide the lines around it.
export function printable(s) {
  let out = '';
  for (const ch of String(s)) {
    const code = ch.codePointAt(0);
    if (code < 0x20 || code === 0x7f || (code >= 0x80 && code <= 0x9f)) out += '?';
    else out += ch;
  }
  return out;
}

// browserLogTail is the browser's last words after a failed start: its stderr's last 40 lines, sanitised and capped at
// 8 KiB from the end. A log that cannot be read says so instead.
async function browserLogTail(profileDir) {
  let text;
  try {
    text = await readFile(`${profileDir}.stderr.log`, 'utf8');
  } catch (e) {
    return `browser log: unreadable (${e?.code ?? '?'})`;
  }
  const tail = text
    .replace(/\n$/, '')
    .split('\n')
    .slice(-40)
    .map(printable)
    .join('\n');
  const bytes = Buffer.from(tail, 'utf8');
  const capped = bytes.length > 8192 ? bytes.subarray(bytes.length - 8192).toString('utf8') : tail;
  return `browser log, last lines:\n${capped}`;
}

export function freePort() {
  return new Promise((resolve, reject) => {
    const srv = createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const { port } = srv.address();
      srv.close(() => resolve(port));
    });
  });
}

// A browser's spare socket that never sends a request keeps close waiting, so closeServer ends the connections too.
export function closeServer(server) {
  return new Promise((resolve) => {
    server.close(() => resolve());
    server.closeAllConnections();
  });
}

// The crash annotations that explain what died: the process type, the address of the page whose renderer
// ran out of memory, and V8's own figures for the heap. A value is cut to 200 characters.
const CRASH_KEYS = [
  'ptype',
  'url',
  'url-chunk',
  'v8-oom-location',
  'v8-oom-old-space-size',
  'v8-oom-new-space-size',
  'v8-oom-memory-allocator-size',
  'v8-oom-memory-allocator-capacity',
];

const align4 = (n) => (n + 3) & ~3;

const browsers = new Set();
let pdeathsigSupported;

export function supportsPdeathsig() {
  if (pdeathsigSupported !== undefined) return pdeathsigSupported;
  if (process.platform !== 'linux') return (pdeathsigSupported = false);
  try {
    const help = execFileSync('setpriv', ['--help'], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
    pdeathsigSupported = help.includes('--pdeathsig');
  } catch {
    pdeathsigSupported = false;
  }
  return pdeathsigSupported;
}

export function killBrowser(proc) {
  if (!proc) return;
  browsers.delete(proc);
  try {
    process.kill(-proc.pid, 'SIGKILL');
  } catch (e) {
    if (e?.code !== 'ESRCH') throw e;
  }
}

export function killAllBrowsers() {
  for (const proc of [...browsers]) killBrowser(proc);
}

process.once('exit', killAllBrowsers);

// annotationValue reads one key from a crash dump. The dump stores an annotation as a length-prefixed key
// with its terminator and padding, then a length-prefixed value. Only the length prefix and the zero
// padding tell it apart from the same words in the rest of the file.
function annotationValue(buffer, key) {
  const keyBytes = Buffer.from(key, 'latin1');
  const valueLengthAt = (start) => start + 4 + align4(keyBytes.length + 1);
  for (let i = 0; i + 4 + keyBytes.length <= buffer.length; i++) {
    if (buffer.readUInt32LE(i) !== keyBytes.length) continue;
    const keyAt = i + 4;
    if (!buffer.subarray(keyAt, keyAt + keyBytes.length).equals(keyBytes)) continue;
    const lengthAt = valueLengthAt(i);
    if (lengthAt + 4 > buffer.length || lengthAt < keyAt + keyBytes.length) continue;
    let padded = true;
    for (let j = keyAt + keyBytes.length; j < lengthAt; j++) {
      if (buffer[j] !== 0) {
        padded = false;
        break;
      }
    }
    if (!padded) continue;
    const valueLength = buffer.readUInt32LE(lengthAt);
    if (valueLength > 4096 || lengthAt + 4 + valueLength > buffer.length) continue;
    return buffer.toString('latin1', lengthAt + 4, lengthAt + 4 + valueLength).slice(0, 200);
  }
  return null;
}

// readCrashKeys returns the crash keys a dump carries, cut to 200 characters. A dump without them gives {}.
export function readCrashKeys(buffer) {
  const data = Buffer.isBuffer(buffer) ? buffer : Buffer.from(buffer);
  const found = {};
  for (const key of CRASH_KEYS) {
    const value = annotationValue(data, key);
    if (value !== null) found[key] = value;
  }
  return found;
}

// listCrashDumps walks a crash folder and returns every file under it, at any depth, with its path relative
// to the folder and its size. A file whose size cannot be read has size null. A missing folder gives [].
export async function listCrashDumps(dir) {
  const found = [];
  const walk = async (current, prefix) => {
    let entries;
    try {
      entries = await readdir(current, { withFileTypes: true });
    } catch {
      return;
    }
    for (const entry of entries) {
      const path = join(current, entry.name);
      const relative = prefix ? `${prefix}/${entry.name}` : entry.name;
      if (entry.isDirectory()) {
        await walk(path, relative);
        continue;
      }
      let size = null;
      try {
        size = (await stat(path)).size;
      } catch {
        // an unreadable file is listed without a size
      }
      found.push({ path: relative, size });
    }
  };
  await walk(dir, '');
  return found.sort((a, b) => a.path.localeCompare(b.path));
}

// formatCrashDumps is the crash report's list: each path with its size, or none when the folder holds nothing.
export function formatCrashDumps(entries) {
  if (entries.length === 0) return 'none';
  return entries.map((entry) => `${entry.path} (${entry.size === null ? 'unreadable' : `${entry.size} bytes`})`).join(', ');
}

// keepCrashFiles copies a crashed browser's crash dumps and stderr log to a folder outside the run, since the run's own
// folder is removed afterwards. It returns one line for the crash report and never throws.
export async function keepCrashFiles(profile, destRoot, { now = new Date(), pid = process.pid } = {}) {
  try {
    if (!destRoot) return 'browser crash files not copied (SELFCLOUD_E2E_CRASH_DIR is not set)';
    if (!isAbsolute(destRoot) || /[\u0000-\u001f\u007f-\u009f]/.test(destRoot)) {
      return 'browser crash files not copied (SELFCLOUD_E2E_CRASH_DIR must be an absolute path)';
    }
    const stamp = now.toISOString().replace(/[-:]/g, '').replace(/\.\d+Z$/, 'Z');
    const dest = join(destRoot, `${stamp}-${pid}`);
    await mkdir(dest, { recursive: true });
    const names = [];
    for (const source of [`${profile}.crashes`, `${profile}.stderr.log`]) {
      try {
        await cp(source, join(dest, basename(source)), { recursive: true });
        names.push(basename(source));
      } catch (e) {
        if (e?.code !== 'ENOENT') throw e;
      }
    }
    if (names.length === 0) return 'browser crash files not copied (nothing to copy)';
    return `browser crash files copied to ${printable(dest)}: ${names.map(printable).join(', ')}`;
  } catch (e) {
    const code = e?.code ?? printable(e?.message ?? e).slice(0, 120);
    return `browser crash files not copied (${code})`;
  }
}

// readPath reads one path for a crash report: a directory gives its entries, a file its text. It is the seam a test
// replaces, so the report can be exercised without the machine's own processes.
export async function readPath(path) {
  if ((await stat(path)).isDirectory()) return readdir(path);
  return readFile(path, 'utf8');
}

const unreadable = (e) => `unreadable (${e?.code ?? '?'})`;
const textOf = (value) => (Array.isArray(value) ? value.join('\n') : String(value));

// readFor returns a path's value, or the reason it could not be read.
async function readFor(read, path) {
  try {
    return { ok: true, value: await read(path) };
  } catch (e) {
    return { ok: false, text: unreadable(e) };
  }
}

// countOf counts the entries of a process's task or fd folder.
async function countOf(read, path) {
  const r = await readFor(read, path);
  if (!r.ok) return r.text;
  if (Array.isArray(r.value)) return String(r.value.length);
  return String(textOf(r.value).split('\n').filter((line) => line !== '').length);
}

// softFileLimit reads the soft RLIMIT_NOFILE from a process's limits file.
async function softFileLimit(read, pid) {
  const r = await readFor(read, `/proc/${pid}/limits`);
  if (!r.ok) return r.text;
  const line = textOf(r.value)
    .split('\n')
    .find((l) => l.trimStart().startsWith('Max open files'));
  const soft = line?.trim().split(/\s+/)[3];
  return soft ?? 'unreadable (ENOENT)';
}

// cgroupPids reads the pids controller's current use and limit from the browser's cgroup v2 folder, or the v1 one if
// the process has no v2 entry.
async function cgroupPids(read, pid) {
  let base = '/sys/fs/cgroup/pids';
  const own = await readFor(read, `/proc/${pid}/cgroup`);
  if (own.ok) {
    const v2 = /^0::(.*)$/m.exec(textOf(own.value))?.[1];
    if (v2 !== undefined) base = join('/sys/fs/cgroup', v2);
  }
  const current = await readFor(read, join(base, 'pids.current'));
  const max = await readFor(read, join(base, 'pids.max'));
  return `cgroup pids: ${current.ok ? textOf(current.value).trim() : current.text} of ${max.ok ? textOf(max.value).trim() : max.text}`;
}

// processLines is the crash report's process section: a line per renderer, one for the browser with its open-file limit,
// and the cgroup's pids use. A figure that cannot be read says so, and the rest of the section still prints.
export async function processLines(pid, processInfo = [], read = readPath) {
  const lines = [];
  for (const proc of processInfo ?? []) {
    if (proc?.type !== 'renderer' || proc.id === undefined) continue;
    const threads = await countOf(read, `/proc/${proc.id}/task`);
    const fds = await countOf(read, `/proc/${proc.id}/fd`);
    lines.push(`${proc.type} pid ${proc.id}: ${threads} threads, ${fds} fds`);
  }
  if (pid !== null && pid !== undefined) {
    const threads = await countOf(read, `/proc/${pid}/task`);
    const fds = await countOf(read, `/proc/${pid}/fd`);
    const limit = await softFileLimit(read, pid);
    lines.push(`browser pid ${pid}: ${threads} threads, ${fds} fds (limit ${limit})`);
    lines.push(await cgroupPids(read, pid));
  }
  return lines;
}

// within gives a call a deadline and answers { ok: true, value } or { ok: false, reason }: a timeout is 'timeout', and
// an error's message is made one safe line of at most 80 characters. The call's own rejection is handled, so a late
// answer cannot go unhandled after the deadline.
async function within(promise, ms) {
  let timer;
  const answer = Promise.resolve(promise).then(
    (value) => ({ ok: true, value }),
    (error) => ({ ok: false, reason: printable(error?.message ?? error).slice(0, 80) }),
  );
  const limit = new Promise((resolve) => {
    timer = setTimeout(() => resolve({ ok: false, reason: 'timeout' }), ms);
  });
  return Promise.race([answer, limit]).finally(() => clearTimeout(timer));
}

const MIB = 1048576;

// metric reads one Performance.getMetrics figure, from the list the browser sends or a direct property a test may use.
function metric(result, name) {
  if (result && Array.isArray(result.metrics)) {
    const hit = result.metrics.find((m) => m?.name === name);
    return Number(hit?.value);
  }
  return Number(result?.[name]);
}

function jsPart(answer) {
  if (!answer.ok) return `js unavailable (${answer.reason})`;
  const used = metric(answer.value, 'JSHeapUsedSize');
  const total = metric(answer.value, 'JSHeapTotalSize');
  if (!Number.isFinite(used) || !Number.isFinite(total)) return 'js unavailable (no figures)';
  return `js ${(used / MIB).toFixed(1)}/${(total / MIB).toFixed(1)} MB`;
}

function domPart(answer) {
  if (!answer.ok) return `dom unavailable (${answer.reason})`;
  const counters = answer.value ?? {};
  const documents = Number(counters.documents);
  const nodes = Number(counters.nodes);
  const listeners = Number(counters.jsEventListeners);
  if (![documents, nodes, listeners].every(Number.isFinite)) return 'dom unavailable (no counters)';
  return `documents ${documents}, nodes ${nodes}, listeners ${listeners}`;
}

// parentOf reads the parent pid from a process's stat line: the fields after the command name start with the state
// and the parent pid, so the name's own spaces and brackets do not move it.
function parentOf(statText) {
  const text = String(statText);
  const close = text.lastIndexOf(')');
  if (close === -1) return NaN;
  const fields = text.slice(close + 2).trim().split(/\s+/);
  return Number(fields[1]);
}

// renderersPart lists this browser's renderers: a renderer argument names its client, its parent chain (at most five
// steps up) must reach the browser, and its VmRSS is shown in MB. A process that vanishes mid-read is skipped.
async function renderersPart(browserPid, read) {
  if (browserPid === null || browserPid === undefined) return 'renderers: no browser pid';
  let entries;
  try {
    entries = await read('/proc');
  } catch (e) {
    return `renderers: unavailable (${e?.code ?? '?'})`;
  }
  const target = Number(browserPid);
  const names = Array.isArray(entries) ? entries : String(entries).split('\n');
  const found = [];
  for (const name of names) {
    const pid = String(name).trim();
    if (!/^\d+$/.test(pid)) continue;
    let cmdline;
    try {
      cmdline = String(await read(`/proc/${pid}/cmdline`));
    } catch {
      continue;
    }
    // A renderer forked from the zygote rewrites its command line into one space-separated string with a single
    // trailing NUL, so split on either and drop the empty pieces.
    const args = cmdline.split(/[\0\s]+/).filter((a) => a !== '');
    if (!args.includes('--type=renderer')) continue;
    const arg = args.find((a) => a.startsWith('--renderer-client-id='));
    const client = arg === undefined ? NaN : Number(arg.slice('--renderer-client-id='.length));
    if (!Number.isInteger(client)) continue;
    let at = pid;
    let parent;
    try {
      parent = parentOf(await read(`/proc/${at}/stat`));
    } catch {
      continue;
    }
    let reaches = false;
    for (let level = 0; level < 5; level++) {
      if (parent === target) {
        reaches = true;
        break;
      }
      if (!Number.isInteger(parent) || parent <= 1) break;
      at = String(parent);
      try {
        parent = parentOf(await read(`/proc/${at}/stat`));
      } catch {
        break;
      }
    }
    if (!reaches) continue;
    let status;
    try {
      status = String(await read(`/proc/${pid}/status`));
    } catch {
      continue;
    }
    const rss = /^VmRSS:\s+(\d+)\s+kB/m.exec(status);
    if (!rss) continue;
    found.push({ client, mb: Math.round(Number(rss[1]) / 1024) });
  }
  if (found.length === 0) return `renderers: none found under browser pid ${browserPid}`;
  found.sort((a, b) => a.client - b.client);
  return `renderers: ${found.map((r) => `client ${r.client} ${r.mb} MB`).join(', ')}`;
}

// memoryLine is one line of memory figures after a section: the page's JavaScript heap and DOM counters through CDP,
// and the browser's renderer processes from /proc. A figure that fails says so and the rest still prints; the line
// never throws, and its calls give up within their deadlines (the gc takes longer, as a big heap does).
export async function memoryLine(page, name, { browserPid, gc = false, read = readPath, timeoutMs = 2000 } = {}) {
  const label = `memory after ${printable(name)}${gc ? ' (after gc)' : ''}:`;
  // A send that throws before it returns a promise (a socket already closed) becomes a rejected promise, so within
  // answers it like any other failed call.
  const send = (method) => Promise.resolve().then(() => page.send(method));
  if (gc) await within(send('HeapProfiler.collectGarbage'), timeoutMs * 5);
  const metrics = await within(send('Performance.getMetrics'), timeoutMs);
  const dom = await within(send('Memory.getDOMCounters'), timeoutMs);
  const renderers = await within(renderersPart(browserPid, read), timeoutMs);
  const rendererText = renderers.ok ? renderers.value : `renderers: unavailable (${renderers.reason})`;
  return `${label} ${jsPart(metrics)}, ${domPart(dom)}; ${rendererText}`;
}

// browserSocket opens a socket on the browser itself, not on a tab, and answers send(method, params, sessionId): a call on
// the browser, or on a target it is attached to. A failed call rejects with the browser's message; a closed socket fails
// every call still waiting.
export async function browserSocket(browserWsUrl) {
  const ws = new WebSocket(browserWsUrl);
  await new Promise((resolve, reject) => {
    ws.onopen = resolve;
    ws.onerror = () => reject(new Error('cannot open the browser socket'));
  });
  let nextId = 1;
  const pending = new Map();
  ws.onmessage = (ev) => {
    const msg = JSON.parse(ev.data);
    const p = msg.id === undefined ? undefined : pending.get(msg.id);
    if (!p) return;
    pending.delete(msg.id);
    if (msg.error) p.reject(new Error(msg.error.message));
    else p.resolve(msg.result);
  };
  ws.onclose = () => {
    for (const p of pending.values()) p.reject(new Error('the browser socket closed'));
    pending.clear();
  };
  return {
    send: (method, params = {}, sessionId) =>
      new Promise((resolve, reject) => {
        const id = nextId++;
        pending.set(id, { resolve, reject });
        ws.send(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }));
      }),
    close: () => ws.close(),
  };
}

// targetPath is a target's address without its host, query or fragment, so a link's token stays out of the log. A blob:
// or data: address keeps its host or its content inside the path, so only its scheme is named.
export function targetPath(url) {
  let u;
  try {
    u = new URL(url);
  } catch {
    return '(no address)';
  }
  if (u.protocol === 'http:' || u.protocol === 'https:') return u.pathname;
  if (u.protocol === 'about:') return `about:${u.pathname}`;
  return u.protocol;
}

const PROBED_TARGETS = new Set(['page', 'iframe', 'worker', 'shared_worker', 'service_worker']);

// After a gc, every section measured leaves the main page at 10-16 MB of JS and 2-5 documents (the page and the
// browser's own documents for SVG pictures). A section that leaves more than these limits is named in a warning.
export const MEMORY_WARN_MB = 40;
export const MEMORY_WARN_DOCUMENTS = 8;

// memoryWarning is the warning line for a section whose main page keeps more than MEMORY_WARN_MB of JS or more than
// MEMORY_WARN_DOCUMENTS documents after a gc, or null when it keeps no more. It only warns: the run does not fail on it.
export function memoryWarning(name, jsBytes, documents) {
  const mb = jsBytes / MIB;
  if (!(mb > MEMORY_WARN_MB) && !(documents > MEMORY_WARN_DOCUMENTS)) return null;
  return `WARN memory after ${printable(name)}: ${mb.toFixed(1)} MB JS, ${documents} documents after gc`;
}

// targetLines is one line for every page, frame and worker target of the browser: its type, its path and its own
// Performance.getMetrics figures, after gcRounds forced collections (a detached document can need more than one). A
// worker has no DOM and names its heap only. The documents, nodes and listeners are counted per renderer process, so two
// targets in one process print the same figures. The page whose target id is mainTargetId is marked "(main)", and after
// a gc its figures are checked against the warning limits (memoryWarning). The first line names the gc rounds and how
// long the whole block took. The lines never throw, and each call gives up within its deadline.
export async function targetLines(name, { browserWsUrl, mainTargetId, connect = browserSocket, gcRounds = 3, timeoutMs = 2000 } = {}) {
  const started = Date.now();
  const head = `targets after ${printable(name)}`;
  const connecting = Promise.resolve().then(() => connect(browserWsUrl));
  const opened = await within(connecting, timeoutMs);
  if (!opened.ok) {
    // A socket that opens after the deadline is closed then, so it does not outlive the run.
    connecting.then((late) => late.close(), () => undefined);
    return [`${head}: unavailable (${opened.reason})`];
  }
  const socket = opened.value;
  const call = (method, params, sessionId, ms = timeoutMs) => within(Promise.resolve().then(() => socket.send(method, params, sessionId)), ms);
  try {
    const listed = await call('Target.getTargets', {});
    if (!listed.ok) return [`${head}: unavailable (${listed.reason})`];
    const targets = (listed.value?.targetInfos ?? []).filter((t) => PROBED_TARGETS.has(t.type));
    const lines = [''];
    for (const t of targets) {
      const main = t.targetId === mainTargetId;
      const label = `  ${printable(t.type)}${main ? ' (main)' : ''} ${printable(targetPath(t.url)).slice(0, 120)}`;
      const attached = await call('Target.attachToTarget', { targetId: t.targetId, flatten: true });
      const sessionId = attached.ok ? attached.value?.sessionId : undefined;
      if (!sessionId) {
        lines.push(`${label}: unavailable (${attached.ok ? 'no session' : attached.reason})`);
        continue;
      }
      for (let i = 0; i < gcRounds; i++) await call('HeapProfiler.collectGarbage', {}, sessionId, timeoutMs * 5);
      if (t.type.endsWith('worker')) {
        const heap = await call('Runtime.getHeapUsage', {}, sessionId);
        const used = Number(heap.value?.usedSize);
        lines.push(`${label}: ${!heap.ok ? `js unavailable (${heap.reason})` : Number.isFinite(used) ? `js ${(used / MIB).toFixed(1)} MB` : 'js unavailable (no figures)'}`);
      } else {
        await call('Performance.enable', {}, sessionId);
        const m = await call('Performance.getMetrics', {}, sessionId);
        const figures = ['Documents', 'JSEventListeners', 'JSHeapUsedSize', 'Nodes'].map((n) => (m.ok ? metric(m.value, n) : NaN));
        const [documents, listeners, used, nodes] = figures;
        const known = m.ok && figures.every(Number.isFinite);
        lines.push(
          `${label}: ${!m.ok ? `unavailable (${m.reason})` : known ? `documents ${documents}, listeners ${listeners}, js ${(used / MIB).toFixed(1)} MB, nodes ${nodes}` : 'unavailable (no figures)'}`,
        );
        // Without a gc the figures hold the section's garbage, so only a collected page is checked.
        const warning = main && known && gcRounds > 0 ? memoryWarning(name, used, documents) : null;
        if (warning) lines.push(warning);
      }
      await call('Target.detachFromTarget', { sessionId });
    }
    lines[0] = `${head}: ${targets.length}, gc x${gcRounds}, ${Date.now() - started} ms`;
    return lines;
  } finally {
    socket.close();
  }
}

// launchBrowser starts headless Chrome with a debugging port and returns the process and the
// WebSocket URL of its first page.
// mouse gives the browser a mouse's screen: hover is there and the primary pointer is fine, so the (hover: hover) and (pointer: fine)
// rules apply. Headless Chrome reports neither hover nor a pointer by default. The flag is read at launch only; Emulation.setEmulatedMedia
// does not change these media in this Chrome (checked 2026-11-02), so a finger's screen needs its own launch with
// primaryHoverType=1 and primaryPointerType=2, which gives hover: none and pointer: coarse.
export async function launchBrowser(binary, profileDir, { mouse = false, finger = false, hybrid = false, ignoreCertificateErrors = false, portWaitMs = PORT_WAIT_MS } = {}) {
  const port = await freePort();
  // The browser's stderr goes to <profile>.stderr.log (kept when SELFCLOUD_E2E_KEEP=1, as the run's folder is).
  const stderrLog = openSync(`${profileDir}.stderr.log`, 'a');
  // The crash database is kept beside the profile (see --crash-dumps-dir below). On this platform the browser
  // takes its location from the config directory, so that directory is the crash folder: every dump then lands
  // under <profile>.crashes, where the report walks for it. A fresh database uploads nothing, since no consent
  // was given. A failure to make the folder is left to the listing, which reports none.
  const crashesDir = `${profileDir}.crashes`;
  try {
    mkdirSync(crashesDir, { recursive: true });
  } catch {
    // the listing reports none if the folder is not there
  }
  const browserArgs = [
      '--headless=new',
      // The fake editor's certificate is self-signed (convertFake.mjs); only the run's browser trusts it, for the editor frame's post.
      ...(ignoreCertificateErrors ? ['--ignore-certificate-errors'] : []),
      ...(mouse ? ['--blink-settings=primaryHoverType=2,availableHoverTypes=2,primaryPointerType=4,availablePointerTypes=4'] : []),
      // A finger's screen (fu3b): touch only, no hover, so (pointer: coarse) and (hover: none) apply from the launch.
      ...(finger ? ['--blink-settings=primaryHoverType=1,availableHoverTypes=1,primaryPointerType=2,availablePointerTypes=2'] : []),
      // A hybrid screen (fu3b): a mouse is the primary pointer, and a touch screen is there too, so (pointer: fine) and
      // (pointer: coarse) both match, and (hover: hover) too.
      ...(hybrid ? ['--blink-settings=primaryHoverType=2,availableHoverTypes=3,primaryPointerType=4,availablePointerTypes=6'] : []),
      '--no-sandbox',
      '--disable-gpu',
      // The decoder frame's player needs WebGL; without a GPU, newer Chrome provides it through this software fallback.
      '--enable-unsafe-swiftshader',
      '--disable-dev-shm-usage',
      '--no-first-run',
      '--no-default-browser-check',
      '--disable-extensions',
      // A small HTTP disk cache: the run's folder can sit on a small test disk, and the cache's file pages count against the test
      // machine's memory limit too.
      '--disk-cache-size=67108864',
      `--remote-debugging-port=${port}`,
      `--user-data-dir=${profileDir}`,
      // The browser's own log and crash dumps are kept beside its profile (the run's folder), so a renderer that dies can be
      // explained: its stderr names a CHECK failure, an out-of-memory kill, or a GPU or shared-memory fault.
      '--enable-logging=stderr',
      '--v=0',
      `--crash-dumps-dir=${crashesDir}`,
      'about:blank',
    ];
  const useSetpriv = supportsPdeathsig();
  const proc = spawn(
    useSetpriv ? 'setpriv' : binary,
    useSetpriv ? ['--pdeathsig', 'KILL', '--', binary, ...browserArgs] : browserArgs,
    { detached: true, stdio: ['ignore', stderrLog, stderrLog], env: { ...process.env, XDG_CONFIG_HOME: crashesDir } },
  );
  browsers.add(proc);
  closeSync(stderrLog);
  try {
    const base = `http://127.0.0.1:${port}`;
    const deadline = Date.now() + portWaitMs;
    for (;;) {
      try {
        await fetch(`${base}/json/version`);
        break;
      } catch {
        if (proc.signalCode !== null) {
          throw new Error(`the browser exited before opening its debugging port (signal ${proc.signalCode})\n${await browserLogTail(profileDir)}`);
        }
        if (proc.exitCode !== null) {
          throw new Error(`the browser exited before opening its debugging port (code ${proc.exitCode})\n${await browserLogTail(profileDir)}`);
        }
        if (Date.now() >= deadline) {
          killBrowser(proc);
          await new Promise((resolve) => {
            if (proc.exitCode !== null || proc.signalCode !== null) resolve();
            else proc.once('exit', resolve);
          });
          throw new Error(`the browser did not open its debugging port within ${Math.ceil(portWaitMs / 1000)} s\n${await browserLogTail(profileDir)}`);
        }
        await sleep(100);
      }
    }
    const targets = await (await fetch(`${base}/json/list`)).json();
    const page = targets.find((t) => t.type === 'page');
    if (!page) throw new Error('the browser has no page target');
    const version = await (await fetch(`${base}/json/version`)).json();
    return { proc, wsUrl: page.webSocketDebuggerUrl, browserWsUrl: version.webSocketDebuggerUrl };
  } catch (error) {
    killBrowser(proc);
    throw error;
  }
}

// watchTargetCrashes listens at the browser, not at a page, for crashed targets. A page's own Inspector.targetCrashed carries
// nothing, while the browser's Target.targetCrashed names why the process ended (killed, crashed, oom or abnormal) and its exit
// code or signal. crashes holds one line for each crash. targetEvents keeps the last 50 target events, and a crash also
// gathers the process and limit figures, so the report can name what died and how close the machine was to its limits.
export function watchTargetCrashes(browserWsUrl, { pid = null, read = readPath } = {}) {
  const socket = new WebSocket(browserWsUrl);
  const crashes = [];
  const known = new Map();
  const targetEvents = [];
  const pending = new Map();
  let callId = 2;
  let processStarted = false;
  let processPromise = null;
  let processResult = [];

  const record = (method, info) => {
    const url = printable(info?.url ?? '').slice(0, 120);
    const id = String(info?.targetId ?? '');
    targetEvents.push(`${new Date().toISOString()} ${method} ${info?.type ?? '?'} ${id.slice(0, 8)} ${url}`);
    if (targetEvents.length > 50) targetEvents.shift();
  };

  const call = (method, params = {}) =>
    new Promise((resolve) => {
      const id = callId++;
      pending.set(id, resolve);
      socket.send(JSON.stringify({ id, method, params }));
    });

  const gather = () => {
    if (processStarted) return;
    processStarted = true;
    processPromise = (async () => {
      let processInfo = [];
      try {
        const answer = await call('SystemInfo.getProcessInfo');
        processInfo = answer?.processInfo ?? [];
      } catch {
        // the process list is a bonus; the crash line already stands
      }
      processResult = await processLines(pid, processInfo, read).catch(() => []);
    })();
  };

  socket.onopen = () => socket.send(JSON.stringify({ id: 1, method: 'Target.setDiscoverTargets', params: { discover: true } }));
  socket.onmessage = (event) => {
    const msg = JSON.parse(event.data);
    if (msg.id !== undefined) {
      const resolve = pending.get(msg.id);
      if (resolve) {
        pending.delete(msg.id);
        resolve(msg.result ?? {});
      }
      return;
    }
    const info = msg.params?.targetInfo;
    if (info && (msg.method === 'Target.targetCreated' || msg.method === 'Target.targetInfoChanged')) {
      known.set(info.targetId, info);
      record(msg.method, info);
    } else if (msg.method === 'Target.targetDestroyed') {
      const targetId = msg.params?.targetId;
      const t = known.get(targetId);
      record(msg.method, { targetId, type: t?.type, url: t?.url });
    } else if (msg.method === 'Target.targetCrashed') {
      const { targetId, status, errorCode } = msg.params;
      const t = known.get(targetId);
      record(msg.method, { targetId, type: t?.type, url: t?.url });
      crashes.push(`${t ? `${t.type} ${targetId} at ${t.url}` : `target ${targetId}`} crashed: ${status} (code ${errorCode})`);
      if (pid !== null && pid !== undefined) gather();
    }
  };
  socket.onerror = () => undefined;
  return {
    crashes,
    socket,
    targetEvents,
    processes: async () => {
      if (processPromise) await Promise.race([processPromise, sleep(2000)]);
      return processResult;
    },
    close: () => socket.close(),
  };
}

// openedTab waits for the tab a script opened (decision 102): the browser's page list holds it at pathPart, and the returned
// Page is on that tab, on the same debugging port as the opener. The new tab's own requests are recorded by its own Page.
// pathOf is a tab's path, or '' when its address is not yet a URL.
function pathOf(url) {
  try {
    return new URL(url).pathname;
  } catch {
    return '';
  }
}

// tabIds lists the ids of the browser's tabs now, so a later openedTab can skip the ones that were already open.
export async function tabIds(opener) {
  const origin = `http://${new URL(opener.ws.url).host}`;
  return (await (await fetch(`${origin}/json/list`)).json()).map((x) => x.id);
}

// openedTab waits for a tab whose path starts with pathPart, and skips the tabs listed in known. A page can change its own
// address soon after it opens (the new-document wait page replaces itself with the editor's), so a caller may match a prefix.
export async function openedTab(opener, pathPart, known = []) {
  const origin = `http://${new URL(opener.ws.url).host}`;
  for (let i = 0; i < 150; i++) {
    const list = await (await fetch(`${origin}/json/list`)).json();
    // A tab opened by window.open can list an empty address for a moment; that is not a match, and it must not end the search.
    const t = list.find((x) => x.type === 'page' && !known.includes(x.id) && pathOf(x.url).startsWith(pathPart));
    if (t) {
      const p = new Page(t.webSocketDebuggerUrl);
      await p.opened;
      return p;
    }
    await sleep(100);
  }
  throw new Error(`no tab opened at ${pathPart}`);
}

// Page is one tab. It records what the policy tests need: console errors, uncaught exceptions,
// security-policy log entries, and every request's URL. Every violation of the content policy,
// enforced or report-only, is recorded as an error, so a run with one fails.
export class Page {
  constructor(wsUrl) {
    this.ws = new WebSocket(wsUrl);
    this.nextId = 1;
    this.pending = new Map();
    this.listeners = new Map();
    this.errors = [];
    this.requests = [];
    // sent records each request's method and URL, so a test can count the pieces of an upload.
    this.sent = [];
    // inflight holds the requests not yet finished, by the browser's request ID: { url, at (ms), status (0 until the
    // answer's headers come) }. A wait that times out prints it, so a request that never ended can be named.
    this.inflight = new Map();
    // failed holds the last 20 loads the browser gave up on: { requestId, url, errorText, blockedReason, canceled,
    // type }. A page that never started can be explained by what did not load (a blocked script, a cancelled chunk).
    // The ID tells retries of the same URL apart.
    this.failed = [];
    // expectedAnswers maps a name the run chose to the URLs of the failed requests it caused on
    // purpose (for example a 401 for a wrong password). The browser logs each failed request; the
    // run counts these and checks that they came from the step it ran.
    this.expectedAnswers = new Map();
    this.opened = new Promise((resolve, reject) => {
      this.ws.onopen = resolve;
      this.ws.onerror = () => reject(new Error('cannot open the page socket'));
    });
    this.ws.onmessage = (ev) => this.dispatch(JSON.parse(ev.data));
    // A socket that closes (the tab is gone, or its renderer died) answers nothing more: every call waiting on it fails now,
    // with that named, instead of waiting out its timeout.
    this.ws.onclose = () => {
      for (const [id, p] of this.pending) {
        this.pending.delete(id);
        p.reject(new Error('the page socket closed'));
      }
    };
  }

  dispatch(msg) {
    if (msg.id !== undefined) {
      const p = this.pending.get(msg.id);
      if (!p) return;
      this.pending.delete(msg.id);
      if (msg.error) p.reject(new Error(`${msg.error.message}`));
      else p.resolve(msg.result);
      return;
    }
    const fns = this.listeners.get(msg.method) ?? [];
    for (const fn of fns) fn(msg.params);
  }

  on(method, fn) {
    this.listeners.set(method, [...(this.listeners.get(method) ?? []), fn]);
  }

  // off removes a listener that on added. A section that answers paused requests removes its listener when it ends, so the
  // next section that holds a request is the only one to answer it (decision 80, gate fix).
  off(method, fn) {
    this.listeners.set(method, (this.listeners.get(method) ?? []).filter((f) => f !== fn));
  }

  // send gives up after timeoutMs (0 waits for ever), so a call the browser never answers fails with its name instead of
  // hanging the run (a run hung after pwa.mjs's Hebrew offer check until the gate's 45-minute limit, twice).
  send(method, params = {}, timeoutMs = 180000) {
    const id = this.nextId++;
    this.ws.send(JSON.stringify({ id, method, params }));
    const answer = new Promise((resolve, reject) => this.pending.set(id, { resolve, reject }));
    if (!timeoutMs) return answer;
    let timer;
    const limit = new Promise((_, reject) => {
      timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`no answer in ${timeoutMs} ms to ${method}`));
      }, timeoutMs);
    });
    return Promise.race([answer, limit]).finally(() => clearTimeout(timer));
  }

  // start takes the answers the run expects: each is { name, matches(entry) }. A failed request that
  // matches is counted under name in expectedAnswers and is not reported as an error.
  async start(expected = []) {
    await this.opened;
    this.on('Runtime.exceptionThrown', (p) => {
      this.errors.push(`uncaught: ${p.exceptionDetails?.exception?.description ?? p.exceptionDetails?.text}`);
    });
    this.on('Runtime.consoleAPICalled', (p) => {
      if (p.type === 'error') this.errors.push(`console: ${p.args.map((a) => a.value ?? a.description).join(' ')}`);
    });
    this.on('Log.entryAdded', (p) => {
      if (p.entry.level !== 'error') return;
      const hit = expected.find(({ matches }) => matches(p.entry, this));
      if (hit) {
        const list = this.expectedAnswers.get(hit.name) ?? [];
        this.expectedAnswers.set(hit.name, [...list, p.entry.url]);
        return;
      }
      // The last requests before the error show what the page was doing when it happened.
      const before = this.sent.slice(-4).map((r) => `${r.method} ${r.url.replace(/^https?:\/\/[^/]+/, '')}`).join(' ; ');
      // Which code sent the failed request: the script frames that started it, so a stray request can be traced.
      const from = [...this.sent].reverse().find((r) => r.url === p.entry.url)?.initiator ?? '';
      this.errors.push(`log(${p.entry.source}): ${p.entry.text} ${p.entry.url ?? ''} [after: ${before}]${from ? ` [sent by: ${from}]` : ''}`);
    });
    this.on('Network.requestWillBeSent', (p) => {
      this.requests.push(p.request.url);
      // The initiator's stack, with the async parents a fetch inside an async function has, file:line:column each.
      const frames = [];
      for (let s = p.initiator?.stack; s && frames.length < 12; s = s.parent) {
        for (const f of s.callFrames ?? []) frames.push(`${f.functionName || '?'}@${(f.url ?? '').split('/').pop()}:${f.lineNumber}:${f.columnNumber}`);
      }
      this.sent.push({ requestId: p.requestId, method: p.request.method, url: p.request.url, initiator: frames.slice(0, 12).join(' < ') });
      this.inflight.set(p.requestId, { url: p.request.url, at: Date.now(), status: 0 });
    });
    this.on('Network.responseReceived', (p) => {
      const r = this.inflight.get(p.requestId);
      if (r) r.status = p.response.status;
    });
    this.on('Network.loadingFinished', (p) => this.inflight.delete(p.requestId));
    this.on('Network.loadingFailed', (p) => {
      // The flight record names the request; a navigation can have dropped it, so the sent list is the fallback.
      const url = this.inflight.get(p.requestId)?.url ?? [...this.sent].reverse().find((r) => r.requestId === p.requestId)?.url ?? null;
      this.inflight.delete(p.requestId);
      this.failed.push({
        requestId: p.requestId, url, errorText: p.errorText ?? null, blockedReason: p.blockedReason ?? null,
        canceled: Boolean(p.canceled), type: p.type ?? null,
      });
      if (this.failed.length > 20) this.failed.splice(0, this.failed.length - 20);
    });
    // A main-frame navigation ends the old document's requests, and the browser can lose their end events on the way
    // out; the flight record drops what started before it, so a stale entry cannot hold a later section's wait.
    this.on('Page.frameNavigated', (p) => {
      if (p.frame?.parentId) return;
      const now = Date.now();
      for (const [id, r] of this.inflight) if (r.at < now) this.inflight.delete(id);
    });
    // A JavaScript dialog (alert, confirm, or a beforeunload "Leave site?") holds the page until it is answered, and every evaluate
    // waits behind it, so a wait on that page fails with no sign of why. The run records the dialog by type and message, and
    // dismisses it: the page stays where it is, and the wait that met the dialog fails with the dialog on record.
    this.on('Page.javascriptDialogOpening', (p) => {
      this.errors.push(`dialog(${p.type}): ${p.message || '(no message)'} at ${p.url ?? ''}`);
      this.send('Page.handleJavaScriptDialog', { accept: false }, 0).catch(() => undefined);
    });
    this.on('Inspector.targetCrashed', () => this.errors.push('the page renderer crashed'));
    this.on('Inspector.detached', (p) => this.errors.push(`the page was detached (${p.reason ?? 'no reason'})`));
    await this.send('Runtime.enable');
    // Async stacks, so a request's initiator shows the code that awaited its way to the fetch.
    await this.send('Runtime.setAsyncCallStackDepth', { maxDepth: 8 });
    await this.send('Log.enable');
    await this.send('Network.enable');
    // Page.enable is what makes the dialog events flow; Inspector.enable is what makes a renderer's crash an event.
    await this.send('Page.enable');
    await this.send('Inspector.enable');
    await this.send('DOM.enable');
    // Every page this tab loads reports its content-policy violations as console errors, which the
    // run then counts. Both the enforced and the report-only policy are covered: a report-only
    // violation is still a gap to close before the flip.
    await this.send('Page.addScriptToEvaluateOnNewDocument', {
      source:
        "document.addEventListener('securitypolicyviolation', (e) => { const docs = []; for (let w = window, i = 0; i < 6; i++) { try { docs.push(w.location.href); if (w === w.parent) break; w = w.parent; } catch { break; } } console.error(" +
        "'content policy violation (' + (e.disposition || 'enforce') + '): ' + e.violatedDirective + ' ' + e.blockedURI + ' at ' + e.sourceFile + ':' + e.lineNumber + ':' + e.columnNumber + ' [documents ' + JSON.stringify(docs) + ']'); });",
    });
  }

  // setFiles puts files into the file input the selector names, as a person would pick them.
  async setFiles(selector, files) {
    // The input appears once the page has drawn its toolbar, so the lookup waits for it.
    let nodeId = 0;
    for (let i = 0; i < 100 && !nodeId; i++) {
      const { root } = await this.send('DOM.getDocument', { depth: -1 });
      ({ nodeId } = await this.send('DOM.querySelector', { nodeId: root.nodeId, selector }));
      if (!nodeId) await new Promise((r) => setTimeout(r, 100));
    }
    if (!nodeId) throw new Error(`no file input for ${selector}`);
    // The node id from querySelector goes stale when the input is re-rendered or the document is fetched again, so it is looked up again right before each use and the set retried while the browser reports it missing.
    let lastError;
    for (let attempt = 1; attempt <= 3; attempt++) {
      const { root } = await this.send('DOM.getDocument', { depth: -1 });
      ({ nodeId } = await this.send('DOM.querySelector', { nodeId: root.nodeId, selector }));
      if (nodeId) {
        try {
          await this.send('DOM.setFileInputFiles', { nodeId, files });
          return;
        } catch (err) {
          if (!String(err.message).includes('Could not find node with given id')) throw err;
          lastError = err;
        }
      }
      if (attempt < 3) await new Promise((r) => setTimeout(r, 100));
    }
    throw lastError ?? new Error(`no file input for ${selector}`);
  }

  // setInput types a value into a React-controlled input. React ignores a plain `el.value =`
  // assignment, so the value goes in through the native setter, and an input event follows.
  async setInput(selector, value) {
    await this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) throw new Error('no element for ' + ${JSON.stringify(selector)});
      const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, ${JSON.stringify(value)});
      el.dispatchEvent(new Event('input', { bubbles: true }));
    })()`);
  }

  // pickOption opens the antd Select that the selector names and clicks the option with the text.
  async pickOption(selector, text) {
    await this.evaluate(`(() => {
      const root = document.querySelector(${JSON.stringify(selector)});
      if (!root) throw new Error('no select for ' + ${JSON.stringify(selector)});
      root.querySelector('.ant-select-selector')?.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
    })()`);
    await this.waitFor(
      `[...document.querySelectorAll('.ant-select-item-option')].some((o) => o.textContent.trim() === ${JSON.stringify(text)})`,
    );
    await this.evaluate(`(() => {
      const option = [...document.querySelectorAll('.ant-select-item-option')].find((o) => o.textContent.trim() === ${JSON.stringify(text)});
      option.click();
    })()`);
  }

  async goto(url) {
    await this.send('Page.navigate', { url });
    await this.waitFor(`document.readyState === 'complete'`, 15000);
  }

  async evaluate(expression, timeoutMs = 180000) {
    const res = await this.send('Runtime.evaluate', {
      expression,
      returnByValue: true,
      awaitPromise: true,
    }, timeoutMs).catch((err) => {
      throw new Error(`${err.message}: ${expression.slice(0, 160)}`);
    });
    if (res.exceptionDetails) {
      throw new Error(`page script failed: ${res.exceptionDetails.exception?.description ?? res.exceptionDetails.text}`);
    }
    return res.result.value;
  }

  // bootReport is one line of JSON naming what a page loaded: the root's child count, the document's state, the
  // navigation entry, the document's scripts, the asset chunks the resource list holds, the controlling service worker,
  // and the last requests sent and failed. A part that cannot be read becomes null, so a page that answers nothing still
  // gets a report; the page's own read is bounded to 5 s.
  async bootReport() {
    const read = (fn) => {
      try {
        return fn();
      } catch {
        return null;
      }
    };
    const path = (url) => url.replace(/^https?:\/\/[^/]+/, '');
    let seen = null;
    try {
      seen = await this.evaluate(`(() => {
        const read = (fn) => { try { return fn(); } catch { return null; } };
        const file = (url) => String(url).split('/').pop() || null;
        return {
          root: read(() => document.getElementById('root')?.childElementCount ?? null),
          ready: read(() => document.readyState),
          nav: read(() => { const n = performance.getEntriesByType('navigation')[0]; return n ? { type: n.type, responseStatus: n.responseStatus ?? null } : null; }),
          scripts: read(() => [...document.scripts].map((s) => ({ file: s.src ? file(s.src) : 'inline', type: s.type || null }))),
          assets: read(() => performance.getEntriesByType('resource').filter((r) => new URL(r.name).pathname.includes('/assets/')).map((r) => ({ file: file(r.name), responseStatus: r.responseStatus ?? null, duration: Math.round(r.duration), transferSize: r.transferSize ?? null }))),
          sw: read(() => { const c = navigator.serviceWorker?.controller; return c ? { file: file(c.scriptURL), state: c.state } : null; }),
        };
      })()`, 5000);
    } catch {
      seen = null;
    }
    const report = {
      root: seen?.root ?? null,
      ready: seen?.ready ?? null,
      nav: seen?.nav ?? null,
      scripts: seen?.scripts ?? null,
      assets: seen?.assets ?? null,
      sw: seen?.sw ?? null,
      sent: read(() => this.sent.slice(-6).map((r) => ({ method: r.method, path: path(r.url) }))),
      failed: read(() => this.failed.slice(-6).map((f) => ({ url: f.url ? path(f.url) : null, errorText: f.errorText, blockedReason: f.blockedReason, canceled: f.canceled, type: f.type }))),
    };
    return read(() => JSON.stringify(report)) ?? '{}';
  }

  // waitFor polls an expression until it is truthy, and returns its value.
  async waitFor(expression, timeoutMs = 10000) {
    const deadline = Date.now() + timeoutMs;
    for (;;) {
      // Each read is bounded by what is left of the wait, so a read the page never answers cannot outlast it.
      const value = await this.evaluate(expression, Math.max(1000, deadline - Date.now() + 5000)).catch(() => undefined);
      if (value) return value;
      if (Date.now() > deadline) {
        const at = await this.evaluate('location.pathname', 5000).catch((err) => `unknown (${err.message})`);
        // The browser's own list of tabs answers even when a renderer does not, so the error names the tabs open now, and what
        // the page recorded (a dialog, a crash) is on the error too.
        const tabs = await this.openTabs();
        const recorded = this.errors.slice(-3).join(' | ') || 'none';
        // A document that loaded while its root stayed empty never started: the boot report names what it did load, so
        // the timeout says why the app is not there (a script that never ran, a chunk that never came, a blocked load).
        const root = await this.evaluate(`document.getElementById('root')?.childElementCount ?? null`, 5000).catch(() => undefined);
        const boot = root === 0 ? ` boot: ${await this.bootReport()}` : '';
        throw new Error(`timed out waiting for: ${expression} (the page is at ${at}; open tabs: ${tabs}; page errors: ${recorded})${boot}`);
      }
      await sleep(100);
    }
  }

  // openTabs lists the browser's page targets as paths, from the browser's own list (not the page's socket).
  async openTabs() {
    try {
      const origin = `http://${new URL(this.ws.url).host}`;
      const list = await (await fetch(`${origin}/json/list`, { signal: AbortSignal.timeout(3000) })).json();
      return list.filter((t) => t.type === 'page').map((t) => t.url.replace(/^https?:\/\/[^/]+/, '') || '(blank)').join(', ') || 'none';
    } catch (err) {
      return `unknown (${err.message})`;
    }
  }

  close() {
    this.ws.close();
  }
}

// openTab opens a new tab in the same browser as the page, so it has the same profile: the same service worker, cookies and
// sign-in. Its requests go to its own Page, not to the page's list. The result's close ends the tab's socket and closes the tab.
export async function openTab(page) {
  const origin = `http://${new URL(page.ws.url).host}`;
  const target = await (await fetch(`${origin}/json/new?about:blank`, { method: 'PUT' })).json();
  const tab = new Page(target.webSocketDebuggerUrl);
  await tab.opened;
  return {
    page: tab,
    close: async () => {
      tab.close();
      // A failed close must not hide the error that ended the section, so it is only logged.
      await fetch(`${origin}/json/close/${target.id}`).catch((err) => console.error(`could not close the probe tab: ${err.message}`));
    },
  };
}
