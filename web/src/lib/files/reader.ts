// SPDX-License-Identifier: AGPL-3.0-or-later

import { writable } from "../store";
import { kindOf } from "./kind";
import { plainClick, safeFrom } from "./editor";
import type { Node } from "./types";

export const READER_FEATURE = "ebook_reader";
export const readerOn = writable(false);
export const readerOrigin = writable("");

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
