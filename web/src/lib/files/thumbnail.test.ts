// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Limiter } from './limiter';
import {
  DEFAULT_WAIT,
  MAX_BUSY_WAITS,
  MAX_WAIT,
  MAX_WAITS,
  MIN_WAIT,
  stepFor,
  thumbnailPath,
  watchThumbnail,
  waitMs,
  type ThumbDeps,
} from './thumbnail';

// answer makes the Response the server would send; an opaque redirect has no status, as a browser gives it.
function answer(status: number, headers: Record<string, string> = {}): Response {
  return new Response(status === 200 ? new Uint8Array([0xff, 0xd8, 0xff]) : null, { status, headers });
}
function opaque(): Response {
  return { status: 0, type: 'opaqueredirect', headers: new Headers() } as unknown as Response;
}

function deps(fetchImpl: ThumbDeps['fetch'], keyOf: () => string = () => 'person-1\ncsrf-1') {
  const createURL = vi.fn(() => 'blob:thumb-1');
  const revokeURL = vi.fn();
  const signingOut = vi.fn<() => boolean>(() => false);
  const forget = vi.fn();
  const track = vi.fn<(c: AbortController) => () => void>(() => forget);
  const d: ThumbDeps = {
    fetch: fetchImpl,
    schedule: (fn, ms) => setTimeout(fn, ms),
    cancel: (h) => clearTimeout(h as ReturnType<typeof setTimeout>),
    createURL,
    revokeURL,
    limiter: new Limiter(4),
    sessionKey: keyOf,
    signingOut,
    track,
  };
  return { d, createURL, revokeURL, signingOut, track, forget };
}

// settle lets the promise chains of a request run to their next wait. The limiter takes its slot a few steps after a
// request starts, so a count of slots is read only after these.
async function settle() {
  await vi.advanceTimersByTimeAsync(0);
  for (let i = 0; i < 50; i++) await Promise.resolve();
}

function sink() {
  return {
    image: vi.fn<(src: string) => void>(),
    none: vi.fn<() => void>(),
    redirect: vi.fn<(src: string, done: () => void) => void>(),
  };
}

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
});

describe('thumbnailPath', () => {
  it('names the version only when there is one, encoded', () => {
    expect(thumbnailPath('nod_1')).toBe('/api/v1/nodes/nod_1/thumbnail?size=256');
    expect(thumbnailPath('nod_1', 256, '')).toBe('/api/v1/nodes/nod_1/thumbnail?size=256');
    expect(thumbnailPath('nod_1', 1024, 'ab12')).toBe('/api/v1/nodes/nod_1/thumbnail?size=1024&v=ab12');
    expect(thumbnailPath('nod_1', 256, 'a&b=c')).toBe('/api/v1/nodes/nod_1/thumbnail?size=256&v=a%26b%3Dc');
  });
});

describe('waitMs', () => {
  it('reads Retry-After as seconds and keeps the wait between the minimum and the maximum', () => {
    expect(waitMs('5')).toBe(5000);
    expect(waitMs('0')).toBe(DEFAULT_WAIT);
    expect(waitMs(null)).toBe(DEFAULT_WAIT);
    expect(waitMs('Wed, 21 Oct 2026 07:28:00 GMT')).toBe(DEFAULT_WAIT);
    expect(waitMs('0.1')).toBe(MIN_WAIT);
    expect(waitMs('3600')).toBe(MAX_WAIT);
  });
});

describe('stepFor', () => {
  it('reads each answer as one step', () => {
    expect(stepFor({ status: 200 })).toEqual({ kind: 'image' });
    expect(stepFor({ status: 0, type: 'opaqueredirect' })).toEqual({ kind: 'redirect' });
    expect(stepFor({ status: 202, retryAfter: '2' })).toEqual({ kind: 'wait', ms: 2000, busy: false });
    expect(stepFor({ status: 429, retryAfter: '5' })).toEqual({ kind: 'wait', ms: 5000, busy: true });
    expect(stepFor({ status: 404 })).toEqual({ kind: 'none' });
    expect(stepFor({ status: 500 })).toEqual({ kind: 'none' });
    expect(stepFor({ status: 413 })).toEqual({ kind: 'none' });
  });

  it('builds the thumbnail address at the default size', () => {
    expect(thumbnailPath('nod_1')).toBe('/api/v1/nodes/nod_1/thumbnail?size=256');
    expect(thumbnailPath('nod_1', 1024)).toBe('/api/v1/nodes/nod_1/thumbnail?size=1024');
  });

  it('keeps an id with / and ? as one path segment', () => {
    expect(thumbnailPath('nod/a?b')).toBe('/api/v1/nodes/nod%2Fa%3Fb/thumbnail?size=256');
  });
});

describe('watchThumbnail', () => {
  it('keeps the icon while the server answers 202, then shows the image', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>().mockResolvedValueOnce(answer(202, { 'Retry-After': '2' })).mockResolvedValueOnce(answer(200));
    const { d, createURL } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1999);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(fetchImpl).toHaveBeenCalledTimes(2);
    expect(createURL).toHaveBeenCalledTimes(1);
    expect(s.image).toHaveBeenCalledWith('blob:thumb-1');
    expect(s.none).not.toHaveBeenCalled();
  });

  it('asks with the same credential rules as the page and never follows a redirect itself', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>().mockResolvedValue(answer(404));
    const { d } = deps(fetchImpl);
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', sink(), d);
    await vi.advanceTimersByTimeAsync(0);
    const init = fetchImpl.mock.calls[0][1] as RequestInit;
    expect(init.credentials).toBe('same-origin');
    expect(init.redirect).toBe('manual');
  });

  it('stops asking after the cap, and says so once', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(202, { 'Retry-After': '1' }));
    const { d } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    // One ask, then one for each of the MAX_WAITS waits.
    expect(fetchImpl).toHaveBeenCalledTimes(MAX_WAITS + 1);
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(fetchImpl).toHaveBeenCalledTimes(MAX_WAITS + 1);
  });

  it('keeps asking through 25 busy answers and then shows the image', async () => {
    let n = 0;
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => (++n <= 25 ? answer(429, { 'Retry-After': '1' }) : answer(200)));
    const { d } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(fetchImpl).toHaveBeenCalledTimes(26);
    expect(s.image).toHaveBeenCalledTimes(1);
    expect(s.none).not.toHaveBeenCalled();
  });

  it('gives up after MAX_BUSY_WAITS busy answers, shows the icon and asks no more', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(429, { 'Retry-After': '1' }));
    const { d } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(2 * 60 * 60_000);
    // 61 answers of 429: the first ask, then one per allowed wait.
    expect(fetchImpl).toHaveBeenCalledTimes(MAX_BUSY_WAITS + 1);
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(2 * 60 * 60_000);
    expect(fetchImpl).toHaveBeenCalledTimes(MAX_BUSY_WAITS + 1);
  });

  it('counts 202 and 429 waits apart: 21 answers of 202 still end in the icon', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(202, { 'Retry-After': '1' }));
    const { d } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(fetchImpl).toHaveBeenCalledTimes(21);
    expect(s.none).toHaveBeenCalledTimes(1);
  });

  it('caps each wait, so a large Retry-After does not hold a tile for an hour', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(429, { 'Retry-After': '3600' }));
    const { d } = deps(fetchImpl);
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', sink(), d);
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(MAX_WAIT - 1);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(fetchImpl).toHaveBeenCalledTimes(2);
  });

  it('shows the icon at once for a 404, and asks no more', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(404));
    const { d } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(s.none).toHaveBeenCalledTimes(1);
  });

  it('shows the icon when the request fails on the network', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => {
      throw new TypeError('network');
    });
    const { d } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it('hands the browser the thumbnail address when the content origin serves it', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => opaque());
    const { d, createURL } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(s.redirect).toHaveBeenCalledWith('/api/v1/nodes/nod_1/thumbnail?size=256', expect.any(Function));
    expect(s.image).not.toHaveBeenCalled();
    expect(createURL).not.toHaveBeenCalled();
  });

  it('counts the browser load of a redirected image against the cap, until the browser says it is done', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => opaque());
    const { d } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await settle();
    expect(d.limiter.running).toBe(1);
    const done = s.redirect.mock.calls[0][1];
    done();
    await settle();
    expect(d.limiter.running).toBe(0);
  });

  it('frees the slot of a redirected image when the watch stops', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => opaque());
    const { d } = deps(fetchImpl);
    const stop = watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', sink(), d);
    await settle();
    expect(d.limiter.running).toBe(1);
    stop();
    await settle();
    expect(d.limiter.running).toBe(0);
  });

  it('shows the icon, quietly, when the body cannot be read: aborted or failing midway', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => {
      const res = answer(200);
      res.blob = () => Promise.reject(new TypeError('body stream failed'));
      return res;
    });
    const { d, createURL } = deps(fetchImpl);
    const s = sink();
    const errors = vi.spyOn(console, 'error');
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    expect(createURL).not.toHaveBeenCalled();
    expect(errors).not.toHaveBeenCalled();
    errors.mockRestore();
  });

  it('stops at once: no ask after the stop, the wait is cancelled, and no timer is left', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(202, { 'Retry-After': '5' }));
    const { d } = deps(fetchImpl);
    const s = sink();
    const stop = watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    stop();
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    expect(s.none).not.toHaveBeenCalled();
  });

  it('sends no ask that was scheduled before the session ended, and keeps the icon', async () => {
    let key = 'person-1\ncsrf-1';
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(200));
    const { d } = deps(fetchImpl, () => key);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    // The sign-out lands while the ask is still scheduled: it must not go out under the session that ended.
    key = '';
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchImpl).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchImpl).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
  });

  it('sends no fetch whose limiter slot freed only after the session ended', async () => {
    let key = 'person-1\ncsrf-1';
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(200));
    const { d } = deps(fetchImpl, () => key);
    const s = sink();
    // Four requests hold every slot, so the watch's fetch waits in the limiter for one to free.
    const releases: Array<() => void> = [];
    for (let i = 0; i < 4; i++) void d.limiter.run(() => new Promise<void>((resolve) => releases.push(resolve)));
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchImpl).not.toHaveBeenCalled();
    // The sign-out lands while the fetch is still waiting; the slot frees only afterwards.
    key = '';
    for (const release of releases) release();
    await settle();
    expect(fetchImpl).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    expect(d.limiter.running).toBe(0);
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchImpl).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
  });

  it('sends no ask while a sign-out is on its way, though the key has not changed yet', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(200));
    const { d, signingOut, track } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    // The sign-out starts while the ask is still scheduled: the session is cleared only once the logout answers.
    signingOut.mockReturnValue(true);
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchImpl).not.toHaveBeenCalled();
    expect(track).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchImpl).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
  });

  it('sends no fetch whose limiter slot freed only after a sign-out started', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(200));
    const { d, signingOut } = deps(fetchImpl);
    const s = sink();
    // Four requests hold every slot, so the watch's fetch waits in the limiter for one to free.
    const releases: Array<() => void> = [];
    for (let i = 0; i < 4; i++) void d.limiter.run(() => new Promise<void>((resolve) => releases.push(resolve)));
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchImpl).not.toHaveBeenCalled();
    // The sign-out starts while the fetch is still waiting; the slot frees only afterwards.
    signingOut.mockReturnValue(true);
    for (const release of releases) release();
    await settle();
    expect(fetchImpl).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    expect(d.limiter.running).toBe(0);
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchImpl).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
  });

  it('asks no second time when a sign-out starts during the wait after a 202', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>().mockResolvedValueOnce(answer(202, { 'Retry-After': '2' })).mockResolvedValueOnce(answer(200));
    const { d, signingOut } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    signingOut.mockReturnValue(true);
    await vi.advanceTimersByTimeAsync(2000);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(s.none).toHaveBeenCalledTimes(1);
  });

  it('records a fetch on its way with track, and forgets it once it is answered', async () => {
    let finishFetch: (r: Response) => void = () => undefined;
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(() => new Promise<Response>((resolve) => (finishFetch = resolve)));
    const { d, track, forget } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(track).toHaveBeenCalledTimes(1);
    const ctl = track.mock.calls[0][0];
    const init = fetchImpl.mock.calls[0][1] as RequestInit;
    expect(init.signal).toBe(ctl.signal);
    expect(forget).not.toHaveBeenCalled();
    finishFetch(answer(200));
    await vi.advanceTimersByTimeAsync(0);
    expect(forget).toHaveBeenCalledTimes(1);
    expect(s.image).toHaveBeenCalledWith('blob:thumb-1');
  });

  it('forgets a fetch that fails on the network', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => {
      throw new TypeError('network');
    });
    const { d, track, forget } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(track).toHaveBeenCalledTimes(1);
    expect(forget).toHaveBeenCalledTimes(1);
    expect(s.none).toHaveBeenCalledTimes(1);
  });

  it('forgets a fetch on its way when the watch stops, and forgets it only once', async () => {
    let finishFetch: (r: Response) => void = () => undefined;
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(() => new Promise<Response>((resolve) => (finishFetch = resolve)));
    const { d, forget } = deps(fetchImpl);
    const s = sink();
    const stop = watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(forget).not.toHaveBeenCalled();
    stop();
    expect(forget).toHaveBeenCalledTimes(1);
    finishFetch(answer(200));
    await vi.advanceTimersByTimeAsync(0);
    expect(forget).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
  });

  it('ends quietly when a sign-out aborts the fetch on its way: the icon, no retry, nothing logged', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(
      (_input, init) =>
        new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener('abort', () => reject(new DOMException('The operation was aborted.', 'AbortError')));
        }),
    );
    const { d, signingOut, track, forget } = deps(fetchImpl);
    const s = sink();
    const errors = vi.spyOn(console, 'error');
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(track).toHaveBeenCalledTimes(1);
    // beginSignOut: the sign-out is under way, and every request recorded on its way is aborted.
    signingOut.mockReturnValue(true);
    track.mock.calls[0][0].abort();
    await settle();
    expect(forget).toHaveBeenCalledTimes(1);
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    expect(errors).not.toHaveBeenCalled();
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(s.none).toHaveBeenCalledTimes(1);
    errors.mockRestore();
  });

  it('hands the browser no address when a sign-out is on its way at the redirect step', async () => {
    let finishFetch: (r: Response) => void = () => undefined;
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(() => new Promise<Response>((resolve) => (finishFetch = resolve)));
    const { d, signingOut } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    signingOut.mockReturnValue(true);
    finishFetch(opaque());
    await settle();
    expect(s.redirect).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    expect(d.limiter.running).toBe(0);
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(s.redirect).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
  });

  it('hands the browser no address whose redirect slot freed only after a sign-out started', async () => {
    let finishFetch: (r: Response) => void = () => undefined;
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(() => new Promise<Response>((resolve) => (finishFetch = resolve)));
    const { d, signingOut } = deps(fetchImpl);
    const s = sink();
    watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    // The fetch holds one slot; three more requests take the rest, and a fourth waits, so the redirect waits too.
    const releases: Array<() => void> = [];
    for (let i = 0; i < 4; i++) void d.limiter.run(() => new Promise<void>((resolve) => releases.push(resolve)));
    finishFetch(opaque());
    await settle();
    expect(s.redirect).not.toHaveBeenCalled();
    // The sign-out starts while the redirect is still waiting for its slot.
    signingOut.mockReturnValue(true);
    for (const release of releases) release();
    await settle();
    expect(s.redirect).not.toHaveBeenCalled();
    expect(s.none).toHaveBeenCalledTimes(1);
    expect(s.image).not.toHaveBeenCalled();
    expect(d.limiter.running).toBe(0);
    expect(vi.getTimerCount()).toBe(0);
  });

  it('drops an answer that arrives after the stop, and makes no image address for it', async () => {
    let finish: (r: Response) => void = () => undefined;
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(() => new Promise<Response>((resolve) => (finish = resolve)));
    const { d, createURL, revokeURL } = deps(fetchImpl);
    const s = sink();
    const stop = watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    stop();
    finish(answer(200));
    await vi.advanceTimersByTimeAsync(0);
    expect(createURL).not.toHaveBeenCalled();
    expect(revokeURL).not.toHaveBeenCalled();
    expect(s.image).not.toHaveBeenCalled();
  });

  it('revokes its image address when it stops', async () => {
    const fetchImpl = vi.fn<ThumbDeps['fetch']>(async () => answer(200));
    const { d, revokeURL } = deps(fetchImpl);
    const s = sink();
    const stop = watchThumbnail('/api/v1/nodes/nod_1/thumbnail?size=256', s, d);
    await vi.advanceTimersByTimeAsync(0);
    expect(s.image).toHaveBeenCalledWith('blob:thumb-1');
    stop();
    expect(revokeURL).toHaveBeenCalledWith('blob:thumb-1');
    stop();
    expect(revokeURL).toHaveBeenCalledTimes(1);
  });
});
