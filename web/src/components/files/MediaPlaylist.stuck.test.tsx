// SPDX-License-Identifier: AGPL-3.0-or-later

// The file on screen always ends in a state (decision 271): playing, a notice, or an error with Retry. Never an endless
// "Loading the preview…". Each way a link answer could be dropped or never applied is tried here: the session ends while
// the answer is on its way, the file on screen changes and changes back, and the share check that a refused link asks
// for never answers.

import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/apiError";
import { loadMedia } from "../../lib/media/i18n";
import { Pager } from "../../lib/files/pager";
import { session, type Session } from "../../lib/session";
import type { Node } from "../../lib/files/types";
import MediaPlaylist, { LOADING_GUARD_MS, SKIP_MS } from "./MediaPlaylist";

function file(name: string): Node {
  return {
    id: name,
    folder_id: "f",
    parent_id: "d",
    name,
    kind: "file",
    mime_type: "video/webm",
    size: 1,
    created_at: "",
    updated_at: "",
  } as unknown as Node;
}

type Link = { url: string };

// deferred is a link answer the test sends when it chooses.
function deferred() {
  let resolve: (v: Link) => void = () => {};
  let reject: (e: unknown) => void = () => {};
  const promise = new Promise<Link>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
}

const who = (id: string): Session => ({ user: { id, email: `${id}@x.test` }, account: null, csrf: `c-${id}`, publicLinks: false }) as unknown as Session;
const playing = (container: HTMLElement) => container.querySelector("video, audio")?.getAttribute("src") ?? null;
const loading = () => screen.queryByText("Loading the preview…");
const pager = (files: Node[]) => new Pager(files, null, async () => ({ items: [] }));

describe("the file on screen never stays loading", () => {
  beforeAll(async () => {
    await loadMedia("en");
  });
  afterEach(() => {
    vi.useRealTimers();
    act(() => session.set(null));
  });

  describe("the session ends", () => {
    it("a link answer that arrives after the session has ended shows the stopped playlist, not loading", async () => {
      const files = [file("a.webm"), file("b.webm")];
      const a = deferred();
      render(<MediaPlaylist start={files[0]} folder={pager(files)} fetchLink={vi.fn(() => a.promise)} />);
      await flush();
      expect(loading()).not.toBeNull();
      act(() => session.set(who("someone-else")));
      await act(async () => {
        a.resolve({ url: "https://content.example/a" });
      });
      await flush();
      expect(loading()).toBeNull();
      expect(screen.getByText("The playlist stopped because the sign-in changed.")).toBeTruthy();
    });

    it("a file reached after the session has ended shows the stopped playlist, not loading", async () => {
      const files = [file("a.webm"), file("b.webm")];
      const fetchLink = vi.fn(async (n: Node) => ({ url: `https://content.example/${n.id}` }));
      const { container } = render(<MediaPlaylist start={files[0]} folder={pager(files)} fetchLink={fetchLink} />);
      await flush();
      expect(playing(container)).toBe("https://content.example/a.webm");
      act(() => session.set(who("someone-else")));
      fireEvent.click(screen.getByRole("button", { name: "b.webm" }));
      await flush();
      expect(loading()).toBeNull();
      expect(fetchLink).toHaveBeenCalledTimes(1);
      expect(screen.getByText("The playlist stopped because the sign-in changed.")).toBeTruthy();
    });
  });

  describe("the file on screen changes and changes back", () => {
    it("leaving a file and coming back plays it from the new answer; the answers of the first visit and the other file are ignored", async () => {
      const files = [file("a.webm"), file("b.webm")];
      const answers: Record<string, ReturnType<typeof deferred>[]> = { "a.webm": [], "b.webm": [] };
      const fetchLink = vi.fn((n: Node) => {
        const d = deferred();
        answers[n.id].push(d);
        return d.promise;
      });
      const { container } = render(<MediaPlaylist start={files[0]} folder={pager(files)} fetchLink={fetchLink} />);
      await flush();
      fireEvent.click(screen.getByRole("button", { name: "b.webm" }));
      await flush();
      fireEvent.click(screen.getByRole("button", { name: "a.webm" }));
      await flush();
      expect(answers["a.webm"]).toHaveLength(2);
      await act(async () => {
        answers["a.webm"][0].resolve({ url: "https://content.example/a-first" });
      });
      await flush();
      expect(loading()).not.toBeNull();
      await act(async () => {
        answers["a.webm"][1].resolve({ url: "https://content.example/a-second" });
        answers["b.webm"][0].resolve({ url: "https://content.example/b" });
      });
      await flush();
      expect(loading()).toBeNull();
      expect(playing(container)).toBe("https://content.example/a-second");
    });

    it("the same file started again takes its new answer, whichever answer arrives first", async () => {
      const files = [file("a.webm"), file("b.webm")];
      const answers: ReturnType<typeof deferred>[] = [];
      const fetchLink = vi.fn(() => {
        const d = deferred();
        answers.push(d);
        return d.promise;
      });
      const { container } = render(<MediaPlaylist start={files[0]} folder={pager(files)} fetchLink={fetchLink} />);
      await flush();
      // Picking the file on screen starts it again: a new request, under a new epoch.
      fireEvent.click(screen.getByRole("button", { name: "a.webm" }));
      await flush();
      expect(answers).toHaveLength(2);
      await act(async () => {
        answers[1].resolve({ url: "https://content.example/second" });
      });
      await act(async () => {
        answers[0].resolve({ url: "https://content.example/first" });
      });
      await flush();
      expect(loading()).toBeNull();
      expect(playing(container)).toBe("https://content.example/second");
    });
  });

  describe("no request is on its way", () => {
    it("a share check that fails does not leave the file loading", async () => {
      const files = [file("a.webm"), file("b.webm")];
      const fetchLink = vi.fn(async () => {
        throw new ApiError(404, "not_found", {}, 0);
      });
      const onLost = vi.fn(async () => {
        throw new Error("check failed");
      });
      render(<MediaPlaylist start={files[0]} folder={pager(files)} fetchLink={fetchLink} onLost={onLost} />);
      await flush();
      await flush();
      expect(onLost).toHaveBeenCalled();
      expect(loading()).toBeNull();
      expect(screen.getAllByText("This file can't play. Skipping it.").length).toBeGreaterThan(0);
    });

    it("a file left loading with no request on its way asks for its link once more after the guard's wait, and plays", async () => {
      vi.useFakeTimers();
      const files = [file("a.webm"), file("b.webm")];
      let calls = 0;
      const fetchLink = vi.fn(async (n: Node) => {
        calls++;
        if (calls === 1) throw new ApiError(404, "not_found", {}, 0);
        return { url: `https://content.example/${n.id}` };
      });
      // The share check never answers: the file has no request on its way, and nothing applies.
      const onLost = vi.fn(() => new Promise<boolean>(() => {}));
      const { container } = render(<MediaPlaylist start={files[0]} folder={pager(files)} fetchLink={fetchLink} onLost={onLost} />);
      await flush();
      expect(loading()).not.toBeNull();
      await act(async () => {
        vi.advanceTimersByTime(LOADING_GUARD_MS - 1);
      });
      expect(fetchLink).toHaveBeenCalledTimes(1);
      await act(async () => {
        vi.advanceTimersByTime(1);
      });
      await flush();
      expect(fetchLink).toHaveBeenCalledTimes(2);
      expect(loading()).toBeNull();
      expect(playing(container)).toBe("https://content.example/a.webm");
    });

    it("a file whose second ask does not answer either ends in the error state with Retry", async () => {
      vi.useFakeTimers();
      const files = [file("a.webm"), file("b.webm")];
      let calls = 0;
      const fetchLink = vi.fn(async (n: Node) => {
        calls++;
        if (calls <= 2) throw new ApiError(404, "not_found", {}, 0);
        return { url: `https://content.example/${n.id}` };
      });
      const onLost = vi.fn(() => new Promise<boolean>(() => {}));
      const { container } = render(<MediaPlaylist start={files[0]} folder={pager(files)} fetchLink={fetchLink} onLost={onLost} />);
      await flush();
      await act(async () => {
        vi.advanceTimersByTime(LOADING_GUARD_MS);
      });
      await flush();
      expect(fetchLink).toHaveBeenCalledTimes(2);
      expect(loading()).not.toBeNull();
      await act(async () => {
        vi.advanceTimersByTime(LOADING_GUARD_MS);
      });
      await flush();
      expect(loading()).toBeNull();
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain("This file can't play. Skipping it.");
      // Retry starts the file again, before the skip moves on.
      fireEvent.click(screen.getByRole("button", { name: "Try again" }));
      await flush();
      expect(fetchLink).toHaveBeenCalledTimes(3);
      await act(async () => {
        vi.advanceTimersByTime(SKIP_MS);
      });
      expect(playing(container)).toBe("https://content.example/a.webm");
    });

    it("a slow link request is waited for: the guard asks for nothing while one is on its way", async () => {
      vi.useFakeTimers();
      const files = [file("a.webm")];
      const a = deferred();
      const fetchLink = vi.fn(() => a.promise);
      const { container } = render(<MediaPlaylist start={files[0]} folder={pager(files)} fetchLink={fetchLink} />);
      await flush();
      await act(async () => {
        vi.advanceTimersByTime(LOADING_GUARD_MS * 3);
      });
      expect(fetchLink).toHaveBeenCalledTimes(1);
      expect(loading()).not.toBeNull();
      await act(async () => {
        a.resolve({ url: "https://content.example/a" });
      });
      await flush();
      expect(playing(container)).toBe("https://content.example/a");
    });
  });
});
