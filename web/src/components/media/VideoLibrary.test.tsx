// SPDX-License-Identifier: AGPL-3.0-or-later

// The Videos tab's Movies and TV shows views (mtv2): the view switch kept per person, the movie tiles and rows with their
// posters, a show's page with its seasons and episodes, the copies menu, the progress column, and each refusal's own state.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getPlayback, stopPlayback } from "../../lib/files/playback";
import { resetTags } from "../../lib/files/tags";
import { watchThumbnail } from "../../lib/files/thumbnail";
import { createQueryClient } from "../../lib/query";
import { session, type Session } from "../../lib/session";
import { expectEmptyTable } from "../../test/emptyTable";
import { fail, stubFetch, type Answer, type Call } from "../../test/fetchStub";
import { desktopViewport } from "../../test/viewport";
import type { VideoEpisode, VideoMovieGroup, VideoShowGroup } from "../../lib/media/api";
import MediaLibrary from "./MediaLibrary";

// The posters are asked for through watchThumbnail: this one has a picture for the node nod_poster and none for any other.
vi.mock("../../lib/files/thumbnail", async (orig) => {
  const real = await orig<typeof import("../../lib/files/thumbnail")>();
  return {
    ...real,
    watchThumbnail: vi.fn((path: string, sink: { image: (s: string) => void; none: () => void }) => {
      if (path.includes("nod_poster")) sink.image("data:image/gif;base64,R0lGODlhAQABAAAAACw=");
      else sink.none();
      return () => undefined;
    }),
  };
});

const VID = "/api/v1/media/videos";
const SEARCH = "/api/v1/search";
const PLAYED = "/api/v1/media/played";
const FOLDERS = "/api/v1/folders";
const VIEW_KEY = "selfcloud.media.videos.view.";

function signedAs(id: string): Session {
  return {
    user: { id, email: `${id}@example.com`, display_name: id, role: "member", locale: "en", status: "active" },
    account: null,
    csrf: `csrf-${id}`,
    publicLinks: false,
  } as unknown as Session;
}

function file(id: string, name: string) {
  return {
    id,
    folder_id: "fld_aaaa1111",
    parent_id: "nod_bbbb2222",
    name,
    kind: "file" as const,
    mime_type: "video/x-matroska",
    size: 10,
    created_at: "2026-10-01T00:00:00Z",
    modified_at: "2026-10-02T00:00:00Z",
    role: "editor" as const,
    no_download: false,
    editors_can_share: false,
  };
}

const paramsOf = (c: Call) => new URLSearchParams(c.url.split("?")[1] ?? "");

function renderVideos(onPlay: () => void = () => undefined) {
  return render(
    <QueryClientProvider client={createQueryClient()}>
      <MemoryRouter initialEntries={["/media"]}>
        <MediaLibrary tab="videos" onPlay={onPlay} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const movie = (g: Partial<VideoMovieGroup> & { name: string; node_id: string }): VideoMovieGroup => ({ year: 2019, copy_ids: [], poster_node_id: g.node_id, ...g });
const showGroup = (g: Partial<VideoShowGroup> & { name: string }): VideoShowGroup => ({ season_count: 1, episode_count: 2, poster_node_id: "nod_poster", ...g });
const ep = (id: string, name: string, e: Partial<VideoEpisode> = {}): VideoEpisode => ({
  node: file(id, name),
  season: 1,
  episode: 1,
  last_episode: 1,
  title: "",
  copies: [],
  ...e,
});

function select(label: string) {
  const el = [...document.querySelectorAll(".ant-segmented-item-label")].find((e) => e.textContent?.trim() === label);
  if (!el) throw new Error(`no view label ${label}`);
  fireEvent.click(el);
}

let undoView: () => void = () => undefined;
beforeEach(() => {
  undoView = desktopViewport();
  resetTags();
  window.localStorage.clear();
  vi.mocked(watchThumbnail).mockClear();
  session.set(signedAs("olivia"));
});
afterEach(() => {
  stopPlayback();
  session.set(null);
  vi.unstubAllGlobals();
  undoView();
});

// The server's answers for the library, a node read, the played list and the folders the page asks.
function server(over: (c: Call) => Answer | Promise<Answer> | undefined): (c: Call) => Answer | Promise<Answer> {
  return (c) => {
    const own = over(c);
    if (own !== undefined) return own;
    if (c.url.startsWith(PLAYED)) return { status: 200, body: { items: [] } };
    if (c.url.startsWith(FOLDERS)) return { status: 200, body: { items: [] } };
    if (c.url.startsWith(SEARCH)) return { status: 200, body: { items: [] } };
    return fail(404, "not_found");
  };
}

describe("the Videos tab's view switch", () => {
  it("starts on All, which is today's list, and Movies and TV shows ask their routes", async () => {
    const { calls } = stubFetch(
      server((c) => {
        if (c.url.startsWith(SEARCH)) return { status: 200, body: { items: [file("nod_v1", "Holiday.mkv")] } };
        if (c.url.startsWith(VID)) return { status: 200, body: { groups: [] } };
        return undefined;
      }),
    );
    renderVideos();
    expect(await screen.findByRole("row", { name: "Holiday.mkv" })).toBeTruthy();
    expect([...document.querySelectorAll(".ant-segmented-item-label")].map((e) => e.textContent?.trim())).toEqual(["All", "Movies", "TV shows"]);
    expect(calls.some((c) => c.url.startsWith(VID))).toBe(false);

    select("Movies");
    await waitFor(() => expect(calls.some((c) => c.url.startsWith(VID) && paramsOf(c).get("group") === "movies")).toBe(true));
    select("TV shows");
    await waitFor(() => expect(calls.some((c) => c.url.startsWith(VID) && paramsOf(c).get("group") === "shows")).toBe(true));
  });

  it("keeps the view per person, under its own key", async () => {
    stubFetch(server((c) => (c.url.startsWith(VID) ? { status: 200, body: { groups: [] } } : undefined)));
    const view = renderVideos();
    expect(window.localStorage.getItem(VIEW_KEY + "olivia")).toBeNull();
    select("Movies");
    expect(window.localStorage.getItem(VIEW_KEY + "olivia")).toBe("movies");
    view.unmount();

    session.set(signedAs("mateo"));
    renderVideos();
    await waitFor(() => expect(document.querySelector(".ant-segmented-item-selected")?.textContent?.trim()).toBe("All"));
    expect(window.localStorage.getItem(VIEW_KEY + "mateo")).toBeNull();
  });

  it("opens on the kept view", async () => {
    window.localStorage.setItem(VIEW_KEY + "olivia", "shows");
    const { calls } = stubFetch(server((c) => (c.url.startsWith(VID) ? { status: 200, body: { groups: [showGroup({ name: "Show A" })] } } : undefined)));
    renderVideos();
    expect(await screen.findByRole("button", { name: "Show A" })).toBeTruthy();
    expect(calls.filter((c) => c.url.startsWith(SEARCH))).toHaveLength(0);
  });
});

describe("the Movies view", () => {
  const movies = [movie({ name: "Film", year: 2019, node_id: "nod_m1", poster_node_id: "nod_poster", copy_ids: ["nod_m2"] }), movie({ name: "Other", year: 0, node_id: "nod_m3", poster_node_id: "nod_m3" })];

  function openMovies() {
    window.localStorage.setItem(VIEW_KEY + "olivia", "movies");
    return stubFetch(
      server((c) => {
        if (c.url.startsWith(VID)) return { status: 200, body: { truncated: false, groups: movies } };
        if (c.url === "/api/v1/nodes/nod_m1") return { status: 200, body: file("nod_m1", "Film (2019).mkv") };
        if (c.url === "/api/v1/nodes/nod_m2") return { status: 200, body: file("nod_m2", "Film (2019).2160p.mkv") };
        if (c.url === "/api/v1/nodes/nod_m3") return { status: 200, body: file("nod_m3", "Other.mp4") };
        return undefined;
      }),
    );
  }

  it("a tile shows the poster through the thumbnail route, then the name and the year; with none it keeps the video icon", async () => {
    openMovies();
    renderVideos();
    const tile = await screen.findByRole("button", { name: "Film" });
    expect(tile.textContent).toContain("Film");
    expect(tile.textContent).toContain("2019");
    expect(tile.querySelector('[data-testid="tag-cover"]')?.getAttribute("data-cover")).toBe("yes");
    expect(vi.mocked(watchThumbnail).mock.calls.map((c) => c[0])).toContain("/api/v1/nodes/nod_poster/thumbnail?size=256");
    const none = screen.getByRole("button", { name: "Other" }).querySelector('[data-testid="tag-cover"]');
    expect(none?.getAttribute("data-cover")).toBe("no");
    expect(none?.getAttribute("data-kind")).toBe("video");
    expect(none?.querySelector("svg")).not.toBeNull();
  });

  it("a row shows the poster at icon size, the name and the year", async () => {
    openMovies();
    renderVideos();
    await screen.findByRole("button", { name: "Film" });
    select("List");
    const r = await screen.findByRole("row", { name: "Film" });
    expect(r.textContent).toContain("2019");
    const cover = r.querySelector('[data-testid="tag-cover"]') as HTMLElement;
    expect(cover.getAttribute("data-cover")).toBe("yes");
    expect(cover.style.width).toBe("40px");
    expect(screen.getByRole("row", { name: "Other" }).textContent).toContain("—");
  });

  it("a click plays the movie: it reads the node, and starts it alone", async () => {
    const { calls } = openMovies();
    const onPlay = vi.fn();
    renderVideos(onPlay);
    fireEvent.click(await screen.findByRole("button", { name: "Film" }));
    await waitFor(() => expect(onPlay).toHaveBeenCalledTimes(1));
    expect(calls.some((c) => c.url === "/api/v1/nodes/nod_m1")).toBe(true);
    const seed = getPlayback().seed;
    expect(seed?.start.id).toBe("nod_m1");
    expect(seed?.selection?.map((n) => n.id)).toEqual(["nod_m1"]);
  });

  it("Enter on a row plays the movie", async () => {
    openMovies();
    const onPlay = vi.fn();
    renderVideos(onPlay);
    await screen.findByRole("button", { name: "Film" });
    select("List");
    const r = await screen.findByRole("row", { name: "Film" });
    r.focus();
    await userEvent.setup().keyboard("{Enter}");
    await waitFor(() => expect(getPlayback().seed?.start.id).toBe("nod_m1"));
    expect(onPlay).toHaveBeenCalled();
  });

  it("a failed node read shows the file error and starts nothing", async () => {
    window.localStorage.setItem(VIEW_KEY + "olivia", "movies");
    stubFetch(
      server((c) => {
        if (c.url.startsWith(VID)) return { status: 200, body: { groups: movies } };
        if (c.url === "/api/v1/nodes/nod_m1") return fail(404, "not_found");
        return undefined;
      }),
    );
    const onPlay = vi.fn();
    renderVideos(onPlay);
    fireEvent.click(await screen.findByRole("button", { name: "Film" }));
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(onPlay).not.toHaveBeenCalled();
  });

  it("only a movie with copies has the copies button, found by role and name; it reads the nodes when it opens, and the first entry is the main file", async () => {
    const { calls } = openMovies();
    renderVideos();
    await screen.findByRole("button", { name: "Film" });
    const buttons = screen.getAllByRole("button", { name: "Other copies" });
    expect(buttons).toHaveLength(1);
    expect(calls.some((c) => c.url === "/api/v1/nodes/nod_m2")).toBe(false);

    buttons[0]!.focus();
    await userEvent.setup().keyboard("{Enter}");
    const items = await screen.findAllByRole("menuitem");
    expect(items.map((i) => i.textContent)).toEqual(["Film (2019).mkv", "Film (2019).2160p.mkv"]);
    expect(calls.some((c) => c.url === "/api/v1/nodes/nod_m2")).toBe(true);
    fireEvent.click(items[1]!);
    await waitFor(() => expect(getPlayback().seed?.start.id).toBe("nod_m2"));
    expect(getPlayback().seed?.selection?.map((n) => n.id)).toEqual(["nod_m2"]);
  });

  it("opens the copies menu with Space too", async () => {
    openMovies();
    renderVideos();
    await screen.findByRole("button", { name: "Film" });
    screen.getByRole("button", { name: "Other copies" }).focus();
    await userEvent.setup().keyboard(" ");
    expect((await screen.findAllByRole("menuitem")).length).toBe(2);
  });
});

describe("the TV shows view and a show's page", () => {
  const seasons = [
    {
      season: 1,
      episodes: [
        ep("nod_e1", "Show A.S01E01.mkv", { episode: 1, last_episode: 1, title: "Pilot" }),
        ep("nod_e2", "Show A.S01E02E03.mkv", { episode: 2, last_episode: 3, title: "", copies: [file("nod_e2c", "Show A.S01E02E03.1080p.mkv")] }),
      ],
    },
    { season: 0, episodes: [ep("nod_s1", "Show A.S00E01.mkv", { season: 0, episode: 1, last_episode: 1, title: "Behind" })] },
  ];

  function openShows(extra?: (c: Call) => Answer | undefined) {
    window.localStorage.setItem(VIEW_KEY + "olivia", "shows");
    return stubFetch(
      server((c) => {
        const own = extra?.(c);
        if (own !== undefined) return own;
        if (c.url.startsWith(VID)) {
          if (paramsOf(c).get("show") === "Show A") return { status: 200, body: { truncated: false, seasons } };
          if (paramsOf(c).get("show") !== null) return { status: 200, body: {} };
          return { status: 200, body: { truncated: false, groups: [showGroup({ name: "Show A", season_count: 2, episode_count: 3 }), showGroup({ name: "Show B", season_count: 1, episode_count: 1, poster_node_id: "nod_x" })] } };
        }
        return undefined;
      }),
    );
  }

  it("lists the shows in the server's order, with the seasons and episodes, as tiles and as rows", async () => {
    openShows();
    renderVideos();
    const tiles = (await screen.findAllByRole("button")).filter((b) => b.getAttribute("aria-label")?.startsWith("Show "));
    expect(tiles.map((b) => b.getAttribute("aria-label"))).toEqual(["Show A", "Show B"]);
    expect(tiles[0]!.textContent).toContain("Seasons: 2");
    expect(tiles[0]!.textContent).toContain("Episodes: 3");
    select("List");
    const r = await screen.findByRole("row", { name: "Show A" });
    expect(within(r).getByText("2")).toBeTruthy();
    expect(within(r).getByText("3")).toBeTruthy();
    expect(screen.getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Name", "Seasons", "Episodes"]);
  });

  it("opens a show with a click and with Enter, and shows the breadcrumb", async () => {
    const { calls } = openShows();
    renderVideos();
    fireEvent.click(await screen.findByRole("button", { name: "Show A" }));
    expect(await screen.findByRole("heading", { name: "Season 1" })).toBeTruthy();
    expect(calls.some((c) => paramsOf(c).get("show") === "Show A")).toBe(true);
    const nav = screen.getByRole("navigation");
    expect(nav.textContent).toContain("TV shows");
    expect(nav.textContent).toContain("Show A");
    fireEvent.click(within(nav).getByRole("button", { name: "TV shows" }));
    expect(await screen.findByRole("button", { name: "Show B" })).toBeTruthy();

    select("List");
    const r = await screen.findByRole("row", { name: "Show A" });
    r.focus();
    await userEvent.setup().keyboard("{Enter}");
    expect(await screen.findByRole("heading", { name: "Season 1" })).toBeTruthy();
  });

  it("shows the seasons in the server's order, Specials last, and the number, the title and its fallback", async () => {
    openShows();
    renderVideos();
    fireEvent.click(await screen.findByRole("button", { name: "Show A" }));
    await screen.findByRole("heading", { name: "Season 1" });
    expect(screen.getAllByRole("heading", { level: 3 }).map((h) => h.textContent)).toEqual(["Season 1", "Specials"]);
    const first = screen.getByRole("row", { name: "Show A.S01E01.mkv" });
    expect(first.textContent).toContain("E01");
    expect(first.textContent).toContain("Pilot");
    const multi = screen.getByRole("row", { name: "Show A.S01E02E03.mkv" });
    expect(multi.textContent).toContain("E02–E03");
    expect(within(multi).getAllByText("Show A.S01E02E03.mkv").length).toBeGreaterThan(0);
    expect(screen.getByRole("row", { name: "Show A.S00E01.mkv" }).textContent).toContain("E01");
  });

  it("plays an episode with the whole season, in order, from a click, and from Enter", async () => {
    openShows();
    const onPlay = vi.fn();
    renderVideos(onPlay);
    fireEvent.click(await screen.findByRole("button", { name: "Show A" }));
    fireEvent.click(await screen.findByRole("row", { name: "Show A.S01E02E03.mkv" }));
    await waitFor(() => expect(getPlayback().seed?.start.id).toBe("nod_e2"));
    expect(getPlayback().seed?.selection?.map((n) => n.id)).toEqual(["nod_e1", "nod_e2"]);
    expect(onPlay).toHaveBeenCalledTimes(1);
    stopPlayback();

    const special = screen.getByRole("row", { name: "Show A.S00E01.mkv" });
    special.focus();
    await userEvent.setup().keyboard("{Enter}");
    await waitFor(() => expect(getPlayback().seed?.start.id).toBe("nod_s1"));
    expect(getPlayback().seed?.selection?.map((n) => n.id)).toEqual(["nod_s1"]);
  });

  it("the copies button is by role and name, opens from the keyboard, lists the main file first, and plays the chosen copy in its episode's place", async () => {
    openShows();
    renderVideos();
    fireEvent.click(await screen.findByRole("button", { name: "Show A" }));
    await screen.findByRole("heading", { name: "Season 1" });
    const buttons = screen.getAllByRole("button", { name: "Other copies" });
    expect(buttons).toHaveLength(1);
    buttons[0]!.focus();
    await userEvent.setup().keyboard("{Enter}");
    const items = await screen.findAllByRole("menuitem");
    expect(items.map((i) => i.textContent)).toEqual(["Show A.S01E02E03.mkv", "Show A.S01E02E03.1080p.mkv"]);
    fireEvent.click(items[1]!);
    await waitFor(() => expect(getPlayback().seed?.start.id).toBe("nod_e2c"));
    expect(getPlayback().seed?.selection?.map((n) => n.id)).toEqual(["nod_e1", "nod_e2c"]);
  });

  it("the queue of a plain play holds each episode's first file, not a copy", async () => {
    openShows();
    renderVideos();
    fireEvent.click(await screen.findByRole("button", { name: "Show A" }));
    fireEvent.click(await screen.findByRole("row", { name: "Show A.S01E01.mkv" }));
    await waitFor(() => expect(getPlayback().seed?.start.id).toBe("nod_e1"));
    expect(getPlayback().seed?.selection?.map((n) => n.id)).toEqual(["nod_e1", "nod_e2"]);
  });

  it("the progress column reads the played list once: position of duration, and a dash for an episode not on it", async () => {
    const { calls } = openShows((c) => {
      if (c.url.startsWith(PLAYED)) return { status: 200, body: { items: [{ ...file("nod_e1", "Show A.S01E01.mkv"), position_seconds: 61, duration_seconds: 3600, played_at: "2026-12-01T00:00:00Z" }] } };
      return undefined;
    });
    renderVideos();
    fireEvent.click(await screen.findByRole("button", { name: "Show A" }));
    await screen.findByRole("heading", { name: "Season 1" });
    await waitFor(() => expect(screen.getByRole("row", { name: "Show A.S01E01.mkv" }).textContent).toContain("1:01 of 1:00:00"));
    expect(screen.getByRole("row", { name: "Show A.S01E02E03.mkv" }).textContent).toContain("—");
    const played = calls.filter((c) => c.url.startsWith(PLAYED));
    expect(played).toHaveLength(1);
    expect(paramsOf(played[0]!).get("limit")).toBe("200");
  });

  it("an unknown show keeps the table's frame with the Empty inside", async () => {
    window.localStorage.setItem(VIEW_KEY + "olivia", "shows");
    stubFetch(
      server((c) => {
        if (c.url.startsWith(VID)) {
          if (paramsOf(c).get("show") !== null) return { status: 200, body: { truncated: false } };
          return { status: 200, body: { groups: [showGroup({ name: "Gone" })] } };
        }
        return undefined;
      }),
    );
    renderVideos();
    fireEvent.click(await screen.findByRole("button", { name: "Gone" }));
    await expectEmptyTable("Gone", {
      headers: ["Episode", "Title", "Progress", "Copies"],
      title: "No TV shows",
      description: "TV shows you can reach appear here. Add some in My files.",
      action: "Go to My files",
    });
  });
});

describe("the states, each inside the table's frame", () => {
  it("search off", async () => {
    window.localStorage.setItem(VIEW_KEY + "olivia", "movies");
    stubFetch(server((c) => (c.url.startsWith(VID) ? fail(404, "not_found") : undefined)));
    renderVideos();
    await expectEmptyTable("Movies", {
      headers: ["Name", "Year", "Copies"],
      title: "The library needs search",
      description: "Search is turned off on this server, so videos and music cannot be listed here.",
    });
  });

  it("an empty library, for movies and for shows", async () => {
    window.localStorage.setItem(VIEW_KEY + "olivia", "movies");
    stubFetch(server((c) => (c.url.startsWith(VID) ? { status: 200, body: { truncated: false, groups: [] } } : undefined)));
    const view = renderVideos();
    await expectEmptyTable("Movies", {
      headers: ["Name", "Year", "Copies"],
      title: "No movies",
      description: "Movies you can reach appear here. Add some in My files.",
      action: "Go to My files",
    });
    view.unmount();
    window.localStorage.setItem(VIEW_KEY + "olivia", "shows");
    renderVideos();
    await expectEmptyTable("TV shows", {
      headers: ["Name", "Seasons", "Episodes"],
      title: "No TV shows",
      description: "TV shows you can reach appear here. Add some in My files.",
      action: "Go to My files",
    });
  });

  it("truncated says so and keeps the frame", async () => {
    window.localStorage.setItem(VIEW_KEY + "olivia", "shows");
    stubFetch(server((c) => (c.url.startsWith(VID) ? { status: 200, body: { truncated: true, groups: [] } } : undefined)));
    renderVideos();
    expect(await screen.findByText("Your library has over 12,000 videos, too many to group. All and search still work.")).toBeTruthy();
    await expectEmptyTable("TV shows", {
      headers: ["Name", "Seasons", "Episodes"],
      title: "No TV shows",
      description: "TV shows you can reach appear here. Add some in My files.",
      action: "Go to My files",
    });
  });

  it("a rate limit shows its text and a retry that asks again", async () => {
    window.localStorage.setItem(VIEW_KEY + "olivia", "movies");
    let n = 0;
    stubFetch(
      server((c) => {
        if (!c.url.startsWith(VID)) return undefined;
        n++;
        return n === 1 ? fail(429, "rate_limited") : { status: 200, body: { groups: [movie({ name: "Film", node_id: "nod_m1" })] } };
      }),
    );
    renderVideos();
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Too many searches. Wait a minute, then try again.");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("button", { name: "Film" })).toBeTruthy();
  });

  it("aborts a read when the view changes", async () => {
    window.localStorage.setItem(VIEW_KEY + "olivia", "movies");
    const { calls } = stubFetch(server((c) => (c.url.startsWith(VID) ? new Promise<Answer>(() => undefined) : undefined)));
    renderVideos();
    await waitFor(() => expect(calls.some((c) => c.url.startsWith(VID))).toBe(true));
    select("All");
    await waitFor(() => expect(calls.find((c) => c.url.startsWith(VID))!.signal?.aborted).toBe(true));
  });
});
