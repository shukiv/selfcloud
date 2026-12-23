// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from "vitest";
import { fail, stubFetch } from "../../test/fetchStub";
import { getLyrics, getMusicLibrary, getVideoMovies, getVideoShow, getVideoShows } from "./api";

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

describe("the video library calls: the query is data, and arrays left out are empty", () => {
  const VID = "/api/v1/media/videos";
  const ok = (body: unknown = {}) => (c: { url: string }) => (c.url.startsWith(VID) ? { status: 200, body } : fail(404, "not_found"));

  it("asks group=shows and group=movies", async () => {
    const { calls } = stubFetch(ok());
    await getVideoShows();
    await getVideoMovies();
    expect(calls[0]!.url).toBe(`${VID}?group=shows`);
    expect(calls[1]!.url).toBe(`${VID}?group=movies`);
  });

  it("sends a show name with &, # and / as one value", async () => {
    const { calls } = stubFetch(ok());
    const name = "Show & Co #1/Part?";
    await getVideoShow(name);
    expect(calls[0]!.url).toContain("show=Show+%26+Co+%231%2FPart%3F");
    expect(paramsOf(calls[0]!.url).get("show")).toBe(name);
    expect(paramsOf(calls[0]!.url).get("group")).toBeNull();
  });

  it("fills the arrays the answer leaves out with []", async () => {
    stubFetch(ok());
    expect(await getVideoShows()).toEqual({ truncated: false, groups: [] });
    expect(await getVideoMovies()).toEqual({ truncated: false, groups: [] });
    expect(await getVideoShow("x")).toEqual({ truncated: false, seasons: [] });
  });

  it("fills copy_ids and copies left out, and keeps truncated", async () => {
    stubFetch((c) =>
      c.url.includes("group=movies")
        ? { status: 200, body: { truncated: true, groups: [{ name: "F", year: 2019, node_id: "n1", poster_node_id: "n1" }] } }
        : { status: 200, body: { seasons: [{ season: 1, episodes: [{ node: { id: "e1" }, season: 1, episode: 1, last_episode: 1, title: "" }] }] } },
    );
    const movies = await getVideoMovies();
    expect(movies.truncated).toBe(true);
    expect(movies.groups[0]!.copy_ids).toEqual([]);
    const show = await getVideoShow("S");
    expect(show.seasons[0]!.episodes[0]!.copies).toEqual([]);
  });
});
