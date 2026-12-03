// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { App as AntdApp } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { setLang } from "../../lib/i18n";
import { ApiError } from "../../lib/apiError";
import ImportDialog from "./ImportDialog";

const mocks = vi.hoisted(() => ({
  startImport: vi.fn(),
  importSources: vi.fn(),
  statOrNull: vi.fn(),
  myFolders: vi.fn(),
}));
vi.mock("../../lib/files/uploads", () => ({ manager: { startImport: mocks.startImport } }));
vi.mock("../../lib/imports/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/imports/api")>()),
  importSources: mocks.importSources,
}));
vi.mock("../../lib/files/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/files/api")>()),
  statOrNull: mocks.statOrNull,
  myFolders: mocks.myFolders,
}));

const FLD = "fld_mmmmmmmm";
const DIR = "nod_dddddddd";

function renderDialog(onClose = vi.fn(), target = { folder: FLD, parent: DIR as string | null }) {
  const qc = new QueryClient();
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <AntdApp>
          <ImportDialog target={target} onClose={onClose} />
        </AntdApp>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { onClose };
}

// pick chooses a file in the file input, as the person does in the browser's picker.
function pick(name: string, type = "application/zip") {
  const file = new File(["zip-bytes"], name, { type });
  fireEvent.change(screen.getByLabelText("Choose a file"), { target: { files: [file] } });
  return file;
}

describe("the Import dialog", () => {
  beforeEach(async () => {
    await setLang("en");
    mocks.startImport.mockReset();
    mocks.importSources.mockReset().mockResolvedValue({ sources: [{ source: "archive", enabled: true }] });
    mocks.statOrNull.mockReset().mockResolvedValue({ id: DIR, name: "Trip", kind: "dir" });
    mocks.myFolders.mockReset().mockResolvedValue([{ id: FLD, name: "My files", kind: "personal", role: "manager" }]);
  });

  it("is titled Import, offers the archive as a tile, and cannot start until a file is chosen", async () => {
    renderDialog();
    expect(await screen.findByRole("dialog", { name: "Import" })).toBeTruthy();
    // The tile shows once the sources are read: an archive source that is off shows no tile.
    expect(await screen.findByText("Archive file")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Start import" }) as HTMLButtonElement).disabled).toBe(true);
  });

  // The archive is the only source, so its tile shows it and is not a control: no button, and no pressed state to be a fake toggle.
  it("shows the archive source as an icon and its word, not as a button", async () => {
    renderDialog();
    expect(await screen.findByText("Archive file")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Archive file" })).toBeNull();
    expect(screen.queryByRole("button", { pressed: true })).toBeNull();
  });

  // The sentence is split around the place's name (its own bdi element), so it is matched on the whole paragraph's text.
  const sentence = (text: string) => (_: string, el: Element | null) => el?.tagName === "P" && el.textContent === text;

  it("names the place it writes into, the folder and the directory the address shows", async () => {
    renderDialog();
    expect(await screen.findByText(sentence("Import into: My files / Trip"))).toBeTruthy();
    expect(mocks.statOrNull).toHaveBeenCalledWith(DIR);
  });

  // A name is set in its own bdi element, so a right-to-left name keeps its order inside a left-to-right sentence.
  it("sets the place's name in a bdi element", async () => {
    renderDialog();
    await screen.findByText(sentence("Import into: My files / Trip"));
    const bdi = [...document.querySelectorAll("bdi")].find((b) => b.textContent === "My files / Trip");
    expect(bdi).toBeTruthy();
  });

  // The caller's imports list is reachable from the dialog too, and the dialog closes on the way (decision 92).
  it("links to the caller's imports, and closes on the way", async () => {
    const { onClose } = renderDialog();
    const link = await screen.findByRole("link", { name: "Imports" });
    expect(link.getAttribute("href")).toBe("/imports");
    fireEvent.click(link);
    expect(onClose).toHaveBeenCalled();
  });

  it("refuses a file that is not an archive, and keeps Start off", async () => {
    renderDialog();
    await screen.findByRole("dialog", { name: "Import" });
    pick("notes.pdf", "application/pdf");
    expect(await screen.findByText("Choose a .zip, .tar, .tar.gz or .tgz file.")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Start import" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("starts the archive into the place it was opened for, keeping both on a clash by default", async () => {
    mocks.startImport.mockResolvedValue(undefined);
    const { onClose } = renderDialog();
    await screen.findByRole("dialog", { name: "Import" });
    const file = pick("photos.zip");
    fireEvent.click(screen.getByRole("button", { name: "Start import" }));
    await waitFor(() => expect(mocks.startImport).toHaveBeenCalled());
    expect(mocks.startImport).toHaveBeenCalledWith(file, { folder: FLD, parent: DIR }, { source: "archive", onConflict: "rename" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });

  it("sends the clash rule the person chose: replace", async () => {
    mocks.startImport.mockResolvedValue(undefined);
    renderDialog();
    await screen.findByRole("dialog", { name: "Import" });
    const file = pick("photos.tar.gz");
    fireEvent.mouseDown(screen.getByRole("combobox", { name: "If a name is taken" }));
    fireEvent.click(await screen.findByText("Replace the file"));
    fireEvent.click(screen.getByRole("button", { name: "Start import" }));
    await waitFor(() => expect(mocks.startImport).toHaveBeenCalled());
    expect(mocks.startImport.mock.calls[0][2]).toEqual({ source: "archive", onConflict: "replace" });
    expect(mocks.startImport.mock.calls[0][0]).toBe(file);
  });

  it("shows a refusal of too many archives as a sentence, not as its code", async () => {
    mocks.startImport.mockRejectedValue(new ApiError(409, "conflict", { reason: "too_many_archives" }, 0));
    const { onClose } = renderDialog();
    await screen.findByRole("dialog", { name: "Import" });
    pick("many.zip");
    fireEvent.click(screen.getByRole("button", { name: "Start import" }));
    expect(await screen.findByText(/remove a waiting archive from the upload tray/i)).toBeTruthy();
    expect(screen.queryByText("too_many_archives")).toBeNull();
    expect(onClose).not.toHaveBeenCalled();
  });
});
