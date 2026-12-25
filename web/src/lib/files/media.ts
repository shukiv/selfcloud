// SPDX-License-Identifier: AGPL-3.0-or-later

// The decisions a video or audio player makes when the browser reports a failure, kept apart from the element so they
// can be tested. A signed link ends at its expiry, and the server refuses every request for it after that, including
// the Range requests a player makes when someone seeks. So a failure after the link's end is answered with a new link,
// and the player resumes at the same place. The decision compares no server time: the server's expiry and the browser's
// clock may disagree, so it counts only what the player saw (did playback move on, and which link is this) and how long
// ago this browser received the link, on its own monotonic clock, against the life the server granted it.

// The codes of MediaError, as the browser reports them.
export const MEDIA_ERR_NETWORK = 2;
export const MEDIA_ERR_DECODE = 3;
export const MEDIA_ERR_SRC_NOT_SUPPORTED = 4;

// MAX_RENEWALS is how many new links a player asks for in a row when playback has not moved on, for stalls of a link that
// is not fresh, or of a fresh link that shows no sign of data for a long wait (stallRenews). A failure needs no such count:
// a renewed link that fails before playback moves on is never renewed again.
export const MAX_RENEWALS = 3;

// PROGRESS_SECONDS is how far playback must move past a place for it to count as progress.
export const PROGRESS_SECONDS = 1;

export type MediaVerdict = "renew" | "unsupported" | "error";

// Playback is what the player and its controls use of the thing that plays: an <audio> or <video> element, or the decoder
// frame's FramePlayback (decision 269), which plays a format the browser cannot. What needs a real element (text and
// audio tracks, the equalizer, picture-in-picture, the picture's style, a saved frame) checks for one and is left out for
// a frame.
export interface Playback {
  currentTime: number;
  readonly duration: number;
  readonly paused: boolean;
  readonly ended: boolean;
  readonly readyState: number;
  readonly buffered: TimeRanges;
  volume: number;
  muted: boolean;
  playbackRate: number;
  play(): Promise<void>;
  pause(): void;
  addEventListener(type: string, listener: (event: Event) => void): void;
  removeEventListener(type: string, listener: (event: Event) => void): void;
}

// isFresh says whether a link is fresh: received less than half its life ago. `at` is performance.now() when the link's
// answer arrived and `ttl` is the life the server granted, in seconds. The age is measured on this browser's monotonic
// clock from the answer's arrival, so it trails the server's age only by the answer's transit time; half the life leaves
// that margin. A link under 60 s, or with no known ttl (a visitor's link, which asks for none), is never fresh, so the
// single renewal applies to it. The server's expires_at is never read.
export function isFresh(at: number | undefined, ttl: number | undefined, now: number): boolean {
  return at !== undefined && ttl !== undefined && ttl >= 60 && now - at < ttl * 500;
}

// insideLife says whether a link is still inside its life less 60 s: the stall watch keeps buffering on such a link and
// does not renew it. `at` is performance.now() when the answer arrived and `ttl` the granted life in seconds. A link under
// 60 s, or with no known ttl, is never inside its life. isFresh (half the life) stays the rule for every other read.
export function insideLife(at: number | undefined, ttl: number | undefined, now: number): boolean {
  return at !== undefined && ttl !== undefined && ttl >= 60 && now - at < (ttl - 60) * 1000;
}

// mediaVerdict says what a media error means, from five facts the player has: the code; whether playback moved on past
// the place the current link began at (progressed); whether the current link is one asked for after a failure
// (renewed); whether the renewal count allows one more link (mayRenew); and whether the link is fresh (isFresh).
// A link that failed before playback moved on may have ended, or may be unplayable: one renewal settles which. A link
// that is renewed or fresh has not ended, so when it fails before playback moves on it is the cause: a decode or source
// failure is a format the browser cannot read. A renewed link's network failure is an error; a fresh first link's is
// renewed, as a dropped connection may be. A link that ended after playback moved on is renewed.
export function mediaVerdict(code: number | null, progressed: boolean, renewed: boolean, mayRenew: boolean, fresh: boolean): MediaVerdict {
  const format = code === MEDIA_ERR_DECODE || code === MEDIA_ERR_SRC_NOT_SUPPORTED;
  if (renewed && !progressed) return format ? "unsupported" : "error";
  if (!progressed && fresh && format) return "unsupported";
  if (mayRenew) return "renew";
  return "error";
}

// stallRenews says whether a stall (the element waits for data while it plays) is answered with a new link. A link that
// is not fresh may have ended, and some browsers report a refused range as a stall with no error: it is renewed. A fresh
// link has not ended, so its stall is a connection slower than the file: a new link would throw the buffer and the open
// connection away and load again from the same place, and a large file would never play (a 3.5 GB video kept reloading).
// So a fresh link keeps buffering while its data still arrives; only one that showed no sign of data for the player's
// whole wait (starved) is renewed, so a hung connection does not wait for ever.
export function stallRenews(fresh: boolean, starved: boolean): boolean {
  return !fresh || starved;
}

// PROBE_MS bounds servesBytes's read.
export const PROBE_MS = 10_000;

// servesBytes reads one byte of a link and says whether the server serves it: true only for an answer of 200 or 206. A
// browser reports an HTTP error on a media request (a proxy's 502 or 524 while the server restarts, a 403 once access was
// revoked) with the same code as a format it cannot read, so a player asks this before it calls a format unplayable.
// Another status, a network error, an abort, PROBE_MS passing or a content-policy block is false. It never throws, and the
// body is cancelled, never read: the status is the answer. The app page's policy allows connect-src 'self' only, so a
// link served from another origin (content_url) is not fetched here and trusts the native verdict instead.
export async function servesBytes(url: string, signal: AbortSignal, fetchFn: typeof fetch = fetch, pageOrigin: string = location.origin): Promise<boolean> {
  if (signal.aborted) return false;
  try {
    if (new URL(url, pageOrigin).origin !== pageOrigin) return true;
  } catch {
    return false;
  }
  const ctl = new AbortController();
  const stop = () => ctl.abort();
  signal.addEventListener("abort", stop);
  const timer = setTimeout(stop, PROBE_MS);
  try {
    const res = await fetchFn(url, { headers: { Range: "bytes=0-0" }, credentials: "omit", cache: "no-store", signal: ctl.signal });
    res.body?.cancel().catch(() => {});
    return res.status === 200 || res.status === 206 || (res.status === 416 && res.headers.get("Content-Range") === "bytes */0");
  } catch {
    return false;
  } finally {
    clearTimeout(timer);
    signal.removeEventListener("abort", stop);
  }
}

// Renewals counts the links asked for since playback last moved on, and where playback was at the last renewal.
export interface Renewals {
  failures: number;
  at: number;
}

export const NO_RENEWALS: Renewals = { failures: 0, at: -Infinity };

// afterProgress starts the count again once playback is past the place of the last renewal.
export function afterProgress(r: Renewals, currentTime: number): Renewals {
  return currentTime > r.at + PROGRESS_SECONDS && r.failures > 0 ? NO_RENEWALS : r;
}

// takeRenewal says whether one more link may be asked for, and the count after asking. A renewal made at the
// playback time given is counted there.
export function takeRenewal(r: Renewals, currentTime: number): { allowed: boolean; next: Renewals } {
  if (r.failures >= MAX_RENEWALS) return { allowed: false, next: r };
  return { allowed: true, next: { failures: r.failures + 1, at: currentTime } };
}

// PICTURE_GRACE_SECONDS is how far a video's media time must move past where it started before the player checks that the
// browser shows a picture (decision 271).
export const PICTURE_GRACE_SECONDS = 2;

// noPicture says a video plays with no picture: its media time has moved PICTURE_GRACE_SECONDS past where it started, and
// the browser reports no picture size. A file with no video track and a file whose video the browser cannot decode look
// the same here, so the notice it leads to claims neither. It reads media time, not a clock.
export function noPicture(from: number, now: number, width: number, height: number): boolean {
  return now - from >= PICTURE_GRACE_SECONDS && width === 0 && height === 0;
}

// noFrames says a video has a picture size but the browser has decoded no frame at all: its media time has moved
// PICTURE_GRACE_SECONDS past where it started, the size is not 0 by 0 (that is noPicture's case), and the browser's count of
// decoded frames (getVideoPlaybackQuality) is still 0, from the start of the check and now. A video that decoded even one
// frame (a still or variable-frame-rate recording, a slideshow, audio with a cover image) is never moved, however long no
// new frame comes. A count that a new link reset cannot fire, since its baseline was above 0; after a seek a file that
// never decoded is still at 0. A count the browser does not give (null) never says so. It reads media time, not a clock;
// the caller counts again after every seek.
export function noFrames(
  from: number,
  now: number,
  framesFrom: number | null,
  framesNow: number | null,
  width: number,
  height: number,
): boolean {
  return (
    now - from >= PICTURE_GRACE_SECONDS &&
    width > 0 &&
    height > 0 &&
    framesFrom !== null &&
    framesNow !== null &&
    framesFrom === 0 &&
    framesNow === 0
  );
}

// Gate says which answer is the current one. A player asks for a link, the person may move on before the answer comes,
// and an answer for an earlier request must not reach the element.
export class Gate {
  private latest = 0;

  // begin starts a request and returns its number.
  begin(): number {
    return ++this.latest;
  }

  // current says whether the answer to a request is still wanted.
  current(id: number): boolean {
    return id === this.latest;
  }

  // cancel makes every request in flight stale: the person closed the player, or moved to another file.
  cancel(): void {
    this.latest++;
  }
}
