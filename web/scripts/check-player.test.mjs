// SPDX-License-Identifier: AGPL-3.0-or-later
// Runs check-player.mjs on small fixture folders, not the real one. Run it with: node --test scripts/check-player.test.mjs
import { after, test } from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { appendFileSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const checker = fileURLToPath(new URL('./check-player.mjs', import.meta.url));

const made = [];
after(() => {
  for (const d of made) rmSync(d, { recursive: true, force: true });
});

const BUILD = { 'umd/avplayer.js': 'var AVPlayer;\n', 'decode/mpeg4-simd.wasm': '\x00asm\x01\x00\x00\x00', BUILDINFO: 'built\n' };
const OWN = ['SOURCES.md', 'COPYING.GPLv3', 'COPYING.LGPLv3', 'COPYING.LGPLv2.1', 'LICENSE.assjs'];
const sha = (text) => createHash('sha256').update(text).digest('hex');

// fixture writes a good folder: the build's files, a SHA256SUMS of them (plus any extra lines), and our own files.
function fixture(extraLines = []) {
  const dir = mkdtempSync(join(tmpdir(), 'check-player-'));
  made.push(dir);
  const lines = [];
  for (const [name, text] of Object.entries(BUILD)) {
    mkdirSync(dirname(join(dir, name)), { recursive: true });
    writeFileSync(join(dir, name), text);
    lines.push(`${sha(text)}  ${name}`);
  }
  writeFileSync(join(dir, 'SHA256SUMS'), [...lines, ...extraLines].join('\n') + '\n');
  for (const name of OWN) writeFileSync(join(dir, name), `${name}\n`);
  return dir;
}

function check(dir) {
  return spawnSync(process.execPath, [checker], { env: { ...process.env, SELFCLOUD_CHECK_PLAYER: dir }, encoding: 'utf8' });
}

test('a folder that is the build plus our own files passes', () => {
  const r = check(fixture());
  assert.equal(r.status, 0, r.stdout + r.stderr);
  assert.match(r.stdout, /3 build files and 6 of our own/);
});

test('a changed byte fails, naming the file', () => {
  const dir = fixture();
  appendFileSync(join(dir, 'umd/avplayer.js'), ' ');
  const r = check(dir);
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.match(r.stderr, /^umd\/avplayer\.js: sha256 is [0-9a-f]{64}, SHA256SUMS says/m);
});

test('a missing build file fails, naming it', () => {
  const dir = fixture();
  rmSync(join(dir, 'decode/mpeg4-simd.wasm'));
  const r = check(dir);
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.match(r.stderr, /^decode\/mpeg4-simd\.wasm: listed in SHA256SUMS but missing$/m);
});

test('an extra file fails, naming it', () => {
  const dir = fixture();
  writeFileSync(join(dir, 'umd/extra.js'), 'x');
  const r = check(dir);
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.match(r.stderr, /^umd\/extra\.js: neither in SHA256SUMS nor one of our own files$/m);
});

test('a missing file of our own fails, naming it', () => {
  const dir = fixture();
  rmSync(join(dir, 'SOURCES.md'));
  const r = check(dir);
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.match(r.stderr, /^SOURCES\.md: missing/m);
});

test('a manifest path with a ".." segment or a leading "/" fails', () => {
  const r = check(fixture([`${sha('x')}  ../frame.js`, `${sha('x')}  /etc/hostname`]));
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.match(r.stderr, /^SHA256SUMS: \.\.\/frame\.js leaves the folder$/m);
  assert.match(r.stderr, /^SHA256SUMS: \/etc\/hostname leaves the folder$/m);
});
