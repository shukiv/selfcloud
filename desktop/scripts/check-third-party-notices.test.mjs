// SPDX-License-Identifier: AGPL-3.0-or-later
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const desktopDir = fileURLToPath(new URL('../', import.meta.url));

execFileSync(process.execPath, ['scripts/generate-third-party-notices.mjs', '--check'], {
  cwd: desktopDir,
  stdio: 'inherit',
});
