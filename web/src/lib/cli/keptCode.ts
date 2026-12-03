// SPDX-License-Identifier: AGPL-3.0-or-later

// The terminal code a person typed, kept in this tab while a session ends and the same person signs in again (decision
// 244). The code is never in the address, so the sign-in return cannot carry it; the tab carries it instead. It is kept
// for the person who typed it under one key and read once: the approval page fills it for that same person and forgets
// it. A code kept for another person, or for longer than ten minutes, is dropped unread.

const KEY = "selfcloud.cli.code";
const MAX_AGE_MS = 10 * 60_000;

interface Kept {
  code: string;
  at: number;
  user: string;
}

// keepCode stores the typed code for this tab and the person who typed it. With no signed-in person it keeps nothing; a
// store that refuses or is full just means the code is not kept.
export function keepCode(code: string, user: string): void {
  if (user === "") return;
  try {
    const rec: Kept = { code, at: Date.now(), user };
    window.sessionStorage.setItem(KEY, JSON.stringify(rec));
  } catch {
    // Nothing else changes: the person types the code again after signing in.
  }
}

// readCode gives the code kept for this person without removing it, so a remount of the page reads it again. An absent,
// unreadable, too old, or another person's entry gives null, and such an entry is removed.
export function readCode(user: string, now: number = Date.now()): string | null {
  let raw: string | null;
  try {
    raw = window.sessionStorage.getItem(KEY);
  } catch {
    return null;
  }
  if (raw === null) return null;
  try {
    const v = JSON.parse(raw) as Partial<Kept> | null;
    if (
      typeof v !== "object" ||
      v === null ||
      typeof v.code !== "string" ||
      v.code === "" ||
      typeof v.at !== "number" ||
      typeof v.user !== "string" ||
      v.user === "" ||
      v.user !== user ||
      !Number.isFinite(v.at) ||
      now - v.at > MAX_AGE_MS
    ) {
      dropCode();
      return null;
    }
    return v.code;
  } catch {
    dropCode();
    return null;
  }
}

// dropCode forgets the kept code: the person sent it, changed the field, or left the page.
export function dropCode(): void {
  try {
    window.sessionStorage.removeItem(KEY);
  } catch {
    // A store that refuses a removal keeps its entry; the next read still drops it for a person it is not for, and the
    // ten-minute limit bounds it.
  }
}
