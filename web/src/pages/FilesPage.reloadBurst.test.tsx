// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, cleanup, render, waitFor } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider, createMemoryRouter } from "react-router-dom";
import { App as AntdApp } from "antd";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createQueryClient } from "../lib/query";
import { session, type Session } from "../lib/session";
import { writable } from "../lib/store";
import { folders } from "../lib/files/folders";
import { newPlace } from "../lib/files/newPlace";
import type { FolderAccess, Node } from "../lib/files/types";
import type { UploadItem } from "../lib/files/uploads";

// The listing is replaced by a stub that counts its renders. FilesPage renders the listing on each of its own renders, so the
// count is FilesPage's render count: every upload progress event used to redraw the whole page and its listing.
const counts = vi.hoisted(() => ({ listing: 0 }));
const uploads = vi.hoisted(() => ({ store: null as unknown as ReturnType<typeof writable<UploadItem[]>>, add: vi.fn() }));
const api = vi.hoisted(() => ({
  getMe: vi.fn(),
  childrenPage: vi.fn(),
  statOrNull: vi.fn(),
  readLimits: vi.fn(),
}));

vi.mock("../components/files/Listing", async (orig) => {
  const React = await import("react");
  return {
    ...(await orig<typeof import("../components/files/Listing")>()),
    default: () => {
      counts.listing++;
      return React.createElement("div", { "data-testid": "listing-stub" });
    },
  };
});
vi.mock("../lib/files/api", async (orig) => ({ ...(await orig<typeof import("../lib/files/api")>()), ...api }));
vi.mock("../lib/files/location", async (orig) => ({
  ...(await orig<typeof import("../lib/files/location")>()),
  locate: vi.fn(async (folder: string) => ({
    folder,
    folderName: "Team A",
    folderRole: "editor",
    dir: null,
    dirRole: "editor",
    trail: [],
    rootReachable: true,
    rootNodeID: null,
    reach: [],
    spaceNoDownload: false,
    path: "/",
  })),
}));
vi.mock("../lib/files/folders", async () => {
  const { userWritable } = await import("../lib/store");
  return { folders: userWritable([]), hiddenFolders: userWritable([]), loadFolders: async () => [], loadHiddenFolders: async () => [] };
});
vi.mock("../lib/files/uploads", async () => {
  const { writable } = await import("../lib/store");
  uploads.store = writable<UploadItem[]>([]);
  return { uploads: uploads.store, manager: { add: uploads.add, setChunkSize: vi.fn() }, conflictAsk: writable<string | null>(null) };
});
vi.mock("../lib/stars", () => ({ starNode: vi.fn(), unstarNode: vi.fn() }));
vi.mock("../lib/storage/api", async (orig) => ({
  ...(await orig<typeof import("../lib/storage/api")>()),
  refreshMyStorage: vi.fn(async () => undefined),
}));

import FilesPage from "./FilesPage";

const FOLDER = "/files/fld_aaaaaaaa";
const row = { id: "nod_aaaaaaaa", folder_id: "fld_aaaaaaaa", parent_id: null, name: "alpha.txt", kind: "file", size: 10, mime_type: "text/plain", created_at: "2026-10-01T00:00:00Z", modified_at: "2026-10-01T00:00:00Z", role: "editor", no_download: false, editors_can_share: false } as Node;
const space = { id: "fld_aaaaaaaa", name: "Team A", role: "editor", root_node_id: null, no_download_for_viewers: false } as unknown as FolderAccess;

function signedAs(id: string): Session {
  return {
    user: { id, email: `${id}@example.com`, display_name: `Name ${id}`, role: "member", locale: "en", status: "active" },
    account: null,
    csrf: "t1",
    publicLinks: false,
  } as unknown as Session;
}

function file(id: number, status: UploadItem["status"]): UploadItem {
  return {
    id,
    name: `big-${id}.bin`,
    size: 40 * 1024 * 1024,
    mime: "application/octet-stream",
    lastModified: 0,
    offset: 0,
    speed: 0,
    status,
    target: { folder: "fld_aaaaaaaa" },
    onConflict: "fail",
    url: null,
    nodeID: null,
    error: null,
    suggested: "",
    head: "",
  } as unknown as UploadItem;
}

function renderAt(path: string) {
  const qc = createQueryClient();
  const router = createMemoryRouter([{ path: "*", element: <FilesPage /> }], { initialEntries: [path] });
  render(
    <QueryClientProvider client={qc}>
      <AntdApp>
        <RouterProvider router={router} />
      </AntdApp>
    </QueryClientProvider>,
  );
  return { router };
}

beforeEach(() => {
  counts.listing = 0;
  session.set(signedAs("u1"));
  folders.set([space]);
  api.getMe.mockResolvedValue({ personal_folder_id: "fld_me" });
  api.readLimits.mockResolvedValue({ max_chunk_size: 1048576, max_file_size: 1 });
  api.statOrNull.mockResolvedValue(null);
  api.childrenPage.mockResolvedValue({ items: [row] as Node[], next_cursor: undefined });
  uploads.store.set([]);
});

afterEach(() => {
  cleanup();
  session.set(null);
  folders.set([]);
  newPlace.set(null);
  vi.clearAllMocks();
});

// pf3l1: the listing asks 1500px ahead of the scroll, and a burst of finished uploads reads it once.
const finish = (n: number) => act(() => uploads.store.set(Array.from({ length: n }, (_, i) => file(i + 1, "done"))));

describe("the files page asks ahead (pf3l1)", () => {
  it("watches the end of the listing with a 1500px root margin", async () => {
    const options: (IntersectionObserverInit | undefined)[] = [];
    class Spy {
      constructor(_cb: unknown, o?: IntersectionObserverInit) {
        options.push(o);
      }
      observe() {}
      disconnect() {}
      unobserve() {}
      takeRecords() {
        return [];
      }
    }
    vi.stubGlobal("IntersectionObserver", Spy);
    api.childrenPage.mockResolvedValue({ items: [row] as Node[], next_cursor: "c1" });
    renderAt(FOLDER);
    await waitFor(() => expect(options.length).toBeGreaterThan(0));
    expect(options.every((o) => o?.rootMargin === "1500px")).toBe(true);
    vi.unstubAllGlobals();
  });
});

describe("finished uploads read the listing once a burst (pf3l1)", () => {
  async function ready() {
    const view = renderAt(FOLDER);
    await waitFor(() => expect(api.childrenPage).toHaveBeenCalled());
    await waitFor(() => expect(counts.listing).toBeGreaterThan(0));
    await new Promise((r) => setTimeout(r, 50));
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    api.childrenPage.mockClear();
    return view;
  }
  const reads = () => api.childrenPage.mock.calls.length;
  const tick = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));

  afterEach(() => {
    vi.useRealTimers();
  });

  it("ten uploads finishing within a second read the listing once", async () => {
    await ready();
    for (let i = 1; i <= 10; i++) {
      finish(i);
      await tick(90);
    }
    expect(reads()).toBe(0);
    await tick(1100);
    expect(reads()).toBe(1);
    await tick(10_000);
    expect(reads()).toBe(1);
  });

  it("one upload reads the listing once, a second after it finishes", async () => {
    await ready();
    finish(1);
    await tick(900);
    expect(reads()).toBe(0);
    await tick(200);
    expect(reads()).toBe(1);
  });

  it("finishes every half second for 12 s read the listing at least every 5 s", async () => {
    await ready();
    const at: number[] = [];
    let seen = 0;
    for (let t = 0; t < 12_000; t += 500) {
      finish(t / 500 + 1);
      await tick(500);
      if (reads() > seen) {
        at.push(t + 500);
        seen = reads();
      }
    }
    expect(at.length).toBeGreaterThanOrEqual(2);
    expect(at[0]).toBeLessThanOrEqual(5000);
    for (let i = 1; i < at.length; i++) expect(at[i] - at[i - 1]).toBeLessThanOrEqual(5500);
    expect(12_000 - at[at.length - 1]).toBeLessThanOrEqual(5500);
  });

  it("a change of folder before the timer fires drops the read of the old folder", async () => {
    const { router } = await ready();
    finish(1);
    await tick(300);
    await act(async () => {
      await router.navigate("/files/fld_bbbbbbbb");
    });
    await tick(3000);
    const forOld = api.childrenPage.mock.calls.filter((c) => c[0] === "fld_aaaaaaaa");
    expect(forOld).toHaveLength(0);
  });
});
