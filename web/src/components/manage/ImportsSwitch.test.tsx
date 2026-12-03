// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { setLang } from "../../lib/i18n";
import ImportsSwitch from "./ImportsSwitch";

const mocks = vi.hoisted(() => ({ getAccountImportSwitch: vi.fn(), setArchiveSwitch: vi.fn() }));
vi.mock("../../lib/imports/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/imports/api")>()),
  getAccountImportSwitch: mocks.getAccountImportSwitch,
  setArchiveSwitch: mocks.setArchiveSwitch,
}));

const ACC = "acc_5m2k8x1v0c3d9q7r4t6w8y0z2a";

function renderSwitch() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <ImportsSwitch account={ACC} />
    </QueryClientProvider>,
  );
}

// The owner's switch for the archive source (decision 92, im2, D7). It sits with the account's other policies on Overview.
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

  it("turns the account's switch off, and shows that it was saved", async () => {
    mocks.getAccountImportSwitch.mockResolvedValue({ imports_archive: true, imports_archive_available: true });
    mocks.setArchiveSwitch.mockResolvedValue({ source: "archive", enabled: false });
    renderSwitch();
    fireEvent.click(await loadedBox());
    await waitFor(() => expect(mocks.setArchiveSwitch).toHaveBeenCalledWith(ACC, false));
    expect(await screen.findByText("Saved.")).toBeTruthy();
  });

  it("says when the installation has the archive source turned off, and cannot change it", async () => {
    mocks.getAccountImportSwitch.mockResolvedValue({ imports_archive: true, imports_archive_available: false });
    renderSwitch();
    expect(await screen.findByText("The server does not offer archive imports.")).toBeTruthy();
    const box = (await screen.findByRole("checkbox", { name: "Allow archive imports" })) as HTMLInputElement;
    expect(box.disabled).toBe(true);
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
