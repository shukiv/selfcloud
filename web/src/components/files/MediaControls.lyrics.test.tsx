// SPDX-License-Identifier: AGPL-3.0-or-later

// The Lyrics button and panel of an audio file: it shows only for a signed-in person's audio file whose tags say it has
// lyrics; the panel asks only when it opens, drops a stale answer, shows the text as plain text, and says a 404 or a
// failure in its own words.

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/api";
import { loadMedia } from "../../lib/media/i18n";
import { resetTags, seedTags } from "../../lib/files/tags";
import type { LyricsGetter } from "../../lib/media/api";
import MediaControls from "./MediaControls";

function audio(): HTMLMediaElement {
  return document.createElement("audio");
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

beforeAll(async () => {
  await loadMedia("en");
});

beforeEach(() => {
  resetTags();
  vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.resolve());
  vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("the Lyrics button", () => {
  it("shows only with the prop, on audio, when the tags say the file has lyrics", () => {
    const get = vi.fn(async () => "");
    seedTags("nod_a", { has_lyrics: true });
    seedTags("nod_b", { title: "No lyrics" });
    seedTags("nod_c", { has_lyrics: false });
    const { rerender } = render(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_a" />);
    expect(screen.queryByRole("button", { name: "Lyrics" })).toBeNull();

    rerender(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_a" lyrics={get} />);
    expect(screen.getByRole("button", { name: "Lyrics" })).toBeTruthy();

    rerender(<MediaControls media={audio()} kind="video" stage={null} fileKey="nod_a" lyrics={get} />);
    expect(screen.queryByRole("button", { name: "Lyrics" })).toBeNull();

    rerender(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_b" lyrics={get} />);
    expect(screen.queryByRole("button", { name: "Lyrics" })).toBeNull();

    rerender(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_c" lyrics={get} />);
    expect(screen.queryByRole("button", { name: "Lyrics" })).toBeNull();
  });

  it("names itself and shows its tooltip when it takes the keyboard focus", async () => {
    const get = vi.fn(async () => "");
    seedTags("nod_a", { has_lyrics: true });
    render(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_a" lyrics={get} />);
    const button = screen.getByRole("button", { name: "Lyrics" });
    expect(button.getAttribute("aria-label")).toBe("Lyrics");
    expect(button.getAttribute("aria-expanded")).toBe("false");
    // A key press is what arms the tooltip on the focus that follows it.
    fireEvent.keyDown(document, { key: "Tab" });
    button.focus();
    expect(await screen.findByText("Lyrics")).toBeTruthy();
  });

  it("opens with Enter or Space, and Escape closes it", async () => {
    const get = vi.fn(async () => "words");
    seedTags("nod_a", { has_lyrics: true });
    const user = userEvent.setup();
    render(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_a" lyrics={get} />);
    const button = screen.getByRole("button", { name: "Lyrics" });

    button.focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(button.getAttribute("aria-expanded")).toBe("true"));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(button.getAttribute("aria-expanded")).toBe("false"));

    button.focus();
    await user.keyboard(" ");
    await waitFor(() => expect(button.getAttribute("aria-expanded")).toBe("true"));
  });
});

describe("the Lyrics panel", () => {
  it("asks once when it opens, again for another file, and drops a stale answer", async () => {
    seedTags("nod_a", { has_lyrics: true });
    seedTags("nod_b", { has_lyrics: true });
    const calls: Array<{ nod: string; signal: AbortSignal; d: ReturnType<typeof deferred<string>> }> = [];
    const get: LyricsGetter = (nod, signal) => {
      const d = deferred<string>();
      calls.push({ nod, signal: signal!, d });
      return d.promise;
    };
    const { rerender } = render(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_a" lyrics={get} />);
    fireEvent.click(screen.getByRole("button", { name: "Lyrics" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0]!.nod).toBe("nod_a");

    rerender(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_b" lyrics={get} />);
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[0]!.signal.aborted).toBe(true);
    expect(calls[1]!.nod).toBe("nod_b");

    act(() => calls[0]!.d.resolve("old words"));
    act(() => calls[1]!.d.resolve("new words"));
    expect(await screen.findByText("new words")).toBeTruthy();
    expect(screen.queryByText("old words")).toBeNull();
  });

  it("aborts the ask on its way when the panel closes", async () => {
    seedTags("nod_a", { has_lyrics: true });
    const calls: Array<{ signal: AbortSignal; d: ReturnType<typeof deferred<string>> }> = [];
    const get: LyricsGetter = (_nod, signal) => {
      const d = deferred<string>();
      calls.push({ signal: signal!, d });
      return d.promise;
    };
    render(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_a" lyrics={get} />);
    const button = screen.getByRole("button", { name: "Lyrics" });
    fireEvent.click(button);
    await waitFor(() => expect(calls).toHaveLength(1));
    fireEvent.click(button);
    await waitFor(() => expect(button.getAttribute("aria-expanded")).toBe("false"));
    expect(calls[0]!.signal.aborted).toBe(true);
    expect(calls).toHaveLength(1);
  });

  it("shows the lyrics as plain text with dir=auto and its line breaks", async () => {
    const words = "<script>alert(1)</script>\n<b>x</b>";
    seedTags("nod_a", { has_lyrics: true });
    render(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_a" lyrics={async () => words} />);
    fireEvent.click(screen.getByRole("button", { name: "Lyrics" }));
    const text = await screen.findByTestId("media-lyrics-text");
    expect(text.getAttribute("dir")).toBe("auto");
    expect(text.style.whiteSpace).toBe("pre-wrap");
    expect(text.textContent).toBe(words);
    expect(text.querySelector("script")).toBeNull();
    expect(text.querySelector("b")).toBeNull();
  });

  it("shows Empty for a 404, and an error with a Retry that asks again", async () => {
    seedTags("nod_a", { has_lyrics: true });
    let n = 0;
    const get: LyricsGetter = async () => {
      n++;
      if (n === 1) throw new ApiError(404, "not_found", {}, 0);
      if (n === 2) throw new ApiError(500, "internal", {}, 0);
      return "words";
    };
    render(<MediaControls media={audio()} kind="audio" stage={null} fileKey="nod_a" lyrics={get} />);
    const button = screen.getByRole("button", { name: "Lyrics" });
    fireEvent.click(button);
    expect(await screen.findByText("No lyrics for this file")).toBeTruthy();

    fireEvent.click(button);
    fireEvent.click(button);
    expect(await screen.findByRole("alert")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect((await screen.findByTestId("media-lyrics-text")).textContent).toBe("words");
  });
});
