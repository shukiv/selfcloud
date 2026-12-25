// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from "vitest";
import { LinkCache, MAX_LINKS, linkKey } from "./linkCache";
import { resetUserStores } from "../store";
import { linkCache } from "./linkCache";

const answer = (url: string) => async () => ({ url, ttl: 7200 });

describe("linkKey", () => {
  it("names the node, its version and the disposition, and is null for a node with no version", () => {
    expect(linkKey({ id: "n", etag: "e" }, "inline")).not.toBe(linkKey({ id: "n", etag: "f" }, "inline"));
    expect(linkKey({ id: "n", sha256: "s" }, "inline")).not.toBe(linkKey({ id: "n", sha256: "s" }, "attachment"));
    expect(linkKey({ id: "n" }, "inline")).toBeNull();
  });
});

describe("LinkCache", () => {
  afterEach(() => linkCache.clear());

  it("gives the cached link on a hit and keeps the original at", async () => {
    const c = new LinkCache();
    const ask = vi.fn(answer("https://x/1"));
    const first = await c.get("k", ask, () => 1000);
    const second = await c.get("k", ask, () => 1000 + 3_599_000);
    expect(ask).toHaveBeenCalledTimes(1);
    expect(second).toBe(first);
    expect(second?.at).toBe(1000);
    expect(second?.ttl).toBe(7200);
  });

  it("asks again once the link is no longer fresh (half its life)", async () => {
    const c = new LinkCache();
    const ask = vi.fn().mockResolvedValueOnce({ url: "https://x/1", ttl: 7200 }).mockResolvedValueOnce({ url: "https://x/2", ttl: 7200 });
    await c.get("k", ask, () => 0);
    const next = await c.get("k", ask, () => 3_600_000);
    expect(ask).toHaveBeenCalledTimes(2);
    expect(next?.url).toBe("https://x/2");
    expect(next?.at).toBe(3_600_000);
  });

  it("shares one request between asks for the same key in flight", async () => {
    const c = new LinkCache();
    let done: (v: { url: string; ttl: number }) => void = () => {};
    const ask = vi.fn(() => new Promise<{ url: string; ttl: number }>((r) => (done = r)));
    const a = c.get("k", ask);
    const b = c.get("k", ask);
    done({ url: "https://x/1", ttl: 7200 });
    expect(await a).toBe(await b);
    expect(ask).toHaveBeenCalledTimes(1);
  });

  it("does not keep a refused or failed ask", async () => {
    const c = new LinkCache();
    expect(await c.get("k", async () => null)).toBeNull();
    await expect(c.get("k", async () => Promise.reject(new Error("no")))).rejects.toThrow("no");
    const ask = vi.fn(answer("https://x/1"));
    await c.get("k", ask);
    expect(ask).toHaveBeenCalledTimes(1);
    expect(c.size).toBe(1);
  });

  it("forget makes the next get ask again", async () => {
    const c = new LinkCache();
    const ask = vi.fn(answer("https://x/1"));
    await c.get("k", ask);
    c.forget("k");
    await c.get("k", ask);
    expect(ask).toHaveBeenCalledTimes(2);
  });

  it("evicts the oldest entry when the 201st arrives", async () => {
    const c = new LinkCache();
    for (let i = 0; i <= MAX_LINKS; i++) await c.get(`k${i}`, answer(`https://x/${i}`), () => 0);
    expect(c.size).toBe(MAX_LINKS);
    const ask = vi.fn(answer("https://x/again"));
    await c.get("k0", ask, () => 0);
    expect(ask).toHaveBeenCalledTimes(1);
    const kept = vi.fn(answer("https://x/never"));
    await c.get("k200", kept, () => 0);
    expect(kept).not.toHaveBeenCalled();
  });

  it("is emptied when the session changes, and an answer still in flight is not kept", async () => {
    const ask = vi.fn(answer("https://x/1"));
    await linkCache.get("k", ask);
    resetUserStores();
    expect(linkCache.size).toBe(0);
    let done: (v: { url: string; ttl: number }) => void = () => {};
    const late = linkCache.get("late", () => new Promise((r) => (done = r)));
    resetUserStores();
    done({ url: "https://x/2", ttl: 7200 });
    await late;
    expect(linkCache.size).toBe(0);
    await linkCache.get("k", ask);
    expect(ask).toHaveBeenCalledTimes(2);
  });
});
