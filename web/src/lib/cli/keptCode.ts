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

// takeCode gives the code kept for this person and removes it, so it fills the field once. An absent, unreadable, too
// old, or another person's entry gives null; every entry is removed all the same.
export function takeCode(user: string, now: number = Date.now()): string | null {
  let raw: string | null;
  try {
    raw = window.sessionStorage.getItem(KEY);
  } catch {
    return null;
  }
  if (raw === null) return null;
  try {
    window.sessionStorage.removeItem(KEY);
  } catch {
    // A store that refuses a removal keeps its entry; it is still this tab's own code, and the next read drops it.
  }
  try {
    const v = JSON.parse(raw) as Partial<Kept> | null;
    if (
      typeof v !== "object" ||
      v === null ||
      typeof v.code !== "string" ||
      v.code === "" ||
      typeof v.at !== "number" ||
      typeof v.user !== "string" ||
      v.user === ""
    ) {
      return null;
    }
    if (v.user !== user) return null;
    if (!Number.isFinite(v.at) || now - v.at > MAX_AGE_MS) return null;
    return v.code;
  } catch {
    return null;
  }
}
