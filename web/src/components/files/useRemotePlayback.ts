// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useState } from "react";
import type { Playback } from "../../lib/files/media";

interface WebKitAvailabilityEvent extends Event {
  availability?: "available" | "not-available";
}

interface RemotePlaybackLike {
  watchAvailability: (callback: (available: boolean) => void) => Promise<number>;
  cancelWatchAvailability: (callbackId?: number) => Promise<void>;
  prompt: () => Promise<void>;
}

type RemoteMedia = HTMLMediaElement & {
  remote?: RemotePlaybackLike;
  webkitShowPlaybackTargetPicker?: () => void;
  webkitCurrentPlaybackTargetIsWireless?: boolean;
};

// The element plays on another device, so the local browser decodes nothing.
export function playsRemotely(media: HTMLMediaElement): boolean {
  const state = media.remote?.state;
  return state === "connected" || state === "connecting" || (media as RemoteMedia).webkitCurrentPlaybackTargetIsWireless === true;
}

export type PlaybackPicker = "airplay" | "remote";

// useRemotePlayback only exposes a picker after the browser reports an available target. Its listeners and availability
// watch belong to this exact media element and are dropped when the player swaps the element or unmounts.
export function useRemotePlayback(playback: Playback | null): { picker: PlaybackPicker | null; connected: boolean; open: () => void } {
  const [connected, setConnected] = useState(false);
  const [target, setTarget] = useState<{ media: HTMLMediaElement; picker: PlaybackPicker } | null>(null);

  useEffect(() => {
    setTarget(null);
    if (!(playback instanceof HTMLMediaElement)) return;

    const media = playback as RemoteMedia;
    if (typeof media.webkitShowPlaybackTargetPicker === "function") {
      const onAvailability = (event: Event) => {
        const value = (event as WebKitAvailabilityEvent).availability;
        setTarget(value === "available" ? { media, picker: "airplay" } : null);
      };
      media.addEventListener("webkitplaybacktargetavailabilitychanged", onAvailability);
      return () => media.removeEventListener("webkitplaybacktargetavailabilitychanged", onAvailability);
    }

    const remote = media.remote;
    if (media.disableRemotePlayback || typeof remote?.watchAvailability !== "function" || typeof remote.prompt !== "function") return;

    let active = true;
    let callbackId: number | undefined;
    const onAvailability = (value: boolean) => {
      if (!active) return;
      setTarget(value ? { media, picker: "remote" } : null);
    };
    void remote.watchAvailability(onAvailability).then(
      (id) => {
        if (!active) void remote.cancelWatchAvailability(id).catch(() => undefined);
        else callbackId = id;
      },
      () => {
        if (active) {
          setTarget(null);
        }
      },
    );
    return () => {
      active = false;
      if (callbackId !== undefined) void remote.cancelWatchAvailability(callbackId).catch(() => undefined);
    };
  }, [playback]);

  useEffect(() => {
    const remote = playback instanceof HTMLMediaElement ? playback.remote : undefined;
    const update = () => setConnected(remote?.state === "connected" || remote?.state === "connecting");
    update();
    const events = ["connecting", "connect", "disconnect"];
    for (const event of events) remote?.addEventListener?.(event, update);
    // Safari's AirPlay reports through this element event, not through the Remote Playback API.
    const media = playback instanceof HTMLMediaElement ? playback : null;
    const onWireless = () => media && setConnected(playsRemotely(media));
    media?.addEventListener("webkitcurrentplaybacktargetiswirelesschanged", onWireless);
    return () => {
      for (const event of events) remote?.removeEventListener?.(event, update);
      media?.removeEventListener("webkitcurrentplaybacktargetiswirelesschanged", onWireless);
    };
  }, [playback]);

  const open = () => {
    if (!(playback instanceof HTMLMediaElement) || target?.media !== playback) return;
    const media = playback as RemoteMedia;
    if (target.picker === "airplay") media.webkitShowPlaybackTargetPicker?.();
    else void media.remote?.prompt().catch(() => undefined);
  };

  return { connected: connected || (playback instanceof HTMLMediaElement && playsRemotely(playback)), picker: target?.media === playback ? target.picker : null, open };
}
