// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { setLang } from "../../lib/i18n";
import mainFr from "../../i18n/fr.json";
import ImportList from "./ImportList";

// The French imports catalogue fails to load while mocks.fail is set: its loader rejects, as a chunk that cannot be fetched does.
const mocks = vi.hoisted(() => ({ fail: true }));
vi.mock("../../i18n/imports/fr.json", async (importOriginal) => {
  if (mocks.fail) throw new Error("the catalogue did not load");
  return importOriginal();
});

const generic = (mainFr as Record<string, string>)["error.generic"];
const retry = (mainFr as Record<string, string>)["files.retry"];

function renderList() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <ImportList />
    </QueryClientProvider>,
  );
}

// An import screen whose own texts did not load shows the main catalogue's generic error and a retry, never a blank page.
describe("an import screen whose texts did not load", () => {
  beforeEach(async () => {
    mocks.fail = true;
    await setLang("fr");
  });

  it("shows the generic error with a retry", async () => {
    renderList();
    expect(await screen.findByText(generic)).toBeTruthy();
    expect(screen.getByRole("button", { name: retry })).toBeTruthy();
  });

  it("the retry reads the catalogue again, and the screen draws", async () => {
    renderList();
    await screen.findByText(generic);
    mocks.fail = false;
    fireEvent.click(screen.getByRole("button", { name: retry }));
    await waitFor(() => expect(screen.queryByText(generic)).toBeNull());
    expect(screen.queryByRole("button", { name: retry })).toBeNull();
  });
});
