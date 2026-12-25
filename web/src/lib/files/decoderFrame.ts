// SPDX-License-Identifier: AGPL-3.0-or-later

import type { Playback } from "./media";

const MAX_MS = 172_800_000;
const MAX_INVALID = 50;

type FrameErrorCode = "unsupported" | "network" | "decode" | "internal";
type FrameEventName = "loaded" | "played" | "paused" | "seeked" | "ended";
type FrameMessage =
  | { type: "pong" }
  | { type: "status"; t: number; d: number; paused: boolean; buffering: boolean }
  | { type: "size"; w: number; h: number }
  | { type: "event"; name: FrameEventName }
  | { type: "error"; code: FrameErrorCode };

function plainObject(value: unknown): value is Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const prototype = Object.getPrototypeOf(value);
  return prototype === Object.prototype || prototype === null;
}

function exact(value: Record<string, unknown>, keys: string[]): boolean {
  return Reflect.ownKeys(value).length === keys.length && keys.every((key) => Object.hasOwn(value, key));
}

function finite(value: unknown, min: number, max: number, integer = false): value is number {
  return typeof value === "number" && Number.isFinite(value) && value >= min && value <= max && (!integer || Number.isInteger(value));
}

// The frame's player needs WebGL (public/player/frame.js probes it), so a browser without it never gets the frame.
// The answer holds for the page's life: one context is made and lost at once, on first use.
let webglAnswer: boolean | null = null;

function webglWorks(): boolean {
  if (webglAnswer !== null) return webglAnswer;
  try {
    const context = document.createElement("canvas").getContext("webgl");
    context?.getExtension("WEBGL_lose_context")?.loseContext();
    webglAnswer = !!context;
  } catch {
    webglAnswer = false;
  }
  return webglAnswer;
}

// resetDecoderProbe forgets the WebGL answer; tests only.
export function resetDecoderProbe(): void {
  webglAnswer = null;
}

export function decoderSupported(): boolean {
  try {
    const simdModule = new Uint8Array([0, 97, 115, 109, 1, 0, 0, 0, 1, 4, 1, 96, 0, 0, 3, 2, 1, 0, 10, 23, 1, 21, 0, 253, 12, ...new Array(16).fill(0), 26, 11]);
    return typeof WebAssembly !== "undefined" && WebAssembly.validate(simdModule) && typeof AudioWorkletNode !== "undefined" && typeof MessageChannel !== "undefined" && typeof Worker !== "undefined" && webglWorks();
  } catch {
    return false;
  }
}

export const DECODER_TYPES = ["video/x-msvideo", "video/x-flv", "video/mpeg"] as const;

// NO_FRAME_TYPES never go to the frame, not even after the browser's own try fails: the vendored build has no ASF
// demuxer, so a .wmv or .asf file keeps the player's message (decision 269). WMV video inside .avi or .mkv is another type.
export const NO_FRAME_TYPES = ["video/x-ms-wmv", "video/x-ms-asf"] as const;

export function goesStraightToFrame(type: string, canPlayType: (type: string) => string): boolean {
  return (DECODER_TYPES as readonly string[]).includes(type) && canPlayType(type) === "";
}

export function parseFrameMessage(data: unknown): FrameMessage | null {
  if (!plainObject(data) || typeof data.type !== "string") return null;
  if (data.type === "pong" && exact(data, ["type"])) return { type: "pong" };
  if (data.type === "status" && exact(data, ["type", "t", "d", "paused", "buffering"]) &&
    finite(data.t, 0, MAX_MS, true) && finite(data.d, data.t, MAX_MS, true) && typeof data.paused === "boolean" && typeof data.buffering === "boolean") {
    return { type: "status", t: data.t, d: data.d, paused: data.paused, buffering: data.buffering };
  }
  if (data.type === "size" && exact(data, ["type", "w", "h"]) && finite(data.w, 1, 16384, true) && finite(data.h, 1, 16384, true)) {
    return { type: "size", w: data.w, h: data.h };
  }
  if (data.type === "event" && exact(data, ["type", "name"]) && ["loaded", "played", "paused", "seeked", "ended"].includes(String(data.name))) {
    return { type: "event", name: data.name as FrameEventName };
  }
  if (data.type === "error" && exact(data, ["type", "code"]) && ["unsupported", "network", "decode", "internal"].includes(String(data.code))) {
    return { type: "error", code: data.code as FrameErrorCode };
  }
  return null;
}

export interface OpenDecoderFrameOptions {
  readyTimeoutMs?: number;
  loadedTimeoutMs?: number;
  signal?: AbortSignal;
}

export interface OpenDecoderFrame {
  readonly iframe: HTMLIFrameElement;
  readonly port: MessagePort;
  readonly closed: boolean;
  send(command: Record<string, unknown>): void;
  onmessage: ((message: FrameMessage) => void) | null;
  onfailure: (() => void) | null;
  onreload: (() => void) | null;
  close(): void;
}

export function openDecoderFrame(host: HTMLElement, opts: OpenDecoderFrameOptions = {}): Promise<OpenDecoderFrame> {
  if (opts.signal?.aborted) return Promise.reject(new DOMException("The operation was aborted", "AbortError"));
  const readyTimeoutMs = opts.readyTimeoutMs ?? 10_000;
  const loadedTimeoutMs = opts.loadedTimeoutMs ?? 20_000;
  const iframe = document.createElement("iframe");
  iframe.setAttribute("sandbox", "allow-scripts");
  // The frame never goes full screen itself: the player's own box does (pointer-events are off on the frame).
  iframe.setAttribute("allow", "autoplay");
  iframe.src = "/player/frame.html";
  iframe.className = "decoder-frame";
  host.append(iframe);

  return new Promise((resolve, reject) => {
    let settled = false;
    let closed = false;
    let invalidMessages = 0;
    let loadedTimer: ReturnType<typeof setTimeout> | undefined;
    let readyTimer: ReturnType<typeof setTimeout> | undefined;
    let backstopTimer: ReturnType<typeof setTimeout> | undefined;
    let channel: MessageChannel | undefined;
    let api: OpenDecoderFrame | undefined;

    const removeWindowListener = () => window.removeEventListener("message", ready);
    const cleanup = () => {
      if (readyTimer !== undefined) clearTimeout(readyTimer);
      if (loadedTimer !== undefined) clearTimeout(loadedTimer);
      if (backstopTimer !== undefined) clearTimeout(backstopTimer);
      removeWindowListener();
      iframe.removeEventListener("load", loaded);
      opts.signal?.removeEventListener("abort", abort);
      channel?.port1.close();
      iframe.remove();
      closed = true;
    };
    const fail = () => {
      if (closed) return;
      if (!settled) {
        settled = true;
        cleanup();
        reject(new Error("Decoder frame failed"));
      } else {
        api?.onfailure?.();
        cleanup();
      }
    };
    const abort = () => {
      if (closed) return;
      if (!settled) {
        settled = true;
        cleanup();
        reject(new DOMException("The operation was aborted", "AbortError"));
      } else cleanup();
    };
    const loaded = () => {
      if (!settled || closed) return;
      channel?.port1.postMessage({ type: "ping" });
      if (backstopTimer !== undefined) clearTimeout(backstopTimer);
      backstopTimer = setTimeout(fail, readyTimeoutMs);
    };
    const ready = (event: MessageEvent) => {
      if (closed || event.source !== iframe.contentWindow || event.origin !== "null" || !plainObject(event.data) ||
        !exact(event.data, ["type", "v"]) || event.data.type !== "ready" || event.data.v !== 1) return;
      if (settled) {
        if (backstopTimer !== undefined) clearTimeout(backstopTimer);
        api?.close();
        api?.onreload?.();
        return;
      }
      settled = true;
      if (readyTimer !== undefined) clearTimeout(readyTimer);
      channel = new MessageChannel();
      const currentChannel = channel;
      api = {
        iframe,
        port: currentChannel.port1,
        get closed() { return closed; },
        onmessage: null,
        onfailure: null,
        onreload: null,
        send(command) {
          if (closed) return;
          if (command.type === "load") {
            if (loadedTimer !== undefined) clearTimeout(loadedTimer);
            loadedTimer = setTimeout(fail, loadedTimeoutMs);
          }
          currentChannel.port1.postMessage(command);
        },
        close() { if (!closed) cleanup(); },
      };
      currentChannel.port1.onmessage = (message) => {
        if (closed) return;
        const parsed = parseFrameMessage(message.data);
        if (!parsed) {
          invalidMessages++;
          if (invalidMessages > MAX_INVALID) fail();
          return;
        }
        if (parsed.type === "pong") {
          if (backstopTimer !== undefined) clearTimeout(backstopTimer);
          backstopTimer = undefined;
          return;
        }
        if (parsed.type === "event" && parsed.name === "loaded" && loadedTimer !== undefined) {
          clearTimeout(loadedTimer);
          loadedTimer = undefined;
        }
        api?.onmessage?.(parsed);
      };
      currentChannel.port1.start();
      iframe.contentWindow?.postMessage({ type: "port", v: 1 }, "*", [currentChannel.port2]);
      resolve(api);
    };

    window.addEventListener("message", ready);
    iframe.addEventListener("load", loaded);
    opts.signal?.addEventListener("abort", abort, { once: true });
    if (opts.signal?.aborted) { abort(); return; }
    readyTimer = setTimeout(fail, readyTimeoutMs);
  });
}

const errorNumbers: Record<FrameErrorCode, number> = { network: 2, decode: 3, unsupported: 4, internal: 3 };

export class FramePlayback extends EventTarget implements Playback {
  private readonly frame: OpenDecoderFrame;
  private currentTimeMs = 0;
  private durationMs = Number.NaN;
  private width = 0;
  private height = 0;
  private isPaused = true;
  private intendedPlaying = false;
  private isEnded = false;
  private currentVolume = 1;
  private isMuted = false;
  private rate = 1;
  private isBuffering = false;
  private mediaError: { code: number } | null = null;
  private isLoaded = false;

  private constructor(frame: OpenDecoderFrame) {
    super();
    this.frame = frame;
    frame.onmessage = (message) => this.receive(message);
    frame.onfailure = () => this.fail({ type: "error", code: "internal" });
    frame.onreload = () => this.dispatchEvent(new Event("framereload"));
  }

  static async open(host: HTMLElement, opts?: OpenDecoderFrameOptions): Promise<FramePlayback> {
    return new FramePlayback(await openDecoderFrame(host, opts));
  }

  get currentTime(): number { return this.currentTimeMs / 1000; }
  set currentTime(seconds: number) {
    if (!Number.isFinite(seconds)) return;
    this.currentTimeMs = Math.max(0, Math.min(MAX_MS, Math.round(seconds * 1000)));
    this.frame.send({ type: "seek", ms: this.currentTimeMs });
    // A media element reports a seek as it starts; the player tells the person's seek from its own by this event.
    this.dispatchEvent(new Event("seeking"));
  }
  get duration(): number { return this.durationMs / 1000; }
  get paused(): boolean { return this.isPaused; }
  get playIntent(): boolean { return this.intendedPlaying; }
  get ended(): boolean { return this.isEnded; }
  get volume(): number { return this.currentVolume; }
  set volume(value: number) {
    if (!Number.isFinite(value)) return;
    this.currentVolume = Math.max(0, Math.min(1, value));
    this.frame.send({ type: "volume", value: this.currentVolume });
    this.dispatchEvent(new Event("volumechange"));
  }
  get muted(): boolean { return this.isMuted; }
  set muted(value: boolean) {
    this.isMuted = Boolean(value);
    this.frame.send({ type: "muted", value: this.isMuted });
    this.dispatchEvent(new Event("volumechange"));
  }
  get playbackRate(): number { return this.rate; }
  set playbackRate(value: number) {
    if (!Number.isFinite(value)) return;
    this.rate = Math.max(0.25, Math.min(4, value));
    this.frame.send({ type: "rate", value: this.rate });
    this.dispatchEvent(new Event("ratechange"));
  }
  get videoWidth(): number { return this.width; }
  get videoHeight(): number { return this.height; }
  get readyState(): number { return this.isLoaded ? 4 : 0; }
  get error(): { code: number } | null { return this.mediaError; }
  get buffered(): TimeRanges { return { length: 0, start() { throw new DOMException("Index out of range", "IndexSizeError"); }, end() { throw new DOMException("Index out of range", "IndexSizeError"); } }; }

  load(url: string, seekMs: number): void {
    const initialSeekMs = Number.isFinite(seekMs) ? Math.max(0, Math.min(MAX_MS, Math.round(seekMs))) : 0;
    // The place is known before the frame's first status: a renewal that comes before it keeps this place, not 0.
    this.currentTimeMs = initialSeekMs;
    this.frame.send({ type: "load", url, seekMs: initialSeekMs });
    this.frame.send({ type: "volume", value: this.currentVolume });
    this.frame.send({ type: "muted", value: this.isMuted });
    this.frame.send({ type: "rate", value: this.rate });
  }
  play(): Promise<void> {
    if (this.frame.closed) return Promise.reject(new Error("Decoder frame is closed"));
    this.intendedPlaying = true;
    this.isEnded = false;
    this.frame.send({ type: "play" });
    return Promise.resolve();
  }
  pause(): void {
    this.intendedPlaying = false;
    this.frame.send({ type: "pause" });
  }
  close(): void { this.frame.close(); }

  private receive(message: FrameMessage): void {
    if (message.type === "pong") return;
    if (message.type === "status") {
      this.currentTimeMs = message.t;
      if (this.durationMs !== message.d) {
        this.durationMs = message.d;
        this.dispatchEvent(new Event("durationchange"));
      }
      this.isPaused = message.paused;
      if (this.isBuffering !== message.buffering) {
        this.isBuffering = message.buffering;
        if (message.buffering) this.dispatchEvent(new Event("waiting"));
        else if (!message.paused) this.dispatchEvent(new Event("playing"));
      }
      this.dispatchEvent(new Event("timeupdate"));
    } else if (message.type === "size") {
      this.width = message.w;
      this.height = message.h;
    } else if (message.type === "event") {
      if (message.name === "loaded") {
        this.isLoaded = true;
        this.dispatchEvent(new Event("loadedmetadata"));
      } else if (message.name === "played") {
        this.isPaused = false;
        this.isEnded = false;
        this.isBuffering = false;
        this.dispatchEvent(new Event("play"));
        this.dispatchEvent(new Event("playing"));
      } else if (message.name === "paused") {
        this.isPaused = true;
        this.dispatchEvent(new Event("pause"));
      } else if (message.name === "seeked") this.dispatchEvent(new Event("seeked"));
      else if (message.name === "ended") {
        this.isEnded = true;
        this.isPaused = true;
        this.intendedPlaying = false;
        this.dispatchEvent(new Event("ended"));
      }
    } else this.fail(message);
  }

  private fail(message: Extract<FrameMessage, { type: "error" }>): void {
    this.mediaError = { code: errorNumbers[message.code] };
    this.dispatchEvent(new Event("error"));
  }
}
