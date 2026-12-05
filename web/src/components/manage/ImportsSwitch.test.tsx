// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { setLang } from "../../lib/i18n";
import { queryKey } from "../../lib/query";
import ImportsSwitch from "./ImportsSwitch";

const mocks = vi.hoisted(() => ({ getAccountImportSwitch: vi.fn(), setArchiveSwitch: vi.fn() }));
vi.mock("../../lib/imports/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/imports/api")>()),
  getAccountImportSwitch: mocks.getAccountImportSwitch,
  setArchiveSwitch: mocks.setArchiveSwitch,
}));

const ACC = "acc_5m2k8x1v0c3d9q7r4t6w8y0z2a";

const HINT =
  "People who can edit a folder can import a .zip, .tar or .tar.gz file into it. Imported files count toward the account's storage.";

function renderSwitch() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <ImportsSwitch account={ACC} />
    </QueryClientProvider>,
  );
  return qc;
}

// The owner's switch for the archive source (decision 92). It sits with the account's other policies on Overview.
describe("the owner's archive import switch", () => {
  beforeEach(async () => {
    await setLang("en");
    mocks.getAccountImportSwitch.mockReset();
    mocks.setArchiveSwitch.mockReset();
  });

  // The box is disabled until the account's switch is read, so each test waits for it to be read before it acts.
  async function loadedBox(): Promise<HTMLInputElement> {
    const box = (await screen.findByRole("checkbox", { name: "Allow archive imports" })) as HTMLInputElement;
    await waitFor(() => expect(box.disabled).toBe(false));
    return box;
  }

  it("shows the account's current value", async () => {
    mocks.getAccountImportSwitch.mockResolvedValue({ imports_archive: false, imports_archive_available: true });
    renderSwitch();
    const box = await loadedBox();
    expect(box.checked).toBe(false);
  });

  it("shows a checked switch and the hint when the source is offered and on", async () => {
    mocks.getAccountImportSwitch.mockResolvedValue({ imports_archive: true, imports_archive_available: true });
    renderSwitch();
    const box = await loadedBox();
    expect(box.checked).toBe(true);
    expect(screen.getByRole("heading", { name: "Archive imports" })).toBeTruthy();
    expect(screen.getByText(HINT)).toBeTruthy();
  });

  it("shows an unchecked switch and the hint when the source is offered and off", async () => {
    mocks.getAccountImportSwitch.mockResolvedValue({ imports_archive: false, imports_archive_available: true });
    renderSwitch();
    const box = await loadedBox();
    expect(box.checked).toBe(false);
    expect(screen.getByText(HINT)).toBeTruthy();
  });

  it("draws nothing when the installation does not offer the source", async () => {
    mocks.getAccountImportSwitch.mockResolvedValue({ imports_archive: true, imports_archive_available: false });
    const qc = renderSwitch();
    await act(async () => {
      await mocks.getAccountImportSwitch.mock.results[0].value;
    });
    await act(async () => {});
    await waitFor(() => expect(qc.getQueryState(queryKey("imports-switch", ACC))?.status).toBe("success"));
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(screen.queryByRole("heading", { name: "Archive imports" })).toBeNull();
    expect(screen.queryByText(HINT)).toBeNull();
  });

  it("draws nothing before the account read answers", () => {
    mocks.getAccountImportSwitch.mockReturnValue(new Promise(() => undefined));
    renderSwitch();
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(screen.queryByRole("heading", { name: "Archive imports" })).toBeNull();
    expect(screen.queryByText(HINT)).toBeNull();
  });

  it("keeps the error alert when the read fails", async () => {
    mocks.getAccountImportSwitch.mockRejectedValue(new Error("boom"));
    renderSwitch();
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("turns the account's switch off, and shows that it was saved", async () => {
    mocks.getAccountImportSwitch.mockResolvedValue({ imports_archive: true, imports_archive_available: true });
    mocks.setArchiveSwitch.mockResolvedValue({ source: "archive", enabled: false });
    renderSwitch();
    fireEvent.click(await loadedBox());
    await waitFor(() => expect(mocks.setArchiveSwitch).toHaveBeenCalledWith(ACC, false));
    expect(await screen.findByText("Saved.")).toBeTruthy();
  });

  it("shows a failed change as a message, not as server text", async () => {
    mocks.getAccountImportSwitch.mockResolvedValue({ imports_archive: true, imports_archive_available: true });
    mocks.setArchiveSwitch.mockRejectedValue(new Error("boom"));
    renderSwitch();
    fireEvent.click(await loadedBox());
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.queryByText("boom")).toBeNull();
  });
});
