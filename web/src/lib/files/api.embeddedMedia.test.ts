// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../apiError";
import { session, type Session } from "../session";
import { get } from "../store";
import { location } from "../router";
import { setSignInInfo } from "../outsideSignIn";
import { stubLocationAssign } from "../../test/locationStub";
import { chapters, embeddedSubtitle, listEmbeddedSubtitles, listSubtitles, listSubtitlesWithEmbedded } from "./api";

const track = (over: Record<string, unknown> = {}) => ({ index: 0, language: "eng", title: "English", forced: false, default: true, supported: true, ...over });
const sessionValue = { user: { id: "u1" }, account: null, csrf: "csrf", publicLinks: false } as unknown as Session;

beforeEach(() => {
  session.set(sessionValue);
  window.history.replaceState(null, "", "/files/abc");
  window.sessionStorage.clear();
  location.set({ path: "/files/abc", search: "" });
  setSignInInfo(null);
});
afterEach(() => {
  vi.unstubAllGlobals();
  session.set(null);
  setSignInInfo(null);
  window.sessionStorage.clear();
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
    expect(fetch).toHaveBeenCalledWith("/api/v1/nodes/nod_1/subtitles", expect.objectContaining({ method: "GET", headers: { Accept: "application/json" }, credentials: "same-origin", cache: "no-store" }));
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
    expect(fetch).toHaveBeenCalledWith("/api/v1/nodes/nod_1/subtitles/embedded/4", expect.objectContaining({ method: "GET", headers: { Accept: "text/vtt" }, credentials: "same-origin", cache: "no-store" }));
  });

  it("reads ready WebVTT responses as text", async () => {
    const vtt = "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nCue\n";
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(vtt, { status: 200, headers: { "Content-Type": "text/vtt" } })));
    await expect(embeddedSubtitle("nod_1", 4)).resolves.toEqual({ state: "ready", text: vtt });
  });

  it("sends a 401 from the subtitle list through the session sign-in path", async () => {
    const assign = stubLocationAssign();
    setSignInInfo({ externalUrl: "https://sign-in.example/path?next={next}", signedOutUrl: "", password: false });
    jsonFetch({ error: { code: "unauthenticated" } }, 401);
    await expect(listSubtitlesWithEmbedded("nod_1")).rejects.toMatchObject({ status: 401, code: "unauthenticated" });
    expect(get(session)).toBeNull();
    expect(assign).toHaveBeenCalledWith("https://sign-in.example/path?next=%2Ffiles%2Fabc");
  });

  it("sends a 401 from an embedded track read through the session sign-in path", async () => {
    const assign = stubLocationAssign();
    setSignInInfo({ externalUrl: "https://sign-in.example/path?next={next}", signedOutUrl: "", password: false });
    jsonFetch({ error: { code: "unauthenticated" } }, 401);
    await expect(embeddedSubtitle("nod_1", 4)).rejects.toMatchObject({ status: 401, code: "unauthenticated" });
    expect(get(session)).toBeNull();
    expect(assign).toHaveBeenCalledWith("https://sign-in.example/path?next=%2Ffiles%2Fabc");
  });

  it("preserves the retry time for pending chapter metadata", async () => {
    jsonFetch({ state: "pending", chapters: [] }, 202, { "Retry-After": "6" });
    await expect(chapters("nod_1")).resolves.toEqual({ state: "pending", chapters: [], retryAfter: 6 });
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
