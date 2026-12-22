// SPDX-License-Identifier: AGPL-3.0-or-later

// The Offline place (off3b): the person's copies kept on this device, by state, with the actions a kept copy allows.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { App } from "antd";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setLang } from "../lib/i18n";
import { copies, progress } from "../lib/offline/lifecycle";
import type { Copy } from "../lib/offline/store";
import { formatBytes } from "../lib/files/format";
import KeptPage from "./KeptPage";

const mocks = vi.hoisted(() => ({
  who: { userId: "usr_a", accountId: "acc_a", maxDays: 30, epoch: "one" } as unknown,
  checkAndResume: vi.fn(async () => undefined),
  enqueue: vi.fn(async () => undefined),
  remove: vi.fn(async () => undefined),
  removeAll: vi.fn(async () => undefined),
}));

vi.mock("../lib/offline/lifecycle", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../lib/offline/lifecycle")>();
  return { ...actual, current: () => mocks.who };
});
vi.mock("../lib/offline/download", () => ({
  checkAndResume: mocks.checkAndResume,
  enqueue: mocks.enqueue,
  remove: mocks.remove,
  removeAll: mocks.removeAll,
}));

function copy(over: Partial<Copy> = {}): Copy {
  const now = Date.now();
  return {
    id: "nod_a", name: "file.ogg", mime: "audio/ogg", etag: '"1"', size: 2048,
    keptAt: now, checkedAt: now, chunks: 1, complete: true, outOfDate: false,
    accountId: "acc_a", userId: "usr_a", ...over,
  };
}

function setRows(rows: Copy[]) {
  copies.set(new Map(rows.map((row) => [row.id, row])));
}

function renderPage() {
  return render(<App><KeptPage /></App>);
}

const region = () => screen.getByRole("region", { name: "Offline" });

function row(name: string): HTMLElement {
  const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return within(region()).getByRole("row", { name: new RegExp(escaped) });
}

function storage(value: unknown) {
  Object.defineProperty(navigator, "storage", { configurable: true, value });
}

beforeEach(async () => {
  await setLang("en");
  mocks.who = { userId: "usr_a", accountId: "acc_a", maxDays: 30, epoch: "one" };
  mocks.checkAndResume.mockClear();
  mocks.enqueue.mockClear();
  mocks.remove.mockClear();
  mocks.removeAll.mockClear();
  copies.set(new Map());
  progress.set(null);
});

afterEach(() => {
  copies.set(new Map());
  progress.set(null);
  Reflect.deleteProperty(navigator, "storage");
  vi.restoreAllMocks();
});

describe("the Offline place", () => {
  it("lists each copy with its state and only the actions that state allows", async () => {
    setRows([
      copy({ id: "nod_audio", name: "A tone.ogg", mime: "audio/ogg" }),
      copy({ id: "nod_pdf", name: "B page.pdf", mime: "application/pdf" }),
      copy({ id: "nod_epub", name: "C book.epub", mime: "application/epub+zip" }),
      copy({ id: "nod_down", name: "D down.ogg", complete: false, chunks: 1 }),
      copy({ id: "nod_wait", name: "E wait.ogg", complete: false, chunks: 0 }),
      copy({ id: "nod_old", name: "F old.ogg", outOfDate: true }),
      copy({ id: "nod_miss", name: "G gone.ogg", complete: false, missing: true, chunks: 0 }),
    ]);
    progress.set({ id: "nod_down", name: "D down.ogg", percent: 40 });
    renderPage();

    expect(within(row("A tone.ogg")).getByText("Ready")).toBeTruthy();
    expect(within(row("A tone.ogg")).getByRole("button", { name: "Play" })).toBeTruthy();

    expect(within(row("B page.pdf")).getByText("Ready")).toBeTruthy();
    const pdf = within(row("B page.pdf")).getByRole("link", { name: "Open" });
    expect(pdf.getAttribute("href")).toBe("/offline/nod_pdf");
    expect(pdf.getAttribute("target")).toBe("_blank");
    expect(pdf.getAttribute("rel")).toBe("noopener noreferrer");

    expect(within(row("C book.epub")).getByText("Ready")).toBeTruthy();
    const epub = within(row("C book.epub")).getByRole("link", { name: "Open" });
    expect(epub.getAttribute("href")).toBe("/read/nod_epub");
    expect(epub.getAttribute("target")).toBeNull();

    expect(within(row("D down.ogg")).getByText("40%")).toBeTruthy();
    expect(within(row("D down.ogg")).queryByRole("button", { name: "Play" })).toBeNull();

    expect(within(row("E wait.ogg")).getByText("Waiting to download")).toBeTruthy();
    expect(within(row("F old.ogg")).getByText("Out of date: open it online to update it")).toBeTruthy();
    expect(within(row("G gone.ogg")).getByText("Removed by the browser")).toBeTruthy();
    expect((within(row("G gone.ogg")).getByRole("button", { name: "Download again" }) as HTMLButtonElement).disabled).toBe(false);

    for (const name of ["A tone.ogg", "B page.pdf", "C book.epub", "D down.ogg", "E wait.ogg", "F old.ogg", "G gone.ogg"]) {
      expect(within(row(name)).getByRole("button", { name: "Remove offline copy" })).toBeTruthy();
    }
  });

  it("sorts the rows by name and draws a name as text, never as markup", () => {
    const name = "<b>x</b>";
    setRows([copy({ id: "nod_b", name: "Z last.ogg" }), copy({ id: "nod_a", name }), copy({ id: "nod_c", name: "A first.ogg" })]);
    renderPage();
    const names = within(region()).getAllByRole("row").slice(1).map((r) => r.textContent ?? "");
    expect(names[0]).toContain(name);
    expect(names[1]).toContain("A first.ogg");
    expect(names[2]).toContain("Z last.ogg");
    expect(row(name).querySelector("b")).toBeNull();
  });

  it("keeps the table frame with the empty title and description inside it", () => {
    renderPage();
    expect(within(region()).getByRole("table")).toBeTruthy();
    expect(within(region()).getByText("No files kept offline")).toBeTruthy();
    expect(within(region()).getByText("Keep a song, a video, a PDF or a book offline to play or open it without a connection.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Remove all" })).toBeNull();
  });

  it("shows the space the estimate gives, and the note only when the browser does not persist the files", async () => {
    storage({ estimate: async () => ({ usage: 1024, quota: 5 * 1024 }), persisted: async () => false });
    renderPage();
    expect(await screen.findByText(`${formatBytes(1024, "en")} used · ${formatBytes(4 * 1024, "en")} available on this device`)).toBeTruthy();
    expect(await screen.findByText("The browser may remove these files when space runs low.")).toBeTruthy();
  });

  it("draws no space line without an estimate, and no note when the browser persists the files", async () => {
    storage({ estimate: async () => ({}), persisted: async () => true });
    renderPage();
    await waitFor(() => expect(screen.queryByText(/available on this device/)).toBeNull());
    expect(screen.queryByText("The browser may remove these files when space runs low.")).toBeNull();
  });

  it("plays audio and video in one player under the table, replacing it at each Play", () => {
    setRows([
      copy({ id: "nod_one", name: "one.ogg" }),
      copy({ id: "nod_two", name: "two.ogg" }),
      copy({ id: "nod_clip", name: "clip.mp4", mime: "video/mp4" }),
    ]);
    renderPage();
    fireEvent.click(within(row("one.ogg")).getByRole("button", { name: "Play" }));
    expect(document.querySelectorAll("audio")).toHaveLength(1);
    expect(document.querySelector("audio")?.getAttribute("src")).toBe("/offline/nod_one");
    fireEvent.click(within(row("two.ogg")).getByRole("button", { name: "Play" }));
    expect(document.querySelectorAll("audio")).toHaveLength(1);
    expect(document.querySelector("audio")?.getAttribute("src")).toBe("/offline/nod_two");
    fireEvent.click(within(row("clip.mp4")).getByRole("button", { name: "Play" }));
    expect(document.querySelectorAll("audio")).toHaveLength(0);
    expect(document.querySelectorAll("video")).toHaveLength(1);
    expect(document.querySelector("video")?.getAttribute("src")).toBe("/offline/nod_clip");
  });

  it("offers no path action for an id that is not safe to put in a path", () => {
    setRows([copy({ id: "nod/audio", name: "slash.ogg" }), copy({ id: "NOD_AUDIO", name: "upper.ogg" })]);
    renderPage();
    expect(within(row("slash.ogg")).queryByRole("button", { name: "Play" })).toBeNull();
    expect(within(row("upper.ogg")).queryByRole("button", { name: "Play" })).toBeNull();
    expect(within(row("slash.ogg")).getByRole("button", { name: "Remove offline copy" })).toBeTruthy();
  });

  it("asks again for a copy the browser removed, and disables that action without a current person", () => {
    const missing = copy({ id: "nod_miss", name: "gone.ogg", complete: false, missing: true, chunks: 0 });
    setRows([missing]);
    renderPage();
    fireEvent.click(within(row("gone.ogg")).getByRole("button", { name: "Download again" }));
    expect(mocks.enqueue).toHaveBeenCalledWith(mocks.who, missing, missing);
  });

  it("disables Download again when there is no current person", () => {
    mocks.who = undefined;
    setRows([copy({ id: "nod_miss", name: "gone.ogg", complete: false, missing: true, chunks: 0 })]);
    renderPage();
    expect((within(row("gone.ogg")).getByRole("button", { name: "Download again" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("removes one copy at once, without a question", () => {
    setRows([copy({ id: "nod_a", name: "tone.ogg" })]);
    renderPage();
    fireEvent.click(within(row("tone.ogg")).getByRole("button", { name: "Remove offline copy" }));
    expect(mocks.remove).toHaveBeenCalledWith("nod_a");
  });

  it("asks the singular question for one copy", async () => {
    setRows([copy({ id: "nod_a", name: "one.ogg" })]);
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Remove all" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.querySelector(".ant-modal-confirm-title")?.textContent).toBe("Remove the offline copy from this device? The file itself is not deleted.");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
  });

  it("asks the Russian few question for two copies", async () => {
    await setLang("ru");
    setRows([copy({ id: "nod_a", name: "one.ogg" }), copy({ id: "nod_b", name: "two.ogg" })]);
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Удалить все" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.querySelector(".ant-modal-confirm-title")?.textContent).toBe("Удалить офлайн-копии с этого устройства (2)? Сами файлы не удаляются.");
    fireEvent.click(within(dialog).getByRole("button", { name: "Отмена" }));
  });

  it("removes all after the question", async () => {
    setRows([copy({ id: "nod_a", name: "one.ogg" }), copy({ id: "nod_b", name: "two.ogg" })]);
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Remove all" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.querySelector(".ant-modal-confirm-title")?.textContent).toBe("Remove the 2 offline copies from this device? The files themselves are not deleted.");
    fireEvent.click(within(dialog).getByRole("button", { name: "Remove all" }));
    await waitFor(() => expect(mocks.removeAll).toHaveBeenCalledTimes(1));
  });

  it("removes nothing on Cancel", async () => {
    setRows([copy({ id: "nod_a", name: "one.ogg" }), copy({ id: "nod_b", name: "two.ogg" })]);
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Remove all" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(mocks.removeAll).not.toHaveBeenCalled();
  });

  it("re-checks the kept nodes once when it opens online, and not on another render", async () => {
    const { rerender } = renderPage();
    await waitFor(() => expect(mocks.checkAndResume).toHaveBeenCalledTimes(1));
    expect(mocks.checkAndResume).toHaveBeenCalledWith(mocks.who);
    rerender(<App><KeptPage /></App>);
    expect(mocks.checkAndResume).toHaveBeenCalledTimes(1);
  });

  it("does not re-check the kept nodes when it opens offline", async () => {
    vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
    renderPage();
    expect(region()).toBeTruthy();
    expect(mocks.checkAndResume).not.toHaveBeenCalled();
  });
});
