// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createQueryClient, queryKey } from "../../lib/query";
import { resetUserStores } from "../../lib/store";
import { ApiError } from "../../lib/apiError";
import { session, type Session } from "../../lib/session";
import type { FolderAccess, Node } from "../../lib/files/types";
import { DEFAULT_TREE, MAX_EXPANDED, type TreeState } from "../../lib/files/treeState";
import { SIDEBAR, type Sidebar } from "../../theme/tokens";
import { sidebarRow } from "../../theme/sidebarRow";
import { theme as antdTheme } from "antd";

const api = vi.hoisted(() => ({ childrenPage: vi.fn() }));
vi.mock("../../lib/files/api", async (orig) => ({ ...(await orig<typeof import("../../lib/files/api")>()), ...api }));

// rowRenders counts the renders of the tree's rows: each row reads the language once per render.
const rowRenders = vi.hoisted(() => ({ n: 0 }));
vi.mock("../../lib/i18n", async (orig) => {
  const real = await orig<typeof import("../../lib/i18n")>();
  return {
    ...real,
    useLang: () => {
      rowRenders.n += 1;
      return real.useLang();
    },
  };
});

import FolderTree from "./FolderTree";

const space = (id: string, name: string, extra: Partial<FolderAccess> = {}): FolderAccess => ({
  id,
  name,
  kind: "team",
  access: "write",
  role: "editor",
  members_only: false,
  sharing_managers_only: false,
  no_download_for_viewers: false,
  allow_links: false,
  ...extra,
});
const dir = (id: string, name: string, role: Node["role"] = "editor"): Node => ({
  id,
  folder_id: "fld_a",
  parent_id: null,
  name,
  kind: "dir",
  size: 0,
  created_at: "",
  modified_at: "",
  role,
  no_download: false,
  editors_can_share: false,
});

let latest: TreeState = DEFAULT_TREE;
// changes counts the states the tree sends its parent: a loop shows as a count that does not stop.
let changes = 0;
// client is the query client of the mounted harness, for tests that refetch a folder.
let client: ReturnType<typeof createQueryClient> | null = null;
const onOpen = vi.fn();

// Harness keeps the state the way the page does: it is the parent's, and changes come back through onChange.
function Harness({
  folder = "fld_a",
  chain = [] as string[],
  start = DEFAULT_TREE,
  coarse = false,
  top,
  colours,
  spaceEnd,
}: {
  folder?: string;
  chain?: string[];
  start?: TreeState;
  coarse?: boolean;
  top?: { id: string; name: string; role: string | undefined };
  colours?: Sidebar;
  spaceEnd?: (s: FolderAccess) => ReactNode;
}) {
  const [state, setState] = useState(start);
  // One client for the whole mount, as the app has: a rerender with a new place must not forget what was read.
  const [qc] = useState(createQueryClient);
  client = qc;
  latest = state;
  return (
    <QueryClientProvider client={qc}>
      <FolderTree
        spaces={[space("fld_a", "Team A"), space("fld_me", "Mine", { kind: "personal" })]}
        folder={folder}
        marking
        chain={chain}
        state={state}
        onChange={(n) => {
          changes += 1;
          latest = n;
          setState(n);
        }}
        onOpen={onOpen}
        coarse={coarse}
        top={top}
        colours={colours}
        spaceEnd={spaceEnd}
      />
    </QueryClientProvider>
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  latest = DEFAULT_TREE;
  changes = 0;
  // The reveal's hold and the failures already announced are kept in the user's stores: each test starts with none.
  resetUserStores();
  session.set({ user: { id: "u1", email: "a@example.com", display_name: "A", role: "member", locale: "en", status: "active" }, account: null, csrf: "t", publicLinks: false } as Session);
  api.childrenPage.mockImplementation(async (folder: string, d: string | null) => {
    if (folder === "fld_a" && d === null) return { items: [dir("nod_one", "Docs"), dir("nod_two", "Pics", "viewer")], next_cursor: undefined };
    if (d === "nod_one") return { items: [dir("nod_deep", "Deep")], next_cursor: undefined };
    return { items: [], next_cursor: undefined };
  });
});
afterEach(() => session.set(null));

describe("the folder tree", () => {
  it("lists the spaces, with the personal one called My files, and reads nothing until one is opened", () => {
    render(<Harness folder="fld_zz" />);
    expect(screen.getByRole("tree", { name: "Folders" })).toBeTruthy();
    expect(screen.getByText("Team A")).toBeTruthy();
    expect(screen.getByText("My files")).toBeTruthy();
    expect(api.childrenPage).not.toHaveBeenCalled();
  });

  it("opens a space on its arrow, reads its folders once, sorted by name, and keeps the opened state", async () => {
    render(<Harness folder="fld_zz" />);
    fireEvent.click(screen.getByRole("button", { name: "Expand Team A" }));
    expect(await screen.findByText("Docs")).toBeTruthy();
    expect(screen.getByText("Pics")).toBeTruthy();
    expect(api.childrenPage).toHaveBeenCalledTimes(1);
    expect(api.childrenPage).toHaveBeenCalledWith("fld_a", null, undefined, { key: "name", dir: "asc" });
    expect(latest.expanded).toContain("fld_a");
    // A second level opens the same way, and closing keeps nothing read twice.
    fireEvent.click(screen.getByRole("button", { name: "Expand Docs" }));
    expect(await screen.findByText("Deep")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Collapse Team A" }));
    expect(screen.queryByText("Docs")).toBeNull();
    expect(latest.expanded).toContain("nod_one");
    expect(latest.expanded).not.toContain("fld_a");
  });

  it("opens a folder in the listing when its name is clicked, and does not open it for the arrow", async () => {
    render(<Harness start={{ expanded: ["fld_a"] }} />);
    fireEvent.click(await screen.findByText("Docs"));
    expect(onOpen).toHaveBeenCalledWith("fld_a", "nod_one");
    onOpen.mockClear();
    fireEvent.click(screen.getByRole("button", { name: "Expand Docs" }));
    expect(onOpen).not.toHaveBeenCalled();
  });

  // Decision 88 (changes decision 69): a place deep in the tree opens the folders on the way to it, top down, and marks the place's
  // own row. Until the way is read, the nearest row on screen keeps the mark.
  it("opens the folders on the way to a place that is folded away, and marks the place's own row", async () => {
    render(<Harness folder="fld_a" chain={["nod_one", "nod_deep"]} />);
    expect(screen.getByRole("treeitem", { name: "Team A" }).getAttribute("aria-current")).toBe("location");
    expect(await screen.findByText("Deep")).toBeTruthy();
    expect(screen.getByRole("treeitem", { name: "Deep" }).getAttribute("aria-current")).toBe("location");
    expect(screen.getByRole("treeitem", { name: "Docs" }).getAttribute("aria-current")).toBeNull();
    expect(latest.expanded).toEqual(["fld_a", "nod_one"]);
  });

  // Decision 69: the place changes after the tree is mounted: no folder on its way opens, and a row is marked only
  // when it is on screen.
  // Decision 88: a place changed after mount opens the way to it. A place whose folder is not in the tree (no space or top folder
  // is shown for it) opens nothing and marks nothing, so that rule of decision 69 is kept.
  it("a place changed after mount opens the way to it (decision 88); a place outside the tree opens nothing and marks nothing", async () => {
    const { rerender, unmount } = render(<Harness folder="fld_a" />);
    expect(screen.getByRole("treeitem", { name: "Team A" }).getAttribute("aria-current")).toBe("location");
    rerender(<Harness folder="fld_a" chain={["nod_one", "nod_deep"]} />);
    expect(await screen.findByRole("treeitem", { name: "Deep" })).toBeTruthy();
    expect(latest.expanded).toEqual(["fld_a", "nod_one"]);
    unmount();
    // A fresh mount for a place outside the tree: nothing is read, opened or marked.
    render(<Harness folder="fld_deep" chain={["nod_one", "nod_deep"]} />);
    await new Promise((r) => setTimeout(r, 20));
    expect(document.querySelector('[aria-current="location"]')).toBeNull();
    expect(screen.queryByRole("treeitem", { name: "Deep" })).toBeNull();
    expect(screen.queryByText("Docs")).toBeNull();
    expect(latest.expanded).toEqual([]);
    expect(api.childrenPage).toHaveBeenCalledTimes(2);
  });

  // The start is folded: the reveal opens the branches above the place, and the place's own row is then the mark.
  it("marks the place's own row once the branches above it are read, and no row above it", async () => {
    render(<Harness folder="fld_a" chain={["nod_one", "nod_deep"]} />);
    const deep = await screen.findByRole("treeitem", { name: "Deep" });
    expect(deep.getAttribute("aria-current")).toBe("location");
    expect(screen.getByRole("treeitem", { name: "Docs" }).getAttribute("aria-current")).toBeNull();
    expect(screen.getByRole("treeitem", { name: "Team A" }).getAttribute("aria-current")).toBeNull();
  });

  it("does not open a folder again that the person closed, while the place stays the same", async () => {
    render(<Harness folder="fld_a" chain={["nod_one"]} start={{ expanded: ["fld_a"] }} />);
    await screen.findByText("Docs");
    fireEvent.click(screen.getByRole("button", { name: "Collapse Team A" }));
    await waitFor(() => expect(screen.queryByText("Docs")).toBeNull());
    expect(latest.expanded).not.toContain("fld_a");
  });

  // fu8: a folder opened again reads its folders again, so one added while it was closed is shown. The clock is frozen,
  // so the reopening always falls inside the window in which a read is fresh.
  it("lists a folder added while a folder was closed, when it is opened again inside the window (fu8)", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      render(<Harness folder="fld_a" chain={["nod_one"]} start={{ expanded: ["fld_a"] }} />);
      await screen.findByText("Docs");
      fireEvent.click(screen.getByRole("button", { name: "Collapse Team A" }));
      await waitFor(() => expect(screen.queryByText("Docs")).toBeNull());
      api.childrenPage.mockImplementation(async (folder: string, d: string | null) =>
        folder === "fld_a" && d === null ? { items: [dir("nod_one", "Docs"), dir("nod_new", "Added")], next_cursor: undefined } : { items: [], next_cursor: undefined },
      );
      fireEvent.click(screen.getByRole("button", { name: "Expand Team A" }));
      await screen.findByText("Added");
    } finally {
      vi.useRealTimers();
    }
  });

  it("makes every folder a place to drop, with the role there and the ids on the way down", async () => {
    render(<Harness start={{ expanded: ["fld_a", "nod_one"] }} />);
    const deep = (await screen.findByText("Deep")).closest<HTMLElement>(".tree-row") as HTMLElement;
    expect(deep.dataset.dropFolder).toBe("fld_a");
    expect(deep.dataset.dropDir).toBe("nod_deep");
    expect(deep.dataset.dropPath).toBe("fld_a,nod_one,nod_deep");
    const pics = screen.getByText("Pics").closest<HTMLElement>(".tree-row") as HTMLElement;
    expect(pics.dataset.dropRole).toBe("viewer");
    const root = screen.getByText("Team A").closest<HTMLElement>(".tree-row") as HTMLElement;
    expect(root.dataset.dropDir).toBe("");
    expect(root.dataset.dropRole).toBe("editor");
  });

  it("makes a folder a drag source with its own id, space, parent, name and role, but not a space's root (decision 104)", async () => {
    render(<Harness start={{ expanded: ["fld_a", "nod_one"] }} />);
    const deep = (await screen.findByText("Deep")).closest<HTMLElement>(".tree-row") as HTMLElement;
    expect(deep.dataset.treeDrag).toBe("nod_deep");
    expect(deep.dataset.treeSpace).toBe("fld_a");
    expect(deep.dataset.treeParent).toBe("nod_one");
    expect(deep.dataset.treeName).toBe("Deep");
    expect(deep.dataset.treeRole).toBe("editor");
    const docs = screen.getByText("Docs").closest<HTMLElement>(".tree-row") as HTMLElement;
    expect(docs.dataset.treeDrag).toBe("nod_one");
    expect(docs.dataset.treeParent).toBe("");
    const pics = screen.getByText("Pics").closest<HTMLElement>(".tree-row") as HTMLElement;
    expect(pics.dataset.treeDrag).toBe("nod_two");
    const root = screen.getByText("Team A").closest<HTMLElement>(".tree-row") as HTMLElement;
    expect(root.dataset.treeDrag).toBeUndefined();
  });

  it("does not make a top folder a drag source: there is no place to move it from", () => {
    render(<Harness folder="fld_a" top={{ id: "nod_top", name: "Shared", role: "editor" }} />);
    const shared = screen.getByText("Shared").closest<HTMLElement>(".tree-row") as HTMLElement;
    expect(shared.dataset.treeDrag).toBeUndefined();
    expect(shared.dataset.dropDir).toBe("nod_top");
  });

  it("shows an error with a Retry when a folder cannot be read, and reads again on Retry", async () => {
    api.childrenPage.mockRejectedValueOnce(new ApiError(500, "internal", {}, 0)).mockRejectedValueOnce(new ApiError(500, "internal", {}, 0));
    render(<Harness start={{ expanded: ["fld_a"] }} />);
    const alert = await screen.findByRole("alert", undefined, { timeout: 8000 });
    expect(within(alert).getByText(/could not be loaded/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByText("Docs")).toBeTruthy();
  });

  it("makes the arrow and the link 44 px on a finger, and smaller with a mouse", async () => {
    const { unmount } = render(<Harness coarse start={{ expanded: ["fld_a"] }} />);
    await screen.findByText("Docs");
    const arrow = screen.getByRole("button", { name: "Collapse Team A" });
    expect(arrow.getAttribute("style")).toContain("min-block-size: 44px");
    expect(arrow.getAttribute("style")).toContain("min-inline-size: 44px");
    const link = screen.getByText("Docs").closest("a") as HTMLElement;
    expect(link.getAttribute("style")).toContain("min-block-size: 44px");
    unmount();
    render(<Harness start={{ expanded: ["fld_a"] }} />);
    await screen.findByText("Docs");
    expect((screen.getByRole("button", { name: "Collapse Team A" }).getAttribute("style") ?? "")).toContain("min-block-size: 24px");
  });

  it("shows no failure and no Retry for a space whose root the server says is not there for this person", async () => {
    api.childrenPage.mockRejectedValue(new ApiError(404, "not_found", {}, 0));
    render(<Harness folder="fld_zz" start={{ expanded: ["fld_a"] }} />);
    await waitFor(() => expect(api.childrenPage).toHaveBeenCalled());
    await waitFor(() => expect(screen.queryByRole("status")).toBeNull());
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
    // The space has nothing to open once the server has said so.
    await waitFor(() => expect(screen.queryByRole("button", { name: /Collapse Team A|Expand Team A/ })).toBeNull());
  });

  it("starts at the folder the person was given when the space's root is not theirs, and reads from there", async () => {
    render(<Harness folder="fld_a" chain={["nod_top", "nod_below"]} top={{ id: "nod_top", name: "Open", role: "viewer" }} />);
    // The space's own root is not in the tree. The given folder is a row, and it is the mark until the way below it is read (decision 88:
    // the given folder is on the way, so it is opened and read; the place below it is not in its listing, so it stays the mark).
    expect(screen.queryByText("Team A")).toBeNull();
    const top = screen.getByText("Open").closest<HTMLElement>(".tree-row") as HTMLElement;
    expect(top.parentElement?.getAttribute("aria-current")).toBe("location");
    await waitFor(() => expect(api.childrenPage).toHaveBeenCalledWith("fld_a", "nod_top", undefined, { key: "name", dir: "asc" }));
    expect(api.childrenPage).not.toHaveBeenCalledWith("fld_a", null, expect.anything(), expect.anything());
    expect(top.dataset.dropDir).toBe("nod_top");
    expect(top.dataset.dropPath).toBe("fld_a,nod_top");
    expect(top.dataset.dropRole).toBe("viewer");
    expect(screen.getByText("My files")).toBeTruthy();
  });

  it("moves with the arrow keys, opens with Enter, and opens and closes with Right and Left", async () => {
    render(<Harness start={{ expanded: ["fld_a"] }} />);
    await screen.findByText("Docs");
    const items = () => screen.getAllByRole("treeitem");
    items()[0].focus();
    fireEvent.keyDown(items()[0], { key: "ArrowDown" });
    expect(document.activeElement).toBe(items()[1]);
    fireEvent.keyDown(document.activeElement as Element, { key: "Enter" });
    expect(onOpen).toHaveBeenCalledWith("fld_a", "nod_one");
    fireEvent.keyDown(document.activeElement as Element, { key: "ArrowRight" });
    await screen.findByText("Deep");
    fireEvent.keyDown(document.activeElement as Element, { key: "ArrowLeft" });
    await waitFor(() => expect(screen.queryByText("Deep")).toBeNull());
    fireEvent.keyDown(document.activeElement as Element, { key: "ArrowLeft" });
    expect((document.activeElement as HTMLElement).dataset.treeKey).toBe("fld_a");
  });

  // The one tab stop is always on a row that is rendered: the place's row when it is shown, else the first row.
  it("keeps one tab stop on a rendered row when the place is not in the tree", () => {
    render(<Harness folder="fld_zz" chain={["nod_gone"]} />);
    const stops = Array.from(document.querySelectorAll<HTMLElement>('[role="treeitem"]')).filter((x) => x.tabIndex === 0);
    expect(stops).toHaveLength(1);
    expect(stops[0].dataset.treeKey).toBe("fld_a");
  });

  // A row is named by its own folder, not by the folders and arrows under it.
  it("names each treeitem by its own folder, not by the folders and arrows under it", async () => {
    render(<Harness start={{ expanded: ["fld_a", "nod_one"] }} />);
    expect(screen.getByRole("treeitem", { name: "Team A" }).dataset.treeKey).toBe("fld_a");
    expect((await screen.findByRole("treeitem", { name: "Docs" })).dataset.treeKey).toBe("nod_one");
  });

  // A file dragged from the desktop onto the tree does not navigate the browser away from the app.
  it("does not let a file dropped on the tree leave the page", () => {
    render(<Harness />);
    const dt = { types: ["Files"], files: [new File(["x"], "d.txt")], items: [], dropEffect: "none" };
    const kept = fireEvent.drop(screen.getByTestId("folder-tree"), { dataTransfer: dt });
    expect(kept).toBe(false);
  });
});

// Decision 88: the sidebar's tree opens the way to the folder being viewed, top down, and marks that folder's own row. The tests use
// a folder three levels below the space's root, so the way has three folders on it (the space's root and two more).
describe("the folder tree opens the way to the place (decision 88)", () => {
  const readThreeDeep = async (folder: string, d: string | null) => {
    if (folder === "fld_a" && d === null) return { items: [dir("nod_one", "Docs"), dir("nod_two", "Pics", "viewer")], next_cursor: undefined };
    if (d === "nod_one") return { items: [dir("nod_deep", "Deep")], next_cursor: undefined };
    if (d === "nod_deep") return { items: [dir("nod_third", "Third")], next_cursor: undefined };
    return { items: [], next_cursor: undefined };
  };
  const threeDeep = () => api.childrenPage.mockImplementation(readThreeDeep);
  const deep = ["nod_one", "nod_deep", "nod_third"];
  const reads = () => api.childrenPage.mock.calls.map((c) => c[1]);

  it("opens the three folders on the way, each read once and top down, and marks the viewed folder's row", async () => {
    threeDeep();
    render(<Harness folder="fld_a" chain={deep} />);
    expect(await screen.findByRole("treeitem", { name: "Third" })).toBeTruthy();
    expect(screen.getByRole("treeitem", { name: "Third" }).getAttribute("aria-current")).toBe("location");
    expect(reads()).toEqual([null, "nod_one", "nod_deep"]);
    expect(latest.expanded).toEqual(["fld_a", "nod_one", "nod_deep"]);
  });

  it("opens nothing when the place is a space's own root, as landing on My files, and the next deep place opens its way", async () => {
    threeDeep();
    const { rerender } = render(<Harness folder="fld_me" chain={[]} />);
    expect(screen.getByRole("treeitem", { name: "My files" }).getAttribute("aria-current")).toBe("location");
    await new Promise((r) => setTimeout(r, 0));
    expect(api.childrenPage).not.toHaveBeenCalled();
    expect(latest.expanded).toEqual([]);
    rerender(<Harness folder="fld_a" chain={deep} />);
    expect(await screen.findByRole("treeitem", { name: "Third" })).toBeTruthy();
  });

  it("stops the way when the place changes while it is read: the old way is not opened, and the new place is marked", async () => {
    threeDeep();
    let release: () => void = () => undefined;
    const gate = new Promise<void>((r) => (release = r));
    api.childrenPage.mockImplementation(async (folder: string, d: string | null) => {
      if (folder === "fld_a" && d === null) await gate;
      return readThreeDeep(folder, d);
    });
    const { rerender } = render(<Harness folder="fld_a" chain={deep} />);
    await waitFor(() => expect(api.childrenPage).toHaveBeenCalledWith("fld_a", null, undefined, expect.anything()));
    rerender(<Harness folder="fld_a" chain={["nod_two"]} />);
    release();
    expect(await screen.findByRole("treeitem", { name: "Pics" })).toBeTruthy();
    await waitFor(() => expect(screen.getByRole("treeitem", { name: "Pics" }).getAttribute("aria-current")).toBe("location"));
    expect(latest.expanded).toEqual(["fld_a"]);
    expect(reads()).not.toContain("nod_one");
    expect(reads()).not.toContain("nod_deep");
  });

  it("a hand close on the way moves the mark to that folder and stops the way; the next change of place reveals again", async () => {
    threeDeep();
    const { rerender } = render(<Harness folder="fld_a" chain={deep} />);
    expect(await screen.findByRole("treeitem", { name: "Third" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Collapse Docs" }));
    expect(screen.getByRole("treeitem", { name: "Docs" }).getAttribute("aria-current")).toBe("location");
    expect(screen.queryByRole("treeitem", { name: "Third" })).toBeNull();
    await new Promise((r) => setTimeout(r, 0));
    expect(latest.expanded).not.toContain("nod_one");
    expect(screen.queryByRole("treeitem", { name: "Deep" })).toBeNull();
    // Another place, then the deep one again: the way is revealed again.
    rerender(<Harness folder="fld_a" chain={["nod_two"]} />);
    await waitFor(() => expect(screen.getByRole("treeitem", { name: "Pics" }).getAttribute("aria-current")).toBe("location"));
    rerender(<Harness folder="fld_a" chain={deep} />);
    expect(await screen.findByRole("treeitem", { name: "Third" })).toBeTruthy();
    expect(latest.expanded).toEqual(expect.arrayContaining(["fld_a", "nod_one", "nod_deep"]));
  });

  it("a folder on the way that fails to read leaves the mark on the deepest row that did read, and says only the failure", async () => {
    api.childrenPage.mockImplementation(async (folder: string, d: string | null) => {
      if (folder === "fld_a" && d === null) return { items: [dir("nod_one", "Docs")], next_cursor: undefined };
      throw new ApiError(500, "internal", {}, 0);
    });
    render(<Harness folder="fld_a" chain={deep} />);
    const alert = await screen.findByRole("alert", undefined, { timeout: 8000 });
    expect(within(alert).getByText(/could not be loaded/)).toBeTruthy();
    expect(screen.getByRole("treeitem", { name: "Team A" }).getAttribute("aria-current")).toBe("location");
    expect(screen.getByRole("treeitem", { name: "Docs" }).getAttribute("aria-current")).toBeNull();
    expect(screen.queryByRole("treeitem", { name: "Third" })).toBeNull();
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    // The root, then the folder that failed, which the client retries once: no other read.
    expect(reads()).toEqual([null, "nod_one", "nod_one"]);
  });

  // A way longer than the saved cap (60 folders) is opened and kept: every folder on it is open once the reveal settles, and the
  // reveal makes one change per folder, not a loop.
  it("opens a way of 70 folders, keeps all of them open, and the reveal makes one change per folder", async () => {
    const depth = 70;
    api.childrenPage.mockImplementation(async (folder: string, d: string | null) => {
      if (folder === "fld_a" && d === null) return { items: [dir("nod_1", "F1")], next_cursor: undefined };
      const i = Number(String(d).slice(4));
      return { items: i < depth ? [dir(`nod_${i + 1}`, `F${i + 1}`)] : [], next_cursor: undefined };
    });
    const chain = Array.from({ length: depth }, (_, i) => `nod_${i + 1}`);
    render(<Harness folder="fld_a" chain={chain} />);
    const way = ["fld_a", ...chain.slice(0, -1)];
    // The reads resolve at once (microtasks, no timers), so the wait is for the condition itself: every folder on the way is open and read,
    // and the viewed folder is marked. The timeout is generous and does not decide the result; a loop would never meet the condition.
    await waitFor(
      () => {
        expect(latest.expanded).toEqual(expect.arrayContaining(way));
        expect(reads()).toHaveLength(way.length);
        expect(screen.getByRole("treeitem", { name: `F${depth}` }).getAttribute("aria-current")).toBe("location");
      },
      { timeout: 30_000 },
    );
    expect(latest.expanded).toHaveLength(way.length);
    // One change per folder opened: a loop would send more changes than the way has folders.
    expect(changes).toBeLessThanOrEqual(way.length + 2);
    // The test's own limit is above the wait's, so a slow machine meets the wait instead of the default 20 s test limit.
  }, 45_000);

  // A step of the reveal draws the rows whose own flag changed, not the whole tree: the work for a way of n folders grows with n, not with n
  // squared. Measured on a way of 30: about 210 renders of rows; with every row drawn again at each step it is about 1000.
  it("the reveal of a way draws each row a few times, not once per step", async () => {
    const depth = 30;
    api.childrenPage.mockImplementation(async (folder: string, d: string | null) => {
      if (folder === "fld_a" && d === null) return { items: [dir("nod_1", "F1")], next_cursor: undefined };
      const i = Number(String(d).slice(4));
      return { items: i < depth ? [dir(`nod_${i + 1}`, `F${i + 1}`)] : [], next_cursor: undefined };
    });
    const chain = Array.from({ length: depth }, (_, i) => `nod_${i + 1}`);
    rowRenders.n = 0;
    render(<Harness folder="fld_a" chain={chain} />);
    await waitFor(() => expect(latest.expanded).toHaveLength(depth), { timeout: 30_000 });
    expect(await screen.findByRole("treeitem", { name: `F${depth}` })).toBeTruthy();
    expect(rowRenders.n).toBeLessThan(depth * 12);
  }, 45_000);

  // Decision 88: the saved cap forgets by last use. The place passes through Team A, which moves it to the end of the list,
  // so when the list is full and another folder is opened by hand, the folder opened longest ago that the place did not pass through
  // is the one forgotten. Without the move (touchExpanded in the reveal), Team A, opened first, is the one forgotten.
  it("the cap forgets the folder least used, not the one opened first: a folder the place passes through is kept", async () => {
    const others = Array.from({ length: MAX_EXPANDED - 1 }, (_, i) => `old_${i}`);
    const { rerender } = render(<Harness folder="fld_a" chain={["nod_two"]} start={{ expanded: ["fld_a", ...others] }} />);
    await waitFor(() => expect(latest.expanded.at(-1)).toBe("fld_a"));
    // Another place, whose way does not pass through Team A. Docs, in Team A's branch, is opened by hand: the list is full.
    rerender(<Harness folder="fld_me" chain={[]} />);
    fireEvent.click(await screen.findByRole("button", { name: "Expand Docs" }));
    expect(latest.expanded).toContain("fld_a");
    expect(latest.expanded).toContain("nod_one");
    expect(latest.expanded).not.toContain("old_0");
    expect(latest.expanded).toHaveLength(MAX_EXPANDED);
  });

  // Decision 88: a render that carries a state the tree sent earlier, before the parent has applied it, must not take the tree
  // back to that state. A change made next (here, a click) builds on the state the tree last sent, so the folder the reveal just opened is kept.
  it("a click before the parent applies a reveal keeps the folder the reveal opened", async () => {
    const sent: TreeState[] = [];
    const qc = createQueryClient();
    const start: TreeState = { expanded: ["fld_a"] };
    const Deferred = ({ state }: { state: TreeState }) => (
      <QueryClientProvider client={qc}>
        <FolderTree
          spaces={[space("fld_a", "Team A"), space("fld_me", "Mine", { kind: "personal" })]}
          folder="fld_a"
          chain={["nod_one", "nod_deep"]}
          marking
          state={state}
          onChange={(n) => {
            sent.push(n);
          }}
          onOpen={onOpen}
          coarse={false}
        />
      </QueryClientProvider>
    );
    const { rerender } = render(<Deferred state={start} />);
    // The reveal opens Docs, on the way. The parent does not apply it: its state is still the start.
    await waitFor(() => expect(sent.at(-1)?.expanded).toEqual(["fld_a", "nod_one"]));
    // A render with the state the parent still holds (the same object), then a click before the parent has applied the reveal.
    rerender(<Deferred state={start} />);
    fireEvent.click(screen.getByRole("button", { name: "Collapse Team A" }));
    expect(sent.at(-1)?.expanded).toEqual(["nod_one"]);
  });

  // A hand close holds until the place changes, across a remount of the tree (the rail, the drawer, a breakpoint).
  it("a folder closed by hand on the way stays closed when the tree is mounted again for the same place", async () => {
    const first = render(<Harness folder="fld_a" chain={["nod_one", "nod_deep"]} />);
    expect(await screen.findByText("Deep")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Collapse Docs" }));
    expect(screen.queryByText("Deep")).toBeNull();
    first.unmount();
    render(<Harness folder="fld_a" chain={["nod_one", "nod_deep"]} start={latest} />);
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByText("Deep")).toBeNull();
    expect(latest.expanded).not.toContain("nod_one");
    expect(screen.getByRole("treeitem", { name: "Docs" }).getAttribute("aria-current")).toBe("location");
  });

  // A failed read on the way is announced once. A later change of place shows the same failure quietly, with its Try again.
  it("announces a failed read on the way once, and shows it without an alert on a later change of place", async () => {
    api.childrenPage.mockImplementation(async (folder: string, d: string | null) => {
      if (folder === "fld_a" && d === null) return { items: [dir("nod_one", "Docs"), dir("nod_two", "Pics", "viewer")], next_cursor: undefined };
      if (d === "nod_one") throw new ApiError(500, "internal", {}, 0);
      return { items: [], next_cursor: undefined };
    });
    const { rerender } = render(<Harness folder="fld_a" chain={["nod_one", "nod_deep"]} />);
    await screen.findByRole("alert", undefined, { timeout: 8000 });
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    rerender(<Harness folder="fld_a" chain={["nod_two"]} />);
    await waitFor(() => expect(screen.getByRole("treeitem", { name: "Pics" }).getAttribute("aria-current")).toBe("location"));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByText(/could not be loaded/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
    rerender(<Harness folder="fld_a" chain={["nod_one", "nod_deep"]} />);
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  // A refetch that fails keeps the folder's children on screen, so the folder is still a row on the way and can take the mark.
  it("a folder whose refetch fails keeps its children, and its row stays the mark", async () => {
    render(<Harness folder="fld_a" chain={["nod_one", "nod_gone"]} />);
    expect(await screen.findByRole("treeitem", { name: "Docs" })).toBeTruthy();
    expect(screen.getByRole("treeitem", { name: "Docs" }).getAttribute("aria-current")).toBe("location");
    api.childrenPage.mockRejectedValue(new ApiError(500, "internal", {}, 0));
    await client?.invalidateQueries({ queryKey: queryKey("tree", "fld_a", "nod_one") });
    await screen.findByRole("alert", undefined, { timeout: 8000 });
    expect(screen.getByText("Deep")).toBeTruthy();
    expect(screen.getByRole("treeitem", { name: "Docs" }).getAttribute("aria-current")).toBe("location");
  });
});

// Decisions 69 and 72, changed by decision 239: the current folder is filled at every depth with the sidebar's active colour
// and its on-active text, as the menu's selected item is. Other rows keep the sidebar's text. Its weight is the menu's.
describe("the folder tree in the sidebar: the current row's mark", () => {
  const rowOf = (name: string) => screen.getByText(name).closest<HTMLElement>(".tree-row");

  it("fills a top-level current place with the sidebar's active colour and its on-active text (decision 72); the sidebar's text on the others", () => {
    render(<Harness colours={SIDEBAR} folder="fld_a" start={{ expanded: ["fld_a"] }} />);
    const current = rowOf("Team A");
    expect(current?.style.background).toBe("rgb(254, 204, 0)");
    expect(current?.style.color).toBe("rgb(13, 33, 66)");
    expect(current?.classList.contains("side-current-full")).toBe(true);
    expect(current?.classList.contains("side-current")).toBe(false);
    const other = rowOf("My files");
    expect(other?.style.color).toBe("rgb(255, 255, 255)");
    expect(other?.style.background).toBe("");
    expect(other?.classList.contains("side-current")).toBe(false);
  });

  it("gives the arrow of the filled top-level row the on-active colour too", async () => {
    render(<Harness colours={SIDEBAR} folder="fld_a" start={{ expanded: ["fld_a"] }} />);
    const arrow = await screen.findByRole("button", { name: "Collapse Team A" });
    expect(arrow.style.color).toBe("rgb(13, 33, 66)");
  });

  // antd's link style fades the colour over 300 ms (and its button over 200 ms) while the row's fill changes at once, so the text
  // would fade over a fill already changed. The link and the arrow carry no transition: they change with the fill in the same frame.
  it("gives the row's link and arrow no colour transition, so the text changes with the fill", async () => {
    render(<Harness colours={SIDEBAR} folder="fld_a" start={{ expanded: ["fld_a"] }} />);
    const arrow = await screen.findByRole("button", { name: "Collapse Team A" });
    for (const name of ["Team A", "My files"]) {
      const link = rowOf(name)?.querySelector("a");
      expect(link?.getAttribute("style") ?? "", name).toContain("transition: none");
    }
    expect(arrow.getAttribute("style") ?? "").toContain("transition: none");
  });

  // Decision 69: the current row is not bold, as the menu's selected item is not (the sidebar's rows look alike in every state).
  it("is not bold on the current row, as the menu's selected item is not", () => {
    render(<Harness colours={SIDEBAR} folder="fld_a" start={{ expanded: ["fld_a"] }} />);
    expect(rowOf("Team A")?.style.fontWeight).toBe("");
  });

  // Decision 69: the place is not in the tree (its branch is folded), so the mark sits on the nearest row on screen.
  it("puts the mark on the nearest row on screen when the place is folded away", () => {
    render(<Harness colours={SIDEBAR} folder="fld_a" chain={["nod_one", "nod_deep"]} />);
    const current = rowOf("Team A");
    expect(current?.classList.contains("side-current-full")).toBe(true);
    expect(current?.style.background).toBe("rgb(254, 204, 0)");
  });

  // Decision 239 (changing 69's bar and 72's level-1-only fill): a folder below a top-level place is filled the same way,
  // at level 2 and at level 3; the place above is not marked.
  it("fills a current folder at level 2 with the active colour and the on-active text, and leaves its top-level row plain", async () => {
    render(<Harness colours={SIDEBAR} folder="nod_one" chain={["nod_one"]} start={{ expanded: ["fld_a"] }} />);
    await screen.findByText("Docs");
    const deep = rowOf("Docs");
    expect(deep?.classList.contains("side-current-full")).toBe(true);
    expect(deep?.classList.contains("side-current")).toBe(false);
    expect(deep?.style.background).toBe("rgb(254, 204, 0)");
    expect(deep?.style.color).toBe("rgb(13, 33, 66)");
    const arrow = screen.getByRole("button", { name: /(Expand|Collapse) Docs/ });
    expect(arrow.style.color).toBe("rgb(13, 33, 66)");
    const top = rowOf("Team A");
    expect(top?.classList.contains("side-current-full")).toBe(false);
    expect(top?.classList.contains("side-current")).toBe(false);
    expect(top?.style.background).toBe("");
    expect(top?.style.color).toBe("rgb(255, 255, 255)");
    const other = rowOf("Pics");
    expect(other?.classList.contains("side-current-full")).toBe(false);
    expect(other?.classList.contains("side-current")).toBe(false);
    expect(other?.style.background).toBe("");
  });

  it("fills a current folder at level 3 the same way, and leaves the rows above it plain", async () => {
    render(<Harness colours={SIDEBAR} folder="nod_deep" chain={["nod_one", "nod_deep"]} start={{ expanded: ["fld_a", "nod_one"] }} />);
    await screen.findByText("Deep");
    const deep = rowOf("Deep");
    expect(deep?.classList.contains("side-current-full")).toBe(true);
    expect(deep?.classList.contains("side-current")).toBe(false);
    expect(deep?.style.background).toBe("rgb(254, 204, 0)");
    expect(deep?.style.color).toBe("rgb(13, 33, 66)");
    for (const name of ["Team A", "Docs"]) {
      const above = rowOf(name);
      expect(above?.classList.contains("side-current-full"), name).toBe(false);
      expect(above?.classList.contains("side-current"), name).toBe(false);
      expect(above?.style.background, name).toBe("");
    }
  });
});

// Decision 81: every row of the sidebar's tree takes the menu row's metrics (the same height, inline margin and radius as an
// antd menu item, read from the same tokens), on a mouse and on a finger. The tree outside the sidebar keeps its own rows.
describe("the folder tree in the sidebar: the menu row's metrics (decision 81)", () => {
  const rowOf = (name: string) => screen.getByText(name).closest<HTMLElement>(".tree-row");

  // The expected metrics are read from the same theme the menu reads (sidebarRow over antd's design token), not written as numbers,
  // so a change of the theme moves both sides and a tree that stops reading sidebarRow fails.
  it("gives every sidebar row the menu item's height, inline margin and radius on a mouse", async () => {
    const menu = sidebarRow(antdTheme.getDesignToken(), false);
    render(<Harness colours={SIDEBAR} folder="fld_a" start={{ expanded: ["fld_a"] }} />);
    await screen.findByText("Docs");
    for (const name of ["My files", "Team A", "Docs"]) {
      const style = rowOf(name)?.getAttribute("style") ?? "";
      expect(style, name).toContain(`min-block-size: ${menu.height}px`);
      expect(style, name).toContain(`margin-inline: ${menu.inline}px`);
      expect(style, name).toContain(`border-radius: ${menu.radius}px`);
    }
  });

  it("gives every sidebar row the menu item's height on a finger", async () => {
    const menu = sidebarRow(antdTheme.getDesignToken(), true);
    render(<Harness colours={SIDEBAR} coarse folder="fld_a" start={{ expanded: ["fld_a"] }} />);
    await screen.findByText("Docs");
    for (const name of ["My files", "Team A", "Docs"]) {
      expect(rowOf(name)?.getAttribute("style") ?? "", name).toContain(`min-block-size: ${menu.height}px`);
    }
  });

  it("keeps a tree outside the sidebar at its own row size, with no inline margin", () => {
    render(<Harness start={{ expanded: ["fld_a"] }} />);
    const style = rowOf("My files")?.getAttribute("style") ?? "";
    expect(style).toContain("min-block-size: 32px");
    expect(style).not.toContain("margin-inline");
  });
});

// Decision 93: a double click on a sidebar folder opens it, so its subfolders show; a single click only shows it (decision 88 and the
// tree's own rules still hold); and the sidebar's group under a space's root carries the tint, one block per root.
describe("the folder tree's double click and group tint (decision 93)", () => {
  const rowOf = (name: string) => screen.getByText(name).closest<HTMLElement>(".tree-row");
  const groups = () => Array.from(document.querySelectorAll<HTMLElement>('ul[role="group"]'));

  it("a double click on a closed folder with subfolders opens it, so its subfolders show, and does not navigate", async () => {
    render(<Harness folder="fld_zz" colours={SIDEBAR} />);
    fireEvent.doubleClick(screen.getByText("Team A"));
    expect(await screen.findByText("Docs")).toBeTruthy();
    expect(latest.expanded).toContain("fld_a");
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("a single click shows the folder and does not open it", async () => {
    render(<Harness folder="fld_zz" colours={SIDEBAR} />);
    fireEvent.click(screen.getByText("Team A"));
    expect(onOpen).toHaveBeenCalledWith("fld_a", null);
    expect(latest.expanded).not.toContain("fld_a");
    expect(screen.queryByText("Docs")).toBeNull();
  });

  it("a double click as the browser sends it (click, click, double click) shows the folder once and leaves it open", async () => {
    render(<Harness folder="fld_zz" colours={SIDEBAR} />);
    const name = screen.getByText("Team A");
    fireEvent.click(name, { detail: 1 });
    fireEvent.click(name, { detail: 2 });
    fireEvent.doubleClick(name, { detail: 2 });
    expect(await screen.findByText("Docs")).toBeTruthy();
    expect(onOpen).toHaveBeenCalledTimes(1);
    expect(latest.expanded).toContain("fld_a");
  });

  it("a double click on a folder that is already open leaves it open", async () => {
    render(<Harness folder="fld_a" colours={SIDEBAR} start={{ expanded: ["fld_a"] }} />);
    await screen.findByText("Docs");
    fireEvent.doubleClick(screen.getByText("Team A"));
    expect(latest.expanded).toContain("fld_a");
    expect(screen.getByText("Docs")).toBeTruthy();
  });

  it("a double click on the arrow does not open the folder by its own", async () => {
    render(<Harness folder="fld_zz" colours={SIDEBAR} />);
    fireEvent.doubleClick(screen.getByRole("button", { name: "Expand Team A" }));
    expect(latest.expanded).not.toContain("fld_a");
  });

  it("a double click on a folder with no subfolders opens it, finds nothing, and shows nothing more", async () => {
    render(<Harness folder="fld_zz" colours={SIDEBAR} start={{ expanded: ["fld_a", "nod_one"] }} />);
    await screen.findByText("Deep");
    // Until it is read a folder may have subfolders, so its arrow is there; the double click reads it, and with none its arrow goes.
    fireEvent.doubleClick(screen.getByText("Deep"));
    await waitFor(() => expect(screen.queryByRole("button", { name: /Expand Deep|Collapse Deep/ })).toBeNull());
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("the group under a space's root carries the tint, and a nested group does not", async () => {
    render(<Harness folder="fld_a" colours={SIDEBAR} start={{ expanded: ["fld_a", "nod_one"] }} />);
    await screen.findByText("Deep");
    const [root, nested] = groups();
    expect(root?.dataset.treeGroup).toBe("root");
    expect(root?.style.getPropertyValue("--sc-group-tint"), "the root group's tint").toBe("#174B96");
    expect(nested?.dataset.treeGroup).toBeUndefined();
    expect(nested?.style.getPropertyValue("--sc-group-tint") ?? "").toBe("");
  });

  it("the sidebar's current row keeps its fill on top of the tint: its background is the active colour, not the tint", async () => {
    render(<Harness folder="nod_one" chain={["nod_one"]} colours={SIDEBAR} start={{ expanded: ["fld_a"] }} />);
    await screen.findByText("Docs");
    expect(rowOf("Docs")?.style.background ?? "").toBe("rgb(254, 204, 0)");
  });

  it("the tint is not drawn outside the sidebar", async () => {
    render(<Harness folder="fld_a" start={{ expanded: ["fld_a"] }} />);
    await screen.findByText("Docs");
    expect(groups()[0]?.dataset.treeGroup).toBeUndefined();
  });
});

describe("a space's end control (sr1b)", () => {
  // The team's options, as Shell gives them: a button for a team, nothing for My files.
  const options = (s: FolderAccess) => (s.kind === "team" ? <button type="button" aria-label={`Options for ${s.name}`} /> : null);

  it("sits in a box after the link that sticks to the inline end of the sidebar's scroll area, over the row's fill", async () => {
    render(<Harness folder="fld_a" colours={SIDEBAR} spaceEnd={options} />);
    const button = screen.getByRole("button", { name: "Options for Team A" });
    const box = button.parentElement as HTMLElement;
    const row = box.closest<HTMLElement>(".tree-row") as HTMLElement;
    expect(box.classList.contains("tree-row-end")).toBe(true);
    // The box is the row's last part, after the link: the keyboard order and the button's name are the button's own.
    expect(box.parentElement).toBe(row);
    expect(row.lastElementChild).toBe(box);
    expect((row.querySelector("a") as HTMLElement).compareDocumentPosition(box) & window.Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // My files has no options, so its row has no box.
    expect(screen.getByText("My files").closest(".tree-row")?.querySelector(".tree-row-end")).toBeNull();
    // The current row hands its fill to the box (--sc-row-fill), which paints it over the name it covers.
    await waitFor(() => expect(row.style.getPropertyValue("--sc-row-fill")).toBe(SIDEBAR.active));
    // jsdom has no stylesheet: the stylesheet's rule is what makes the box sticky at the inline end (the left in right-to-left).
    const css = readFileSync(join(process.cwd(), "src/index.css"), "utf8");
    const rule = css.match(/\n\.tree-row-end\s*\{([^}]*)\}/)?.[1] ?? "";
    expect(rule).toMatch(/position:\s*sticky;/);
    expect(rule).toMatch(/inset-inline-end:\s*0;/);
    expect(rule).toMatch(/var\(--sc-row-fill/);
  });
});
