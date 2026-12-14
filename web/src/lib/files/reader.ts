// SPDX-License-Identifier: AGPL-3.0-or-later

import { writable } from "../store";
import { ApiError, api } from "../api";
import { currentCsrf } from "../session";
import { contentPath } from "./api";
import { kindOf } from "./kind";
import { plainClick, safeFrom } from "./editor";
import type { Node } from "./types";

export const READER_FEATURE = "ebook_reader";
export const readerOn = writable(false);
export const readerOrigin = writable("");

export interface ReadingPosition {
  locator: string;
  fraction: number;
}

// readingPosition returns a bounded locator and fraction, or the empty starting position when the answer is malformed.
export async function readingPosition(nod: string): Promise<ReadingPosition> {
  const result = await api<unknown>("GET", `/api/v1/nodes/${encodeURIComponent(nod)}/reading-position`);
  const answer = typeof result === "object" && result !== null ? result as Record<string, unknown> : {};
  const locator = typeof answer.locator === "string" && answer.locator.length <= 1024 &&
    !/[\u0000-\u001f\u007f-\u009f]/u.test(answer.locator) ? answer.locator : "";
  const fraction = typeof answer.fraction === "number" && Number.isFinite(answer.fraction) &&
    answer.fraction >= 0 && answer.fraction <= 1 ? answer.fraction : 0;
  return { locator, fraction };
}

// saveReadingPosition writes the last reading place and identifies deleted or expired nodes.
export async function saveReadingPosition(nod: string, locator: string, fraction: number, keepalive: boolean): Promise<"saved" | "gone" | "failed"> {
  if (!locator || locator.length > 1024 || /[\u0000-\u001f\u007f-\u009f]/u.test(locator) ||
      !Number.isFinite(fraction) || fraction < 0 || fraction > 1) return "failed";
  const csrf = currentCsrf();
  try {
    const response = await fetch(`/api/v1/nodes/${encodeURIComponent(nod)}/reading-position`, {
      method: "PUT", credentials: "same-origin", keepalive, cache: "no-store",
      headers: { "Content-Type": "application/json", Accept: "application/json", ...(csrf ? { "X-CSRF-Token": csrf } : {}) },
      body: JSON.stringify({ locator, fraction }),
    });
    if (response.status === 404 || response.status === 410) return "gone";
    return response.ok ? "saved" : "failed";
  } catch { return "failed"; /* the next relocation can try again */ }
}

// bookBytes reads the ebook through its attachment content route and preserves the server's refusal code.
export async function bookBytes(nod: string): Promise<ArrayBuffer> {
  const response = await fetch(contentPath(nod), { credentials: "same-origin", cache: "no-store" });
  if (!response.ok) {
    let code = response.status === 404 ? "not_found" : "failed";
    try {
      const body = await response.json() as { error?: { code?: unknown } };
      if (typeof body.error?.code === "string") code = body.error.code;
    } catch { /* status provides the fallback code */ }
    throw new ApiError(response.status, code, {}, 0);
  }
  return response.arrayBuffer();
}

export function readerEntry(n: Node, featureOn: boolean): boolean {
  return featureOn && n.kind === "file" && kindOf(n) === "ebook";
}

export function readerPath(nod: string, from: string | null, tab = false): string {
  const q = new URLSearchParams();
  const back = safeFrom(from);
  if (back !== null) q.set("from", back);
  if (tab) q.set("tab", "1");
  return `/read/${encodeURIComponent(nod)}${q.size ? `?${q.toString()}` : ""}`;
}

export function safeReaderOrigin(value: unknown): string | null {
  if (typeof value !== "string") return null;
  try {
    const url = new URL(value);
    if ((url.protocol !== "http:" && url.protocol !== "https:") || url.username || url.password ||
      url.pathname !== "/" || url.search || url.hash || url.origin !== value.replace(/\/$/, "")) return null;
    return url.origin;
  } catch {
    return null;
  }
}

export function openReaderTab(
  nod: string,
  here: string,
  coarse: boolean,
  goTo: (to: string) => void,
  open: (url: string, target: string, features: string) => unknown = (u, t, f) => window.open(u, t, f),
): void {
  if (coarse) {
    goTo(readerPath(nod, here));
    return;
  }
  open(readerPath(nod, null, true), "_blank", "noopener");
}

export function readerLinkClick(
  e: Parameters<typeof plainClick>[0],
  n: Node,
  featureOn: boolean,
  here: string,
  goTo: (to: string) => void,
): void {
  if (!plainClick(e) || !readerEntry(n, featureOn)) return;
  e.preventDefault();
  openReaderTab(n.id, here, typeof window !== "undefined" && window.matchMedia?.("(pointer: coarse)").matches === true, goTo);
}
