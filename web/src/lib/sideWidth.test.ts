// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from "vitest";
import { SIDE_MAX, SIDE_MIN, clampSide, clearSideWidth, parseSide, readSideWidth, sideMax, writeSideWidth } from "./sideWidth";

afterEach(() => {
  localStorage.clear();
  vi.restoreAllMocks();
});

describe("the sidebar's saved width", () => {
  it("keeps one width for each person, and clearing one leaves the other", () => {
    writeSideWidth("u1", 300);
    writeSideWidth("u2", 420);
    expect(readSideWidth("u1")).toBe(300);
    expect(readSideWidth("u2")).toBe(420);
    expect(readSideWidth("u3")).toBeNull();
    clearSideWidth("u1");
    expect(readSideWidth("u1")).toBeNull();
    expect(readSideWidth("u2")).toBe(420);
  });

  it("reads only a whole number of pixels inside the range", () => {
    for (const bad of [null, "", "abc", "300px", "-300", "3e2", "300.5", String(SIDE_MIN - 1), String(SIDE_MAX + 1), "99999"]) {
      expect(parseSide(bad), String(bad)).toBeNull();
    }
    expect(parseSide(String(SIDE_MIN))).toBe(SIDE_MIN);
    expect(parseSide(String(SIDE_MAX))).toBe(SIDE_MAX);
  });

  it("does not store a width outside the range", () => {
    writeSideWidth("u1", SIDE_MAX + 40);
    expect(localStorage.getItem("selfcloud.side.v1.u1")).toBeNull();
    writeSideWidth("u1", 301.4);
    expect(localStorage.getItem("selfcloud.side.v1.u1")).toBe("301");
  });

  it("clamps the width shown to the window", () => {
    expect(sideMax(1920)).toBe(SIDE_MAX);
    expect(sideMax(800)).toBe(400);
    expect(sideMax(400)).toBe(SIDE_MIN);
    expect(clampSide(500, 800)).toBe(400);
    expect(clampSide(100, 1920)).toBe(SIDE_MIN);
    expect(clampSide(333.6, 1920)).toBe(334);
  });

  it("works when storage is blocked", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    expect(readSideWidth("u1")).toBeNull();
    expect(() => writeSideWidth("u1", 300)).not.toThrow();
    expect(() => clearSideWidth("u1")).not.toThrow();
  });
});
