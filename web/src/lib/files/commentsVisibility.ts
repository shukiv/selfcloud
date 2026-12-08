// SPDX-License-Identifier: AGPL-3.0-or-later

import type { Node } from "./types";

// Keep the preview and Details panel on the same rule for nodes that can show the comments tabs.
export function commentsVisibleForNode(node: Pick<Node, "kind">): boolean {
  return node.kind !== "shortcut";
}
