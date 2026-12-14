// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";
import { kindOf } from "./kind";

const file = (name: string, mime_type?: string) => ({ kind: "file" as const, name, mime_type });

describe("ebook file kinds", () => {
  it.each([
    ["book.epub", "application/epub+zip"],
    ["book.mobi", "application/x-mobipocket-ebook"],
    ["book.azw3", "application/vnd.amazon.mobi8-ebook"],
    ["book.azw", "application/vnd.amazon.ebook"],
    ["book.fb2", "application/x-fictionbook+xml"],
    ["book.cbz", "application/vnd.comicbook+zip"],
  ])("classifies %s by media type", (name, mime) => {
    expect(kindOf(file(name, mime))).toBe("ebook");
  });

  it("uses the extension for generic and missing media types, case-insensitively", () => {
    expect(kindOf(file("book.epub", "application/octet-stream"))).toBe("ebook");
    expect(kindOf(file("book.epub"))).toBe("ebook");
    expect(kindOf(file("BOOK.EPUB", "application/octet-stream"))).toBe("ebook");
    expect(kindOf(file("a.epub", "application/octet-stream"))).toBe("ebook");
    expect(kindOf(file(".x.epub"))).toBe("ebook");
    expect(kindOf(file("epub", "application/octet-stream"))).toBe("file");
    expect(kindOf(file(".epub", "application/octet-stream"))).toBe("file");
    expect(kindOf(file("book.pdf", "application/octet-stream"))).toBe("file");
    expect(kindOf(file("book.pdf"))).toBe("file");
    expect(kindOf(file("book.pdf", "application/pdf"))).toBe("pdf");
    expect(kindOf(file("book.zip", "application/octet-stream"))).toBe("file");
    expect(kindOf(file("book.zip"))).toBe("file");
    expect(kindOf(file("book.zip", "application/zip"))).toBe("archive");
  });
});
