// SPDX-License-Identifier: AGPL-3.0-or-later

import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { LOAD_OPTIONS, parseCommand, playerSupported, wasmPath } from "../public/player/protocol.js";

// The test sits in scripts/, out of the build: everything in public/ is shipped.
const root = fileURLToPath(new URL("../public/player/", import.meta.url));
const link = "https://files.example/api/v1/links/signed";

test("parseCommand validates every command shape and bound", () => {
  assert.deepEqual(parseCommand({ type: "ping" }), { type: "ping" });
  assert.equal(parseCommand({ type: "ping", x: 1 }), null);
  assert.deepEqual(parseCommand({ type: "load", url: link, seekMs: 0 }), { type: "load", url: link, seekMs: 0 });
  assert.equal(parseCommand({ type: "load", url: link, seekMs: 172_800_000 }).seekMs, 172_800_000);
  for (const seekMs of [-1, 172_800_001, NaN, Infinity, "1"]) assert.equal(parseCommand({ type: "load", url: link, seekMs }), null);
  for (const url of ["/api/v1/links/x", "ftp://files.example/api/v1/links/x", "https://files.example/no", "https://u:p@files.example/api/v1/links/x", "https://@files.example/api/v1/links/x", "x" ]) {
    assert.equal(parseCommand({ type: "load", url, seekMs: 0 }), null);
  }
  assert.equal(parseCommand({ type: "load", url: `${link}${"x".repeat(4096)}`, seekMs: 0 }), null);
  for (const type of ["play", "pause"]) assert.deepEqual(parseCommand({ type }), { type });
  for (const ms of [0, 172_800_000]) assert.deepEqual(parseCommand({ type: "seek", ms }), { type: "seek", ms });
  for (const ms of [-1, 172_800_001, NaN, Infinity, "0"]) assert.equal(parseCommand({ type: "seek", ms }), null);
  for (const value of [0, 1]) assert.deepEqual(parseCommand({ type: "volume", value }), { type: "volume", value });
  for (const value of [-0.1, 1.1, NaN, Infinity, "0.5"]) assert.equal(parseCommand({ type: "volume", value }), null);
  for (const value of [true, false]) assert.deepEqual(parseCommand({ type: "muted", value }), { type: "muted", value });
  for (const value of [0.25, 4]) assert.deepEqual(parseCommand({ type: "rate", value }), { type: "rate", value });
  for (const value of [0.249, 4.001, NaN, Infinity, "1"]) assert.equal(parseCommand({ type: "rate", value }), null);
});

test("parseCommand requires a plain object and an exact shape", () => {
  assert.equal(parseCommand(null), null);
  assert.equal(parseCommand([]), null);
  assert.equal(parseCommand(() => undefined), null);
  assert.deepEqual(parseCommand(Object.assign(Object.create(null), { type: "play" })), { type: "play" });
  class Command { type = "play"; }
  assert.equal(parseCommand(new Command()), null);
  assert.equal(parseCommand({ type: "play", extra: true }), null);
  const withSymbol = { type: "play" };
  withSymbol[Symbol("extra")] = true;
  assert.equal(parseCommand(withSymbol), null);
  assert.equal(parseCommand({ type: "wat" }), null);
  assert.equal(parseCommand({ type: "muted", value: 1 }), null);
});

test("wasmPath maps supported codec enum values to existing vendored files", () => {
  const ids = [12, 14, 15, 16, 2, 17, 18, 71, 27, 173, 86017, 86018, 86019, 86056, 86020, 86028];
  for (const id of ids) {
    const path = wasmPath("decoder", id);
    assert.ok(path);
    assert.ok(path.startsWith("/player/lm-1.4.0/"));
    assert.ok(existsSync(new URL(`.${path.slice("/player".length)}`, `file://${root}`)));
  }
  for (const type of ["resampler", "stretchpitcher"]) {
    const path = wasmPath(type, 0);
    assert.ok(path);
    assert.ok(existsSync(new URL(`.${path.slice("/player".length)}`, `file://${root}`)));
  }
  assert.equal(wasmPath("decoder", -1), null);
  assert.equal(wasmPath("decoder", 70), null);
  assert.equal(wasmPath("decoder", 99999), null);
  assert.equal(wasmPath("other", 12), null);
  assert.equal(wasmPath("decoder", "12"), null);
});

test("playerSupported requires all browser capabilities used by the WebAssembly player", () => {
  const capabilities = { fetch: true, webAssembly: true, webgl: true, audioContext: true, arrayBuffer: true, wasmGlobal: true };
  assert.equal(playerSupported(capabilities), true);
  for (const name of Object.keys(capabilities)) {
    assert.equal(playerSupported({ ...capabilities, [name]: false }), false, `${name} is required`);
  }
});

test("the load options ask libmedia for 32 MiB range requests, and frame.js passes them to load", async () => {
  assert.deepEqual(LOAD_OPTIONS, { ioLoaderOptions: { preload: 32 * 1024 * 1024 } });
  const { readFile } = await import("node:fs/promises");
  const frame = await readFile(new URL("frame.js", new URL("../public/player/", import.meta.url)), "utf8");
  assert.match(frame, /player\.load\(command\.url, LOAD_OPTIONS\)/);
});

test("frame.html preloads protocol.js and queue.js beside frame.js", async () => {
  const { readFile } = await import("node:fs/promises");
  const html = await readFile(new URL("frame.html", new URL("../public/player/", import.meta.url)), "utf8");
  for (const name of ["protocol.js", "queue.js"]) assert.ok(html.includes(`<link rel="modulepreload" href="/player/${name}">`), name);
});
