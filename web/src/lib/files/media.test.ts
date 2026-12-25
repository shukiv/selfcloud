// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from "vitest";
import {
  Gate,
  MAX_RENEWALS,
  NO_RENEWALS,
  PICTURE_GRACE_SECONDS,
  PROBE_MS,
  afterProgress,
  insideLife,
  isFresh,
  mediaVerdict,
  noFrames,
  noPicture,
  servesBytes,
  stallRenews,
  takeRenewal,
} from "./media";

// mediaVerdict never reads a clock: the server's expiry is not trusted to match the browser's, so the decision is made from
// what the player saw, and from how far playback moved past the place the current link began at.
describe("mediaVerdict: the error mapping, from playback alone", () => {
  it("renews a link that is not fresh and failed before playback moved on, whatever the code", () => {
    expect(mediaVerdict(2, false, false, true, false)).toBe("renew");
    expect(mediaVerdict(3, false, false, true, false)).toBe("renew");
    expect(mediaVerdict(4, false, false, true, false)).toBe("renew");
    expect(mediaVerdict(null, false, false, true, false)).toBe("renew");
  });

  it("renews a link that ended partway through playback, so the player resumes", () => {
    expect(mediaVerdict(4, true, false, true, false)).toBe("renew");
    expect(mediaVerdict(2, true, true, true, false)).toBe("renew");
  });

  it("gives an error, and asks for nothing more, once the renewal count is used up", () => {
    expect(mediaVerdict(2, true, false, false, false)).toBe("error");
    expect(mediaVerdict(4, true, true, false, false)).toBe("error");
  });

  it("says a fresh link that fails the same way, before playback moved on, is a format the browser cannot read", () => {
    expect(mediaVerdict(3, false, true, false, false)).toBe("unsupported");
    expect(mediaVerdict(4, false, true, false, false)).toBe("unsupported");
    expect(mediaVerdict(3, false, true, true, false)).toBe("unsupported");
  });

  it("says a fresh link that fails with a network error is an error, not a format", () => {
    expect(mediaVerdict(2, false, true, true, false)).toBe("error");
    expect(mediaVerdict(null, false, true, true, false)).toBe("error");
  });

  // A link this browser received less than half its life ago has not ended, so a decode or source failure before
  // playback moved on is the format, and no second link is asked for.
  it("says a first link received moments ago that fails as a format is unsupported, with no renewal", () => {
    expect(mediaVerdict(4, false, false, true, true)).toBe("unsupported");
    expect(mediaVerdict(3, false, false, true, true)).toBe("unsupported");
  });

  it("still renews a link received moments ago that fails with a network error or no code", () => {
    expect(mediaVerdict(2, false, false, true, true)).toBe("renew");
    expect(mediaVerdict(null, false, false, true, true)).toBe("renew");
  });

  it("renews a format failure on a link that is not fresh, or after playback moved on", () => {
    expect(mediaVerdict(4, false, false, true, false)).toBe("renew");
    expect(mediaVerdict(4, true, false, true, true)).toBe("renew");
  });
});

describe("isFresh: half the link's granted life, on the browser's own clock", () => {
  it("never calls a link fresh without its arrival time or its life, or with a life under 60 s", () => {
    expect(isFresh(undefined, 7200, 0)).toBe(false);
    expect(isFresh(0, undefined, 0)).toBe(false);
    expect(isFresh(0, 59, 0)).toBe(false);
  });

  it("is fresh under half the life after the answer arrived, and not at it", () => {
    expect(isFresh(0, 7200, 3_599_999)).toBe(true);
    expect(isFresh(0, 7200, 3_600_000)).toBe(false);
    expect(isFresh(0, 300, 149_000)).toBe(true);
  });
});

// A fresh link has not ended, so its stall is a slow connection: it keeps buffering while data arrives. A link past half
// its life, or of unknown life, may have ended, and its stall is renewed.
describe("stallRenews: which stall asks for a new link", () => {
  it("renews a stall on a link that is not fresh, whether data arrives or not", () => {
    expect(stallRenews(false, false)).toBe(true);
    expect(stallRenews(false, true)).toBe(true);
  });

  it("keeps a fresh link buffering while its data still arrives", () => {
    expect(stallRenews(true, false)).toBe(false);
  });

  it("renews a fresh link that showed no sign of data for the whole wait", () => {
    expect(stallRenews(true, true)).toBe(true);
  });
});

// servesBytes tells a format the browser cannot read from a server that refused the request: one byte, its status only.
describe("servesBytes: does the server serve the link", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  // answer is a response with the status and a body whose reads are watched.
  const answer = (status: number) => {
    const cancel = vi.fn(() => Promise.resolve());
    const read = vi.fn();
    const res = { status, body: { cancel }, arrayBuffer: read, blob: read, json: read, text: read } as unknown as Response;
    return { res, cancel, read };
  };

  it.each([206, 200])("is true for %i", async (status) => {
    const { res } = answer(status);
    await expect(servesBytes("https://content.example/l", new AbortController().signal, vi.fn(async () => res), "https://content.example")).resolves.toBe(true);
  });

  it.each([403, 502, 524])("is false for %i", async (status) => {
    const { res } = answer(status);
    await expect(servesBytes("https://content.example/l", new AbortController().signal, vi.fn(async () => res), "https://content.example")).resolves.toBe(false);
  });

  it("is false when the request fails, as a network error or a content-policy block does", async () => {
    const fetchFn = vi.fn(async () => {
      throw new TypeError("Failed to fetch");
    });
    await expect(servesBytes("https://content.example/l", new AbortController().signal, fetchFn, "https://content.example")).resolves.toBe(false);
  });

  // aborting is a fetch that rejects when its signal aborts, as the browser's does.
  const aborting = () =>
    vi.fn(
      (_url: RequestInfo | URL, init?: RequestInit) =>
        new Promise<Response>((_, reject) => init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")))),
    );

  it("is false when the caller's signal aborts", async () => {
    const ctl = new AbortController();
    const got = servesBytes("https://content.example/l", ctl.signal, aborting(), "https://content.example");
    ctl.abort();
    await expect(got).resolves.toBe(false);
  });

  it("is false, with no request, for a signal already aborted", async () => {
    const ctl = new AbortController();
    ctl.abort();
    const fetchFn = vi.fn();
    await expect(servesBytes("https://content.example/l", ctl.signal, fetchFn, "https://content.example")).resolves.toBe(false);
    expect(fetchFn).not.toHaveBeenCalled();
  });

  it("does not take the cross-origin shortcut when the caller has already aborted", async () => {
    const ctl = new AbortController();
    ctl.abort();
    const fetchFn = vi.fn();
    await expect(servesBytes("https://content.example/l", ctl.signal, fetchFn, "https://app.example")).resolves.toBe(false);
    expect(fetchFn).not.toHaveBeenCalled();
  });

  it("gives up after PROBE_MS", async () => {
    vi.useFakeTimers();
    const got = servesBytes("https://content.example/l", new AbortController().signal, aborting(), "https://content.example");
    await vi.advanceTimersByTimeAsync(PROBE_MS);
    await expect(got).resolves.toBe(false);
  });

  it("asks for the first byte only, with no credentials and no cache", async () => {
    const { res } = answer(206);
    const fetchFn = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) => res);
    await servesBytes("https://content.example/l", new AbortController().signal, fetchFn, "https://content.example");
    expect(fetchFn).toHaveBeenCalledTimes(1);
    const [url, init] = fetchFn.mock.calls[0];
    expect(url).toBe("https://content.example/l");
    expect(init?.headers).toEqual({ Range: "bytes=0-0" });
    expect(init?.credentials).toBe("omit");
    expect(init?.cache).toBe("no-store");
    expect(init?.signal).toBeInstanceOf(AbortSignal);
  });

  it("cancels the body and never reads it", async () => {
    const { res, cancel, read } = answer(206);
    await servesBytes("https://content.example/l", new AbortController().signal, vi.fn(async () => res), "https://content.example");
    expect(cancel).toHaveBeenCalledTimes(1);
    expect(read).not.toHaveBeenCalled();
  });

  it("never throws when the body's cancel fails", async () => {
    const res = { status: 206, body: { cancel: () => Promise.reject(new Error("gone")) } } as unknown as Response;
    await expect(servesBytes("https://content.example/l", new AbortController().signal, vi.fn(async () => res), "https://content.example")).resolves.toBe(true);
  });

  it("trusts the native verdict for a cross-origin link without fetching", async () => {
    const fetchFn = vi.fn();
    await expect(servesBytes("https://content.example/l", new AbortController().signal, fetchFn, "https://app.example")).resolves.toBe(true);
    expect(fetchFn).not.toHaveBeenCalled();
  });

  it("still fetches a same-origin link", async () => {
    const { res } = answer(206);
    const fetchFn = vi.fn(async () => res);
    await expect(servesBytes("https://app.example/l", new AbortController().signal, fetchFn, "https://app.example")).resolves.toBe(true);
    expect(fetchFn).toHaveBeenCalledTimes(1);
  });

  it("treats an empty-file range response as served, but other 416 answers as false", async () => {
    const response = (range?: string) => ({ status: 416, headers: new Headers(range ? { "Content-Range": range } : {}) }) as Response;
    const url = "https://app.example/l";
    await expect(servesBytes(url, new AbortController().signal, vi.fn(async () => response("bytes */0")), "https://app.example")).resolves.toBe(true);
    await expect(servesBytes(url, new AbortController().signal, vi.fn(async () => response("bytes */12")), "https://app.example")).resolves.toBe(false);
    await expect(servesBytes(url, new AbortController().signal, vi.fn(async () => response()), "https://app.example")).resolves.toBe(false);
  });

  it("returns false for an unparseable URL without fetching", async () => {
    const fetchFn = vi.fn();
    await expect(servesBytes("http://[", new AbortController().signal, fetchFn, "https://app.example")).resolves.toBe(false);
    expect(fetchFn).not.toHaveBeenCalled();
  });
});

describe("takeRenewal: the bounded retry", () => {
  it("allows MAX_RENEWALS links in a row, then refuses", () => {
    let r = NO_RENEWALS;
    for (let i = 0; i < MAX_RENEWALS; i++) {
      const got = takeRenewal(r, 10);
      expect(got.allowed).toBe(true);
      r = got.next;
    }
    expect(takeRenewal(r, 10).allowed).toBe(false);
    expect(takeRenewal(r, 10).next).toBe(r);
  });

  it("starts the count again once playback is past the last renewal", () => {
    let r = NO_RENEWALS;
    for (let i = 0; i < MAX_RENEWALS; i++) r = takeRenewal(r, 100).next;
    expect(takeRenewal(r, 100).allowed).toBe(false);
    // Still at the same place: no progress, so still refused.
    expect(takeRenewal(afterProgress(r, 100.5), 100).allowed).toBe(false);
    // Past it: a long video that keeps playing can renew again, as often as it needs to.
    const moved = afterProgress(r, 103);
    expect(moved.failures).toBe(0);
    expect(takeRenewal(moved, 103).allowed).toBe(true);
  });

  it("does not reset a count that has not moved", () => {
    const r = takeRenewal(NO_RENEWALS, 5).next;
    expect(afterProgress(r, 5)).toBe(r);
  });
});

describe("Gate: the stale-answer guard", () => {
  it("accepts only the newest request", () => {
    const g = new Gate();
    const first = g.begin();
    const second = g.begin();
    expect(g.current(first)).toBe(false);
    expect(g.current(second)).toBe(true);
  });

  it("makes a request in flight stale when the player is closed or moves on", () => {
    const g = new Gate();
    const asked = g.begin();
    g.cancel();
    expect(g.current(asked)).toBe(false);
  });
});

// noPicture reads media time, never a clock: the check waits for PICTURE_GRACE_SECONDS of playback, then a picture size of 0
// by 0 means the sound plays with no picture (decision 271).
describe("noPicture: a video that plays with no picture", () => {
  it("waits for the grace in media time before it decides", () => {
    expect(noPicture(10, 10 + PICTURE_GRACE_SECONDS - 0.1, 0, 0)).toBe(false);
    expect(noPicture(10, 10 + PICTURE_GRACE_SECONDS, 0, 0)).toBe(true);
  });

  it("is false while the browser reports a picture size", () => {
    expect(noPicture(0, 60, 640, 360)).toBe(false);
    expect(noPicture(0, 60, 640, 0)).toBe(false);
    expect(noPicture(0, 60, 0, 360)).toBe(false);
  });

  it("is false when the media time went back, as after a seek to the start", () => {
    expect(noPicture(30, 5, 0, 0)).toBe(false);
  });
});

// noFrames reads media time and the browser's decoded-frame count: a picture size with no frame decoded in
// PICTURE_GRACE_SECONDS of playback is a video the browser cannot show (decision 271, slice vpic1).
describe("noFrames: a video with a picture size and no decoded frame", () => {
  const T = PICTURE_GRACE_SECONDS;

  it("waits for the grace in media time (a mutation to > fails the second line, one to < or a longer wait the first)", () => {
    expect(noFrames(10, 10 + T - 0.1, 0, 0, 1280, 720)).toBe(false);
    expect(noFrames(10, 10 + T, 0, 0, 1280, 720)).toBe(true);
  });

  it("is false once the count grew from 0 (a mutation that ignores framesNow, or tests only framesFrom, makes this true)", () => {
    expect(noFrames(0, 5, 0, 1, 1280, 720)).toBe(false);
    expect(noFrames(0, 5, 0, 90, 1280, 720)).toBe(false);
  });

  it("is true when the count stays 0 after the grace (a mutation that needs growth or a count above 0 makes this false)", () => {
    expect(noFrames(0, 5, 0, 0, 1280, 720)).toBe(true);
  });

  it("is false for a still or variable-frame-rate video that decoded a frame and then holds still (going back to 'has not grown' makes this true)", () => {
    expect(noFrames(0, 5, 1, 1, 1280, 720)).toBe(false);
    expect(noFrames(0, 5, 40, 40, 1280, 720)).toBe(false);
  });

  it("leaves a picture size of 0 by 0 to noPicture (a mutation to >= 0 makes these true)", () => {
    expect(noFrames(0, 5, 0, 0, 0, 0)).toBe(false);
    expect(noFrames(0, 5, 0, 0, 1280, 0)).toBe(false);
    expect(noFrames(0, 5, 0, 0, 0, 720)).toBe(false);
  });

  it("never says so for a count the browser does not give (a mutation that treats null as 0 makes these true)", () => {
    expect(noFrames(0, 5, null, 0, 1280, 720)).toBe(false);
    expect(noFrames(0, 5, 0, null, 1280, 720)).toBe(false);
    expect(noFrames(0, 5, null, null, 1280, 720)).toBe(false);
  });

  it("is false after a renewal reset: a new link starts the count over from a baseline above 0 (dropping the framesFrom === 0 term makes this true)", () => {
    expect(noFrames(0, 5, 5000, 0, 1280, 720)).toBe(false);
  });

  it("is false when the media time went back, as after a seek to the start", () => {
    expect(noFrames(30, 5, 0, 0, 1280, 720)).toBe(false);
  });
});

describe("insideLife", () => {
  it("holds until the link's life less 60 s, and never for a link with no known life or under 60 s", () => {
    expect(insideLife(0, 7200, 3_599_000)).toBe(true);
    expect(insideLife(0, 7200, 7_139_999)).toBe(true);
    expect(insideLife(0, 7200, 7_140_000)).toBe(false);
    expect(insideLife(0, 59, 0)).toBe(false);
    expect(insideLife(undefined, 7200, 0)).toBe(false);
    expect(insideLife(0, undefined, 0)).toBe(false);
  });
});
