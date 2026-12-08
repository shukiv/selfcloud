// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";
import { commentsVisibleForNode } from "./commentsVisibility";

describe("comments visibility for file details and previews", () => {
  it("shows comments for files and folders, and hides them for shortcuts", () => {
    expect(commentsVisibleForNode({ kind: "file" })).toBe(true);
    expect(commentsVisibleForNode({ kind: "dir" })).toBe(true);
    expect(commentsVisibleForNode({ kind: "shortcut" })).toBe(false);
  });
});
