// SPDX-License-Identifier: AGPL-3.0-or-later

// The rules a kept copy must meet (public/offline-rules.js) run in a bare scope, as the worker and the offline page load
// them. The expiry rule is held together with the store's: a copy the store would delete must not be served, and the
// worker must not refuse one the store keeps.

import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { runInNewContext } from "node:vm";
import { describe, expect, it } from "vitest";
import { DAY, expiredCopy, type Copy, type Current } from "./store";

const SOURCE = readFileSync(resolve(process.cwd(), "public/offline-rules.js"), "utf8");
const PIECE = 8 * 1024 * 1024;
const NOW = 1_700_000_000_000;

interface Rules {
  servable(file: unknown, current: unknown, id: unknown, now: number): boolean;
  expired(file: unknown, current: unknown, now?: number): boolean;
}

function loadRules(): Rules {
  const self: { selfcloudOffline?: Rules } = {};
  runInNewContext(SOURCE, { self });
  const rules = self.selfcloudOffline;
  if (!rules) throw new Error("offline-rules.js set no rules");
  return rules;
}

const owner = { userId: "usr_a", accountId: "acc_a" };
const current = { ...owner, maxDays: 30, epoch: "one" };

function copy(over: Record<string, unknown> = {}): Copy {
  return {
    id: "nod_a", name: "tone.ogg", mime: "audio/ogg", etag: '"1"', size: 10,
    keptAt: NOW, checkedAt: NOW, chunks: 1, complete: true, outOfDate: false, ...owner, ...over,
  } as Copy;
}

describe("servable", () => {
  const rules = loadRules();

  it("serves a complete copy of the current person", () => {
    expect(rules.servable(copy(), current, "nod_a", NOW)).toBe(true);
  });

  it.each([
    ["another user's copy", copy({ userId: "usr_b" }), current],
    ["another account's copy", copy({ accountId: "acc_b" }), current],
    ["an incomplete copy", copy({ complete: false }), current],
    ["a text/html copy", copy({ mime: "text/html" }), current],
    ["an image/svg+xml copy", copy({ mime: "image/svg+xml" }), current],
    ["a wrong chunk count", copy({ chunks: 2 }), current],
  ])("refuses %s", (_name, row, who) => {
    expect(rules.servable(row, who, "nod_a", NOW)).toBe(false);
  });

  it("refuses a copy whose id is not the id asked for", () => {
    expect(rules.servable(copy(), current, "nod_b", NOW)).toBe(false);
  });

  it.each([
    ["a missing current record", null],
    ["a current record with no user", { accountId: "acc_a", maxDays: 30 }],
    ["a current record with an empty user", { userId: "", accountId: "acc_a", maxDays: 30 }],
    ["a current record with no account", { userId: "usr_a", maxDays: 30 }],
    ["a current record with no age limit", { ...owner }],
  ])("refuses a copy with %s", (_name, who) => {
    expect(rules.servable(copy(), who, "nod_a", NOW)).toBe(false);
  });

  it("accepts a copy of zero bytes with no pieces and the accepted types", () => {
    expect(rules.servable(copy({ size: 0, chunks: 0 }), current, "nod_a", NOW)).toBe(true);
    for (const mime of ["application/pdf", "application/epub+zip", "video/webm", "audio/ogg"]) {
      expect(rules.servable(copy({ mime }), current, "nod_a", NOW), mime).toBe(true);
    }
  });

  it("accepts a copy of exactly one piece", () => {
    expect(rules.servable(copy({ size: PIECE, chunks: 1 }), current, "nod_a", NOW)).toBe(true);
  });
});

describe("the expiry rule, held together with the store's", () => {
  const rules = loadRules();
  const at = (checkedAt: unknown, maxDays: unknown) => ({ checkedAt, maxDays });

  it.each([
    ["fresh", at(NOW, 30)],
    ["exactly at the limit", at(NOW - 30 * DAY, 30)],
    ["past it", at(NOW - 30 * DAY - 1, 30)],
    ["a missing checkedAt", at(undefined, 30)],
    ["a string checkedAt", at(String(NOW), 30)],
    ["a NaN maxDays", at(NOW, NaN)],
    ["an Infinity maxDays", at(NOW, Infinity)],
  ])("%s", (_name, values) => {
    const row = copy(values as Record<string, unknown>);
    const who = { ...current, maxDays: values.maxDays } as unknown as Current;
    expect(rules.servable(row, who, row.id, NOW)).toBe(!expiredCopy(row, who, NOW));
    expect(rules.expired(row, who, NOW)).toBe(expiredCopy(row, who, NOW));
  });

  it("has the same answer for every case in the table", () => {
    const cases = [
      at(NOW, 30), at(NOW - 30 * DAY, 30), at(NOW - 30 * DAY - 1, 30),
      at(undefined, 30), at(String(NOW), 30), at(NOW, NaN), at(NOW, Infinity),
    ];
    for (const values of cases) {
      const row = copy(values as Record<string, unknown>);
      const who = { ...current, maxDays: values.maxDays } as unknown as Current;
      expect(rules.servable(row, who, row.id, NOW)).toBe(!expiredCopy(row, who, NOW));
    }
  });
});
