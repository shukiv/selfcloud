// SPDX-License-Identifier: AGPL-3.0-or-later

// The desktop sidebar's width (sr1): the person drags its edge, and the width is kept in the browser under the person's own
// id, as the tree's open folders are. The stored value is kept as it was set; the width shown is clamped to the window of the
// moment, so a narrow window does not lose a wider choice. Storage can be blocked, so every access is guarded.
export const SIDE_MIN = 264;
export const SIDE_MAX = 560;
// One arrow key moves the edge this far.
export const SIDE_STEP = 16;

const key = (user: string): string => `selfcloud.side.v1.${user}`;

// sideMax is the widest the sidebar may be in a window this wide: half the window, at most SIDE_MAX, never below SIDE_MIN.
export function sideMax(windowWidth: number): number {
  return Math.max(SIDE_MIN, Math.min(SIDE_MAX, Math.floor(windowWidth / 2)));
}

export function clampSide(px: number, windowWidth: number): number {
  return Math.min(Math.max(Math.round(px), SIDE_MIN), sideMax(windowWidth));
}

// parseSide accepts only a whole number of pixels inside the fixed range; anything else is no choice.
export function parseSide(raw: string | null): number | null {
  if (raw === null || !/^\d{1,4}$/.test(raw)) return null;
  const n = Number(raw);
  return n >= SIDE_MIN && n <= SIDE_MAX ? n : null;
}

export function readSideWidth(user: string): number | null {
  try {
    return parseSide(window.localStorage.getItem(key(user)));
  } catch {
    return null;
  }
}

export function writeSideWidth(user: string, px: number): void {
  const n = parseSide(String(Math.round(px)));
  if (n === null) return;
  try {
    window.localStorage.setItem(key(user), String(n));
  } catch {
    // Not saved; the width lasts for this page.
  }
}

export function clearSideWidth(user: string): void {
  try {
    window.localStorage.removeItem(key(user));
  } catch {
    // Nothing to clear.
  }
}
