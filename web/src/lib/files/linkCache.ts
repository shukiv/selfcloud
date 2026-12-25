// SPDX-License-Identifier: AGPL-3.0-or-later

import { isFresh } from "./media";
import { onUserReset } from "../store";

// A cached link: the answer with its life, and `at`, performance.now() when it first arrived. The player's own isFresh
// math reads `at`, so a cache hit keeps the original value and never stamps it again.
export interface CachedLink {
  url: string;
  ttl: number;
  at: number;
}

// MAX_LINKS is how many links the cache keeps; the oldest entry leaves first.
export const MAX_LINKS = 200;

// linkKey names one link: the node, its version (etag, or sha256) and how it is shown. A node with no version has no key,
// so its link is never reused.
export function linkKey(node: { id: string; etag?: string; sha256?: string }, disposition: string): string | null {
  const version = node.etag ?? node.sha256;
  return version ? `${node.id}\u0000${version}\u0000${disposition}` : null;
}

// LinkCache reuses a link while it is fresh (isFresh: half its life), so a replay, Previous or a reopened file keeps the
// address the browser already holds and revalidates it with If-None-Match instead of loading it again. Asks for the same
// key in flight share one request. It holds one person's links: clear() runs when the session changes.
export class LinkCache {
  private links = new Map<string, CachedLink>();
  private pending = new Map<string, Promise<CachedLink | null>>();
  private epoch = 0;

  constructor(private max = MAX_LINKS) {}

  // get gives the cached link while it is fresh, and otherwise asks for one with `ask` (null when the address is unsafe).
  get(
    key: string,
    ask: () => Promise<{ url: string; ttl: number } | null>,
    now: () => number = () => performance.now(),
  ): Promise<CachedLink | null> {
    const hit = this.links.get(key);
    if (hit && isFresh(hit.at, hit.ttl, now())) return Promise.resolve(hit);
    const shared = this.pending.get(key);
    if (shared) return shared;
    const epoch = this.epoch;
    const run = ask()
      .then((got) => {
        if (got === null) return null;
        const link = { url: got.url, ttl: got.ttl, at: now() };
        if (epoch === this.epoch) this.put(key, link);
        return link;
      })
      .finally(() => {
        if (this.pending.get(key) === run) this.pending.delete(key);
      });
    this.pending.set(key, run);
    return run;
  }

  // forget drops one key, so the next get asks again (a renewal after a failure).
  forget(key: string): void {
    this.links.delete(key);
  }

  clear(): void {
    this.epoch++;
    this.links.clear();
    this.pending.clear();
  }

  get size(): number {
    return this.links.size;
  }

  private put(key: string, link: CachedLink): void {
    this.links.delete(key);
    this.links.set(key, link);
    while (this.links.size > this.max) this.links.delete(this.links.keys().next().value as string);
  }
}

export const linkCache = new LinkCache();
onUserReset(() => linkCache.clear());
