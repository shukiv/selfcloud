// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { setLang } from "../../lib/i18n";
import { myFilesPlace } from "../../lib/files/newPlace";
import { SIDEBAR } from "../../theme/tokens";
import SidebarNew from "./SidebarNew";

// The sidebar's New menu gets Import only when the caller may start one here (decision 92). The item is a menu entry with its icon
// and its word, as the other New entries are; the shell opens the dialog from onImport.
function renderNew(importable: boolean) {
  const onImport = vi.fn();
  render(
    <MemoryRouter>
      <SidebarNew
        place={myFilesPlace("fld_mine")}
        collapsed={false}
        coarse={false}
        sidebar={SIDEBAR}
        inline={0}
        onPick={vi.fn()}
        onFolder={vi.fn()}
        documents={[]}
        onDocument={vi.fn()}
        importable={importable}
        onImport={onImport}
      />
    </MemoryRouter>,
  );
  return { onImport };
}

describe("the sidebar's New menu and Import", () => {
  beforeEach(async () => {
    await setLang("en");
  });

  it("lists Import, and calls the shell when it is chosen, where the caller may import", async () => {
    const { onImport } = renderNew(true);
    fireEvent.click(screen.getByRole("button", { name: "New" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Import" }));
    expect(onImport).toHaveBeenCalledTimes(1);
  });

  it("does not list Import where the caller may not start one", async () => {
    renderNew(false);
    fireEvent.click(screen.getByRole("button", { name: "New" }));
    await screen.findByRole("menuitem", { name: "New folder" });
    expect(screen.queryByRole("menuitem", { name: "Import" })).toBeNull();
  });
});
