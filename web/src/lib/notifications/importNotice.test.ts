// SPDX-License-Identifier: AGPL-3.0-or-later

import { beforeAll, describe, expect, it } from "vitest";
import { loadNotifications, ntranslate } from "./i18n";
import { importPath, isImportKind, noticeSentence, noticePath, reasonKey, validNotice, type Notice } from "./logic";

// The real catalogues: an import's sentence is checked in English and in Hebrew, as the person reads it.
beforeAll(async () => {
  await loadNotifications("en");
  await loadNotifications("he");
});

const done: Notice = {
  id: "ntf_abcdefgh",
  kind: "import_done",
  node_id: "nod_abcdefgh",
  item_name: "photos.zip",
  folder_name: "My files",
  import_id: "imp_abcdefgh",
  files: 12,
  dirs: 3,
  skipped: 1,
  created_at: "2026-11-07T10:00:00Z",
};

const failed: Notice = { ...done, id: "ntf_ijklmnop", kind: "import_failed", reason: "quota", import_id: "imp_ijklmnop" };
const stopped: Notice = { ...done, id: "ntf_qrstuvwx", kind: "import_stopped", import_id: "imp_qrstuvwx" };

// t reads a key of the notifications catalogue in lang, with its parameters.
const t = (lang: "en" | "he") => (key: string, params?: Record<string, string | number>) => ntranslate(lang, key, params);

describe("an import's notice", () => {
  it("is one of the import kinds, and no comment kind", () => {
    expect(isImportKind("import_done")).toBe(true);
    expect(isImportKind("import_failed")).toBe(true);
    expect(isImportKind("import_stopped")).toBe(true);
    expect(isImportKind("mention")).toBe(false);
  });

  it("says in English that the import finished, with the archive, its folder and the counts", () => {
    expect(noticeSentence(done, t("en"), "en")).toBe(
      "Your import of photos.zip into My files finished: 12 files and 3 folders. Not copied again, because they were already in the folder: 1 entry.",
    );
  });

  it("leaves out the clause about skipped entries when nothing was skipped", () => {
    const none = "Your import of photos.zip into My files finished: 12 files and 3 folders.";
    expect(noticeSentence({ ...done, skipped: 0 }, t("en"), "en")).toBe(none);
    expect(noticeSentence({ ...done, skipped: undefined }, t("en"), "en")).toBe(none);
    expect(noticeSentence({ ...done, skipped: 1 }, t("en"), "en")).toContain("Not copied again");
  });

  it("takes the plural form of each count in its language, one and many", () => {
    const one = noticeSentence({ ...done, files: 1, dirs: 1, skipped: 1 }, t("en"), "en");
    expect(one).toContain("finished: 1 file and 1 folder.");
    expect(one).toContain("folder: 1 entry.");
    // Hebrew has one form for 1 and another for 5 (the folder), so the test tells the forms apart.
    // i18next wraps each value in bidi isolate marks; they are not text, so they go before the comparison.
    const he = noticeSentence({ ...done, files: 1, dirs: 5, skipped: 1 }, t("he"), "he").replace(/[⁦-⁩]/g, "");
    expect(he).toContain("1 קובץ");
    expect(he).toContain("5 תיקיות");
    expect(he).toContain("1 פריט");
  });

  it("says the same in Hebrew, in Hebrew", () => {
    const s = noticeSentence(done, t("he"), "he");
    expect(s).toContain("photos.zip");
    expect(s).toContain("My files");
    expect(s).toMatch(/[֐-׿]/);
  });

  it("says a failure with its reason's sentence, and a stop with its reason", () => {
    expect(noticeSentence(failed, t("en"), "en")).toBe(
      "Your import of photos.zip into My files failed. The quota is full.",
    );
    expect(noticeSentence({ ...stopped, reason: "expired" }, t("en"), "en")).toBe(
      "Your import of photos.zip into My files was stopped. It stayed paused for too long, so it was stopped. What it had written is being removed.",
    );
    expect(noticeSentence({ ...stopped, reason: undefined }, t("en"), "en")).toBe(
      "Your import of photos.zip into My files was stopped. What it had written is being removed.",
    );
  });

  it("gives every reason its own sentence, and an unknown reason the generic one", () => {
    const seen = new Set<string>();
    for (const r of ["quota", "disk", "refused", "archive", "conflict", "other"]) {
      seen.add(noticeSentence({ ...failed, reason: r }, t("en"), "en"));
    }
    expect(seen.size).toBe(6);
    expect(noticeSentence({ ...failed, reason: "not-a-key" }, t("en"), "en")).toBe(
      noticeSentence({ ...failed, reason: "other" }, t("en"), "en"),
    );
    expect(reasonKey(undefined)).toBe("notifications.importReason.other");
  });

  it("opens the report of its import, and a comment's notice still opens its file", () => {
    expect(importPath("imp_abcdefgh")).toBe("/imports/imp_abcdefgh");
    expect(noticePath(done)).toBe("/imports/imp_abcdefgh");
    expect(noticePath({ ...done, kind: "mention", import_id: undefined })).toBe("/n/nod_abcdefgh?details=comments");
  });

  it("is valid only with an import ID of the server's shape", () => {
    expect(validNotice(done)).toBe(true);
    expect(validNotice({ ...done, import_id: "imp_x" })).toBe(false);
    expect(validNotice({ ...done, import_id: undefined })).toBe(false);
    expect(validNotice({ ...done, import_id: "../etc/passwd" })).toBe(false);
  });

  it("names an import with no folder name as an item, and counts it as 0 when the server gives no count", () => {
    const s = noticeSentence({ ...done, folder_name: undefined, files: undefined, skipped: undefined }, t("en"), "en");
    expect(s).toContain("into an item");
    expect(s).toContain("0 files");
    expect(s).not.toContain("Not copied");
  });
});
