// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Node } from "../lib/files/types";
import { ApiError } from "../lib/api";

const mocks = vi.hoisted(() => ({
  statNode: vi.fn(),
  bookBytes: vi.fn(),
  readingPosition: vi.fn(),
  saveReadingPosition: vi.fn(),
  listAnnotations: vi.fn(),
  createAnnotation: vi.fn(),
  updateAnnotation: vi.fn(),
  deleteAnnotation: vi.fn(),
}));
vi.mock("../lib/api", () => ({ ApiError: class ApiError extends Error { constructor(public status: number, public code: string) { super(code); } } }));
vi.mock("../lib/files/api", () => ({ statNode: mocks.statNode }));
vi.mock("../lib/files/reader", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../lib/files/reader")>();
  return { ...actual, bookBytes: mocks.bookBytes, readingPosition: mocks.readingPosition, saveReadingPosition: mocks.saveReadingPosition,
    listAnnotations: mocks.listAnnotations, createAnnotation: mocks.createAnnotation, updateAnnotation: mocks.updateAnnotation, deleteAnnotation: mocks.deleteAnnotation };
});

import ReaderPage from "./ReaderPage";
import { readerOrigin } from "../lib/files/reader";

const node = { id: "nod_book", name: "Book.epub", kind: "file", size: 5, mime_type: "application/epub+zip" } as Node;
function renderReader() {
  const router = createMemoryRouter([{ path: "/read/:nod", element: <ReaderPage /> }], { initialEntries: ["/read/nod_book"] });
  return render(<RouterProvider router={router} />);
}
function message(frame: HTMLIFrameElement, data: unknown, origin = "https://content.example", source: MessageEventSource | null = frame.contentWindow) {
  window.dispatchEvent(new MessageEvent("message", { data, origin, source }));
}

beforeEach(() => {
  vi.clearAllMocks();
  readerOrigin.set("https://content.example");
  mocks.statNode.mockResolvedValue(node);
  mocks.bookBytes.mockResolvedValue(new Uint8Array([1, 2, 3]).buffer);
  mocks.readingPosition.mockResolvedValue({ locator: "saved-cfi", fraction: 0.5 });
  mocks.saveReadingPosition.mockResolvedValue("saved");
  mocks.listAnnotations.mockResolvedValue([]);
  mocks.createAnnotation.mockImplementation(async (_nod: string, input: Record<string, unknown>) => ({
    id: `ann_${"a".repeat(26)}`, locator: input.locator, color: input.color, quote: input.quote, note: input.note,
    created_at: "2026-12-16T00:00:00Z", updated_at: "2026-12-16T00:00:00Z",
  }));
  mocks.updateAnnotation.mockImplementation(async (_nod: string, _id: string, changes: Record<string, unknown>) => ({
    id: `ann_${"a".repeat(26)}`, locator: "cfi", color: changes.color ?? "green", quote: "Selected words", note: changes.note ?? "",
    created_at: "2026-12-16T00:00:00Z", updated_at: "2026-12-16T00:00:00Z",
  }));
  mocks.deleteAnnotation.mockResolvedValue(undefined);
});
afterEach(() => { vi.unstubAllGlobals(); });

describe("ReaderPage messages and opening", () => {
  it("waits for ready and opens with the stored locator only from its trusted frame", async () => {
    renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    const post = vi.spyOn(frame.contentWindow!, "postMessage");
    await waitFor(() => expect(frame.src).toContain("https://content.example/reader/frame.html"));
    expect(post).not.toHaveBeenCalled();
    message(frame, { type: "ready" }, "https://evil.example", frame.contentWindow);
    message(frame, { type: "ready" }, "https://content.example", window);
    expect(post).not.toHaveBeenCalled();
    await act(async () => { message(frame, { type: "ready" }); await Promise.resolve(); await Promise.resolve(); });
    await waitFor(() => expect(post).toHaveBeenCalledOnce());
    const [payload, target, transfer] = post.mock.calls[0] as unknown as [Record<string, unknown>, string, Transferable[]];
    expect(target).toBe("https://content.example");
    expect(payload).toMatchObject({ type: "open", name: "Book.epub", locator: "saved-cfi" });
    expect(payload.file).toBeInstanceOf(ArrayBuffer);
    expect(transfer).toHaveLength(1);
    expect(mocks.bookBytes).toHaveBeenCalledWith("nod_book");
    expect(mocks.readingPosition).toHaveBeenCalledWith("nod_book");
  });

  it("loads the frame without a query string", async () => {
    renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    expect(frame.getAttribute("src")).toBe("https://content.example/reader/frame.html");
    expect(new URL(frame.src).search).toBe("");
  });

  it("ignores invalid relocate and link messages", async () => {
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    await waitFor(() => expect(frame.isConnected).toBe(true));
    message(frame, { type: "relocate", locator: "valid", fraction: 2, tocLabel: "x" });
    message(frame, { type: "relocate", locator: "x".repeat(5000), fraction: 0.2, tocLabel: "x" });
    message(frame, { type: "link", href: "javascript:alert(1)" });
    expect(open).not.toHaveBeenCalled();
    expect(screen.getByLabelText("Reading progress").textContent).toBe("0%");
  });

  it("ignores malformed annotation messages and creates from a valid selection", async () => {
    renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    const post = vi.spyOn(frame.contentWindow!, "postMessage");
    await act(async () => { message(frame, { type: "opened", title: "Book", dir: "ltr", toc: [] }); await Promise.resolve(); });
    await waitFor(() => expect(mocks.listAnnotations).toHaveBeenCalledWith("nod_book"));
    message(frame, { type: "selection", locator: "x".repeat(1025), quote: "invalid", rect: { x: 1, y: 2, width: 3, height: 4 } });
    message(frame, { type: "selection", locator: "chapter-cfi", quote: "A sentence", rect: { x: 20, y: 30, width: 70, height: 12 }, extra: true });
    expect(screen.queryByRole("toolbar")).toBeNull();
    message(frame, { type: "selection", locator: "chapter-cfi", quote: "line one\nline two", rect: { x: 20, y: 30, width: 70, height: 12 } });
    expect(await screen.findByRole("toolbar")).toBeTruthy();
    fireEvent.click(screen.getByLabelText("Green highlight"));
    await waitFor(() => expect(mocks.createAnnotation).toHaveBeenCalledWith("nod_book", { locator: "chapter-cfi", quote: "line one\nline two", color: "green", note: "" }));
    expect(post.mock.calls.some(([data]) => (data as { type?: string }).type === "annotation-add")).toBe(true);
    expect(post.mock.calls.some(([data]) => (data as { type?: string }).type === "clear-selection")).toBe(true);
  });

  it("patches on tap, deletes, and restores with Undo", async () => {
    const row = { id: `ann_${"a".repeat(26)}`, locator: "cfi", color: "yellow", quote: "Selected words", note: "note", created_at: "2026-12-16T00:00:00Z", updated_at: "2026-12-16T00:00:00Z" };
    mocks.listAnnotations.mockResolvedValue([row]);
    mocks.updateAnnotation.mockResolvedValue({ ...row, color: "pink" });
    renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    const post = vi.spyOn(frame.contentWindow!, "postMessage");
    await act(async () => { message(frame, { type: "opened", title: "Book", dir: "ltr", toc: [] }); await Promise.resolve(); });
    await waitFor(() => expect(mocks.listAnnotations).toHaveBeenCalled());
    message(frame, { type: "annotation-tap", id: row.id, rect: { x: 10, y: 20, width: 40, height: 10 } });
    fireEvent.click(await screen.findByLabelText("Pink highlight"));
    await waitFor(() => expect(mocks.updateAnnotation).toHaveBeenCalledWith("nod_book", row.id, { color: "pink" }));
    expect(post.mock.calls.some(([data]) => (data as { type?: string }).type === "annotation-add")).toBe(true);
    message(frame, { type: "annotation-tap", id: row.id });
    fireEvent.click(await screen.findByLabelText("Delete highlight"));
    await waitFor(() => expect(mocks.deleteAnnotation).toHaveBeenCalledWith("nod_book", row.id));
    expect(post.mock.calls.some(([data]) => (data as { type?: string }).type === "annotation-remove")).toBe(true);
    fireEvent.click(await screen.findByRole("button", { name: "Undo" }));
    await waitFor(() => expect(mocks.createAnnotation).toHaveBeenCalledWith("nod_book", { locator: row.locator, color: "pink", quote: row.quote, note: row.note }));
  });

  it("hides annotation controls for CBZ books", async () => {
    mocks.statNode.mockResolvedValue({ ...node, name: "Comics.CBZ" });
    renderReader();
    const frame = await screen.findByTitle("Comics.CBZ") as HTMLIFrameElement;
    expect(screen.queryByLabelText("Notes")).toBeNull();
    message(frame, { type: "selection", locator: "cfi", quote: "words", rect: { x: 1, y: 2, width: 3, height: 4 } });
    expect(screen.queryByRole("toolbar")).toBeNull();
  });

  it("orders drawer entries by annotations-info and opens a note editor", async () => {
    const rows = ["a", "b"].map((letter) => ({ id: `ann_${letter.repeat(26)}`, locator: `${letter}-cfi`, color: "yellow", quote: `${letter} quote`, note: "", created_at: "2026-12-16T00:00:00Z", updated_at: "2026-12-16T00:00:00Z" }));
    mocks.listAnnotations.mockResolvedValue(rows);
    renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    await act(async () => { message(frame, { type: "opened", title: "Book", dir: "ltr", toc: [] }); await Promise.resolve(); });
    await waitFor(() => expect(mocks.listAnnotations).toHaveBeenCalled());
    message(frame, { type: "annotations-info", items: [{ id: rows[1].id, found: true, label: "First chapter" }, { id: rows[0].id, found: false, label: "" }] });
    fireEvent.click(screen.getByLabelText("Notes"));
    const first = screen.getByText("First chapter");
    const second = screen.getByText("Not found in this version");
    expect(first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    fireEvent.click(screen.getAllByLabelText("Edit note")[0]);
    expect(await screen.findByRole("textbox")).toBeTruthy();
  });

  it("saves after the quiet period and on pagehide, and opens only web links", async () => {
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    message(frame, { type: "link", href: "javascript:alert(1)" });
    message(frame, { type: "link", href: "https://example.test/read" });
    expect(open).toHaveBeenCalledWith("https://example.test/read", "_blank", "noopener,noreferrer");
    message(frame, { type: "relocate", locator: "chapter-cfi", fraction: 0.42, tocLabel: "T".repeat(512) });
    await waitFor(() => expect(mocks.saveReadingPosition).toHaveBeenCalledWith("nod_book", "chapter-cfi", 0.42, false), { timeout: 4000 });
    window.dispatchEvent(new Event("pagehide"));
    expect(mocks.saveReadingPosition).toHaveBeenCalledWith("nod_book", "chapter-cfi", 0.42, true);
  });

  it("flushes a pending position save with keepalive when it unmounts", async () => {
    const mounted = renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    await act(async () => {
      message(frame, { type: "relocate", locator: "pending-cfi", fraction: 0.61, tocLabel: "Chapter" });
    });
    mounted.unmount();
    expect(mocks.saveReadingPosition).toHaveBeenCalledWith("nod_book", "pending-cfi", 0.61, true);
  });

  it("stops saving and shows one quiet notice when the book is gone", async () => {
    mocks.saveReadingPosition.mockResolvedValueOnce("gone");
    const mounted = renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    await act(async () => { message(frame, { type: "relocate", locator: "gone-cfi", fraction: 0.2, tocLabel: "Chapter" }); });
    expect(await screen.findByText("This book is no longer available, so your place is not saved.", {}, { timeout: 4000 })).toBeTruthy();
    expect(mocks.saveReadingPosition).toHaveBeenCalledTimes(1);
    await act(async () => { message(frame, { type: "relocate", locator: "later-cfi", fraction: 0.3, tocLabel: "Next chapter" }); });
    mounted.unmount();
    expect(mocks.saveReadingPosition).toHaveBeenCalledTimes(1);
  });

  it("ignores a gone save result from the previous book after changing routes", async () => {
    const bookA = { ...node, id: "nod_a", name: "Book A.epub" };
    const bookB = { ...node, id: "nod_b", name: "Book B.epub" };
    mocks.statNode.mockImplementation(async (id: string) => id === "nod_a" ? bookA : bookB);
    let resolveSaveA!: (result: "saved" | "gone" | "failed") => void;
    const pendingSaveA = new Promise<"saved" | "gone" | "failed">((resolve) => { resolveSaveA = resolve; });
    mocks.saveReadingPosition.mockImplementation((id: string) => id === "nod_a" ? pendingSaveA : Promise.resolve("saved"));
    const router = createMemoryRouter([{ path: "/read/:nod", element: <ReaderPage /> }], { initialEntries: ["/read/nod_a"] });
    render(<RouterProvider router={router} />);
    const frameA = await screen.findByTitle("Book A.epub") as HTMLIFrameElement;
    await act(async () => { message(frameA, { type: "relocate", locator: "a-cfi", fraction: 0.2, tocLabel: "A" }); });

    await act(async () => { await router.navigate("/read/nod_b"); });
    const frameB = await screen.findByTitle("Book B.epub") as HTMLIFrameElement;
    expect(mocks.saveReadingPosition).toHaveBeenCalledWith("nod_a", "a-cfi", 0.2, true);
    await act(async () => { resolveSaveA("gone"); await pendingSaveA; });
    expect(screen.queryByText("This book is no longer available, so your place is not saved.")).toBeNull();

    await act(async () => { message(frameB, { type: "relocate", locator: "b-cfi", fraction: 0.4, tocLabel: "B" }); });
    await waitFor(() => expect(mocks.saveReadingPosition).toHaveBeenCalledWith("nod_b", "b-cfi", 0.4, false), { timeout: 4000 });
    expect(screen.queryByText("This book is no longer available, so your place is not saved.")).toBeNull();
  });

  it("handles download restriction, not found, and oversize files", async () => {
    mocks.bookBytes.mockRejectedValueOnce(new ApiError(403, "download_restricted", {}, 0));
    const restricted = renderReader();
    expect(await screen.findByText("Downloads are off for this file, so the reader cannot open it.")).toBeTruthy();
    restricted.unmount();

    vi.clearAllMocks();
    mocks.statNode.mockRejectedValueOnce(new ApiError(404, "not_found", {}, 0));
    const notFound = renderReader();
    expect(await screen.findByText("This file was not found.")).toBeTruthy();
    notFound.unmount();

    vi.clearAllMocks();
    mocks.statNode.mockResolvedValueOnce({ ...node, size: 200 * 1024 * 1024 + 1 });
    const oversized = renderReader();
    expect(await screen.findByText("This file is too large to open in the reader.")).toBeTruthy();
    expect(screen.getByText("Download")).toBeTruthy();
    oversized.unmount();
  });
});
