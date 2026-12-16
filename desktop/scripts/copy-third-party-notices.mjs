// SPDX-License-Identifier: AGPL-3.0-or-later
import { copyFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const desktopDir = fileURLToPath(new URL('../', import.meta.url));
await copyFile(
  join(desktopDir, 'THIRD_PARTY_NOTICES.md'),
  join(desktopDir, 'frontend', 'dist', 'THIRD_PARTY_NOTICES.md'),
);
