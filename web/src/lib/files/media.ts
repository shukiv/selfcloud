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

// MAX_RENEWALS is how many new links a player asks for in a row when playback has not moved on, for stalls. A failure
// needs no such count: a renewed link that fails before playback moves on is never renewed again.
export const MAX_RENEWALS = 3;

// PROGRESS_SECONDS is how far playback must move past a place for it to count as progress.
export const PROGRESS_SECONDS = 1;

export type MediaVerdict = "renew" | "unsupported" | "error";

// isFresh says whether a link is fresh: received less than half its life ago. `at` is performance.now() when the link's
// answer arrived and `ttl` is the life the server granted, in seconds. The age is measured on this browser's monotonic
// clock from the answer's arrival, so it trails the server's age only by the answer's transit time; half the life leaves
// that margin. A link under 60 s, or with no known ttl (a visitor's link, which asks for none), is never fresh, so the
// single renewal applies to it. The server's expires_at is never read.
export function isFresh(at: number | undefined, ttl: number | undefined, now: number): boolean {
  return at !== undefined && ttl !== undefined && ttl >= 60 && now - at < ttl * 500;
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
