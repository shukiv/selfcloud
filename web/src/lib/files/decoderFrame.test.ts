// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from "vitest";
import { DECODER_TYPES, FramePlayback, decoderSupported, goesStraightToFrame, openDecoderFrame, parseFrameMessage, resetDecoderProbe } from "./decoderFrame";

const status = (overrides: Record<string, unknown> = {}) => ({ type: "status", t: 0, d: 0, paused: true, buffering: false, ...overrides });

class FakePort {
  onmessage: ((event: MessageEvent) => void) | null = null;
  sent: unknown[] = [];
  closed = false;
  start() {}
  postMessage(message: unknown) { this.sent.push(message); }
  close() { this.closed = true; }
  message(data: unknown) { this.onmessage?.({ data } as MessageEvent); }
}

class FakeChannel {
  static all: FakeChannel[] = [];
  port1 = new FakePort();
  port2 = new FakePort();
  constructor() { FakeChannel.all.push(this); }
}

function ready(iframe: HTMLIFrameElement, data: unknown = { type: "ready", v: 1 }, origin = "null", source: MessageEventSource | null = iframe.contentWindow) {
  window.dispatchEvent(new MessageEvent("message", { data, origin, source }));
}

async function connect() {
  vi.stubGlobal("MessageChannel", FakeChannel);
  FakeChannel.all = [];
  const host = document.createElement("div");
  document.body.append(host);
  const pending = openDecoderFrame(host);
  const iframe = host.querySelector("iframe")!;
  ready(iframe);
  return { frame: await pending, iframe, host, port: FakeChannel.all[0].port1 };
}

async function connectPlayback() {
  vi.stubGlobal("MessageChannel", FakeChannel);
  FakeChannel.all = [];
  const host = document.createElement("div");
  document.body.append(host);
  const pending = FramePlayback.open(host);
  const iframe = host.querySelector("iframe")!;
  ready(iframe);
  return { playback: await pending, iframe, port: FakeChannel.all[0].port1 };
}

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  document.body.replaceChildren();
});

describe("parseFrameMessage", () => {
  it("accepts each valid message at its bounds", () => {
    expect(parseFrameMessage(status({ t: 0, d: 0 }))).not.toBeNull();
    expect(parseFrameMessage({ type: "pong" })).toEqual({ type: "pong" });
    expect(parseFrameMessage({ type: "pong", extra: true })).toBeNull();
    expect(parseFrameMessage(status({ t: 172_800_000, d: 172_800_000 }))).not.toBeNull();
    expect(parseFrameMessage({ type: "size", w: 1, h: 16384 })).not.toBeNull();
    for (const name of ["loaded", "played", "paused", "seeked", "ended"]) expect(parseFrameMessage({ type: "event", name })).not.toBeNull();
    for (const code of ["unsupported", "network", "decode", "internal"]) expect(parseFrameMessage({ type: "error", code })).not.toBeNull();
    expect(parseFrameMessage(Object.assign(Object.create(null), status()))).not.toBeNull();
  });

  it("rejects all status bound violations and wrong scalar types", () => {
    for (const t of [-1, 172_800_001, NaN, Infinity, 0.5, "0"]) expect(parseFrameMessage(status({ t }))).toBeNull();
    for (const d of [-1, 172_800_001, NaN, Infinity, 0.5, "0"]) expect(parseFrameMessage(status({ d }))).toBeNull();
    expect(parseFrameMessage(status({ t: 2, d: 1 }))).toBeNull();
    for (const paused of [0, "true", null]) expect(parseFrameMessage(status({ paused }))).toBeNull();
    for (const buffering of [0, "false", null]) expect(parseFrameMessage(status({ buffering }))).toBeNull();
  });

  it("rejects size bounds, malformed containers, and every extra field", () => {
    for (const w of [0, 16385, NaN, Infinity, 1.5, "1"]) expect(parseFrameMessage({ type: "size", w, h: 1 })).toBeNull();
    for (const h of [0, 16385, NaN, Infinity, 1.5, "1"]) expect(parseFrameMessage({ type: "size", w: 1, h })).toBeNull();
    for (const bad of [null, [], () => 1]) expect(parseFrameMessage(bad)).toBeNull();
    class Message { type = "event"; name = "loaded"; }
    expect(parseFrameMessage(new Message())).toBeNull();
    expect(parseFrameMessage({ ...status(), extra: 1 })).toBeNull();
    expect(parseFrameMessage({ type: "event", name: "unknown" })).toBeNull();
    expect(parseFrameMessage({ type: "event", name: "loaded", extra: true })).toBeNull();
    expect(parseFrameMessage({ type: "error", code: "other" })).toBeNull();
    expect(parseFrameMessage({ type: "error", code: "decode", text: "private" })).toBeNull();
    const withSymbol = { type: "event", name: "loaded" };
    Reflect.set(withSymbol, Symbol("extra"), true);
    expect(parseFrameMessage(withSymbol)).toBeNull();
  });
});

describe("decoder frame selection and feature check", () => {
  it("takes listed types straight to the frame only for an empty native answer", () => {
    for (const type of DECODER_TYPES) {
      expect(goesStraightToFrame(type, () => "")).toBe(true);
      expect(goesStraightToFrame(type, () => "maybe")).toBe(false);
    }
    expect(goesStraightToFrame("video/x-ms-wmv", () => "")).toBe(false);
  });

  // withWebgl makes a canvas answer getContext with the given result (a function, so a test can throw).
  const withWebgl = (answer: () => unknown) => vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(answer as never);
  const lose = vi.fn();
  const context = () => ({ getExtension: (name: string) => (name === "WEBGL_lose_context" ? { loseContext: lose } : null) });
  const others = () => {
    vi.stubGlobal("AudioWorkletNode", class {});
    vi.stubGlobal("MessageChannel", FakeChannel);
    vi.stubGlobal("Worker", class {});
  };

  it("needs WebGL: false when getContext gives null or throws, true (and the context lost) when one comes", () => {
    others();
    withWebgl(() => null);
    resetDecoderProbe();
    expect(decoderSupported()).toBe(false);
    withWebgl(() => {
      throw new Error("no webgl");
    });
    resetDecoderProbe();
    expect(decoderSupported()).toBe(false);
    withWebgl(context);
    resetDecoderProbe();
    lose.mockClear();
    expect(decoderSupported()).toBe(true);
    expect(lose).toHaveBeenCalledTimes(1);
  });

  it("probes WebGL once for two calls, and makes no canvas without WebAssembly", () => {
    others();
    const get = withWebgl(context);
    resetDecoderProbe();
    expect(decoderSupported()).toBe(true);
    expect(decoderSupported()).toBe(true);
    expect(get).toHaveBeenCalledTimes(1);
    get.mockClear();
    resetDecoderProbe();
    vi.stubGlobal("WebAssembly", undefined);
    const made = vi.spyOn(document, "createElement");
    expect(decoderSupported()).toBe(false);
    expect(made).not.toHaveBeenCalled();
    expect(get).not.toHaveBeenCalled();
  });

  it("requires SIMD WebAssembly, AudioWorkletNode, MessageChannel and Worker", () => {
    withWebgl(context);
    resetDecoderProbe();
    vi.stubGlobal("AudioWorkletNode", class {});
    vi.stubGlobal("MessageChannel", FakeChannel);
    vi.stubGlobal("Worker", class {});
    expect(decoderSupported()).toBe(true);
    vi.stubGlobal("WebAssembly", { validate: () => false });
    expect(decoderSupported()).toBe(false);
    vi.stubGlobal("WebAssembly", WebAssembly);
    for (const name of ["AudioWorkletNode", "MessageChannel", "Worker"]) {
      vi.stubGlobal("AudioWorkletNode", class {});
      vi.stubGlobal("MessageChannel", FakeChannel);
      vi.stubGlobal("Worker", class {});
      vi.stubGlobal(name, undefined);
      expect(decoderSupported()).toBe(false);
    }
  });
});

describe("opaque frame handshake", () => {
  it("ignores wrong source, origin, shape and extra ready messages, then accepts one ready", async () => {
    vi.stubGlobal("MessageChannel", FakeChannel);
    const host = document.createElement("div");
    document.body.append(host);
    const pending = openDecoderFrame(host);
    const iframe = host.querySelector("iframe")!;
    expect(iframe.getAttribute("sandbox")).toBe("allow-scripts");
    expect(iframe.getAttribute("allow")).toBe("autoplay");
    expect(iframe.classList.contains("decoder-frame")).toBe(true);
    ready(iframe, { type: "ready", v: 1 }, "null", window);
    ready(iframe, { type: "ready", v: 1 }, "https://x");
    ready(iframe, { type: "ready", v: 2 });
    ready(iframe, { type: "ready", v: 1, extra: true });
    ready(iframe);
    const frame = await pending;
    ready(iframe);
    expect(FakeChannel.all).toHaveLength(1);
    expect(frame.iframe).toBe(iframe);
    frame.close();
    frame.close();
    expect(iframe.isConnected).toBe(false);
    expect(FakeChannel.all[0].port1.closed).toBe(true);
  });

  it("fails after 10 seconds without ready", async () => {
    vi.useFakeTimers();
    const host = document.createElement("div");
    const pending = openDecoderFrame(host);
    const rejection = expect(pending).rejects.toThrow("Decoder frame failed");
    await vi.advanceTimersByTimeAsync(10_000);
    await rejection;
    expect(host.querySelector("iframe")).toBeNull();
  });

  it("rejects an already-aborted signal without creating a frame", async () => {
    const host = document.createElement("div");
    const controller = new AbortController();
    controller.abort();
    await expect(openDecoderFrame(host, { signal: controller.signal })).rejects.toMatchObject({ name: "AbortError" });
    expect(host.querySelector("iframe")).toBeNull();
  });

  it("removes a pending frame and timers immediately when aborted before ready", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("MessageChannel", FakeChannel);
    FakeChannel.all = [];
    const host = document.createElement("div");
    const controller = new AbortController();
    const pending = openDecoderFrame(host, { signal: controller.signal });
    const iframe = host.querySelector("iframe")!;
    const rejection = expect(pending).rejects.toMatchObject({ name: "AbortError" });
    controller.abort();
    await rejection;
    expect(iframe.isConnected).toBe(false);
    expect(vi.getTimerCount()).toBe(0);
    vi.advanceTimersByTime(10_000);
    ready(iframe);
    expect(FakeChannel.all).toHaveLength(0);
  });

  it("closes an open frame when its signal is aborted", async () => {
    vi.stubGlobal("MessageChannel", FakeChannel);
    FakeChannel.all = [];
    const host = document.createElement("div");
    const controller = new AbortController();
    const pending = openDecoderFrame(host, { signal: controller.signal });
    const iframe = host.querySelector("iframe")!;
    ready(iframe);
    const frame = await pending;
    controller.abort();
    expect(frame.closed).toBe(true);
    expect(iframe.isConnected).toBe(false);
    expect(FakeChannel.all[0].port1.closed).toBe(true);
  });

  it("treats Chrome 159's about:blank load, ready, frame load order as a live document", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("MessageChannel", FakeChannel);
    FakeChannel.all = [];
    const host = document.createElement("div");
    document.body.append(host);
    const pending = openDecoderFrame(host);
    const iframe = host.querySelector("iframe")!;
    iframe.dispatchEvent(new Event("load"));
    ready(iframe);
    const frame = await pending;
    const reloaded = vi.fn();
    const failed = vi.fn();
    frame.onreload = reloaded;
    frame.onfailure = failed;
    iframe.dispatchEvent(new Event("load"));
    expect(FakeChannel.all[0].port1.sent).toEqual([{ type: "ping" }]);
    FakeChannel.all[0].port1.message({ type: "pong" });
    await vi.advanceTimersByTimeAsync(10_001);
    expect(reloaded).not.toHaveBeenCalled();
    expect(failed).not.toHaveBeenCalled();
    frame.close();
  });

  it("does not ping or report failure when frame load precedes the initial ready", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("MessageChannel", FakeChannel);
    FakeChannel.all = [];
    const host = document.createElement("div");
    document.body.append(host);
    const pending = openDecoderFrame(host);
    const iframe = host.querySelector("iframe")!;
    iframe.dispatchEvent(new Event("load"));
    ready(iframe);
    const frame = await pending;
    const port = FakeChannel.all[0].port1;
    const reloaded = vi.fn();
    const failed = vi.fn();
    frame.onreload = reloaded;
    frame.onfailure = failed;
    expect(port.sent).toEqual([]);
    await vi.advanceTimersByTimeAsync(10_001);
    expect(reloaded).not.toHaveBeenCalled();
    expect(failed).not.toHaveBeenCalled();
    expect(frame.closed).toBe(false);
    frame.close();
  });

  it("treats a new valid ready after load as one reload and closes the old port", async () => {
    vi.useFakeTimers();
    const { frame, iframe, port } = await connect();
    const reloaded = vi.fn();
    const failed = vi.fn();
    frame.onreload = reloaded;
    frame.onfailure = failed;
    iframe.dispatchEvent(new Event("load"));
    ready(iframe);
    expect(reloaded).toHaveBeenCalledTimes(1);
    expect(frame.closed).toBe(true);
    expect(port.closed).toBe(true);
    await vi.advanceTimersByTimeAsync(10_001);
    expect(failed).not.toHaveBeenCalled();
  });

  it("fails a settled frame after load if no ready or pong arrives", async () => {
    vi.useFakeTimers();
    const { frame, iframe, port } = await connect();
    const failed = vi.fn();
    frame.onfailure = failed;
    iframe.dispatchEvent(new Event("load"));
    expect(port.sent).toEqual([{ type: "ping" }]);
    await vi.advanceTimersByTimeAsync(9_999);
    expect(failed).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(failed).toHaveBeenCalledTimes(1);
    expect(frame.closed).toBe(true);
  });

  it("ignores a ready from another source after settle and ignores load and ready after close", async () => {
    const { frame, iframe, port } = await connect();
    const reloaded = vi.fn();
    const failed = vi.fn();
    frame.onreload = reloaded;
    frame.onfailure = failed;
    ready(iframe, { type: "ready", v: 1 }, "null", window);
    expect(reloaded).not.toHaveBeenCalled();
    frame.close();
    iframe.dispatchEvent(new Event("load"));
    ready(iframe);
    expect(port.sent).toEqual([]);
    expect(reloaded).not.toHaveBeenCalled();
    expect(failed).not.toHaveBeenCalled();
  });

  it("clears the backstop for a pong just before its deadline and fails just after", async () => {
    vi.useFakeTimers();
    const first = await connect();
    const firstFailure = vi.fn();
    first.frame.onfailure = firstFailure;
    first.iframe.dispatchEvent(new Event("load"));
    await vi.advanceTimersByTimeAsync(9_999);
    first.port.message({ type: "pong" });
    await vi.advanceTimersByTimeAsync(2);
    expect(firstFailure).not.toHaveBeenCalled();
    first.frame.close();

    vi.useRealTimers();
    vi.useFakeTimers();
    const second = await connect();
    const secondFailure = vi.fn();
    second.frame.onfailure = secondFailure;
    second.iframe.dispatchEvent(new Event("load"));
    await vi.advanceTimersByTimeAsync(10_001);
    second.port.message({ type: "pong" });
    expect(secondFailure).toHaveBeenCalledTimes(1);
    expect(second.frame.closed).toBe(true);
  });

  it("fails after 20 seconds without loaded and closes after 51 invalid port messages", async () => {
    vi.useFakeTimers();
    const { frame, iframe, port } = await connect();
    const failed = vi.fn();
    frame.onfailure = failed;
    frame.send({ type: "load", url: "https://files.example/api/v1/links/x", seekMs: 0 });
    await vi.advanceTimersByTimeAsync(20_000);
    expect(failed).toHaveBeenCalledTimes(1);
    expect(iframe.isConnected).toBe(false);

    vi.useRealTimers();
    const second = await connect();
    const badPort = second.port;
    const failedAgain = vi.fn();
    second.frame.onfailure = failedAgain;
    for (let i = 0; i < 51; i++) badPort.message({ type: "unknown" });
    expect(failedAgain).toHaveBeenCalledTimes(1);
    expect(second.iframe.isConnected).toBe(false);
    expect(port.closed).toBe(true);
  });
});

describe("FramePlayback", () => {
  it("announces duration changes after loadedmetadata and whenever the reported duration changes", async () => {
    const { playback, port } = await connectPlayback();
    const loaded = vi.fn();
    const duration = vi.fn();
    playback.addEventListener("loadedmetadata", loaded);
    playback.addEventListener("durationchange", duration);
    port.message({ type: "event", name: "loaded" });
    expect(loaded).toHaveBeenCalledTimes(1);
    expect(playback.duration).toBeNaN();
    expect(duration).not.toHaveBeenCalled();

    port.message(status({ t: 0, d: 60_000 }));
    expect(playback.duration).toBe(60);
    expect(duration).toHaveBeenCalledTimes(1);
    port.message(status({ t: 1000, d: 60_000 }));
    expect(duration).toHaveBeenCalledTimes(1);
    port.message(status({ t: 1000, d: 90_000 }));
    expect(playback.duration).toBe(90);
    expect(duration).toHaveBeenCalledTimes(2);
    playback.close();
  });

  it("maps frame events and status into media properties and events", async () => {
    const { playback, port } = await connectPlayback();
    const seen: string[] = [];
    for (const name of ["loadedmetadata", "durationchange", "timeupdate", "play", "playing", "pause", "seeked", "waiting", "ended", "error"]) {
      playback.addEventListener(name, () => seen.push(name));
    }
    port.message({ type: "event", name: "loaded" });
    port.message({ type: "size", w: 640, h: 360 });
    port.message(status({ t: 2500, d: 60000, paused: false }));
    port.message({ type: "event", name: "played" });
    port.message({ type: "event", name: "paused" });
    port.message({ type: "event", name: "seeked" });
    port.message(status({ t: 3000, d: 60000, paused: true, buffering: true }));
    port.message({ type: "event", name: "ended" });
    port.message({ type: "error", code: "network" });
    expect(playback.currentTime).toBe(3);
    expect(playback.duration).toBe(60);
    expect(playback.videoWidth).toBe(640);
    expect(playback.videoHeight).toBe(360);
    expect(playback.readyState).toBe(4);
    expect(playback.error).toEqual({ code: 2 });
    expect(playback.ended).toBe(true);
    expect(playback.buffered.length).toBe(0);
    expect(seen).toEqual(["loadedmetadata", "durationchange", "timeupdate", "play", "playing", "pause", "seeked", "waiting", "timeupdate", "ended", "error"]);
    playback.close();
  });

  it("announces a replaced frame document as framereload", async () => {
    const { playback, iframe, port } = await connectPlayback();
    const reloaded = vi.fn();
    playback.addEventListener("framereload", reloaded);
    iframe.dispatchEvent(new Event("load"));
    ready(iframe);
    expect(reloaded).toHaveBeenCalledTimes(1);
    expect(playback.error).toBeNull();
    expect(port.closed).toBe(true);
  });

  it("reports its own changes as a media element does, and knows the load's place before the first status", async () => {
    const { playback, port } = await connectPlayback();
    const seen: string[] = [];
    for (const name of ["seeking", "volumechange", "ratechange"]) playback.addEventListener(name, () => seen.push(name));
    playback.load("https://files.example/api/v1/links/a", 42_000.4);
    expect(port.sent[0]).toEqual({ type: "load", url: "https://files.example/api/v1/links/a", seekMs: 42_000 });
    expect(playback.currentTime).toBe(42);
    playback.currentTime = 7;
    playback.volume = 0.5;
    playback.muted = true;
    playback.playbackRate = 2;
    expect(seen).toEqual(["seeking", "volumechange", "volumechange", "ratechange"]);
    playback.close();
  });

  it("clamps setters, emits commands, and rejects play after close", async () => {
    const { playback, port } = await connectPlayback();
    playback.currentTime = 200_000;
    playback.volume = 2;
    playback.muted = true;
    playback.playbackRate = 9;
    expect(port.sent).toEqual([
      { type: "seek", ms: MAX_TEST_MS }, { type: "volume", value: 1 }, { type: "muted", value: true }, { type: "rate", value: 4 },
    ]);
    playback.close();
    playback.close();
    await expect(playback.play()).rejects.toThrow("closed");
  });

  it("keeps play intent through a stale paused status and clears it on pause and end", async () => {
    const { playback, port } = await connectPlayback();
    await playback.play();
    expect(playback.playIntent).toBe(true);
    port.message(status({ paused: true }));
    expect(playback.playIntent).toBe(true);

    playback.pause();
    expect(playback.playIntent).toBe(false);
    await playback.play();
    port.message({ type: "event", name: "ended" });
    expect(playback.playIntent).toBe(false);
    playback.close();
  });
});

const MAX_TEST_MS = 172_800_000;
