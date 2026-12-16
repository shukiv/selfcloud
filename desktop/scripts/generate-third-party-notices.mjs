// SPDX-License-Identifier: AGPL-3.0-or-later
import { execFileSync } from 'node:child_process';
import { readFile, readdir, writeFile } from 'node:fs/promises';
import { isAbsolute, join, relative, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { normalizeLineEndings } from './normalize-line-endings.mjs';

const desktopDir = fileURLToPath(new URL('../', import.meta.url));
const frontendDir = join(desktopDir, 'frontend');
const outputPath = join(desktopDir, 'THIRD_PARTY_NOTICES.md');
const allowed = new Set([
  'MIT', 'BSD-2-Clause', 'BSD-3-Clause', 'Apache-2.0', 'ISC', 'MPL-2.0', 'Zlib',
  'Unlicense', '0BSD', 'BlueOak-1.0.0', 'CC0-1.0',
]);

const overridesDir = join(desktopDir, 'scripts', 'licence-overrides');

function parseJSONStream(input) {
  const values = [];
  let start = -1;
  let depth = 0;
  let inString = false;
  let escaped = false;
  for (let index = 0; index < input.length; index += 1) {
    const character = input[index];
    if (start < 0) {
      if (character === '{') {
        start = index;
        depth = 1;
      }
      continue;
    }
    if (inString) {
      if (escaped) escaped = false;
      else if (character === '\\') escaped = true;
      else if (character === '"') inString = false;
      continue;
    }
    if (character === '"') inString = true;
    else if (character === '{') depth += 1;
    else if (character === '}') {
      depth -= 1;
      if (depth === 0) {
        values.push(JSON.parse(input.slice(start, index + 1)));
        start = -1;
      }
    }
  }
  if (start >= 0) throw new Error('go list returned incomplete JSON');
  return values;
}

function idsFromExpression(value) {
  return value.split(/\s+(?:OR|AND)\s+/).map((id) => id.trim()).filter(Boolean);
}

function ensureAllowed(name, licence) {
  const ids = idsFromExpression(licence);
  if (ids.length === 0 || ids.some((id) => !allowed.has(id))) {
    throw new Error(`${name}: licence ${licence || 'UNKNOWN'} is not allowed; ask before adding it`);
  }
}

async function candidateFiles(dir) {
  const names = await readdir(dir);
  return names.filter((name) => /^(license|licence|copying|notice)(\.|$)/i.test(name)).sort();
}

async function readLicenseFiles(dir, packageName, version, metadataLicense) {
  const files = await candidateFiles(dir);
  const licenseFiles = files.filter((name) => !/^notice(\.|$)/i.test(name));
  let licenseText = '';
  if (licenseFiles.length > 0) {
    licenseText = (await Promise.all(licenseFiles.map(async (name) => {
      return `#### ${name}\n\n${(await readFile(join(dir, name), 'utf8')).trim()}`;
    }))).join('\n\n');
  } else {
    const overrideName = `${packageName.replaceAll('/', '__')}@${version}.txt`;
    let override;
    try {
      override = await readFile(join(overridesDir, overrideName), 'utf8');
    } catch {
      override = '';
    }
    if (override) {
      const [sourceLine = '', ...body] = override.split(/\r?\n/);
      if (!sourceLine.startsWith('Source: ')) throw new Error(`${overrideName}: first line must identify the source URL and version`);
      const noteIndex = body.findIndex((line) => line.startsWith('Note: '));
      const sourceNote = noteIndex >= 0 ? body[noteIndex].slice('Note: '.length) : '';
      if (noteIndex >= 0) body.splice(noteIndex, 1);
      licenseText = body.join('\n').trim();
      if (!licenseText) throw new Error(`${overrideName}: licence text is missing`);
      metadataLicense = `${metadataLicense}${sourceNote ? `\n${sourceNote}` : ''}`;
    }
  }
  if (!licenseText) throw new Error(`${packageName}@${version}: licence text is missing`);
  const notices = await Promise.all(files.filter((name) => /^notice(\.|$)/i.test(name)).map(async (name) => {
    return `#### ${name}\n\n${(await readFile(join(dir, name), 'utf8')).trim()}`;
  }));
  return { licenseText, notices, license: metadataLicense };
}

function detectGoLicense(text, name) {
  const ids = [];
  if (/MIT License|MIT LICENSE|Permission is hereby granted to any person obtaining a copy/i.test(text)) ids.push('MIT');
  if (/Apache License|Apache license|Licensed under the Apache License/i.test(text)) ids.push('Apache-2.0');
  if (/ISC License|ISC licence/i.test(text)) ids.push('ISC');
  if (/Mozilla Public License[^\n]*2\.0|MPL-2\.0/i.test(text)) ids.push('MPL-2.0');
  if (/Zlib License|zlib\/libpng License/i.test(text)) ids.push('Zlib');
  if (/This is free and unencumbered software|The Unlicense/i.test(text)) ids.push('Unlicense');
  if (/Zero-Clause BSD|0BSD/i.test(text)) ids.push('0BSD');
  if (/Blue Oak Model License|BlueOak-1\.0\.0/i.test(text)) ids.push('BlueOak-1.0.0');
  if (/Creative Commons Zero|CC0-1\.0/i.test(text)) ids.push('CC0-1.0');
  if (/Redistribution and use in source and binary forms/i.test(text)) {
    const conditions = text.match(/^\s*(?:\d+\.|\*\s|\*\s+|\s+\*)/gm) ?? [];
    const normalized = text.replace(/\s+/g, ' ');
    ids.push(/neither the name of|names of its contributors may be used/i.test(normalized) || conditions.length >= 3 ? 'BSD-3-Clause' : 'BSD-2-Clause');
  }
  const distinct = [...new Set(ids)];
  if (distinct.length === 0) throw new Error(`${name}: could not identify licence from module text`);
  return distinct.join(' AND ');
}

async function goModules() {
  const workspaceRoot = resolve(desktopDir, '..');
  const modules = new Map();
  for (const target of ['linux', 'windows', 'darwin']) {
    const output = execFileSync('go', ['list', '-deps', '-json', './...'], {
      cwd: desktopDir,
      encoding: 'utf8',
      env: { ...process.env, GOOS: target },
    });
    for (const pkg of parseJSONStream(output)) {
      const module = pkg.Module;
      if (!module?.Path || !module.Version) continue;
      const sourceDir = module.Replace?.Dir ?? module.Dir;
      const local = relative(workspaceRoot, sourceDir);
      if (module.Replace?.Dir && local !== '..' && !local.startsWith(`..${sep}`) && !isAbsolute(local)) continue;
      modules.set(`${module.Path}@${module.Version}`, { name: module.Path, version: module.Version, dir: sourceDir });
    }
  }
  return [...modules.values()].sort((a, b) => a.name.localeCompare(b.name) || a.version.localeCompare(b.version));
}

async function npmPackages() {
  const lock = JSON.parse(await readFile(join(frontendDir, 'package-lock.json'), 'utf8'));
  const packages = [];
  for (const [key, entry] of Object.entries(lock.packages ?? {})) {
    // Match npm --omit=dev, which also omits devOptional packages.
    if (!key || entry.dev || entry.devOptional) continue;
    const packageDir = join(frontendDir, key);
    const pkg = JSON.parse(await readFile(join(packageDir, 'package.json'), 'utf8'));
    const license = typeof pkg.license === 'string' ? pkg.license.replace(/\s+(OR|AND)\s+/g, ' $1 ') : pkg.license?.type ?? 'UNKNOWN';
    ensureAllowed(`${pkg.name}@${pkg.version}`, license);
    const files = await readLicenseFiles(packageDir, pkg.name, pkg.version, license);
    packages.push({ name: pkg.name, version: pkg.version, license, ...files });
  }
  return packages.sort((a, b) => a.name.localeCompare(b.name) || a.version.localeCompare(b.version));
}

async function goEntries() {
  const entries = [];
  for (const module of await goModules()) {
    const names = await candidateFiles(module.dir);
    const licenseFiles = names.filter((name) => !/^notice(\.|$)/i.test(name));
    if (licenseFiles.length === 0) throw new Error(`${module.name}@${module.version}: licence text is missing`);
    const texts = await Promise.all(licenseFiles.map((name) => readFile(join(module.dir, name), 'utf8')));
    const licenseText = texts.join('\n\n').trim();
    const noticeNames = names.filter((name) => /^notice(\.|$)/i.test(name));
    const notices = await Promise.all(noticeNames.map(async (name) => `#### ${name}\n\n${(await readFile(join(module.dir, name), 'utf8')).trim()}`));
    const license = detectGoLicense(licenseText, `${module.name}@${module.version}`);
    ensureAllowed(`${module.name}@${module.version}`, license);
    entries.push({ ...module, license, licenseText: licenseFiles.map((name, index) => `#### ${name}\n\n${texts[index].trim()}`).join('\n\n'), notices });
  }
  return entries;
}

async function goRuntimeEntry() {
  const goroot = execFileSync('go', ['env', 'GOROOT'], { cwd: desktopDir, encoding: 'utf8' }).trim();
  const files = [];
  for (const name of ['LICENSE', 'PATENTS']) {
    try {
      const text = await readFile(join(goroot, name), 'utf8');
      files.push(`#### ${name}\n\n${text.trim()}`);
    } catch (error) {
      if (name === 'LICENSE' || error.code !== 'ENOENT') {
        throw new Error(`read Go runtime licence file ${join(goroot, name)}: ${error.message}`, { cause: error });
      }
    }
  }
  const license = 'BSD-3-Clause';
  ensureAllowed('Go runtime and standard library', license);
  return {
    name: 'Go runtime and standard library',
    license,
    description: 'This is the licence of the Go toolchain that builds this application.',
    licenseText: files.join('\n\n'),
    notices: [],
  };
}

function section({ name, version, license, licenseText, notices, description }) {
  const [licenceID, ...metadataNotes] = license.split('\n');
  return `## ${name}${version ? ` ${version}` : ''}\n\n- Licence: ${licenceID}\n${metadataNotes.map((note) => `- ${note}`).join('\n')}\n\n${description ? `${description}\n\n` : ''}${licenseText}\n${notices.length ? `\n### NOTICE files\n\n${notices.join('\n\n')}\n` : ''}`;
}

async function generate() {
  const [goRuntime, go, npm] = await Promise.all([goRuntimeEntry(), goEntries(), npmPackages()]);
  const lines = [
    '# Third-party notices',
    '',
    'This desktop application includes third-party software. The Go module list is the union used by Linux, Windows, and macOS desktop builds. Licence texts and notices are reproduced from the module cache and production npm packages, with package metadata used to identify npm licence IDs.',
    '',
    '## WinFsp',
    '',
    '- Licence: WinFsp terms (not bundled by this application)',
    '',
    'WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos. See <https://github.com/winfsp/winfsp>.',
    '',
    section(goRuntime),
    '## Go modules',
    '',
    ...go.map(section),
    '## Frontend production npm packages',
    '',
    ...npm.map(section),
  ];
  return `${lines.join('\n').replace(/\n{3,}/g, '\n\n').trimEnd()}\n`;
}

const expected = normalizeLineEndings(await generate());
if (process.argv.includes('--check')) {
  let current;
  try {
    current = await readFile(outputPath, 'utf8');
  } catch {
    throw new Error('desktop/THIRD_PARTY_NOTICES.md is missing; run node scripts/generate-third-party-notices.mjs from desktop');
  }
  if (normalizeLineEndings(current) !== expected) throw new Error('desktop/THIRD_PARTY_NOTICES.md is stale; regenerate it with node scripts/generate-third-party-notices.mjs from desktop');
  console.log(`third-party notices check passed (Go runtime, ${(await goModules()).length} Go modules, ${(await npmPackages()).length} npm packages)`);
} else {
  await writeFile(outputPath, expected, 'utf8');
  console.log(`wrote ${relative(resolve(desktopDir, '..'), outputPath)}`);
}
