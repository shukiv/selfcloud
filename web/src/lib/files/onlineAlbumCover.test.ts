// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { get } from "../store";
import { session, type Session } from "../session";
import { albumCoversEnabled, onlineAlbumCover, resetOnlineAlbumCovers } from "./onlineAlbumCover";

describe("online album covers", () => {
  beforeEach(() => {
    resetOnlineAlbumCovers();
    session.set(null);
    albumCoversEnabled.set(false);
    vi.useFakeTimers();
    vi.stubGlobal("URL", Object.assign(URL, { createObjectURL: vi.fn(() => "blob:online-cover"), revokeObjectURL: vi.fn() }));
  });
  afterEach(() => {
    resetOnlineAlbumCovers();
    session.set(null);
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("waits for one 202, then uses the fetched image on 200", async () => {
    albumCoversEnabled.set(true);
    const fetchMock = vi.fn().mockResolvedValueOnce(new Response(null, { status: 202, headers: { "Retry-After": "5" } }))
      .mockResolvedValueOnce(new Response(new Uint8Array([1]), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const result = onlineAlbumCover("node-a");
    await vi.advanceTimersByTimeAsync(4999);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    await expect(result).resolves.toBe("blob:online-cover");
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(fetchMock).toHaveBeenCalledWith("/api/v1/nodes/node-a/album-cover", { credentials: "same-origin" });
  });

  it("settles on no cover after a 204, a second 202, 404, 429, or another error", async () => {
    albumCoversEnabled.set(true);
    for (const [statuses, calls] of [[[204], 1], [[202, 204], 2], [[202, 202], 2], [[404], 1], [[429], 1], [[500], 1]] as const) {
      resetOnlineAlbumCovers();
      let i = 0;
      const fetchMock = vi.fn().mockImplementation(() => Promise.resolve(new Response(null, { status: statuses[i++] })));
      vi.stubGlobal("fetch", fetchMock);
      const result = onlineAlbumCover("node-b");
      await vi.runAllTimersAsync();
      await expect(result).resolves.toBeNull();
      expect(fetchMock).toHaveBeenCalledTimes(calls);
    }
  });

  it("switches off after feature_off until a later info read enables it again", async () => {
    albumCoversEnabled.set(true);
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ error: { code: "feature_off" } }), {
        status: 404, headers: { "Content-Type": "application/json" },
      }))
      .mockResolvedValueOnce(new Response(new Uint8Array([1]), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await expect(onlineAlbumCover("node-off-after-info")).resolves.toBeNull();
    expect(get(albumCoversEnabled)).toBe(false);
    await expect(onlineAlbumCover("node-still-off")).resolves.toBeNull();
    expect(fetchMock).toHaveBeenCalledTimes(1);

    albumCoversEnabled.set(true);
    await expect(onlineAlbumCover("node-off-after-info")).resolves.toBe("blob:online-cover");
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("does not retry a pending cover after the feature turns off, and asks again after re-enable", async () => {
    albumCoversEnabled.set(true);
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response(null, { status: 202, headers: { "Retry-After": "5" } }))
      .mockResolvedValueOnce(new Response(new Uint8Array([1]), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    const result = onlineAlbumCover("node-pending-off");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    albumCoversEnabled.set(false);
    await vi.advanceTimersByTimeAsync(5000);
    await expect(result).resolves.toBeNull();
    expect(fetchMock).toHaveBeenCalledTimes(1);

    albumCoversEnabled.set(true);
    await expect(onlineAlbumCover("node-pending-off")).resolves.toBe("blob:online-cover");
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("keeps album covers enabled after a plain not-found 404", async () => {
    albumCoversEnabled.set(true);
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: { code: "not_found" } }), {
      status: 404, headers: { "Content-Type": "application/json" },
    }));
    vi.stubGlobal("fetch", fetchMock);
    await expect(onlineAlbumCover("node-no-route")).resolves.toBeNull();
    expect(get(albumCoversEnabled)).toBe(true);
  });

  it("shares one request and one image URL among consumers of the same node", async () => {
    albumCoversEnabled.set(true);
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response(new Uint8Array([1]), { status: 200 }))
      .mockResolvedValueOnce(new Response(new Uint8Array([1]), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const [stage, row] = await Promise.all([onlineAlbumCover("node-c"), onlineAlbumCover("node-c")]);
    expect(stage).toBe("blob:online-cover");
    expect(row).toBe(stage);
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("does not serve a prior session's answer and revokes its blob URL", async () => {
    const sessionFor = (user: string, csrf: string, impersonation = false): Session => ({
      user: { id: user } as Session["user"], account: null, csrf, publicLinks: false,
      impersonation: impersonation ? { endsAt: "2099-01-01T00:00:00Z" } : null,
    });
    session.set(sessionFor("user-a", "csrf-a"));
    albumCoversEnabled.set(true);
    const fetchMock = vi.fn().mockImplementation(() => Promise.resolve(new Response(new Uint8Array([1]), { status: 200 })));
    vi.stubGlobal("fetch", fetchMock);
    await expect(onlineAlbumCover("node-a")).resolves.toBe("blob:online-cover");

    session.set(sessionFor("user-b", "csrf-b"));
    await expect(onlineAlbumCover("node-a")).resolves.toBe("blob:online-cover");
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(URL.revokeObjectURL).toHaveBeenCalledWith("blob:online-cover");

    session.set(sessionFor("user-b", "csrf-b", true));
    await expect(onlineAlbumCover("node-a")).resolves.toBe("blob:online-cover");
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });

  it("does not fetch while the server has album covers off", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    await expect(onlineAlbumCover("node-off")).resolves.toBeNull();
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
