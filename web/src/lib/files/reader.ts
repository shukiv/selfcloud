// SPDX-License-Identifier: AGPL-3.0-or-later

import { sessionFetch } from "../offline/sessionFetch";
import { copies } from "../offline/lifecycle";
import { get, writable } from "../store";
import { ApiError, api } from "../api";
import { seg } from "../http/seg";
import { currentCsrf, session } from "../session";
import { frameSession } from "../frame";
import { contentPath } from "./api";
import { pageQuery } from "../storage/logic";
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

export type AnnotationColor = "yellow" | "green" | "blue" | "pink";
export interface Annotation {
  id: string;
  locator: string;
  color: AnnotationColor;
  quote: string;
  note: string;
  created_at: string;
  updated_at: string;
}

const annotationId = /^ann_[0-9a-hjkmnp-tv-z]{26}$/;
const annotationColors: readonly AnnotationColor[] = ["yellow", "green", "blue", "pink"];
export const annotationText = (value: unknown, max: number, allowNewlines: boolean): value is string =>
  typeof value === "string" && value.length <= max && !(allowNewlines
    ? /[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f]/u.test(value)
    : /[\u0000-\u001f\u007f-\u009f]/u.test(value));
const annotationTime = (value: unknown): value is string => typeof value === "string" && value.length <= 64 &&
  /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/u.test(value) && !Number.isNaN(Date.parse(value));

function validAnnotation(value: unknown): value is Annotation {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const row = value as Record<string, unknown>;
  return typeof row.id === "string" && annotationId.test(row.id) &&
    annotationText(row.locator, 1024, false) && row.locator.length > 0 &&
    annotationColors.includes(row.color as AnnotationColor) && annotationText(row.quote, 1000, true) &&
    row.quote.length > 0 && annotationText(row.note, 4000, true) &&
    annotationTime(row.created_at) && annotationTime(row.updated_at);
}

const ANNOTATION_PAGE = 500;
const ANNOTATION_MAX_PAGES = 10;

// listAnnotations follows the server's pages (at most 10) and drops malformed rows so one damaged record cannot break the reader.
export async function listAnnotations(nod: string): Promise<Annotation[]> {
  const out: Annotation[] = [];
  let cursor = "";
  for (let page = 0; page < ANNOTATION_MAX_PAGES; page++) {
    const result = await api<unknown>("GET", `/api/v1/nodes/${seg(nod)}/annotations${pageQuery({ limit: ANNOTATION_PAGE, cursor })}`);
    const body = typeof result === "object" && result !== null && !Array.isArray(result)
      ? result as Record<string, unknown> : {};
    if (Array.isArray(body.annotations)) out.push(...body.annotations.filter(validAnnotation));
    const next = body.next_cursor;
    if (typeof next !== "string" || next === "" || next.length >= 2048) break;
    cursor = next;
  }
  return out;
}

// createAnnotation creates a bounded highlight and optional note.
export async function createAnnotation(nod: string, input: Pick<Annotation, "locator" | "color" | "quote" | "note">): Promise<Annotation> {
  const result = await api<unknown>("POST", `/api/v1/nodes/${seg(nod)}/annotations`, { body: input });
  if (!validAnnotation(result)) throw new Error("Invalid annotation response");
  return result;
}

// updateAnnotation changes a highlight's colour or note.
export async function updateAnnotation(nod: string, ann: string, input: { color?: AnnotationColor; note?: string }): Promise<Annotation> {
  const result = await api<unknown>("PATCH", `/api/v1/nodes/${seg(nod)}/annotations/${seg(ann)}`, { body: input });
  if (!validAnnotation(result)) throw new Error("Invalid annotation response");
  return result;
}

// deleteAnnotation removes one highlight.
export async function deleteAnnotation(nod: string, ann: string): Promise<void> {
  await api("DELETE", `/api/v1/nodes/${seg(nod)}/annotations/${seg(ann)}`);
}

// readingPosition returns a bounded locator and fraction, or the empty starting position when the answer is malformed.
export async function readingPosition(nod: string): Promise<ReadingPosition> {
  const result = await api<unknown>("GET", `/api/v1/nodes/${seg(nod)}/reading-position`);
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
    const response = await sessionFetch(`/api/v1/nodes/${seg(nod)}/reading-position`, {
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
  const response = await sessionFetch(contentPath(nod), { credentials: "same-origin", cache: "no-store" });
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
  return `/read/${seg(nod)}${q.size ? `?${q.toString()}` : ""}`;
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

// readerFrameURL is the address of the sandboxed reader page. While the app runs in a frame session it names the
// account (?frame=<acc>, as the sign-in page does, decision 197) so the page's frame-ancestors lists that account's
// hosts: the content origin never gets the session cookie. Naming the account is safe: it only adds that account's own
// allowed hosts as ancestors, and the reader frame accepts messages only from the public origin.
export function readerFrameURL(origin: string, frameAccount: string | null): string {
  return origin + "/reader/frame.html" + (frameAccount ? "?frame=" + seg(frameAccount) : "");
}

// currentReaderFrameURL is readerFrameURL for the signed-in person: the account is named only in a frame session.
export function currentReaderFrameURL(origin: string): string {
  return readerFrameURL(origin, frameSession() ? get(session)?.account?.id ?? null : null);
}

export function openReaderTab(
  nod: string,
  here: string,
  coarse: boolean,
  goTo: (to: string) => void,
  open: (url: string, target: string, features: string) => unknown = (u, t, f) => window.open(u, t, f),
): void {
  if (coarse || (!navigator.onLine && get(copies).get(nod)?.complete)) {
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
