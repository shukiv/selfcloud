// SPDX-License-Identifier: AGPL-3.0-or-later

import { LOAD_OPTIONS, parseCommand, playerSupported, wasmPath } from "./protocol.js";
import { createPlayerCallQueue } from "./queue.js";

const appOrigin = location.origin;
const postReady = () => parent.postMessage({ type: "ready", v: 1 }, appOrigin);
const playerCapabilities = (() => {
  let webgl = false;
  try {
    const context = document.createElement("canvas").getContext("webgl");
    if (context) {
      context.getExtension("WEBGL_lose_context")?.loseContext();
      webgl = true;
    }
  } catch {}
  const webAssembly = typeof WebAssembly !== "undefined";
  return {
    fetch: typeof fetch === "function",
    webAssembly: webAssembly && typeof WebAssembly.instantiate === "function",
    webgl,
    audioContext: typeof AudioContext !== "undefined" || typeof webkitAudioContext !== "undefined",
    arrayBuffer: typeof ArrayBuffer !== "undefined",
    wasmGlobal: webAssembly && typeof WebAssembly.Global !== "undefined",
  };
})();
let port = null;
let player = null;
let loaded = false;
let initialCommandsApplied = false;
let consumedLoad = false;
let buffering = false;
let lastStatus = 0;
let sizeSent = false;
let paused = true;
let muted = false;
let volume = 1;
let playbackRate = 1;
let wantedPlay = false;
let pendingSeekMs = null;

function send(message) {
  if (port) port.postMessage(message);
}

function error(code) {
  send({ type: "error", code: ["unsupported", "network", "decode", "internal"].includes(code) ? code : "internal" });
}

function errorCode(value) {
  const code = value && typeof value === "object" && typeof value.code === "number" ? value.code : -1;
  return code === 2 ? "network" : code === 3 ? "decode" : code === 4 ? "unsupported" : "internal";
}

const invokePlayer = createPlayerCallQueue(() => error("internal"));

async function applyPendingCommands() {
  if (!loaded || !player) return;
  const calls = [
    invokePlayer(() => player.setVolume(muted ? 0 : volume)),
    invokePlayer(() => player.setPlaybackRate(playbackRate)),
  ];
  if (pendingSeekMs !== null) {
    const ms = pendingSeekMs;
    pendingSeekMs = null;
    calls.push(invokePlayer(() => player.seek(BigInt(Math.round(ms)))));
  }
  if (wantedPlay) calls.push(invokePlayer(() => player.play()));
  await calls[calls.length - 1];
  initialCommandsApplied = true;
  status();
}

function status() {
  if (!loaded || !initialCommandsApplied || !player) return;
  if (!sizeSent) {
    const canvas = document.getElementById("video")?.querySelector("canvas");
    const w = Number(player.video?.videoWidth || player.videoWidth || canvas?.width || 0);
    const h = Number(player.video?.videoHeight || player.videoHeight || canvas?.height || 0);
    if (Number.isInteger(w) && w >= 1 && w <= 16384 && Number.isInteger(h) && h >= 1 && h <= 16384) {
      sizeSent = true;
      send({ type: "size", w, h });
    }
  }
  const now = performance.now();
  if (now - lastStatus < 250) return;
  const t = Number(player.currentTime);
  const d = Number(player.getDuration());
  if (!Number.isFinite(t) || !Number.isFinite(d) || t < 0 || d < t || d > 172_800_000 || !Number.isInteger(t) || !Number.isInteger(d)) return;
  lastStatus = now;
  send({ type: "status", t, d, paused, buffering });
}

function onPlayerEvent(name, event) {
  if (name === "error") {
    // Libmedia's exception text can contain file or decoder details, so only fixed codes cross the boundary.
    error(errorCode(event));
    return;
  }
  if (name === "loaded") {
    loaded = true;
    send({ type: "event", name: "loaded" });
    void applyPendingCommands();
    return;
  }
  const allowed = { played: "played", paused: "paused", seeked: "seeked", ended: "ended" };
  if (Object.hasOwn(allowed, name)) {
    if (name === "played") paused = false;
    if (name === "paused" || name === "ended") paused = true;
    send({ type: "event", name: allowed[name] });
  }
  if (name === "waiting") buffering = true;
  if (name === "played") buffering = false;
  status();
  void event;
}

async function load(command) {
  consumedLoad = true;
  if (!playerSupported(playerCapabilities)) { error("unsupported"); return; }
  let unsupportedDecoder = false;
  try {
    const AVPlayer = globalThis.AVPlayer?.default ?? globalThis.AVPlayer;
    if (typeof AVPlayer !== "function") { error("unsupported"); return; }
    player = new AVPlayer({
      container: document.getElementById("video"),
      getWasm(type, codecId) {
        const path = wasmPath(type, codecId);
        // No path is not a failure yet: libmedia also asks before it knows the codec (id 0), and falls back to the browser's
        // own decoders. When nothing can decode the stream its load rejects, and the catch below reports it at once.
        if (!path) unsupportedDecoder = true;
        return path ? `${appOrigin}${path}` : undefined;
      },
      enableWorker: true,
    });
    for (const name of ["loaded", "played", "paused", "seeked", "ended", "error", "waiting"]) player.on(name, (event) => onPlayerEvent(name, event));
    // A load at 0 starts where the file starts: no seek is made for it.
    if (pendingSeekMs === null && command.seekMs > 0) pendingSeekMs = command.seekMs;
    await player.load(command.url, LOAD_OPTIONS);
  } catch (failure) {
    error(unsupportedDecoder ? "unsupported" : errorCode(failure));
  }
}

function commandReceived(data) {
  const command = parseCommand(data);
  if (!command) return;
  if (command.type === "ping") {
    send({ type: "pong" });
  } else if (command.type === "load") {
    if (consumedLoad) { error("internal"); return; }
    void load(command);
  } else if (command.type === "play") {
    wantedPlay = true;
    if (loaded) invokePlayer(() => player.play());
  } else if (command.type === "pause") {
    wantedPlay = false;
    if (loaded) invokePlayer(() => player.pause());
  } else if (command.type === "seek") {
    pendingSeekMs = command.ms;
    if (loaded) {
      const ms = pendingSeekMs;
      pendingSeekMs = null;
      invokePlayer(() => player.seek(BigInt(Math.round(ms))));
    }
  } else if (command.type === "volume") {
    volume = command.value;
    if (loaded) invokePlayer(() => player.setVolume(muted ? 0 : volume));
  } else if (command.type === "muted") {
    muted = command.value;
    if (loaded) invokePlayer(() => player.setVolume(muted ? 0 : volume));
  } else if (command.type === "rate") {
    playbackRate = command.value;
    if (loaded) invokePlayer(() => player.setPlaybackRate(playbackRate));
  }
}

window.addEventListener("message", function acceptPort(event) {
  if (port || event.source !== parent || event.origin !== appOrigin) return;
  const data = event.data;
  if (!data || typeof data !== "object" || Array.isArray(data) || Object.getPrototypeOf(data) !== Object.prototype || Reflect.ownKeys(data).length !== 2 || data.type !== "port" || data.v !== 1 || event.ports.length !== 1) return;
  window.removeEventListener("message", acceptPort);
  port = event.ports[0];
  port.onmessage = (message) => commandReceived(message.data);
  port.start();
});

setInterval(status, 250);
postReady();
