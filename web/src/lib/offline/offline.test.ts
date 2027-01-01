// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { memoryDB, ranges } from "../../test/offlineDB";
import { api } from "../api";
import { ApiError } from "../apiError";
import { loadInfo, loadMe, signOut } from "../auth";
import { SIGNOUT_CHANNEL } from "../code/unsaved";
import { servesBytes } from "../files/media";
import { session, setMe } from "../session";
import { get } from "../store";
import type { Me } from "../types";
import { checkAndResume, checkSpace, enqueue, removeAll } from "./download";
import { checked, configure, copies, current, refresh, start, wipe } from "./lifecycle";
import { offlineCopy, offlineURL } from "./playback";
import { sessionFetch } from "./sessionFetch";
import { append, begin, change, CHUNK, DAY, inspect, type Current } from "./store";

const file = { id: "nod_a", name: "file.pdf", size: 4, mime: "application/pdf", etag: '"1"' };
const me = { account: { id: "acc_a" }, user: { id: "usr_a" }, csrf_token: "one" } as Me;
let db: ReturnType<typeof memoryDB>;
let who: Current;
const network = vi.fn<typeof fetch>();

beforeEach(async () => {
  db = memoryDB();
  vi.stubGlobal("indexedDB", db.indexedDB);
  vi.stubGlobal("IDBKeyRange", ranges);
  vi.stubGlobal("fetch", network.mockReset());
  Object.defineProperty(navigator, "serviceWorker", { configurable: true, value: { controller: { postMessage() {} } } });
  vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
  await configure(true, 2);
  setMe(me);
  await start(me);
  await checked();
  who = current()!;
});

afterEach(async () => {
  await wipe();
  session.set(null);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  Reflect.deleteProperty(navigator, "serviceWorker");
  Reflect.deleteProperty(navigator, "storage");
});

async function keep() {
  const row = await begin(who, file);
  const done = await append(who, row!, new Blob(["abcd"]));
  await refresh(who);
  expect(done?.complete).toBe(true);
  return done!;
}

function empty() {
  expect(db.meta.data.size).toBe(0);
  expect(db.chunks.data.size).toBe(0);
  expect(db.files.data.size).toBe(0);
}

describe("offline files", () => {
  it("commits only whole chunks, resumes the last piece on a new start and completes", async () => {
    const big = { ...file, size: CHUNK + 4 };
    const row = await begin(who, big);
    expect(row).toMatchObject({ chunks: 0, complete: false });
    expect(await append(who, row!, new Blob(["short"]))).toBeUndefined();
    await append(who, row!, new Blob([new Uint8Array(CHUNK)]));
    expect((await inspect(who))[0]).toMatchObject({ chunks: 1, complete: false });
    // A new start (a reload) checks the copy, then fetches only the missing piece.
    network.mockResolvedValueOnce(Response.json({ items: { nod_a: { etag: file.etag, size: big.size, mime_type: file.mime } } }))
      .mockResolvedValueOnce(new Response("abcd", { status: 206,
        headers: { ETag: file.etag, "Content-Range": `bytes ${CHUNK}-${CHUNK + 3}/${big.size}` } }));
    await start(me);
    await vi.waitFor(async () => expect((await inspect())[0]).toMatchObject({ chunks: 2, complete: true }));
    expect(network).toHaveBeenCalledTimes(2);
    expect(network).toHaveBeenLastCalledWith("/api/v1/nodes/nod_a/content", expect.objectContaining({
      headers: { Range: `bytes=${CHUNK}-${CHUNK + 3}`, "If-Match": file.etag }, credentials: "same-origin",
    }));
    expect(db.chunks.data.size).toBe(2);
  });

  it("restarts with a new tag and size on 412", async () => {
    network.mockResolvedValueOnce(new Response(null, { status: 412 }))
      .mockResolvedValueOnce(Response.json({ items: { nod_a: { etag: '"2"', size: 3, mime_type: file.mime } } }))
      .mockResolvedValueOnce(new Response("abc", { status: 206, headers: { ETag: '"2"', "Content-Range": "bytes 0-2/3" } }));
    await enqueue(who, file);
    expect(network.mock.calls[2][1]?.headers).toEqual({ Range: "bytes=0-2", "If-Match": '"2"' });
    expect((await inspect())[0]).toMatchObject({ chunks: 1, complete: true, etag: '"2"', size: 3 });
  });

  it("fails with the server's refusal when a 403 names the no-download rule", async () => {
    network.mockResolvedValueOnce(Response.json({ error: { code: "download_restricted", details: { a: 1 } } }, { status: 403 }));
    const err = await enqueue(who, file).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 403, code: "download_restricted", details: { a: 1 } });
    expect(await inspect()).toMatchObject([{ chunks: 0, complete: false }]);
  });

  it("fails with an empty code when a 403 body is not the error envelope", async () => {
    network.mockResolvedValueOnce(new Response("<html>no</html>", { status: 403 }));
    const err = await enqueue(who, file).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 403, code: "", details: {}, retryAfter: 0 });
  });

  it("refuses over 90 percent of free space with both numbers before starting", async () => {
    Object.defineProperty(navigator, "storage", { configurable: true, value: { estimate: async () => ({ quota: 120, usage: 20 }) } });
    await expect(checkSpace(90)).resolves.toBeUndefined();
    await expect(enqueue(who, { ...file, size: 91 })).rejects.toMatchObject({ size: 91, free: 100 });
    expect(network).not.toHaveBeenCalled();
    expect(await inspect()).toEqual([]);
  });

  it("asks only for the bytes still to fetch when a download resumes", async () => {
    const big = { ...file, size: CHUNK + 4 };
    const row = await begin(who, big);
    const partial = await append(who, row!, new Blob([new Uint8Array(CHUNK)]));
    Object.defineProperty(navigator, "storage", { configurable: true, value: { estimate: async () => ({ quota: 1000, usage: 0 }) } });
    await expect(enqueue(who, { ...big, id: "nod_b" })).rejects.toMatchObject({ size: CHUNK + 4, free: 1000 });
    network.mockResolvedValueOnce(new Response("abcd", { status: 206,
      headers: { ETag: file.etag, "Content-Range": `bytes ${CHUNK}-${CHUNK + 3}/${big.size}` } }));
    await enqueue(who, partial!, partial);
    expect((await inspect())[0]).toMatchObject({ id: "nod_a", chunks: 2, complete: true });
  });

  it("reads a matching copy online through the worker", async () => {
    await keep();
    vi.spyOn(navigator, "onLine", "get").mockReturnValue(true);
    network.mockResolvedValueOnce(new Response(null, { headers: { ETag: file.etag, "Content-Type": file.mime } }));
    expect(await offlineURL(file)).toBe("/offline/nod_a");
    expect(network).toHaveBeenCalledWith("/offline/nod_a", { method: "HEAD", cache: "no-store" });
    expect(await offlineURL({ ...file, etag: '"2"' })).toBeNull();
  });

  it("reads the kept copy with the reader's request fields", async () => {
    await keep();
    vi.spyOn(navigator, "onLine", "get").mockReturnValue(true);
    network.mockResolvedValueOnce(new Response(null, { headers: { ETag: file.etag, "Content-Type": file.mime } }))
      .mockResolvedValueOnce(new Response("abcd"));
    const local = await offlineCopy(file);
    expect(await local?.text()).toBe("abcd");
    expect(network).toHaveBeenCalledTimes(2);
    // The same path and cache, with fetch's default credentials and no headers, as the page asked before.
    expect(network).toHaveBeenLastCalledWith("/offline/nod_a", { cache: "no-store" });
  });

  it("awaits the sign-out wipe, including the last commit", async () => {
    await keep();
    network.mockResolvedValueOnce(new Response(null, { status: 204 }));
    const clear = vi.spyOn(db.chunks, "clear");
    await signOut();
    expect(clear).toHaveBeenCalledOnce();
    empty();
    expect(await begin(who, file)).toBeUndefined();
  });

  it("wipes on another tab's sign-out broadcast", async () => {
    await keep();
    const sender = new BroadcastChannel(SIGNOUT_CHANNEL);
    try {
      sender.postMessage({ type: "signed-out" });
      await vi.waitFor(empty);
    } finally { sender.close(); }
  });

  it("wipes before the boot 401 returns signed out", async () => {
    await keep();
    session.set(null);
    network.mockResolvedValueOnce(Response.json({}, { status: 401 }));
    expect(await loadMe()).toBeNull();
    empty();
  });

  it("wipes on any open session API 401", async () => {
    await keep();
    network.mockResolvedValueOnce(Response.json({}, { status: 401 }));
    await expect(api("GET", "/api/v1/folders")).rejects.toMatchObject({ status: 401 });
    empty();
  });

  it("wipes for a session content call but not a visitor upload or a signed link", async () => {
    await keep();
    network.mockResolvedValueOnce(new Response(null, { status: 403 }))
      .mockResolvedValue(new Response(null, { status: 401 }));
    expect(await servesBytes("/api/v1/links/token", new AbortController().signal)).toBe(false);
    await sessionFetch("/api/v1/uploads", { credentials: "omit" });
    expect(db.chunks.data.size).toBe(1);
    await sessionFetch("/api/v1/nodes/nod_a/content", { credentials: "same-origin" });
    empty();
  });

  it("gives the next user no records or chunks and refuses late writes", async () => {
    const row = await keep();
    await start({ ...me, user: { ...me.user, id: "usr_b" } });
    await checked();
    expect(current()?.userId).toBe("usr_b");
    expect(await begin(who, row)).toBeUndefined();
    expect(db.files.data.size).toBe(0);
    expect(db.chunks.data.size).toBe(0);
  });

  it("wipes when info no longer lists offline", async () => {
    await keep();
    network.mockResolvedValueOnce(Response.json({ features: [] }));
    await loadInfo();
    empty();
  });

  it("deletes an omitted file and its chunks", async () => {
    await keep();
    network.mockResolvedValueOnce(Response.json({ items: {} }));
    await checkAndResume(who);
    expect(db.files.data.size).toBe(0);
    expect(db.chunks.data.size).toBe(0);
  });

  it("removes every copy the current person has, with its chunks", async () => {
    await keep();
    const second = { ...file, id: "nod_b", name: "second.pdf" };
    const row = await begin(who, second);
    await append(who, row!, new Blob(["efgh"]));
    await refresh(who);
    expect(db.files.data.size).toBe(2);
    expect(db.chunks.data.size).toBe(2);
    await removeAll();
    expect(db.files.data.size).toBe(0);
    expect(db.chunks.data.size).toBe(0);
    expect(get(copies).size).toBe(0);
  });

  it("deletes nothing when signed out", async () => {
    network.mockResolvedValueOnce(new Response(null, { status: 204 }));
    await signOut();
    const row = { ...file, accountId: "acc_a", userId: "usr_a", keptAt: Date.now(), checkedAt: Date.now(),
      chunks: 0, complete: false, outOfDate: false };
    db.files.put(row, row.id);
    await removeAll();
    expect([...db.files.data.values()].map((left) => (left as { id: string }).id)).toEqual(["nod_a"]);
  });

  it("deletes only the ids in the current person's copies list", async () => {
    await keep();
    const loose = { ...file, id: "nod_c", name: "loose.pdf", accountId: "acc_a", userId: "usr_a",
      keptAt: Date.now(), checkedAt: Date.now(), chunks: 0, complete: false, outOfDate: false };
    db.files.put(loose, loose.id);
    await removeAll();
    expect([...db.files.data.values()].map((left) => (left as { id: string }).id)).toEqual(["nod_c"]);
    expect(db.chunks.data.size).toBe(0);
  });

  it("uses a changed file only offline", async () => {
    await keep();
    network.mockResolvedValueOnce(Response.json({ items: { nod_a: { etag: '"2"' } } }));
    await checkAndResume(who);
    expect(get(copies).get(file.id)?.outOfDate).toBe(true);
    network.mockResolvedValueOnce(new Response(null, { headers: { ETag: file.etag, "Content-Type": file.mime } }));
    expect(await offlineURL(file)).toBe("/offline/nod_a");
    vi.spyOn(navigator, "onLine", "get").mockReturnValue(true);
    expect(await offlineURL(file)).toBeNull();
  });

  it.each([429, 503, 403, 0])("keeps the copy unchanged when the check fails with %s", async status => {
    const row = await keep();
    if (status) network.mockResolvedValueOnce(new Response(null, { status }));
    else network.mockRejectedValueOnce(new TypeError("network"));
    await checkAndResume(who);
    expect(await inspect()).toEqual([row]);
  });

  it("ages out at startup using the saved days with no network", async () => {
    const row = await keep();
    await change(who, file.id, () => ({ ...row, checkedAt: Date.now() - 2 * DAY - 1 }));
    await configure(undefined);
    expect(network).not.toHaveBeenCalled();
    expect(db.files.data.size).toBe(0);
    expect(db.chunks.data.size).toBe(0);
  });

  it.each([
    ["no check date", { checkedAt: undefined }, {}],
    ["a check date that is not a number", { checkedAt: String(Date.now()) }, {}],
    ["no age limit", {}, { maxDays: undefined }],
    ["an age limit that is not a finite number", {}, { maxDays: Infinity }],
  ])("treats a copy with %s as expired", async (_name, row, limit) => {
    const kept = await keep();
    db.files.put({ ...kept, ...row }, file.id);
    db.meta.put({ ...who, ...limit }, "current");
    expect(await inspect()).toEqual([]);
    expect(db.files.data.size).toBe(0);
    expect(db.chunks.data.size).toBe(0);
  });

  it("marks a missing chunk for download again and falls back to normal playback", async () => {
    await keep();
    db.chunks.clear();
    network.mockResolvedValueOnce(new Response(null, { status: 404 }));
    expect(await offlineURL(file)).toBeNull();
    expect(get(copies).get(file.id)).toMatchObject({ missing: true, complete: false, chunks: 0 });
  });
});
