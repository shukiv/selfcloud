// SPDX-License-Identifier: AGPL-3.0-or-later

// The Keep offline action (decision 280, off2): shown only while the feature is on, for a file of the person's own
// account; disabled with its reason for a decoder-only video and in Firefox; never for an outsider's node.

import { fireEvent, render, screen } from "@testing-library/react";
import { App } from "antd";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { memoryDB, ranges } from "../../test/offlineDB";
import { checked, configure, start, wipe } from "../../lib/offline/lifecycle";
import type { Node } from "../../lib/files/types";
import type { Me } from "../../lib/types";
import en from "../../i18n/en.json";
import { useOfflineActions } from "./Offline";

const me = { account: { id: "acc_a" }, user: { id: "usr_a" }, csrf_token: "one" } as Me;
const song: Node = {
  id: "nod_a", kind: "file", name: "song.ogg", mime_type: "audio/ogg", size: 4, etag: '"1"', folder_id: "fld_a",
  parent_id: null, no_download: false, editors_can_share: false, created_at: "", modified_at: "",
};

function Actions({ node }: { node: Node }) {
  const acts = useOfflineActions()(node);
  return <ul>{acts.map((a) => <li key={a.key} data-disabled={String(a.disabled)}>{a.label}</li>)}</ul>;
}

function draw(node: Node) {
  render(<App><Actions node={node} /></App>);
  return screen.queryAllByRole("listitem").map((li) => ({ label: li.textContent, disabled: li.dataset.disabled }));
}

beforeEach(async () => {
  vi.stubGlobal("indexedDB", memoryDB().indexedDB);
  vi.stubGlobal("IDBKeyRange", ranges);
  vi.stubGlobal("fetch", vi.fn<typeof fetch>().mockResolvedValue(new Response(null, { status: 503 })));
  Object.defineProperty(navigator, "serviceWorker", { configurable: true, value: { controller: {} } });
  await configure(true, 30);
  await start(me);
  await checked();
});

afterEach(async () => {
  await wipe();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  Reflect.deleteProperty(navigator, "serviceWorker");
});

function Keep({ node }: { node: Node }) {
  const [act] = useOfflineActions()(node);
  return <button onClick={act?.run}>go</button>;
}

describe("Keep offline", () => {
  it("is offered for a file of the person's own account", () => {
    expect(draw(song)).toEqual([{ label: "Keep offline", disabled: "false" }]);
  });

  it("is never offered for an outsider's node, which comes without its folder", () => {
    expect(draw({ ...song, folder_id: "" })).toEqual([]);
  });

  it("is not offered while the feature is off", async () => {
    await configure(false);
    expect(draw(song)).toEqual([]);
  });

  it("is disabled with the reason for a video only the in-browser decoder plays", () => {
    expect(draw({ ...song, name: "clip.avi", mime_type: "video/x-msvideo" }))
      .toEqual([{ label: "Keep offline — This format needs the in-browser decoder", disabled: "true" }]);
  });

  it("is disabled with the reason in Firefox", () => {
    vi.spyOn(navigator, "userAgent", "get").mockReturnValue("Mozilla/5.0 (X11; Linux x86_64; rv:157.0) Gecko/20100101 Firefox/157.0");
    expect(draw(song)).toEqual([{ label: "Keep offline — Unavailable in this browser for now", disabled: "true" }]);
  });

  describe("when the download fails", () => {
    async function keepWith(body: unknown, status: number) {
      localStorage.setItem("selfcloud.offline.consent", "yes");
      vi.stubGlobal("fetch", vi.fn<typeof fetch>().mockImplementation(async () => Response.json(body, { status })));
      render(<App><Keep node={song} /></App>);
      fireEvent.click(screen.getByText("go"));
    }
    afterEach(() => localStorage.removeItem("selfcloud.offline.consent"));

    it("says downloads are off for a file the no-download rule covers", async () => {
      await keepWith({ error: { code: "download_restricted" } }, 403);
      expect(await screen.findByText("Downloads are off for this file.")).toBeTruthy();
    });

    it("shows the generic text for another refusal", async () => {
      await keepWith({ error: { code: "forbidden" } }, 403);
      expect(await screen.findByText(en["error.generic"])).toBeTruthy();
      expect(screen.queryByText("Downloads are off for this file.")).toBeNull();
    });
  });
});
