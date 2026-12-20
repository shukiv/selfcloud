// SPDX-License-Identifier: AGPL-3.0-or-later

import { writable } from "../store";
import type { Playback } from "./media";

// CHROMECAST_FEATURE is listed in /api/v1/info while media.chromecast is on.
export const CHROMECAST_FEATURE = "chromecast";
export const chromecastEnabled = writable(false);
export type CastLink = (id: string, duration: number) => Promise<{ url: string }>;

export interface CastSource {
  session: { current: string };
  id: string;
  title: string;
  contentType: string;
  mint: CastLink;
  subtitles?: { id: string; title: string }[];
}

export function supportsCast(type: string, name: string): boolean {
  const ua = navigator.userAgent;
  if (!/(Chrome|Edg)\/\d+/.test(ua) || /Android|Mobile|iPhone|iPad|iPod|OPR\/|SamsungBrowser|Vivaldi|Firefox/i.test(ua)) return false;
  if (/\.(avi|wmv|mkv|mov|mpg|mpeg|flv|ts|m2ts|wma)$/i.test(name)) return false;
  return /^(video\/(mp4|webm)|audio\/(mpeg|mp3|mp4|aac|flac|wav|x-wav|ogg|opus|webm))$/.test(type);
}

type Status = { type: "media-status"; time: number; paused: boolean; ended: boolean };
type FromFrame = Status | { type: "session"; id: string } | { type: "state"; castState: string; device?: string };

// An opaque document's origin cannot identify it. The caller also checks the frame's load count.
export function castMessage(event: MessageEvent<unknown>, frame: HTMLIFrameElement, duration: number): FromFrame | null {
  if (!frame.contentWindow || event.source !== frame.contentWindow) return null;
  if (!event.data || typeof event.data !== "object" || Array.isArray(event.data)) return null;
  const data = event.data as Record<string, unknown>;
  const only = (...keys: string[]) => Object.keys(data).every(key => keys.includes(key));
  switch (data.type) {
    case "session":
      if (only("type", "id") && typeof data.id === "string" && data.id.length > 0 && data.id.length <= 512) {
        return { type: "session", id: data.id };
      }
      break;
    case "state":
      if (only("type", "castState", "device") && typeof data.castState === "string"
        && ["CONNECTED", "CONNECTING", "NOT_CONNECTED", "NO_DEVICES_AVAILABLE"].includes(data.castState)
        && (data.device === undefined || typeof data.device === "string")) {
        return { type: "state", castState: data.castState, device: data.device?.slice(0, 160) };
      }
      break;
    case "media-status":
      if (only("type", "time", "paused", "ended") && typeof data.time === "number" && Number.isFinite(data.time)
        && typeof data.paused === "boolean" && typeof data.ended === "boolean") {
        const end = Number.isFinite(duration) ? duration : 0;
        return { type: "media-status", time: Math.max(0, Math.min(data.time, end)), paused: data.paused, ended: data.ended };
      }
  }
  return null;
}

type Command = { type: "play" | "pause" | "stop" } | { type: "volume" | "seek"; value: number };

// Both the full player and the mini bar drive this same session. Only the local element supplies a duration.
export class CastPlayback extends EventTarget implements Playback {
  private position = 0;
  private level = 1;
  private silent = false;
  paused = true;
  ended = false;
  playbackRate = 1;
  constructor(private local: HTMLMediaElement, private send: (command: Command) => void) {
    super();
  }
  get duration() { return this.local.duration; }
  get readyState() { return this.local.readyState; }
  get buffered() { return this.local.buffered; }
  get currentTime() { return this.position; }
  set currentTime(value: number) {
    if (!Number.isFinite(value)) return;
    this.send({ type: "seek", value });
  }
  get volume() { return this.level; }
  set volume(value: number) {
    this.level = value;
    this.updateVolume();
  }
  get muted() { return this.silent; }
  set muted(value: boolean) {
    this.silent = value;
    this.updateVolume();
  }
  private updateVolume() {
    this.send({ type: "volume", value: this.silent ? 0 : this.level });
    this.dispatchEvent(new Event("volumechange"));
  }
  async play() { this.send({ type: "play" }); }
  pause() { this.send({ type: "pause" }); }
  status(next: Status) {
    const wasPaused = this.paused;
    const wasEnded = this.ended;
    this.position = next.time;
    this.paused = next.paused || next.ended;
    this.ended = next.ended;
    if (this.paused !== wasPaused) this.dispatchEvent(new Event(this.paused ? "pause" : "play"));
    this.dispatchEvent(new Event("timeupdate"));
    if (this.ended && !wasEnded) this.dispatchEvent(new Event("ended"));
  }
}
