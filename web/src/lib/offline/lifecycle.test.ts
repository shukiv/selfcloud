// SPDX-License-Identifier: AGPL-3.0-or-later

// The offline switch the sidebar reads: an answer from the installation sets it, and a failed read leaves it as it was.

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { memoryDB, ranges } from "../../test/offlineDB";
import { get } from "../store";
import { configure, enabled, wipe } from "./lifecycle";

let db: ReturnType<typeof memoryDB>;

beforeEach(() => {
  db = memoryDB();
  vi.stubGlobal("indexedDB", db.indexedDB);
  vi.stubGlobal("IDBKeyRange", ranges);
  enabled.set(false);
});

afterEach(async () => {
  await wipe();
  vi.unstubAllGlobals();
});

describe("the offline switch", () => {
  it("turns on when the installation says enabled is true", async () => {
    await configure(true);
    expect(get(enabled)).toBe(true);
  });

  it("turns off when the installation says enabled is false", async () => {
    enabled.set(true);
    await configure(false);
    expect(get(enabled)).toBe(false);
  });

  it("is left as it was when a failed info request says nothing", async () => {
    enabled.set(true);
    await configure(undefined);
    expect(get(enabled)).toBe(true);
    enabled.set(false);
    await configure(undefined);
    expect(get(enabled)).toBe(false);
  });
});
