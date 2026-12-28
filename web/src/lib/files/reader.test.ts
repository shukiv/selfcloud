// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from "vitest";
import type { Node } from "./types";
import { ApiError } from "../api";
import { session } from "../session";
import * as frame from "../frame";
import { bookBytes, createAnnotation, deleteAnnotation, listAnnotations, currentReaderFrameURL, openReaderTab, readerEntry, readerFrameURL, readerPath, readerLinkClick, readingPosition, saveReadingPosition, updateAnnotation } from "./reader";

const mocks = vi.hoisted(() => ({ api: vi.fn() }));
vi.mock("../api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api")>();
  return { ...actual, api: mocks.api };
});

const BOOK = { id: "nod_book", kind: "file", name: "Book.epub", mime_type: "application/epub+zip" } as Node;
const FOLDER = { ...BOOK, id: "fld_book", kind: "dir" } as Node;
const OTHER = { ...BOOK, id: "nod_other", name: "notes.txt", mime_type: "text/plain" } as Node;

afterEach(() => {
  vi.unstubAllGlobals();
  session.set(null);
  vi.clearAllMocks();
});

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

describe("annotation paging", () => {
  const rowOf = (n: number) => ({ id: `ann_${String(n).padStart(26, "a")}`, locator: "cfi", color: "green", quote: "q", note: "", created_at: "2026-12-16T00:00:00Z", updated_at: "2026-12-16T00:00:00Z" });
  const URL0 = "/api/v1/nodes/nod_book/annotations?limit=500";

  it("joins three pages and sends the cursor URL-encoded", async () => {
    mocks.api.mockResolvedValueOnce({ annotations: [rowOf(1)], next_cursor: "l1_a+b/c=" })
      .mockResolvedValueOnce({ annotations: [rowOf(2), { ...rowOf(3), id: "bad" }], next_cursor: "l1_two" })
      .mockResolvedValueOnce({ annotations: [rowOf(4)] });
    await expect(listAnnotations("nod_book")).resolves.toEqual([rowOf(1), rowOf(2), rowOf(4)]);
    expect(mocks.api).toHaveBeenCalledTimes(3);
    expect(mocks.api).toHaveBeenNthCalledWith(1, "GET", URL0);
    expect(mocks.api).toHaveBeenNthCalledWith(2, "GET", `${URL0}&cursor=l1_a%2Bb%2Fc%3D`);
    expect(mocks.api).toHaveBeenNthCalledWith(3, "GET", `${URL0}&cursor=l1_two`);
  });

  it("stops after 10 pages when the server never ends", async () => {
    mocks.api.mockResolvedValue({ annotations: [rowOf(1)], next_cursor: "l1_more" });
    await expect(listAnnotations("nod_book")).resolves.toHaveLength(10);
    expect(mocks.api).toHaveBeenCalledTimes(10);
  });

  it.each([[7], [""], ["x".repeat(3000)], [null]])("ends the loop on a bad next_cursor %#", async (bad) => {
    mocks.api.mockResolvedValueOnce({ annotations: [rowOf(1)], next_cursor: bad });
    await expect(listAnnotations("nod_book")).resolves.toEqual([rowOf(1)]);
    expect(mocks.api).toHaveBeenCalledTimes(1);
  });
});

describe("reader requests", () => {
  it("drops malformed annotation rows and validates write answers", async () => {
    const row = { id: `ann_${"a".repeat(26)}`, locator: "cfi", color: "green", quote: "A quote", note: "A note\nsecond", created_at: "2026-12-16T00:00:00Z", updated_at: "2026-12-16T00:00:00Z" };
    mocks.api.mockResolvedValueOnce({ annotations: [row, { ...row, id: "bad" }, { ...row, color: "orange" }, { ...row, quote: "q".repeat(1001) }, { ...row, note: "bad\u0000note" }, { ...row, note: "n".repeat(4001) }, { ...row, locator: "c".repeat(1025) }] });
    await expect(listAnnotations("nod_book")).resolves.toEqual([row]);
    expect(mocks.api).toHaveBeenCalledWith("GET", "/api/v1/nodes/nod_book/annotations?limit=500");

    mocks.api.mockResolvedValueOnce(row);
    await expect(createAnnotation("nod_book", { locator: "cfi", color: "green", quote: "A quote", note: "A note" })).resolves.toEqual(row);
    expect(mocks.api).toHaveBeenCalledWith("POST", "/api/v1/nodes/nod_book/annotations", { body: { locator: "cfi", color: "green", quote: "A quote", note: "A note" } });
    mocks.api.mockResolvedValueOnce({ ...row, id: "wrong" });
    await expect(updateAnnotation("nod_book", row.id, { color: "pink" })).rejects.toThrow("Invalid annotation response");
    mocks.api.mockResolvedValueOnce(undefined);
    await expect(deleteAnnotation("nod_book", row.id)).resolves.toBeUndefined();
  });

  it("reads and validates the saved locator and fraction", async () => {
    mocks.api.mockResolvedValueOnce({ locator: "epubcfi(/6/2!)", fraction: 0.25 });
    await expect(readingPosition("nod/book")).resolves.toEqual({ locator: "epubcfi(/6/2!)", fraction: 0.25 });
    expect(mocks.api).toHaveBeenCalledWith("GET", "/api/v1/nodes/nod%2Fbook/reading-position");

    mocks.api.mockResolvedValueOnce({ locator: "bad\u0000locator", fraction: 1.5 });
    await expect(readingPosition("nod_book")).resolves.toEqual({ locator: "", fraction: 0 });
    mocks.api.mockResolvedValueOnce({});
    await expect(readingPosition("nod_book")).resolves.toEqual({ locator: "", fraction: 0 });
    mocks.api.mockResolvedValueOnce(null);
    await expect(readingPosition("nod_book")).resolves.toEqual({ locator: "", fraction: 0 });
  });

  it("reports successful, gone, and retryable save outcomes while preserving CSRF and keepalive", async () => {
    session.set({ user: { id: "usr_1" }, account: null, csrf: "csrf-reader", publicLinks: false } as never);
    const fetcher = vi.fn().mockResolvedValue(new Response(null, { status: 200 }));
    vi.stubGlobal("fetch", fetcher);
    await expect(saveReadingPosition("nod/book", "chapter-cfi", 0.75, true)).resolves.toBe("saved");
    expect(fetcher).toHaveBeenCalledWith("/api/v1/nodes/nod%2Fbook/reading-position", expect.objectContaining({
      method: "PUT", credentials: "same-origin", cache: "no-store", keepalive: true,
      headers: { "Content-Type": "application/json", Accept: "application/json", "X-CSRF-Token": "csrf-reader" },
      body: JSON.stringify({ locator: "chapter-cfi", fraction: 0.75 }),
    }));

    for (const status of [404, 410]) {
      vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(null, { status })));
      await expect(saveReadingPosition("nod_book", "chapter-cfi", 0.75, false)).resolves.toBe("gone");
    }
    for (const status of [403, 500]) {
      vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(null, { status })));
      await expect(saveReadingPosition("nod_book", "chapter-cfi", 0.75, false)).resolves.toBe("failed");
    }
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new Error("offline")));
    await expect(saveReadingPosition("nod_book", "chapter-cfi", 0.75, false)).resolves.toBe("failed");
    await expect(saveReadingPosition("nod_book", "", 0.75, false)).resolves.toBe("failed");
  });

  it("reads attachment bytes and preserves content refusal codes", async () => {
    const bytes = new Uint8Array([1, 2, 3]);
    const fetcher = vi.fn().mockResolvedValue(new Response(bytes, { status: 200 }));
    vi.stubGlobal("fetch", fetcher);
    await expect(bookBytes("nod_book")).resolves.toEqual(bytes.buffer);
    expect(fetcher).toHaveBeenCalledWith("/api/v1/nodes/nod_book/content?disposition=attachment", {
      credentials: "same-origin", cache: "no-store",
    });

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: { code: "download_restricted" } }), { status: 403 })));
    const restricted = await bookBytes("nod_book").catch((error: unknown) => error);
    expect(restricted).toBeInstanceOf(ApiError);
    expect(restricted).toMatchObject({ status: 403, code: "download_restricted" });

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: { code: "not_found" } }), { status: 404 })));
    await expect(bookBytes("nod_book")).rejects.toMatchObject({ status: 404, code: "not_found" });
  });
});

describe("reader frame address", () => {
  it("names the account only for a frame session, encoded", () => {
    expect(readerFrameURL("https://files.example", null)).toBe("https://files.example/reader/frame.html");
    expect(readerFrameURL("https://files.example", "acc_01")).toBe("https://files.example/reader/frame.html?frame=acc_01");
    expect(readerFrameURL("https://files.example", "a&b=c d")).toBe("https://files.example/reader/frame.html?frame=a%26b%3Dc%20d");
  });

  it("reads the account from the session only while in a frame session", () => {
    session.set({ user: { id: "usr_1" }, account: { id: "acc_01", name: "A" }, csrf: "c", publicLinks: false } as never);
    const spy = vi.spyOn(frame, "frameSession");
    spy.mockReturnValue(false);
    expect(currentReaderFrameURL("https://files.example")).toBe("https://files.example/reader/frame.html");
    spy.mockReturnValue(true);
    expect(currentReaderFrameURL("https://files.example")).toBe("https://files.example/reader/frame.html?frame=acc_01");
    session.set({ user: { id: "usr_1" }, account: null, csrf: "c", publicLinks: false } as never);
    expect(currentReaderFrameURL("https://files.example")).toBe("https://files.example/reader/frame.html");
    spy.mockRestore();
  });
});
