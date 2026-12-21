// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from "vitest";
import { fail, stubFetch } from "../../test/fetchStub";
import { getLyrics, getMusicLibrary } from "./api";

const LIB = "/api/v1/media/library";

afterEach(() => {
  vi.unstubAllGlobals();
});

function answer(): { status: number; body: unknown } {
  return { status: 200, body: { pending: 0, truncated: false } };
}

function paramsOf(url: string): URLSearchParams {
  return new URLSearchParams(url.split("?")[1] ?? "");
}

describe("getMusicLibrary: the query is data, and arrays left out are empty", () => {
  it("asks for a group of one kind", async () => {
    const { calls } = stubFetch((c) => (c.url.startsWith(LIB) ? answer() : fail(404, "not_found")));
    await getMusicLibrary({ group: "albums" });
    expect(paramsOf(calls[0]!.url).get("group")).toBe("albums");
    expect(calls[0]!.url).toContain("group=albums");
  });

  it("round-trips a name with &, =, # and / as one value", async () => {
    const { calls } = stubFetch((c) => (c.url.startsWith(LIB) ? answer() : fail(404, "not_found")));
    const name = "AC/DC & Friends = #1";
    await getMusicLibrary({ artist: name });
    expect(calls[0]!.url).toContain("artist=AC%2FDC+%26+Friends+%3D+%231");
    expect(paramsOf(calls[0]!.url).get("artist")).toBe(name);
  });

  it("asks for a genre, and for an album with its album artist", async () => {
    const { calls } = stubFetch((c) => (c.url.startsWith(LIB) ? answer() : fail(404, "not_found")));
    await getMusicLibrary({ genre: "Rock & Roll" });
    await getMusicLibrary({ album: "Album A", album_artist: "Album Artist A" });
    expect(paramsOf(calls[0]!.url).get("genre")).toBe("Rock & Roll");
    const album = paramsOf(calls[1]!.url);
    expect(album.get("album")).toBe("Album A");
    expect(album.get("album_artist")).toBe("Album Artist A");
  });

  it("fills the arrays the answer leaves out with []", async () => {
    stubFetch((c) => (c.url.startsWith(LIB) ? answer() : fail(404, "not_found")));
    const got = await getMusicLibrary({ group: "artists" });
    expect(got.groups).toEqual([]);
    expect(got.tracks).toEqual([]);
    expect(got.pending).toBe(0);
    expect(got.truncated).toBe(false);
  });
});

describe("getLyrics: the node is one path segment, and the text is returned", () => {
  it("encodes a node with / and ? so it stays one segment", async () => {
    const { calls } = stubFetch((c) => (c.url.startsWith("/api/v1/nodes/") ? { status: 200, body: { text: "line one\nline two" } } : fail(404, "not_found")));
    const text = await getLyrics("nod/a?b");
    expect(calls[0]!.url).toBe("/api/v1/nodes/nod%2Fa%3Fb/lyrics");
    expect(text).toBe("line one\nline two");
  });
});
