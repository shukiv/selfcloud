// SPDX-License-Identifier: AGPL-3.0-or-later

import { useLayoutEffect } from "react";
import { act, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import TagCover from "./TagCover";
import { watchThumbnail } from "../../lib/files/thumbnail";
import { folderCovers } from "../../lib/files/folderCover";
import { session, type Session } from "../../lib/session";
import type { Node } from "../../lib/files/types";

// The cover is asked for through watchThumbnail. The spy records whether a watch was started; the real one runs.
vi.mock("../../lib/files/thumbnail", async (orig) => {
  const real = await orig<typeof import("../../lib/files/thumbnail")>();
  return { ...real, watchThumbnail: vi.fn(real.watchThumbnail) };
});
vi.mock("../../lib/files/folderCover", async (orig) => {
  const real = await orig<typeof import("../../lib/files/folderCover")>();
  return { ...real, folderCovers: { ...real.folderCovers, get: vi.fn(real.folderCovers.get) } };
});

// The cover box has its size from the first render, a plain icon under the picture, and asks for the cover only when enabled.
describe("TagCover: a fixed box, an icon until the cover is ready", () => {
  let fetchMock: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    session.set({ user: { id: "u" } } as unknown as Session);
    fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    vi.mocked(watchThumbnail).mockClear();
    vi.mocked(folderCovers.get).mockReset();
  });

  afterEach(() => {
    session.set(null);
    vi.unstubAllGlobals();
  });

  it("shows the icon at the given size, and starts no watch while not enabled", async () => {
    await act(async () => {
      render(<TagCover nod="nod_a" kind="audio" size={40} enabled={false} />);
    });
    const box = screen.getByTestId("tag-cover");
    expect(box.getAttribute("data-cover")).toBe("no");
    expect(box.style.width).toBe("40px");
    expect(box.style.height).toBe("40px");
    expect(box.querySelector("img")).toBeNull();
    expect(box.querySelector("svg")).not.toBeNull();
    expect(watchThumbnail).not.toHaveBeenCalled();
  });

  it("starts one watch for the cover when enabled, and keeps the icon when there is none", async () => {
    fetchMock.mockResolvedValue(new Response(null, { status: 404 }));
    await act(async () => {
      render(<TagCover nod="nod_a" kind="audio" size={28} enabled />);
    });
    expect(watchThumbnail).toHaveBeenCalledTimes(1);
    expect(vi.mocked(watchThumbnail).mock.calls[0][0]).toBe("/api/v1/nodes/nod_a/thumbnail?size=256");
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(screen.getByTestId("tag-cover").querySelector("img")).toBeNull();
  });

  it("shows the picture once the cover is ready", async () => {
    vi.stubGlobal("URL", Object.assign(URL, { createObjectURL: vi.fn(() => "blob:cover"), revokeObjectURL: vi.fn() }));
    fetchMock.mockResolvedValue(new Response(new Uint8Array([0xff, 0xd8, 0xff]), { status: 200 }));
    await act(async () => {
      render(<TagCover nod="nod_a" kind="audio" size={64} enabled />);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    const box = screen.getByTestId("tag-cover");
    expect(box.getAttribute("data-cover")).toBe("yes");
    expect(box.querySelector("img")?.getAttribute("src")).toBe("blob:cover");
    expect(box.style.width).toBe("64px");
  });

  it("uses the containing folder's selected cover when the audio file has no embedded cover", async () => {
    const who = { user: { id: "cover-person", email: "cover@example.test" }, account: null, csrf: "csrf", publicLinks: false } as unknown as Session;
    act(() => session.set(who));
    const node = { id: "audio-1", folder_id: "folder-1", parent_id: "parent-1", name: "song.mp3", kind: "file", size: 1, mime_type: "audio/mpeg" } as unknown as Node;
    const cover = { id: "cover-1", folder_id: "folder-1", parent_id: "parent-1", name: "cover.jpg", kind: "file" } as unknown as Node;
    vi.mocked(folderCovers.get).mockResolvedValue({ items: [cover], complete: true, folderName: "Album" });
    vi.stubGlobal("URL", Object.assign(URL, { createObjectURL: vi.fn(() => "blob:folder-cover"), revokeObjectURL: vi.fn() }));
    fetchMock.mockResolvedValueOnce(new Response(new Uint8Array([0xff, 0xd8, 0xff]), { status: 200 }));
    await act(async () => {
      render(<TagCover nod={node.id} kind="audio" size={48} enabled={false} node={node} folderFallback />);
      await new Promise((r) => setTimeout(r, 0));
      await new Promise((r) => setTimeout(r, 0));
    });
    await waitFor(() => expect(folderCovers.get).toHaveBeenCalledWith(node));
    // The folder's cover is fetched after the list arrives, so the box shows it a few ticks later on a busy machine.
    await waitFor(() => expect(screen.getByTestId("tag-cover").getAttribute("data-cover")).toBe("yes"));
    expect(screen.getByTestId("tag-cover").querySelector("img")?.getAttribute("src")).toBe("blob:folder-cover");
  });

  // The first frame of a new node must not show the previous file's cover: a layout effect runs in the same commit as the
  // DOM, so what it reads is what the first frame shows (the effect that clears the cover runs after that).
  it("shows no previous cover on the first frame of a new node", async () => {
    vi.stubGlobal("URL", Object.assign(URL, { createObjectURL: vi.fn(() => "blob:cover"), revokeObjectURL: vi.fn() }));
    fetchMock.mockResolvedValueOnce(new Response(new Uint8Array([0xff, 0xd8, 0xff]), { status: 200 }));
    const firstFrame: string[] = [];
    function Probe() {
      useLayoutEffect(() => {
        firstFrame.push(document.querySelector('[data-testid="tag-cover"]')?.getAttribute("data-cover") ?? "missing");
      });
      return null;
    }
    const view = render(
      <>
        <TagCover nod="nod_a" kind="audio" size={64} enabled />
        <Probe />
      </>,
    );
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(screen.getByTestId("tag-cover").getAttribute("data-cover")).toBe("yes");

    fetchMock.mockReturnValueOnce(new Promise(() => undefined));
    firstFrame.length = 0;
    view.rerender(
      <>
        <TagCover nod="nod_b" kind="audio" size={64} enabled />
        <Probe />
      </>,
    );
    expect(firstFrame[0]).toBe("no");
    expect(screen.getByTestId("tag-cover").querySelector("img")).toBeNull();
  });
});

// Like Thumb, a cover asks only while its box is in view, and halts when it leaves before a picture is shown.
describe("TagCover: asks only while in view", () => {
  class Observers {
    static list: Observers[] = [];
    constructor(private cb: (entries: Array<{ isIntersecting: boolean }>) => void) {
      Observers.list.push(this);
    }
    observe() {}
    unobserve() {}
    disconnect() {}
    set(isIntersecting: boolean) {
      this.cb([{ isIntersecting }]);
    }
  }

  beforeEach(() => {
    session.set({ user: { id: "u" } } as unknown as Session);
    Observers.list = [];
    vi.stubGlobal("IntersectionObserver", Observers);
    vi.mocked(watchThumbnail).mockClear();
  });

  afterEach(() => {
    session.set(null);
    vi.unstubAllGlobals();
  });

  it("makes no request until the box intersects, and carries the file's version", async () => {
    const fetchMock = vi.fn(async () => new Response(null, { status: 202, headers: { "Retry-After": "1" } }));
    vi.stubGlobal("fetch", fetchMock);
    const node = { id: "nod_a", name: "a.mp3", mime_type: "audio/mpeg", sha256: "abc123" } as unknown as Node;
    await act(async () => {
      render(<TagCover nod="nod_a" kind="audio" size={28} enabled node={node} />);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 20));
    });
    expect(watchThumbnail).not.toHaveBeenCalled();
    expect(fetchMock).not.toHaveBeenCalled();
    await act(async () => Observers.list[0].set(true));
    expect(watchThumbnail).toHaveBeenCalledTimes(1);
    expect(vi.mocked(watchThumbnail).mock.calls[0][0]).toBe("/api/v1/nodes/nod_a/thumbnail?size=256&v=abc123");
  });

  it("stops asking when the box leaves before a picture is shown, and asks again on return", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 202, headers: { "Retry-After": "1" } })));
    const real = await vi.importActual<typeof import("../../lib/files/thumbnail")>("../../lib/files/thumbnail");
    const stops: Array<ReturnType<typeof vi.fn>> = [];
    vi.mocked(watchThumbnail).mockImplementation((...args) => {
      const spy = vi.fn(real.watchThumbnail(...args));
      stops.push(spy);
      return spy;
    });
    await act(async () => {
      render(<TagCover nod="nod_a" kind="audio" size={28} enabled />);
    });
    await act(async () => Observers.list[0].set(true));
    expect(stops).toHaveLength(1);
    await act(async () => Observers.list[0].set(false));
    expect(stops[0]).toHaveBeenCalledTimes(1);
    expect(stops).toHaveLength(1);
    await act(async () => Observers.list[0].set(true));
    expect(stops).toHaveLength(2);
    vi.mocked(watchThumbnail).mockImplementation(real.watchThumbnail);
  });
});
