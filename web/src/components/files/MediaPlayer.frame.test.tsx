// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { browserDecoderEnabled } from "../../lib/files/browserDecoder";
import { resetDecoderProbe } from "../../lib/files/decoderFrame";
import { MAX_RENEWALS } from "../../lib/files/media";
import { PHONE_QUERY } from "../../lib/files/phone";
import { loadMedia } from "../../lib/media/i18n";
import MediaPlayer, { type Link, type MediaFailure } from "./MediaPlayer";

// The decoder frame (decision 269) in the player. The frame itself is the real openDecoderFrame: its handshake is answered
// here as the frame page would answer it, and its port is a fake one that keeps what the player sends.

class FakePort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  sent: unknown[] = [];
  closed = false;
  start() {}
  postMessage(message: unknown) { this.sent.push(message); }
  close() { this.closed = true; }
  message(data: unknown) { this.onmessage?.({ data } as MessageEvent); }
}

class FakeChannel {
  static all: FakeChannel[] = [];
  port1 = new FakePort();
  port2 = new FakePort();
  constructor() { FakeChannel.all.push(this); }
}

const LINK = `${location.origin}/api/v1/links/first`;
const FRESH = `${location.origin}/api/v1/links/fresh`;

// frameIn waits for the player's frame that has not answered yet.
async function frameIn(container: HTMLElement): Promise<HTMLIFrameElement> {
  let found: HTMLIFrameElement | null = null;
  await waitFor(() => {
    found = [...container.querySelectorAll<HTMLIFrameElement>("iframe")].find((f) => !f.dataset.answered) ?? null;
    expect(found).not.toBeNull();
  });
  return found!;
}

// answer sends the frame page's ready, as the opaque frame would, and gives the port the player then talks on.
async function answer(iframe: HTMLIFrameElement): Promise<FakePort> {
  iframe.dataset.answered = "1";
  await act(async () => {
    window.dispatchEvent(new MessageEvent("message", { data: { type: "ready", v: 1 }, origin: "null", source: iframe.contentWindow }));
  });
  return FakeChannel.all[FakeChannel.all.length - 1].port1;
}

// say delivers a message from the frame to the player.
async function say(port: FakePort, data: unknown) {
  await act(async () => port.message(data));
}

// fail gives the element the MediaError the browser would report, and fires the error event.
function fail(el: HTMLMediaElement, code: number) {
  Object.defineProperty(el, "error", { value: { code }, configurable: true });
  fireEvent.error(el);
}

function serve(status: number) {
  const f = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) => new Response(null, { status }));
  vi.stubGlobal("fetch", f);
  return f;
}

// phone makes the window phone width, as the phone layout reads it.
function phone() {
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: query === PHONE_QUERY, media: query, addEventListener() {}, removeEventListener() {} }));
}

let glContext: object | null = { getExtension: () => null };

describe("MediaPlayer in the decoder frame", () => {
  beforeAll(async () => {
    await loadMedia("en");
  });
  beforeEach(() => {
    vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.resolve());
    // What decoderSupported asks of the browser; WebAssembly with SIMD is Node's own.
    vi.stubGlobal("AudioWorkletNode", class {});
    vi.stubGlobal("Worker", class {});
    vi.stubGlobal("MessageChannel", FakeChannel);
    // ... and a WebGL context, which the frame's player needs.
    glContext = { getExtension: () => null };
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation((() => glContext) as never);
    resetDecoderProbe();
    FakeChannel.all = [];
    browserDecoderEnabled.set(true);
    window.sessionStorage.clear();
  });
  afterEach(() => {
    browserDecoderEnabled.set(false);
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    window.sessionStorage.clear();
  });

  const mintOf = (url = FRESH) => vi.fn(async (): Promise<Link> => ({ url }));

  it("takes a type the browser cannot play straight to the frame, which loads the link", async () => {
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK }} mint={mintOf()} onFail={onFail} />);
    const iframe = await frameIn(container);
    expect(container.querySelector("video")).toBeNull();
    expect(iframe.getAttribute("sandbox")).toBe("allow-scripts");
    expect(iframe.getAttribute("allow")).toBe("autoplay");
    const port = await answer(iframe);
    expect(port.sent[0]).toEqual({ type: "load", url: LINK, seekMs: 0 });
    expect(onFail).not.toHaveBeenCalled();
  });

  it("makes no frame while the server does not offer the decoder, and says the format cannot play", async () => {
    browserDecoderEnabled.set(false);
    serve(206);
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK, at: 50_000, ttl: 7200 }} mint={mintOf()} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    expect(el).not.toBeNull();
    fail(el, 4);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" }));
    expect(container.querySelector("iframe")).toBeNull();
    expect(FakeChannel.all).toHaveLength(0);
  });

  it("makes no frame in a browser that cannot run the decoder, and says the format cannot play", async () => {
    vi.stubGlobal("AudioWorkletNode", undefined);
    serve(206);
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK, at: 50_000, ttl: 7200 }} mint={mintOf()} onFail={onFail} />);
    fail(container.querySelector("video") as HTMLVideoElement, 4);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" }));
    expect(container.querySelector("iframe")).toBeNull();
  });

  it("makes no frame in a browser without WebGL: an AVI stays in the element and says the format cannot play", async () => {
    glContext = null;
    resetDecoderProbe();
    serve(206);
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK, at: 50_000, ttl: 7200 }} mint={mintOf()} onFail={onFail} />);
    expect(container.querySelector("iframe.decoder-frame")).toBeNull();
    const el = container.querySelector("video") as HTMLVideoElement;
    expect(el).not.toBeNull();
    fail(el, 4);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" }));
    expect(container.querySelector("iframe.decoder-frame")).toBeNull();
    expect(FakeChannel.all).toHaveLength(0);
  });

  it("switches to the frame when the element's own try fails as a format", async () => {
    serve(206);
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="a.mkv" mimeType="video/x-matroska" link={{ url: LINK, at: 50_000, ttl: 7200 }} mint={mintOf()} onFail={onFail} />);
    fail(container.querySelector("video") as HTMLVideoElement, 4);
    const port = await answer(await frameIn(container));
    expect(container.querySelector("video")).toBeNull();
    expect(port.sent[0]).toEqual({ type: "load", url: LINK, seekMs: 0 });
    expect(onFail).not.toHaveBeenCalled();
  });

  // The vendored build has no ASF demuxer: those files keep the message even after the element's try fails.
  it.each(["video/x-ms-wmv", "video/x-ms-asf"])("never sends %s to the frame, after the element's try either", async (type) => {
    serve(206);
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="a.wmv" mimeType={type} link={{ url: LINK, at: 50_000, ttl: 7200 }} mint={mintOf()} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    expect(el).not.toBeNull();
    fail(el, 4);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" }));
    expect(container.querySelector("iframe")).toBeNull();
    expect(FakeChannel.all).toHaveLength(0);
  });

  it("says the format cannot play when the frame fails, and removes the frame", async () => {
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK }} mint={mintOf()} onFail={onFail} />);
    const iframe = await frameIn(container);
    const port = await answer(iframe);
    await say(port, { type: "error", code: "decode" });
    expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" });
    expect(iframe.isConnected).toBe(false);
  });

  // A decoder the build does not have is reported at once (code unsupported): the player says so then, not after the
  // frame's wait for its first load.
  it("says the format cannot play as soon as the frame reports a decoder it lacks, before any wait runs out", async () => {
    vi.useFakeTimers();
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="a.mpg" mimeType="video/mpeg" link={{ url: LINK }} mint={mintOf()} onFail={onFail} />);
    const iframe = container.querySelector("iframe");
    expect(iframe).not.toBeNull();
    const port = await answer(iframe!);
    expect(port.sent[0]).toEqual({ type: "load", url: LINK, seekMs: 0 });
    await say(port, { type: "error", code: "unsupported" });
    expect(onFail).toHaveBeenCalledTimes(1);
    expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" });
    expect(iframe!.isConnected).toBe(false);
    // The frame's own waits were dropped with it: nothing more is reported when they would have run out.
    await act(async () => {
      vi.advanceTimersByTime(30_000);
    });
    expect(onFail).toHaveBeenCalledTimes(1);
  });

  it("says the format cannot play when the frame never answers", async () => {
    vi.useFakeTimers();
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK }} mint={mintOf()} onFail={onFail} />);
    const iframe = container.querySelector("iframe");
    expect(iframe).not.toBeNull();
    await act(async () => {
      vi.advanceTimersByTime(10_000);
    });
    expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" });
    expect(iframe?.isConnected).toBe(false);
  });

  it("removes the frame when the player goes", async () => {
    const onFail = vi.fn();
    const { container, unmount } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK }} mint={mintOf()} onFail={onFail} />);
    const iframe = await frameIn(container);
    const port = await answer(iframe);
    unmount();
    expect(iframe.isConnected).toBe(false);
    expect(port.closed).toBe(true);
    expect(onFail).not.toHaveBeenCalled();
  });

  it("gives the next file a frame of its own and removes the last one", async () => {
    const onFail = vi.fn();
    const { container, rerender } = render(<MediaPlayer key="a" kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK }} mint={mintOf()} onFail={onFail} />);
    const first = await frameIn(container);
    await answer(first);
    // The owner keys the player by file, as the playlist does: the next file is a new player.
    rerender(<MediaPlayer key="b" kind="video" name="b.avi" mimeType="video/x-msvideo" link={{ url: FRESH }} mint={mintOf()} onFail={onFail} />);
    expect(first.isConnected).toBe(false);
    const second = await frameIn(container);
    expect(second).not.toBe(first);
    const port = await answer(second);
    expect(port.sent[0]).toEqual({ type: "load", url: FRESH, seekMs: 0 });
    expect(container.querySelectorAll("iframe")).toHaveLength(1);
  });

  it("renews a link that ends mid-play and goes on in a new frame at the same place", async () => {
    const mint = mintOf();
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK }} mint={mint} onFail={onFail} />);
    const first = await frameIn(container);
    const port = await answer(first);
    await say(port, { type: "event", name: "loaded" });
    await say(port, { type: "event", name: "played" });
    await say(port, { type: "status", t: 42_000, d: 100_000, paused: false, buffering: false });
    await say(port, { type: "error", code: "network" });
    await waitFor(() => expect(mint).toHaveBeenCalledTimes(1));
    expect(first.isConnected).toBe(false);
    const next = await answer(await frameIn(container));
    expect(next.sent[0]).toEqual({ type: "load", url: FRESH, seekMs: 42_000 });
    // It was playing, so the new frame plays on.
    expect(next.sent).toContainEqual({ type: "play" });
    expect(onFail).not.toHaveBeenCalled();
  });

  it("allows three fresh frame reloads and fails the fourth without spending renewals", async () => {
    let now = 50_000;
    vi.spyOn(performance, "now").mockImplementation(() => now);
    const mint = mintOf();
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK, at: 50_000, ttl: 7200 }} mint={mint} onFail={onFail} />);
    let iframe = await frameIn(container);
    let port = await answer(iframe);
    await say(port, { type: "event", name: "loaded" });
    await say(port, { type: "status", t: 25_000, d: 100_000, paused: false, buffering: false });

    for (let i = 0; i < 3; i++) {
      await act(async () => {
        iframe.dispatchEvent(new Event("load"));
        window.dispatchEvent(new MessageEvent("message", { data: { type: "ready", v: 1 }, origin: "null", source: iframe.contentWindow }));
      });
      iframe = await frameIn(container);
      port = await answer(iframe);
      expect(port.sent[0]).toEqual({ type: "load", url: LINK, seekMs: 25_000 });
    }
    const last = iframe;
    await act(async () => {
      iframe.dispatchEvent(new Event("load"));
      window.dispatchEvent(new MessageEvent("message", { data: { type: "ready", v: 1 }, origin: "null", source: iframe.contentWindow }));
    });
    expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" });
    expect(last.isConnected).toBe(false);
    expect(container.querySelector("iframe")).toBeNull();
    expect(FakeChannel.all).toHaveLength(4);
    expect(mint).not.toHaveBeenCalled();
  });

  it("allows a reload again after the restart window", async () => {
    let now = 50_000;
    vi.spyOn(performance, "now").mockImplementation(() => now);
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK, at: 50_000, ttl: 7200 }} subtitleKey="node-a" mint={mintOf()} onFail={onFail} />);
    const reloadOnce = async (iframe: HTMLIFrameElement) => {
      await act(async () => {
        iframe.dispatchEvent(new Event("load"));
        window.dispatchEvent(new MessageEvent("message", { data: { type: "ready", v: 1 }, origin: "null", source: iframe.contentWindow }));
      });
      return answer(await frameIn(container));
    };
    let iframe = await frameIn(container);
    let port = await answer(iframe);
    for (let i = 0; i < 3; i++) {
      port = await reloadOnce(iframe);
      iframe = container.querySelector("iframe")!;
    }
    now += 60_001;
    port = await reloadOnce(iframe);
    iframe = container.querySelector("iframe")!;
    expect(port.sent[0]).toEqual({ type: "load", url: LINK, seekMs: 0 });
    expect(onFail).not.toHaveBeenCalled();

    expect(onFail).not.toHaveBeenCalled();
  });

  it("counts reloads separately for another file", async () => {
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const onFail = vi.fn();
    const props = { kind: "video" as const, mimeType: "video/x-msvideo", link: { url: LINK, at: 50_000, ttl: 7200 }, mint: mintOf(), onFail };
    const { container, rerender } = render(<MediaPlayer {...props} name="a.avi" subtitleKey="node-a" />);
    const reloadOnce = async (iframe: HTMLIFrameElement) => {
      await act(async () => {
        iframe.dispatchEvent(new Event("load"));
        window.dispatchEvent(new MessageEvent("message", { data: { type: "ready", v: 1 }, origin: "null", source: iframe.contentWindow }));
      });
      return answer(await frameIn(container));
    };
    let iframe = await frameIn(container);
    let port = await answer(iframe);
    for (let i = 0; i < 3; i++) {
      port = await reloadOnce(iframe);
      iframe = container.querySelector("iframe")!;
    }
    rerender(<MediaPlayer {...props} name="b.avi" subtitleKey="node-b" />);
    iframe = container.querySelector("iframe")!;
    for (let i = 0; i < 3; i++) {
      port = await reloadOnce(iframe);
      iframe = container.querySelector("iframe")!;
    }
    expect(port.sent[0]).toEqual({ type: "load", url: LINK, seekMs: 0 });
    expect(onFail).not.toHaveBeenCalled();
  });

  it("resumes the user's play intent after a reload and preserves a later pause", async () => {
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    let media: { play(): Promise<void>; pause(): void } | null = null;
    const { container } = render(<MediaPlayer
      kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK, at: 50_000, ttl: 7200 }}
      mint={mintOf()} onFail={() => {}} onElement={(value) => { media = value; }}
    />);
    let iframe = await frameIn(container);
    await answer(iframe);
    await waitFor(() => expect(media).not.toBeNull());
    await act(async () => { await media!.play(); });
    await act(async () => {
      iframe.dispatchEvent(new Event("load"));
      window.dispatchEvent(new MessageEvent("message", { data: { type: "ready", v: 1 }, origin: "null", source: iframe.contentWindow }));
    });
    iframe = await frameIn(container);
    let port = await answer(iframe);
    expect(port.sent).toContainEqual({ type: "play" });

    await waitFor(() => expect(media).not.toBeNull());
    await act(async () => media!.pause());
    await act(async () => {
      iframe.dispatchEvent(new Event("load"));
      window.dispatchEvent(new MessageEvent("message", { data: { type: "ready", v: 1 }, origin: "null", source: iframe.contentWindow }));
    });
    iframe = await frameIn(container);
    port = await answer(iframe);
    expect(port.sent).not.toContainEqual({ type: "play" });
  });

  it.each([
    ["without link age", {}],
    ["past half the link life", { at: 1_000, ttl: 60 }],
  ])("renews a reload %s at the saved place", async (_label, age) => {
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const mint = mintOf();
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK, ...age }} mint={mint} onFail={onFail} />);
    const iframe = await frameIn(container);
    const oldPort = await answer(iframe);
    await say(oldPort, { type: "event", name: "loaded" });
    await say(oldPort, { type: "event", name: "played" });
    await say(oldPort, { type: "status", t: 17_000, d: 100_000, paused: false, buffering: false });
    await act(async () => {
      iframe.dispatchEvent(new Event("load"));
      window.dispatchEvent(new MessageEvent("message", { data: { type: "ready", v: 1 }, origin: "null", source: iframe.contentWindow }));
    });
    await waitFor(() => expect(mint).toHaveBeenCalledTimes(1));
    const freshPort = await answer(await frameIn(container));
    expect(freshPort.sent[0]).toEqual({ type: "load", url: FRESH, seekMs: 17_000 });
    expect(freshPort.sent).toContainEqual({ type: "play" });
    await say(oldPort, { type: "error", code: "network" });
    expect(mint).toHaveBeenCalledTimes(1);
    expect(onFail).not.toHaveBeenCalled();
  });

  // A new frame is not a new count: network failures with no progress take the element's renewals, and then the player
  // says the file failed, with a bounded number of frames.
  it("stops renewing at the element's count, with one frame per renewal and no more", async () => {
    const mint = mintOf();
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK }} mint={mint} onFail={onFail} resume={{ kind: "place", position: 30, duration: 100 }} />);
    for (let i = 0; i <= MAX_RENEWALS; i++) {
      const port = await answer(await frameIn(container));
      // Each frame starts where the last was to start: a renewal before the frame's first report keeps the place.
      expect(port.sent[0]).toEqual({ type: "load", url: i === 0 ? LINK : FRESH, seekMs: 30_000 });
      await say(port, { type: "error", code: "network" });
      if (i < MAX_RENEWALS) await waitFor(() => expect(mint).toHaveBeenCalledTimes(i + 1));
    }
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "error", err: null }));
    expect(mint).toHaveBeenCalledTimes(MAX_RENEWALS);
    expect(FakeChannel.all).toHaveLength(MAX_RENEWALS + 1);
    expect(container.querySelector("iframe")).toBeNull();
  });

  describe("at phone width", () => {
    it("asks before the tab's first frame, and Play is kept for the tab", async () => {
      phone();
      const onFail = vi.fn();
      const first = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK }} mint={mintOf()} onFail={onFail} />);
      const ask = await screen.findByTestId("media-decoder-ask");
      expect(ask.textContent).toContain("This format plays in a slower in-browser player and uses more battery. Play anyway?");
      expect(first.container.querySelector("iframe")).toBeNull();
      fireEvent.click(within(ask).getByRole("button", { name: "Play" }));
      await frameIn(first.container);
      expect(screen.queryByTestId("media-decoder-ask")).toBeNull();
      first.unmount();
      // The next file in the same tab starts its frame at once.
      const second = render(<MediaPlayer kind="video" name="b.avi" mimeType="video/x-msvideo" link={{ url: FRESH }} mint={mintOf()} onFail={onFail} />);
      expect(screen.queryByTestId("media-decoder-ask")).toBeNull();
      await frameIn(second.container);
      expect(onFail).not.toHaveBeenCalled();
    });

    it("shows the player's message on Cancel, and makes no frame", async () => {
      phone();
      const onFail = vi.fn<(f: MediaFailure) => void>();
      const { container } = render(<MediaPlayer kind="video" name="a.avi" mimeType="video/x-msvideo" link={{ url: LINK }} mint={mintOf()} onFail={onFail} />);
      fireEvent.click(within(await screen.findByTestId("media-decoder-ask")).getByRole("button", { name: "Cancel" }));
      expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" });
      expect(container.querySelector("iframe")).toBeNull();
      expect(FakeChannel.all).toHaveLength(0);
    });
  });
});
