// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Role, TrashItem } from "../lib/files/types";
import { session, type Session } from "../lib/session";
import { folders } from "../lib/files/folders";
import { createQueryClient } from "../lib/query";

const api = vi.hoisted(() => ({
  getMe: vi.fn(),
  listTrash: vi.fn(),
  restoreNode: vi.fn(),
  purgeTrashed: vi.fn(),
  emptyTrashStep: vi.fn(),
  statOrNull: vi.fn(),
}));
vi.mock("../lib/files/api", () => api);
vi.mock("./trashLimits", () => ({ EMPTY_TRASH_MAX_STEPS: 3 }));
vi.mock("../lib/files/folders", async () => {
  const { writable } = await import("../lib/store");
  return { folders: writable([]), loadFolders: async () => [], hiddenFolders: writable([]), loadHiddenFolders: async () => [] };
});

import TrashPage from "./TrashPage";
import { desktopViewport } from "../test/viewport";

// The drive lists draw their row icons inline on a desktop window (tl4): the tests here read the desktop layout.
let undoView: () => void = () => undefined;
beforeEach(() => {
  undoView = desktopViewport();
});
afterEach(() => {
  undoView();
});

function item(id: string, name: string, role: Role): TrashItem {
  return {
    id,
    folder_id: "f1",
    parent_id: "p1",
    name,
    kind: "file",
    size: 10,
    mime_type: "text/plain",
    created_at: "2026-10-01T00:00:00Z",
    modified_at: "2026-10-01T00:00:00Z",
    role,
    no_download: false,
    editors_can_share: false,
    trashed_at: "2026-10-20T00:00:00Z",
    trashed_by: "u1",
    original_parent_id: "p1",
    purge_at: new Date(Date.now() + 10 * 86_400_000).toISOString(),
  };
}

function signIn() {
  const s: Session = {
    user: { id: "u1", email: "olivia@example.com", display_name: "Olivia", role: "member", locale: "en" } as Session["user"],
    account: null,
    csrf: "csrf",
    publicLinks: false,
  };
  session.set(s);
}

// renderTrash gives each test its own query client, so no answer is shared between tests.
function renderTrash(items: TrashItem[]) {
  api.listTrash.mockResolvedValue({ items, next_cursor: undefined });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <TrashPage />
    </QueryClientProvider>,
  );
}

// row waits for the listing to arrive, then returns the item's list entry.
const row = async (name: string) => (await screen.findByText(name)).closest("tr") as HTMLElement;

// fu8: a space's trash that is read again when it is picked again, even inside the window in which a read is fresh. The
// clock is frozen, so the second pick always falls inside that window.
describe("TrashPage reads a space's trash again when the space is picked again (fu8)", () => {
  beforeEach(() => {
    signIn();
    api.getMe.mockResolvedValue({ personal_folder_id: "f1" });
    api.statOrNull.mockResolvedValue(null);
  });
  afterEach(() => {
    vi.useRealTimers();
    folders.set([]);
    session.set(null);
  });

  it("lists an item added to a space while another space was shown, when the space is picked again", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    folders.set([{ id: "f2", name: "Team B", kind: "team", access: "write", role: "manager" } as never]);
    let teamItems = [item("t1", "old.txt", "manager")];
    api.listTrash.mockImplementation(async (folder: string | null) =>
      folder === "f2" ? { items: teamItems, next_cursor: undefined } : { items: [], next_cursor: undefined },
    );
    // The app's own client, with its 30 second window: renderTrash's client would not keep a read fresh.
    render(
      <QueryClientProvider client={createQueryClient()}>
        <TrashPage />
      </QueryClientProvider>,
    );
    await waitFor(() => expect(api.listTrash).toHaveBeenCalled());
    fireEvent.mouseDown(screen.getByRole("combobox"));
    fireEvent.click(await screen.findByText("Team B"));
    await screen.findByText("old.txt");
    fireEvent.mouseDown(screen.getByRole("combobox"));
    fireEvent.click(await screen.findByText("All spaces"));
    await waitFor(() => expect(screen.queryByText("old.txt")).toBeNull());
    teamItems = [...teamItems, item("t2", "new.txt", "manager")];
    fireEvent.mouseDown(screen.getByRole("combobox"));
    fireEvent.click(await screen.findByText("Team B"));
    await screen.findByText("new.txt");
  });
});

describe("TrashPage icon buttons name their item", () => {
  beforeEach(() => {
    signIn();
    api.getMe.mockResolvedValue({ personal_folder_id: "f1" });
    api.statOrNull.mockResolvedValue({ id: "p1", parent_id: null, name: "Plans" });
  });
  afterEach(() => session.set(null));

  it("each row's Restore and Delete forever name the item, so the rows can be told apart", async () => {
    renderTrash([item("t1", "Budget.pdf", "manager"), item("t2", "Notes.txt", "manager")]);
    const first = await row("Budget.pdf");
    expect(within(first).getByRole("button", { name: "Restore: Budget.pdf" })).toBeTruthy();
    expect(within(first).getByRole("button", { name: "Delete forever: Budget.pdf" })).toBeTruthy();
    const second = await row("Notes.txt");
    expect(within(second).getByRole("button", { name: "Restore: Notes.txt" })).toBeTruthy();
  });
});

describe("TrashPage marks a shortcut and a coloured folder in words", () => {
  beforeEach(() => {
    signIn();
    api.getMe.mockResolvedValue({ personal_folder_id: "f1" });
    api.statOrNull.mockResolvedValue({ id: "p1", parent_id: null, name: "Plans" });
  });
  afterEach(() => session.set(null));

  it("says Shortcut and Unavailable on a shortcut, and names a folder's colour", async () => {
    renderTrash([
      { ...item("s1", "Gone link", "editor"), kind: "shortcut", unavailable: true },
      { ...item("d1", "Reports", "editor"), kind: "dir", color: "teal" },
    ]);
    expect(within(await row_("Gone link")).getByText("Unavailable")).toBeTruthy();
    expect(within(await row_("Reports")).getByText("Colour: Teal")).toBeTruthy();
  });
});

describe("TrashPage", () => {
  beforeEach(() => {
    signIn();
    api.getMe.mockResolvedValue({ personal_folder_id: "f1" });
    api.statOrNull.mockResolvedValue({ id: "p1", parent_id: null, name: "Plans" });
    api.restoreNode.mockReset();
    api.purgeTrashed.mockReset();
    api.emptyTrashStep.mockReset();
  });
  afterEach(() => {
    session.set(null);
  });

  it("restores an item and shows the restored notice with its name", async () => {
    api.restoreNode.mockResolvedValue({ id: "a", name: "plan.txt" });
    renderTrash([item("a", "plan.txt", "editor")]);
    fireEvent.click(await within(await row("plan.txt")).findByRole("button", { name: /^Restore/ }));
    await waitFor(() => expect(api.restoreNode).toHaveBeenCalledWith("a"));
    expect(await screen.findByText("Restored plan.txt.")).toBeTruthy();
  });

  it("delete forever opens a confirmation first, and only the confirm button purges", async () => {
    api.purgeTrashed.mockResolvedValue(undefined);
    renderTrash([item("b", "old.txt", "manager")]);
    fireEvent.click(await within(await row("old.txt")).findByRole("button", { name: /^Delete forever/ }));
    const dialog = await screen.findByRole("dialog");
    expect(api.purgeTrashed).not.toHaveBeenCalled();
    const ok = within(dialog).getByRole("button", { name: "Delete forever" });
    expect(ok.className).toContain("ant-btn-dangerous");
    fireEvent.click(ok);
    await waitFor(() => expect(api.purgeTrashed).toHaveBeenCalledWith("b"));
  });

  it("an empty trash shows antd's Empty with its words, in the status region (decision 111)", async () => {
    renderTrash([]);
    await screen.findByText("The trash is empty");
    expect(document.querySelector('[role="status"] .empty-title')?.textContent).toBe("The trash is empty");
  });

  it("empty trash loops emptyTrashStep while the server says more remain", async () => {
    api.emptyTrashStep
      .mockResolvedValueOnce({ purged: 1000, more: true })
      .mockResolvedValueOnce({ purged: 5, more: false });
    renderTrash([item("c", "big.bin", "manager")]);
    fireEvent.click(await screen.findByRole("button", { name: "Empty trash" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Empty trash" }));
    await waitFor(() => expect(api.emptyTrashStep).toHaveBeenCalledTimes(2));
    expect(await screen.findByText("The trash was emptied.")).toBeTruthy();
  });

  it("every step of an empty carries the newest trashed_at of the list the person confirmed", async () => {
    api.emptyTrashStep
      .mockResolvedValueOnce({ purged: 1000, more: true })
      .mockResolvedValueOnce({ purged: 5, more: false });
    renderTrash([
      { ...item("n", "newer.bin", "manager"), trashed_at: "2026-10-21T00:00:00Z" },
      { ...item("o", "older.bin", "manager"), trashed_at: "2026-10-20T00:00:00Z" },
    ]);
    fireEvent.click(await screen.findByRole("button", { name: "Empty trash" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Empty trash" }));
    await waitFor(() => expect(api.emptyTrashStep).toHaveBeenCalledTimes(2));
    const cutoff = Date.parse("2026-10-21T00:00:00Z");
    expect(api.emptyTrashStep.mock.calls.map((c) => c[1])).toEqual([cutoff, cutoff]);
  });

  async function startEmpty() {
    fireEvent.click(await screen.findByRole("button", { name: "Empty trash" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Empty trash" }));
  }

  it("each step of an empty sends the previous step's next_cursor", async () => {
    api.emptyTrashStep
      .mockResolvedValueOnce({ purged: 0, more: true, next_cursor: "c1" })
      .mockResolvedValueOnce({ purged: 2, more: true, next_cursor: "c2" })
      .mockResolvedValueOnce({ purged: 1, more: false });
    renderTrash([item("c", "big.bin", "manager")]);
    await startEmpty();
    await waitFor(() => expect(api.emptyTrashStep).toHaveBeenCalledTimes(3));
    expect(api.emptyTrashStep.mock.calls.map((c) => c[2])).toEqual([undefined, "c1", "c2"]);
    expect(await screen.findByText("The trash was emptied.")).toBeTruthy();
  });

  it("an empty stops with the error notice when a step purges nothing and gives no next_cursor", async () => {
    api.emptyTrashStep.mockResolvedValue({ purged: 0, more: true });
    renderTrash([item("c", "big.bin", "manager")]);
    await startEmpty();
    expect(await screen.findByText(/went wrong|try again/i)).toBeTruthy();
    expect(api.emptyTrashStep).toHaveBeenCalledTimes(1);
    expect(screen.queryByText("The trash was emptied.")).toBeNull();
  });

  it("an empty stops at the step cap with the error notice", async () => {
    api.emptyTrashStep.mockResolvedValue({ purged: 1, more: true, next_cursor: "c" });
    renderTrash([item("c", "big.bin", "manager")]);
    await startEmpty();
    expect(await screen.findByText(/went wrong|try again/i)).toBeTruthy();
    expect(api.emptyTrashStep).toHaveBeenCalledTimes(3);
    expect(screen.queryByText("The trash was emptied.")).toBeNull();
  });

  it("the cutoff is the newest trashed_at wherever it sits in a longer list", async () => {
    api.emptyTrashStep.mockResolvedValueOnce({ purged: 3, more: false });
    renderTrash([
      { ...item("p", "a.bin", "manager"), trashed_at: "2026-10-19T00:00:00Z" },
      { ...item("q", "b.bin", "manager"), trashed_at: "2026-10-22T00:00:00Z" },
      { ...item("r", "c.bin", "manager"), trashed_at: "2026-10-20T00:00:00Z" },
    ]);
    fireEvent.click(await screen.findByRole("button", { name: "Empty trash" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Empty trash" }));
    await waitFor(() => expect(api.emptyTrashStep).toHaveBeenCalledTimes(1));
    expect(api.emptyTrashStep.mock.calls[0][1]).toBe(Date.parse("2026-10-22T00:00:00Z"));
  });

  it("an editor gets Restore but not Delete forever, and no Empty trash", async () => {
    renderTrash([item("d", "shared.txt", "editor")]);
    const r = await within(await row("shared.txt")).findByRole("button", { name: /^Restore/ });
    expect(r).toBeTruthy();
    expect(within(await row("shared.txt")).queryByRole("button", { name: /^Delete forever/ })).toBeNull();
    expect(screen.queryByRole("button", { name: "Empty trash" })).toBeNull();
  });
});

describe("TrashPage reads and refreshes", () => {
  beforeEach(() => {
    signIn();
    api.getMe.mockResolvedValue({ personal_folder_id: "f1" });
    api.statOrNull.mockImplementation(async (id: string) => ({ id, parent_id: null, name: id === "p1" ? "Plans" : "Archive" }));
    api.restoreNode.mockReset();
    api.purgeTrashed.mockReset();
  });
  afterEach(() => {
    session.set(null);
  });

  it("shows each item's place as the server gives it, page after page, and asks no parent for one (tl4, decision 136)", async () => {
    const first = { ...item("t1", "a.txt", "editor"), original_parent_id: "p1", place: "Plans" };
    const second = { ...item("t2", "b.txt", "editor"), original_parent_id: "p2", place: "Archive" };
    api.listTrash.mockReset();
    api.listTrash.mockResolvedValueOnce({ items: [first], next_cursor: "c2" }).mockResolvedValueOnce({ items: [second], next_cursor: undefined });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <TrashPage />
      </QueryClientProvider>,
    );
    const region = await screen.findByRole("region", { name: "Trash" });
    expect(within(region).getByRole("row", { name: "a.txt" }).textContent).toContain("Plans");
    fireEvent.click(screen.getByRole("button", { name: "Load more" }));
    await screen.findByText("b.txt");
    expect(within(region).getByRole("row", { name: "b.txt" }).textContent).toContain("Archive");
    expect(api.statOrNull).not.toHaveBeenCalled();
  });

  it("restore refreshes the folder's listings and places, not only the trash", async () => {
    api.listTrash.mockReset();
    api.listTrash.mockResolvedValue({ items: [item("t1", "a.txt", "editor")], next_cursor: undefined });
    api.restoreNode.mockResolvedValue({ id: "t1", name: "a.txt" });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const spy = vi.spyOn(client, "invalidateQueries");
    render(
      <QueryClientProvider client={client}>
        <TrashPage />
      </QueryClientProvider>,
    );
    await screen.findByText("a.txt");
    const row = (await screen.findByText("a.txt")).closest("tr") as HTMLElement;
    fireEvent.click(within(row).getByRole("button", { name: /^Restore/ }));
    await waitFor(() => expect(api.restoreNode).toHaveBeenCalled());
    const keys = spy.mock.calls.map((c) => (c[0] as { queryKey: unknown[] }).queryKey.join("/"));
    expect(keys.some((k) => k.endsWith("/children"))).toBe(true);
  });

  it("reads the trash again on each visit, even inside the stale window", async () => {
    api.listTrash.mockReset();
    api.listTrash.mockResolvedValue({ items: [item("t1", "a.txt", "editor")], next_cursor: undefined });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } });
    const first = render(
      <QueryClientProvider client={client}>
        <TrashPage />
      </QueryClientProvider>,
    );
    await screen.findByText("a.txt");
    first.unmount();
    api.listTrash.mockClear();
    render(
      <QueryClientProvider client={client}>
        <TrashPage />
      </QueryClientProvider>,
    );
    await screen.findByText("a.txt");
    await waitFor(() => expect(api.listTrash).toHaveBeenCalled());
  });
});

describe("TrashPage shows people by name, never a raw ID", () => {
  it("leaves another person's raw ID off the trash line", async () => {
    signIn();
    api.getMe.mockResolvedValue({ personal_folder_id: "f1" });
    renderTrash([{ ...item("t1", "a.txt", "editor"), trashed_by: "usr_bbbbbbbb" }]);
    await screen.findByText("a.txt");
    expect(document.body.textContent).not.toContain("usr_bbbbbbbb");
    session.set(null);
  });
});

describe("TrashPage restore by role", () => {
  beforeEach(() => {
    signIn();
    api.getMe.mockResolvedValue({ personal_folder_id: "f1" });
    api.statOrNull.mockResolvedValue({ id: "p1", parent_id: null, name: "Plans" });
  });
  afterEach(() => session.set(null));

  it("offers a viewer no Restore on an item", async () => {
    renderTrash([item("t1", "a.txt", "viewer")]);
    const row = await row_("a.txt");
    expect(within(row).queryByRole("button", { name: /^Restore/ })).toBeNull();
  });
});

// row_ waits for an item by name and returns its list entry.
async function row_(name: string): Promise<HTMLElement> {
  return (await screen.findByText(name)).closest("tr") as HTMLElement;
}
