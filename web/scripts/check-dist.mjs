// SPDX-License-Identifier: AGPL-3.0-or-later
// Checks the built files against the content policy the server sends and against the size budgets.
// The policy: no inline script or style, no inline style attribute, no reference to another origin.
// The nonce: the page carries the placeholder the server replaces (internal/web: cspNoncePlaceholder),
// in the meta tag and on its script and link tags. The budgets are gzip sizes, in bytes. They were
// measured on the first build (slice v1) and are fixed here; a change to them is a decision.
// The first-load total is the gzip size of every JavaScript file the page names at once: its module
// scripts and its modulepreload links, as index.html lists them. It is the measure of decision 25.
import { readdir, readFile } from 'node:fs/promises';
import { join, extname, relative, basename } from 'node:path';
import { gzipSync } from 'node:zlib';
import { fileURLToPath } from 'node:url';

// SELFCLOUD_CHECK_DIST names another built folder; check-dist.test.mjs uses it with fixtures. The build leaves it unset.
const dist = process.env.SELFCLOUD_CHECK_DIST ?? fileURLToPath(new URL('../dist/', import.meta.url));
const PLACEHOLDER = '__SELFCLOUD_CSP_NONCE__';

// The budgets, in gzip bytes.
const BUDGET = {
  entry: 290 * 1024, // the entry chunk: every page is in it, and so is antd's core
  chunk: 120 * 1024, // any other JavaScript chunk
  // one language's catalogue or antd locale. 26 KB is the owner's choice of 2026-11-08 (decision 108), which adds the New menu's and
  // the template gallery's words to the catalogues.
  language: 26 * 1024,
  firstLoad: 330 * 1024, // every JavaScript file index.html names: scripts and module preloads, together
};
const LANGUAGES = ['ar', 'en', 'es', 'fr', 'he', 'pt', 'ru'];

async function files(dir) {
  const out = [];
  for (const entry of await readdir(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) out.push(...(await files(path)));
    else out.push(path);
  }
  return out;
}

const problems = [];
const inlineScript = /<script(?![^>]*\ssrc=)[^>]*>/i;
const inlineStyle = /<style[\s>]/i;
const styleAttr = /\sstyle\s*=\s*["']/i;
const externalCSS = /url\(\s*["']?(https?:|\/\/|data:)/i;
const externalImport = /@import\s/i;

let indexHTML = '';
try {
  indexHTML = await readFile(join(dist, 'index.html'), 'utf8');
} catch {
  problems.push('dist/index.html is missing');
}

if (indexHTML) {
  if (!/<meta\s+property="csp-nonce"\s+nonce="__SELFCLOUD_CSP_NONCE__"/.test(indexHTML)) {
    problems.push('index.html has no csp-nonce meta tag with the placeholder');
  }
  if (!indexHTML.includes(`nonce="${PLACEHOLDER}"`)) problems.push('index.html: no script or link carries the nonce placeholder');
}

// attr reads one attribute from an HTML tag, whatever the order of the attributes.
const attr = (tag, name) => {
  const m = tag.match(new RegExp(`\\s${name}\\s*=\\s*["']([^"']+)["']`, 'i'));
  return m ? m[1] : null;
};
// firstLoadNames lists the files the page names at once: module scripts with a src, and modulepreload links.
function firstLoadNames(html) {
  const out = [];
  for (const tag of html.match(/<script\b[^>]*>/gi) ?? []) {
    const src = attr(tag, 'src');
    if (src && /type\s*=\s*["']module["']/i.test(tag)) out.push(src);
  }
  for (const tag of html.match(/<link\b[^>]*>/gi) ?? []) {
    if (/rel\s*=\s*["']modulepreload["']/i.test(tag) && attr(tag, 'href')) out.push(attr(tag, 'href'));
  }
  return out;
}

const sizes = { entry: [], chunk: [], language: [] };
const jsText = new Map();
for (const path of await files(dist)) {
  const ext = extname(path);
  const name = relative(dist, path);
  // The precompressed variants (precompress.mjs, decision 131) are the same files in the encoding the server sends. They are
  // not checked again, and they are not counted in any budget: the budgets are the sizes of the files as they are.
  if (ext === '.gz' || ext === '.br') continue;
  // player/lm-<version>/ is out of the budgets and the policy checks: a versioned third-party build that only the sandboxed
  // player frame loads, never index.html, and that check-player.mjs pins file by file (decision 269).
  if (name.startsWith('player/lm-')) continue;
  // reader/foliate-<version>/ is checked by its own pinned SHA256SUMS manifest (TestVendoredManifestsMatch in internal/hygiene), not as application build output.
  if (name.startsWith('reader/foliate-')) continue;
  if (ext === '.html') {
    const html = await readFile(path, 'utf8');
    if (inlineScript.test(html)) problems.push(`${name}: inline <script>`);
    if (inlineStyle.test(html)) problems.push(`${name}: inline <style>`);
    if (styleAttr.test(html)) problems.push(`${name}: inline style attribute`);
    if (/<link[^>]+href=["']https?:/i.test(html) || /src=["']https?:/i.test(html)) {
      problems.push(`${name}: reference to another origin`);
    }
  } else if (ext === '.css') {
    const css = await readFile(path, 'utf8');
    if (externalCSS.test(css)) problems.push(`${name}: url() to another origin or data:`);
    if (externalImport.test(css)) problems.push(`${name}: @import`);
  } else if (ext === '.js') {
    const js = await readFile(path);
    jsText.set(name, js.toString('utf8'));
    const gz = gzipSync(js, { level: 9 }).length;
    const base = basename(path);
    const stem = base.replace(/-[A-Za-z0-9_-]+\.js$/, '').replace(/\.js$/, '');
    const entry = name.startsWith('assets/index-');
    if (entry) sizes.entry.push({ name, gz });
    else if (LANGUAGES.includes(stem)) sizes.language.push({ name, gz });
    else sizes.chunk.push({ name, gz });
  }
}

for (const [kind, list] of Object.entries(sizes)) {
  for (const { name, gz } of list) {
    if (gz > BUDGET[kind]) problems.push(`${name}: ${gz} bytes gzip is over the ${kind} budget of ${BUDGET[kind]}`);
  }
}
if (sizes.entry.length !== 1) problems.push(`expected one entry chunk, found ${sizes.entry.length}`);

// The groups in vite.config.ts (decision 99) must hold what their comments say: React's own code and react-dom's sit in the
// vendor chunk, and the src/csp reader sits in the csp chunk. Each marker is a string the minified code keeps. It must be in
// exactly one built file, and that file must be the chunk named for it. antd's cssinjs has its own nonce reader, unquoted,
// so the marker for ours is the quoted selector.
const GROUP_MARKERS = [
  { marker: 'PureComponent=', chunk: 'vendor', what: 'React' },
  { marker: '__reactFiber$', chunk: 'vendor', what: 'react-dom' },
  { marker: 'meta[property="csp-nonce"]', chunk: 'csp', what: 'src/csp/nonce.ts' },
  // antd's Tooltip sits in antd-shared (nt2, decision 108): the sidebar's New button puts it on the first-load path, and a
  // separate chunk for it would be preloaded on its own.
  { marker: 'rc-tooltip', chunk: 'antd-shared', what: 'antd Tooltip (rc-tooltip)' },
];
for (const { marker, chunk, what } of GROUP_MARKERS) {
  const where = [...jsText].filter(([, text]) => text.includes(marker)).map(([name]) => basename(name));
  if (where.length !== 1 || !where[0].startsWith(`${chunk}-`)) {
    problems.push(
      `${what} is in ${where.join(', ') || 'no chunk'}, but the ${chunk} chunk should hold it (web/vite.config.ts); ` +
        `if the marker '${marker}' is no longer in the build, it may have changed with the minifier or React, so look there first`,
    );
  }
}

// The first-load total: each file index.html names, read from dist and counted once.
const gzByName = new Map();
for (const list of Object.values(sizes)) for (const { name, gz } of list) gzByName.set(`/${name}`, gz);
const firstNames = new Set(firstLoadNames(indexHTML));
// antd's Table stays out of the first load: the admin and preset lists reach it only through lazy pages.
// Its marker is a class name the Table code carries, present in the lazy chunks and in no file the page names at once.
const TABLE_MARKER = 'ant-table-selection-column';
for (const ref of firstNames) {
  if ((jsText.get(ref.replace(/^\//, '')) ?? '').includes(TABLE_MARKER)) {
    problems.push(`${ref} is named by index.html and holds the antd Table code (marker ${TABLE_MARKER}); the Table must stay in a lazy chunk`);
  }
}
let firstLoad = 0;
for (const ref of firstNames) {
  const gz = gzByName.get(ref);
  if (gz === undefined) problems.push(`index.html names ${ref}, which is not a built JavaScript file`);
  else firstLoad += gz;
}
// CodeMirror loads with the first text file the viewer shows, never with the page (decision 115). A static import of it from
// the shell or a first-load page would put its view in a first-load file: the class name of its base theme is the marker.
const LAZY_MARKERS = [{ marker: 'cm-scroller', what: 'CodeMirror' }];
for (const { marker, what } of LAZY_MARKERS) {
  for (const ref of firstNames) {
    if (jsText.get(ref.replace(/^\//, ''))?.includes(marker)) {
      problems.push(`${what} is in the first load (${ref}); it must load lazily, with the first text file shown (decision 115)`);
    }
  }
}
// An index.html that names no module script and no modulepreload would have a first load of 0 and pass the budget. The page
// must load something, so an empty set fails.
if (firstNames.size === 0) problems.push('first load is empty: index.html names no module script and no modulepreload link');
if (firstLoad > BUDGET.firstLoad) {
  problems.push(`first load is ${firstLoad} bytes gzip, over the first-load budget of ${BUDGET.firstLoad}`);
}

if (problems.length > 0) {
  console.error(problems.join('\n'));
  process.exit(1);
}
const kb = (n) => (n / 1024).toFixed(1);
console.log(
  `built files pass the content policy and the budgets (entry ${kb(sizes.entry[0]?.gz ?? 0)} KB of ${kb(BUDGET.entry)}; ` +
    `largest other chunk ${kb(Math.max(0, ...sizes.chunk.map((c) => c.gz)))} KB of ${kb(BUDGET.chunk)}; ` +
    `largest language ${kb(Math.max(0, ...sizes.language.map((c) => c.gz)))} KB of ${kb(BUDGET.language)}; ` +
    `first load ${kb(firstLoad)} KB of ${kb(BUDGET.firstLoad)} across ${firstNames.size} files)`,
);
