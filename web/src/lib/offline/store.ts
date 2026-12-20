// SPDX-License-Identifier: AGPL-3.0-or-later

// The worker opens this same schema read-only for playback (public/sw.js).
export const CHUNK = 8 * 1024 * 1024;
export const DAY = 86_400_000;
export interface Owner {
  accountId: string;
  userId: string;
}

export interface Current extends Owner {
  maxDays: number;
  // Invalidates work still in flight in another tab, even on sign-out and back in as the same person.
  epoch: string;
}

export interface FileInfo {
  id: string;
  name: string;
  mime: string;
  etag: string;
  size: number;
}

export interface Copy extends FileInfo, Owner {
  keptAt: number;
  checkedAt: number;
  chunks: number;
  complete: boolean;
  outOfDate: boolean;
  missing?: boolean;
  lastModified?: string;
}

function result<T>(request: IDBRequest<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

function same(a: Owner | undefined, b: Owner): boolean {
  return a?.userId === b.userId && a.accountId === b.accountId;
}

function keys(id: string) {
  return IDBKeyRange.bound([id, 0], [id, Number.MAX_SAFE_INTEGER]);
}

// No network awaits inside a transaction. The index and each whole piece commit together.
async function write<T>(run: (files: IDBObjectStore, chunks: IDBObjectStore, meta: IDBObjectStore, current?: Current) => Promise<T>): Promise<T> {
  const open = indexedDB.open("selfcloud-offline", 1);
  open.onupgradeneeded = () => {
    for (const name of ["files", "chunks", "meta"]) open.result.createObjectStore(name);
  };
  const db = await result(open);
  try {
    const tx = db.transaction(["files", "chunks", "meta"], "readwrite");
    const done = new Promise<void>((resolve, reject) => {
      tx.oncomplete = () => resolve();
      tx.onabort = () => reject(tx.error);
    });
    const meta = tx.objectStore("meta");
    try {
      const value = await run(tx.objectStore("files"), tx.objectStore("chunks"), meta, await result(meta.get("current")));
      await done;
      return value;
    } catch (err) {
      try { tx.abort(); } catch { /* already aborted */ }
      await done.catch(() => undefined);
      throw err;
    }
  } finally {
    db.close();
  }
}

// The first request removes the worker's authority. A switch replaces it only after clearing both stores.
export function identify(owner: Owner | null, maxDays?: number): Promise<Current | undefined> {
  return write(async (files, chunks, meta, current) => {
    const keep = owner && same(current, owner);
    if (!keep) {
      await result(meta.delete("current"));
      files.clear();
      chunks.clear();
    }
    if (!owner || !maxDays) return;
    const next = { ...owner, maxDays, epoch: keep && current ? current.epoch : crypto.randomUUID() };
    meta.put(next, "current");
    return next;
  });
}

// expiredCopy reports whether a copy is past its age limit at now. Fail closed: a missing or non-numeric date or limit
// counts as expired. The worker's offline-rules.js keeps the same rule, and rules.test.ts holds the two together.
export function expiredCopy(row: Pick<Copy, "checkedAt">, current: Pick<Current, "maxDays">, now = Date.now()): boolean {
  return !Number.isFinite(row.checkedAt) || !Number.isFinite(current.maxDays) ||
    row.checkedAt <= now - current.maxDays * DAY;
}

export function inspect(who?: Current, now = Date.now()): Promise<Copy[]> {
  return write(async (files, chunks, _meta, current) => {
    if (!current || (who && current.epoch !== who.epoch)) return [];
    const all: Copy[] = await result(files.getAll());
    const records: Copy[] = [];
    for (const row of all) {
      if (!same(row, current) || expiredCopy(row, current, now)) {
        files.delete(row.id);
        chunks.delete(keys(row.id));
        continue;
      }
      if (row.chunks && await result(chunks.count(keys(row.id))) !== row.chunks) {
        chunks.delete(keys(row.id));
        row.complete = false;
        row.missing = true;
        row.chunks = 0;
        files.put(row, row.id);
      }
      records.push(row);
    }
    return records;
  });
}

// Check the current owner and the latest record again inside every write. A late piece or check may
// never recreate a removed file, overwrite a newer download, or populate a signed-out browser.
export function change(who: Current, id: string, update: (row?: Copy) => Copy | null | undefined,
  piece?: Blob): Promise<Copy | undefined> {
  return write(async (files, chunks, _meta, current) => {
    if (!current || current.epoch !== who.epoch || !same(current, who)) return;
    const old: Copy | undefined = await result(files.get(id));
    const next = update(old);
    if (next === undefined) return;
    if (next === null || next.chunks === 0) chunks.delete(keys(id));
    if (next === null) {
      files.delete(id);
      return;
    }
    if (piece) chunks.put(piece, [id, next.chunks - 1]);
    files.put(next, id);
    return next;
  });
}

export function begin(who: Current, file: FileInfo, previous?: Copy) {
  return change(who, file.id, (row) => {
    if (previous && row?.keptAt !== previous.keptAt) return;
    if (row && !row.missing && row.etag === file.etag && row.size === file.size) return row;
    const now = Date.now();
    return { id: file.id, mime: file.mime, name: file.name, size: file.size, etag: file.etag, accountId: who.accountId, userId: who.userId, keptAt: now, checkedAt: now,
      chunks: 0, complete: file.size === 0, outOfDate: false };
  });
}

export function append(who: Current, file: Copy, blob: Blob, lastModified?: string) {
  return change(who, file.id, (row) => {
    if (!row || row.complete || row.missing || row.keptAt !== file.keptAt || row.etag !== file.etag ||
        row.chunks !== file.chunks || blob.size !== Math.min(CHUNK, row.size - row.chunks * CHUNK)) return;
    const chunks = row.chunks + 1;
    return { ...row, chunks, lastModified, complete: chunks * CHUNK >= row.size };
  }, blob);
}
