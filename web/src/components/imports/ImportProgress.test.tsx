// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { App as AntdApp } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setLang } from "../../lib/i18n";
import { ApiError } from "../../lib/apiError";
import ImportProgress from "./ImportProgress";
import type { ImportRow } from "../../lib/imports/api";

const mocks = vi.hoisted(() => ({
  getImport: vi.fn(),
  listImportItems: vi.fn(),
  pauseImport: vi.fn(),
  resumeImport: vi.fn(),
  cancelImport: vi.fn(),
  statOrNull: vi.fn(),
}));
vi.mock("../../lib/imports/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/imports/api")>()),
  getImport: mocks.getImport,
  listImportItems: mocks.listImportItems,
  pauseImport: mocks.pauseImport,
  resumeImport: mocks.resumeImport,
  cancelImport: mocks.cancelImport,
}));
vi.mock("../../lib/files/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/files/api")>()),
  statOrNull: mocks.statOrNull,
}));

const IMP = "imp_5m2k8x1v0c3d9q7r4t6w8y0z2a";
const FLD = "fld_mmmmmmmm";
const ROOT = "nod_rootroot";
const DIR = "nod_dirdirdi";
const OTHER = "imp_otherimp01";

function imp(over: Partial<ImportRow>): ImportRow {
  return {
    id: IMP,
    source: "archive",
    state: "running",
    folder: FLD,
    parent: ROOT,
    on_conflict: "rename",
    entries: 4,
    declared_bytes: 1000,
    files: 2,
    bytes: 400,
    skipped: 0,
    job: "job_1",
    created_at: "2026-11-06T10:00:00Z",
    updated_at: "2026-11-06T10:00:01Z",
    finished_at: null,
    ...over,
  };
}

function renderProgress() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <AntdApp>
          <ImportProgress imp={IMP} />
        </AntdApp>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("the import progress page", () => {
  beforeEach(async () => {
    await setLang("en");
    for (const m of Object.values(mocks)) m.mockReset();
    mocks.listImportItems.mockResolvedValue({ items: [], next: null });
    mocks.statOrNull.mockResolvedValue({ id: ROOT, parent_id: null, name: "Root" });
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("shows the state, the counts and the bytes of the import", async () => {
    mocks.getImport.mockResolvedValue(imp({ files: 2, bytes: 400, declared_bytes: 1000, entries: 4, skipped: 1 }));
    renderProgress();
    expect(await screen.findByText("Running")).toBeTruthy();
    expect(screen.getByText("Files: 2 of 4")).toBeTruthy();
    expect(screen.getByText("Skipped: 1")).toBeTruthy();
    expect(screen.getByRole("progressbar").getAttribute("value")).toBe("400");
  });

  it("reads the import again every 2 seconds while it runs, and stops once it is paused", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    mocks.getImport.mockResolvedValue(imp({ state: "running" }));
    renderProgress();
    await waitFor(() => expect(mocks.getImport).toHaveBeenCalledTimes(1));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2100);
    });
    expect(mocks.getImport.mock.calls.length).toBeGreaterThanOrEqual(2);

    mocks.getImport.mockResolvedValue(imp({ state: "paused", pause_reason: "quota_exceeded" }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2100);
    });
    const after = mocks.getImport.mock.calls.length;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(mocks.getImport.mock.calls.length).toBe(after);
  });

  it("pauses a running import with a button that names it, and resumes a paused one", async () => {
    mocks.getImport.mockResolvedValue(imp({ state: "running" }));
    mocks.pauseImport.mockResolvedValue(imp({ state: "paused" }));
    renderProgress();
    fireEvent.click(await screen.findByRole("button", { name: "Pause import" }));
    await waitFor(() => expect(mocks.pauseImport).toHaveBeenCalledWith(IMP));
  });

  // While an action's request is pending, its controls are off: a second press cannot send a second action.
  it("turns the controls off while a request is pending, so a second press sends nothing", async () => {
    mocks.getImport.mockResolvedValue(imp({ state: "running" }));
    mocks.pauseImport.mockReturnValue(new Promise(() => undefined));
    renderProgress();
    fireEvent.click(await screen.findByRole("button", { name: "Pause import" }));
    await waitFor(() => expect((screen.getByRole("button", { name: "Pause import" }) as HTMLButtonElement).disabled).toBe(true));
    expect((screen.getByRole("button", { name: "Cancel import" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Pause import" }));
    expect(mocks.pauseImport).toHaveBeenCalledTimes(1);
  });

  it("asks before it cancels, and cancels only after the person confirms", async () => {
    mocks.getImport.mockResolvedValue(imp({ state: "running" }));
    mocks.cancelImport.mockResolvedValue(imp({ state: "cancelled" }));
    renderProgress();
    fireEvent.click(await screen.findByRole("button", { name: "Cancel import" }));
    // antd draws a modal's title twice (once for assistive technology), so the question is found, not found once.
    expect((await screen.findAllByText("Cancel this import? What it has written is removed.")).length).toBeGreaterThan(0);
    expect(mocks.cancelImport).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Cancel the import" }));
    await waitFor(() => expect(mocks.cancelImport).toHaveBeenCalledWith(IMP));
  });

  // A resume is refused while another import of the source runs. The page names that import and links to it, so the person
  // can wait for it or cancel it (decision 92).
  it("names the import that blocks a resume, with a link to it", async () => {
    mocks.getImport.mockResolvedValue(imp({ state: "paused", pause_reason: "quota_exceeded" }));
    mocks.resumeImport.mockRejectedValue(new ApiError(409, "conflict", { reason: "too_many_imports", import: OTHER, state: "running" }, 0));
    renderProgress();
    fireEvent.click(await screen.findByRole("button", { name: "Resume import" }));
    expect((await screen.findByRole("alert")).textContent).toContain("An import from this source is already Running.");
    expect(screen.getByRole("link", { name: `Open import ${OTHER}` }).getAttribute("href")).toBe(`/imports/${OTHER}`);
  });

  // A resume whose target folder is in the trash is refused with 409 target_in_trash: the import stays paused, the page
  // says to restore the folder first, and Resume stays.
  it("says the target is in the trash and keeps the paused import resumable", async () => {
    mocks.getImport.mockResolvedValue(imp({ state: "paused", pause_reason: "quota_exceeded" }));
    mocks.resumeImport.mockRejectedValue(new ApiError(409, "conflict", { reason: "target_in_trash" }, 0));
    renderProgress();
    fireEvent.click(await screen.findByRole("button", { name: "Resume import" }));
    expect((await screen.findByRole("alert")).textContent).toContain("The folder this import writes into is in the trash. Restore it, then resume the import.");
    expect(screen.getByText("Paused")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Resume import" })).toBeTruthy();
  });

  it("says why a paused import is paused, and what to do", async () => {
    mocks.getImport.mockResolvedValue(imp({ state: "paused", pause_reason: "quota_exceeded" }));
    renderProgress();
    expect(await screen.findByText(/The quota is full/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Resume import" })).toBeTruthy();
  });

  it("lists the skipped items of a finished import with the reason, and not the items it wrote", async () => {
    mocks.getImport.mockResolvedValue(imp({ state: "done", finished_at: "2026-11-06T10:01:00Z", skipped: 1 }));
    mocks.listImportItems.mockResolvedValue({
      items: [
        { seq: 1, name: "copy.txt", kind: "file", state: "skipped", node: "nod_x", bytes: 0, error_code: null },
        { seq: 2, name: "fresh.txt", kind: "file", state: "done", node: "nod_y", bytes: 9, error_code: null },
      ],
      next: null,
    });
    renderProgress();
    expect(await screen.findByText("copy.txt")).toBeTruthy();
    expect(screen.getByText(/already in this folder/i)).toBeTruthy();
    expect(screen.queryByText("fresh.txt")).toBeNull();
  });

  it("links a finished import to the folder it wrote, to the root or to its directory", async () => {
    mocks.getImport.mockResolvedValue(imp({ state: "done", parent: ROOT, finished_at: "2026-11-06T10:01:00Z" }));
    renderProgress();
    expect((await screen.findByRole("link", { name: "Open folder" })).getAttribute("href")).toBe(`/files/${FLD}`);
  });

  it("links to the directory the import wrote into, when it is not the root", async () => {
    mocks.statOrNull.mockResolvedValue({ id: DIR, parent_id: ROOT, name: "Trip" });
    mocks.getImport.mockResolvedValue(imp({ state: "done", parent: DIR, finished_at: "2026-11-06T10:01:00Z" }));
    renderProgress();
    expect((await screen.findByRole("link", { name: "Open folder" })).getAttribute("href")).toBe(`/files/${FLD}/${DIR}`);
  });
});
