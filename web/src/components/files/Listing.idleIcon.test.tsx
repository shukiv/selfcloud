// SPDX-License-Identifier: AGPL-3.0-or-later

// An idle row's type icon is always visible (sel3i): only the empty selection circle is hidden while idle. index.css is not
// loaded here, so this checks the markup: no inline opacity 0, no hidden and no aria-hidden on any box above the icon.
// The real-browser check is the e2e section sel3i.

import { render } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { Node } from "../../lib/files/types";
import Listing, { type ListingProps } from "./Listing";

function node(id: string, name: string, over: Partial<Node> = {}): Node {
  return {
    id,
    folder_id: "f1",
    parent_id: null,
    name,
    kind: "file",
    size: 2048,
    mime_type: "text/plain",
    created_at: "2026-10-01T00:00:00Z",
    modified_at: "2026-10-01T00:00:00Z",
    role: "editor",
    no_download: false,
    editors_can_share: false,
    starred: false,
    ...over,
  };
}

function props(over: Partial<ListingProps> = {}): ListingProps {
  return {
    items: [node("d1", "Docs", { kind: "dir", mime_type: undefined }), node("n1", "plan.txt")],
    view: "list",
    selected: new Set(),
    focusID: null,
    sortKey: "name",
    sortDir: "asc",
    renameID: null,
    renameValue: "",
    renameError: null,
    label: "Files",
    onRowClick: vi.fn(),
    onRowDoubleClick: vi.fn(),
    onSelectAll: vi.fn(),
    onSort: vi.fn(),
    onRenameChange: vi.fn(),
    onRename: vi.fn(),
    onKeyDown: vi.fn(),
    onFocusItem: vi.fn(),
    onRowContext: vi.fn(),
    ...over,
  };
}

const rowOf = (id: string) => document.querySelector(`[data-id="${id}"]`) as HTMLElement;

// expectShown fails when el or any ancestor up to the row hides it: inline opacity 0, hidden, display none or aria-hidden.
function expectShown(el: HTMLElement, row: HTMLElement) {
  for (let x: HTMLElement | null = el; x; x = x.parentElement) {
    expect(x.style.opacity, `${x.tagName} ${x.className}`).not.toBe("0");
    expect(x.hasAttribute("hidden")).toBe(false);
    expect(x.style.display).not.toBe("none");
    expect(x.style.visibility).not.toBe("hidden");
    if (x === row) break;
    // The icon itself is decorative (Icon sets aria-hidden on its own box); only the boxes above it must not hide it.
    if (x !== el) expect(x.getAttribute("aria-hidden")).not.toBe("true");
  }
}

describe("an idle mouse row keeps its type icon visible", () => {
  it("list view: the icon's boxes up to the row are not hidden; only the circle is idle", () => {
    render(<Listing {...props()} />);
    for (const id of ["d1", "n1"]) {
      const row = rowOf(id);
      const mark = row.querySelector("button.row-mark") as HTMLElement;
      expect(mark.getAttribute("data-idle")).toBe("true");
      const icon = row.querySelector(".row-icon") as HTMLElement;
      expect(icon.querySelector("svg")).not.toBeNull();
      expectShown(icon, row);
      expect(mark.querySelector(".empty-circle")).not.toBeNull();
    }
  });

  it("grid view: the tile's type icon and its boxes are not hidden; the mark holds only the circle", () => {
    render(<Listing {...props({ view: "grid" })} />);
    for (const id of ["d1", "n1"]) {
      const tile = rowOf(id);
      const mark = tile.querySelector("button.row-mark") as HTMLElement;
      expect(mark.getAttribute("data-idle")).toBe("true");
      expect(mark.querySelector("svg")).toBeNull();
      const preview = mark.parentElement as HTMLElement;
      // The type icon is the .icon box, or a folder's bare svg.
      const icon = preview.querySelector(".icon, svg") as HTMLElement;
      expect(icon).not.toBeNull();
      expectShown(icon, tile);
      expect(mark.querySelector(".empty-circle")).not.toBeNull();
    }
  });
});
