// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from "vitest";
import * as frame from "../frame";
import { readerFrameURL, readerOrigin } from "../files/reader";
import { session } from "../session";
import { copies } from "./lifecycle";
import { preparedReader, prepareReader } from "./readerFrame";

const ORIGIN = "https://files.example";

// jsdom has no iframe.sandbox token list; a plain one is enough to prepare the frame.
if (!("sandbox" in HTMLIFrameElement.prototype)) {
  Object.defineProperty(HTMLIFrameElement.prototype, "sandbox", { get: () => ({ add: () => undefined }) });
}

afterEach(() => {
  vi.restoreAllMocks();
  session.set(null);
  readerOrigin.set("");
  copies.set(new Map());
  document.body.replaceChildren();
});

describe("standby reader frame", () => {
  it("uses the reader address, naming the account in a frame session, and is still reused", () => {
    vi.spyOn(frame, "frameSession").mockReturnValue(true);
    session.set({ user: { id: "usr_1" }, account: { id: "acc_01", name: "A" }, csrf: "c", publicLinks: false } as never);
    readerOrigin.set(ORIGIN);
    copies.set(new Map([["nod_book", { mime: "application/epub+zip", missing: false }]]) as never);
    prepareReader();
    const standby = document.querySelector("iframe") as HTMLIFrameElement;
    expect(standby.src).toBe(readerFrameURL(ORIGIN, "acc_01"));
    expect(standby.src).toBe(ORIGIN + "/reader/frame.html?frame=acc_01");
    window.dispatchEvent(new MessageEvent("message", { origin: ORIGIN, source: standby.contentWindow, data: { type: "ready" } }));
    expect(preparedReader(ORIGIN)).toBe(standby);
    expect(preparedReader("https://other.example")).toBeUndefined();
  });
});
