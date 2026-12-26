// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { browserDecoderEnabled } from "../../lib/files/browserDecoder";
import { resetDecoderProbe } from "../../lib/files/decoderFrame";
import { LinkCache } from "../../lib/files/linkCache";
import { MAX_RENEWALS } from "../../lib/files/media";
import { PHONE_QUERY } from "../../lib/files/phone";
import { loadMedia } from "../../lib/media/i18n";
import { session, type Session } from "../../lib/session";
import MediaPlayer, { type Link, type MediaFailure } from "./MediaPlayer";

// fail gives the element the MediaError the browser would report, and fires the error event.
function fail(el: HTMLMediaElement, code: number) {
  Object.defineProperty(el, "error", { value: { code }, configurable: true });
  fireEvent.error(el);
}

// at sets where playback is, as the browser reports it.
function at(el: HTMLMediaElement, seconds: number, paused = false) {
  Object.defineProperty(el, "currentTime", { value: seconds, writable: true, configurable: true });
  Object.defineProperty(el, "paused", { value: paused, configurable: true });
}

const FRESH = `${location.origin}/fresh`;
const ORIGINAL = `${location.origin}/original`;

// serve stubs fetch, which the player's one-byte read of a link uses before it calls a format unplayable, with the status
// the server answers.
function serve(status: number) {
  const f = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) => new Response(null, { status }));
  vi.stubGlobal("fetch", f);
  return f;
}

// hold stubs fetch with a read that answers only when the test says, or rejects when its signal aborts, as a browser's does.
function hold() {
  let answer: (status: number) => void = () => {};
  const f = vi.fn(
    (_url: RequestInfo | URL, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        answer = (status) => resolve(new Response(null, { status }));
        init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
      }),
  );
  vi.stubGlobal("fetch", f);
  return { f, answer: (status: number) => answer(status) };
}

describe("MediaPlayer", () => {
  let pause: ReturnType<typeof vi.spyOn>;
  let play: ReturnType<typeof vi.spyOn>;
  beforeEach(() => {
    pause = vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
    play = vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.resolve());
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("asks for a new link when the first one has ended, and resumes at the same place", async () => {
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 42);
    fail(el, 4);
    await waitFor(() => expect(el.getAttribute("src")).toBe(FRESH));
    expect(mint).toHaveBeenCalledTimes(1);
    expect(onFail).not.toHaveBeenCalled();
    // The new file loads: the player goes back to where it was, and plays on, as it was playing.
    fireEvent.loadedMetadata(el);
    expect(el.currentTime).toBe(42);
    expect(play).toHaveBeenCalledTimes(1);
  });

  it("keeps a paused player paused after a renewal", async () => {
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const { container } = render(<MediaPlayer kind="audio" name="song.mp3" link={{ url: ORIGINAL }} mint={mint} onFail={() => {}} />);
    const el = container.querySelector("audio") as HTMLAudioElement;
    at(el, 7, true);
    fail(el, 2);
    await waitFor(() => expect(mint).toHaveBeenCalled());
    fireEvent.loadedMetadata(el);
    expect(play).not.toHaveBeenCalled();
  });

  // A file the browser cannot read fails at once, with no progress. One renewal is asked for, since a link can fail the
  // same way when it has ended; if the fresh link fails the same way, and the server serves its first byte, the format is
  // the cause, and no more links are asked.
  it("asks once for a link that fails before playback moves, then says the format cannot be played", async () => {
    const probe = serve(206);
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="broken.mp4" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 4);
    await waitFor(() => expect(el.getAttribute("src")).toBe(FRESH));
    fireEvent.loadedMetadata(el);
    fail(el, 4);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" }));
    expect(mint).toHaveBeenCalledTimes(1);
    expect(probe).toHaveBeenCalledTimes(1);
    expect(probe.mock.calls[0][0]).toBe(FRESH);
  });

  // A browser reports a server's HTTP error on the media request (a 403 once access was revoked) with the same code as a
  // format it cannot read. A renewed link whose first byte the server refuses is an error, and no further link is asked.
  it("says a renewed link the server refuses is an error, not a format", async () => {
    serve(403);
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="clip.mp4" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 4);
    await waitFor(() => expect(el.getAttribute("src")).toBe(FRESH));
    fireEvent.loadedMetadata(el);
    fail(el, 4);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "error", err: null }));
    expect(onFail).not.toHaveBeenCalledWith({ kind: "unsupported" });
    expect(mint).toHaveBeenCalledTimes(1);
  });

  // A link this browser received less than half its life ago has not ended: a format failure before playback moves on is
  // the file's, so the player says so at once and asks for no second link (a second whole read of a large file).
  it("says at once that a just-received link's format cannot be played, and asks for no new link", async () => {
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const probe = serve(206);
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="broken.mp4" link={{ url: ORIGINAL, at: 50_000, ttl: 7200 }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 4);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" }));
    expect(mint).not.toHaveBeenCalled();
    expect(el.getAttribute("src")).toBe(ORIGINAL);
    expect(probe).toHaveBeenCalledTimes(1);
    expect(probe.mock.calls[0][0]).toBe(ORIGINAL);
  });

  // A link from the cache is fresh by age, yet the server refuses it when the file's content changed or the device slept.
  // With links on another origin (content_url) the one-byte read answers true, so the failure used to read as a format.
  describe("a cached link the server no longer serves", () => {
    const OTHER = "https://content.example";
    const CACHED = `${OTHER}/cached`;
    const NEW = `${OTHER}/new`;

    it("is forgotten and renewed once, with no format error", async () => {
      vi.spyOn(performance, "now").mockReturnValue(50_000);
      const cache = new LinkCache();
      await cache.get("k", async () => ({ url: CACHED, ttl: 7200 }), () => 1000);
      const ask = vi.fn(async () => ({ url: NEW, ttl: 7200 }));
      const mint = vi.fn(async (): Promise<Link> => {
        cache.forget("k");
        const l = await cache.get("k", ask, () => 50_000);
        return { url: l!.url, at: l!.at, ttl: l!.ttl };
      });
      const onFail = vi.fn<(f: MediaFailure) => void>();
      const { container } = render(<MediaPlayer kind="audio" name="song.mp3" link={{ url: CACHED, at: 1000, ttl: 7200 }} mint={mint} onFail={onFail} />);
      const el = container.querySelector("audio") as HTMLAudioElement;
      at(el, 0);
      fail(el, 4);
      await waitFor(() => expect(el.getAttribute("src")).toBe(NEW));
      expect(mint).toHaveBeenCalledTimes(1);
      expect(ask).toHaveBeenCalledTimes(1);
      expect(onFail).not.toHaveBeenCalled();
    });

    it("keeps today's format verdict for a link minted for this play", async () => {
      vi.spyOn(performance, "now").mockReturnValue(50_000);
      const mint = vi.fn(async (): Promise<Link> => ({ url: NEW }));
      const onFail = vi.fn<(f: MediaFailure) => void>();
      const { container } = render(<MediaPlayer kind="audio" name="song.mp3" link={{ url: CACHED, at: 49_000, ttl: 7200 }} mint={mint} onFail={onFail} />);
      const el = container.querySelector("audio") as HTMLAudioElement;
      at(el, 0);
      fail(el, 4);
      await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" }));
      expect(mint).not.toHaveBeenCalled();
    });

    it("takes one renewal only: a renewed link that fails again gets the normal verdict", async () => {
      vi.spyOn(performance, "now").mockReturnValue(50_000);
      const mint = vi.fn(async (): Promise<Link> => ({ url: NEW, at: 50_000, ttl: 7200 }));
      const onFail = vi.fn<(f: MediaFailure) => void>();
      const { container } = render(<MediaPlayer kind="audio" name="song.mp3" link={{ url: CACHED, at: 1000, ttl: 7200 }} mint={mint} onFail={onFail} />);
      const el = container.querySelector("audio") as HTMLAudioElement;
      at(el, 0);
      fail(el, 4);
      await waitFor(() => expect(el.getAttribute("src")).toBe(NEW));
      fireEvent.loadedMetadata(el);
      fail(el, 4);
      await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" }));
      expect(mint).toHaveBeenCalledTimes(1);
    });
  });

  // The server, not the format, is the cause when it does not serve the link's first byte: a proxy's 502 while it restarts,
  // or a read that fails. The just-received link then takes its one renewal, as any link that fails before playback does.
  it.each([
    ["the server answers 502", () => serve(502)],
    ["the read fails", () => vi.stubGlobal("fetch", vi.fn(async () => Promise.reject(new TypeError("Failed to fetch"))))],
  ])("renews once a just-received link that fails as a format when %s", async (_label, stub) => {
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    stub();
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="clip.mp4" link={{ url: ORIGINAL, at: 50_000, ttl: 7200 }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 4);
    await waitFor(() => expect(el.getAttribute("src")).toBe(FRESH));
    expect(mint).toHaveBeenCalledTimes(1);
    expect(onFail).not.toHaveBeenCalled();
  });

  it("reads the link once when a second error comes while the read runs", async () => {
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const probe = hold();
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="broken.mp4" link={{ url: ORIGINAL, at: 50_000, ttl: 7200 }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 4);
    fail(el, 4);
    expect(probe.f).toHaveBeenCalledTimes(1);
    await act(async () => {
      probe.answer(206);
    });
    await waitFor(() => expect(onFail).toHaveBeenCalledTimes(1));
    expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" });
    expect(probe.f).toHaveBeenCalledTimes(1);
    expect(mint).not.toHaveBeenCalled();
  });

  it("drops the read and aborts it when the player goes while it runs", async () => {
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const probe = hold();
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container, unmount } = render(
      <MediaPlayer kind="video" name="broken.mp4" link={{ url: ORIGINAL, at: 50_000, ttl: 7200 }} mint={mint} onFail={onFail} />,
    );
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 4);
    expect(probe.f).toHaveBeenCalledTimes(1);
    const signal = probe.f.mock.calls[0][1]?.signal;
    expect(signal?.aborted).toBe(false);
    unmount();
    expect(signal?.aborted).toBe(true);
    await act(async () => {
      await new Promise((r) => setTimeout(r, 10));
    });
    expect(onFail).not.toHaveBeenCalled();
    expect(mint).not.toHaveBeenCalled();
  });

  it("renews once a link over half its life old that fails as a format, as it may have ended", async () => {
    vi.spyOn(performance, "now").mockReturnValue(4_000_000);
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="broken.mp4" link={{ url: ORIGINAL, at: 4_000_000 - 3_601_000, ttl: 7200 }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 4);
    await waitFor(() => expect(el.getAttribute("src")).toBe(FRESH));
    expect(mint).toHaveBeenCalledTimes(1);
    expect(onFail).not.toHaveBeenCalled();
  });

  it("renews once a just-received link that fails with a network error", async () => {
    vi.spyOn(performance, "now").mockReturnValue(50_000);
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="audio" name="song.mp3" link={{ url: ORIGINAL, at: 50_000, ttl: 7200 }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("audio") as HTMLAudioElement;
    at(el, 0);
    fail(el, 2);
    await waitFor(() => expect(el.getAttribute("src")).toBe(FRESH));
    expect(mint).toHaveBeenCalledTimes(1);
    expect(onFail).not.toHaveBeenCalled();
  });

  // The decision compares no server time. The server's own expiry may be ahead of or behind the browser's clock, so the
  // same file gets the same answer whatever the clock says.
  it.each([
    ["ahead by five minutes", 5 * 60_000],
    ["ahead by an hour", 60 * 60_000],
    ["behind by an hour", -60 * 60_000],
  ])("gives the same answer when the clock is %s", async (_label, skew) => {
    const realNow = Date.now();
    vi.spyOn(Date, "now").mockReturnValue(realNow + skew);
    serve(206);
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="broken.mp4" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 3);
    await waitFor(() => expect(mint).toHaveBeenCalledTimes(1));
    fireEvent.loadedMetadata(el);
    fail(el, 3);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" }));
    expect(mint).toHaveBeenCalledTimes(1);
  });

  // A real expired link, with the browser's clock far behind the server's: the failure before playback still gets a
  // renewal, and the player plays the file from the fresh link.
  it("renews a link that really expired when the clock is behind, and plays on", async () => {
    vi.spyOn(Date, "now").mockReturnValue(Date.now() - 60 * 60_000);
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="audio" name="song.mp3" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("audio") as HTMLAudioElement;
    at(el, 0);
    fail(el, 2);
    await waitFor(() => expect(el.getAttribute("src")).toBe(FRESH));
    expect(onFail).not.toHaveBeenCalled();
  });

  // The server may end a link sooner than five minutes. Nothing in the decision depends on how long the link was meant
  // to last, so a link that ends after playback has begun is renewed the same way.
  it("renews a link the server ended early, after playback had moved on", async () => {
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 30);
    fail(el, 2);
    await waitFor(() => expect(el.getAttribute("src")).toBe(FRESH));
    expect(onFail).not.toHaveBeenCalled();
  });

  // A long video whose links keep ending asks for one link per stretch of playback, and keeps going.
  it("renews as often as a long video ends its links, when playback moves on each time", async () => {
    let n = 0;
    const mint = vi.fn(async (): Promise<Link> => ({ url: `${location.origin}/${++n}` }));
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    for (let i = 0; i < MAX_RENEWALS + 2; i++) {
      at(el, 10 * (i + 1));
      fail(el, 4);
      await waitFor(() => expect(mint).toHaveBeenCalledTimes(i + 1));
      fireEvent.loadedMetadata(el);
    }
    expect(onFail).not.toHaveBeenCalled();
  });

  // The server signs a link from the node, the account, the disposition and its expiry in whole seconds, with no nonce: a
  // link asked for in the same second as the one that failed has the same address. The browser does not reload an address
  // it already has, so no error comes for it. That answer is the same failure, not a wait.
  it("treats a fresh link with the address that failed as the same failure, not a wait", async () => {
    const probe = serve(206);
    const mint = vi.fn(async (): Promise<Link> => ({ url: ORIGINAL }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="broken.mp4" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 4);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "unsupported" }));
    expect(mint).toHaveBeenCalledTimes(1);
    expect(probe).toHaveBeenCalledTimes(1);
    expect(el.getAttribute("src")).toBe(ORIGINAL);
  });

  it("treats the same address as an error when the server does not serve it", async () => {
    serve(502);
    const mint = vi.fn(async (): Promise<Link> => ({ url: ORIGINAL }));
    const onFail = vi.fn<(f: MediaFailure) => void>();
    const { container } = render(<MediaPlayer kind="video" name="clip.mp4" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 4);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "error", err: null }));
    expect(onFail).toHaveBeenCalledTimes(1);
    expect(mint).toHaveBeenCalledTimes(1);
  });

  it("says a network failure on a fresh link is an error, not a format, and asks for nothing", async () => {
    const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="audio" name="a.mp3" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("audio") as HTMLAudioElement;
    at(el, 0);
    fail(el, 2);
    await waitFor(() => expect(el.getAttribute("src")).toBe(FRESH));
    fireEvent.loadedMetadata(el);
    fail(el, 2);
    expect(onFail).toHaveBeenCalledWith({ kind: "error", err: null });
    expect(mint).toHaveBeenCalledTimes(1);
  });

  it("reports a link that could not be renewed as an error, and keeps the first address", async () => {
    const err = new Error("gone");
    const mint = vi.fn(async (): Promise<Link> => {
      throw err;
    });
    const onFail = vi.fn();
    const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
    const el = container.querySelector("video") as HTMLVideoElement;
    at(el, 0);
    fail(el, 4);
    await waitFor(() => expect(onFail).toHaveBeenCalledWith({ kind: "error", err }));
    expect(container.querySelector("video")?.getAttribute("src")).toBe(ORIGINAL);
  });

  it("drops a link that comes back after the player has moved on", async () => {
    let answer: (l: Link) => void = () => {};
    const mint = vi.fn(() => new Promise<Link>((resolve) => (answer = resolve)));
    const { container, rerender } = render(<MediaPlayer key="a" kind="video" name="a.mp4" link={{ url: `${location.origin}/a` }} mint={mint} onFail={() => {}} />);
    fail(container.querySelector("video") as HTMLVideoElement, 4);
    await waitFor(() => expect(mint).toHaveBeenCalled());
    // The person moves to another file: the player for it is keyed by the file, so the first one unmounts.
    rerender(<MediaPlayer key="b" kind="video" name="b.mp4" link={{ url: `${location.origin}/b` }} mint={mint} onFail={() => {}} />);
    answer({ url: `${location.origin}/a-fresh` });
    await new Promise((r) => setTimeout(r, 10));
    const shown = container.querySelector("video");
    expect(shown?.getAttribute("aria-label")).toBe("b.mp4");
    expect(shown?.getAttribute("src")).toBe(`${location.origin}/b`);
  });

  it("pauses when it goes, so nothing keeps playing behind the next file", () => {
    const { unmount } = render(<MediaPlayer kind="audio" name="a.mp3" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={() => {}} />);
    pause.mockClear();
    unmount();
    expect(pause).toHaveBeenCalled();
  });

  // The watchdog: a stall while playing, on a link that is not fresh (here of unknown life: no ttl), waits STALL_MS (4 s)
  // and then asks for a link. A stall that clears first asks for nothing. Once the links for stalls are spent, the player
  // keeps buffering and reports no error. A fresh link keeps buffering while its data arrives.
  describe("the stall watchdog", () => {
    const NO_DATA_MS = 30_000;
    // advance moves the fake clock and lets a renewal's answer land.
    const advance = async (ms: number) => {
      await act(async () => {
        vi.advanceTimersByTime(ms);
        await Promise.resolve();
      });
    };

    it("asks for a link when playback stalls for four seconds on a link of unknown life, and not before", async () => {
      vi.useFakeTimers();
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 5);
      fireEvent.waiting(el);
      await act(async () => {
        vi.advanceTimersByTime(3999);
      });
      expect(mint).not.toHaveBeenCalled();
      await act(async () => {
        vi.advanceTimersByTime(1);
      });
      expect(mint).toHaveBeenCalledTimes(1);
    });

    // A link this browser received less than half its life ago has not ended: its stall is a connection slower than the
    // file, and a new link would throw the buffer away and load again from the same place.
    it("keeps a fresh link buffering, with no new link and the same address", async () => {
      vi.useFakeTimers();
      vi.spyOn(performance, "now").mockReturnValue(50_000);
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const { container } = render(<MediaPlayer kind="video" name="big.mp4" link={{ url: ORIGINAL, at: 50_000, ttl: 7200 }} mint={mint} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      fireEvent.loadedMetadata(el);
      at(el, 5);
      fireEvent.waiting(el);
      await advance(10_000);
      expect(mint).not.toHaveBeenCalled();
      expect(el.getAttribute("src")).toBe(ORIGINAL);
    });

    // A cached link of a two-hour life is reused for its first hour, and then past half its life but inside its life less 60 s:
    // the watch keeps buffering and asks for nothing. Inside the last 60 s the link renews as before.
    it("keeps a link 61 minutes old buffering on a 4 s wait, and renews one in its last 60 s", async () => {
      vi.useFakeTimers();
      const now = vi.spyOn(performance, "now").mockReturnValue(61 * 60_000);
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const { container } = render(<MediaPlayer kind="video" name="big.mp4" link={{ url: ORIGINAL, at: 0, ttl: 7200 }} mint={mint} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      fireEvent.loadedMetadata(el);
      at(el, 5);
      fireEvent.waiting(el);
      await advance(4000);
      expect(mint).not.toHaveBeenCalled();
      expect(el.getAttribute("src")).toBe(ORIGINAL);
      now.mockReturnValue(7141_000);
      fireEvent.waiting(el);
      await advance(4000);
      expect(mint).toHaveBeenCalledTimes(1);
    });

    it("uses the fresh watch for a just-received share link with a two-hour life", async () => {
      vi.useFakeTimers();
      vi.spyOn(performance, "now").mockReturnValue(50_000);
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const { container } = render(<MediaPlayer kind="video" name="share.webm" link={{ url: ORIGINAL, at: 50_000, ttl: 7200 }} mint={mint} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      fireEvent.loadedMetadata(el);
      at(el, 5);
      fireEvent.waiting(el);
      await advance(4000);
      expect(mint).not.toHaveBeenCalled();
      expect(el.getAttribute("src")).toBe(ORIGINAL);
    });

    it("renews a stall after four seconds on a link in the last 60 s of its life, as it may have ended", async () => {
      vi.useFakeTimers();
      vi.spyOn(performance, "now").mockReturnValue(4_000_000);
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const { container } = render(
        <MediaPlayer kind="video" name="big.mp4" link={{ url: ORIGINAL, at: 4_000_000 - 7_141_000, ttl: 7200 }} mint={mint} onFail={() => {}} />,
      );
      const el = container.querySelector("video") as HTMLVideoElement;
      fireEvent.loadedMetadata(el);
      at(el, 5);
      fireEvent.waiting(el);
      await advance(3999);
      expect(mint).not.toHaveBeenCalled();
      await advance(1);
      expect(mint).toHaveBeenCalledTimes(1);
      expect(el.getAttribute("src")).toBe(FRESH);
    });

    it("never renews a fresh link that keeps sending progress while it waits", async () => {
      vi.useFakeTimers();
      vi.spyOn(performance, "now").mockReturnValue(50_000);
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="video" name="big.mp4" link={{ url: ORIGINAL, at: 50_000, ttl: 7200 }} mint={mint} onFail={onFail} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      fireEvent.loadedMetadata(el);
      at(el, 5);
      fireEvent.waiting(el);
      for (let t = 0; t < 120_000; t += 5000) {
        await advance(5000);
        fireEvent.progress(el);
      }
      expect(mint).not.toHaveBeenCalled();
      expect(onFail).not.toHaveBeenCalled();
    });

    it("never renews a fresh link whose buffered range grows while it waits, even with no progress event", async () => {
      vi.useFakeTimers();
      vi.spyOn(performance, "now").mockReturnValue(50_000);
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const { container } = render(<MediaPlayer kind="video" name="big.mp4" link={{ url: ORIGINAL, at: 50_000, ttl: 7200 }} mint={mint} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      fireEvent.loadedMetadata(el);
      at(el, 5);
      fireEvent.waiting(el);
      for (let end = 6; end <= 9; end++) {
        Object.defineProperty(el, "buffered", { value: { length: 1, start: () => 0, end: () => end }, configurable: true });
        await advance(NO_DATA_MS);
      }
      expect(mint).not.toHaveBeenCalled();
    });

    // A hung connection does not wait for ever: a fresh link that shows no sign of data for NO_DATA_MS is renewed.
    it("renews a fresh link that shows no sign of data for thirty seconds, once, and asks for nothing once it plays", async () => {
      vi.useFakeTimers();
      vi.spyOn(performance, "now").mockReturnValue(50_000);
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH, ttl: 7200 }));
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="video" name="big.mp4" link={{ url: ORIGINAL, at: 50_000, ttl: 7200 }} mint={mint} onFail={onFail} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      fireEvent.loadedMetadata(el);
      at(el, 5);
      fireEvent.waiting(el);
      await advance(NO_DATA_MS - 1);
      expect(mint).not.toHaveBeenCalled();
      await advance(1);
      expect(mint).toHaveBeenCalledTimes(1);
      expect(el.getAttribute("src")).toBe(FRESH);
      fireEvent.loadedMetadata(el);
      fireEvent.playing(el);
      await advance(NO_DATA_MS * 4);
      expect(mint).toHaveBeenCalledTimes(1);
      expect(onFail).not.toHaveBeenCalled();
    });

    it("asks for nothing when the stall clears before the watchdog fires", async () => {
      vi.useFakeTimers();
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 5);
      fireEvent.waiting(el);
      fireEvent.playing(el);
      await act(async () => {
        vi.advanceTimersByTime(10_000);
      });
      expect(mint).not.toHaveBeenCalled();
    });

    it("never reports an error for a stall, even when the links for stalls are spent", async () => {
      vi.useFakeTimers();
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const onFail = vi.fn<(f: MediaFailure) => void>();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 5);
      // Four stalls, all at the same place: the first three ask for a link, the fourth asks for nothing.
      for (let i = 0; i < MAX_RENEWALS + 1; i++) {
        fireEvent.waiting(el);
        await act(async () => {
          vi.advanceTimersByTime(4000);
          await Promise.resolve();
        });
      }
      expect(mint).toHaveBeenCalledTimes(MAX_RENEWALS);
      expect(onFail).not.toHaveBeenCalled();
    });

    it("does not report an error when a stall's new link cannot be had", async () => {
      vi.useFakeTimers();
      const mint = vi.fn(async (): Promise<Link> => {
        throw new Error("no link");
      });
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 5);
      fireEvent.waiting(el);
      await act(async () => {
        vi.advanceTimersByTime(4000);
        await Promise.resolve();
      });
      expect(mint).toHaveBeenCalledTimes(1);
      expect(onFail).not.toHaveBeenCalled();
    });
  });

  // The window between a sign-out and the owner's unmount: the watchdog and the renewal keep the session the player
  // mounted under, and send nothing and report nothing once it has ended.
  describe("after the session ends", () => {
    const who = (id: string): Session => ({ user: { id, email: `${id}@x.test` }, account: null, csrf: `c-${id}`, publicLinks: false }) as unknown as Session;
    afterEach(() => {
      act(() => session.set(null));
    });

    it("asks for nothing when the session ends while the stall waits", async () => {
      vi.useFakeTimers();
      session.set(who("a"));
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 5);
      fireEvent.waiting(el);
      act(() => session.set(null));
      await act(async () => {
        vi.advanceTimersByTime(4000);
      });
      expect(mint).not.toHaveBeenCalled();
    });

    it("asks for nothing when a file fails after the session ended", async () => {
      session.set(who("a"));
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 42);
      act(() => session.set(null));
      fail(el, 4);
      await act(async () => {
        await Promise.resolve();
      });
      expect(mint).not.toHaveBeenCalled();
      expect(onFail).not.toHaveBeenCalled();
    });

    it("drops a stall renewal's answer that arrives after the session ended", async () => {
      vi.useFakeTimers();
      session.set(who("a"));
      let answer: (l: Link) => void = () => {};
      const mint = vi.fn(() => new Promise<Link>((resolve) => (answer = resolve)));
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 5);
      fireEvent.waiting(el);
      await act(async () => {
        vi.advanceTimersByTime(4000);
        await Promise.resolve();
      });
      expect(mint).toHaveBeenCalledTimes(1);
      act(() => session.set(null));
      await act(async () => {
        answer({ url: FRESH });
        await Promise.resolve();
      });
      expect(el.getAttribute("src")).toBe(ORIGINAL);
      expect(onFail).not.toHaveBeenCalled();
    });

    it("reports no failure when a renewal's refusal arrives after the session ended", async () => {
      session.set(who("a"));
      let refuse: (err: unknown) => void = () => {};
      const mint = vi.fn(() => new Promise<Link>((_, reject) => (refuse = reject)));
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={onFail} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 42);
      fail(el, 4);
      await waitFor(() => expect(mint).toHaveBeenCalledTimes(1));
      act(() => session.set(null));
      await act(async () => {
        refuse(new Error("gone"));
        await Promise.resolve();
      });
      expect(onFail).not.toHaveBeenCalled();
      expect(el.getAttribute("src")).toBe(ORIGINAL);
    });

    it("asks for a link when the session stays the same", async () => {
      vi.useFakeTimers();
      session.set(who("a"));
      const mint = vi.fn(async (): Promise<Link> => ({ url: FRESH }));
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={mint} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 5);
      fireEvent.waiting(el);
      await act(async () => {
        vi.advanceTimersByTime(4000);
        await Promise.resolve();
      });
      expect(mint).toHaveBeenCalledTimes(1);
    });
  });

  it("gives its controls a left-to-right direction in a right-to-left page, and no mirror", () => {
    const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={() => {}} />);
    expect(container.querySelector("video")?.getAttribute("dir")).toBe("ltr");
  });

  // The picture check (decision 271): a video whose media time moves PICTURE_GRACE_SECONDS while the browser reports no
  // picture size plays its sound with no picture. The notice says so, never stops the sound, and offers Download.
  describe("the picture check", () => {
    const NOTICE = "This browser shows no picture for this file. The sound plays.";
    beforeAll(async () => {
      await loadMedia("en");
    });
    // size sets the picture size the browser reports.
    const size = (el: HTMLVideoElement, w: number, h: number) => {
      Object.defineProperty(el, "videoWidth", { value: w, configurable: true });
      Object.defineProperty(el, "videoHeight", { value: h, configurable: true });
    };
    const tick = (el: HTMLMediaElement, seconds: number) => {
      at(el, seconds);
      fireEvent.timeUpdate(el);
    };

    it("says once that the sound plays with no picture, after two seconds of media time, without stopping the sound", () => {
      const onDownload = vi.fn();
      const { container } = render(
        <MediaPlayer kind="video" name="clip.mkv" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={() => {}} onDownload={onDownload} />,
      );
      const el = container.querySelector("video") as HTMLVideoElement;
      size(el, 0, 0);
      tick(el, 10);
      tick(el, 11.9);
      expect(screen.queryByText(NOTICE)).toBeNull();
      tick(el, 12);
      const notice = screen.getByRole("status");
      expect(notice.textContent).toContain(NOTICE);
      expect(pause).not.toHaveBeenCalled();
      tick(el, 20);
      expect(screen.getAllByText(NOTICE)).toHaveLength(1);
      fireEvent.click(screen.getByRole("button", { name: "Download" }));
      expect(onDownload).toHaveBeenCalledTimes(1);
    });

    it("says nothing for a video that shows its picture", () => {
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      size(el, 640, 360);
      tick(el, 0);
      tick(el, 5);
      expect(screen.queryByText(NOTICE)).toBeNull();
    });

    it("says nothing for an audio file", () => {
      const { container } = render(<MediaPlayer kind="audio" name="song.mp3" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={() => {}} />);
      const el = container.querySelector("audio") as HTMLAudioElement;
      tick(el, 0);
      tick(el, 5);
      expect(screen.queryByText(NOTICE)).toBeNull();
    });

    it("counts from after a seek, so a jump is not two seconds of playback", () => {
      const { container } = render(<MediaPlayer kind="video" name="clip.mkv" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      size(el, 0, 0);
      tick(el, 0);
      fireEvent.seeking(el);
      tick(el, 30);
      tick(el, 31);
      expect(screen.queryByText(NOTICE)).toBeNull();
      tick(el, 32);
      expect(screen.getByText(NOTICE)).toBeTruthy();
    });

    it("has no Download button when the person may not download the file", () => {
      const { container } = render(<MediaPlayer kind="video" name="clip.mkv" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={() => {}} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      size(el, 0, 0);
      tick(el, 0);
      tick(el, 2);
      expect(screen.getByText(NOTICE)).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Download" })).toBeNull();
    });
  });

  // The frames check (decision 271, slice vpic1): a video that shows a picture size while the browser has decoded no frame
  // (an MKV with header removal in Firefox) moves to the decoder frame at its place, when the frame may run, else the
  // notice. It counts media time from the first time, and again after every seek, and only while the page is visible.
  let glContext: object | null = { getExtension: () => null };
  describe("the frames check", () => {
    const NOTICE = "This browser shows no picture for this file. The sound plays.";
    const LINK = ORIGINAL;
    // A fake channel keeps what the player sends the frame, as the frame tests do.
    class Port {
      onmessage: ((event: MessageEvent) => void) | null = null;
      sent: unknown[] = [];
      start() {}
      postMessage(message: unknown) {
        this.sent.push(message);
      }
      close() {}
    }
    class Channel {
      static all: Channel[] = [];
      port1 = new Port();
      port2 = new Port();
      constructor() {
        Channel.all.push(this);
      }
    }
    beforeAll(async () => {
      await loadMedia("en");
    });
    beforeEach(() => {
      vi.stubGlobal("AudioWorkletNode", class {});
      vi.stubGlobal("Worker", class {});
      vi.stubGlobal("MessageChannel", Channel);
      glContext = { getExtension: () => null };
      vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation((() => glContext) as never);
      resetDecoderProbe();
      Channel.all = [];
      browserDecoderEnabled.set(true);
      window.sessionStorage.clear();
    });
    afterEach(() => {
      browserDecoderEnabled.set(false);
      window.sessionStorage.clear();
    });

    // shows sets the picture size and the count of decoded frames the browser reports; count is a function, so a test moves it.
    const shows = (el: HTMLVideoElement, w: number, h: number, count: { n: number } | null) => {
      Object.defineProperty(el, "videoWidth", { value: w, configurable: true });
      Object.defineProperty(el, "videoHeight", { value: h, configurable: true });
      Object.defineProperty(el, "getVideoPlaybackQuality", {
        value: count ? () => ({ totalVideoFrames: count.n }) : undefined,
        configurable: true,
      });
    };
    const tick = (el: HTMLMediaElement, seconds: number, paused = false) => {
      at(el, seconds, paused);
      fireEvent.timeUpdate(el);
    };
    const hidden = (state: DocumentVisibilityState) => vi.spyOn(document, "visibilityState", "get").mockReturnValue(state);
    const setup = (name = "clip.mkv") => {
      const out = render(<MediaPlayer kind="video" name={name} mimeType="video/x-matroska" link={{ url: LINK }} mint={vi.fn()} onFail={() => {}} />);
      return { ...out, el: out.container.querySelector("video") as HTMLVideoElement };
    };
    // loadSent answers the frame page's ready, as the opaque frame would, and gives what the player sent the frame first.
    const loadSent = async (container: HTMLElement) => {
      let iframe: HTMLIFrameElement | null = null;
      await waitFor(() => {
        iframe = container.querySelector("iframe");
        expect(iframe).not.toBeNull();
      });
      await act(async () => {
        window.dispatchEvent(new MessageEvent("message", { data: { type: "ready", v: 1 }, origin: "null", source: (iframe as unknown as HTMLIFrameElement).contentWindow }));
      });
      return Channel.all[Channel.all.length - 1].port1.sent[0];
    };

    it("moves to the decoder frame, which starts where the element was, when no frame was decoded in two seconds", async () => {
      const { container, el } = setup();
      shows(el, 1280, 720, { n: 0 });
      tick(el, 10);
      tick(el, 11.9);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      tick(el, 12.4);
      expect(screen.getByTestId("media-decoder")).toBeTruthy();
      expect(container.querySelector("video")).toBeNull();
      expect(screen.queryByText(NOTICE)).toBeNull();
      expect(await loadSent(container)).toEqual({ type: "load", url: LINK, seekMs: 12_400 });
    });

    it("says the notice, and does not pause the sound, when the decoder is off or cannot run (no WebGL too)", () => {
      for (const off of [() => browserDecoderEnabled.set(false), () => vi.stubGlobal("AudioWorkletNode", undefined), () => { glContext = null; resetDecoderProbe(); }]) {
        off();
        const { el, unmount } = setup();
        shows(el, 1280, 720, { n: 0 });
        tick(el, 10);
        tick(el, 12);
        expect(screen.getByText(NOTICE)).toBeTruthy();
        expect(screen.queryByTestId("media-decoder")).toBeNull();
        expect(pause).not.toHaveBeenCalled();
        unmount();
        pause.mockClear();
        browserDecoderEnabled.set(true);
        vi.stubGlobal("AudioWorkletNode", class {});
        glContext = { getExtension: () => null };
        resetDecoderProbe();
      }
    });

    it("does nothing while frames keep growing", () => {
      const { el } = setup();
      const count = { n: 0 };
      shows(el, 1280, 720, count);
      tick(el, 10);
      count.n = 20;
      tick(el, 12);
      count.n = 60;
      tick(el, 20);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      expect(screen.queryByText(NOTICE)).toBeNull();
    });

    it("leaves a picture size of 0 by 0 to the notice", () => {
      const { el } = setup();
      shows(el, 0, 0, { n: 0 });
      tick(el, 10);
      tick(el, 12);
      expect(screen.getByText(NOTICE)).toBeTruthy();
      expect(screen.queryByTestId("media-decoder")).toBeNull();
    });

    it("counts again after a seek: a file whose count stays 0 switches two seconds after the seek, counted from the seek", () => {
      const { el } = setup();
      shows(el, 1280, 720, { n: 0 });
      tick(el, 10);
      tick(el, 11);
      fireEvent.seeking(el);
      // The seek lands far on: the time since the first check does not count.
      tick(el, 100);
      tick(el, 101.9);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      tick(el, 102);
      expect(screen.getByTestId("media-decoder")).toBeTruthy();
    });

    it("never moves a video that decoded frames, before or after a seek", () => {
      const { el } = setup();
      const count = { n: 0 };
      shows(el, 1280, 720, count);
      tick(el, 10);
      count.n = 5;
      tick(el, 20);
      fireEvent.seeking(el);
      tick(el, 100);
      tick(el, 110);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      expect(screen.queryByText(NOTICE)).toBeNull();
    });

    it("a video that decoded frames and then holds still (count stuck at 3) never moves", () => {
      const { el } = setup();
      shows(el, 1280, 720, { n: 3 });
      tick(el, 10);
      tick(el, 12);
      tick(el, 60);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      expect(screen.queryByText(NOTICE)).toBeNull();
    });

    it("counts nothing while the page is hidden, and starts again once it shows", () => {
      const { el } = setup();
      shows(el, 1280, 720, { n: 0 });
      const vis = hidden("hidden");
      tick(el, 10);
      tick(el, 20);
      tick(el, 30);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      vis.mockReturnValue("visible");
      tick(el, 31);
      tick(el, 32);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      tick(el, 33);
      expect(screen.getByTestId("media-decoder")).toBeTruthy();
    });

    const remoteState = (el: HTMLVideoElement, state: string) =>
      Object.defineProperty(el, "remote", { value: { state }, configurable: true });

    it("never moves or warns while the element plays on another device (Remote Playback)", () => {
      const { el } = setup();
      shows(el, 1280, 720, { n: 0 });
      remoteState(el, "connected");
      tick(el, 10);
      tick(el, 20);
      tick(el, 60);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      expect(pause).not.toHaveBeenCalled();
      expect(screen.queryByText(NOTICE)).toBeNull();
    });

    it("counts again from the moment remote playback ends", () => {
      const { el } = setup();
      shows(el, 1280, 720, { n: 0 });
      remoteState(el, "connected");
      tick(el, 10);
      tick(el, 60);
      remoteState(el, "disconnected");
      tick(el, 61);
      tick(el, 62.9);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      tick(el, 63);
      expect(screen.getByTestId("media-decoder")).toBeTruthy();
    });

    it("never moves or warns while AirPlay plays the element", () => {
      const { el } = setup();
      shows(el, 1280, 720, { n: 0 });
      Object.defineProperty(el, "webkitCurrentPlaybackTargetIsWireless", { value: true, configurable: true });
      tick(el, 10);
      tick(el, 60);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      expect(pause).not.toHaveBeenCalled();
      expect(screen.queryByText(NOTICE)).toBeNull();
    });

    it("never moves an audio file", () => {
      const { container } = render(<MediaPlayer kind="audio" name="song.mp3" link={{ url: LINK }} mint={vi.fn()} onFail={() => {}} />);
      const el = container.querySelector("audio") as HTMLAudioElement;
      tick(el, 0);
      tick(el, 5);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      expect(screen.queryByText(NOTICE)).toBeNull();
    });

    it("does nothing in a browser that gives no count of decoded frames", () => {
      const { el } = setup();
      shows(el, 1280, 720, null);
      tick(el, 10);
      tick(el, 20);
      expect(screen.queryByTestId("media-decoder")).toBeNull();
      expect(screen.queryByText(NOTICE)).toBeNull();
    });

    it("asks first at phone width", () => {
      vi.stubGlobal("matchMedia", (query: string) => ({ matches: query === PHONE_QUERY, media: query, addEventListener() {}, removeEventListener() {} }));
      const { el } = setup();
      shows(el, 1280, 720, { n: 0 });
      tick(el, 10);
      tick(el, 12);
      expect(screen.getByTestId("media-decoder-ask")).toBeTruthy();
      expect(screen.queryByTestId("media-decoder")).toBeNull();
    });
  });

  // The no-data watchdog (decision 271): a link that shows no sign of data for NO_DATA_MS (30 s) fails as a file that
  // cannot play. A file still arriving, however slowly, never does.
  describe("the no-data watchdog", () => {
    const NO_DATA_MS = 30_000;
    // grow sets where the element's buffered range ends.
    const grow = (el: HTMLMediaElement, end: number) => {
      Object.defineProperty(el, "buffered", { value: { length: 1, start: () => 0, end: () => end }, configurable: true });
    };
    // net sets the element's network state, as the browser reports it: 1 idle, 2 loading (jsdom keeps none of its own).
    const net = (el: HTMLMediaElement, state: number) => {
      Object.defineProperty(el, "networkState", { value: state, configurable: true });
    };

    it("fails a link that shows no sign of data for thirty seconds, and not before", async () => {
      vi.useFakeTimers();
      const onFail = vi.fn<(f: MediaFailure) => void>();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={onFail} />);
      at(container.querySelector("video") as HTMLVideoElement, 0);
      await act(async () => {
        vi.advanceTimersByTime(NO_DATA_MS - 1);
      });
      expect(onFail).not.toHaveBeenCalled();
      await act(async () => {
        vi.advanceTimersByTime(1);
      });
      expect(onFail).toHaveBeenCalledWith({ kind: "error", err: null });
    });

    it("never fails a slow file that keeps sending progress", async () => {
      vi.useFakeTimers();
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={onFail} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 0);
      for (let i = 0; i < 6; i++) {
        await act(async () => {
          vi.advanceTimersByTime(NO_DATA_MS - 1000);
        });
        fireEvent.progress(el);
      }
      expect(onFail).not.toHaveBeenCalled();
    });

    it("never fails a file whose buffered range grows, even with no progress event", async () => {
      vi.useFakeTimers();
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="audio" name="song.mp3" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={onFail} />);
      const el = container.querySelector("audio") as HTMLAudioElement;
      at(el, 0);
      for (let i = 1; i <= 4; i++) {
        grow(el, i);
        await act(async () => {
          vi.advanceTimersByTime(NO_DATA_MS);
        });
      }
      expect(onFail).not.toHaveBeenCalled();
      // The range stops growing: the next wait ends in the failure.
      await act(async () => {
        vi.advanceTimersByTime(NO_DATA_MS);
      });
      expect(onFail).toHaveBeenCalledTimes(1);
    });

    it("stops watching once the metadata has come", async () => {
      vi.useFakeTimers();
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={onFail} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 0);
      fireEvent.loadedMetadata(el);
      await act(async () => {
        vi.advanceTimersByTime(NO_DATA_MS * 4);
      });
      expect(onFail).not.toHaveBeenCalled();
    });

    it("does not count while the element is paused, whoever paused it", async () => {
      vi.useFakeTimers();
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={onFail} />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 0, true);
      await act(async () => {
        vi.advanceTimersByTime(NO_DATA_MS * 4);
      });
      expect(onFail).not.toHaveBeenCalled();
      at(el, 0);
      fireEvent.play(el);
      await act(async () => {
        vi.advanceTimersByTime(NO_DATA_MS);
      });
      expect(onFail).toHaveBeenCalledTimes(1);
    });

    // A phone that loads nothing until Play is pressed, with the autoplay refused: the element waits paused, the press note
    // shows, and no load start or progress ever comes. That is not a broken file; only a start with no data is.
    it("does not fail a file whose autoplay was refused, and fails it once it plays with no data", async () => {
      vi.useFakeTimers();
      play.mockImplementation(() => Promise.reject(new DOMException("needs a gesture", "NotAllowedError")));
      const onFail = vi.fn<(f: MediaFailure) => void>();
      const { container } = render(<MediaPlayer kind="video" name="clip.mp4" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={onFail} autoPlay />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 0, true);
      net(el, HTMLMediaElement.NETWORK_IDLE);
      fireEvent.click(screen.getByRole("button", { name: "Play" }));
      await act(async () => {
        await Promise.resolve();
      });
      expect(screen.getByTestId("media-press")).toBeTruthy();
      await act(async () => {
        vi.advanceTimersByTime(31_000);
      });
      expect(onFail).not.toHaveBeenCalled();
      // The person presses Play: the element plays, and still no data comes.
      play.mockImplementation(() => Promise.resolve());
      at(el, 0);
      fireEvent.play(el);
      await act(async () => {
        vi.advanceTimersByTime(NO_DATA_MS);
      });
      expect(onFail).toHaveBeenCalledWith({ kind: "error", err: null });
    });

    // A desktop autoplay waits for the metadata before it plays, so the element is paused while its fetch is under way. A
    // fetch that hangs there, with no sign of data for the whole wait, fails the file all the same.
    it("fails a paused element whose fetch is under way with no sign of data: a hung fetch", async () => {
      vi.useFakeTimers();
      const onFail = vi.fn<(f: MediaFailure) => void>();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={onFail} autoPlay />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 0, true);
      net(el, HTMLMediaElement.NETWORK_LOADING);
      await act(async () => {
        vi.advanceTimersByTime(NO_DATA_MS - 1);
      });
      expect(onFail).not.toHaveBeenCalled();
      await act(async () => {
        vi.advanceTimersByTime(1);
      });
      expect(onFail).toHaveBeenCalledWith({ kind: "error", err: null });
    });

    it("never fails a paused element whose fetch keeps bringing data", async () => {
      vi.useFakeTimers();
      const onFail = vi.fn();
      const { container } = render(<MediaPlayer kind="video" name="clip.webm" link={{ url: ORIGINAL }} mint={vi.fn()} onFail={onFail} autoPlay />);
      const el = container.querySelector("video") as HTMLVideoElement;
      at(el, 0, true);
      net(el, HTMLMediaElement.NETWORK_LOADING);
      for (let t = 20_000, end = 1; t <= 70_000; t += 20_000, end++) {
        await act(async () => {
          vi.advanceTimersByTime(20_000);
        });
        grow(el, end);
        fireEvent.progress(el);
      }
      await act(async () => {
        vi.advanceTimersByTime(10_000);
      });
      expect(onFail).not.toHaveBeenCalled();
    });
  });
});
