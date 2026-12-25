// SPDX-License-Identifier: AGPL-3.0-or-later

// The stored record of the waiting-requests count: when it was last read and until when a 429 holds it, kept in localStorage so the
// gap and the back-off hold across full loads and tabs of one session. This module imports nothing from api, so api can remove the
// record when a session ends. Nothing here throws: a missing or refusing storage, or a broken record, means no record.

export const STORE_KEY = 'selfcloud.requestCount';

// A time further ahead than this is not a real read or back-off (the longest back-off is 300 s): the record is broken.
export const MAX_AHEAD_MS = 300_000;

export interface CountRecord {
  s: string; // hex SHA-256 of the session's key, never the key or the token
  at: number; // the last finished read, epoch ms
  n: number; // its count
  until: number; // the back-off's end, epoch ms; 0 for none
}

// hashKey is the lowercase hex SHA-256 of key, or null where crypto.subtle is missing (a plain-http address) or fails.
export async function hashKey(key: string): Promise<string | null> {
  try {
    const bytes = new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(key)));
    return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
  } catch {
    return null;
  }
}

const num = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);

// readRecord returns the stored record when it belongs to session s, has the right shape and holds no time far in the future.
export function readRecord(s: string, now: number): CountRecord | null {
  try {
    const r: unknown = JSON.parse(localStorage.getItem(STORE_KEY) ?? 'null');
    if (typeof r !== 'object' || r === null) return null;
    const o = r as { [k: string]: unknown };
    if (o.s !== s || !num(o.at) || !num(o.n) || !num(o.until)) return null;
    if (o.n < 0 || o.at < 0 || o.until < 0 || o.at > now + MAX_AHEAD_MS || o.until > now + MAX_AHEAD_MS) return null;
    return { s, at: o.at, n: o.n, until: o.until };
  } catch {
    return null;
  }
}

export function writeRecord(r: CountRecord): void {
  try {
    localStorage.setItem(STORE_KEY, JSON.stringify(r));
  } catch {
    // A storage that refuses leaves the page's own memory.
  }
}

export function removeRecord(): void {
  try {
    localStorage.removeItem(STORE_KEY);
  } catch {
    // Nothing to remove in a storage that refuses.
  }
}
