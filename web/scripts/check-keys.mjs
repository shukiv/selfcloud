// SPDX-License-Identifier: AGPL-3.0-or-later
// Checks that every literal translation key in the source exists in the English catalogues. It reads every translator
// the code uses (t, tp, at, ct, et, mt, common) and the object form key: 'key' that the state modules return for a
// sentence to be translated later. A key in either branch of a ternary is read too. A plural key needs its _other form.
// Keys built at run time (template strings with ${...}, concatenation) are not checked; the catalogue tests cover those
// families. Tests are skipped: a test may define a local helper with a translator's name.
import { readdir, readFile } from 'node:fs/promises';
import { join, relative, extname } from 'node:path';
import { fileURLToPath } from 'node:url';

const src = process.env.SELFCLOUD_CHECK_KEYS_SRC ?? fileURLToPath(new URL('../src/', import.meta.url));
// Every namespace's English catalogue is merged: a translator call may read the main one, a page's own, or a panel's.
const catalogueRoot = fileURLToPath(new URL('../src/i18n/', import.meta.url));
async function catalogueFiles(dir) {
  const out = [];
  for (const entry of await readdir(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) out.push(...(await catalogueFiles(path)));
    else if (entry.name === 'en.json') out.push(path);
  }
  return out;
}
const en = {};
for (const path of await catalogueFiles(catalogueRoot)) Object.assign(en, JSON.parse(await readFile(path, 'utf8')));

async function files(dir) {
  const out = [];
  for (const entry of await readdir(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) out.push(...(await files(path)));
    else out.push(path);
  }
  return out;
}

// The translator functions the code uses. A key written anywhere in their arguments is read, including both branches of
// a ternary: t(condition ? 'x.y' : 'x.z').
const translators = ['t', 'tp', 'at', 'ct', 'et', 'mt', 'common'];
const translatorCall = new RegExp(`\\b(?:${translators.join('|')})\\s*\\(`, 'g');
// A translation key always has a dot (nav.files); other string arguments (a format, a unit) do not.
const keyLike = /^[a-zA-Z]+\.[A-Za-z0-9_.]+$/;
const literal = /(['"`])((?:\\.|(?!\1)[\s\S])*?)\1/g;
// A translation key in a key: property (an audit sentence, a sort label).
const objects = /\bkey:\s*'([^']+\.[^']+)'/g;

// argsOf returns the text between the call's parenthesis and its matching one, so a key in a nested call or either
// branch of a ternary is seen.
function argsOf(text, open) {
  let depth = 0;
  let quote = null;
  for (let i = open; i < text.length; i++) {
    const c = text[i];
    if (quote !== null) {
      if (c === '\\') i++;
      else if (c === quote) quote = null;
      continue;
    }
    if (c === "'" || c === '"' || c === '`') quote = c;
    else if (c === '(') depth++;
    else if (c === ')') {
      depth--;
      if (depth === 0) return text.slice(open + 1, i);
    }
  }
  return text.slice(open + 1);
}

const problems = [];
let checked = 0;
for (const path of await files(src)) {
  if (!['.ts', '.tsx'].includes(extname(path)) || /\.test\.tsx?$/.test(path)) continue;
  const text = await readFile(path, 'utf8');
  const name = relative(src, path);
  for (const call of text.matchAll(translatorCall)) {
    const args = argsOf(text, call.index + call[0].length - 1);
    for (const m of args.matchAll(literal)) {
      const key = m[2];
      if (!keyLike.test(key)) continue;
      checked++;
      const isPlural = call[0].startsWith('tp');
      // t with a count selects a plural form too, so a plural base is accepted from either translator.
      const ok = isPlural ? `${key}_other` in en : key in en || `${key}_other` in en;
      if (!ok) problems.push(`${name}: no English text for ${key}`);
    }
  }
  for (const m of text.matchAll(objects)) {
    checked++;
    if (!(m[1] in en) && !(`${m[1]}_other` in en)) problems.push(`${name}: no English text for ${m[1]}`);
  }
}

if (problems.length > 0) {
  console.error([...new Set(problems)].join('\n'));
  process.exit(1);
}
console.log(`key checks passed (${checked} literal keys)`);