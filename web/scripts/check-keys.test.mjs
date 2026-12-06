// SPDX-License-Identifier: AGPL-3.0-or-later
// Runs check-keys.mjs on a probe source folder, not the real source. Run it with: node --test scripts/check-keys.test.mjs
import { after, test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const checker = fileURLToPath(new URL('./check-keys.mjs', import.meta.url));

const made = [];
after(() => {
  for (const d of made) rmSync(d, { recursive: true, force: true });
});

function probe(text) {
  const dir = mkdtempSync(join(tmpdir(), 'check-keys-'));
  made.push(dir);
  writeFileSync(join(dir, 'Probe.tsx'), text);
  return dir;
}

function check(dir) {
  return spawnSync(process.execPath, [checker], {
    env: { ...process.env, SELFCLOUD_CHECK_KEYS_SRC: dir },
    encoding: 'utf8',
  });
}

// Every translator the code uses is read, in both quote styles, and both branches of a ternary are keys.
test('a key in every translator, in both quote styles and in a ternary, is found and its missing text reported', () => {
  const dir = probe(`
const a = t('probe.missing.single');
const b = at("probe.missing.double");
const c = common(flag ? 'probe.missing.yes' : "probe.missing.no");
const d = mt(\`probe.missing.template\`);
const e = tp('probe.missing.plural', 2);
`);
  const r = check(dir);
  assert.equal(r.status, 1, r.stdout + r.stderr);
  for (const k of ['probe.missing.single', 'probe.missing.double', 'probe.missing.yes', 'probe.missing.no', 'probe.missing.template']) {
    assert.match(r.stderr, new RegExp(k.replace(/\./g, '\\.')));
  }
});

// A literal key that is in the English catalogue passes, whichever translator reads it.
test('a key with English text passes in every translator', () => {
  const dir = probe(`
const a = t('app.loading');
const b = at("files.retry");
const c = common(flag ? 'common.back' : "common.loadMore");
`);
  const r = check(dir);
  assert.equal(r.status, 0, r.stdout + r.stderr);
});
