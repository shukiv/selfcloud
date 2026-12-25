// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useRemotePlayback } from "./useRemotePlayback";

const EVENT = "webkitcurrentplaybacktargetiswirelesschanged";

function airplayElement(wireless: boolean) {
  const media = document.createElement("video");
  Object.defineProperty(media, "webkitCurrentPlaybackTargetIsWireless", { value: wireless, writable: true, configurable: true });
  return media;
}

function setWireless(media: HTMLVideoElement, value: boolean) {
  (media as unknown as { webkitCurrentPlaybackTargetIsWireless: boolean }).webkitCurrentPlaybackTargetIsWireless = value;
  act(() => {
    media.dispatchEvent(new Event(EVENT));
  });
}

afterEach(() => vi.restoreAllMocks());

describe("useRemotePlayback AirPlay state", () => {
  it("follows webkitcurrentplaybacktargetiswirelesschanged", () => {
    const media = airplayElement(false);
    const { result } = renderHook(() => useRemotePlayback(media));
    expect(result.current.connected).toBe(false);
    setWireless(media, true);
    expect(result.current.connected).toBe(true);
    setWireless(media, false);
    expect(result.current.connected).toBe(false);
  });

  it("drops the listener on unmount", () => {
    const media = airplayElement(false);
    const remove = vi.spyOn(media, "removeEventListener");
    const error = vi.spyOn(console, "error").mockImplementation(() => {});
    const { result, unmount } = renderHook(() => useRemotePlayback(media));
    unmount();
    expect(remove).toHaveBeenCalledWith(EVENT, expect.any(Function));
    setWireless(media, true);
    expect(result.current.connected).toBe(false);
    expect(error).not.toHaveBeenCalled();
  });
});
