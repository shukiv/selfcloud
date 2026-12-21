// SPDX-License-Identifier: AGPL-3.0-or-later

import { writable } from "../store";
import type { Me } from "../types";
import { identify, inspect, type Copy, type Current } from "./store";

export const copies = writable(new Map<string, Copy>());
export const available = writable(false);
export const enabled = writable(false);
export const progress = writable<{ id: string; name: string; percent: number } | null>(null);
let days: number | undefined;
let disabled = false;
let requests = new AbortController();

export function lifetime() { return requests.signal; }
let active: Current | undefined;
let stop: (() => void) | undefined;
let generation = 0;
let checks: Promise<void> = Promise.resolve();

// checked is the check under way (or the last one), so a caller can wait for it.
export function checked() {
  return checks;
}

export function current() {
  return active;
}

export function supported() {
  try { return !!globalThis.indexedDB; } catch { return false; }
}

function reset() {
  generation++;
  requests.abort();
  requests = new AbortController();
  stop?.();
  stop = undefined;
  active = undefined;
  available.set(false);
  copies.set(new Map());
  progress.set(null);
}

export async function wipe() {
  reset();
  if (supported()) await identify(null).catch(() => undefined);
}

// A failed info request says nothing about the switch. Expiry still uses the last saved setting.
export async function configure(on: boolean | undefined, maxDays?: number) {
  if (on !== undefined) enabled.set(on);
  if (!supported()) return;
  if (on !== undefined) disabled = !on;
  if (on === false) {
    days = undefined;
    await wipe();
    return;
  }
  if (on) days = maxDays && Number.isInteger(maxDays) && maxDays > 0 && maxDays <= 365 ? maxDays : 30;
  else await inspect().catch(() => undefined);
}

export async function refresh(who: Current) {
  const list = await inspect(who);
  if (active === who) copies.set(new Map(list.map(row => [row.id, row])));
  return list;
}

export async function start(me: Me) {
  if (!supported()) return;
  if (disabled) return;
  if (!me.account) return wipe();
  reset();
  const token = generation;
  try {
    const who = await identify({ accountId: me.account.id, userId: me.user.id }, days);
    if (!who || token !== generation) return;
    active = who;
    await refresh(who);
    if (active !== who) return;
    const worker = navigator.serviceWorker;
    const control = () => available.set(!!worker?.controller);
    control();
    worker?.addEventListener?.("controllerchange", control);
    let checking = false;
    let last = 0;
    // navigator.onLine can say false while the server answers (a host with no default route). A check made
    // with no connection fails and changes nothing, so it is not gated on the flag.
    const check = () => {
      if (checking || active !== who) return;
      checking = true;
      last = Date.now();
      checks = (async () => {
        try {
          const { checkAndResume } = await import("./download");
          if (active === who) await checkAndResume(who);
        } catch { /* Retry at the next check. */ }
        finally { checking = false; }
      })();
    };
    const due = () => {
      if (!document.hidden && Date.now() - last >= 3_600_000) void check();
    };
    const timer = window.setInterval(due, 60_000);
    document.addEventListener("visibilitychange", due);
    window.addEventListener("online", check);
    stop = () => {
      worker?.removeEventListener?.("controllerchange", control);
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", due);
      window.removeEventListener("online", check);
    };
    check();
  } catch {
    if (token === generation) reset();
  }
}
