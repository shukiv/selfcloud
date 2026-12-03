// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, useLocation } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { desktopViewport } from "../../test/viewport";
import { setLang } from "../../lib/i18n";
import ImportList from "./ImportList";
import type { ImportRow } from "../../lib/imports/api";

const mocks = vi.hoisted(() => ({ listImports: vi.fn() }));
vi.mock("../../lib/imports/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/imports/api")>()),
  listImports: mocks.listImports,
}));

const A = "imp_aaaaaaaa11";
const B = "imp_bbbbbbbb22";
const C = "imp_cccccccc33";

function imp(id: string, state: ImportRow["state"], created: string): ImportRow {
  return {
    id,
    source: "archive",
    state,
    folder: "fld_mmmmmmmm",
    parent: "nod_rootroot",
    on_conflict: "rename",
    entries: 3,
    declared_bytes: 100,
    files: 3,
    bytes: 100,
    skipped: 0,
    job: "job_x",
    created_at: created,
    updated_at: created,
    finished_at: null,
  };
}

// Probe shows the address the empty list's action opened.
function Probe() {
  const loc = useLocation();
  return <output data-testid="at">{loc.pathname}</output>;
}

function renderList() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={["/imports"]}>
        <Probe />
        <ImportList />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

let undoViewport: () => void;
describe("the imports list", () => {
  beforeEach(async () => {
    await setLang("en");
    mocks.listImports.mockReset();
    undoViewport = desktopViewport();
  });
  afterEach(() => undoViewport());

  it("lists the caller's imports as links to their progress pages, in the order the server gives", async () => {
    mocks.listImports.mockResolvedValue({ imports: [imp(A, "done", "2026-11-06T10:00:00Z"), imp(B, "paused", "2026-11-05T10:00:00Z")], next: null });
    renderList();
    const first = await screen.findByRole("link", { name: /Done/ });
    expect(first.getAttribute("href")).toBe(`/imports/${A}`);
    expect(screen.getByRole("link", { name: /Paused/ }).getAttribute("href")).toBe(`/imports/${B}`);
    const hrefs = screen.getAllByRole("link").map((a) => a.getAttribute("href"));
    expect(hrefs.indexOf(`/imports/${A}`)).toBeLessThan(hrefs.indexOf(`/imports/${B}`));
  });

  it("shows more of the list with the token the last page answered, and no more button at the end", async () => {
    mocks.listImports
      .mockResolvedValueOnce({ imports: [imp(A, "done", "2026-11-06T10:00:00Z")], next: "1793971200000.imp_next" })
      .mockResolvedValueOnce({ imports: [imp(C, "cancelled", "2026-11-01T10:00:00Z")], next: null });
    renderList();
    fireEvent.click(await screen.findByRole("button", { name: "Show more imports" }));
    expect(await screen.findByRole("link", { name: /Cancelled/ })).toBeTruthy();
    await waitFor(() => expect(screen.queryByRole("button", { name: "Show more imports" })).toBeNull());
    expect(mocks.listImports).toHaveBeenNthCalledWith(2, "1793971200000.imp_next");
  });

  // The empty list keeps its frame and its column headers, with antd's Empty in the body: a title, one line of description, and
  // an action that opens My files (the owner's rule of 2026-11-09, decision 114).
  it("an empty list keeps its headers and shows the Empty with its action, which opens My files", async () => {
    mocks.listImports.mockResolvedValue({ imports: [], next: null });
    renderList();
    expect(await screen.findByText("No imports yet")).toBeTruthy();
    expect(screen.getByText("State")).toBeTruthy();
    expect(screen.getByText("Started")).toBeTruthy();
    expect(screen.getByText("Files")).toBeTruthy();
    expect(screen.getByText("Archive imports you start show here.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Open My files" }));
    await waitFor(() => expect(screen.getByTestId("at").textContent).toBe("/files"));
  });
});
