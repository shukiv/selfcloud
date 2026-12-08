// SPDX-License-Identifier: AGPL-3.0-or-later

export const ZOOM_STEPS = [10, 25, 50, 75, 100, 150, 200, 300, 400, 600, 800] as const;

export type Point = { x: number; y: number };
export type Pan = Point;

export function clamp(value: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, value));
}

export function nextStep(percent: number): number {
  return ZOOM_STEPS.find((step) => step > percent + 1e-7) ?? 800;
}

export function prevStep(percent: number, floor = 10): number {
  for (let i = ZOOM_STEPS.length - 1; i >= 0; i -= 1) {
    if (ZOOM_STEPS[i] < percent - 1e-7) return Math.max(floor, ZOOM_STEPS[i]);
  }
  return floor;
}

// Keep the image point under a screen point stationary as scale changes. Pan is measured from the
// image's centred position, and point from the stage's top-left corner.
export function zoomAt(point: Point, pan: Pan, oldScale: number, newScale: number, center: Point): Pan {
  const ratio = newScale / oldScale;
  return {
    x: point.x - center.x - (point.x - center.x - pan.x) * ratio,
    y: point.y - center.y - (point.y - center.y - pan.y) * ratio,
  };
}

// The picture may be panned until one edge reaches the stage edge, but never far enough to expose
// an empty gap. image is the rendered image size and stage is the available stage size.
export function panClamp(pan: Pan, image: Point, stage: Point): Pan {
  const maxX = Math.max(0, (image.x - stage.x) / 2);
  const maxY = Math.max(0, (image.y - stage.y) / 2);
  return { x: clamp(pan.x, -maxX, maxX) || 0, y: clamp(pan.y, -maxY, maxY) || 0 };
}
