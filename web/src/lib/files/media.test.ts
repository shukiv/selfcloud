// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";
import { Gate, MAX_RENEWALS, NO_RENEWALS, PICTURE_GRACE_SECONDS, afterProgress, isFresh, mediaVerdict, noPicture, takeRenewal } from "./media";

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
