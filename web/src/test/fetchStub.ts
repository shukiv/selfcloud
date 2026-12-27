// SPDX-License-Identifier: AGPL-3.0-or-later

import { vi } from "vitest";

// One request the page made: what it asked, where, with which bearer, headers and body. The page tests read these to show what
// reached the server, and that a secret never travelled in an address.
export interface Call {
  method: string;
  url: string;
  auth: string | null;
  body: unknown;
  // The content type the body was sent with, or null.
  contentType: string | null;
  // The request's headers as a plain object: empty when it sent none.
  headers: Record<string, string>;
  // The signal the request was sent with, if any: a cancelled dialog aborts it (fu4, decision 76).
  signal?: AbortSignal;
}

// An answer is a status and, optionally, a JSON body. An error answer uses the server's envelope.
export interface Answer {
  status: number;
  body?: unknown;
}

export function fail(status: number, code: string, details: Record<string, unknown> = {}): Answer {
  return { status, body: { error: { code, details } } };
}

// stubFetch replaces fetch for one test. The answer function sees each call and returns what the server would say.
export function stubFetch(answer: (c: Call) => Answer | Promise<Answer>) {
  const calls: Call[] = [];
  const fn = vi.fn(async (url: string, init: RequestInit = {}) => {
    const headers = (init.headers ?? {}) as Record<string, string>;
    // A body that is not text (a picture's bytes) is kept as it was sent.
    const body = typeof init.body === "string" ? (JSON.parse(init.body) as unknown) : (init.body ?? null);
    const call: Call = { method: init.method ?? "GET", url, auth: headers.Authorization ?? null, body, contentType: headers["Content-Type"] ?? null, headers, signal: init.signal ?? undefined };
    calls.push(call);
    // An abort rejects the request, as the browser does, even when the answer never comes.
    const aborted = new Promise<never>((_resolve, reject) => {
      init.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
    });
    const a = await Promise.race([answer(call), aborted]);
    return new Response(a.body === undefined ? null : JSON.stringify(a.body), {
      status: a.status,
      headers: { "Content-Type": "application/json" },
    });
  });
  vi.stubGlobal("fetch", fn);
  return { calls };
}
