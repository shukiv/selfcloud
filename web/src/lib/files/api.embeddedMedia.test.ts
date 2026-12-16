// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../api", async (orig) => ({ ...(await orig<typeof import("../api")>()), api: vi.fn() }));

import { api } from "../api";
import { ApiError } from "../apiError";
import { session, type Session } from "../session";
import { chapters, embeddedSubtitle, listEmbeddedSubtitles, listSubtitles, listSubtitlesWithEmbedded } from "./api";

const track = (over: Record<string, unknown> = {}) => ({ index: 0, language: "eng", title: "English", forced: false, default: true, supported: true, ...over });
const sessionValue = { user: { id: "u1" }, account: null, csrf: "csrf", publicLinks: false } as unknown as Session;

beforeEach(() => {
  session.set(sessionValue);
  vi.mocked(api).mockReset();
});
afterEach(() => {
  vi.unstubAllGlobals();
  session.set(null);
});

function jsonFetch(body: unknown, status = 200, headers: Record<string, string> = {}) {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json", ...headers } })));
}

describe("embedded media API answers", () => {
  it("keeps sidecar results for old callers and drops malformed rows", async () => {
    jsonFetch({ items: [
      { id: "sub_1", name: "clip.vtt", format: "vtt" },
      { id: 7, name: "bad.vtt", format: "vtt" },
      { id: "sub_2", name: "bad.txt", format: "txt" },
    ], embedded: { state: "off", tracks: [] } });
    await expect(listSubtitles("nod_1")).resolves.toEqual([{ id: "sub_1", name: "clip.vtt", format: "vtt" }]);
  });

  it("reads sidecar and embedded subtitle metadata with one request", async () => {
    jsonFetch({ items: [{ id: "sub_1", name: "clip.vtt", format: "vtt" }], embedded: { state: "ready", tracks: [track()] } });
    await expect(listSubtitlesWithEmbedded("nod_1")).resolves.toEqual({
      items: [{ id: "sub_1", name: "clip.vtt", format: "vtt" }],
      embedded: { state: "ready", tracks: [track()], retryAfter: 0 },
    });
    expect(fetch).toHaveBeenCalledOnce();
    expect(fetch).toHaveBeenCalledWith("/api/v1/nodes/nod_1/subtitles", { credentials: "same-origin", cache: "no-store", headers: { Accept: "application/json" } });
    await listEmbeddedSubtitles("nod_1");
    expect(fetch).toHaveBeenCalledTimes(2);
  });

  it("drops malformed embedded tracks and enforces the 64-track, index, language, and title limits", async () => {
    jsonFetch({ embedded: { state: "ready", tracks: [
      track(), track({ index: 64 }), track({ index: -1 }), track({ language: "english" }),
      track({ title: "x".repeat(201) }), track({ title: "bad\u0000title" }), track({ forced: 1 }),
      ...Array.from({ length: 65 }, (_, index) => track({ index: index + 1 })),
    ] } });
    const result = await listEmbeddedSubtitles("nod_1");
    expect(result.state).toBe("ready");
    expect(result.tracks.length).toBe(64);
    expect(result.tracks.every((t) => t.index >= 0 && t.index <= 63)).toBe(true);
  });

  it("reads an embedded subtitle lazily and preserves pending retry time", async () => {
    jsonFetch({ state: "pending" }, 202, { "Retry-After": "3" });
    await expect(embeddedSubtitle("nod_1", 4)).resolves.toEqual({ state: "pending", retryAfter: 3 });
    expect(fetch).toHaveBeenCalledWith("/api/v1/nodes/nod_1/subtitles/embedded/4", { credentials: "same-origin", cache: "no-store", headers: { Accept: "text/vtt" } });
  });

  it("refuses embedded indexes outside 0 through 63 before requesting", async () => {
    const f = vi.fn();
    vi.stubGlobal("fetch", f);
    await expect(embeddedSubtitle("nod_1", 64)).rejects.toBeInstanceOf(ApiError);
    expect(f).not.toHaveBeenCalled();
  });

  it("drops malformed chapters and enforces finite ordered non-negative times, title bounds, and the 1000 cap", async () => {
    jsonFetch({ state: "ready", chapters: [
      { start: 5, end: 6, title: "later" }, { start: 3, end: 2, title: "backwards" },
      { start: -1, end: 0, title: "negative" }, { start: 0, end: Infinity, title: "infinite" },
      { start: 0, end: 1, title: "x".repeat(201) }, { start: 0, end: 1, title: "safe\tno" },
      ...Array.from({ length: 1001 }, (_, i) => ({ start: i, end: i, title: `Chapter ${i}` })),
    ] });
    const result = await chapters("nod_1");
    expect(result.chapters).toHaveLength(1000);
    expect(result.chapters[0].title).toBe("Chapter 0");
    expect(result.chapters.at(-1)?.start).toBe(998);
  });
});
