// SPDX-License-Identifier: AGPL-3.0-or-later

// Unit tests for the page's dialog, crash and timeout handling (cdp.mjs). A fake socket stands in for the browser, so the
// test needs no Chrome: the test emits the browser's events and answers the calls itself.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { connect } from 'node:net';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { closeServer, formatCrashDumps, listCrashDumps, Page, readCrashKeys, watchTargetCrashes } from './cdp.mjs';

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
