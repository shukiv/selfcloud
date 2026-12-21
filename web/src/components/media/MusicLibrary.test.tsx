// SPDX-License-Identifier: AGPL-3.0-or-later

// The Music tab's grouped views (mu3): the artists, genres and albums of the library, a group's tracks in the server's
// order, playing from a row or from the group's Play and Shuffle, the pending banner and its bounded polling, and each
// refusal's own state.

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getPlayback, stopPlayback } from "../../lib/files/playback";
import { resetTags } from "../../lib/files/tags";
import { session, type Session } from "../../lib/session";
import { createQueryClient } from "../../lib/query";
import { expectEmptyTable } from "../../test/emptyTable";
import { fail, stubFetch, type Answer, type Call } from "../../test/fetchStub";
import { desktopViewport } from "../../test/viewport";
import MusicLibrary from "./MusicLibrary";
import type { LibraryGroup, LibraryGroupKind, LibraryTrack } from "../../lib/media/api";

const LIB = "/api/v1/media/library";
const FOLDERS = "/api/v1/folders";

function signedAs(id: string): Session {
  return {
    user: { id, email: `${id}@example.com`, display_name: id, role: "member", locale: "en", status: "active" },
    account: null,
    csrf: `csrf-${id}`,
    publicLinks: false,
  } as unknown as Session;
}

function song(id: string, name: string) {
  return {
    id,
    folder_id: "fld_aaaa1111",
    parent_id: "nod_bbbb2222",
    name,
    kind: "file" as const,
    mime_type: "audio/mpeg",
    size: 10,
    created_at: "2026-10-01T00:00:00Z",
    modified_at: "2026-10-02T00:00:00Z",
    no_download: false,
    editors_can_share: false,
  };
}

const group = (g: Partial<LibraryGroup> & { name: string }): LibraryGroup => ({ track_count: 1, album_count: 0, ...g });

function groupsAnswer(groups: LibraryGroup[], pending = 0, truncated = false): Answer {
  return { status: 200, body: { pending, truncated, groups } };
}

function tracksAnswer(tracks: LibraryTrack[], pending = 0): Answer {
  return { status: 200, body: { pending, truncated: false, tracks } };
}

function paramsOf(c: Call): URLSearchParams {
  return new URLSearchParams(c.url.split("?")[1] ?? "");
}

function renderMusic(kind: LibraryGroupKind, onPlay: () => void = () => undefined) {
  return render(
    <QueryClientProvider client={createQueryClient()}>
      <MemoryRouter initialEntries={["/media"]}>
        <MusicLibrary kind={kind} onPlay={onPlay} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
  });
}

async function tick(ms = 0): Promise<void> {
  await act(async () => {
    if (ms > 0) await vi.advanceTimersByTimeAsync(ms);
    await Promise.resolve();
  });
}

let undoView: () => void = () => undefined;
beforeEach(() => {
  undoView = desktopViewport();
  resetTags();
  session.set(signedAs("olivia"));
});
afterEach(() => {
  stopPlayback();
  session.set(null);
  vi.unstubAllGlobals();
  vi.useRealTimers();
  undoView();
});

describe("the grouped views", () => {
  it("Artists lists the name, the albums and the tracks", async () => {
    const { calls } = stubFetch((c) => {
      if (c.url.startsWith(LIB)) return groupsAnswer([group({ name: "Album Artist A", album_count: 1, track_count: 2 })]);
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    renderMusic("artists");
    const r = await screen.findByRole("row", { name: "Album Artist A" });
    expect(r.textContent).toContain("1");
    expect(r.textContent).toContain("2");
    expect(paramsOf(calls.find((c) => c.url.startsWith(LIB))!).get("group")).toBe("artists");
  });

  it("Genres lists the name and the tracks", async () => {
    stubFetch((c) => {
      if (c.url.startsWith(LIB)) return groupsAnswer([group({ name: "Rock", track_count: 3 })]);
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    renderMusic("genres");
    const r = await screen.findByRole("row", { name: "Rock" });
    expect(r.textContent).toContain("3");
  });

  it("Albums draws tiles that are buttons, and a tile opens its album on Enter", async () => {
    const { calls } = stubFetch((c) => {
      if (c.url.startsWith(LIB)) {
        if (paramsOf(c).get("album") === "Album A") return tracksAnswer([]);
        return groupsAnswer([group({ name: "Album A", album_artist: "Artist A", year: 2020, track_count: 2, album_count: 1 })]);
      }
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    renderMusic("albums");
    const tile = await screen.findByRole("button", { name: "Album A - Artist A" });
    expect(tile.tagName).toBe("BUTTON");
    expect(tile.textContent).toContain("Album A");
    expect(tile.textContent).toContain("2020");
    expect(tile.textContent).toContain("Tracks: 2");
    const user = userEvent.setup();
    tile.focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(calls.some((c) => paramsOf(c).get("album") === "Album A" && paramsOf(c).get("album_artist") === "Artist A")).toBe(true));
  });

  it("shows a group name that looks like markup as plain text", async () => {
    const name = '<img src=x onerror=alert(1)>';
    stubFetch((c) => {
      if (c.url.startsWith(LIB)) return groupsAnswer([group({ name })]);
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    renderMusic("artists");
    const r = await screen.findByRole("row", { name });
    expect(r.textContent).toContain(name);
    expect(document.querySelector("img")).toBeNull();
  });
});

describe("the tracks of one group", () => {
  const tracks: LibraryTrack[] = [
    { node: song("nod_a1", "a1.mp3"), tags: { state: "ready", title: "First", artist: "Singer One", album: "Album A", duration_ms: 61000, track: 1, disc: 1, disc_total: 1 } },
    { node: song("nod_a2", "a2.mp3"), tags: { state: "ready", title: "Second", artist: "Singer Two", album: "Album A", duration_ms: 62000, track: 2, disc: 1, disc_total: 1 } },
  ];

  function openAlbum(onPlay: () => void) {
    stubFetch((c) => {
      if (c.url.startsWith(LIB)) {
        if (paramsOf(c).get("album") === "Album A") return tracksAnswer(tracks);
        return groupsAnswer([group({ name: "Album A", album_artist: "Artist A", year: 2020, track_count: 2, album_count: 1 })]);
      }
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    return renderMusic("albums", onPlay);
  }

  it("opens the album, shows the tracks in the server's order, and plays from the group or a row", async () => {
    const onPlay = vi.fn();
    openAlbum(onPlay);
    fireEvent.click(await screen.findByRole("button", { name: "Album A - Artist A" }));
    expect(await screen.findByText("First")).toBeTruthy();
    const rows = screen.getAllByRole("row").filter((r) => r.getAttribute("aria-label") !== null);
    expect(rows.map((r) => r.getAttribute("aria-label"))).toEqual(["a1.mp3", "a2.mp3"]);
    expect(rows[0]!.textContent).toContain("First");
    expect(rows[0]!.textContent).toContain("1:01");

    fireEvent.click(screen.getByRole("button", { name: "Play" }));
    let seed = getPlayback().seed;
    expect(seed?.start.id).toBe("nod_a1");
    expect(seed?.selection?.map((n) => n.id)).toEqual(["nod_a1", "nod_a2"]);
    expect(seed?.shuffle ?? false).toBe(false);
    expect(onPlay).toHaveBeenCalledTimes(1);
    stopPlayback();

    fireEvent.click(screen.getByRole("button", { name: "Shuffle" }));
    seed = getPlayback().seed;
    expect(seed?.start.id).toBe("nod_a1");
    expect(seed?.shuffle).toBe(true);
    stopPlayback();

    fireEvent.click(screen.getByRole("row", { name: "a2.mp3" }));
    seed = getPlayback().seed;
    expect(seed?.start.id).toBe("nod_a2");
    expect(seed?.selection?.map((n) => n.id)).toEqual(["nod_a1", "nod_a2"]);
    expect(onPlay).toHaveBeenCalledTimes(3);
  });

  it("switching view with a group open asks for the new view, not the old group", async () => {
    const { calls } = stubFetch((c) => {
      if (c.url.startsWith(LIB)) {
        if (paramsOf(c).get("album") === "Album A") return tracksAnswer([]);
        return groupsAnswer([group({ name: "Album A", album_artist: "Artist A", track_count: 2, album_count: 1 })]);
      }
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    const client = createQueryClient();
    const tree = (kind: LibraryGroupKind) => (
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/media"]}>
          <MusicLibrary kind={kind} onPlay={() => undefined} />
        </MemoryRouter>
      </QueryClientProvider>
    );
    const view = render(tree("albums"));
    fireEvent.click(await screen.findByRole("button", { name: "Album A - Artist A" }));
    await waitFor(() => expect(calls.some((c) => paramsOf(c).get("album") === "Album A")).toBe(true));
    const before = calls.length;
    view.rerender(tree("artists"));
    await flush();
    const after = calls.slice(before);
    expect(after.some((c) => paramsOf(c).get("album") === "Album A")).toBe(false);
    expect(after.some((c) => paramsOf(c).get("group") === "artists")).toBe(true);
  });
});

describe("the pending banner and its polling", () => {
  it("shows the count, asks again after ten seconds, and stops when nothing is pending", async () => {
    vi.useFakeTimers();
    let n = 0;
    const { calls } = stubFetch((c) => {
      if (c.url.startsWith(LIB)) {
        n++;
        return groupsAnswer([group({ name: "Artist A" })], n === 1 ? 2 : 0);
      }
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    renderMusic("artists");
    await flush();
    await flush();
    expect(screen.getByText("Reading the tags of 2 songs. The lists fill in as they finish.")).toBeTruthy();
    expect(calls.filter((c) => c.url.startsWith(LIB)).length).toBe(1);

    await tick(10_000);
    await flush();
    expect(calls.filter((c) => c.url.startsWith(LIB)).length).toBe(2);
    expect(screen.queryByText("Reading the tags of 2 songs. The lists fill in as they finish.")).toBeNull();

    await tick(20_000);
    expect(calls.filter((c) => c.url.startsWith(LIB)).length).toBe(2);
  });

  it("does not ask while the page is hidden, and asks once when it becomes visible", async () => {
    vi.useFakeTimers();
    let n = 0;
    const { calls } = stubFetch((c) => {
      if (c.url.startsWith(LIB)) {
        n++;
        return groupsAnswer([group({ name: "Artist A" })], 1);
      }
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
    try {
      renderMusic("artists");
      await flush();
      await flush();
      expect(calls.filter((c) => c.url.startsWith(LIB)).length).toBe(1);
      await tick(10_000);
      expect(calls.filter((c) => c.url.startsWith(LIB)).length).toBe(1);

      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
      await act(async () => {
        document.dispatchEvent(new Event("visibilitychange"));
      });
      await flush();
      expect(calls.filter((c) => c.url.startsWith(LIB)).length).toBe(2);
    } finally {
      delete (document as unknown as { visibilityState?: string }).visibilityState;
      await act(async () => {
        document.dispatchEvent(new Event("visibilitychange"));
      });
    }
  });

  it("does not ask after the view unmounts", async () => {
    vi.useFakeTimers();
    const { calls } = stubFetch((c) => {
      if (c.url.startsWith(LIB)) return groupsAnswer([group({ name: "Artist A" })], 1);
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    const view = renderMusic("artists");
    await flush();
    await flush();
    view.unmount();
    await tick(20_000);
    expect(calls.filter((c) => c.url.startsWith(LIB)).length).toBe(1);
  });
});

describe("the refusals and the over-large library", () => {
  it("warns that the library is too large to group, and keeps the table's Empty", async () => {
    stubFetch((c) => {
      if (c.url.startsWith(LIB)) return { status: 200, body: { pending: 0, truncated: true, groups: [] } };
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    renderMusic("artists");
    expect(await screen.findByText("Your library has over 30,000 songs, too many to group. Songs and search still work.")).toBeTruthy();
    await expectEmptyTable("Artists", {
      headers: ["Name", "Albums", "Tracks"],
      title: "No music",
      description: "Songs you can reach appear here. Add some in My files.",
      action: "Go to My files",
    });
  });

  it("search off keeps the table's frame with the search Off Empty", async () => {
    stubFetch((c) => {
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    renderMusic("artists");
    await expectEmptyTable("Artists", {
      headers: ["Name", "Albums", "Tracks"],
      title: "The library needs search",
      description: "Search is turned off on this server, so videos and music cannot be listed here.",
    });
  });

  it("a rate limit shows its text and a retry that asks again", async () => {
    let n = 0;
    stubFetch((c) => {
      if (c.url.startsWith(LIB)) {
        n++;
        return n === 1 ? fail(429, "rate_limited") : groupsAnswer([group({ name: "Artist A" })]);
      }
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    renderMusic("artists");
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Too many searches. Wait a minute, then try again.");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("row", { name: "Artist A" })).toBeTruthy();
  });

  it("a failed ask shows a retry that asks again", async () => {
    let n = 0;
    stubFetch((c) => {
      if (c.url.startsWith(LIB)) {
        n++;
        return n === 1 ? fail(500, "internal") : groupsAnswer([group({ name: "Artist A" })]);
      }
      if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
      return fail(404, "not_found");
    });
    renderMusic("artists");
    expect(await screen.findByRole("alert")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("row", { name: "Artist A" })).toBeTruthy();
  });
});
