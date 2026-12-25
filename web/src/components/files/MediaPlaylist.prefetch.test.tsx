// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { LinkCache, linkKey } from "../../lib/files/linkCache";
import { Pager } from "../../lib/files/pager";
import type { Node } from "../../lib/files/types";
import { ApiError } from "../../lib/apiError";
import MediaPlaylist, { SKIP_MS } from "./MediaPlaylist";

function file(name: string, extra: Partial<Node> = {}): Node {
  return {
    id: name,
    folder_id: "f",
    parent_id: "d",
    name,
    kind: "file",
    size: 1,
    mime_type: "audio/mpeg",
    etag: `e-${name}`,
    created_at: "2026-10-31T00:00:00Z",
    modified_at: "2026-10-31T00:00:00Z",
    role: "editor",
    no_download: false,
    editors_can_share: false,
    ...extra,
  };
}

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

const src = (c: HTMLElement) => c.querySelector("audio")?.getAttribute("src") ?? null;

// setup renders a playlist whose links go through a cache, as the signed-in player's do, and counts the link requests the
// server would see.
function setup(files: Node[], extra: Partial<React.ComponentProps<typeof MediaPlaylist>> = {}, before: (n: Node) => Promise<never> | undefined = () => undefined) {
  const cache = new LinkCache();
  const requests: string[] = [];
  const fetchLink = (n: Node) => {
    const refused = before(n);
    if (refused) return refused;
    const key = linkKey(n, "inline") as string;
    return cache.get(key, async () => {
      requests.push(n.id);
      return { url: `https://content.example/${n.id}`, ttl: 7200 };
    }).then((l) => l as NonNullable<typeof l>);
  };
  const prefetched: string[] = [];
  const prefetchLink = vi.fn((n: Node) => {
    prefetched.push(n.id);
    void fetchLink(n);
  });
  const view = render(
    <MediaPlaylist start={files[0]} folder={new Pager(files, null, async () => ({ items: [] }))} fetchLink={fetchLink} prefetchLink={prefetchLink} {...extra} />,
  );
  return { ...view, requests, prefetched, prefetchLink };
}

const play = async (c: HTMLElement) => {
  fireEvent.playing(c.querySelector("audio") as HTMLAudioElement);
  await flush();
};

describe("MediaPlaylist link prefetch", () => {
  beforeEach(() => {
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.resolve());
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("asks for the next entry's link once the current file plays, and advancing then asks for nothing more", async () => {
    const a = file("a.mp3");
    const b = file("b.mp3");
    const { container, requests, prefetched } = setup([a, b]);
    await flush();
    expect(prefetched).toEqual([]);
    await play(container);
    await play(container);
    expect(prefetched.filter((id) => id === "b.mp3")).toEqual(["b.mp3", "b.mp3"]);
    expect(requests).toEqual(["a.mp3", "b.mp3"]);
    fireEvent.ended(container.querySelector("audio") as HTMLAudioElement);
    await flush();
    expect(src(container)).toBe("https://content.example/b.mp3");
    expect(requests).toEqual(["a.mp3", "b.mp3"]);
  });

  it("skips an entry whose mark is not ok", async () => {
    vi.useFakeTimers();
    const a = file("a.mp3");
    const b = file("b.mp3");
    const c3 = file("c.mp3");
    // b's link is refused, which marks it restricted; the playlist moves on to c, and Next wraps round to a (repeat all).
    const refuse = (n: Node) => (n.id === "b.mp3" ? Promise.reject(new ApiError(403, "download_restricted", {}, 0)) : undefined);
    const { container, prefetched } = setup([a, b, c3], { start: b }, refuse);
    fireEvent.click(screen.getByRole("button", { name: /^Repeat/ }));
    await flush();
    await act(async () => {
      vi.advanceTimersByTime(SKIP_MS + 10);
    });
    await flush();
    expect(src(container)).toBe("https://content.example/c.mp3");
    fireEvent.click(screen.getByRole("button", { name: "Next file" }));
    await flush();
    expect(src(container)).toBe("https://content.example/a.mp3");
    prefetched.length = 0;
    await play(container);
    expect(prefetched).toEqual(["c.mp3"]);
  });

  it("does nothing at the end of a queue without repeat, and for repeat one", async () => {
    const a = file("a.mp3");
    const b = file("b.mp3");
    const { container, prefetched } = setup([a, b], { start: b });
    await flush();
    await play(container);
    expect(prefetched).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: /^Repeat/ }));
    fireEvent.click(screen.getByRole("button", { name: /^Repeat/ }));
    await play(container);
    expect(prefetched).toEqual([]);
  });

  it("under repeat all, asks for the first file after the last", async () => {
    const a = file("a.mp3");
    const b = file("b.mp3");
    const { container, prefetched } = setup([a, b], { start: b });
    await flush();
    fireEvent.click(screen.getByRole("button", { name: /^Repeat/ }));
    await play(container);
    expect(prefetched).toEqual(["a.mp3"]);
  });

  it("under shuffle asks for the very file that Next then plays", async () => {
    const files = ["a", "b", "c", "d", "e"].map((n) => file(`${n}.mp3`));
    const { container, prefetched } = setup(files, { shuffle: true });
    await flush();
    await play(container);
    expect(prefetched).toHaveLength(1);
    fireEvent.ended(container.querySelector("audio") as HTMLAudioElement);
    await flush();
    expect(src(container)).toBe(`https://content.example/${prefetched[0]}`);
  });

  it("asks for nothing when the host gives no prefetch", async () => {
    const a = file("a.mp3");
    const b = file("b.mp3");
    const fetchLink = vi.fn(async (n: Node) => ({ url: `https://content.example/${n.id}` }));
    const { container } = render(<MediaPlaylist start={a} folder={new Pager([a, b], null, async () => ({ items: [] }))} fetchLink={fetchLink} />);
    await flush();
    await play(container);
    expect(fetchLink).toHaveBeenCalledTimes(1);
  });
});
