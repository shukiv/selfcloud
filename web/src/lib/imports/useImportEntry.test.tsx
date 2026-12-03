// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, renderHook, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { FolderAccess } from "../files/types";
import { session, type Session } from "../session";
import { useImportEntry } from "./useImportEntry";

const mocks = vi.hoisted(() => ({ importSources: vi.fn() }));
vi.mock("./api", async (orig) => ({
  ...(await orig<typeof import("./api")>()),
  importSources: mocks.importSources,
}));

// A page with no session has no person who could start an import, and nothing in the entry is read for it (decision 92, im2).
// The entry is hidden there because the source is not read without a session. This test does not pin the visitor flag: it passes on
// the earlier code too, which passed visitor as false.
// A well-formed folder ID: the address parser refuses any other, and the entry would hide for that reason alone.
const FLD = "fld_5m2k8x1v0c3d9q7r4t6w8y0z2a";

describe("the Import entry on a signed-out page", () => {
  it("is hidden where a signed-in member could add, because nobody is signed in there", () => {
    const mine = { id: FLD, kind: "personal", role: "editor" } as unknown as FolderAccess;
    const { result } = renderHook(() => useImportEntry(`/files/${FLD}`, [mine]));
    expect(result.current.target).not.toBeNull();
    expect(result.current.visible).toBe(false);
  });
});

// The archive source is read on each mount, so an owner's switch turned back on shows the entry on the next page, without a
// reload. A cached answer kept the entry hidden after the switch was turned on (found by the im2 browser check).
describe("the Import entry follows the owner's archive switch", () => {
  it("shows the entry on a new mount once the switch is on, after an earlier mount read it off", async () => {
    session.set({ user: { id: "usr_member", role: "user" }, account: null, csrf: "c" } as unknown as Session);
    const mine = { id: FLD, kind: "personal", role: "contributor" } as unknown as FolderAccess;
    mocks.importSources
      .mockResolvedValueOnce({ sources: [{ source: "archive", enabled: false }] })
      .mockResolvedValueOnce({ sources: [{ source: "archive", enabled: true }] });
    const first = renderHook(() => useImportEntry(`/files/${FLD}`, [mine]));
    await waitFor(() => expect(mocks.importSources).toHaveBeenCalledTimes(1));
    await act(async () => undefined);
    expect(first.result.current.visible).toBe(false);
    first.unmount();
    const second = renderHook(() => useImportEntry(`/files/${FLD}`, [mine]));
    await waitFor(() => expect(second.result.current.visible).toBe(true));
    expect(mocks.importSources).toHaveBeenCalledTimes(2);
    session.set(null);
  });
});
