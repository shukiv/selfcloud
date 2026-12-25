// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Node } from "../../lib/files/types";

// Every watch the viewer starts: its path, its sink and a spy for the function that stops it.
type Watch = { path: string; sink: { image(src: string): void; redirect(src: string, done: () => void): void; none(): void }; stop: ReturnType<typeof vi.fn> };
const watches = vi.hoisted(() => [] as Watch[]);
vi.mock("../../lib/files/thumbnail", async (orig) => ({
  ...(await orig<typeof import("../../lib/files/thumbnail")>()),
  watchThumbnail: vi.fn((path: string, sink: Watch["sink"]) => {
    const stop = vi.fn();
    watches.push({ path, sink, stop });
    return stop;
  }),
}));

import ImageLightbox, { type ImageView } from "./ImageLightbox";

function image(name: string, extra: Partial<Node> = {}): Node {
  return {
    id: `n-${name}`, folder_id: "f1", parent_id: null, name, kind: "file", size: 10, mime_type: "image/jpeg",
    created_at: "2026-10-01T00:00:00Z", modified_at: "2026-10-01T00:00:00Z", role: "editor", no_download: false,
    editors_can_share: false, has_thumbnail: true, ...extra,
  };
}
const a = image("a.jpg");
const b = image("b.jpg");
const c = image("c.jpg");
const ready: ImageView = { status: "ready", link: { url: "https://content.example/x?sig=1" } };

const show = (items: Node[], index: number, view: ImageView = ready) => (
  <ImageLightbox items={items} index={index} view={view} canDownload onClose={() => {}} onIndex={() => {}} onDownload={() => {}} />
);
const placeholder = () => document.querySelector<HTMLImageElement>(".lightbox-placeholder");
const forNode = (n: Node) => watches.filter((w) => w.path.includes(n.id));
const answer = (n: Node, src: string) => act(() => forNode(n)[0]!.sink.image(src));
const level = () => screen.getByRole("button", { name: "Fit to screen" }).textContent;
// load gives an <img> its natural size and fires its load event.
function load(img: HTMLImageElement, w: number, h: number) {
  Object.defineProperty(img, "naturalWidth", { configurable: true, value: w });
  Object.defineProperty(img, "naturalHeight", { configurable: true, value: h });
  fireEvent.load(img);
}
const original = (_name: string) => document.querySelector(".lightbox-picture img:not(.lightbox-placeholder)") as HTMLImageElement;

describe("the image lightbox placeholder", () => {
  beforeEach(() => { watches.length = 0; });

  it("shows the 1024 px thumbnail before the original loads, and the original replaces it on its load", () => {
    render(show([a], 0));
    expect(watches).toHaveLength(1);
    expect(watches[0]!.path).toBe(`/api/v1/nodes/${a.id}/thumbnail?size=1024`);
    expect(placeholder()).toBeNull();
    answer(a, "blob:a");
    expect(placeholder()?.getAttribute("src")).toBe("blob:a");
    expect(placeholder()?.getAttribute("alt")).toBe("");
    expect(original("a.jpg").getAttribute("alt")).toBe("a.jpg");
    load(original("a.jpg"), 1000, 500);
    expect(placeholder()).toBeNull();
  });

  it("asks for a node with a checksum under a versioned address", () => {
    const sum = image("sum.jpg", { sha256: "abc123" });
    render(show([sum], 0));
    expect(watches[0]!.path).toBe(`/api/v1/nodes/${sum.id}/thumbnail?size=1024&v=abc123`);
  });

  it("asks for a node without a checksum with no version", () => {
    const bare = image("bare.jpg", { sha256: undefined });
    render(show([bare], 0));
    expect(watches[0]!.path).toBe(`/api/v1/nodes/${bare.id}/thumbnail?size=1024`);
    expect(watches[0]!.path).not.toContain("v=");
  });

  it("takes natural size and fit from the original, not the placeholder", () => {
    render(show([a], 0));
    const picture = document.querySelector(".lightbox-picture") as HTMLElement;
    vi.spyOn(picture, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 600, 400));
    answer(a, "blob:a");
    load(placeholder()!, 50, 50);
    expect(level()).toContain("100%");
    load(original("a.jpg"), 1000, 500);
    expect(level()).toContain("60%");
    expect(original("a.jpg").style.width).toBe("600px");
  });

  it("gives the placeholder the original's box above the counter", () => {
    render(show([a, b], 0));
    answer(a, "blob:a");
    expect(placeholder()?.style.height).toBe("calc(100% - 32px)");
    expect(placeholder()?.style.bottom).toBe("");
  });

  it("hides the original while the placeholder shows, and shows it once it has loaded", () => {
    render(show([a], 0));
    answer(a, "blob:a");
    expect(original("a.jpg").style.visibility).toBe("hidden");
    load(original("a.jpg"), 1000, 500);
    expect(original("a.jpg").style.visibility).toBe("");
  });

  it("shows no placeholder for a file with no thumbnail, an SVG, a restricted view or an error", () => {
    const none = image("none.jpg", { has_thumbnail: false });
    const svg = image("pic.svg", { mime_type: "image/svg+xml", has_thumbnail: undefined });
    for (const n of [none, svg]) {
      const { unmount } = render(show([n], 0));
      expect(watches).toHaveLength(0);
      expect(placeholder()).toBeNull();
      unmount();
    }
    for (const view of [{ status: "restricted" }, { status: "error" }] as ImageView[]) {
      const { unmount } = render(show([a], 0, view));
      expect(watches).toHaveLength(0);
      expect(placeholder()).toBeNull();
      expect(document.querySelector("img")).toBeNull();
      unmount();
    }
  });

  it("shows nothing while the thumbnail is being made, or when none answers", () => {
    render(show([a], 0));
    act(() => watches[0]!.sink.none());
    expect(placeholder()).toBeNull();
  });

  it("asks for the neighbours once the original has loaded, and shows the kept one at once on a step", () => {
    const { rerender } = render(show([a, b, c], 1));
    expect(watches).toHaveLength(1);
    load(original("b.jpg"), 1000, 500);
    expect(watches.map((w) => w.path).sort()).toEqual([a, b, c].map((n) => `/api/v1/nodes/${n.id}/thumbnail?size=1024`).sort());
    answer(c, "blob:c");
    answer(a, "blob:a");
    rerender(show([a, b, c], 2));
    expect(placeholder()?.getAttribute("src")).toBe("blob:c");
    expect(forNode(c)).toHaveLength(1);
    // a is no longer a neighbour: it is released. b, now the previous one, is kept.
    expect(forNode(a)[0]!.stop).toHaveBeenCalledOnce();
    expect(forNode(b)[0]!.stop).not.toHaveBeenCalled();
    expect(forNode(c)[0]!.stop).not.toHaveBeenCalled();
  });

  it("stops every watch when the viewer closes", () => {
    const { unmount } = render(show([a, b, c], 1));
    load(original("b.jpg"), 1000, 500);
    expect(watches).toHaveLength(3);
    unmount();
    for (const w of watches) expect(w.stop).toHaveBeenCalledOnce();
  });
});
