// SPDX-License-Identifier: AGPL-3.0-or-later
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { normalizeLineEndings } from './normalize-line-endings.mjs';

const desktopDir = fileURLToPath(new URL('../', import.meta.url));

execFileSync(process.execPath, ['scripts/generate-third-party-notices.mjs', '--check'], {
  cwd: desktopDir,
  stdio: 'inherit',
});

test('normalizes CRLF notices to LF before checking', () => {
  assert.equal(normalizeLineEndings('# Notices\r\n\r\nText\r\n'), '# Notices\n\nText\n');
});
