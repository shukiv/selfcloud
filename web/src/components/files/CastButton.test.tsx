// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { castMessage, chromecastEnabled, supportsCast, type CastSource } from "../../lib/files/chromecast";
import CastButton from "./CastButton";
import MediaControls from "./MediaControls";

const CHROME = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36";
const EDGE = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36 Edg/158.0.0.0";
const FIREFOX = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0";
const SAFARI = "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_0) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.0 Safari/605.1.15";
const ANDROID = "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Mobile Safari/537.36";

function agent(ua: string) {
  Object.defineProperty(navigator, "userAgent", { value: ua, configurable: true });
}

function mediaElement(duration = 600) {
  const media = document.createElement("video");
  Object.defineProperty(media, "duration", { value: duration, configurable: true });
  vi.spyOn(media, "pause").mockImplementation(() => {});
  return media;
}

function castSource(mint = vi.fn(async (id: string) => ({ url: `https://drive.example/api/v1/links/${id}` }))) {
  const source: CastSource = {
    session: { current: "" },
    id: "nod_video",
    title: "clip.mp4",
    contentType: "video/mp4",
    mint,
    subtitles: [{ id: "nod_vtt", title: "clip.vtt" }],
  };
  return { source, mint };
}

const frame = () => document.querySelector<HTMLIFrameElement>("iframe.media-cast");

// fromFrame sends a message as the frame would, from its own window unless another source is given.
function fromFrame(data: unknown, source: MessageEventSource | null = frame()!.contentWindow) {
  act(() => {
    window.dispatchEvent(new MessageEvent("message", { data, source, origin: "null" }));
  });
}

function loaded() {
  act(() => {
    frame()!.dispatchEvent(new Event("load"));
  });
}

function posts() {
  const spy = vi.fn();
  Object.defineProperty(frame()!.contentWindow!, "postMessage", { value: spy, configurable: true });
  return spy;
}

describe("the Chromecast frame", () => {
  beforeEach(() => {
    agent(CHROME);
    chromecastEnabled.set(true);
  });
  afterEach(() => {
    delete (navigator as { userAgent?: string }).userAgent;
    chromecastEnabled.set(false);
    vi.restoreAllMocks();
  });

  it("is made only while the switch is on, sandboxed to scripts and presentation alone", () => {
    const { source } = castSource();
    chromecastEnabled.set(false);
    const view = render(<CastButton source={source} local={mediaElement()} onPlayback={() => {}} />);
    expect(frame()).toBeNull();
    act(() => chromecastEnabled.set(true));
    view.rerender(<CastButton source={source} local={mediaElement()} onPlayback={() => {}} />);
    expect(frame()!.getAttribute("sandbox")).toBe("allow-scripts allow-presentation");
    expect(frame()!.getAttribute("src")).toMatch(/^\/cast\/frame\.html#/);
    expect(frame()!.getAttribute("allow")).toBeNull();
  });

  it.each([["Firefox", FIREFOX], ["Safari", SAFARI], ["a phone", ANDROID]])("is not made on %s", (_, ua) => {
    agent(ua);
    render(<CastButton source={castSource().source} local={mediaElement()} onPlayback={() => {}} />);
    expect(frame()).toBeNull();
  });

  it("is not made for a type the Default Media Receiver cannot play", () => {
    const { source } = castSource();
    render(<CastButton source={{ ...source, title: "old.avi", contentType: "video/x-msvideo" }} local={mediaElement()} onPlayback={() => {}} />);
    expect(frame()).toBeNull();
  });

  it("asks for the cast link only after the frame reports a session, then posts it", async () => {
    const { source, mint } = castSource();
    const onPlayback = vi.fn();
    render(<CastButton source={source} local={mediaElement(5400)} onPlayback={onPlayback} />);
    loaded();
    const post = posts();
    fromFrame({ type: "state", castState: "CONNECTED", device: "Living room" });
    fromFrame({ type: "media-status", time: 3, paused: false, ended: false });
    expect(mint).not.toHaveBeenCalled();
    expect(post).not.toHaveBeenCalled();

    fromFrame({ type: "session", id: "session-1" });
    expect(source.session.current).toBe("session-1");
    await waitFor(() => expect(post).toHaveBeenCalled());
    expect(mint.mock.calls).toEqual([["nod_video", 5400], ["nod_vtt", 5400]]);
    expect(post.mock.calls[0]).toEqual([{
      type: "media",
      url: "https://drive.example/api/v1/links/nod_video",
      title: "clip.mp4",
      contentType: "video/mp4",
      tracks: [{ title: "clip.vtt", url: "https://drive.example/api/v1/links/nod_vtt" }],
    }, "*"]);
    expect(onPlayback).toHaveBeenLastCalledWith(expect.objectContaining({ paused: true }));
    expect(screen.getByRole("status").textContent).toBe("Playing on Living room");
  });

  it("shows the device name as text, never as markup", async () => {
    const { source } = castSource();
    render(<CastButton source={source} local={mediaElement()} onPlayback={() => {}} />);
    loaded();
    posts();
    const name = '<img src=x onerror="alert(1)">TV';
    fromFrame({ type: "state", castState: "CONNECTED", device: name });
    fromFrame({ type: "session", id: "session-1" });
    const status = await screen.findByRole("status");
    expect(status.textContent).toBe(`Playing on ${name}`);
    expect(status.querySelector("img")).toBeNull();
  });

  it("tears the frame down at its second load, drops the session and sends nothing more", async () => {
    const { source, mint } = castSource();
    const onPlayback = vi.fn();
    const view = render(<CastButton source={source} local={mediaElement()} onPlayback={onPlayback} />);
    loaded();
    const post = posts();
    fromFrame({ type: "session", id: "session-1" });
    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    const win = frame()!.contentWindow;
    // A new media element in the same player starts nothing over: the count belongs to the frame.
    view.rerender(<CastButton source={source} local={mediaElement()} onPlayback={onPlayback} />);
    loaded();
    expect(frame()).toBeNull();
    expect(source.session.current).toBe("");
    expect(onPlayback).toHaveBeenLastCalledWith(null);
    fromFrame({ type: "session", id: "session-2" }, win);
    fromFrame({ type: "state", castState: "CONNECTED", device: "Other" }, win);
    expect(post).toHaveBeenCalledTimes(1);
    expect(mint).toHaveBeenCalledTimes(2);
    expect(source.session.current).toBe("");
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("ignores a message from any window but the frame's", () => {
    const { source, mint } = castSource();
    render(<CastButton source={source} local={mediaElement()} onPlayback={() => {}} />);
    loaded();
    fromFrame({ type: "session", id: "session-1" }, window);
    fromFrame({ type: "session", id: "session-1" }, null);
    expect(mint).not.toHaveBeenCalled();
    expect(source.session.current).toBe("");
  });

  it("passes a remembered session to a fresh frame by its name, and keeps it while the rejoin is pending", () => {
    const { source } = castSource();
    source.session.current = "session-7";
    render(<CastButton source={source} local={mediaElement()} onPlayback={() => {}} />);
    expect(frame()!.getAttribute("name")).toBe("session-7");
    loaded();
    fromFrame({ type: "state", castState: "NOT_CONNECTED" });
    expect(source.session.current).toBe("session-7");
  });
});

describe("castMessage", () => {
  const iframe = document.createElement("iframe");
  document.body.append(iframe);
  const from = (data: unknown, source: MessageEventSource | null = iframe.contentWindow) =>
    castMessage(new MessageEvent("message", { data, source }), iframe, 100);

  it("takes the three message types the schema names", () => {
    expect(from({ type: "session", id: "s" })).toEqual({ type: "session", id: "s" });
    expect(from({ type: "state", castState: "NOT_CONNECTED" })).toEqual({ type: "state", castState: "NOT_CONNECTED", device: undefined });
    expect(from({ type: "state", castState: "CONNECTED", device: "TV" })).toEqual({ type: "state", castState: "CONNECTED", device: "TV" });
    expect(from({ type: "media-status", time: 5, paused: true, ended: false })).toEqual({ type: "media-status", time: 5, paused: true, ended: false });
  });

  it("drops hostile messages", () => {
    for (const data of [
      null, "session", [], 7,
      { type: "url", url: "https://evil.example/" },
      { type: "session", id: "s", url: "https://evil.example/" },
      { type: "session", id: 5 },
      { type: "session", id: "" },
      { type: "state", castState: "HACKED" },
      { type: "state", castState: "CONNECTED", device: { name: "TV" } },
      { type: "media-status", time: Number.NaN, paused: true, ended: false },
      { type: "media-status", time: Number.POSITIVE_INFINITY, paused: true, ended: false },
      { type: "media-status", time: "5", paused: true, ended: false },
      { type: "media-status", time: 5, paused: "no", ended: false },
      { type: "media-status", time: 5, paused: true, ended: 0 },
      { type: "media-status", time: 5, paused: true, ended: false, extra: 1 },
    ]) {
      expect(from(data), JSON.stringify(data)).toBeNull();
    }
    expect(from({ type: "session", id: "s" }, window)).toBeNull();
    expect(from({ type: "session", id: "s" }, null)).toBeNull();
  });

  it("clamps the time to the media's length", () => {
    expect(from({ type: "media-status", time: -40, paused: false, ended: false })).toMatchObject({ time: 0 });
    expect(from({ type: "media-status", time: 1e300, paused: false, ended: false })).toMatchObject({ time: 100 });
  });

  it("cuts a long device name", () => {
    expect(from({ type: "state", castState: "CONNECTED", device: "x".repeat(1000) })).toMatchObject({ device: "x".repeat(160) });
  });
});

describe("supportsCast", () => {
  afterEach(() => {
    delete (navigator as { userAgent?: string }).userAgent;
  });

  it("offers Chromecast on desktop Chrome and Edge for what the Default Media Receiver plays", () => {
    for (const ua of [CHROME, EDGE]) {
      agent(ua);
      expect(supportsCast("video/mp4", "a.mp4")).toBe(true);
      expect(supportsCast("audio/flac", "a.flac")).toBe(true);
      expect(supportsCast("video/x-msvideo", "a.avi")).toBe(false);
      expect(supportsCast("video/mp4", "a.mkv")).toBe(false);
    }
    for (const ua of [FIREFOX, SAFARI, ANDROID]) {
      agent(ua);
      expect(supportsCast("video/mp4", "a.mp4")).toBe(false);
    }
  });
});

describe("the player's TV button", () => {
  beforeEach(() => {
    agent(CHROME);
    chromecastEnabled.set(true);
  });
  afterEach(() => {
    delete (navigator as { userAgent?: string }).userAgent;
    chromecastEnabled.set(false);
    vi.restoreAllMocks();
  });

  const cast = (local: HTMLMediaElement) => ({ source: castSource().source, local, onPlayback: () => {} });
  const remote = (state: string, available: boolean) => ({
    state,
    watchAvailability: vi.fn((callback: (available: boolean) => void) => {
      if (!available) return Promise.reject(new DOMException("unsupported", "NotSupportedError"));
      callback(true);
      return Promise.resolve(1);
    }),
    cancelWatchAvailability: vi.fn(() => Promise.resolve()),
    prompt: vi.fn(() => Promise.resolve()),
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  });

  it("holds the Chromecast frame on a desktop without a browser route", () => {
    const media = mediaElement();
    render(<MediaControls media={media} cast={cast(media)} kind="video" stage={null} />);
    expect(frame()).not.toBeNull();
  });

  it("holds no frame on a phone", () => {
    const media = mediaElement();
    render(<MediaControls media={media} cast={cast(media)} kind="video" stage={null} phone />);
    expect(frame()).toBeNull();
  });

  it("holds no frame while the browser's own route to a TV is offered or in use", async () => {
    const offered = mediaElement();
    Object.defineProperty(offered, "remote", { value: remote("disconnected", true), configurable: true });
    const view = render(<MediaControls media={offered} cast={cast(offered)} kind="video" stage={null} />);
    await screen.findByRole("button", { name: "Play on a TV" });
    expect(frame()).toBeNull();
    view.unmount();

    const connected = mediaElement();
    Object.defineProperty(connected, "remote", { value: remote("connected", false), configurable: true });
    render(<MediaControls media={connected} cast={cast(connected)} kind="video" stage={null} />);
    await act(async () => {});
    expect(frame()).toBeNull();
  });
});
