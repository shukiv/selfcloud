// SPDX-License-Identifier: AGPL-3.0-or-later

import { ApiError } from "../apiError";
import { baseType } from "../files/kind";
import { seg } from "../http/seg";
import { get } from "../store";
import { copies, current, lifetime, progress, refresh } from "./lifecycle";
import { sessionFetch } from "./sessionFetch";
import { append, begin, change, CHUNK, inspect, type Copy, type Current, type FileInfo } from "./store";
import { playable } from "./types";

export class SpaceError extends Error {
  constructor(readonly size: number, readonly free: number) { super("quota"); }
}

export async function checkSpace(size: number) {
  const estimate = await navigator.storage?.estimate?.();
  if (estimate?.quota === undefined || estimate.usage === undefined) return;
  const free = Math.max(0, estimate.quota - estimate.usage);
  if (size > free * 0.9) throw new SpaceError(size, free);
}

type Checked = { etag: string; size: number; mime_type: string };
async function versions(ids: string[]): Promise<Record<string, Checked> | undefined> {
  try {
    const res = await sessionFetch(`/api/v1/nodes/check?ids=${ids.map(seg).join(",")}`, {
      cache: "no-store", credentials: "same-origin", signal: AbortSignal.timeout(60_000),
    });
    if (res.status !== 200) return;
    const { items } = await res.json();
    if (items && typeof items === "object" && !Array.isArray(items)) return items;
  } catch { /* A failed batch says nothing about access. */ }
}

export async function checkAndResume(who: Current) {
  const rows = await inspect(who);
  for (let i = 0; i < rows.length && current() === who; i += 100) {
    const batch = rows.slice(i, i + 100);
    const items = await versions(batch.map(row => row.id));
    if (!items || current() !== who) continue;
    await Promise.all(batch.map(file => change(who, file.id, row => {
      if (!row || row.keptAt !== file.keptAt || row.etag !== file.etag) return;
      if (!Object.hasOwn(items, file.id)) return null;
      const item = items[file.id];
      if (typeof item?.etag !== "string") return;
      return { ...row, checkedAt: Date.now(), outOfDate: item.etag !== row.etag };
    })));
  }
  if (current() !== who) return;
  const list = await refresh(who);
  for (const row of list) {
    if (!row.complete && !row.missing) void enqueue(who, row, row).catch(() => undefined);
  }
}

export async function remove(id: string) {
  const who = current();
  if (!who) return;
  await change(who, id, () => null);
  await refresh(who);
}

// removeAll drops the copies this person has on this device, in one go, and reads the list once at the end.
export async function removeAll() {
  const who = current();
  if (!who) return;
  for (const id of [...get(copies).keys()]) await change(who, id, () => null);
  await refresh(who);
}

async function latest(file: FileInfo): Promise<FileInfo> {
  const item = (await versions([file.id]))?.[file.id];
  if (!item) throw new Error("unavailable");
  return { id: file.id, name: file.name, etag: item.etag, size: item.size, mime: baseType(item.mime_type) };
}

// refusal turns a 403 on the content request into the ApiError api() would raise (code and details from the server's
// envelope), so the page can say why. A body that is not the envelope gives an empty code.
async function refusal(res: Response) {
  let env: { error?: { code?: unknown; details?: unknown } } | null = null;
  try { env = await res.json(); } catch { await res.body?.cancel().catch(() => undefined); }
  const raw = env?.error?.details;
  return new ApiError(403, typeof env?.error?.code === "string" ? env.error.code : "",
    typeof raw === "object" && raw !== null ? raw as Record<string, unknown> : {}, 0);
}

async function download(who: Current, file: FileInfo, previous?: Copy) {
  if (current() !== who || !/^[a-z0-9_]+$/.test(file.id)) return;
  if (previous?.outOfDate) file = await latest(file);
  while (current() === who) {
    if (!playable(file.mime) || !file.etag || !Number.isSafeInteger(file.size) || file.size < 0) throw new Error("format");
    // The pieces already stored count in the browser's usage, so a resume asks only for the rest.
    const kept = previous && !previous.missing && previous.etag === file.etag && previous.size === file.size ? previous.chunks * CHUNK : 0;
    await checkSpace(Math.max(0, file.size - kept));
    if (current() !== who) return;
    let row = await begin(who, file, previous);
    if (!row || current() !== who) return;
    await refresh(who);
    while (row && !row.complete && current() === who) {
      const from = row.chunks * CHUNK;
      const to = Math.min(row.size, from + CHUNK) - 1;
      progress.set({ id: row.id, name: row.name, percent: Math.floor(100 * from / row.size) });
      const res = await sessionFetch(`/api/v1/nodes/${seg(row.id)}/content`, {
        cache: "no-store", credentials: "same-origin", redirect: "error", signal: lifetime(),
        headers: { Range: `bytes=${from}-${to}`, "If-Match": row.etag },
      });
      if (current() !== who) return;
      if (res.status === 412) {
        await res.body?.cancel();
        file = await latest(row);
        if (file.etag === row.etag) throw new Error("unchanged");
        previous = row;
        break;
      }
      if (res.status === 403) throw await refusal(res);
      const valid = res.status === 206
        ? res.headers.get("Content-Range") === `bytes ${from}-${to}/${row.size}`
        : res.status === 200 && from === 0 && to + 1 === row.size;
      if (!valid || res.headers.get("ETag") !== row.etag) {
        await res.body?.cancel();
        throw new Error("content");
      }
      const piece = await res.blob();
      if (piece.size !== to - from + 1) throw new TypeError("incomplete");
      row = await append(who, row, piece, res.headers.get("Last-Modified") ?? undefined);
    }
    if (!row || row.complete) return;
  }
}

// A dropped connection leaves a resumable row. Retry after a brief interruption even if the browser
// still considers itself online. Longer outages resume on the online event or the next start.
let tail = Promise.resolve();
const pending = new Map<string, Promise<void>>();
export function enqueue(who: Current, file: FileInfo, previous?: Copy) {
  const key = who.epoch + "/" + file.id;
  const existing = pending.get(key);
  if (existing) return existing;
  const work = tail.then(async () => {
    try {
      await download(who, file, previous);
    } catch (err) {
      if (!(err instanceof TypeError) || current() !== who) throw err;
      window.setTimeout(() => {
        if (current() === who && navigator.onLine) void checkAndResume(who).catch(() => undefined);
      }, 10_000);
      throw err;
    } finally {
      pending.delete(key);
      if (current() === who) {
        if (get(progress)?.id === file.id) progress.set(null);
        await refresh(who);
      }
    }
  });
  pending.set(key, work);
  tail = work.catch(() => undefined);
  return work;
}
