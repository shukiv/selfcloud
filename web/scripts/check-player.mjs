// SPDX-License-Identifier: AGPL-3.0-or-later
// Checks that the in-browser decoder's folder (public/player/lm-1.4.0/, decision 269) is exactly the vendored build plus
// our own files. Every file SHA256SUMS lists must be there with the same sha256, and every other file must be one of our
// own: the manifest itself, SOURCES.md and the licence texts. A path in the manifest that climbs out of the folder (a ".."
// segment or a leading "/") fails before any file is read. Run by npm run check.
import { createHash } from 'node:crypto';
import { readdir, readFile } from 'node:fs/promises';
import { join, relative, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

// SELFCLOUD_CHECK_PLAYER names another folder; check-player.test.mjs uses it with fixtures. npm run check leaves it unset.
const folder = process.env.SELFCLOUD_CHECK_PLAYER ?? fileURLToPath(new URL('../public/player/lm-1.4.0/', import.meta.url));
const MANIFEST = 'SHA256SUMS';
// Our own files beside the build. Each must be there, and none is in the build's manifest.
const OWN = ['SOURCES.md', 'COPYING.GPLv3', 'COPYING.LGPLv3', 'COPYING.LGPLv2.1', 'LICENSE.assjs'];

const problems = [];

// files lists the folder's files by their path inside it, with "/" between the parts. Anything that is neither a file
// nor a folder (a link, say) is a problem: the server would serve what it points at, which no sum covers.
async function files(dir) {
  const out = [];
  for (const entry of await readdir(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    const name = relative(folder, path).split(sep).join('/');
    if (entry.isDirectory()) out.push(...(await files(path)));
    else if (entry.isFile()) out.push(name);
    else problems.push(`${name}: not a regular file`);
  }
  return out;
}

// The manifest is sha256sum's own output: 64 hex digits, a space, a space or "*", and the path.
const sums = new Map();
let manifest = '';
try {
  manifest = await readFile(join(folder, MANIFEST), 'utf8');
} catch {
  problems.push(`${MANIFEST} is missing`);
}
for (const line of manifest.split('\n')) {
  if (line === '') continue;
  const m = line.match(/^([0-9a-f]{64}) [ *](.+)$/);
  if (!m) {
    problems.push(`${MANIFEST}: a line is not "<sha256>  <path>": ${line}`);
    continue;
  }
  const [, sum, name] = m;
  if (name.startsWith('/') || name.split('/').includes('..')) {
    problems.push(`${MANIFEST}: ${name} leaves the folder`);
    continue;
  }
  sums.set(name, sum);
}
if (manifest !== '' && sums.size === 0) problems.push(`${MANIFEST} lists no file`);

let present = [];
try {
  present = await files(folder);
} catch {
  problems.push(`${folder} is missing`);
}
const have = new Set(present);
for (const [name, sum] of sums) {
  if (!have.has(name)) {
    problems.push(`${name}: listed in ${MANIFEST} but missing`);
    continue;
  }
  const got = createHash('sha256').update(await readFile(join(folder, name))).digest('hex');
  if (got !== sum) problems.push(`${name}: sha256 is ${got}, ${MANIFEST} says ${sum}`);
}
for (const name of OWN) {
  if (!have.has(name)) problems.push(`${name}: missing (our own file beside the build)`);
}
const allowed = new Set([MANIFEST, ...OWN]);
for (const name of present) {
  if (!sums.has(name) && !allowed.has(name)) problems.push(`${name}: neither in ${MANIFEST} nor one of our own files`);
}

if (problems.length > 0) {
  console.error(problems.join('\n'));
  process.exit(1);
}
console.log(`player folder matches its manifest: ${sums.size} build files and ${OWN.length + 1} of our own`);
