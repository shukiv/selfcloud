// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, render, screen, waitFor } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Node } from "../lib/files/types";
import { ApiError } from "../lib/api";

const mocks = vi.hoisted(() => ({ api: vi.fn(), statNode: vi.fn(), contentPath: vi.fn(() => "/content") }));
vi.mock("../lib/api", () => ({ api: mocks.api, ApiError: class ApiError extends Error { constructor(public status: number, public code: string) { super(code); } } }));
vi.mock("../lib/files/api", () => ({ statNode: mocks.statNode, contentPath: mocks.contentPath }));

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
  mocks.api.mockResolvedValue({ locator: "saved-cfi" });
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(new Uint8Array([1, 2, 3]), { status: 200 })));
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
    expect(mocks.contentPath).toHaveBeenCalledWith("nod_book");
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

  it("saves after the quiet period and on pagehide, and opens only web links", async () => {
    const fetcher = vi.fn().mockResolvedValue(new Response(new Uint8Array([1, 2, 3]), { status: 200 }));
    vi.stubGlobal("fetch", fetcher);
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    message(frame, { type: "link", href: "javascript:alert(1)" });
    message(frame, { type: "link", href: "https://example.test/read" });
    expect(open).toHaveBeenCalledWith("https://example.test/read", "_blank", "noopener,noreferrer");
    message(frame, { type: "relocate", locator: "chapter-cfi", fraction: 0.42, tocLabel: "T".repeat(512) });
    await waitFor(() => expect(fetcher.mock.calls.some(([url]) => String(url).includes("reading-position"))).toBe(true), { timeout: 4000 });
    const saveCall = fetcher.mock.calls.find(([url]) => String(url).includes("reading-position"));
    expect(saveCall?.[1]).toMatchObject({ method: "PUT", keepalive: false });
    expect(JSON.parse(String(saveCall?.[1]?.body))).toEqual({ locator: "chapter-cfi", fraction: 0.42 });
    window.dispatchEvent(new Event("pagehide"));
    expect(fetcher.mock.calls.some(([url, options]) => String(url).includes("reading-position") && options?.keepalive === true)).toBe(true);
  });

  it("flushes a pending position save with keepalive when it unmounts", async () => {
    const fetcher = vi.fn().mockResolvedValue(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetcher);
    const mounted = renderReader();
    const frame = await screen.findByTitle("Book.epub") as HTMLIFrameElement;
    await act(async () => {
      message(frame, { type: "relocate", locator: "pending-cfi", fraction: 0.61, tocLabel: "Chapter" });
    });
    mounted.unmount();
    const saveCall = fetcher.mock.calls.find(([url]) => String(url).includes("reading-position"));
    expect(saveCall?.[1]).toMatchObject({ method: "PUT", keepalive: true });
    expect(JSON.parse(String(saveCall?.[1]?.body))).toEqual({ locator: "pending-cfi", fraction: 0.61 });
  });

  it("handles download restriction, not found, and oversize files", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: { code: "download_restricted" } }), { status: 403 })));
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
