// SPDX-License-Identifier: AGPL-3.0-or-later

import { get, onUserReset, userWritable } from '../store';
import { ApiError } from '../apiError';
import { session, sessionChanged, sessionKey } from '../session';
import { listAccessRequests } from './api';
import { hashKey, readRecord, removeRecord, writeRecord } from './requestCountRecord';

// pendingRequests is how many access requests the caller may decide, or null before the first read. It is read
// when the shell starts and after a decision; it is never polled.
export const pendingRequests = userWritable<number | null>(null);

// The server lets one caller read the list in a burst and then once a second, and a 429 shows in the console. So the
// count is read at most every READ_GAP_MS per session, one read at a time, and not at all until a 429's Retry-After
// has passed (60 s when it names none, 300 s at most).
export const READ_GAP_MS = 30_000;
const DEFAULT_BACKOFF_MS = 60_000;
const MAX_BACKOFF_S = 300;

// mem is this page load's gap and back-off: the session they belong to, the last finished read and the back-off's end. The stored
// record (requestCountRecord.ts) holds the same across full loads and tabs.
let mem: { key: string; at: number; until: number } | null = null;
let flight: { key: string; promise: Promise<number | null> } | null = null;
let hashed: { key: string; s: string | null } | null = null;

async function hashOf(key: string): Promise<string | null> {
  if (hashed?.key === key) return hashed.s;
  const s = await hashKey(key);
  hashed = { key, s };
  return s;
}

const current = (): number | null => get(pendingRequests);

// clearRequestCountMemory forgets this page load's gap, back-off and read, and keeps the stored record: what a fresh load of the page starts from.
export function clearRequestCountMemory(): void {
  mem = null;
  flight = null;
  hashed = null;
}

// resetPendingRequests clears everything, the stored record too. For tests.
export function resetPendingRequests(): void {
  clearRequestCountMemory();
  removeRecord();
}

// A change of session clears the memory. The stored record goes only with a sign-out: at a boot the session changes from none to
// the restored one, and the record is what holds the gap across loads.
onUserReset(() => {
  clearRequestCountMemory();
  if (get(session) === null) removeRecord();
});

// held says what a call returns without a read: the count shown, when the gap or the back-off is on.
function held(key: string, force: boolean, now: number): boolean {
  if (mem === null || mem.key !== key) return false;
  if (now < mem.until) return true;
  return !force && now - mem.at >= 0 && now - mem.at < READ_GAP_MS;
}

// refreshPendingRequests reads the count. A caller who may decide none gets an empty list, and no count shows. Without force
// it sends nothing within READ_GAP_MS of the last read of this session; with force it still waits out a back-off.
export function refreshPendingRequests(opts?: { force?: boolean }): Promise<number | null> {
  const key = sessionKey(get(session));
  const force = opts?.force === true;
  if (flight?.key === key) return flight.promise;
  if (held(key, force, Date.now())) return Promise.resolve(current());
  const mine: { key: string; promise: Promise<number | null> } = { key, promise: Promise.resolve(null) };
  mine.promise = read(key, force).finally(() => {
    if (flight === mine) flight = null;
  });
  flight = mine;
  return mine.promise;
}

async function read(key: string, force: boolean): Promise<number | null> {
  const changed = sessionChanged();
  const s = await hashOf(key);
  if (changed()) return null;
  // Another load or tab of this session may have read, or been refused, a moment ago.
  const rec = s === null ? null : readRecord(s, Date.now());
  if (rec !== null) {
    mem = { key, at: Math.max(mem?.key === key ? mem.at : 0, rec.at), until: Math.max(mem?.key === key ? mem.until : 0, rec.until) };
    const now = Date.now();
    if (now < mem.until) return current();
    if (!force && now - rec.at >= 0 && now - rec.at < READ_GAP_MS) {
      pendingRequests.set(rec.n);
      return rec.n;
    }
  }
  const keep = (at: number, until: number, n: number) => {
    mem = { key, at, until };
    if (s !== null) writeRecord({ s, at, n, until });
  };
  try {
    const { items } = await listAccessRequests();
    if (changed()) return null;
    pendingRequests.set(items.length);
    keep(Date.now(), 0, items.length);
    return items.length;
  } catch (err) {
    if (changed()) return null;
    if (err instanceof ApiError && err.status === 429) {
      const until = Date.now() + (err.retryAfter > 0 ? Math.min(err.retryAfter, MAX_BACKOFF_S) * 1000 : DEFAULT_BACKOFF_MS);
      keep(mem?.key === key ? mem.at : 0, until, current() ?? 0);
      return current();
    }
    if (err instanceof ApiError) pendingRequests.set(null);
    return null;
  }
}

// setPendingRequests shows a count that a page has just read itself, and counts it as a finished read for the gap.
export function setPendingRequests(count: number): void {
  const key = sessionKey(get(session));
  pendingRequests.set(count);
  if (key === '') return;
  const until = mem?.key === key ? mem.until : 0;
  const at = Date.now();
  mem = { key, at, until };
  void hashOf(key).then((s) => {
    if (s !== null && mem?.key === key && mem.at === at) writeRecord({ s, at, n: count, until });
  });
}
