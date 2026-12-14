// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, vi } from "vitest";
import type { Node } from "./types";
import { openReaderTab, readerEntry, readerPath, readerLinkClick } from "./reader";

const BOOK = { id: "nod_book", kind: "file", name: "Book.epub", mime_type: "application/epub+zip" } as Node;
const FOLDER = { ...BOOK, id: "fld_book", kind: "dir" } as Node;
const OTHER = { ...BOOK, id: "nod_other", name: "notes.txt", mime_type: "text/plain" } as Node;

describe("reader links", () => {
  it("offers only ebook files while the feature is enabled", () => {
    expect(readerEntry(BOOK, false)).toBe(false);
    expect(readerEntry(FOLDER, true)).toBe(false);
    expect(readerEntry(OTHER, true)).toBe(false);
    expect(readerEntry(BOOK, true)).toBe(true);
  });

  it("builds the reader route and preserves a safe return path", () => {
    expect(readerPath("nod_book", "/recent?q=book", true)).toBe("/read/nod_book?from=%2Frecent%3Fq%3Dbook&tab=1");
  });

  it("opens a new noopener tab on fine pointers and navigates in place on coarse pointers", () => {
    const open = vi.fn();
    const go = vi.fn();
    openReaderTab("nod_book", "/files/fld_b", false, go, open);
    expect(open).toHaveBeenCalledWith("/read/nod_book?tab=1", "_blank", "noopener");
    openReaderTab("nod_book", "/files/fld_b", true, go, open);
    expect(go).toHaveBeenCalledWith("/read/nod_book?from=%2Ffiles%2Ffld_b");
  });

  it("intercepts only a plain click on an ebook", () => {
    const matchMedia = vi.spyOn(window, "matchMedia").mockReturnValue({ matches: true } as MediaQueryList);
    const preventDefault = vi.fn();
    const click = { button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, preventDefault };
    const go = vi.fn();
    readerLinkClick(click, BOOK, true, "/recent", go);
    expect(preventDefault).toHaveBeenCalledOnce();
    expect(go).toHaveBeenCalledWith("/read/nod_book?from=%2Frecent");
    matchMedia.mockRestore();
  });
});
