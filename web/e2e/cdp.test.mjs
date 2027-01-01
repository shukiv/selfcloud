// SPDX-License-Identifier: AGPL-3.0-or-later

// Unit tests for the page's dialog, crash and timeout handling (cdp.mjs). A fake socket stands in for the browser, so the
// test needs no Chrome: the test emits the browser's events and answers the calls itself.
import { test } from 'node:test';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { connect } from 'node:net';
import { chmod, mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import {
  closeServer,
  formatCrashDumps,
  keepCrashFiles,
  killBrowser,
  launchBrowser,
  supportsPdeathsig,
  listCrashDumps,
  memoryLine,
  memoryWarning,
  Page,
  targetLines,
  targetPath,
  PORT_WAIT_MS,
  printable,
  processLines,
  readCrashKeys,
  watchTargetCrashes,
} from './cdp.mjs';
import { procIsOurs, sweepStaleRuns } from './sweep.mjs';

const procNamespaceSkip = await procIsOurs() ? false : '/proc belongs to another pid namespace';

// FakeSocket answers each call with an empty result, except the evaluations the test sets an answer for. A call is not answered
// while silent is set, which is how a test holds a call open.
class FakeSocket {
  constructor(url) {
    this.url = url;
    this.sent = [];
    this.answers = new Map();
    this.silent = false;
    setTimeout(() => this.onopen?.(), 0);
  }

  send(text) {
    const msg = JSON.parse(text);
    this.sent.push(msg);
    if (this.silent) return;
    const expression = msg.params?.expression;
    if (msg.method === 'Runtime.evaluate' && this.answers.has(expression)) {
      const value = this.answers.get(expression);
      queueMicrotask(() => this.reply(msg.id, { result: { type: typeof value, value } }));
      return;
    }
    queueMicrotask(() => this.reply(msg.id, {}));
  }

  reply(id, result) {
    this.onmessage({ data: JSON.stringify({ id, result }) });
  }

  emit(method, params) {
    this.onmessage({ data: JSON.stringify({ method, params }) });
  }

  close() {
    this.onclose?.();
  }
}

// withFakeSocket runs fn with the fake in place of the browser's WebSocket, and puts the real one back afterwards.
async function withFakeSocket(fn) {
  const real = globalThis.WebSocket;
  globalThis.WebSocket = FakeSocket;
  try {
    return await fn();
  } finally {
    globalThis.WebSocket = real;
  }
}

const tick = () => new Promise((resolve) => setTimeout(resolve, 10));

test('a JavaScript dialog is recorded by its type and message, and dismissed', async () => {
  await withFakeSocket(async () => {
    const page = new Page('ws://127.0.0.1:1/devtools/page/one');
    await page.start();
    assert.ok(page.ws.sent.some((m) => m.method === 'Page.enable'), 'Page.enable is sent, so the dialog events flow');
    page.ws.emit('Page.javascriptDialogOpening', { type: 'beforeunload', message: '', url: 'http://127.0.0.1/files' });
    await tick();
    assert.deepEqual(page.errors, ['dialog(beforeunload): (no message) at http://127.0.0.1/files']);
    const dismissed = page.ws.sent.filter((m) => m.method === 'Page.handleJavaScriptDialog');
    assert.equal(dismissed.length, 1);
    assert.deepEqual(dismissed[0].params, { accept: false }, 'the dialog is dismissed, so the page stays where it is');
    page.close();
  });
});

test('a wait that meets a dialog fails with the dialog and the page address on record', async () => {
  await withFakeSocket(async () => {
    const page = new Page('ws://127.0.0.1:1/devtools/page/two');
    await page.start();
    page.ws.answers.set('never', false);
    page.ws.answers.set('location.pathname', '/files');
    page.ws.emit('Page.javascriptDialogOpening', { type: 'alert', message: 'Leave the page?', url: 'http://127.0.0.1/files' });
    await tick();
    await assert.rejects(page.waitFor('never', 300), (err) => {
      assert.match(err.message, /^timed out waiting for: never \(the page is at \/files; open tabs: /);
      assert.match(err.message, /page errors: dialog\(alert\): Leave the page\? at http:\/\/127\.0\.0\.1\/files/);
      return true;
    });
    page.close();
  });
});

test('a call waiting on a socket that closes fails at once, with the socket named', async () => {
  await withFakeSocket(async () => {
    const page = new Page('ws://127.0.0.1:1/devtools/page/three');
    await page.start();
    page.ws.silent = true;
    const answer = page.send('Runtime.evaluate', { expression: '1' }, 0);
    page.close();
    await assert.rejects(answer, /the page socket closed/);
  });
});

test('a crashed target is recorded with the browser\'s reason, its exit code and its address', async () => {
  await withFakeSocket(async () => {
    const watch = watchTargetCrashes('ws://127.0.0.1:1/devtools/browser/one');
    await tick();
    assert.deepEqual(
      watch.socket.sent.map((m) => [m.method, m.params]),
      [['Target.setDiscoverTargets', { discover: true }]],
    );
    watch.socket.emit('Target.targetCreated', { targetInfo: { targetId: 'T1', type: 'page', url: 'http://127.0.0.1:9/files' } });
    watch.socket.emit('Target.targetInfoChanged', { targetInfo: { targetId: 'T1', type: 'page', url: 'http://127.0.0.1:9/files/x' } });
    watch.socket.emit('Target.targetCrashed', { targetId: 'T1', status: 'killed', errorCode: 9 });
    watch.socket.emit('Target.targetCrashed', { targetId: 'T2', status: 'oom', errorCode: 0 });
    await tick();
    assert.deepEqual(watch.crashes, [
      'page T1 at http://127.0.0.1:9/files/x crashed: killed (code 9)',
      'target T2 crashed: oom (code 0)',
    ]);
    watch.close();
  });
});

test('a main-frame navigation drops the requests the old page left in flight', async () => {
  await withFakeSocket(async () => {
    const page = new Page('ws://127.0.0.1:1/devtools/page/five');
    await page.start();
    page.ws.emit('Network.requestWillBeSent', { requestId: 'old', request: { url: 'http://127.0.0.1:9/api/v1/nodes/nod_a/resume', method: 'PUT' } });
    await tick();
    assert.ok(page.inflight.has('old'), 'the request is in flight while its page lives');
    page.ws.emit('Page.frameNavigated', { frame: { id: 'F1', url: 'http://127.0.0.1:9/' } });
    await tick();
    assert.ok(!page.inflight.has('old'), 'the old page\'s request is dropped, for its end event can be lost');
    page.ws.emit('Network.requestWillBeSent', { requestId: 'new', request: { url: 'http://127.0.0.1:9/api/v1/me', method: 'GET' } });
    await tick();
    page.ws.emit('Page.frameNavigated', { frame: { id: 'F2', parentId: 'F1', url: 'http://127.0.0.1:9/sub' } });
    await tick();
    assert.ok(page.inflight.has('new'), 'a child frame\'s navigation keeps the main page\'s requests');
    page.close();
  });
});

test('a failed logout keeps its request ID when another POST to the same URL finishes', async () => {
  await withFakeSocket(async () => {
    const page = new Page('ws://example.test/devtools/page/logout');
    await page.start();
    const request = { method: 'POST', url: 'https://example.test/api/v1/auth/logout' };
    page.ws.emit('Network.requestWillBeSent', { requestId: 'first', request });
    page.ws.emit('Network.loadingFailed', { requestId: 'first', errorText: 'net::ERR_ABORTED', canceled: true });
    page.ws.emit('Network.requestWillBeSent', { requestId: 'second', request });
    page.ws.emit('Network.loadingFinished', { requestId: 'second' });
    await tick();
    assert.deepEqual(page.failed.map((r) => r.requestId), ['first']);
    assert.equal(page.inflight.size, 0);
    page.close();
  });
});

test('a renderer crash is recorded on the page', async () => {
  await withFakeSocket(async () => {
    const page = new Page('ws://127.0.0.1:1/devtools/page/four');
    await page.start();
    page.ws.emit('Inspector.targetCrashed', {});
    await tick();
    assert.deepEqual(page.errors, ['the page renderer crashed']);
    page.close();
  });
});

// A raw socket that connects and never writes plays a browser's spare connection: close keeps waiting for a request that
// may never come, while closeAllConnections ends it.
async function spareSocket(server) {
  const { port } = server.address();
  const socket = connect(port, '127.0.0.1');
  await new Promise((resolve, reject) => {
    socket.once('connect', resolve);
    socket.once('error', reject);
  });
  return socket;
}

test('a plain close does not call back while a socket that never writes is open', async () => {
  const server = createServer((req, res) => res.end());
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const socket = await spareSocket(server);
  let closed = false;
  const done = new Promise((resolve) => server.close(() => {
    closed = true;
    resolve();
  }));
  await new Promise((resolve) => setTimeout(resolve, 1000));
  assert.equal(closed, false, 'close waits for the socket that never sends a request');
  const socketClosed = new Promise((resolve) => socket.once('close', resolve));
  socket.destroy();
  await socketClosed;
  await done;
});

test('closeServer ends a spare socket and resolves promptly', async () => {
  const server = createServer((req, res) => res.end());
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const socket = await spareSocket(server);
  const socketClosed = new Promise((resolve) => socket.once('close', resolve));
  const started = Date.now();
  await closeServer(server);
  assert.ok(Date.now() - started < 2000, 'closeServer does not wait for the browser to send');
  await socketClosed;
});

// annotation builds one entry as a crash dump stores it: a length-prefixed key with its terminator and padding,
// then a length-prefixed value. The padding keeps every field on a four-byte boundary.
function annotation(key, value) {
  const keyBytes = Buffer.from(key, 'latin1');
  const valueBytes = Buffer.from(value, 'latin1');
  const length = (n) => {
    const b = Buffer.alloc(4);
    b.writeUInt32LE(n);
    return b;
  };
  const padded = (bytes, terminated) => {
    const total = bytes.length + (terminated ? 1 : 0);
    const pad = (4 - (total % 4)) % 4;
    return Buffer.concat([bytes, Buffer.alloc((terminated ? 1 : 0) + pad)]);
  };
  return Buffer.concat([length(keyBytes.length), padded(keyBytes, true), length(valueBytes.length), padded(valueBytes, false)]);
}

// dumpFixture joins annotations into the body of a crash dump. Text around them stands for the rest of the file.
function dumpFixture(entries) {
  return Buffer.concat([
    Buffer.from('a crash dump with no annotations of its own\n', 'latin1'),
    ...entries.map(([key, value]) => annotation(key, value)),
    Buffer.from('\nthe end of the dump\n', 'latin1'),
  ]);
}

test('nested crash dumps are listed with their relative paths and sizes', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'cdp-crashes-'));
  try {
    await mkdir(join(dir, 'pending'), { recursive: true });
    await mkdir(join(dir, 'completed'), { recursive: true });
    await mkdir(join(dir, 'attachments'), { recursive: true });
    await writeFile(join(dir, 'pending', 'a.dmp'), Buffer.alloc(3));
    await writeFile(join(dir, 'completed', 'b.dmp'), Buffer.alloc(5));
    await writeFile(join(dir, 'attachments', 'x'), Buffer.alloc(1));
    assert.deepEqual(await listCrashDumps(dir), [
      { path: 'attachments/x', size: 1 },
      { path: 'completed/b.dmp', size: 5 },
      { path: 'pending/a.dmp', size: 3 },
    ]);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('an empty or missing crash folder gives none', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'cdp-crashes-'));
  try {
    const empty = await listCrashDumps(dir);
    assert.deepEqual(empty, []);
    assert.equal(formatCrashDumps(empty), 'none');
    const missing = await listCrashDumps(join(dir, 'not-there'));
    assert.deepEqual(missing, []);
    assert.equal(formatCrashDumps(missing), 'none');
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('a crashed browser\'s dumps and log are copied out of the run\'s folder', async () => {
  const root = await mkdtemp(join(tmpdir(), 'cdp-keep-'));
  try {
    const profile = join(root, 'run', 'chrome-profile');
    await mkdir(join(`${profile}.crashes`, 'pending'), { recursive: true });
    await writeFile(join(`${profile}.crashes`, 'pending', 'a.dmp'), Buffer.from('MDMP'));
    await writeFile(join(`${profile}.crashes`, 'settings.dat'), Buffer.from('settings'));
    await writeFile(`${profile}.stderr.log`, 'log line');
    const line = await keepCrashFiles(profile, root, { now: new Date('2026-12-05T20:25:00Z'), pid: 42 });
    const dest = join(root, '20261205T202500Z-42');
    assert.equal(line, `browser crash files copied to ${dest}: chrome-profile.crashes, chrome-profile.stderr.log`);
    assert.equal(await readFile(join(dest, 'chrome-profile.crashes', 'pending', 'a.dmp'), 'utf8'), 'MDMP');
    assert.equal(await readFile(join(dest, 'chrome-profile.crashes', 'settings.dat'), 'utf8'), 'settings');
    assert.equal(await readFile(join(dest, 'chrome-profile.stderr.log'), 'utf8'), 'log line');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('a crash report names only the log when no dumps were written', async () => {
  const root = await mkdtemp(join(tmpdir(), 'cdp-keep-'));
  try {
    const profile = join(root, 'chrome-profile');
    await writeFile(`${profile}.stderr.log`, 'log line');
    const line = await keepCrashFiles(profile, root, { now: new Date('2026-12-05T20:25:00Z'), pid: 42 });
    assert.equal(line, `browser crash files copied to ${join(root, '20261205T202500Z-42')}: chrome-profile.stderr.log`);
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('a crash report with nothing to copy says so', async () => {
  const root = await mkdtemp(join(tmpdir(), 'cdp-keep-'));
  try {
    const line = await keepCrashFiles(join(root, 'chrome-profile'), root, { now: new Date('2026-12-05T20:25:00Z'), pid: 42 });
    assert.equal(line, 'browser crash files not copied (nothing to copy)');
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('a crash folder destination that is unset, relative or has a control character is refused', async () => {
  const root = await mkdtemp(join(tmpdir(), 'cdp-keep-'));
  try {
    const profile = join(root, 'chrome-profile');
    const unset = 'browser crash files not copied (SELFCLOUD_E2E_CRASH_DIR is not set)';
    assert.equal(await keepCrashFiles(profile, undefined), unset);
    assert.equal(await keepCrashFiles(profile, ''), unset);
    const notAbsolute = 'browser crash files not copied (SELFCLOUD_E2E_CRASH_DIR must be an absolute path)';
    assert.equal(await keepCrashFiles(profile, 'relative/dir'), notAbsolute);
    assert.equal(await keepCrashFiles(profile, '/tmp/a\nb'), notAbsolute);
    await assert.rejects(readFile('relative/dir'));
    await assert.rejects(readFile('/tmp/a\nb'));
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('a crash folder destination that is a regular file is reported without throwing', async () => {
  const root = await mkdtemp(join(tmpdir(), 'cdp-keep-'));
  try {
    const dest = join(root, 'not-a-dir');
    await writeFile(dest, 'x');
    const line = await keepCrashFiles(join(root, 'chrome-profile'), dest);
    assert.ok(line.startsWith('browser crash files not copied ('));
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});

test('the key reader finds the process type, the OOM figures and the page address', () => {
  const dump = dumpFixture([
    ['pid', '1234'],
    ['ptype', 'renderer'],
    ['v8-oom-location', 'Reached heap limit'],
    ['v8-oom-old-space-size', '427.81KB'],
    ['url-chunk', 'https://selfcloud.example/files/a'],
  ]);
  assert.deepEqual(readCrashKeys(dump), {
    ptype: 'renderer',
    'url-chunk': 'https://selfcloud.example/files/a',
    'v8-oom-location': 'Reached heap limit',
    'v8-oom-old-space-size': '427.81KB',
  });
  assert.deepEqual(readCrashKeys(Buffer.from('a dump with no crash keys')), {});
});

test('a crash key value is cut to 200 characters', () => {
  const long = 'x'.repeat(250);
  const keys = readCrashKeys(dumpFixture([['ptype', long]]));
  assert.equal(keys.ptype.length, 200);
  assert.equal(keys.ptype, 'x'.repeat(200));
});

// fakeBrowser writes a small executable script that ignores its arguments, as a browser that misbehaves does.
async function fakeBrowser(dir, body) {
  const binary = join(dir, 'fake-browser.mjs');
  await writeFile(binary, ['#!/usr/bin/env node', ...body, ''].join('\n'));
  await chmod(binary, 0o755);
  return binary;
}

test('a slow browser start fails within the port wait and carries its log', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'cdp-slow-'));
  try {
    const pidFile = join(dir, 'browser.pid');
    const lines = [];
    for (let i = 1; i <= 50; i++) lines.push(i === 7 || i === 45 ? `line ${i} \x1b[31mred` : `line ${i}`);
    const binary = await fakeBrowser(dir, [
      "import { writeFileSync } from 'node:fs';",
      `writeFileSync(${JSON.stringify(pidFile)}, String(process.pid));`,
      `process.stderr.write(${JSON.stringify(lines.join('\n') + '\n')});`,
      'setTimeout(() => {}, 10000);',
    ]);
    const started = Date.now();
    const error = await launchBrowser(binary, join(dir, 'profile'), { portWaitMs: 500 }).then(
      () => {
        throw new Error('the slow launch did not fail');
      },
      (e) => e,
    );
    assert.ok(Date.now() - started < 3000, 'it fails well before the fake browser stops sleeping');
    assert.match(error.message, /within 1 s/);
    assert.match(error.message, /browser log, last lines:/);
    assert.match(error.message, /line 50/);
    assert.match(error.message, /line 11/);
    assert.doesNotMatch(error.message, /line 10/);
    assert.match(error.message, /line 45 \?\[31mred/);
    assert.ok(!error.message.includes('\x1b'), 'no escape byte is left');
    const pid = Number(await readFile(pidFile, 'utf8'));
    assert.throws(() => process.kill(pid, 0), { code: 'ESRCH' }, 'the fake browser is gone');
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('a browser that exits before its port opens fails at once with its code and log', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'cdp-exit-'));
  try {
    const binary = await fakeBrowser(dir, ["import { writeSync } from 'node:fs';", "writeSync(2, 'boom\\n');", 'process.exit(3);']);
    const started = Date.now();
    const error = await launchBrowser(binary, join(dir, 'profile'), { portWaitMs: 5000 }).then(
      () => {
        throw new Error('the early exit did not fail');
      },
      (e) => e,
    );
    assert.ok(Date.now() - started < 2000, 'it does not wait for the port deadline');
    assert.match(error.message, /exited before opening its debugging port \(code 3\)/);
    assert.match(error.message, /boom/);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('the port wait is 30 s and printable replaces control characters', () => {
  assert.equal(PORT_WAIT_MS, 30000);
  assert.equal(printable('a\tb\x1bc\x7f\u0085d'), 'a?b?c??d');
});

test('the target events keep the last 50, with the destroyed target\'s last type and address', async () => {
  await withFakeSocket(async () => {
    const watch = watchTargetCrashes('ws://127.0.0.1:1/devtools/browser/events');
    await tick();
    for (let i = 0; i < 10; i++) {
      watch.socket.emit('Target.targetCreated', { targetInfo: { targetId: `old${i}`, type: 'page', url: `http://old/${i}` } });
    }
    watch.socket.emit('Target.targetCreated', { targetInfo: { targetId: 'abcdefgh1234', type: 'page', url: 'http://x/\x1b[31mred' } });
    const longUrl = 'http://x/' + 'y'.repeat(300);
    watch.socket.emit('Target.targetInfoChanged', { targetInfo: { targetId: 'abcdefgh1234', type: 'page', url: longUrl } });
    watch.socket.emit('Target.targetDestroyed', { targetId: 'abcdefgh1234' });
    for (let i = 0; i < 47; i++) {
      watch.socket.emit('Target.targetCreated', { targetInfo: { targetId: `fill${i}`, type: 'worker', url: `http://fill/${i}` } });
    }
    await tick();
    assert.equal(watch.targetEvents.length, 50);
    const urlPart = (line) => line.split(' ')[4];
    assert.equal(urlPart(watch.targetEvents[0]), 'http://x/?[31mred', 'the first kept event is the oldest of the last 50');
    assert.ok(watch.targetEvents.at(-1).includes('http://fill/46'), 'the last event is kept');
    const changed = watch.targetEvents.find((line) => line.includes(' Target.targetInfoChanged '));
    assert.equal(urlPart(changed), longUrl.slice(0, 120), 'a long address is cut to 120 characters');
    const destroyed = watch.targetEvents.find((line) => line.includes(' Target.targetDestroyed '));
    assert.ok(destroyed.includes(' page '), 'the destroyed target keeps its last type');
    assert.equal(destroyed.split(' ')[3], 'abcdefgh', 'the id is cut to 8 characters');
    assert.equal(urlPart(destroyed), longUrl.slice(0, 120), 'the destroyed target keeps its last address');
    assert.ok(!watch.targetEvents.join('\n').includes('\x1b'), 'no escape byte is left');
    watch.close();
  });
});

test('the process lines name the renderer, the browser and the cgroup pids', async () => {
  const processInfo = [
    { type: 'browser', id: 7000, cpuTime: 1 },
    { type: 'renderer', id: 7011, cpuTime: 2 },
    { type: 'utility', id: 7020, cpuTime: 3 },
  ];
  const directories = new Map([
    ['/proc/7011/task', ['a', 'b', 'c']],
    ['/proc/7011/fd', Array.from({ length: 41 }, (_, i) => String(i))],
    ['/proc/7000/task', Array.from({ length: 23 }, (_, i) => String(i))],
    ['/proc/7000/fd', Array.from({ length: 50 }, (_, i) => String(i))],
  ]);
  const files = new Map([
    ['/proc/7000/limits', 'Max open files            1024                 1048576              files\n'],
    ['/proc/7000/cgroup', '0::/some/scope\n'],
    ['/sys/fs/cgroup/some/scope/pids.current', '12\n'],
    ['/sys/fs/cgroup/some/scope/pids.max', '100\n'],
  ]);
  const read = async (path) => {
    if (directories.has(path)) return directories.get(path);
    if (files.has(path)) return files.get(path);
    const error = new Error(`no ${path}`);
    error.code = 'ENOENT';
    throw error;
  };
  const text = (await processLines(7000, processInfo, read)).join('\n');
  assert.match(text, /renderer pid 7011: 3 threads, 41 fds/);
  assert.match(text, /browser pid 7000: 23 threads, 50 fds \(limit 1024\)/);
  assert.match(text, /cgroup pids: 12 of 100/);
});

test('the process lines still print when every figure is unreadable', async () => {
  const read = async () => {
    const error = new Error('missing');
    error.code = 'ENOENT';
    throw error;
  };
  const text = (await processLines(7000, [{ type: 'renderer', id: 7011 }], read)).join('\n');
  assert.match(text, /renderer pid 7011: unreadable \(ENOENT\) threads, unreadable \(ENOENT\) fds/);
  assert.match(text, /browser pid 7000: unreadable \(ENOENT\) threads, unreadable \(ENOENT\) fds \(limit unreadable \(ENOENT\)\)/);
  assert.match(text, /cgroup pids: unreadable \(ENOENT\) of unreadable \(ENOENT\)/);
});

// memoryPage is a page whose send records each method and answers from the map: a function is awaited, an Error is
// thrown, and a method with no answer gives an empty result.
function memoryPage(answers = {}) {
  const calls = [];
  return {
    calls,
    async send(method) {
      calls.push(method);
      const answer = answers[method];
      if (typeof answer === 'function') return answer();
      if (answer instanceof Error) throw answer;
      return answer ?? {};
    },
  };
}

// stat is a process's stat line: after the command name come the state and the parent pid.
function stat(pid, ppid) {
  return `${pid} (chrome) S ${ppid} 0 0 0\n`;
}

function enoent(path = 'missing') {
  const error = new Error(`no ${path}`);
  error.code = 'ENOENT';
  return error;
}

// procRead answers a fake /proc from a path map; /proc itself lists the distinct pids the map names.
function procRead(files) {
  const map = new Map(files);
  return async (path) => {
    if (path === '/proc') {
      if (map.has(path)) {
        const value = map.get(path);
        if (value instanceof Error) throw value;
        return value;
      }
      return [...new Set([...map.keys()].map((p) => /^\/proc\/(\d+)\//.exec(p)?.[1]).filter(Boolean))];
    }
    const value = map.get(path);
    if (value instanceof Error) throw value;
    if (value === undefined) throw enoent(path);
    return value;
  };
}

test('the memory line names the heap, the DOM counters and each renderer', async () => {
  const page = memoryPage({
    'Performance.getMetrics': {
      metrics: [
        { name: 'JSHeapUsedSize', value: 12345678 },
        { name: 'JSHeapTotalSize', value: 20000000 },
      ],
    },
    'Memory.getDOMCounters': { documents: 4, nodes: 1234, jsEventListeners: 567 },
  });
  const read = procRead([
    ['/proc/100/cmdline', '/browser\u0000--type=browser\u0000'],
    ['/proc/101/cmdline', '/chrome\u0000--type=zygote\u0000'],
    ['/proc/101/stat', stat(101, 100)],
    ['/proc/102/cmdline', '/chrome\u0000--type=renderer\u0000--renderer-client-id=6\u0000'],
    ['/proc/102/stat', stat(102, 101)],
    ['/proc/102/status', 'Name:\tchrome\nVmRSS:\t 1263616 kB\n'],
    ['/proc/103/cmdline', '/chrome\u0000--type=renderer\u0000--renderer-client-id=5\u0000'],
    ['/proc/103/stat', stat(103, 101)],
    ['/proc/103/status', 'VmRSS:\t  143360 kB\n'],
    ['/proc/200/cmdline', '/chrome\u0000--type=renderer\u0000--renderer-client-id=9\u0000'],
    ['/proc/200/stat', stat(200, 1)],
    ['/proc/200/status', 'VmRSS:\t 999 kB\n'],
  ]);
  const line = await memoryLine(page, 'media', { browserPid: 100, read });
  assert.equal(line, 'memory after media: js 11.8/19.1 MB, documents 4, nodes 1234, listeners 567; renderers: client 5 140 MB, client 6 1234 MB');
});

test('a renderer whose command line is rewritten as one space-separated string is found', async () => {
  const page = memoryPage({
    'Performance.getMetrics': {
      metrics: [
        { name: 'JSHeapUsedSize', value: 1048576 },
        { name: 'JSHeapTotalSize', value: 2097152 },
      ],
    },
    'Memory.getDOMCounters': { documents: 1, nodes: 2, jsEventListeners: 3 },
  });
  const read = procRead([
    ['/proc/100/cmdline', '/browser\u0000--type=browser\u0000'],
    ['/proc/101/cmdline', '/chrome\u0000--type=zygote\u0000'],
    ['/proc/101/stat', stat(101, 100)],
    ['/proc/102/cmdline', '/chrome\u0000--type=zygote\u0000'],
    ['/proc/102/stat', stat(102, 101)],
    ['/proc/103/cmdline', '/opt/chrome/chrome --type=renderer --crashpad-handler-pid=3286 --renderer-client-id=5 --lang=en-US\u0000'],
    ['/proc/103/stat', stat(103, 102)],
    ['/proc/103/status', 'VmRSS:\t 204800 kB\n'],
  ]);
  const line = await memoryLine(page, 'rewritten', { browserPid: 100, read });
  assert.match(line, /renderers: client 5 200 MB$/);
});

test('a forced gc is sent before the metrics, and named in the line', async () => {
  const answers = {
    'Performance.getMetrics': { metrics: [] },
    'Memory.getDOMCounters': { documents: 1, nodes: 2, jsEventListeners: 3 },
  };
  const on = memoryPage(answers);
  const read = procRead([]);
  const line = await memoryLine(on, 'gc', { gc: true, read });
  assert.ok(on.calls.includes('HeapProfiler.collectGarbage'));
  assert.ok(on.calls.indexOf('HeapProfiler.collectGarbage') < on.calls.indexOf('Performance.getMetrics'));
  assert.match(line, /^memory after gc \(after gc\): /);
  const off = memoryPage(answers);
  await memoryLine(off, 'gc', { read });
  assert.ok(!off.calls.includes('HeapProfiler.collectGarbage'));
});

test('a call that never answers times out and the rest still prints', async () => {
  const page = memoryPage({
    'Performance.getMetrics': () => new Promise(() => {}),
    'Memory.getDOMCounters': () => new Promise(() => {}),
  });
  const read = procRead([
    ['/proc/100/cmdline', '/browser\u0000--type=browser\u0000'],
    ['/proc/101/cmdline', '/chrome\u0000--type=renderer\u0000--renderer-client-id=5\u0000'],
    ['/proc/101/stat', stat(101, 100)],
    ['/proc/101/status', 'VmRSS:\t143360 kB\n'],
  ]);
  const started = Date.now();
  const line = await memoryLine(page, 'slow', { browserPid: 100, read, timeoutMs: 200 });
  assert.ok(Date.now() - started < 2000);
  assert.match(line, /js unavailable \(timeout\)/);
  assert.match(line, /dom unavailable \(timeout\)/);
  assert.match(line, /renderers: client 5 140 MB/);
});

test('a control character in an error is replaced', async () => {
  const page = memoryPage({
    'Performance.getMetrics': new Error('Cannot find context with specified id\x1b[31m'),
    'Memory.getDOMCounters': { documents: 4, nodes: 1234, jsEventListeners: 567 },
  });
  const line = await memoryLine(page, 'escape', { read: procRead([]) });
  assert.ok(line.includes('js unavailable (Cannot find context with specified id?[31m)'));
  assert.ok(!line.includes('\x1b'));
});

test('an unreadable proc says so, and a browser with no renderer says none', async () => {
  const page = memoryPage({
    'Performance.getMetrics': {
      metrics: [
        { name: 'JSHeapUsedSize', value: 0 },
        { name: 'JSHeapTotalSize', value: 0 },
      ],
    },
    'Memory.getDOMCounters': { documents: 0, nodes: 0, jsEventListeners: 0 },
  });
  const unreadable = procRead([['/proc', enoent('/proc')]]);
  assert.match(await memoryLine(page, 'noproc', { browserPid: 100, read: unreadable }), /renderers: unavailable \(ENOENT\)$/);
  const none = procRead([['/proc/100/cmdline', '/browser\u0000--type=browser\u0000']]);
  assert.match(await memoryLine(page, 'norenderer', { browserPid: 100, read: none }), /renderers: none found under browser pid 100$/);
});

test('a memory line without a browser pid says so instead of none found', async () => {
  const page = memoryPage({
    'Performance.getMetrics': {
      metrics: [
        { name: 'JSHeapUsedSize', value: 0 },
        { name: 'JSHeapTotalSize', value: 0 },
      ],
    },
    'Memory.getDOMCounters': { documents: 0, nodes: 0, jsEventListeners: 0 },
  });
  assert.match(await memoryLine(page, 'nobrowser', { read: procRead([]) }), /renderers: no browser pid$/);
});

test('a renderer that vanishes mid-read is skipped', async () => {
  const page = memoryPage({
    'Performance.getMetrics': {
      metrics: [
        { name: 'JSHeapUsedSize', value: 1048576 },
        { name: 'JSHeapTotalSize', value: 2097152 },
      ],
    },
    'Memory.getDOMCounters': { documents: 1, nodes: 2, jsEventListeners: 3 },
  });
  const read = procRead([
    ['/proc/100/cmdline', '/browser\u0000--type=browser\u0000'],
    ['/proc/101/cmdline', '/chrome\u0000--type=renderer\u0000--renderer-client-id=6\u0000'],
    ['/proc/101/stat', stat(101, 100)],
    ['/proc/101/status', 'VmRSS:\t1263616 kB\n'],
    ['/proc/102/cmdline', '/chrome\u0000--type=renderer\u0000--renderer-client-id=5\u0000'],
    ['/proc/102/stat', stat(102, 100)],
  ]);
  const line = await memoryLine(page, 'vanish', { browserPid: 100, read });
  assert.match(line, /renderers: client 6 1234 MB$/);
  assert.ok(!line.includes('client 5'));
});

// targetSocket is a fake browser socket for targetLines: answers by method (a function gets the params and the session),
// and every call recorded with its session.
function targetSocket(answers) {
  const calls = [];
  let closed = false;
  return {
    calls,
    get closed() {
      return closed;
    },
    async send(method, params, sessionId) {
      calls.push({ method, sessionId });
      const answer = answers[method];
      if (typeof answer === 'function') return answer(params, sessionId);
      if (answer instanceof Error) throw answer;
      return answer ?? {};
    },
    close() {
      closed = true;
    },
  };
}

test('a target line names each page, frame and worker by its path, after its own forced gc', async () => {
  const socket = targetSocket({
    'Target.getTargets': {
      targetInfos: [
        { targetId: 'b', type: 'browser', url: '' },
        { targetId: 'p', type: 'page', url: 'https://drive.test/files/abc?token=secret#x' },
        { targetId: 'f', type: 'iframe', url: 'blob:https://drive.test/0f1e' },
        { targetId: 's', type: 'service_worker', url: 'https://drive.test/sw.js' },
        { targetId: 'o', type: 'other', url: 'https://drive.test/' },
      ],
    },
    'Target.attachToTarget': ({ targetId }) => ({ sessionId: `s-${targetId}` }),
    'Performance.getMetrics': (_, sessionId) => ({
      metrics: [
        { name: 'Documents', value: sessionId === 's-p' ? 12 : 1 },
        { name: 'JSEventListeners', value: 34 },
        { name: 'JSHeapUsedSize', value: 3 * 1048576 },
        { name: 'Nodes', value: 567 },
      ],
    }),
    'Runtime.getHeapUsage': { usedSize: 1572864, totalSize: 4194304 },
  });
  const lines = await targetLines('q4', { connect: async () => socket, mainTargetId: 'p', gcRounds: 2 });
  assert.match(lines[0], /^targets after q4: 3, gc x2, \d+ ms$/);
  assert.deepEqual(lines.slice(1), [
    '  page (main) /files/abc: documents 12, listeners 34, js 3.0 MB, nodes 567',
    'WARN memory after q4: 3.0 MB JS, 12 documents after gc',
    '  iframe blob:: documents 1, listeners 34, js 3.0 MB, nodes 567',
    '  service_worker /sw.js: js 1.5 MB',
  ]);
  for (const sessionId of ['s-p', 's-f', 's-s']) {
    const own = socket.calls.filter((c) => c.sessionId === sessionId).map((c) => c.method);
    assert.deepEqual(own.slice(0, 2), ['HeapProfiler.collectGarbage', 'HeapProfiler.collectGarbage']);
  }
  assert.ok(socket.calls.some((c) => c.method === 'Target.detachFromTarget'));
  assert.ok(socket.closed);
  assert.ok(!lines.join('\n').includes('secret'));
});

test('a target that cannot be read says so, and the lines never throw', async () => {
  const socket = targetSocket({
    'Target.getTargets': { targetInfos: [{ targetId: 'p', type: 'page', url: 'about:blank' }, { targetId: 'q', type: 'page', url: 'https://drive.test/' }] },
    'Target.attachToTarget': ({ targetId }) => (targetId === 'p' ? { sessionId: 's-p' } : Promise.reject(new Error('No target with given id found\x1b'))),
    'Performance.getMetrics': () => new Promise(() => {}),
  });
  const lines = await targetLines('slow', { connect: async () => socket, gcRounds: 0, timeoutMs: 100 });
  assert.match(lines[0], /^targets after slow: 2, gc x0, \d+ ms$/);
  assert.deepEqual(lines.slice(1), ['  page about:blank: unavailable (timeout)', '  page /: unavailable (No target with given id found?)']);
  assert.deepEqual(await targetLines('gone', { connect: async () => Promise.reject(new Error('refused')) }), ['targets after gone: unavailable (refused)']);
});

test('the main page warns only past 40 MB of JS or 8 documents, and only after a gc', async () => {
  const MB = 1048576;
  assert.equal(memoryWarning('w2', 39.9 * MB, 8), null);
  assert.equal(memoryWarning('w2', 40.1 * MB, 8), 'WARN memory after w2: 40.1 MB JS, 8 documents after gc');
  assert.equal(memoryWarning('w2', 10 * MB, 9), 'WARN memory after w2: 10.0 MB JS, 9 documents after gc');
  const answers = {
    'Target.getTargets': { targetInfos: [{ targetId: 'p', type: 'page', url: 'https://drive.test/files' }, { targetId: 'q', type: 'page', url: 'https://drive.test/s/x' }] },
    'Target.attachToTarget': ({ targetId }) => ({ sessionId: `s-${targetId}` }),
    'Performance.getMetrics': { metrics: [{ name: 'Documents', value: 30 }, { name: 'JSEventListeners', value: 1 }, { name: 'JSHeapUsedSize', value: 500 * MB }, { name: 'Nodes', value: 1 }] },
  };
  const collected = await targetLines('mp1', { connect: async () => targetSocket(answers), mainTargetId: 'p' });
  assert.deepEqual(collected.filter((l) => l.startsWith('WARN')), ['WARN memory after mp1: 500.0 MB JS, 30 documents after gc']);
  assert.match(collected[0], /, gc x3, /);
  const off = await targetLines('mp1', { connect: async () => targetSocket(answers), mainTargetId: 'p', gcRounds: 0 });
  assert.ok(!off.some((l) => l.startsWith('WARN')));
});

test('a target path drops the host, the query and the fragment', () => {
  assert.equal(targetPath('https://drive.test/s/tok/x?a=1#b'), '/s/tok/x');
  assert.equal(targetPath('data:text/html,<p>hi</p>'), 'data:');
  assert.equal(targetPath('about:srcdoc'), 'about:srcdoc');
  assert.equal(targetPath(''), '(no address)');
});


// processStub speaks only the two debugging endpoints launchBrowser probes, then stays alive with a child process.
async function processStub(dir) {
  const binary = await fakeBrowser(dir, [
    "import { spawn } from 'node:child_process';",
    "import { writeFileSync } from 'node:fs';",
    "import { createServer } from 'node:http';",
    "const port = Number(process.argv.find((arg) => arg.startsWith('--remote-debugging-port='))?.split('=')[1]);",
    "const child = spawn(process.execPath, ['-e', 'setInterval(() => {}, 1000)']);",
    `writeFileSync(${JSON.stringify(join(dir, 'browser.pid'))}, String(process.pid));`,
    `writeFileSync(${JSON.stringify(join(dir, 'child.pid'))}, String(child.pid));`,
    "createServer((req, res) => { res.setHeader('content-type', 'application/json'); res.end(req.url === '/json/version' ? JSON.stringify({ webSocketDebuggerUrl: 'ws://127.0.0.1/devtools/browser/stub' }) : JSON.stringify([{ type: 'page', webSocketDebuggerUrl: 'ws://127.0.0.1/devtools/page/stub' }])); }).listen(port, '127.0.0.1');",
    'setInterval(() => {}, 1000);',
  ]);
  return binary;
}

async function waitForFile(path) {
  for (let i = 0; i < 100; i++) {
    try { return (await readFile(path, 'utf8')).trim(); } catch { await tick(); }
  }
  throw new Error(`timed out waiting for ${path}`);
}

async function waitGone(pid) {
  for (let i = 0; i < 100; i++) {
    try { process.kill(Number(pid), 0); } catch (e) { if (e.code === 'ESRCH') return; throw e; }
    await tick();
  }
  assert.fail(`process ${pid} is still alive`);
}

test('killBrowser kills the stub browser and its child process', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'cdp-group-kill-'));
  try {
    const binary = await processStub(dir);
    const launch = await launchBrowser(binary, join(dir, 'profile'));
    const browserPid = await waitForFile(join(dir, 'browser.pid'));
    const childPid = await waitForFile(join(dir, 'child.pid'));
    killBrowser(launch.proc);
    await once(launch.proc, 'exit');
    await Promise.all([waitGone(browserPid), waitGone(childPid)]);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('the process exit hook kills a registered browser group', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'cdp-exit-hook-'));
  try {
    const binary = await processStub(dir);
    const setpriv = join(dir, 'setpriv');
    await writeFile(setpriv, '#!/bin/sh\nif [ "$1" = "--help" ]; then echo --pdeathsig; exit 0; fi\nshift 3\nexec "$@"\n');
    await chmod(setpriv, 0o755);
    const helper = spawn(process.execPath, ['--input-type=module', '-e', `import { launchBrowser } from ${JSON.stringify(new URL('./cdp.mjs', import.meta.url).href)}; await launchBrowser(${JSON.stringify(binary)}, ${JSON.stringify(join(dir, 'profile'))}); process.exit(0);`], { stdio: 'ignore', env: { ...process.env, PATH: `${dir}:${process.env.PATH}` } });
    await once(helper, 'exit');
    const browserPid = await waitForFile(join(dir, 'browser.pid'));
    const childPid = await waitForFile(join(dir, 'child.pid'));
    await Promise.all([waitGone(browserPid), waitGone(childPid)]);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('setpriv pdeathsig kills a stub when its launching node process is SIGKILLed', { skip: !supportsPdeathsig() }, async () => {
  const dir = await mkdtemp(join(tmpdir(), 'cdp-pdeathsig-'));
  try {
    const binary = await processStub(dir);
    const helper = spawn(process.execPath, ['--input-type=module', '-e', `import { launchBrowser } from ${JSON.stringify(new URL('./cdp.mjs', import.meta.url).href)}; await launchBrowser(${JSON.stringify(binary)}, ${JSON.stringify(join(dir, 'profile'))}); setInterval(() => {}, 1000);`], { stdio: 'ignore' });
    const browserPid = await waitForFile(join(dir, 'browser.pid'));
    const childPid = await waitForFile(join(dir, 'child.pid'));
    helper.kill('SIGKILL');
    await once(helper, 'exit');
    await waitGone(browserPid);
    try { process.kill(-Number(browserPid), 'SIGKILL'); } catch (e) { if (e.code !== 'ESRCH') throw e; }
    await waitGone(childPid);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('the stale-run sweep kills dead-run browsers and preserves live and fresh directories', { skip: procNamespaceSkip }, async () => {
  const root = await mkdtemp(join(tmpdir(), 'cdp-sweep-'));
  let liveRun;
  try {
    const deadDir = join(root, 'selfcloud-e2e-dead');
    const liveDir = join(root, 'selfcloud-e2e-live');
    const freshDir = join(root, 'selfcloud-e2e-fresh');
    await Promise.all([mkdir(deadDir), mkdir(liveDir), mkdir(freshDir)]);
    const fakeRun = join(liveDir, 'run.mjs');
    await writeFile(fakeRun, 'setInterval(() => {}, 1000);\n');
    liveRun = spawn(process.execPath, [fakeRun], { stdio: 'ignore' });
    const liveRunExit = once(liveRun, 'exit');
    await once(liveRun, 'spawn');
    const procStat = await readFile(`/proc/${liveRun.pid}/stat`, 'utf8');
    const fields = procStat.slice(procStat.lastIndexOf(')') + 1).trim().split(/\s+/);
    const liveStartTime = fields[19];
    await writeFile(join(deadDir, 'run.pid'), `99999999\n1\n${resolve(fakeRun)}\n`);
    await writeFile(join(liveDir, 'run.pid'), `${liveRun.pid}\n${liveStartTime}\n${resolve(fakeRun)}\n`);
    const stub = (dir) => spawn(process.execPath, ['-e', 'setInterval(() => {}, 1000)', '--', '--user-data-dir=' + join(dir, 'chrome-profile')], { stdio: 'ignore' });
    const deadBrowser = stub(deadDir);
    const deadExit = once(deadBrowser, 'exit');
    const liveBrowser = stub(liveDir);
    const liveBrowserExit = once(liveBrowser, 'exit');
    const freshBrowser = stub(freshDir);
    const freshBrowserExit = once(freshBrowser, 'exit');
    const swept = await sweepStaleRuns(root, { log: () => {} });
    assert.deepEqual(swept, [deadDir]);
    await deadExit;
    assert.ok(await readFile(join(liveDir, 'run.pid')));
    assert.doesNotThrow(() => process.kill(liveBrowser.pid, 0));
    assert.doesNotThrow(() => process.kill(freshBrowser.pid, 0));
    assert.ok((await readdir(root)).includes('selfcloud-e2e-fresh'));
    assert.ok(await readFile(join(freshDir, 'run.pid')).then(() => false, () => true));
    for (const proc of [liveBrowser, freshBrowser, liveRun]) proc.kill('SIGKILL');
    await Promise.all([liveBrowserExit, freshBrowserExit, liveRunExit]);
  } finally {
    liveRun?.kill('SIGKILL');
    await rm(root, { recursive: true, force: true });
  }
});
