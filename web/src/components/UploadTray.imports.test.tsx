// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../lib/apiError";
import { setLang } from "../lib/i18n";
import { conflictAsk, uploads, type UploadItem } from "../lib/files/uploads";

// An archive upload for an import is a tray row like any other (decision 92, im2, D4). A finished import links to its progress
// page, the row says it is an import, and a refusal of the import reads as its sentence.
vi.mock("../lib/files/uploads", async (orig) => ({
  ...(await orig<typeof import("../lib/files/uploads")>()),
  manager: new Proxy({}, { get: () => vi.fn(async () => {}) }),
}));

import UploadTray from "./UploadTray";

const IMP = "imp_5m2k8x1v0c3d9q7r4t6w8y0z2a";

function item(over: Partial<UploadItem>): UploadItem {
  return {
    id: 1,
    name: "photos.zip",
    size: 1000,
    mime: "application/zip",
    lastModified: 0,
    target: { folder: "fld_mmmmmmmm" },
    status: "queued",
    offset: 0,
    speed: 0,
    onConflict: "rename",
    url: "/api/v1/uploads/upl_1",
    nodeID: null,
    error: null,
    suggested: "",
    head: "a".repeat(64),
    importIntent: { source: "archive", onConflict: "rename" },
    importID: null,
    ...over,
  };
}

function renderTray() {
  return render(
    <MemoryRouter>
      <UploadTray />
    </MemoryRouter>,
  );
}

describe("the upload tray's import rows", () => {
  beforeEach(async () => {
    await setLang("en");
    conflictAsk.set(null);
    uploads.set([]);
  });

  it("a finished import links to its progress page, by the name of its file", () => {
    // A row still running keeps the tray open; a tray where every row ended folds away (its own rule).
    uploads.set([item({ status: "done", importID: IMP }), item({ id: 2, name: "more.zip", importIntent: null, status: "uploading", offset: 5 })]);
    renderTray();
    const link = screen.getByRole("link", { name: "Open import: photos.zip" });
    expect(link.getAttribute("href")).toBe(`/imports/${IMP}`);
  });

  // A finished import is a row with its link. The tray folds when every row has ended, so an import that ended must hold it open:
  // otherwise the link to the progress page is folded away at once (decision 92, im2, D4).
  it("a finished import keeps the tray open, with its link", () => {
    uploads.set([item({ status: "done", importID: "imp_abc12345", nodeID: null })]);
    renderTray();
    expect(screen.getByRole("link", { name: /Open import/ }).getAttribute("href")).toBe("/imports/imp_abc12345");
  });

  it("a row of an import says so, and an ordinary upload's row does not link to one", () => {
    uploads.set([item({ id: 1, status: "uploading", offset: 10 }), item({ id: 2, name: "plain.txt", importIntent: null, status: "done" })]);
    renderTray();
    const rows = screen.getAllByRole("listitem");
    expect(within(rows[0]).getByText("Import")).toBeTruthy();
    expect(within(rows[1]).queryByText("Import")).toBeNull();
    expect(screen.queryByRole("link", { name: /Open import: plain\.txt/ })).toBeNull();
  });

  it("a refused import shows its sentence, not the code", async () => {
    uploads.set([item({ status: "failed", error: new ApiError(409, "conflict", { reason: "too_many_imports" }, 0) })]);
    renderTray();
    // The sentence is in the imports catalogue, which loads when such a refusal is shown.
    expect(await screen.findByText(/already running/)).toBeTruthy();
    expect(screen.queryByText("too_many_imports")).toBeNull();
  });
});
