// SPDX-License-Identifier: AGPL-3.0-or-later

const MAX_MS = 172_800_000;

function plainObject(value) {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return false;
  const prototype = Object.getPrototypeOf(value);
  return prototype === Object.prototype || prototype === null;
}

function exact(value, keys) {
  return plainObject(value) && Reflect.ownKeys(value).length === keys.length && keys.every((key) => Object.hasOwn(value, key));
}

function finite(value, min, max) {
  return typeof value === "number" && Number.isFinite(value) && value >= min && value <= max;
}

export function parseCommand(data) {
  if (!plainObject(data) || typeof data.type !== "string") return null;
  switch (data.type) {
    case "ping": return exact(data, ["type"]) ? { type: "ping" } : null;
    case "load": {
      if (!exact(data, ["type", "url", "seekMs"]) || typeof data.url !== "string" || data.url.length > 4096 || !finite(data.seekMs, 0, MAX_MS)) return null;
      try {
        const url = new URL(data.url);
        if ((url.protocol !== "http:" && url.protocol !== "https:") || !url.pathname.startsWith("/api/v1/links/") || url.username || url.password || /^[a-z][a-z0-9+.-]*:\/\/[^/?#]*@/i.test(data.url)) return null;
      } catch { return null; }
      return { type: "load", url: data.url, seekMs: data.seekMs };
    }
    case "play":
    case "pause": return exact(data, ["type"]) ? { type: data.type } : null;
    case "seek": return exact(data, ["type", "ms"]) && finite(data.ms, 0, MAX_MS) ? { type: "seek", ms: data.ms } : null;
    case "volume": return exact(data, ["type", "value"]) && finite(data.value, 0, 1) ? { type: "volume", value: data.value } : null;
    case "muted": return exact(data, ["type", "value"]) && typeof data.value === "boolean" ? { type: "muted", value: data.value } : null;
    case "rate": return exact(data, ["type", "value"]) && finite(data.value, 0.25, 4) ? { type: "rate", value: data.value } : null;
    default: return null;
  }
}

// IDs are FFmpeg AVCodecID enum values as used by libmedia's AVCodecID; the values follow the enum in its bundled UMD
// chunks. The build record lists WMV1, WMV2 and WMV3 for wmv-simd, but not VC-1.
const decoderIds = new Map([
  [12, "mpeg4"], [14, "msmpeg4"], [15, "msmpeg4"], [16, "msmpeg4"], [2, "mpeg2video"],
  [17, "wmv"], [18, "wmv"], [71, "wmv"],
  [27, "h264"], [173, "hevc"], [86017, "mp3"], [86018, "aac"], [86019, "ac3"],
  [86056, "eac3"], [86020, "dca"], [86028, "flac"],
]);

export function wasmPath(type, codecId) {
  if (type === "resampler") return "/player/lm-1.4.0/resample/resample-simd.wasm";
  if (type === "stretchpitcher") return "/player/lm-1.4.0/stretchpitch/stretchpitch-simd.wasm";
  if (type !== "decoder" || !Number.isInteger(codecId)) return null;
  const name = decoderIds.get(codecId);
  return name ? `/player/lm-1.4.0/decode/${name}-simd.wasm` : null;
}

export function playerSupported(env) {
  return env?.fetch === true && env.webAssembly === true && env.webgl === true && env.audioContext === true && env.arrayBuffer === true && env.wasmGlobal === true;
}

// The options of libmedia's load (vendored build lm-1.4.0): ioLoaderOptions.preload is the size of each range request the
// loader makes (the Range header runs from the read position to position + preload - 1), 5 MiB by default. A larger one
// pays the round trip of a distant server once for more bytes. The size is fixed here, not a setting: a proxy that capped
// the size of an answer would need a smaller one.
export const LOAD_OPTIONS = { ioLoaderOptions: { preload: 32 * 1024 * 1024 } };
