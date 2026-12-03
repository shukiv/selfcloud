// SPDX-License-Identifier: AGPL-3.0-or-later

import { readFileSync, readdirSync } from "node:fs";
import { join, resolve } from "node:path";
import { describe, expect, it } from "vitest";

// The imports catalogue (namespace "imports") is read outside the main one, so the checks of check-keys.mjs do not reach its
// keys as the main catalogue's are read. These tests do: every language has the same keys as English, every literal key the
// import texts use has a text, and no key is left unused. The three keys the shell and the upload tray draw are in the main
// catalogue, and the tests accept them there. The tests run from the web directory, as the palette test does.
const root = resolve(process.cwd(), "src");
const read = (path: string) => JSON.parse(readFileSync(path, "utf8")) as Record<string, string>;
const en = read(join(root, "i18n", "imports", "en.json"));
const common = read(join(root, "i18n", "en.json"));

function sourceFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = join(dir, e.name);
    if (e.isDirectory()) return sourceFiles(p);
    return /\.tsx?$/.test(e.name) && !/\.test\./.test(e.name) ? [p] : [];
  });
}

// The files that draw or name import texts: the import components, the tray's import row and error, and the state modules
// that return the key to show. The owner's switch is in Manage and reads the admin catalogue, so it is not here.
function importSources(): string[] {
  return [
    ...sourceFiles(join(root, "components", "imports")),
    join(root, "components", "UploadTray.tsx"),
    ...sourceFiles(join(root, "lib", "imports")),
  ].filter((p) => !/\.test\./.test(p));
}

const KEY = /["'`]((?:imports)\.[A-Za-z.]+)["'`]/g;

describe("the imports catalogue", () => {
  const langs = ["es", "fr", "pt", "ru", "ar", "he"];

  it.each(langs)("%s has exactly the keys English has", (l) => {
    const other = read(join(root, "i18n", "imports", `${l}.json`));
    expect(Object.keys(other).sort()).toEqual(Object.keys(en).sort());
  });

  it.each(langs)("%s has a text for every key, and none is empty", (l) => {
    const other = read(join(root, "i18n", "imports", `${l}.json`));
    for (const [k, v] of Object.entries(other)) expect(v.trim(), k).not.toBe("");
  });

  it("uses no plural forms, which the seven languages would need in full", () => {
    expect(Object.keys(en).filter((k) => /_(one|few|many|other|zero|two)$/.test(k))).toEqual([]);
  });

  it("every literal key the import texts use has a text in this catalogue or in the main one", () => {
    const used = new Set<string>();
    for (const file of importSources()) {
      for (const m of readFileSync(file, "utf8").matchAll(KEY)) used.add(m[1]);
    }
    expect(used.size).toBeGreaterThan(40);
    const missing = [...used].filter((k) => !(k in en) && !(k in common));
    expect(missing).toEqual([]);
  });

  it("no key of this catalogue is left unused by the import texts", () => {
    const used = new Set<string>();
    for (const file of importSources()) {
      for (const m of readFileSync(file, "utf8").matchAll(KEY)) used.add(m[1]);
    }
    const unused = Object.keys(en).filter((k) => !used.has(k));
    expect(unused).toEqual([]);
  });
});
