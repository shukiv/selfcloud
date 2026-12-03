// SPDX-License-Identifier: AGPL-3.0-or-later

import { existsSync, readFileSync, readdirSync } from "node:fs";
import { join, posix, resolve } from "node:path";
import { describe, expect, it } from "vitest";

// The admin and Manage pages' texts are a namespace catalogue (web/src/i18n/admin/), loaded with those pages
// (lib/manage/adminText.ts), so the main catalogues do not grow with them. These tests hold it to the rules of the other
// catalogues: each language has English's keys, no key is in two catalogues, every key the area uses has a text, every key
// of the catalogue is used, and no file outside the area uses one of its keys (such a key belongs in the main catalogue).
// The tests run from the web directory, as the comments test does.
const root = resolve(process.cwd(), "src");
const read = (path: string) => JSON.parse(readFileSync(path, "utf8")) as Record<string, string>;
const LANGS = ["en", "ar", "es", "fr", "he", "pt", "ru"] as const;
const OTHERS = LANGS.filter((l) => l !== "en");

const admin = Object.fromEntries(LANGS.map((l) => [l, read(join(root, "i18n", "admin", `${l}.json`))])) as Record<
  (typeof LANGS)[number],
  Record<string, string>
>;
const en = admin.en;
const main = Object.fromEntries(LANGS.map((l) => [l, read(join(root, "i18n", `${l}.json`))])) as Record<
  (typeof LANGS)[number],
  Record<string, string>
>;
const mainEn = main.en;

// Every other namespace catalogue, whose keys must not be in this catalogue either.
const i18nDir = join(root, "i18n");
function jsonFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = join(dir, e.name);
    if (e.isDirectory()) return e.name === "admin" ? [] : jsonFiles(p);
    return e.name.endsWith(".json") ? [p] : [];
  });
}
const otherKeys = new Set(jsonFiles(i18nDir).flatMap((p) => Object.keys(read(p))));
const mainKeys = new Set(LANGS.flatMap((l) => Object.keys(main[l])));

// The area: the owner's pages and the installation admin's pages, and the components and helpers only they use. A file
// outside the area that names one of the catalogue's keys is a fault: the key belongs in the main catalogue.
const AREA_DIRS = ["pages/manage/", "pages/admin/", "components/manage/", "components/admin/"];
const inDirs = (rel: string) => AREA_DIRS.some((d) => rel.startsWith(d));

function sourceFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = join(dir, e.name);
    if (e.isDirectory()) return sourceFiles(p);
    return /\.tsx?$/.test(e.name) && !/\.test\./.test(e.name) ? [p] : [];
  });
}
const files = sourceFiles(root).map((p) => ({ rel: p.slice(root.length + 1), text: readFileSync(p, "utf8") }));

// The import graph of the source (not the tests): each file's importers, from its relative imports and dynamic imports.
// A file outside the area directories is in the area only when every file that imports it is in the area, so a shared
// component that a page outside the area imports is not in it.
const IMPORT = /(?:import|export)\s[^'"]*?from\s*["']([^"']+)["']|import\s*["']([^"']+)["']|import\(\s*["']([^"']+)["']\s*\)/g;
const byRel = new Map(files.map((f) => [f.rel, f.text]));
function resolveImport(from: string, spec: string): string | null {
  const base = posix.normalize(posix.join(posix.dirname(from), spec));
  for (const c of [`${base}.tsx`, `${base}.ts`, `${base}/index.tsx`, `${base}/index.ts`, base]) if (byRel.has(c)) return c;
  return null;
}
const importers = new Map<string, string[]>();
for (const f of files) {
  for (const m of f.text.matchAll(IMPORT)) {
    const spec = m[1] ?? m[2] ?? m[3];
    if (!spec.startsWith(".")) continue;
    const target = resolveImport(f.rel, spec);
    if (target !== null) importers.set(target, [...(importers.get(target) ?? []), f.rel]);
  }
}
// isArea: the file is under an area directory, or it has importers and every one of them is in the area. A cycle is not.
function isArea(rel: string, path: string[] = []): boolean {
  if (inDirs(rel)) return true;
  if (path.includes(rel)) return false;
  const by = importers.get(rel) ?? [];
  return by.length > 0 && by.every((i) => isArea(i, [...path, rel]));
}

// A key is written in quotes, in any of the quote styles. A plural key is named by its base in the source. A template
// with a variable part names a family: t(`people.role.${role}`) names the people.role keys.
const plural = /_(zero|one|two|few|many|other)$/;
const base = (k: string) => k.replace(plural, "");
const quoted = (k: string, text: string) => text.includes(`"${k}"`) || text.includes(`'${k}'`) || text.includes(`\`${k}\``);
const literalCall = /\b(?:t|tp|at|ct|et|mt|common)\(\s*["'`]([a-zA-Z]+\.[A-Za-z0-9_.]+)["'`]/g;
const literalObject = /\bkey:\s*["']([a-zA-Z]+\.[A-Za-z0-9_.]+)["']/g;
const family = /["'`]([a-zA-Z]+(?:\.[A-Za-z0-9_]+)*)\.(?=\$\{|["'`]\s*\+)/g;

// The catalogue keys a set of source files names. The families are expanded against the keys that exist in either
// catalogue, so a key that is still in the main one is found too.
const catalogueKeys = new Set([...Object.keys(mainEn), ...Object.keys(en)]);
function keysNamedIn(texts: string[]): Set<string> {
  const out = new Set<string>();
  for (const text of texts) {
    for (const m of text.matchAll(literalCall)) out.add(m[1]);
    for (const m of text.matchAll(literalObject)) {
      // A key: object can name a server setting (ui.brand.name), not a catalogue key; only a text key is read here.
      if (catalogueKeys.has(m[1]) || otherKeys.has(m[1]) || catalogueKeys.has(base(m[1])) || otherKeys.has(base(m[1]))) out.add(m[1]);
    }
    for (const k of catalogueKeys) if (quoted(k, text) || quoted(base(k), text)) out.add(k);
    for (const m of text.matchAll(family)) {
      for (const k of catalogueKeys) if (k.startsWith(`${m[1]}.`)) out.add(k);
    }
  }
  return out;
}
const areaKeys = keysNamedIn(files.filter((f) => isArea(f.rel)).map((f) => f.text));
const outsideKeys = keysNamedIn(files.filter((f) => !isArea(f.rel)).map((f) => f.text));

// A file uses an admin key when it names one of the keys (or a plural's base), or builds one from a family prefix.
const adminKeys = Object.keys(en);
const usesAdmin = (text: string) =>
  adminKeys.some((k) => quoted(base(k), text) || quoted(k, text)) ||
  [...text.matchAll(family)].some((m) => adminKeys.some((k) => k.startsWith(`${m[1]}.`)));

describe("the admin catalogue", () => {
  it.each(OTHERS)("%s has exactly the keys English has", (l) => {
    expect(Object.keys(admin[l]).sort()).toEqual(Object.keys(en).sort());
  });

  it("every language's text is non-empty, and each placeholder is the one the English text uses", () => {
    const placeholders = (s: string) => [...s.matchAll(/\{([a-zA-Z]+)\}/g)].map((m) => m[1]).sort();
    for (const l of LANGS) {
      for (const [k, v] of Object.entries(admin[l])) {
        expect(v.trim(), `${l} ${k}`).not.toBe("");
        // Arabic and Hebrew may name the count in words in a zero, singular or dual form ("one file will be deleted"), so
        // such a form may take no {count}. Every other form, and every form in the other languages, takes the placeholders
        // of the English text.
        if ((l === "ar" || l === "he") && /_(zero|one|two)$/.test(k) && placeholders(v).length === 0) continue;
        expect(placeholders(v), `${l} ${k}`).toEqual(placeholders(en[k]));
      }
    }
  });

  it("no key is in two catalogues: not in the main catalogues, nor in another namespace's", () => {
    const both = Object.keys(en).filter((k) => mainKeys.has(k) || otherKeys.has(k));
    expect(both).toEqual([]);
  });

  it("every key that only the area uses is here, and none of them is left in a main catalogue", () => {
    // The catalogue keys named only by area files are the ones this namespace owns. A key that a file outside the area
    // names stays in the main catalogue (as does one that another namespace has).
    const areaOnly = [...areaKeys].filter((k) => !outsideKeys.has(k) && !otherKeys.has(k));
    const catalogued = areaOnly.filter((k) => k in en || mainKeys.has(k));
    expect(catalogued.filter((k) => !(k in en)), "missing from the admin catalogue").toEqual([]);
    expect(catalogued.filter((k) => mainKeys.has(k)), "left in a main catalogue").toEqual([]);
  });

  it("every key the area uses by name has a text in this catalogue or in the main one", () => {
    const has = (k: string) => [k, `${k}_other`].some((x) => x in en || x in mainEn || otherKeys.has(x));
    expect([...areaKeys].filter((k) => !has(k))).toEqual([]);
  });

  it("a file that uses an admin key is in the admin or Manage area, or only files in the area import it", () => {
    const outside = files.filter((f) => usesAdmin(f.text) && !isArea(f.rel)).map((f) => f.rel);
    expect(outside).toEqual([]);
  });

  it("an area component that uses an admin key is imported only from the area, never from a page outside it", () => {
    const leaks = files
      .filter((f) => inDirs(f.rel) && !f.rel.startsWith("pages/") && usesAdmin(f.text))
      .flatMap((f) => (importers.get(f.rel) ?? []).filter((i) => !isArea(i)).map((i) => `${i} imports ${f.rel}`));
    expect(leaks).toEqual([]);
  });

  it("no key of this catalogue is left unused: each is named in the source or built from a family", () => {
    const families = new Set<string>();
    for (const f of files) for (const m of f.text.matchAll(family)) families.add(m[1]);
    const unused = adminKeys.filter((k) => {
      const b = base(k);
      if (files.some((f) => quoted(b, f.text) || quoted(k, f.text))) return false;
      return ![...families].some((p) => k.startsWith(`${p}.`));
    });
    expect(unused).toEqual([]);
  });
});
