// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import LargestFilesCard from "./LargestFiles";
import type { LargestFile } from "../../lib/storage/api";
import { officeEdit } from "../../lib/files/editor";
import { contentPath } from "../../lib/files/api";
import { phoneViewport } from "../../test/viewport";

const DOCX = "application/vnd.openxmlformats-officedocument.wordprocessingml.document";

const files: LargestFile[] = [
  { id: "nod_office1", name: "letter.docx", size: 10, versions_bytes: 0, in_trash: false, trash_root: false, modified_at: "2026-10-01T00:00:00Z", mime_type: DOCX },
  { id: "nod_pdf1", name: "scan.pdf", size: 20, versions_bytes: 0, in_trash: false, trash_root: false, modified_at: "2026-10-01T00:00:00Z", mime_type: "application/pdf" },
];

function renderCard(over: { files?: LargestFile[]; loaded?: boolean } = {}) {
  return render(
    <LargestFilesCard
      files={over.files ?? files}
      loaded={over.loaded ?? true}
      chip={"all" as never}
      onChip={() => undefined}
      hasMore={false}
      loading={false}
      onMore={() => undefined}
      onTrash={() => undefined}
      onRestore={() => undefined}
    />,
  );
}

// The name's link is the anchor whose text is the file's name.
function nameLink(name: string): HTMLAnchorElement {
  const found = screen.getByText(name).closest("a");
  if (found === null) throw new Error(`no link for ${name}`);
  return found;
}

// pointer sets the emulated pointer: a phone's is coarse.
function pointer(coarse: boolean) {
  window.matchMedia = ((query: string) => ({
    matches: coarse && query.includes("pointer: coarse"),
    media: query,
    onchange: null,
    addListener: () => undefined,
    removeListener: () => undefined,
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
    dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia;
}

// Decision 122 (tl3): the largest files are one table. On a desktop it has five headers (Old versions and Modified among them);
// its empty body keeps the headers and says No files yet, and the first load shows no empty message at all.
describe("the largest files are one table (decision 122)", () => {
  beforeEach(() => {
    officeEdit.set(false);
    window.matchMedia = ((query: string) => ({
      matches: /min-width: (\d+)px/.exec(query) !== null,
      media: query,
      onchange: null,
      addListener: () => undefined,
      removeListener: () => undefined,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
      dispatchEvent: () => false,
    })) as unknown as typeof window.matchMedia;
  });

  afterEach(() => {
    officeEdit.set(false);
  });

  it("a desktop table keeps its five headers and names each row by its file", () => {
    const { container } = renderCard();
    const region = screen.getByRole("region", { name: "Largest files" });
    expect(within(region).getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Name", "Size", "Old versions", "Modified", "Actions"]);
    expect(region.querySelector('tbody tr[data-id="nod_pdf1"]')?.getAttribute("aria-label")).toBe("scan.pdf");
    expect(container.querySelectorAll("tbody td .item-name").length).toBe(2);
  });

  // The Size column keeps a fixed width (mob4): with a fixed table layout and no width of its own it took half the table
  // on a phone (137 of 274 px at 360), wrapping names to four lines beside a short number.
  it("the Size column has a fixed width of 96 px, on a desktop and on a phone", () => {
    const { unmount } = renderCard();
    const region = screen.getByRole("region", { name: "Largest files" });
    const cols = [...region.querySelectorAll("colgroup col")];
    expect(cols[1]).toBeTruthy();
    expect((cols[1] as HTMLElement).style.width).toBe("96px");
    unmount();
    const undo = phoneViewport();
    try {
      renderCard();
      const phoneRegion = screen.getByRole("region", { name: "Largest files" });
      const phoneCols = [...phoneRegion.querySelectorAll("colgroup col")];
      // On a phone the columns are Name, Size and the ⋮ menu: Size keeps its 96 px.
      expect((phoneCols[1] as HTMLElement).style.width).toBe("96px");
    } finally {
      undo();
    }
  });

  // Download is a real link to the file's own address, so a middle click, a new tab and Copy link work as before.
  it("Download is a link to the file's own address", () => {
    renderCard();
    const link = screen.getByRole("link", { name: "Download: scan.pdf" });
    expect(link.getAttribute("href")).toBe(contentPath("nod_pdf1"));
  });

  // On a phone every action is in the row's ⋮ menu, and the menu keeps all three, Download among them.
  it("on a phone the ⋮ menu keeps every action, Download among them", async () => {
    const undo = phoneViewport();
    try {
      renderCard();
      const row = screen.getByRole("row", { name: "scan.pdf" });
      fireEvent.click(row.querySelector('button[aria-haspopup="menu"]') as HTMLElement);
      const items = (await screen.findAllByRole("menuitem")).map((m) => m.textContent);
      expect(items).toEqual(["Download: scan.pdf", "Move to trash: scan.pdf", "Open"]);
    } finally {
      undo();
    }
  });

  it("an empty card keeps its headers, and its title is in the table body", async () => {
    renderCard({ files: [] });
    const region = screen.getByRole("region", { name: "Largest files" });
    // No row, so no row icons and no Actions column: the four column headers stay.
    expect(within(region).getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Name", "Size", "Old versions", "Modified"]);
    expect(region.querySelector("tbody .empty-title")?.textContent).toBe("No files yet");
    // The empty table says what will show here (the admin catalogue, loaded on demand).
    await waitFor(() => expect(region.querySelector("tbody .empty-desc")?.textContent).toBe("The largest files in this account show here, with their sizes."));
  });

  it("before the first load answers, no empty message shows", () => {
    renderCard({ files: [], loaded: false });
    expect(screen.queryByText("No files yet")).toBeNull();
    expect(screen.queryByRole("region", { name: "Largest files" })).toBeNull();
  });
});

// A non-selectable row opens its file on click, and Enter opens it from the keyboard.
describe("a file's row opens the file", () => {
  beforeEach(() => {
    officeEdit.set(true);
    pointer(false);
  });
  afterEach(() => {
    vi.restoreAllMocks();
    officeEdit.set(false);
  });
  const rowOf = (name: string) => screen.getByText(name).closest("tr") as HTMLElement;

  it("a click on a row opens a file that is not an office document in this tab", () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    renderCard();
    fireEvent.click(rowOf("scan.pdf"));
    expect(open).toHaveBeenCalledWith("/n/nod_pdf1", "_self");
  });

  it("Enter on a row opens the file the same way", () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    renderCard();
    // Enter opens the focused row, which is the first row until the focus moves: the test focuses the row it means.
    fireEvent.focus(rowOf("scan.pdf"));
    fireEvent.keyDown(rowOf("scan.pdf"), { key: "Enter" });
    expect(open).toHaveBeenCalledWith("/n/nod_pdf1", "_self");
  });

  it("a click on an office file's name opens its editor tab once, and the row does not open it again", () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    renderCard();
    fireEvent.click(nameLink("letter.docx"));
    expect(open).toHaveBeenCalledTimes(1);
    expect(open).toHaveBeenCalledWith("/n/nod_office1?tab=1", "_blank", "noopener");
  });

  it("a click on a row's icon does not open the file", () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    renderCard();
    fireEvent.click(rowOf("scan.pdf").querySelector("button") as HTMLElement);
    expect(open).not.toHaveBeenCalled();
  });
});

describe("the Largest files links (decision 102, the rules of the editor's open)", () => {
  beforeEach(() => {
    officeEdit.set(true);
    pointer(false);
  });

  afterEach(() => {
    vi.restoreAllMocks();
    officeEdit.set(false);
  });

  it("on a desktop, an office file's link opens the editor's address in a new tab with noopener, marked tab=1 so Close ends the tab", () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    renderCard();
    const notPrevented = fireEvent.click(nameLink("letter.docx"));
    expect(open).toHaveBeenCalledWith("/n/nod_office1?tab=1", "_blank", "noopener");
    expect(notPrevented).toBe(false);
  });

  it("on a phone (a coarse pointer) an office file's link keeps its address and opens in this tab, as the editor's open does", () => {
    pointer(true);
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    renderCard();
    const notPrevented = fireEvent.click(nameLink("letter.docx"));
    expect(open).not.toHaveBeenCalled();
    expect(notPrevented).toBe(true);
  });

  it("with office editing off, an office file keeps its link and opens no editor", () => {
    officeEdit.set(false);
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    renderCard();
    const notPrevented = fireEvent.click(nameLink("letter.docx"));
    expect(open).not.toHaveBeenCalled();
    expect(notPrevented).toBe(true);
  });

  it("a file that is not an office document keeps its link", () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    renderCard();
    const notPrevented = fireEvent.click(nameLink("scan.pdf"));
    expect(open).not.toHaveBeenCalled();
    expect(notPrevented).toBe(true);
  });

  it("a modified click on an office file's link is left to the browser's own choice", () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    renderCard();
    const notPrevented = fireEvent.click(nameLink("letter.docx"), { ctrlKey: true });
    expect(open).not.toHaveBeenCalled();
    expect(notPrevented).toBe(true);
  });
});

describe("a file's actions follow where it is in the trash", () => {
  const row = (id: string, name: string, in_trash: boolean, trash_root: boolean): LargestFile => ({
    id,
    name,
    size: 10,
    versions_bytes: 0,
    in_trash,
    trash_root,
    modified_at: "2026-10-01T00:00:00Z",
  });

  beforeEach(() => {
    officeEdit.set(false);
    window.matchMedia = ((query: string) => ({
      matches: /min-width: (\d+)px/.exec(query) !== null,
      media: query,
      onchange: null,
      addListener: () => undefined,
      removeListener: () => undefined,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
      dispatchEvent: () => false,
    })) as unknown as typeof window.matchMedia;
  });

  it("restores only a trash root, trashes only a live file, and downloads every file", () => {
    renderCard({ files: [row("nod_live", "live.bin", false, false), row("nod_root", "root.bin", true, true), row("nod_below", "below.bin", true, false)] });
    const has = (name: string) => screen.queryByRole("button", { name }) !== null || screen.queryByRole("link", { name }) !== null;
    expect(has("Download: live.bin")).toBe(true);
    expect(has("Download: root.bin")).toBe(true);
    expect(has("Download: below.bin")).toBe(true);
    expect(has("Move to trash: live.bin")).toBe(true);
    expect(has("Restore: live.bin")).toBe(false);
    expect(has("Restore: root.bin")).toBe(true);
    expect(has("Move to trash: root.bin")).toBe(false);
    expect(has("Restore: below.bin")).toBe(false);
    expect(has("Move to trash: below.bin")).toBe(false);
  });

  it("on a phone the ⋮ menu follows the same rules", async () => {
    const undo = phoneViewport();
    try {
      const menuOf = async (file: LargestFile) => {
        const { unmount } = renderCard({ files: [file] });
        fireEvent.click(screen.getByRole("row", { name: file.name }).querySelector('button[aria-haspopup="menu"]') as HTMLElement);
        const items = (await screen.findAllByRole("menuitem")).map((m) => m.textContent);
        unmount();
        return items;
      };
      expect(await menuOf(row("nod_root", "root.bin", true, true))).toEqual(["Download: root.bin", "Restore: root.bin", "Open"]);
      expect(await menuOf(row("nod_below", "below.bin", true, false))).toEqual(["Download: below.bin", "Open"]);
    } finally {
      undo();
    }
  });
});
