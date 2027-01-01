// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router-dom";
import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetPendingRequests } from "../lib/sharing/requestCount";
import { session, type Session } from "../lib/session";
import { setLang } from "../lib/i18n";
import { ThemeProvider, antdTokens } from "../theme/theme";
import { contrast } from "../lib/brand";
import { Direction } from "../App";
import type { FolderAccess } from "../lib/files/types";
import Shell from "./Shell";
import { ApiError } from "../lib/apiError";
import { get } from "../lib/store";

import { createQueryClient } from "../lib/query";
import { treePlace } from "../lib/files/treePlace";
import { myFilesPlace, newPlace, newPlaceFailure, type NewPlace } from "../lib/files/newPlace";
import { myStorage } from "../lib/storage/api";
import { officeEdit } from "../lib/files/editor";
import { manager } from "../lib/files/uploads";
import { enabled } from "../lib/offline/lifecycle";
import { formatBytes } from "../lib/files/format";
import { PALETTE, SIDEBAR } from "../theme/tokens";
import { sidebarRow } from "../theme/sidebarRow";
import { theme as antdTheme } from "antd";
import { renderWithApp } from "../test/renderWithApp";
import { api } from "../lib/api";
import { fail, stubFetch, type Answer } from "../test/fetchStub";

// hexOfRgb turns the rgb() string the DOM reports for an inline colour into #RRGGBB, for the contrast function.
function hexOfRgb(css: string): string {
  const [r, g, b] = (css.match(/\d+/g) ?? ["0", "0", "0"]).map(Number);
  return `#${[r, g, b].map((v) => (v ?? 0).toString(16).padStart(2, "0")).join("")}`.toUpperCase();
}

// The folder lists and the hide call are replaced: each test states what the server answers.
const mocks = vi.hoisted(() => ({
  loadFolders: vi.fn(async () => []),
  loadHiddenFolders: vi.fn(async () => []),
  setHidden: vi.fn(async () => undefined),
  listAccessRequests: vi.fn(async () => ({ items: [] as unknown[] })),
  mkdir: vi.fn(async (_folder: string, path: string) => ({ id: "nod_new", name: path.split("/").pop() ?? "", kind: "folder" })),
}));
vi.mock("../lib/files/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("../lib/files/api")>()), mkdir: mocks.mkdir }));
vi.mock("../lib/files/folders", async () => {
  const { userWritable } = await import("../lib/store");
  return {
    folders: userWritable([]),
    hiddenFolders: userWritable([]),
    loadFolders: mocks.loadFolders,
    loadHiddenFolders: mocks.loadHiddenFolders,
  };
});
vi.mock("../lib/sharing/api", () => ({ setHidden: mocks.setHidden, listAccessRequests: mocks.listAccessRequests }));
// Space settings stands in as a button that reports a save, so the shell's re-read after a save can be driven.
vi.mock("./share/SpaceSettings", () => ({
  default: ({ onsaved }: { onsaved: () => void }) => (
    <button type="button" onClick={onsaved}>
      settings saved
    </button>
  ),
}));

import { folders, hiddenFolders } from "../lib/files/folders";

function team(id: string, name: string, extra: Partial<FolderAccess> = {}): FolderAccess {
  return {
    id,
    name,
    kind: "team",
    access: "read",
    role: "viewer",
    members_only: false,
    sharing_managers_only: false,
    no_download_for_viewers: false,
    allow_links: false,
    ...extra,
  };
}

function signIn(role: "owner" | "member" | "admin") {
  const s: Session = {
    user: { id: "u1", email: "olivia@example.com", display_name: "Olivia", role, locale: "en" } as Session["user"],
    account: null,
    csrf: "csrf",
    publicLinks: false,
  };
  session.set(s);
}

function renderShell(path: string) {
  const router = createMemoryRouter([{ path: "*", element: <Shell><p>page body</p></Shell> }], {
    initialEntries: [path],
  });
  // The bell of the top bar and the folder tree read through a query client, as the app does (main.tsx).
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <ThemeProvider>
        <Direction>
          <RouterProvider router={router} />
        </Direction>
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

// The test document has no layout, so the page is drawn at phone width: the sidebar is the drawer,
// which opens from the menu button.
async function openNav(): Promise<HTMLElement> {
  fireEvent.click(screen.getByTestId("nav-open"));
  const drawer = await waitFor(() => {
    const el = document.querySelector<HTMLElement>(".ant-drawer-open");
    if (!el) throw new Error("the drawer is not open");
    return el;
  });
  return drawer;
}

// tooltipText waits for a tooltip popup to open and returns its text.
const tooltipText = () =>
  waitFor(() => {
    const text = document.querySelector('[role="tooltip"]')?.textContent;
    if (!text) throw new Error("no tooltip yet");
    return text;
  });

describe("Shell", () => {
  beforeEach(async () => {
    window.localStorage.clear();
    await setLang("en");
    folders.set([]);
    hiddenFolders.set([]);
    mocks.loadFolders.mockClear();
    mocks.loadHiddenFolders.mockReset().mockResolvedValue([]);
    mocks.setHidden.mockClear();
  });

  it("makes the sidebar's Trash entry a drop target for the drag gesture, and no other menu entry (decision 104)", async () => {
    signIn("member");
    folders.set([team("fld_p", "Mine", { kind: "personal", role: "manager" })]);
    renderShell("/files");
    const nav = await openNav();
    const trash = within(nav).getByRole("menuitem", { name: "Trash" });
    expect(trash.dataset.dropTrash).toBe("");
    expect(trash.dataset.dropName).toBe("Trash");
    // Every other entry of the menu is no Trash target: none of them carries the attribute.
    const others = within(nav).getAllByRole("menuitem").filter((item) => item !== trash);
    expect(others.length).toBeGreaterThan(1);
    for (const item of others) expect(item.dataset.dropTrash, item.textContent ?? "").toBeUndefined();
  });

  it("draws the page inside and lists the member's destinations", async () => {
    signIn("member");
    folders.set([team("fld_p", "Mine", { kind: "personal", role: "manager" })]);
    renderShell("/files");
    expect(screen.getByText("page body")).toBeTruthy();
    const nav = await openNav();
    // My files is the first row of the folder tree, above the menu; the menu holds the other pages.
    const names = within(nav).getAllByRole("menuitem").map((m) => m.textContent);
    expect(names).not.toContain("My files");
    expect(names).toContain("Starred");
    // The tree is lazy: it is there once its chunk has loaded.
    await waitFor(() => expect(nav.querySelector('[role="tree"] > [role="treeitem"] .tree-row bdi')?.textContent).toBe("My files"));
    expect(names).not.toContain("Home");
    expect(names).not.toContain("Requests");
    expect(names).not.toContain("People");
  });

  // The Media page (mp1): its entry sits right after Starred, for everyone who has Starred, and opens /media.
  it("lists Media right after Starred, and the entry opens the Media page", async () => {
    signIn("member");
    folders.set([team("fld_p", "Mine", { kind: "personal", role: "manager" })]);
    const router = createMemoryRouter(
      [
        { path: "/files", element: <Shell><p>files body</p></Shell> },
        { path: "/media", element: <Shell><p>media body</p></Shell> },
      ],
      { initialEntries: ["/files"] },
    );
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <ThemeProvider>
          <Direction>
            <RouterProvider router={router} />
          </Direction>
        </ThemeProvider>
      </QueryClientProvider>,
    );
    const nav = await openNav();
    const names = within(nav).getAllByRole("menuitem").map((m) => m.textContent);
    expect(names[names.indexOf("Starred") + 1]).toBe("Media");
    fireEvent.click(within(nav).getByRole("menuitem", { name: "Media" }));
    expect(await screen.findByText("media body")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/media");
  });

  it("shows no Media entry to an installation admin, who has no drive", async () => {
    signIn("admin");
    renderShell("/admin/tenants");
    const nav = await openNav();
    expect(within(nav).queryByRole("menuitem", { name: "Media" })).toBeNull();
  });

  // The Offline place (off3b): its entry sits right after Recent, and only an installation that has offline on, in a
  // browser that can keep files, gets it.
  it("lists Offline right after Recent only when offline is on and the browser supports it", async () => {
    signIn("member");
    folders.set([team("fld_p", "Mine", { kind: "personal", role: "manager" })]);
    act(() => { enabled.set(false); });
    try {
      renderShell("/files");
      const nav = await openNav();
      expect(within(nav).queryByRole("menuitem", { name: "Offline" })).toBeNull();
      // On, but this browser cannot keep files.
      act(() => { enabled.set(true); });
      await waitFor(() => expect(within(nav).queryByRole("menuitem", { name: "Offline" })).toBeNull());
      vi.stubGlobal("indexedDB", {});
      act(() => { enabled.set(false); });
      act(() => { enabled.set(true); });
      await waitFor(() => expect(within(nav).getByRole("menuitem", { name: "Offline" })).toBeTruthy());
      const names = within(nav).getAllByRole("menuitem").map((m) => m.textContent);
      expect(names[names.indexOf("Recent") + 1]).toBe("Offline");
      act(() => { enabled.set(false); });
      await waitFor(() => expect(within(nav).queryByRole("menuitem", { name: "Offline" })).toBeNull());
    } finally {
      vi.unstubAllGlobals();
      act(() => { enabled.set(false); });
    }
  });

  // Decision 69: the top bar has no brand, so it has no link to the home page; the search box starts it.
  it("the top bar holds no brand link, for a member or an admin", async () => {
    signIn("member");
    const { unmount } = renderShell("/files");
    expect(document.querySelector("header a")).toBeNull();
    unmount();
    signIn("admin");
    renderShell("/admin/tenants");
    expect(document.querySelector("header a")).toBeNull();
  });

  it("gives an owner the Requests entry and the owner's pages", async () => {
    signIn("owner");
    renderShell("/files");
    const nav = await openNav();
    const names = within(nav).getAllByRole("menuitem").map((m) => m.textContent);
    expect(names).toContain("Requests");
    expect(names).toContain("People");
  });

  it("gives an owner the Embedding entry right after Links, and a member or admin none", async () => {
    signIn("owner");
    const { unmount } = renderShell("/files");
    const nav = await openNav();
    const items = within(nav).getAllByRole("menuitem");
    const names = items.map((m) => m.textContent);
    expect(names).toContain("Embedding");
    expect(names.indexOf("Embedding")).toBe(names.indexOf("Links") + 1);
    expect(items[names.indexOf("Embedding")]?.getAttribute("data-menu-id")).toContain("/manage/embedding");
    unmount();
    signIn("member");
    const { unmount: unmountMember } = renderShell("/files");
    const memberNav = await openNav();
    expect(within(memberNav).getAllByRole("menuitem").map((m) => m.textContent)).not.toContain("Embedding");
    unmountMember();
    signIn("admin");
    renderShell("/admin/tenants");
    const adminNav = await openNav();
    expect(within(adminNav).getAllByRole("menuitem").map((m) => m.textContent)).not.toContain("Embedding");
  });

  it("gives an installation admin the administration pages only", async () => {
    signIn("admin");
    renderShell("/admin/tenants");
    const nav = await openNav();
    const names = within(nav).getAllByRole("menuitem").map((m) => m.textContent);
    expect(names).toContain("Tenants");
    expect(names).not.toContain("My files");
  });

  it("names the installation admin's last entry Settings, for /admin/settings", async () => {
    signIn("admin");
    renderShell("/admin/settings");
    const nav = await openNav();
    const names = within(nav).getAllByRole("menuitem").map((m) => m.textContent);
    expect(names).toEqual(["Tenants", "Admins", "Settings"]);
    expect(within(nav).getByRole("menuitem", { name: "Settings" }).className).toContain("ant-menu-item-selected");
  });

  // Decision 68: the account is a round avatar with the first letter of the name; the name is its tooltip and its name.
  it("shows the first letter of the name in the account button, and the name in its tooltip and name", async () => {
    signIn("member");
    renderShell("/files");
    const button = screen.getByRole("button", { name: "Olivia" });
    expect(button.textContent).toBe("O");
    fireEvent.pointerEnter(button, { pointerType: "mouse" });
    expect(await tooltipText()).toBe("Olivia");
  });

  // The phone's menu button says what it does (its name and tooltip).
  it("names the phone's menu button Open the menu, and shows that tooltip", async () => {
    renderShell("/files");
    const button = screen.getByTestId("nav-open");
    expect(button.getAttribute("aria-label")).toBe("Open the menu");
    fireEvent.pointerEnter(button.parentElement as HTMLElement, { pointerType: "mouse" });
    expect(await tooltipText()).toBe("Open the menu");
  });

  // With no name and no email the button shows a person icon, and is named "Account menu".
  it("shows a person icon, named Account menu, when there is no name and no email", async () => {
    session.set({
      user: { id: "u1", email: "", display_name: "", role: "member", locale: "en" } as Session["user"],
      account: null,
      csrf: "csrf",
      publicLinks: false,
    });
    renderShell("/files");
    const button = screen.getByRole("button", { name: "Account menu" });
    expect(button.textContent).toBe("");
    expect(button.querySelector("svg")).not.toBeNull();
    fireEvent.pointerEnter(button, { pointerType: "mouse" });
    expect(await tooltipText()).toBe("Account menu");
  });

  // The account button is one letter, so a long name never widens the header; the full email is its tooltip.
  it("shows one letter for a long email, and the full email in its tooltip", async () => {
    const long = `${"a".repeat(50)}@selfcloud.test`;
    session.set({
      user: { id: "u1", email: long, display_name: "", role: "member", locale: "en" } as Session["user"],
      account: null,
      csrf: "csrf",
      publicLinks: false,
    });
    renderShell("/files");
    const button = screen.getByRole("button", { name: long });
    expect(button.textContent).toBe("A");
    fireEvent.pointerEnter(button, { pointerType: "mouse" });
    expect(await tooltipText()).toBe(long);
  });

  it("opens the drawer on the reading side: the right, in Hebrew", async () => {
    await setLang("he");
    signIn("member");
    renderShell("/files");
    await openNav();
    expect(document.querySelector(".ant-drawer-right")).not.toBeNull();
    expect(document.querySelector(".ant-drawer-left")).toBeNull();
  });

  it("folds the sidebar to the 88px rail and remembers the choice, from the top bar's toggle (decision 181)", async () => {
    // A wide screen: the sidebar is the sider, not the drawer.
    const original = window.matchMedia;
    window.matchMedia = (query: string) => ({ ...original(query), matches: true }) as MediaQueryList;
    try {
      signIn("member");
      renderShell("/files");
      // The upload tray has a "Hide" button of its own, so the rail toggle is found by its test id.
      // Its name says what it does, before and after the press.
      const toggle = screen.getByTestId("rail-toggle");
      expect(toggle.getAttribute("aria-label")).toBe("Hide the sidebar");
      // Decision 171: the toggle starts the top bar, just before the search box, and is not in the sidebar.
      const header = document.querySelector("header") as HTMLElement;
      expect(toggle.closest("header")).toBe(header);
      expect(document.querySelector(".shell-sider")?.contains(toggle)).toBe(false);
      const search = screen.getByPlaceholderText("Search names and text in files");
      expect(toggle.compareDocumentPosition(search) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      // The chevrons point along the reading direction, so they mirror in a right-to-left page (index.css .icon-dir).
      expect(toggle.querySelector("svg")?.classList.contains("icon-dir")).toBe(true);
      fireEvent.click(toggle);
      expect(screen.getByTestId("rail-toggle").getAttribute("aria-label")).toBe("Show the sidebar");
      expect(screen.getByTestId("rail-toggle").querySelector("svg")?.classList.contains("icon-dir")).toBe(true);
      expect(window.localStorage.getItem("selfcloud.navRail")).toBe("1");
      const sider = await waitFor(() => {
        const el = document.querySelector<HTMLElement>(".ant-layout-sider-collapsed");
        if (!el) throw new Error("the sider is not collapsed");
        return el;
      });
      expect(sider.style.width).toBe("88px");
      // Folding again puts the choice back, and the toggle keeps its place in the top bar.
      fireEvent.click(screen.getByTestId("rail-toggle"));
      expect(window.localStorage.getItem("selfcloud.navRail")).toBe("0");
      expect(screen.getByTestId("rail-toggle").closest("header")).toBe(header);
    } finally {
      window.matchMedia = original;
    }
  });

  // Decision 171: a phone keeps its menu button and drawer; the rail toggle is a wide window's control only.
  it("on a phone there is no rail toggle: the menu button opens the drawer", async () => {
    signIn("member");
    renderShell("/files");
    expect(screen.queryByTestId("rail-toggle")).toBeNull();
    expect(screen.getByTestId("nav-open")).toBeTruthy();
    const nav = await openNav();
    expect(within(nav).queryByTestId("rail-toggle")).toBeNull();
  });

  describe("team spaces and hidden spaces", () => {
    // The teams are the tree's top rows after My files (each space is a row of the one tree, named in its own bdi).
    function teamsIn(drawer: HTMLElement): string[] {
      return Array.from(drawer.querySelectorAll<HTMLElement>('[role="tree"] > [role="treeitem"] > .tree-row'))
        .map((row) => row.querySelector("bdi")?.textContent ?? "")
        .filter((name) => name !== "My files");
    }

    it("lists the visible team spaces, and no hidden one until the caller asks for them", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A")]);
      hiddenFolders.set([team("fld_b", "Team B", { hidden: true })]);
      renderShell("/files");
      const nav = await openNav();
      expect(teamsIn(nav)).toEqual(["Team A"]);
      expect(within(nav).queryByText("Team B")).toBeNull();
      fireEvent.click(within(nav).getByRole("checkbox", { name: "Show hidden spaces" }));
      await waitFor(() => expect(teamsIn(nav)).toEqual(["Team A", "Team B"]));
      expect(within(nav).getByText("Hidden")).toBeTruthy();
      expect(mocks.loadHiddenFolders).toHaveBeenCalledTimes(1);
    });

    it("marks a team space as the current place, and not My files as well", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A"), team("fld_p", "Mine", { kind: "personal" })]);
      treePlace.set({ folder: "fld_a", chain: [] });
      renderShell("/files/fld_a");
      const nav = await openNav();
      expect(nav.querySelector('[data-tree-key="fld_a"]')?.getAttribute("aria-current")).toBe("location");
      expect(nav.querySelector('[data-tree-key="fld_p"]')?.getAttribute("aria-current")).toBeNull();
    });

    it("draws the current team's options button in the row's mark colour, and the others in the sidebar's text", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A"), team("fld_b", "Team B")]);
      treePlace.set({ folder: "fld_a", chain: [] });
      renderShell("/files/fld_a");
      const nav = await openNav();
      // The button takes the colour of its row: the current row is the mark colour (decision 69, option B), another row is white on the blue.
      const ink = async (name: string) => {
        const button = await within(nav).findByRole("button", { name: `Options for ${name}` });
        const row = button.closest<HTMLElement>(".tree-row");
        return { button: button.style.color, row: row?.style.color };
      };
      const css = (c: string) => {
        const d = document.createElement("div");
        d.style.color = c;
        return d.style.color;
      };
      // The top-level current place is filled with the active colour, and its options button takes the on-active text (decision 72).
      expect(await ink("Team A")).toEqual({ button: "inherit", row: css(SIDEBAR.onActive) });
      expect(await ink("Team B")).toEqual({ button: "inherit", row: css(SIDEBAR.text) });
    });

    it("keeps My files as the current place inside the caller's own folder", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A"), team("fld_p", "Mine", { kind: "personal" })]);
      treePlace.set({ folder: "fld_p", chain: [] });
      renderShell("/files/fld_p");
      const nav = await openNav();
      expect(nav.querySelector('[data-tree-key="fld_p"]')?.getAttribute("aria-current")).toBe("location");
    });

    // The place is marked on the files pages only: on another page the tree is there, and marks nothing.
    it("marks no folder on a page that is not a files page", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A"), team("fld_p", "Mine", { kind: "personal" })]);
      treePlace.set({ folder: "fld_p", chain: [] });
      renderShell("/starred");
      const nav = await openNav();
      expect(nav.querySelector('[role="tree"]')).not.toBeNull();
      expect(nav.querySelector('[aria-current="location"]')).toBeNull();
    });

    it("lists only team spaces, never a personal folder", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A"), team("fld_p", "Mine", { kind: "personal" })]);
      renderShell("/files");
      const nav = await openNav();
      expect(teamsIn(nav)).toEqual(["Team A"]);
    });

    it("Hide calls setHidden for that space and then reads both lists again", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A")]);
      renderShell("/files");
      const nav = await openNav();
      fireEvent.click(within(nav).getByRole("button", { name: "Options for Team A" }));
      fireEvent.click(await screen.findByRole("menuitem", { name: "Hide" }));
      await waitFor(() => expect(mocks.setHidden).toHaveBeenCalledWith("fld_a", true));
      await waitFor(() => expect(mocks.loadFolders).toHaveBeenCalled());
    });

    it("Show on a hidden space calls setHidden with false", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A")]);
      hiddenFolders.set([team("fld_b", "Team B", { hidden: true })]);
      renderShell("/files");
      const nav = await openNav();
      fireEvent.click(within(nav).getByRole("checkbox", { name: "Show hidden spaces" }));
      fireEvent.click(await within(nav).findByRole("button", { name: "Options for Team B" }));
      fireEvent.click(await screen.findByRole("menuitem", { name: "Show" }));
      await waitFor(() => expect(mocks.setHidden).toHaveBeenCalledWith("fld_b", false));
    });

    it("a failed read of the hidden list keeps the list that was there", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A")]);
      hiddenFolders.set([team("fld_b", "Team B", { hidden: true })]);
      mocks.loadHiddenFolders.mockRejectedValue(new Error("network"));
      renderShell("/files");
      const nav = await openNav();
      fireEvent.click(within(nav).getByRole("checkbox", { name: "Show hidden spaces" }));
      await waitFor(() => expect(mocks.loadHiddenFolders).toHaveBeenCalled());
      await waitFor(() => expect(teamsIn(nav)).toEqual(["Team A", "Team B"]));
    });

    // A failure is shown by its code. The server's own text (here "server text") never reaches the page.
    it("a failed read of the spaces shows its code's message, never the server text", async () => {
      signIn("member");
      mocks.loadFolders.mockRejectedValueOnce(new ApiError(500, "internal", { detail: "server text" }, 0));
      renderShell("/files");
      const nav = await openNav();
      const alert = await within(nav).findByRole("alert");
      expect(alert.textContent).toContain("The server had a problem");
      expect(alert.textContent).not.toContain("server text");
    });

    // With the hidden spaces shown off, a hide still reads the hidden list again. The drive lists name a
    // location from that list, and no list mounts again to read it, so without this read a hidden space's items lose its name.
    it("hiding a space with the hidden spaces shown off reads the hidden list again", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A")]);
      renderShell("/files");
      const nav = await openNav();
      const before = mocks.loadHiddenFolders.mock.calls.length;
      fireEvent.click(await within(nav).findByRole("button", { name: "Options for Team A" }));
      fireEvent.click(await screen.findByRole("menuitem", { name: "Hide" }));
      await waitFor(() => expect(mocks.setHidden).toHaveBeenCalledWith("fld_a", true));
      await waitFor(() => expect(mocks.loadHiddenFolders.mock.calls.length).toBeGreaterThan(before));
    });

    it("a refused hide shows the refusal by its code, and the page stays", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A")]);
      mocks.setHidden.mockRejectedValueOnce(new ApiError(403, "forbidden", { detail: "server text" }, 0));
      renderShell("/files");
      const nav = await openNav();
      fireEvent.click(within(nav).getByRole("button", { name: "Options for Team A" }));
      fireEvent.click(await screen.findByRole("menuitem", { name: "Hide" }));
      const alert = await within(nav).findByRole("alert");
      expect(alert.textContent).not.toContain("server text");
      expect(screen.getByText("page body")).toBeTruthy();
    });

    it("a change of person clears the error", async () => {
      signIn("member");
      mocks.loadFolders.mockRejectedValueOnce(new ApiError(500, "internal", {}, 0));
      renderShell("/files");
      const nav = await openNav();
      await within(nav).findByRole("alert");
      act(() => session.set({ ...(get(session) as Session), csrf: "other" } as Session));
      await waitFor(() => expect(within(nav).queryByRole("alert")).toBeNull());
    });

    it("offers Space settings to a manager of the space", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A", { role: "manager" })]);
      renderShell("/files");
      const nav = await openNav();
      fireEvent.click(within(nav).getByRole("button", { name: "Options for Team A" }));
      expect(await screen.findByRole("menuitem", { name: "Space settings" })).toBeTruthy();
    });

    // pending 85-86: the re-read after a save of Space settings swallowed its failure.
    it("shows a failed re-read of the spaces after Space settings saves", async () => {
      signIn("member");
      folders.set([team("fld_a", "Team A", { role: "manager" })]);
      renderShell("/files");
      const nav = await openNav();
      fireEvent.click(within(nav).getByRole("button", { name: "Options for Team A" }));
      fireEvent.click(await screen.findByRole("menuitem", { name: "Space settings" }));
      mocks.loadFolders.mockRejectedValueOnce(new ApiError(500, "internal", { detail: "server text" }, 0));
      fireEvent.click(await screen.findByRole("button", { name: "settings saved" }));
      const alert = await within(await openNav()).findByRole("alert");
      expect(alert.textContent).not.toContain("server text");
    });

    it("offers no Space settings to a viewer of the space", async () => {
      signIn("member");
      folders.set([team("fld_c", "Team C", { role: "viewer" })]);
      renderShell("/files");
      const nav = await openNav();
      fireEvent.click(within(nav).getByRole("button", { name: "Options for Team C" }));
      await screen.findByRole("menuitem", { name: "Hide" });
      expect(screen.queryByRole("menuitem", { name: "Space settings" })).toBeNull();
    });

    it("a change of person clears the hidden toggle", async () => {
      signIn("member");
      hiddenFolders.set([team("fld_b", "Team B", { hidden: true })]);
      folders.set([team("fld_a", "Team A")]);
      renderShell("/files");
      const nav = await openNav();
      fireEvent.click(within(nav).getByRole("checkbox", { name: "Show hidden spaces" }));
      await waitFor(() => expect(teamsIn(nav)).toEqual(["Team A", "Team B"]));
      // Another person (another ID and token), not a renewed session of the same one.
      act(() =>
        session.set({
          user: { id: "u2", email: "pat@example.com", display_name: "Pat", role: "member", locale: "en" } as Session["user"],
          account: null,
          csrf: "other",
          publicLinks: false,
        }),
      );
      await waitFor(() => expect((within(nav).getByRole("checkbox", { name: "Show hidden spaces" }) as HTMLInputElement).checked).toBe(false));
    });
  });
});

describe("signing out from the account menu", () => {
  beforeEach(async () => {
    await setLang("en");
    window.history.replaceState(null, "", "/files");
    signIn("member");
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    window.history.replaceState(null, "", "/");
  });

  async function startSignOut(body: ReactNode = <p>page body</p>) {
    const router = createMemoryRouter([{ path: "/files", element: <Shell>{body}</Shell> }], {
      initialEntries: ["/files"],
    });
    renderWithApp(<ThemeProvider><Direction><RouterProvider router={router} /></Direction></ThemeProvider>);
    fireEvent.click(await screen.findByTestId("account-menu"));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Sign out" }));
    await screen.findByRole("dialog", { name: "You are still signed in" });
  }

  async function failedSignOut(retryStatus = 204) {
    let attempts = 0;
    stubFetch(({ url }) => {
      if (url !== "/api/v1/auth/logout") return { status: 200, body: {} };
      return ++attempts === 1 ? fail(500, "internal") : { status: retryStatus };
    });
    await startSignOut();
    expect(screen.getByText("Signing out did not reach the server. Try again.")).toBeTruthy();
    expect(window.location.pathname).toBe("/files");
    expect(get(session)?.user.id).toBe("u1");
    expect(screen.getByTestId("account-menu")).toBeTruthy();
  }

  it("stays signed in after a 500 and goes to sign-in when Try again gets a 204", async () => {
    await failedSignOut();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(window.location.pathname).toBe("/login"));
    expect(get(session)).toBeNull();
  });

  it("opens the dialog again with the offline message when the retry also fails", async () => {
    await failedSignOut(500);
    vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await screen.findByText("This computer is offline, so signing out did not reach the server. Try again when it is back online.");
    await waitFor(() => expect(screen.queryByText("Signing out did not reach the server. Try again.")).toBeNull());
    expect(window.location.pathname).toBe("/files");
    expect(get(session)?.user.id).toBe("u1");
  });

  it("fetches an active query again after a failed sign-out aborted its first read", async () => {
    function Listing() {
      const { data } = useQuery({
        queryKey: ["listing"],
        queryFn: () => api<{ name: string }>("GET", "/api/v1/nodes/nod_a"),
      });
      return <p>{data?.name}</p>;
    }
    let reads = 0;
    const { calls } = stubFetch(({ url }) => {
      if (url === "/api/v1/auth/logout") return fail(500, "internal");
      if (url !== "/api/v1/nodes/nod_a") return { status: 200, body: {} };
      if (++reads === 1) return new Promise<Answer>(() => {});
      return { status: 200, body: { name: "Notes.txt" } };
    });
    await startSignOut(<Listing />);
    const first = calls.find((c) => c.url === "/api/v1/nodes/nod_a")!;
    expect(first.signal?.aborted).toBe(true);
    await screen.findByText("Notes.txt");
    expect(reads).toBe(2);
  });

  it("closes the failure dialog and stays signed in on Close", async () => {
    await failedSignOut();
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "You are still signed in" })).toBeNull());
    expect(window.location.pathname).toBe("/files");
    expect(get(session)?.user.id).toBe("u1");
    expect(screen.getByTestId("account-menu")).toBeTruthy();
  });
});

describe("the Requests entry", () => {
  beforeEach(() => {
    mocks.listAccessRequests.mockResolvedValue({ items: [] });
    // The count is read at most every 30 s per session, so one test's read must not hold the next one's.
    resetPendingRequests();
  });
  afterEach(() => vi.useRealTimers());

  // An installation admin is not an owner of any requests: the read is refused (403) and the console shows it. Svelte
  // reads the count for members and owners only.
  it("an installation admin sends no access-request read", async () => {
    signIn("admin");
    renderShell("/admin/tenants");
    await openNav();
    await act(async () => {
      await new Promise((r) => setTimeout(r, 30));
    });
    expect(mocks.listAccessRequests).not.toHaveBeenCalled();
  });

  it("is shown with its count to a member who has requests waiting to be decided, and is not shown otherwise", async () => {
    signIn("member");
    mocks.listAccessRequests.mockResolvedValue({ items: [{ id: "arq_a" }, { id: "arq_b" }] });
    renderShell("/files");
    const drawer = await openNav();
    const entry = await waitFor(() => within(drawer).getByRole("menuitem", { name: /Requests/ }));
    expect(entry.textContent).toContain("2 waiting");
  });

  // Home read the count each time it was opened, and My files is the landing page now (decision 53): the count is read again
  // when the person comes to My files, so a request that came in while signed in shows there.
  it("reads the count again when the person comes to My files, where Home read it before", async () => {
    signIn("member");
    mocks.listAccessRequests.mockResolvedValue({ items: [] });
    const router = createMemoryRouter([{ path: "*", element: <Shell><p>page body</p></Shell> }], { initialEntries: ["/trash"] });
    render(
      <QueryClientProvider client={createQueryClient()}>
        <ThemeProvider>
          <Direction>
            <RouterProvider router={router} />
          </Direction>
        </ThemeProvider>
      </QueryClientProvider>,
    );
    await waitFor(() => expect(mocks.listAccessRequests).toHaveBeenCalledTimes(1));
    mocks.listAccessRequests.mockResolvedValue({ items: [{ id: "arq_a" }] });
    // Within 30 s of the last read nothing is sent; the person comes to My files after the gap.
    vi.useFakeTimers({ toFake: ["Date"], now: Date.now() + 31_000 });
    await act(async () => {
      await router.navigate("/files");
    });
    await waitFor(() => expect(mocks.listAccessRequests).toHaveBeenCalledTimes(2));
    const drawer = await openNav();
    const entry = await waitFor(() => within(drawer).getByRole("menuitem", { name: /Requests/ }));
    expect(entry.textContent).toContain("1 waiting");
  });

  it("is not shown to a member with nothing waiting", async () => {
    signIn("member");
    mocks.listAccessRequests.mockResolvedValue({ items: [] });
    renderShell("/files");
    const drawer = await openNav();
    await waitFor(() => within(drawer).getByRole("menuitem", { name: /Shared with me/ }));
    expect(within(drawer).queryByRole("menuitem", { name: /Requests/ })).toBeNull();
  });

  // The size is the stylesheet's (index.css, icon-btn): 44 px on a finger, 40 with a mouse. jsdom has no stylesheet, so the
  // check is that the account button is an icon button, which the stylesheet sizes by the pointer.
  it("the account button is an icon button, which the stylesheet sizes for a finger", async () => {
    signIn("member");
    renderShell("/files");
    expect((await screen.findByTestId("account-menu")).className).toMatch(/\bicon-btn\b/);
  });

  // Signed-in devices (decision 125) is in the account menu of every signed-in person except an installation admin, who
  // holds no device sign-in. A member and an owner see the imports after Change password and the devices after them; an
  // admin has no drive, so the menu has no imports and no devices.
  it("the account menu offers Signed-in devices to a member and an owner, and not to an installation admin", async () => {
    for (const role of ["member", "owner"] as const) {
      signIn(role);
      const { unmount } = renderShell("/files");
      fireEvent.click(await screen.findByTestId("account-menu"));
      const menu = await screen.findByRole("menu", { name: `Signed in as olivia@example.com` });
      const items = within(menu).getAllByRole("menuitem").map((m) => m.textContent);
      expect(items, `${role} menu`).toContain("Imports");
      expect(items.indexOf("Imports")).toBe(items.indexOf("Change password") + 1);
      expect(items, `${role} menu`).toContain("Signed-in devices");
      expect(items.indexOf("Signed-in devices")).toBe(items.indexOf("Imports") + 1);
      expect(items, `${role} menu`).toContain("Command line and desktop");
      expect(items.indexOf("Command line and desktop")).toBe(items.indexOf("Signed-in devices") + 1);
      unmount();
    }
    signIn("admin");
    const { unmount } = renderShell("/files");
    fireEvent.click(await screen.findByTestId("account-menu"));
    const menu = await screen.findByRole("menu", { name: `Signed in as olivia@example.com` });
    const items = within(menu).getAllByRole("menuitem").map((m) => m.textContent);
    expect(items).toContain("Change password");
    expect(items, "admin menu").not.toContain("Imports");
    expect(items, "admin menu").not.toContain("Signed-in devices");
    unmount();
  });

  // App passwords (decision 236) is in the account menu after the device links, for every signed-in person except an
  // installation admin, who holds no account of its own.
  it("the account menu offers App passwords after Signed-in devices, and not to an installation admin", async () => {
    for (const role of ["member", "owner"] as const) {
      signIn(role);
      const { unmount } = renderShell("/files");
      fireEvent.click(await screen.findByTestId("account-menu"));
      const menu = await screen.findByRole("menu", { name: `Signed in as olivia@example.com` });
      const items = within(menu).getAllByRole("menuitem").map((m) => m.textContent);
      expect(items, `${role} menu`).toContain("App passwords");
      expect(items.indexOf("App passwords")).toBe(items.indexOf("Command line and desktop") + 1);
      unmount();
    }
    signIn("admin");
    const { unmount } = renderShell("/files");
    fireEvent.click(await screen.findByTestId("account-menu"));
    const menu = await screen.findByRole("menu", { name: `Signed in as olivia@example.com` });
    const items = within(menu).getAllByRole("menuitem").map((m) => m.textContent);
    expect(items, "admin menu").not.toContain("App passwords");
    unmount();
  });

  it("the account menu's App passwords opens /app-passwords", async () => {
    signIn("member");
    const router = createMemoryRouter([{ path: "*", element: <Shell><p>page body</p></Shell> }], { initialEntries: ["/files"] });
    render(
      <QueryClientProvider client={createQueryClient()}>
        <ThemeProvider>
          <Direction>
            <RouterProvider router={router} />
          </Direction>
        </ThemeProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(await screen.findByTestId("account-menu"));
    fireEvent.click(await screen.findByRole("menuitem", { name: "App passwords" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/app-passwords"));
  });

  it("the account menu's command-line entry opens /command-line", async () => {
    signIn("member");
    const router = createMemoryRouter([{ path: "*", element: <Shell><p>page body</p></Shell> }], { initialEntries: ["/files"] });
    render(<QueryClientProvider client={createQueryClient()}><ThemeProvider><Direction><RouterProvider router={router} /></Direction></ThemeProvider></QueryClientProvider>);
    fireEvent.click(await screen.findByTestId("account-menu"));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Command line and desktop" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/command-line"));
  });

  // Decision 95: "Signed in as" is a header on the menu, not a disabled item. It is not a menu item (no menuitem, no aria-disabled),
  // the menu is named by it so a screen reader hears it once, and the first item a keyboard reaches is Change password.
  it("the account menu's Signed in as line is a header, not a disabled menu item, and Change password comes first", async () => {
    signIn("member");
    renderShell("/files");
    fireEvent.click(await screen.findByTestId("account-menu"));
    const menu = await screen.findByRole("menu", { name: "Signed in as olivia@example.com" });
    const items = within(menu).getAllByRole("menuitem");
    expect(items[0]?.textContent).toBe("Change password");
    expect(items.some((m) => m.textContent?.includes("olivia@example.com"))).toBe(false);
    expect(items.some((m) => m.getAttribute("aria-disabled") === "true")).toBe(false);
    expect(menu.querySelector("[aria-disabled='true']")).toBeNull();
  });

  // User-event keys, not a script. This checks that Enter on the account button opens the menu, and that Tab moves
  // focus into the menu and the menu stays open. It does not check the arrow keys or Escape, and jsdom does not reproduce the
  // round-1 fault (it passes on both trees). The browser run checks the rest: e2e/accountKeys.mjs (arrow, Escape, focus back).
  it("keyboard: Enter on the account button opens the menu, and Tab moves focus into it and keeps it open", async () => {
    signIn("member");
    renderShell("/files");
    const trigger = await screen.findByTestId("account-menu");
    trigger.focus();
    const user = userEvent.setup();
    await user.keyboard("{Enter}");
    const popup = await waitFor(() => {
      const el = document.querySelector<HTMLElement>(".ant-dropdown:not(.ant-dropdown-hidden) ul[role='menu']");
      if (!el) throw new Error("the account menu is not open yet");
      return el;
    });
    await user.tab();
    expect(document.querySelector(".ant-dropdown:not(.ant-dropdown-hidden) ul[role='menu']")).not.toBeNull();
    expect(popup.contains(document.activeElement)).toBe(true);
  });

  // The header's drawn colours, read from the DOM in dark, are 4.5:1 or more on the menu's ground (the palette's own
  // colorBgElevated, which the popup is drawn on). A mutant ink (for example the description colour) fails this.
  it("in dark, the Signed in as label and email are drawn at 4.5:1 or more on the menu's ground", async () => {
    window.localStorage.setItem("selfcloud.theme", "dark");
    try {
      signIn("member");
      renderShell("/files");
      fireEvent.click(await screen.findByTestId("account-menu"));
      const email = await waitFor(() => {
        const el = document.querySelector<HTMLElement>(".account-menu-who");
        if (!el) throw new Error("the header is not shown yet");
        return el;
      });
      const ground = antdTokens("dark", PALETTE.dark, SIDEBAR).token?.colorBgElevated ?? "";
      const label = email.previousElementSibling as HTMLElement;
      expect(contrast(hexOfRgb(label.style.color), String(ground))).toBeGreaterThanOrEqual(4.5);
      expect(contrast(hexOfRgb(email.style.color), String(ground))).toBeGreaterThanOrEqual(4.5);
    } finally {
      window.localStorage.removeItem("selfcloud.theme");
    }
  });

  it("the Signed in as header shows the email in a bdi, and cuts a long one with a title", async () => {
    signIn("member");
    renderShell("/files");
    fireEvent.click(await screen.findByTestId("account-menu"));
    const email = await waitFor(() => {
      const el = document.querySelector<HTMLElement>(".account-menu-who bdi");
      if (!el) throw new Error("the header is not shown yet");
      return el;
    });
    expect(email.textContent).toBe("olivia@example.com");
    // The header is in browse mode, not hidden from it (no aria-hidden on or above the email).
    expect(email.closest("[aria-hidden='true']")).toBeNull();
    expect(email.parentElement?.style.textOverflow).toBe("ellipsis");
    // The cut is at the end of the address in Hebrew too. The box that is cut is left to right, so its overflow runs to
    // the end side of the address (on a right-to-left page the box would otherwise cut the start).
    expect(email.parentElement?.getAttribute("dir")).toBe("ltr");
    expect(email.parentElement?.title).toBe("olivia@example.com");
    // The box is as wide as its address (up to the header's width), so a short address sits at the header's start edge.
    expect(email.parentElement?.style.width).toBe("fit-content");
  });
});

// wideScreen draws the sidebar beside the page (the lg breakpoint), as a desktop does, for the test's own run.
function wideScreen<T>(run: () => Promise<T>): Promise<T> {
  const original = window.matchMedia;
  window.matchMedia = (query: string) => ({ ...original(query), matches: query.includes("min-width") }) as MediaQueryList;
  return run().finally(() => {
    window.matchMedia = original;
  });
}

describe("the sidebar's New (decision 66)", () => {
  beforeEach(async () => {
    window.localStorage.clear();
    await setLang("en");
    folders.set([]);
    hiddenFolders.set([]);
    newPlace.set(null);
    myStorage.set(null);
    mocks.mkdir.mockClear();
  });

  const readOnlyFolder: NewPlace = { where: { folder: "fld_tttttttt", dirID: null, path: "/" }, canFolder: false, canUpload: false, canUploadFolder: false, readOnly: true, canEdit: false };

  // Item 7 (fu3b, decision 77): a dialog belongs to the address it was opened at. The sidebar's New folder dialog closes when Back
  // (or any change of address) moves the page, as the files page's own dialogs already do.
  it("a New folder dialog the sidebar opened closes when Back changes the address (fu3b)", async () => {
    await wideScreen(async () => {
      signIn("member");
      folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
      const router = createMemoryRouter([{ path: "*", element: <Shell><p>page body</p></Shell> }], { initialEntries: ["/trash", "/starred"], initialIndex: 1 });
      render(
        <QueryClientProvider client={createQueryClient()}>
          <ThemeProvider>
            <Direction>
              <RouterProvider router={router} />
            </Direction>
          </ThemeProvider>
        </QueryClientProvider>,
      );
      fireEvent.click(await screen.findByRole("button", { name: "New" }));
      fireEvent.click(await screen.findByRole("menuitem", { name: "New folder" }));
      await waitFor(() => expect(document.getElementById("newfolder-name")).not.toBeNull());
      await act(async () => {
        await router.navigate(-1);
      });
      await waitFor(() => expect(router.state.location.pathname).toBe("/trash"));
      await waitFor(() => expect(document.getElementById("newfolder-name")).toBeNull());
    });
  });

  // The sidebar's New takes its place through placeForRoute, as the documents do. A place stored for another folder
  // (FilesPage writes it after render) is not the place on screen, so the button waits, disabled, and no upload or New folder
  // can target it.
  const placeIn = (folder: string, dir: string): NewPlace => ({
    where: { folder, dirID: dir, path: "/d" },
    canFolder: true,
    canUpload: true,
    canUploadFolder: true,
    readOnly: false,
    canEdit: true,
    nodeID: dir,
  });

  function renderOnFiles(path: string) {
    const router = createMemoryRouter([{ path: "*", element: <Shell><p>page body</p></Shell> }], { initialEntries: [path] });
    render(
      <QueryClientProvider client={createQueryClient()}>
        <ThemeProvider>
          <Direction>
            <RouterProvider router={router} />
          </Direction>
        </ThemeProvider>
      </QueryClientProvider>,
    );
  }

  it("a New place stored for folder A does not feed the sidebar's New while folder B's directory is shown", async () => {
    await wideScreen(async () => {
      signIn("member");
      folders.set([
        team("fld_mine", "Mine", { kind: "personal", role: "manager" }),
        team("fld_aaaaaaaa", "A", { role: "manager" }),
        team("fld_bbbbbbbb", "B", { role: "manager" }),
      ]);
      newPlace.set(placeIn("fld_aaaaaaaa", "nod_aaaaaaaa"));
      renderOnFiles("/files/fld_bbbbbbbb/nod_bbbbbbbb");
      const button = await screen.findByRole("button", { name: "New" });
      expect((button as HTMLButtonElement).disabled).toBe(true);
    });
  });

  it("the sidebar's New is enabled for the place the page shows", async () => {
    await wideScreen(async () => {
      signIn("member");
      folders.set([
        team("fld_mine", "Mine", { kind: "personal", role: "manager" }),
        team("fld_bbbbbbbb", "B", { role: "manager" }),
      ]);
      newPlace.set(placeIn("fld_bbbbbbbb", "nod_bbbbbbbb"));
      renderOnFiles("/files/fld_bbbbbbbb/nod_bbbbbbbb");
      const button = await screen.findByRole("button", { name: "New" });
      await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false));
    });
  });

  it("off the files pages, New folder makes the folder in My files, from the dialog the sidebar holds", async () => {
    await wideScreen(async () => {
      signIn("member");
      folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
      renderShell("/starred");
      fireEvent.click(await screen.findByRole("button", { name: "New" }));
      fireEvent.click(await screen.findByRole("menuitem", { name: "New folder" }));
      const field = await waitFor(() => {
        const el = document.getElementById("newfolder-name");
        if (!el) throw new Error("the folder name is not shown yet");
        return el;
      });
      fireEvent.change(field, { target: { value: "Plans" } });
      fireEvent.click(screen.getByRole("button", { name: "Create folder" }));
      await waitFor(() => expect(mocks.mkdir).toHaveBeenCalledWith("fld_mine", "/Plans"));
    });
  });

  it("on a files page, New acts on the folder shown, and a folder the person cannot add to is disabled with the reason", async () => {
    await wideScreen(async () => {
      signIn("member");
      folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
      newPlace.set(readOnlyFolder);
      renderShell("/files/fld_tttttttt");
      fireEvent.click(await screen.findByRole("button", { name: "New" }));
      expect(await screen.findByText("You cannot add to this folder.")).toBeTruthy();
      expect((await screen.findByRole("menuitem", { name: "Upload files" })).getAttribute("aria-disabled")).toBe("true");
      expect(mocks.mkdir).not.toHaveBeenCalled();
    });
  });

  it("on a files page whose folder is not read yet, New waits disabled and does not fall back to My files", async () => {
    await wideScreen(async () => {
      signIn("member");
      folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
      renderShell("/files/fld_tttttttt");
      expect((screen.getByRole("button", { name: "New" }) as HTMLButtonElement).disabled).toBe(true);
    });
  });

  it("an installation admin has no New button", async () => {
    await wideScreen(async () => {
      signIn("admin");
      renderShell("/admin/tenants");
      await waitFor(() => expect(document.querySelector(".shell-sider")).not.toBeNull());
      expect(screen.queryByRole("button", { name: "New" })).toBeNull();
    });
  });

  it("a person with no My files has no New button", async () => {
    await wideScreen(async () => {
      signIn("member");
      renderShell("/starred");
      await waitFor(() => expect(document.querySelector(".shell-sider")).not.toBeNull());
      expect(screen.queryByRole("button", { name: "New" })).toBeNull();
    });
  });

  it("the drawer on a phone shows the same New button at its top, and New folder there makes the folder in My files", async () => {
    signIn("member");
    folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
    renderShell("/starred");
    const nav = await openNav();
    fireEvent.click(within(nav).getByRole("button", { name: "New" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "New folder" }));
    const field = await waitFor(() => {
      const el = document.getElementById("newfolder-name");
      if (!el) throw new Error("the folder name is not shown yet");
      return el;
    });
    fireEvent.change(field, { target: { value: "Plans" } });
    fireEvent.click(screen.getByRole("button", { name: "Create folder" }));
    await waitFor(() => expect(mocks.mkdir).toHaveBeenCalledWith("fld_mine", "/Plans"));
  });

});

// Decision 171: the storage meter is pinned at the bottom of the sidebar, one link to /storage; the Storage entry
// leaves the menu (the owner's Manage entry stays). The block is outside the scroll region, so it stays while the menu scrolls.
// Decision 193: it is a sidebar row, not a card, and on its page it takes the selected row's fill.
describe("the sidebar's storage block (decisions 181 and 193)", () => {
  beforeEach(async () => {
    window.localStorage.clear();
    await setLang("en");
    folders.set([]);
    hiddenFolders.set([]);
    myStorage.set(null);
  });

  it("the card is pinned below the menu: the caption, the bar and the figures, one link to /storage", async () => {
    signIn("member");
    folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
    myStorage.set({ used_bytes: 610, reserved_bytes: 0, quota_bytes: 1000, available_bytes: 390 });
    renderShell("/starred");
    const nav = await openNav();
    const card = await within(nav).findByTestId("storage-card");
    expect(card.textContent).toContain("Storage");
    expect(card.textContent).toContain(`${formatBytes(610, "en")} of ${formatBytes(1000, "en")} used`);
    expect(card.querySelector('[data-testid="sidebar-meter"]')).not.toBeNull();
    expect(card.getAttribute("href")).toBe("/storage");
    expect(card.getAttribute("aria-current")).toBeNull();
    // The card is the sidebar body's last child, outside the region that scrolls: the menu scrolls, the card does not move.
    const body = nav.querySelector(".shell-sider-body");
    expect(card.parentElement).toBe(body);
    expect(body?.lastElementChild).toBe(card);
    expect(card.closest(".shell-scroll")).toBeNull();
    expect(nav.querySelector(".shell-scroll")).not.toBeNull();
  });

  it("with no limit the card has no bar, and the line says what is used", async () => {
    signIn("member");
    myStorage.set({ used_bytes: 162 * 1024 ** 2, reserved_bytes: 0, quota_bytes: null, available_bytes: null });
    renderShell("/starred");
    const nav = await openNav();
    const card = await within(nav).findByTestId("storage-card");
    await waitFor(() => expect(card.textContent).toContain(`${formatBytes(162 * 1024 ** 2, "en")} used`));
    expect(card.querySelector('[data-testid="sidebar-meter"]')).toBeNull();
    expect(card.textContent).not.toContain("%");
  });

  it("the menu has no Storage entry for a member; the owner keeps Manage's Storage entry only", async () => {
    signIn("member");
    const { unmount } = renderShell("/starred");
    const nav = await openNav();
    await waitFor(() => expect(within(nav).getAllByRole("menuitem").length).toBeGreaterThan(0));
    expect(within(nav).getAllByRole("menuitem").some((m) => (m.getAttribute("data-menu-id") ?? "").endsWith("/storage"))).toBe(false);
    unmount();
    signIn("owner");
    renderShell("/starred");
    const ownNav = await openNav();
    await waitFor(() => expect(within(ownNav).getAllByRole("menuitem").length).toBeGreaterThan(0));
    const storageEntries = within(ownNav).getAllByRole("menuitem").filter((m) => (m.getAttribute("data-menu-id") ?? "").endsWith("/storage"));
    expect(storageEntries.length).toBe(1);
    expect(storageEntries[0].getAttribute("data-menu-id")).toContain("/manage/storage");
  });

  it("an installation admin has no storage card", async () => {
    signIn("admin");
    renderShell("/admin/tenants");
    const nav = await openNav();
    await waitFor(() => expect(within(nav).getAllByRole("menuitem").length).toBeGreaterThan(0));
    expect(within(nav).queryByTestId("storage-card")).toBeNull();
    expect(within(nav).queryByTestId("storage-rail")).toBeNull();
  });

  it("on the Storage page the block is the current place: aria-current page, the selected row's fill from the stylesheet", async () => {
    signIn("member");
    myStorage.set({ used_bytes: 610, reserved_bytes: 0, quota_bytes: 1000, available_bytes: 390 });
    renderShell("/storage");
    const nav = await openNav();
    const card = await within(nav).findByTestId("storage-card");
    expect(card.getAttribute("aria-current")).toBe("page");
    // Decision 193: no border and no inline background; the stylesheet fills the current block with the active colour, as the
    // selected menu row is filled, and the block's ink is the on-active one.
    expect(card.style.border).toBe("");
    expect(card.style.background).toBe("");
    expect(card.style.color).toBe("rgb(13, 33, 66)");
  });

  it("clicking the card opens the Storage page", async () => {
    signIn("member");
    myStorage.set({ used_bytes: 610, reserved_bytes: 0, quota_bytes: 1000, available_bytes: 390 });
    renderShell("/starred");
    const nav = await openNav();
    const card = await within(nav).findByTestId("storage-card");
    fireEvent.click(card);
    // The drawer closes on the move, as a menu entry's click closes it.
    await waitFor(() => expect(document.querySelector(".ant-drawer-open")).toBeNull());
    // The address is the Storage page's: the card there is the current place.
    const again = await openNav();
    const there = await within(again).findByTestId("storage-card");
    expect(there.getAttribute("aria-current")).toBe("page");
  });

  it("folded to the rail, the card is one icon link with the storage title as its name and tooltip", async () => {
    await wideScreen(async () => {
      window.localStorage.setItem("selfcloud.navRail", "1");
      signIn("member");
      myStorage.set({ used_bytes: 610, reserved_bytes: 0, quota_bytes: 1000, available_bytes: 390 });
      renderShell("/starred");
      const rail = await screen.findByTestId("storage-rail");
      expect(rail.getAttribute("href")).toBe("/storage");
      expect(rail.getAttribute("aria-label")).toBe("Storage (61% full)");
      expect(rail.querySelector("svg")).not.toBeNull();
      expect(screen.queryByTestId("storage-card")).toBeNull();
      // The icon link is the sider's last child, below the menu, as the card is.
      const sider = document.querySelector(".shell-sider") as HTMLElement;
      expect(rail.closest(".shell-sider")).toBe(sider);
      expect(rail.closest(".shell-scroll")).toBeNull();
      fireEvent.mouseEnter(rail);
      expect(await tooltipText()).toBe("Storage (61% full)");
    });
  });

  it("folded on the Storage page, the icon link is the current place", async () => {
    await wideScreen(async () => {
      window.localStorage.setItem("selfcloud.navRail", "1");
      signIn("member");
      myStorage.set({ used_bytes: 610, reserved_bytes: 0, quota_bytes: 1000, available_bytes: 390 });
      renderShell("/storage");
      const rail = await screen.findByTestId("storage-rail");
      expect(rail.getAttribute("aria-current")).toBe("page");
    });
  });
});

describe("the sidebar's picker (decision 66)", () => {
  beforeEach(async () => {
    window.localStorage.clear();
    await setLang("en");
    folders.set([]);
    hiddenFolders.set([]);
  });

  it("the picked files go to the place the New menu picked, and the input is cleared so the same file can be picked again", async () => {
    await wideScreen(async () => {
      signIn("member");
      folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
      const add = vi.spyOn(manager, "add").mockImplementation((() => undefined) as never);
      try {
        renderShell("/starred");
        const input = document.querySelector<HTMLInputElement>('[data-testid="sidebar-file-input"]');
        if (!input) throw new Error("the file picker is not in the shell");
        // The input's value is recorded, so the clearing is seen whatever the browser does with a picked file list.
        const cleared: string[] = [];
        Object.defineProperty(input, "value", { configurable: true, get: () => "", set: (v: string) => cleared.push(v) });
        const file = new File(["hello"], "notes.txt", { type: "text/plain" });

        fireEvent.click(await screen.findByRole("button", { name: "New" }));
        fireEvent.click(await screen.findByRole("menuitem", { name: "Upload files" }));
        fireEvent.change(input, { target: { files: [file] } });
        expect(add).toHaveBeenCalledTimes(1);
        expect(add.mock.calls[0][0][0].target.folder).toBe("fld_mine");
        expect(cleared).toEqual([""]);

        fireEvent.click(screen.getByRole("button", { name: "New" }));
        fireEvent.click(await screen.findByRole("menuitem", { name: "Upload files" }));
        fireEvent.change(input, { target: { files: [file] } });
        expect(add).toHaveBeenCalledTimes(2);
        expect(cleared).toEqual(["", ""]);
      } finally {
        add.mockRestore();
      }
    });
  });
});

// Decision 81: the sidebar's menu items take the row metrics of sidebarRow (theme/sidebarRow.ts): the start indent that holds the
// icon column (antd's inline padding, from the Menu's inlineIndent) and the item height. The expected values are read from the
// theme's design token, not written as numbers. Checked on a mouse and a finger, in left-to-right and right-to-left.
describe("the sidebar's menu takes the row metrics (decision 81)", () => {
  beforeEach(async () => {
    window.localStorage.clear();
    folders.set([]);
    hiddenFolders.set([]);
    mocks.loadHiddenFolders.mockReset().mockResolvedValue([]);
  });

  for (const lang of ["en", "he"] as const) {
    for (const coarse of [false, true]) {
      it(`an item's start indent and height are the row metrics (${lang}, ${coarse ? "finger" : "mouse"})`, async () => {
        const original = window.matchMedia;
        window.matchMedia = (query: string) => ({ ...original(query), matches: coarse && query.includes("pointer: coarse") }) as MediaQueryList;
        try {
          await setLang(lang);
          signIn("member");
          renderShell("/starred");
          const nav = await openNav();
          const starred = await waitFor(() => {
            const el = within(nav).getAllByRole("menuitem").find((m) => (m.getAttribute("data-menu-id") ?? "").includes("starred"));
            if (!el) throw new Error("no Starred item");
            return el;
          });
          const metrics = sidebarRow(antdTheme.getDesignToken(), coarse);
          // antd's menu sets the start indent as a physical padding: the right in a right-to-left page, the left otherwise.
          const indentProp = `padding${lang === "he" ? "Right" : "Left"}`;
          expect((starred.style as unknown as Record<string, string>)[indentProp]).toBe(`${metrics.indent}px`);
          expect(getComputedStyle(starred).height).toBe(`${metrics.height}px`);
        } finally {
          window.matchMedia = original;
          await setLang("en");
        }
      });
    }
  }
});

// Decision 193: every part of the expanded sidebar starts and ends at one edge. The brand block, New's block and the storage
// card take the rows' inline margin (row.inline), and the brand's space above and below is S, the sider's inline padding plus
// that margin, on a mouse and a finger alike. The expected values are read from the same tokens and the shell's own padding,
// not written as numbers. The collapsed rail is unchanged: its brand, New and storage styles are snapshotted.
describe("the sidebar's parts take one edge (decision 193)", () => {
  beforeEach(async () => {
    window.localStorage.clear();
    await setLang("en");
    folders.set([]);
    hiddenFolders.set([]);
    myStorage.set(null);
  });

  // inlinePad reads the inline padding the shell wrote on the sider or the drawer body ("0 12px 16px"), the same value S is
  // computed from.
  const inlinePad = (el: HTMLElement | null) => parseFloat((el?.style.padding ?? "").split(/\s+/)[1]);

  for (const lang of ["en", "he"] as const) {
    for (const coarse of [false, true]) {
      it(`the brand, New's block and the card take the rows' margin, and the brand the space S (${lang}, ${coarse ? "finger" : "mouse"})`, async () => {
        const original = window.matchMedia;
        window.matchMedia = (query: string) => ({ ...original(query), matches: coarse && query.includes("pointer: coarse") }) as MediaQueryList;
        try {
          await setLang(lang);
          signIn("member");
          folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
          myStorage.set({ used_bytes: 610, reserved_bytes: 0, quota_bytes: 1000, available_bytes: 390 });
          renderShell("/files");
          const nav = await openNav();
          const row = sidebarRow(antdTheme.getDesignToken(), coarse);
          const edge = inlinePad(nav.querySelector<HTMLElement>(".ant-drawer-body")) + row.inline;
          const brand = within(nav).getByTestId("sidebar-brand");
          expect(brand.style.marginInline).toBe(`${row.inline}px`);
          expect(brand.style.paddingBlockStart).toBe(`${edge}px`);
          expect(brand.style.marginBlockEnd).toBe(`${edge}px`);
          // The reserved box is the wordmark's height at the drawer's content width, rounded up, so nothing jumps on load.
          const width = parseFloat(nav.querySelector<HTMLElement>(".ant-drawer-content-wrapper")?.style.width ?? "");
          expect(brand.style.minHeight).toBe(`${Math.ceil(((width - 2 * edge) * 38) / 211)}px`);
          const newBlock = (await within(nav).findByTestId("new-button")).closest("div");
          expect(newBlock?.style.marginInline).toBe(`${row.inline}px`);
          const card = await within(nav).findByTestId("storage-card");
          expect(card.style.marginInline).toBe(`${row.inline}px`);
        } finally {
          window.matchMedia = original;
          await setLang("en");
        }
      });
    }
  }

  it("the desktop sider keeps the same edge, at its own width", async () => {
    await wideScreen(async () => {
      signIn("member");
      folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
      myStorage.set({ used_bytes: 610, reserved_bytes: 0, quota_bytes: 1000, available_bytes: 390 });
      renderShell("/files");
      const sider = document.querySelector<HTMLElement>(".shell-sider");
      if (!sider) throw new Error("no sider");
      const row = sidebarRow(antdTheme.getDesignToken(), false);
      const edge = inlinePad(sider) + row.inline;
      const brand = within(sider).getByTestId("sidebar-brand");
      expect(brand.style.marginInline).toBe(`${row.inline}px`);
      expect(brand.style.paddingBlockStart).toBe(`${edge}px`);
      expect(brand.style.marginBlockEnd).toBe(`${edge}px`);
      // The sider's width is its --sc-side-w (sr1), 264 px until the person drags the edge.
      const width = parseFloat(sider.style.getPropertyValue("--sc-side-w"));
      expect(width).toBe(264);
      expect(brand.style.minHeight).toBe(`${Math.ceil(((width - 2 * edge) * 38) / 211)}px`);
      const newBlock = (await within(sider).findByTestId("new-button")).closest("div");
      expect(newBlock?.style.marginInline).toBe(`${row.inline}px`);
      const card = await within(sider).findByTestId("storage-card");
      expect(card.style.marginInline).toBe(`${row.inline}px`);
    });
  });

  // The rail is unchanged by decision 193: its brand block keeps the old edges and no inline margin, its New the centred round
  // button's wrapper, and its storage the icon link's colour alone.
  it("the folded rail keeps its brand, New and storage styles unchanged", async () => {
    await wideScreen(async () => {
      window.localStorage.setItem("selfcloud.navRail", "1");
      signIn("member");
      folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
      myStorage.set({ used_bytes: 610, reserved_bytes: 0, quota_bytes: 1000, available_bytes: 390 });
      renderShell("/files");
      const brand = await screen.findByTestId("sidebar-brand");
      expect(brand.style.cssText).toMatchInlineSnapshot(`"flex: 0 0 auto; display: flex; align-items: center; justify-content: center; box-sizing: content-box; min-width: 0px; min-height: 32px; padding-block-start: 10px; margin-block-end: 10px;"`);
      const newBlock = (await screen.findByTestId("new-button")).closest("div");
      expect(newBlock?.style.cssText).toMatchInlineSnapshot(`"display: flex; justify-content: center; margin-block-start: 6px;"`);
      const rail = await screen.findByTestId("storage-rail");
      expect(rail.style.cssText).toMatchInlineSnapshot(`"color: rgb(255, 255, 255);"`);
    });
  });
});

// wf1, decision 91: the sidebar's New menu takes its document entries from documentKinds, with the place on screen, the office
// editing switch and the impersonation (Shell.tsx). The wiring is checked here at the sidebar, where a viewer and a commenter see
// the menu: FilesPage shows no New menu to them. Each case also checks a plain entry of the menu.
describe("the sidebar's document entries follow the place, the role and the impersonation (decision 91, wf1)", () => {
  const DOCUMENTS = ["Document", "Spreadsheet", "Presentation"];
  const FOLDER = "fld_bbbbbbbb";
  const place = (over: Partial<NewPlace>): NewPlace => ({
    where: { folder: FOLDER, dirID: null, path: "/" },
    canFolder: true,
    canUpload: true,
    canUploadFolder: true,
    readOnly: false,
    canEdit: true,
    nodeID: "nod_root",
    ...over,
  });
  // A viewer's and a commenter's place: nothing can be added, so it is read-only (placeOfHere).
  const readOnlyPlace = () => place({ canFolder: false, canUpload: false, canUploadFolder: false, readOnly: true, canEdit: false });

  // Opens the sidebar's New menu on the folder's page, and waits for its entries.
  // The failure the files page records reaches the sidebar's disabled New as its reason.
  it("a folder that could not be read gives the sidebar's disabled New the error as its reason", async () => {
    await wideScreen(async () => {
      setUp("member", "contributor", myFilesPlace("fld_mine"));
      newPlace.set(null);
      newPlaceFailure.set("Could not read this folder.");
      try {
        renderShell(`/files/${FOLDER}`);
        const button = await screen.findByRole("button", { name: "New" });
        expect(button.hasAttribute("disabled")).toBe(true);
        const id = button.getAttribute("aria-describedby");
        expect(id && document.getElementById(id)?.textContent).toBe("Could not read this folder.");
      } finally {
        newPlaceFailure.set(null);
      }
    });
  });

  async function openSidebarNew() {
    renderShell(`/files/${FOLDER}`);
    fireEvent.click(await screen.findByRole("button", { name: "New" }));
    await screen.findByRole("menuitem", { name: "New folder" });
  }

  function setUp(role: "owner" | "member" | "admin" | "viewer" | "commenter", folderRole: FolderAccess["role"], shown: NewPlace, impersonated = false) {
    signIn(role === "viewer" || role === "commenter" ? "member" : role);
    folders.set([
      team("fld_mine", "Mine", { kind: "personal", role: "manager" }),
      team(FOLDER, "B", { role: folderRole }),
    ]);
    newPlace.set(shown);
    if (impersonated) session.set({ ...(get(session) as Session), impersonation: { endsAt: "2099-01-01T00:00:00Z" } });
  }

  beforeEach(async () => {
    window.localStorage.clear();
    await setLang("en");
    folders.set([]);
    hiddenFolders.set([]);
    newPlace.set(null);
    officeEdit.set(true);
  });
  afterEach(() => {
    officeEdit.set(false);
  });

  it("offers the three documents to a person who edits the folder, while office editing is on (the control)", async () => {
    await wideScreen(async () => {
      setUp("member", "editor", place({}));
      await openSidebarNew();
      // Each kind is a submenu now (nt2, decision 108): its title is the kind's name, and the blank entry sits under it.
      for (const name of DOCUMENTS) expect(screen.getByText(name)).toBeTruthy();
    });
  });

  it("hides the three documents from a viewer's place, and keeps the reason and the disabled entries", async () => {
    await wideScreen(async () => {
      setUp("viewer", "viewer", readOnlyPlace());
      await openSidebarNew();
      expect(screen.getByRole("menuitem", { name: "Upload files" }).getAttribute("aria-disabled")).toBe("true");
      for (const name of DOCUMENTS) expect(screen.queryByRole("menuitem", { name })).toBeNull();
    });
  });

  it("hides the three documents from a commenter's place, and keeps the reason and the disabled entries", async () => {
    await wideScreen(async () => {
      setUp("commenter", "commenter", readOnlyPlace());
      await openSidebarNew();
      expect(screen.getByRole("menuitem", { name: "Upload files" }).getAttribute("aria-disabled")).toBe("true");
      for (const name of DOCUMENTS) expect(screen.queryByRole("menuitem", { name })).toBeNull();
    });
  });

  it("hides the three documents when an installation admin is signed in as the person, and keeps the other entries", async () => {
    await wideScreen(async () => {
      setUp("member", "editor", place({}), true);
      await openSidebarNew();
      expect(screen.getByRole("menuitem", { name: "Upload files" }).getAttribute("aria-disabled")).not.toBe("true");
      for (const name of DOCUMENTS) expect(screen.queryByRole("menuitem", { name })).toBeNull();
    });
  });
});

// ks1, decision 174: the shell answers "/" (focus the search box), "?" and Ctrl+/ (the keyboard shortcuts list). The list is a
// lazy dialog; the account menu offers it with its key hint, and a finger does not see the entry.
describe("the shell's global keys and shortcuts list (ks1)", () => {
  beforeEach(async () => {
    window.localStorage.clear();
    await setLang("en");
    folders.set([]);
    hiddenFolders.set([]);
  });

  const searchBox = () => screen.getByLabelText("Search names and text in files") as HTMLInputElement;

  it("'/' focuses the search box and types nothing into it", async () => {
    await wideScreen(async () => {
      signIn("member");
      renderShell("/files");
      const box = searchBox();
      screen.getByTestId("rail-toggle").focus();
      const user = userEvent.setup();
      await user.keyboard("/");
      expect(document.activeElement).toBe(box);
      expect(box.value).toBe("");
    });
  });

  it("'/' typed into the search box stays a character", async () => {
    await wideScreen(async () => {
      signIn("member");
      renderShell("/files");
      const box = searchBox();
      box.focus();
      const user = userEvent.setup();
      await user.keyboard("/");
      expect(box.value).toBe("/");
    });
  });

  it("Ctrl+/ opens the shortcuts list, and Escape closes it and gives the focus back", async () => {
    await wideScreen(async () => {
      signIn("member");
      renderShell("/files");
      const trigger = screen.getByTestId("rail-toggle");
      trigger.focus();
      const user = userEvent.setup();
      await user.keyboard("{Control>}/{/Control}");
      const dialog = await screen.findByRole("dialog");
      expect(dialog.textContent).toContain("Keyboard shortcuts");
      // Escape is read by the dialog's own wrapper (rc-dialog), as a key press inside it.
      fireEvent.keyDown(dialog, { key: "Escape", keyCode: 27 });
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      expect(document.activeElement).toBe(trigger);
    });
  });

  it("Ctrl+/ a second time closes the list", async () => {
    await wideScreen(async () => {
      signIn("member");
      renderShell("/files");
      const user = userEvent.setup();
      await user.keyboard("{Control>}/{/Control}");
      expect((await screen.findByRole("dialog")).textContent).toContain("Keyboard shortcuts");
      await user.keyboard("{Control>}/{/Control}");
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    });
  });

  it("the account menu opens the shortcuts list", async () => {
    await wideScreen(async () => {
      signIn("member");
      renderShell("/files");
      const user = userEvent.setup();
      await user.click(screen.getByTestId("account-menu"));
      await user.click(await screen.findByRole("menuitem", { name: "Keyboard shortcuts" }));
      expect((await screen.findByRole("dialog")).textContent).toContain("Keyboard shortcuts");
    });
  });

  it("hides the shortcuts entry from a finger, which has no keyboard to speak of", async () => {
    const original = window.matchMedia;
    window.matchMedia = (query: string) => ({ ...original(query), matches: query.includes("pointer: coarse") }) as MediaQueryList;
    try {
      signIn("member");
      renderShell("/files");
      const user = userEvent.setup();
      await user.click(screen.getByTestId("account-menu"));
      await screen.findByRole("menuitem", { name: "Sign out" });
      expect(screen.queryByRole("menuitem", { name: "Keyboard shortcuts" })).toBeNull();
    } finally {
      window.matchMedia = original;
    }
  });

  // The account menu's rows are a finger's size (mob3): 44 px on a coarse pointer, the mouse's height otherwise.
  it("the account menu's rows are 44 px on a coarse pointer", async () => {
    const original = window.matchMedia;
    window.matchMedia = (query: string) => ({ ...original(query), matches: query.includes("pointer: coarse") || /min-width/.test(query) }) as MediaQueryList;
    try {
      signIn("member");
      renderShell("/files");
      fireEvent.click(await screen.findByTestId("account-menu"));
      const item = await screen.findByRole("menuitem", { name: "Change password" });
      expect(item.style.height).toBe("44px");
      expect(screen.getByRole("menuitem", { name: "Sign out" }).style.height).toBe("44px");
    } finally {
      window.matchMedia = original;
    }
  });

  it("the account menu's rows keep their height on a mouse", async () => {
    signIn("member");
    renderShell("/files");
    fireEvent.click(await screen.findByTestId("account-menu"));
    const item = await screen.findByRole("menuitem", { name: "Change password" });
    expect(item.style.height).toBe("");
  });
});

describe("the sidebar's edge (sr1)", () => {
  const key = "selfcloud.side.v1.u1";
  afterEach(() => {
    localStorage.removeItem(key);
    localStorage.removeItem("selfcloud.navRail");
  });

  const edgeOf = async () => {
    signIn("member");
    folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
    renderShell("/files");
    const edge = await screen.findByRole("separator", { name: "Resize the sidebar" });
    const sider = document.querySelector<HTMLElement>(".shell-sider");
    if (!sider) throw new Error("no sider");
    return { edge, sider };
  };

  it("moves with the keys, is kept for the person, and a double click puts it back", async () => {
    await wideScreen(async () => {
      const { edge, sider } = await edgeOf();
      // The edge lies outside the sider, so it never covers the sidebar's own scrollbar.
      expect(sider.contains(edge)).toBe(false);
      expect(edge.getAttribute("aria-valuenow")).toBe("264");
      expect(edge.getAttribute("aria-valuemin")).toBe("264");
      expect(edge.getAttribute("aria-orientation")).toBe("vertical");
      fireEvent.keyDown(edge, { key: "ArrowRight" });
      await waitFor(() => expect(edge.getAttribute("aria-valuenow")).toBe("280"));
      expect(sider.style.getPropertyValue("--sc-side-w")).toBe("280px");
      expect(localStorage.getItem(key)).toBe("280");
      fireEvent.keyDown(edge, { key: "End" });
      const max = edge.getAttribute("aria-valuemax");
      await waitFor(() => expect(edge.getAttribute("aria-valuenow")).toBe(max));
      fireEvent.keyDown(edge, { key: "Home" });
      await waitFor(() => expect(edge.getAttribute("aria-valuenow")).toBe("264"));
      fireEvent.doubleClick(edge);
      await waitFor(() => expect(localStorage.getItem(key)).toBeNull());
      expect(sider.style.getPropertyValue("--sc-side-w")).toBe("264px");
    });
  });

  it("saves a drag when it ends, and keeps nothing from a cancelled one", async () => {
    await wideScreen(async () => {
      const { edge, sider } = await edgeOf();
      // A click without a move stores nothing.
      fireEvent.pointerDown(edge, { button: 0, pointerId: 1, clientX: 264 });
      fireEvent.pointerUp(edge, { button: 0, pointerId: 1, clientX: 264 });
      expect(localStorage.getItem(key)).toBeNull();
      // The edge moves as far as the pointer does: from 264, 76 px out is 340.
      fireEvent.pointerDown(edge, { button: 0, pointerId: 1, clientX: 264 });
      expect(document.body.classList.contains("side-resizing")).toBe(true);
      fireEvent.pointerMove(edge, { pointerId: 1, clientX: 340 });
      fireEvent.pointerUp(edge, { button: 0, pointerId: 1, clientX: 340 });
      await waitFor(() => expect(edge.getAttribute("aria-valuenow")).toBe("340"));
      expect(localStorage.getItem(key)).toBe("340");
      expect(document.body.classList.contains("side-resizing")).toBe(false);
      fireEvent.pointerDown(edge, { button: 0, pointerId: 2, clientX: 340 });
      fireEvent.pointerMove(edge, { pointerId: 2, clientX: 420 });
      fireEvent.pointerCancel(edge, { pointerId: 2 });
      expect(edge.getAttribute("aria-valuenow")).toBe("340");
      expect(sider.style.getPropertyValue("--sc-side-w")).toBe("340px");
      expect(localStorage.getItem(key)).toBe("340");
      expect(sider.classList.contains("shell-sider-dragging")).toBe(false);
    });
  });

  it("shows a kept width at once", async () => {
    localStorage.setItem(key, "400");
    await wideScreen(async () => {
      const { edge, sider } = await edgeOf();
      expect(edge.getAttribute("aria-valuenow")).toBe("400");
      expect(sider.style.getPropertyValue("--sc-side-w")).toBe("400px");
    });
  });

  it("has no edge when the sidebar is folded to the rail", async () => {
    localStorage.setItem("selfcloud.navRail", "1");
    await wideScreen(async () => {
      signIn("member");
      folders.set([team("fld_mine", "Mine", { kind: "personal", role: "manager" })]);
      renderShell("/files");
      await waitFor(() => expect(document.querySelector(".ant-layout-sider-collapsed")).not.toBeNull());
      expect(screen.queryByRole("separator", { name: "Resize the sidebar" })).toBeNull();
    });
  });
});
