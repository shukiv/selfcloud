// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";
import { clamp, nextStep, panClamp, prevStep, zoomAt } from "./zoom";

describe("image zoom math", () => {
  it("steps up and down from exact and odd percentages", () => {
    expect(nextStep(100)).toBe(150);
    expect(nextStep(117)).toBe(150);
    expect(prevStep(117)).toBe(100);
    expect(prevStep(75)).toBe(50);
  });

  it("clamps the fit floor and 800 percent ceiling", () => {
    expect(clamp(0.01, 0.23, 8)).toBe(0.23);
    expect(clamp(20, 0.23, 8)).toBe(8);
    expect(prevStep(10, 23)).toBe(23);
    expect(nextStep(800)).toBe(800);
  });

  it("keeps the point under the pointer stationary while zooming", () => {
    const point = { x: 250, y: 175 };
    const oldPan = { x: 20, y: -15 };
    const nextPan = zoomAt(point, oldPan, 1, 2, { x: 400, y: 300 });
    expect((point.x - 400 - oldPan.x) / 1).toBe((point.x - 400 - nextPan.x) / 2);
    expect((point.y - 300 - oldPan.y) / 1).toBe((point.y - 300 - nextPan.y) / 2);
  });

  it("clamps pan to the rendered image bounds", () => {
    expect(panClamp({ x: 900, y: -900 }, { x: 1200, y: 800 }, { x: 600, y: 400 })).toEqual({ x: 300, y: -200 });
    expect(panClamp({ x: 20, y: -20 }, { x: 200, y: 200 }, { x: 600, y: 400 })).toEqual({ x: 0, y: 0 });
  });
});
