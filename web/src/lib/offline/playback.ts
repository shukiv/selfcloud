// SPDX-License-Identifier: AGPL-3.0-or-later

import { get } from "../store";
import type { Node } from "../files/types";
import { available, copies, current, refresh } from "./lifecycle";

// Probe the worker before replacing a signed link. The worker checks the keys without loading the body.
export async function offlineURL(node: Pick<Node, "id" | "etag">) {
  const who = current();
  // Interim: Firefox is found by user agent until a feature probe replaces this check.
  if (!who || !get(available) || /Firefox|FxiOS/i.test(navigator.userAgent)) return null;
  const row = get(copies).get(node.id);
  if (!row?.complete || (navigator.onLine && (row.outOfDate || row.etag !== node.etag))) return null;
  const url = "/offline/" + node.id;
  try {
    const res = await fetch(url, { method: "HEAD", cache: "no-store" });
    if (current() !== who) return null;
    if (res.status === 200 && res.headers.get("ETag") === row.etag && res.headers.get("Content-Type") === row.mime) return url;
    await refresh(who);
    if (current() === who && !get(copies).has(node.id)) {
      copies.update(rows => new Map(rows).set(row.id, { ...row, missing: true, complete: false, chunks: 0 }));
    }
  } catch { /* Fall back to the normal read. */ }
  return null;
}

// offlineCopy reads a kept copy through the worker, or null when there is none or the read fails.
export async function offlineCopy(node: Pick<Node, "id" | "etag">) {
  const url = await offlineURL(node);
  return url ? await fetch(url, { cache: "no-store" }).catch(() => null) : null;
}
