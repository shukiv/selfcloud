// SPDX-License-Identifier: AGPL-3.0-or-later

// The media session in the shell: the viewer, the mini player that stays when the viewer closes on audio, the place the
// person stopped at, the subtitles, and the end of the session on a sign-out or a stop.

import { act, configure, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { App } from "antd";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/apiError";
import { attachPage, closeViewer, getPlayback, showViewer, startPlayback, stopPlayback, subscribePlayback } from "../../lib/files/playback";
import { Pager } from "../../lib/files/pager";
import { session, type Session } from "../../lib/session";
import { folders } from "../../lib/files/folders";
import { manager } from "../../lib/files/uploads";
import { playerPrefs, VOLUME_STEP } from "../../lib/files/mediaKeys";
import type { Node } from "../../lib/files/types";
import MediaHost from "./MediaHost";
import type { Playback } from "../../lib/files/media";

// The viewer and its player load lazily, so the first wait allows for that load.
configure({ asyncUtilTimeout: 5000 });

const signedLink = vi.fn();
const startDownload = vi.fn();
const getResume = vi.fn();
const putResume = vi.fn();
const listSubtitles = vi.fn();
const listEmbeddedSubtitles = vi.fn();
const listSubtitlesWithEmbedded = vi.fn();
const chapters = vi.fn();
const embeddedSubtitle = vi.fn();
const listBookmarks = vi.fn();
vi.mock("../../lib/files/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/files/api")>()),
  signedLink: (...args: unknown[]) => signedLink(...args),
  getResume: (...args: unknown[]) => getResume(...args),
  putResume: (...args: unknown[]) => putResume(...args),
  listSubtitles: (...args: unknown[]) => listSubtitles(...args),
  listEmbeddedSubtitles: (...args: unknown[]) => listEmbeddedSubtitles(...args),
  listSubtitlesWithEmbedded: (...args: unknown[]) => listSubtitlesWithEmbedded(...args),
  chapters: (...args: unknown[]) => chapters(...args),
  embeddedSubtitle: (...args: unknown[]) => embeddedSubtitle(...args),
  listBookmarks: (...args: unknown[]) => listBookmarks(...args),
}));
vi.mock("../../lib/files/ops", async (orig) => ({
  ...(await orig<typeof import("../../lib/files/ops")>()),
  startDownload: (...args: unknown[]) => startDownload(...args),
}));

function file(name: string, mime: string, size = 10): Node {
  return {
    id: `n-${name}`,
    folder_id: "f1",
    parent_id: null,
    name,
    kind: "file",
    size,
    mime_type: mime,
    created_at: "2026-10-01T00:00:00Z",
    modified_at: "2026-10-01T00:00:00Z",
    role: "editor",
    no_download: false,
  } as unknown as Node;
}

const folderOf = (list: Node[]) => new Pager(list, null, async () => ({ items: [] }));

// at sets where the element is, as the browser reports it.
function at(el: HTMLMediaElement, seconds: number, paused = false) {
  Object.defineProperty(el, "currentTime", { value: seconds, writable: true, configurable: true });
  Object.defineProperty(el, "paused", { value: paused, configurable: true });
  // The browser has the file's data once it reports its metadata: a place is applied only then.
  Object.defineProperty(el, "readyState", { value: 1, configurable: true });
}

const who = (id: string): Session => ({ user: { id, email: `${id}@x.test` }, account: null, csrf: `c-${id}`, publicLinks: false }) as unknown as Session;

async function element(tag: "video" | "audio"): Promise<HTMLMediaElement> {
  // The first mount loads the player's lazy parts; a busy machine can take longer than the global wait.
  return waitFor(
    () => {
      const el = document.querySelector(tag);
      if (!el) throw new Error(`no ${tag} yet`);
      return el as HTMLMediaElement;
    },
    { timeout: 15000 },
  );
}

let play: ReturnType<typeof vi.spyOn>;
let pause: ReturnType<typeof vi.spyOn>;

// The viewer's module is loaded once here, so the first test's wait does not include a cold load of the dock and its player.
beforeAll(async () => {
  await import("./MediaDock");
}, 60000);

beforeEach(() => {
  playerPrefs.rate = 1;
  signedLink.mockResolvedValue({ url: "https://content.example/a", disposition: "inline", expires_at: "" });
  getResume.mockResolvedValue({ position_seconds: 0, duration_seconds: 0 });
  putResume.mockResolvedValue(undefined);
  listSubtitles.mockResolvedValue([]);
  listEmbeddedSubtitles.mockResolvedValue({ state: "off", tracks: [], retryAfter: 0 });
  listSubtitlesWithEmbedded.mockResolvedValue({ items: [], embedded: { state: "off", tracks: [], retryAfter: 0 } });
  chapters.mockResolvedValue({ state: "off", chapters: [], retryAfter: 0 });
  listBookmarks.mockResolvedValue([]);
  play = vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.resolve());
  pause = vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
});

afterEach(() => {
  stopPlayback();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  signedLink.mockReset();
  getResume.mockReset();
  putResume.mockReset();
  listSubtitles.mockReset();
  listEmbeddedSubtitles.mockReset();
  listSubtitlesWithEmbedded.mockReset();
  chapters.mockReset();
  embeddedSubtitle.mockReset();
  listBookmarks.mockReset();
  startDownload.mockReset();
});

describe("the first file opened starts on load", () => {
  it("plays the file the viewer opened, without a second file or a press", async () => {
    const a = file("a.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    const video = await element("video");
    fireEvent.loadedMetadata(video);
    expect(play).toHaveBeenCalledTimes(1);
    expect(signedLink).toHaveBeenCalledWith("n-a.mp4", "inline", 7200);
  });

  it("shows the press-Play note when the browser refuses the start for want of a press", async () => {
    play.mockImplementation(() => Promise.reject(new DOMException("needs a gesture", "NotAllowedError")));
    const a = file("a.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    fireEvent.loadedMetadata(await element("video"));
    expect(await screen.findByTestId("media-press")).toBeTruthy();
  });

  it("shows no note for a refusal that is not for want of a press", async () => {
    play.mockImplementation(() => Promise.reject(new Error("decoder")));
    const a = file("a.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    fireEvent.loadedMetadata(await element("video"));
    await act(async () => {
      await Promise.resolve();
    });
    expect(screen.queryByTestId("media-press")).toBeNull();
  });
});

describe("the playlist's current row says what the player does", () => {
  it("says Paused before the file has started, Playing while it plays, and Paused again after a pause", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    act(() => showViewer());
    const audio = await element("audio");
    await waitFor(() => expect(document.querySelector(".media-state")?.textContent).toContain("Paused"));
    at(audio, 0, false);
    fireEvent.play(audio);
    await waitFor(() => expect(document.querySelector(".media-state")?.textContent).toContain("Playing"));
    at(audio, 1, true);
    fireEvent.pause(audio);
    await waitFor(() => expect(document.querySelector(".media-state")?.textContent).toContain("Paused"));
    expect(document.querySelector(".media-state")?.textContent).not.toContain("Playing");
  });
});

describe("the tags of the file on screen", () => {
  const answerTags = (answer: () => Promise<Response>) =>
    vi.stubGlobal("fetch", (url: string) => (String(url).includes("/media/tags") ? answer() : Promise.resolve(new Response(null, { status: 404 }))));

  beforeEach(() => {
    act(() => session.set(who("tag-person")));
  });

  it("shows the title, the artist and a dir=auto in the viewer and the mini player, as text", async () => {
    const a = file("t1.mp3", "audio/mpeg");
    answerTags(async () =>
      new Response(JSON.stringify({ items: { [a.id]: { state: "ready", title: "<img src=x onerror=alert(1)>", artist: "שלום" } } }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    await element("audio");
    // An audio file's name is on its stage, under the cover (MediaArt, decision 63).
    await waitFor(() => expect(document.querySelector('[data-testid="media-art"] .media-art-name bdi')?.textContent).toBe("<img src=x onerror=alert(1)>"));
    const title = document.querySelector('[data-testid="media-art"] .media-art-name bdi') as HTMLElement;
    expect(title.getAttribute("dir")).toBe("auto");
    expect(title.querySelector("img")).toBeNull();
    const artist = screen.getByTestId("media-artist");
    expect(artist.textContent).toBe("שלום");
    expect(artist.getAttribute("dir")).toBe("auto");
    act(() => closeViewer());
    const mini = await screen.findByTestId("media-mini");
    expect(mini.querySelector("bdi")?.textContent).toBe("<img src=x onerror=alert(1)>");
    expect(mini.querySelector(".media-mini-artist")?.textContent).toBe("שלום");
  });

  it("keeps the file name and the artist's empty line, and plays, when the tag read fails", async () => {
    const a = file("t2.mp3", "audio/mpeg");
    answerTags(() => Promise.reject(new Error("offline")));
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    const audio = await element("audio");
    fireEvent.loadedMetadata(audio);
    expect(play).toHaveBeenCalledTimes(1);
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(document.querySelector('[data-testid="media-art"] .media-art-name bdi')?.textContent).toBe("t2.mp3");
    expect(screen.getByTestId("media-artist").textContent).toBe("");
    expect(document.querySelector('[data-testid="media-cover"] .media-cover-empty svg')).not.toBeNull();
  });

  // openMini opens a file, closes the viewer, and returns the bar docked at the bottom of the shell.
  async function openMini(a: Node): Promise<HTMLElement> {
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    fireEvent.loadedMetadata(await element("audio"));
    act(() => closeViewer());
    return screen.findByTestId("media-mini");
  }

  const tagsAnswer = (id: string, values: Record<string, unknown>) => async () =>
    new Response(JSON.stringify({ items: { [id]: { state: "ready", ...values } } }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    });

  it("shows the artist and the album on the mini bar's second line", async () => {
    const a = file("t3.mp3", "audio/mpeg");
    answerTags(tagsAnswer(a.id, { artist: "Bolt Thrower", album: "Realm of Chaos" }));
    const mini = await openMini(a);
    await waitFor(() => expect(mini.querySelector(".media-mini-artist")?.textContent).toBe("Bolt Thrower - Realm of Chaos"));
    expect(mini.querySelector(".media-mini-artist")?.getAttribute("title")).toBe("Bolt Thrower - Realm of Chaos");
  });

  it("slides a long title and its credit line, and a hover or a focus in the title's group plays them again (decision 273)", async () => {
    const a = file("t7.mp3", "audio/mpeg");
    answerTags(tagsAnswer(a.id, { title: "A title far too long for the bar", artist: "An artist far too long for the bar" }));
    // Every name is 400 px wide in a 100 px box (jsdom lays nothing out).
    vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockImplementation(function (this: HTMLElement) {
      return this.tagName === "BDI" ? 400 : 0;
    });
    vi.spyOn(Element.prototype, "clientWidth", "get").mockImplementation(function (this: Element) {
      return this.classList.contains("sliding-text") ? 100 : 0;
    });
    const mini = await openMini(a);
    await waitFor(() => expect(mini.querySelector(".media-mini-artist")?.textContent).toBe("An artist far too long for the bar"));
    const boxes = [mini.querySelector(".media-mini-title") as HTMLElement, mini.querySelector(".media-mini-artist") as HTMLElement];
    expect(boxes[0].textContent).toBe("A title far too long for the bar");
    expect(boxes[0].getAttribute("title")).toBe("A title far too long for the bar");
    const running = () => boxes.map((b) => b.classList.contains("sliding-text-run"));
    // React listens for the prefixed end event in jsdom, which has no AnimationEvent.
    const end = () => act(() => boxes.forEach((b) => b.querySelector("bdi")?.dispatchEvent(new Event("webkitAnimationEnd", { bubbles: true }))));
    expect(boxes.every((b) => b.classList.contains("sliding-text"))).toBe(true);
    expect(running()).toEqual([true, true]);
    end();
    expect(running()).toEqual([false, false]);
    fireEvent.mouseEnter(mini.querySelector(".media-mini-left") as HTMLElement);
    expect(running()).toEqual([true, true]);
    end();
    act(() => within(mini.querySelector(".media-mini-left") as HTMLElement).getByRole("button", { name: "Open the player" }).focus());
    expect(running()).toEqual([true, true]);
  });

  it("shows the artist alone on the mini bar when the tags have no album", async () => {
    const a = file("t4.mp3", "audio/mpeg");
    answerTags(tagsAnswer(a.id, { artist: "Bolt Thrower" }));
    const mini = await openMini(a);
    await waitFor(() => expect(mini.querySelector(".media-mini-artist")?.textContent).toBe("Bolt Thrower"));
  });

  it("shows the album alone on the mini bar when the tags have no artist", async () => {
    const a = file("t5.mp3", "audio/mpeg");
    answerTags(tagsAnswer(a.id, { album: "Realm of Chaos" }));
    const mini = await openMini(a);
    await waitFor(() => expect(mini.querySelector(".media-mini-artist")?.textContent).toBe("Realm of Chaos"));
  });

  it("draws no second line on the mini bar when the tags have neither the artist nor the album", async () => {
    const a = file("t6.mp3", "audio/mpeg");
    answerTags(tagsAnswer(a.id, { title: "The Title" }));
    const mini = await openMini(a);
    await waitFor(() => expect(mini.querySelector("bdi")?.textContent).toBe("The Title"));
    expect(mini.querySelector(".media-mini-artist")).toBeNull();
  });

  it("shows a Lyrics button on the mini bar for a file with lyrics, and opens its panel", async () => {
    const a = file("t8.mp3", "audio/mpeg");
    vi.stubGlobal("fetch", (url: string) => {
      const u = String(url);
      if (u.includes("/media/tags")) {
        return Promise.resolve(new Response(JSON.stringify({ items: { [a.id]: { state: "ready", has_lyrics: true } } }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }));
      }
      if (u.endsWith(`/nodes/${a.id}/lyrics`)) {
        return Promise.resolve(new Response(JSON.stringify({ text: "Line one\nLine two" }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }));
      }
      return Promise.resolve(new Response(null, { status: 404 }));
    });
    const mini = await openMini(a);
    fireEvent.click(await within(mini).findByTestId("media-lyrics"));
    expect(await screen.findByText(/Line one/)).toBeTruthy();
  });
});

describe("audio goes on after the viewer closes", () => {
  it("keeps the same element playing, and the mini player shows it", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    const audio = await element("audio");
    fireEvent.loadedMetadata(audio);
    act(() => closeViewer());
    expect(getPlayback().viewerOpen).toBe(false);
    expect(await screen.findByTestId("media-mini")).toBeTruthy();
    expect(document.querySelector("audio")).toBe(audio);
    expect(pause).not.toHaveBeenCalled();
    act(() => showViewer());
    await waitFor(() => expect(getPlayback().viewerOpen).toBe(true));
  });

  it("drops the session when a video's viewer closes: nothing plays on", async () => {
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    const video = await element("video");
    fireEvent.loadedMetadata(video);
    act(() => closeViewer());
    expect(getPlayback().seed).toBeNull();
    await waitFor(() => expect(document.querySelector("video")).toBeNull());
    expect(pause).toHaveBeenCalled();
  });

  it("plays and pauses from the mini player, through the same element", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    const audio = await element("audio");
    fireEvent.loadedMetadata(audio);
    act(() => closeViewer());
    const mini = await screen.findByTestId("media-mini");
    const playButton = mini.querySelector(".media-mini-play") as HTMLButtonElement;
    fireEvent.click(playButton);
    expect(play).toHaveBeenCalled();
  });

  it("stops at once from the mini player's close: the audio stops and the queue goes", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    fireEvent.loadedMetadata(await element("audio"));
    act(() => closeViewer());
    fireEvent.click(await screen.findByRole("button", { name: "Stop and close" }));
    expect(getPlayback().seed).toBeNull();
    await waitFor(() => expect(screen.queryByTestId("media-mini")).toBeNull());
    expect(pause).toHaveBeenCalled();
  });
});

describe("the bottom bar is the desktop audio player", () => {
  async function openBar(a: Node): Promise<HTMLElement> {
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    fireEvent.loadedMetadata(await element("audio"));
    return screen.findByTestId("media-mini");
  }

  it("starts desktop audio in the bar, with the player mounted and playing, and never opens the viewer", async () => {
    const a = file("a.ogg", "audio/ogg");
    const mini = await openBar(a);
    expect(mini).toBeTruthy();
    expect(getPlayback().viewerOpen).toBe(false);
    expect(document.querySelector('[data-testid="preview"]')).toBeNull();
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(play).toHaveBeenCalledTimes(1);
    expect(document.querySelector("audio")).not.toBeNull();
  });

  it("draws the cover and title at the start, the transport and seek in the centre, and the queue, volume, More, Open the player and Close at the end", async () => {
    const a = file("a.ogg", "audio/ogg");
    const mini = await openBar(a);
    const left = mini.querySelector(".media-mini-left") as HTMLElement;
    const centre = mini.querySelector(".media-mini-centre") as HTMLElement;
    const right = mini.querySelector(".media-mini-right") as HTMLElement;
    expect(left).not.toBeNull();
    expect(centre).not.toBeNull();
    expect(right).not.toBeNull();
    expect(left.compareDocumentPosition(centre) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(centre.compareDocumentPosition(right) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const buttons = centre.querySelector(".media-mini-buttons") as HTMLElement;
    const seek = centre.querySelector(".media-mini-seek") as HTMLElement;
    expect(buttons).not.toBeNull();
    expect(seek).not.toBeNull();
    expect(buttons.compareDocumentPosition(seek) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // The end group reads ⋯, Open the player, × (decision 273, the owner's order).
    expect(within(right).getAllByRole("button").map((b) => b.getAttribute("aria-label"))).toEqual([
      "Now playing",
      "Mute",
      "More options",
      "Open the player",
      "Stop and close",
    ]);
    expect(within(right).getByRole("button", { name: "Open the player" }).classList.contains("media-mini-open-end")).toBe(true);
    // A desktop bar narrower than 801 px inside keeps Open the player after the title instead (pb2's place): the CSS shows one
    // of the two by the bar's width, which x2 checks in a browser; jsdom draws both.
    const open = within(left).getByRole("button", { name: "Open the player" });
    expect(open.classList.contains("media-mini-open-start")).toBe(true);
    const title = left.querySelector(".media-mini-name") as HTMLElement;
    expect(title.compareDocumentPosition(open) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("offers Volume in the bar's More menu, which sets the volume where the bar hides its slider (decision 273)", async () => {
    const a = file("a.ogg", "audio/ogg");
    const mini = await openBar(a);
    const audio = document.querySelector("audio") as HTMLAudioElement;
    audio.volume = 0.5;
    fireEvent.click(within(mini.querySelector(".media-mini-right") as HTMLElement).getByRole("button", { name: "More options" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Volume" }));
    const panel = await screen.findByRole("dialog", { name: "Volume" });
    expect(within(panel).getByRole("button", { name: "Mute" })).toBeTruthy();
    fireEvent.keyDown(within(panel).getByRole("slider", { name: "Volume" }), { keyCode: 40 });
    expect(audio.volume).toBeCloseTo(0.5 - VOLUME_STEP);
    fireEvent.click(within(panel).getByRole("button", { name: "Mute" }));
    expect(audio.muted).toBe(true);
  });

  it("opens the full-screen viewer only when the person asks, and its close brings the same audio back to the bar", async () => {
    const a = file("a.ogg", "audio/ogg");
    const mini = await openBar(a);
    const audio = document.querySelector("audio");
    expect(getPlayback().viewerOpen).toBe(false);
    fireEvent.click(within(mini.querySelector(".media-mini-right") as HTMLElement).getByRole("button", { name: "Open the player" }));
    await waitFor(() => expect(getPlayback().viewerOpen).toBe(true));
    await waitFor(() => expect(screen.queryByTestId("media-mini")).toBeNull());
    expect(document.querySelector("audio")).toBe(audio);
    act(() => closeViewer());
    expect(await screen.findByTestId("media-mini")).toBeTruthy();
    expect(getPlayback().seed).not.toBeNull();
    expect(document.querySelector("audio")).toBe(audio);
    expect(pause).not.toHaveBeenCalled();
  });

  it("moves ten seconds each way, and no further than either end", async () => {
    const a = file("a.ogg", "audio/ogg");
    const mini = await openBar(a);
    const audio = document.querySelector("audio") as HTMLAudioElement;
    at(audio, 25, false);
    Object.defineProperty(audio, "duration", { value: 30, configurable: true });
    fireEvent.click(within(mini).getByRole("button", { name: "Forward 10 seconds" }));
    expect(audio.currentTime).toBe(30);
    at(audio, 2, false);
    fireEvent.click(within(mini).getByRole("button", { name: "Back 10 seconds" }));
    expect(audio.currentTime).toBe(0);
  });

  it("opens the queue drawer with the same queue, and closes it", async () => {
    const a = file("a.ogg", "audio/ogg");
    const mini = await openBar(a);
    const toggle = within(mini).getByRole("button", { name: "Now playing" });
    expect(toggle.getAttribute("aria-haspopup")).toBe("dialog");
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const queue = await screen.findByTestId("media-queue", {}, { timeout: 10000 });
    expect(queue).toBeTruthy();
    const drawer = document.querySelector(".media-mini-drawer") as HTMLElement;
    expect(drawer).not.toBeNull();
    await waitFor(() => expect(drawer.getAttribute("aria-modal")).toBe("false"));
    expect([...drawer.closest(".ant-drawer")!.querySelectorAll<HTMLElement>("[data-sentinel]")].every((sentinel) => sentinel.tabIndex === -1)).toBe(true);
    fireEvent.click(drawer.querySelector(".ant-drawer-close") as HTMLElement);
    await waitFor(() => expect(drawer.getAttribute("class")).not.toContain("ant-drawer-open"));
    await waitFor(() => expect(document.activeElement).toBe(toggle));
  });

  it("offers Now playing in More only where the bar hides its queue button, opens the same drawer, and gives the focus back to More (decision 273)", async () => {
    const a = file("a.ogg", "audio/ogg");
    const mini = await openBar(a);
    const right = mini.querySelector(".media-mini-right") as HTMLElement;
    const more = within(right).getByRole("button", { name: "More options" });
    fireEvent.click(more);
    await screen.findByRole("menuitem", { name: "Volume" });
    expect(screen.queryByRole("menuitem", { name: "Now playing" })).toBeNull();
    fireEvent.click(more);
    // The CSS hides the queue button's wrap in the bands that need its room; jsdom applies no container query, so the
    // test hides it as that rule does.
    const toggle = within(right).getByRole("button", { name: "Now playing" });
    (toggle.closest(".icon-btn-wrap") as HTMLElement).style.display = "none";
    fireEvent.click(more);
    fireEvent.click(await screen.findByRole("menuitem", { name: "Now playing" }));
    expect(await screen.findByTestId("media-queue", {}, { timeout: 10000 })).toBeTruthy();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const drawer = document.querySelector(".media-mini-drawer") as HTMLElement;
    fireEvent.click(drawer.querySelector(".ant-drawer-close") as HTMLElement);
    await waitFor(() => expect(drawer.getAttribute("class")).not.toContain("ant-drawer-open"));
    await waitFor(() => expect(document.activeElement).toBe(more));
  });

  it("shows the playing file's bookmarks in the bar's More menu", async () => {
    const a = file("marked.ogg", "audio/ogg");
    act(() => session.set(who("bookmark-person")));
    listBookmarks.mockResolvedValue([{ id: "bmk_1", position_seconds: 12, label: "Intro", created_at: "2026-10-01T00:00:00Z" }]);
    const mini = await openBar(a);
    await waitFor(() => expect(listBookmarks).toHaveBeenCalledWith(a.id));
    fireEvent.click(within(mini).getByRole("button", { name: "More options" }));
    expect(await screen.findByRole("menuitem", { name: "Bookmarks (1)" })).toBeTruthy();
    Object.defineProperty(document.querySelector("audio"), "duration", { value: 120, configurable: true });
    fireEvent.durationChange(document.querySelector("audio") as HTMLAudioElement);
    await waitFor(() => expect(mini.querySelectorAll('[data-testid="media-bookmark-tick"]')).toHaveLength(1));
    expect(mini.querySelector('[data-testid="media-bookmark-tick"]')?.parentElement?.getAttribute("aria-hidden")).toBe("true");
  });

  it("sets playback speed from the desktop bar More menu and shares it with the next element", async () => {
    const a = file("speed.ogg", "audio/ogg");
    const mini = await openBar(a);
    const audio = document.querySelector("audio") as HTMLAudioElement;
    fireEvent.click(within(mini).getByRole("button", { name: "More options" }));
    const speed = (await screen.findByText("Speed")).closest('[role="menuitem"]') as HTMLElement;
    fireEvent.mouseOver(speed);
    fireEvent.click(await screen.findByRole("menuitemradio", { name: "1.5×" }));
    expect(audio.playbackRate).toBe(1.5);
    const b = file("next-speed.ogg", "audio/ogg");
    act(() => startPlayback({ start: b, folder: folderOf([b]) }));
    expect((await element("audio")).playbackRate).toBe(1.5);
  });

  it("takes the viewer when the queue reaches a video", async () => {
    const a = file("a.ogg", "audio/ogg");
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a, v]) }));
    fireEvent.loadedMetadata(await element("audio"));
    const mini = await screen.findByTestId("media-mini");
    fireEvent.click(within(mini).getByRole("button", { name: "Next file" }));
    await waitFor(() => expect(getPlayback().viewerOpen).toBe(true));
    expect(await screen.findByTestId("preview")).toBeTruthy();
    expect(document.querySelector("audio")).toBeNull();
  });
});

describe("a hidden viewer is not an open dialog", () => {
  it("bears no dialog role, aria-modal or test id once closed, and the audio element goes on", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    act(() => showViewer());
    const audio = await element("audio");
    expect(document.querySelector('[data-testid="preview"]')).not.toBeNull();
    fireEvent.loadedMetadata(audio);
    act(() => closeViewer());
    await screen.findByTestId("media-mini");
    expect(document.querySelector('[data-testid="preview"]')).toBeNull();
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(document.querySelector("[aria-modal]")).toBeNull();
    expect(document.querySelector("audio")).toBe(audio);
  });

  it("an open viewer is a modal dialog, and Escape closes it", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    act(() => showViewer());
    await element("audio");
    const dialog = await screen.findByRole("dialog");
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(dialog.getAttribute("data-testid")).toBe("preview");
    fireEvent.keyDown(dialog, { key: "Escape" });
    await waitFor(() => expect(getPlayback().viewerOpen).toBe(false));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("Escape closes the playlist drawer first, and the viewer only once the drawer is closed (decision 63)", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    act(() => showViewer());
    await element("audio");
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(screen.getByRole("button", { name: "Playlist" }));
    expect(screen.getByRole("button", { name: "Playlist" }).getAttribute("aria-expanded")).toBe("true");
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.getByRole("button", { name: "Playlist" }).getAttribute("aria-expanded")).toBe("false");
    expect(getPlayback().viewerOpen).toBe(true);
    fireEvent.keyDown(dialog, { key: "Escape" });
    await waitFor(() => expect(getPlayback().viewerOpen).toBe(false));
  });

  it("Tab from the last control goes back to the first, so focus stays in the open viewer", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    act(() => showViewer());
    await element("audio");
    const dialog = await screen.findByRole("dialog");
    // The closed playlist drawer is hidden, so its controls are not in the Tab order (decision 63).
    // The same list the viewer wraps Tab over (MediaDock's FOCUSABLE), so "last" here is the last control the viewer can reach.
    const controls = Array.from(dialog.querySelectorAll<HTMLElement>('button, [href], input, select, textarea, [tabindex]:not([tabindex="-1"])')).filter(
      (el) => !el.hasAttribute("disabled") && el.closest(".media-drawer--closed") === null,
    );
    const first = controls[0];
    const last = controls[controls.length - 1];
    last.focus();
    fireEvent.keyDown(last, { key: "Tab" });
    expect(document.activeElement).toBe(first);
  });
});

describe("a change of person ends the session", () => {
  it("stops the audio and drops the queue when the person changes", async () => {
    const who = (id: string): Session => ({ user: { id, email: `${id}@x.test` }, account: null, csrf: `c-${id}`, publicLinks: false }) as unknown as Session;
    session.set(who("usr_a"));
    const a = file("a.ogg", "audio/ogg");
    startPlayback({ start: a, folder: folderOf([a]) });
    expect(getPlayback().seed).not.toBeNull();
    session.set(who("usr_b"));
    expect(getPlayback().seed).toBeNull();
    expect(getPlayback().current).toBeNull();
    session.set(null);
  });
});

describe("the place a person stopped at", () => {
  it("starts a file at the place saved for the person, and saves it on a tick and on pause", async () => {
    getResume.mockResolvedValue({ position_seconds: 30, duration_seconds: 100 });
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    const video = await element("video");
    at(video, 0, false);
    fireEvent.loadedMetadata(video);
    expect(video.currentTime).toBe(30);
    expect(getResume).toHaveBeenCalledWith("n-clip.mp4");
    fireEvent.timeUpdate(video);
    expect(putResume).toHaveBeenCalledTimes(1);
    expect(putResume).toHaveBeenLastCalledWith("n-clip.mp4", 30, 0);
    // A second tick inside fifteen seconds writes nothing more.
    fireEvent.timeUpdate(video);
    expect(putResume).toHaveBeenCalledTimes(1);
    at(video, 42, true);
    fireEvent.pause(video);
    expect(putResume).toHaveBeenLastCalledWith("n-clip.mp4", 42, 0);
  });

  it("starts from the beginning when the saved place is near the end", async () => {
    getResume.mockResolvedValue({ position_seconds: 95, duration_seconds: 100 });
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    const video = await element("video");
    at(video, 0, false);
    Object.defineProperty(video, "duration", { value: 100, configurable: true });
    fireEvent.loadedMetadata(video);
    expect(video.currentTime).toBe(0);
  });

  it("keeps a file that ends at the beginning", async () => {
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    const video = await element("video");
    Object.defineProperty(video, "duration", { value: 60, configurable: true });
    Object.defineProperty(video, "ended", { value: true, configurable: true });
    fireEvent.ended(video);
    expect(putResume).toHaveBeenLastCalledWith("n-clip.mp4", 0, 60);
  });
});

describe("the place is kept under the person it belongs to", () => {
  it("writes nothing when the person changes while the file's player is still open", async () => {
    session.set(who("usr_a"));
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    const video = await element("video");
    at(video, 20, false);
    fireEvent.loadedMetadata(video);
    // The place is known (none stored), so a save is due when the player goes.
    await waitFor(() => expect(getResume).toHaveBeenCalled());
    await act(async () => {
      await Promise.resolve();
    });
    act(() => session.set(who("usr_b")));
    await waitFor(() => expect(document.querySelector("video")).toBeNull());
    expect(putResume).not.toHaveBeenCalled();
    session.set(null);
  });
});

describe("a file starts without waiting for its saved place or its subtitles", () => {
  it("shows the player while the place is still being read", async () => {
    getResume.mockReturnValue(new Promise(() => {}));
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    expect(await element("video")).toBeTruthy();
  });

  it("does not ask for the subtitles of an audio file", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    await element("audio");
    await act(async () => {
      await Promise.resolve();
    });
    expect(listSubtitles).not.toHaveBeenCalled();
  });
});

describe("a refused start from the mini player", () => {
  it("shows the press-Play note in the mini bar, where the viewer is not", async () => {
    const a = file("a.ogg", "audio/ogg");
    const b = file("b.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a, b]) }));
    fireEvent.loadedMetadata(await element("audio"));
    act(() => closeViewer());
    play.mockImplementation(() => Promise.reject(new DOMException("needs a gesture", "NotAllowedError")));
    const mini = await screen.findByTestId("media-mini");
    fireEvent.click(within(mini).getByRole("button", { name: "Next file" }));
    await waitFor(() => expect(signedLink).toHaveBeenCalledTimes(2));
    fireEvent.loadedMetadata(await element("audio"));
    expect(await within(await screen.findByTestId("media-mini")).findByTestId("media-press")).toBeTruthy();
  });
});

describe("a place that arrives late", () => {
  it("is applied when the file has started but the person has not moved the playhead", async () => {
    let answer!: (v: { position_seconds: number; duration_seconds: number }) => void;
    getResume.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    const video = await element("video");
    at(video, 0, false);
    Object.defineProperty(video, "duration", { value: 100, configurable: true });
    fireEvent.loadedMetadata(video);
    await act(async () => {
      answer({ position_seconds: 42, duration_seconds: 100 });
    });
    await waitFor(() => expect(video.currentTime).toBe(42));
  });
});

describe("subtitles beside a video", () => {
  it("offers each subtitle file as a track, with none shown until one is picked", async () => {
    const tracks: { mode: string; cues: Array<[number, number, string]> }[] = [];
    Object.defineProperty(HTMLMediaElement.prototype, "addTextTrack", {
      configurable: true,
      value: function addTextTrack() {
        const t = { mode: "hidden", cues: [] as Array<[number, number, string]>, addCue(c: { startTime: number; endTime: number; text: string }) { t.cues.push([c.startTime, c.endTime, c.text]); } };
        tracks.push(t);
        return t;
      },
    });
    vi.stubGlobal("VTTCue", class { constructor(public startTime: number, public endTime: number, public text: string) {} });
    listSubtitlesWithEmbedded.mockResolvedValue({ items: [{ id: "s-1", name: "clip.vtt", format: "vtt" }], embedded: { state: "off", tracks: [], retryAfter: 0 } });
    vi.stubGlobal("fetch", vi.fn(async () => new Response("WEBVTT\n\n00:00:01.000 --> 00:00:02.500\nHello there", { status: 200 })));
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    const video = await element("video");
    fireEvent.loadedMetadata(video);
    await waitFor(() => expect(listSubtitlesWithEmbedded).toHaveBeenCalledWith(v.id));
    expect(listSubtitlesWithEmbedded).toHaveBeenCalledOnce();
    await waitFor(() => expect(tracks).toHaveLength(1));
    expect(tracks[0].cues).toEqual([[1, 2.5, "Hello there"]]);
    expect(tracks[0].mode).toBe("disabled");
    const sub = await screen.findByRole("button", { name: "Subtitles" });
    fireEvent.click(sub);
    fireEvent.click(await screen.findByText("clip.vtt"));
    await waitFor(() => expect(tracks[0].mode).toBe("showing"));
    delete (HTMLMediaElement.prototype as { addTextTrack?: unknown }).addTextTrack;
  });

  it("gives no track for a subtitle file the server refuses", async () => {
    const add = vi.fn();
    Object.defineProperty(HTMLMediaElement.prototype, "addTextTrack", { configurable: true, value: add });
    vi.stubGlobal("VTTCue", class {});
    listSubtitlesWithEmbedded.mockResolvedValue({ items: [{ id: "s-1", name: "clip.srt", format: "srt" }], embedded: { state: "off", tracks: [], retryAfter: 0 } });
    vi.stubGlobal("fetch", vi.fn(async () => new Response("no", { status: 403 })));
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    fireEvent.loadedMetadata(await element("video"));
    await waitFor(() => expect(fetch).toHaveBeenCalled());
    expect(add).not.toHaveBeenCalled();
    // The button is on every video; the refused file gives no track in its menu.
    const sub = await screen.findByRole("button", { name: "Subtitles" });
    fireEvent.click(sub);
    const menu = await screen.findByRole("menu");
    expect(within(menu).getByText("Off")).toBeTruthy();
    expect(within(menu).queryByText("clip.srt")).toBeNull();
    delete (HTMLMediaElement.prototype as { addTextTrack?: unknown }).addTextTrack;
  });

  it("does not read embedded subtitle metadata or chapters while impersonating", async () => {
    session.set({ ...who("u_imp"), impersonation: { endsAt: "2026-12-01T00:00:00Z" } } as Session);
    const v = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    await element("video");
    await waitFor(() => expect(listSubtitlesWithEmbedded).toHaveBeenCalledWith(v.id));
    expect(chapters).not.toHaveBeenCalled();
  });
});

describe("the viewer's own behaviour", () => {
  // servesLink answers the player's one-byte read of the link with 206, as the server does for a file it serves, so a
  // format failure is the format's. Any other address is refused.
  const servesLink = () =>
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: RequestInfo | URL) => new Response(null, { status: String(url) === "https://content.example/a" ? 206 : 404 })),
    );

  it("does not put the focus on Close when it opens, so a Space press reaches the player", async () => {
    const a = file("a.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    await element("video");
    await waitFor(() => expect(document.querySelector("video")).not.toBeNull());
    expect(document.activeElement).not.toBe(screen.getByRole("button", { name: "Close" }));
  });

  it("shows the downloads-off notice when the server refuses the download", async () => {
    startDownload.mockResolvedValue(false);
    const a = file("a.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    await element("video");
    fireEvent.click(await screen.findByRole("button", { name: "Download" }));
    expect(startDownload).toHaveBeenCalledWith("n-a.mp4");
    expect(await screen.findByText("Downloads are off for this file.")).toBeTruthy();
  });

  it("says a video this browser cannot play is unsupported at once when its link arrived moments ago, with no new link", async () => {
    servesLink();
    const hevc = file("hevc.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: hevc, folder: folderOf([hevc]) }));
    const video = await element("video");
    Object.defineProperty(video, "error", { value: { code: 4 }, configurable: true });
    fireEvent.error(video);
    expect(await screen.findByText("This browser can't play this format.")).toBeTruthy();
    expect(signedLink).toHaveBeenCalledTimes(1);
  });

  it("says a video this browser cannot play is unsupported, after one new link that fails the same way, when its link is over half its life old", async () => {
    servesLink();
    const hevc = file("hevc.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: hevc, folder: folderOf([hevc]) }));
    const video = await element("video");
    // The link (ttl 7200) is over half its life old, so it may have ended, and a failure before playback moves on is renewed.
    const real = performance.now.bind(performance);
    vi.spyOn(performance, "now").mockImplementation(() => real() + 3_601_000);
    Object.defineProperty(video, "error", { value: { code: 4 }, configurable: true });
    fireEvent.error(video);
    await waitFor(() => expect(signedLink).toHaveBeenCalledTimes(2));
    fireEvent.error(video);
    expect(await screen.findByText("This browser can't play this format.")).toBeTruthy();
    expect(signedLink).toHaveBeenCalledTimes(2);
  });

  it("pauses a video when the playlist moves to the next file", async () => {
    const a = file("a.mp4", "video/mp4");
    const b = file("b.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a, b]) }));
    await element("video");
    pause.mockClear();
    fireEvent.click(await screen.findByRole("button", { name: "Next file" }));
    await waitFor(() => expect(signedLink).toHaveBeenCalledTimes(2));
    expect(pause).toHaveBeenCalled();
  });

  it("shows the restricted card when a renewed link is refused as a download restriction (first link over half its life old)", async () => {
    signedLink
      .mockResolvedValueOnce({ url: "https://content.example/first", disposition: "inline", expires_at: "" })
      .mockRejectedValueOnce(new ApiError(403, "download_restricted", {}, 0));
    const clip = file("clip.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: clip, folder: folderOf([clip]) }));
    const video = await element("video");
    Object.defineProperty(video, "currentTime", { value: 0, configurable: true });
    // The link (ttl 7200) is over half its life old, so it may have ended, and a failure before playback moves on is renewed.
    const real = performance.now.bind(performance);
    vi.spyOn(performance, "now").mockImplementation(() => real() + 3_601_000);
    Object.defineProperty(video, "error", { value: { code: 4 }, configurable: true });
    fireEvent.error(video);
    expect(await screen.findByText("Downloads are off for this file.")).toBeTruthy();
    expect(screen.queryByText("Something went wrong. Try again.")).toBeNull();
  });
});

// The Media page (mp1) hosts the session in its own stage: the same player moves there, with no dialog around it and no
// mini player beside it, and the queue is the page's panel. Leaving the page is closing the viewer.
describe("the Media page hosts the session", () => {
  let stage: HTMLDivElement;
  let queue: HTMLDivElement;
  let detach: (() => void) | null = null;

  beforeEach(() => {
    stage = document.createElement("div");
    stage.setAttribute("data-testid", "media-page-stage");
    queue = document.createElement("div");
    queue.setAttribute("data-testid", "media-page-queue");
    document.body.append(stage, queue);
  });

  afterEach(async () => {
    detach?.();
    detach = null;
    await act(async () => {
      await Promise.resolve();
    });
    stage.remove();
    queue.remove();
  });

  const attach = () => {
    act(() => {
      detach = attachPage({ stage, queue });
    });
  };

  it("draws the player in the page's stage, with no dialog, no mini player and no drawer", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    const audio = await element("audio");
    fireEvent.loadedMetadata(audio);
    attach();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.querySelector("[aria-modal]")).toBeNull();
    expect(screen.queryByTestId("preview")).toBeNull();
    expect(screen.queryByTestId("media-mini")).toBeNull();
    expect(stage.querySelector("audio")).toBe(audio);
    expect(document.body.style.overflow).not.toBe("hidden");
    // The page's queue is the table (mp1b), lazy as the viewer's own pieces are.
    await waitFor(() => expect(queue.querySelector('[data-testid="media-queue-table"]')).not.toBeNull());
    expect(document.querySelector("[data-media-drawer]")).toBeNull();
    expect(screen.queryByRole("button", { name: "Playlist" })).toBeNull();
  });

  it("the page's X stops the session and closes the files", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    fireEvent.loadedMetadata(await element("audio"));
    attach();
    fireEvent.click(within(stage).getByRole("button", { name: "Stop and close" }));
    expect(getPlayback().seed).toBeNull();
    await waitFor(() => expect(document.querySelector("audio")).toBeNull());
  });

  it("dialog to page to mini keeps the same element, and never reports it gone", async () => {
    const a = file("a.ogg", "audio/ogg");
    // Every report of the element the session plays, in order. The player reports null while it mounts; the moves are
    // judged from the first report of the element itself: none of them may drop it or make it again.
    const reports: (Playback | null)[] = [];
    const unwatch = subscribePlayback(() => reports.push(getPlayback().media));
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    const audio = await element("audio");
    fireEvent.loadedMetadata(audio);
    await waitFor(() => expect(reports.some((m) => m !== null)).toBe(true));
    const first = reports.findIndex((m) => m !== null);
    expect(reports[first]).toBe(audio);
    const from = reports.length;
    pause.mockClear();
    attach();
    expect(stage.querySelector("audio")).toBe(audio);
    expect(getPlayback().media).toBe(audio);
    detach!();
    detach = null;
    await act(async () => {
      await Promise.resolve();
    });
    expect(await screen.findByTestId("media-mini")).toBeTruthy();
    expect(document.querySelector("audio")).toBe(audio);
    expect(getPlayback().media).toBe(audio);
    expect(getPlayback().seed).not.toBeNull();
    expect(pause).not.toHaveBeenCalled();
    const later = reports.slice(from);
    unwatch();
    expect(later.some((m) => m === null)).toBe(false);
    expect(later.filter((m) => m !== null).every((m) => m === audio)).toBe(true);
  });

  it("a page attached under an open viewer takes the player out of the dialog, and leaving closes the viewer", async () => {
    const a = file("a.ogg", "audio/ogg");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a]) }));
    act(() => showViewer());
    const audio = await element("audio");
    fireEvent.loadedMetadata(audio);
    expect(screen.getByTestId("preview")).toBeTruthy();
    attach();
    expect(screen.queryByTestId("preview")).toBeNull();
    expect(stage.querySelector("audio")).toBe(audio);
    expect(getPlayback().viewerOpen).toBe(true);
    detach!();
    detach = null;
    await act(async () => {
      await Promise.resolve();
    });
    expect(getPlayback().viewerOpen).toBe(false);
    expect(await screen.findByTestId("media-mini")).toBeTruthy();
    expect(document.querySelector("audio")).toBe(audio);
  });
});

// The More menu's Save frame (decision 231): the signed-in person's own My files only. An impersonated session, a
// signed-out one and a person without a personal space get no item; the save queues the PNG on the shared upload
// manager at the top of My files, under the file's own name and the place on screen.
describe("the Save frame item's place and gating", () => {
  const personal = { id: "fld_mine", name: "My files", kind: "personal", access: "write", role: "manager", members_only: false, sharing_managers_only: false, no_download_for_viewers: false, allow_links: true } as never;
  const proto = HTMLCanvasElement.prototype;
  let kept: { getContext?: PropertyDescriptor; toBlob?: PropertyDescriptor } = {};

  beforeEach(() => {
    kept = {
      getContext: Object.getOwnPropertyDescriptor(proto, "getContext"),
      toBlob: Object.getOwnPropertyDescriptor(proto, "toBlob"),
    };
    folders.set([]);
  });

  afterEach(() => {
    for (const k of ["getContext", "toBlob"] as const) {
      const d = kept[k];
      if (d) Object.defineProperty(proto, k, d);
      else delete (proto as unknown as Record<string, unknown>)[k];
    }
    session.set(null);
    folders.set([]);
  });

  // stubCanvas gives the capture a canvas that draws nothing and keeps a PNG, as lib/files/frame.test.ts does.
  function stubCanvas() {
    const drawImage = vi.fn();
    Object.defineProperty(proto, "getContext", {
      configurable: true,
      value(this: HTMLCanvasElement, kind: string) {
        return kind === "2d" ? ({ drawImage } as unknown as CanvasRenderingContext2D) : null;
      },
    });
    Object.defineProperty(proto, "toBlob", {
      configurable: true,
      value(cb: BlobCallback, _type?: string) {
        cb(new Blob(["png"], { type: "image/png" }));
      },
    });
  }

  async function openVideo(node: Node = file("clip.mp4", "video/mp4")): Promise<HTMLVideoElement> {
    const v = node;
    render(
      <App>
        <MediaHost />
      </App>,
    );
    act(() => startPlayback({ start: v, folder: folderOf([v]) }));
    const video = await element("video");
    fireEvent.loadedMetadata(video);
    return video as HTMLVideoElement;
  }

  async function openMore() {
    fireEvent.click(await screen.findByRole("button", { name: "More options" }));
    return screen.findByText("A-B loop");
  }

  it("offers Save frame on a video to a signed-in person with a My files space", async () => {
    session.set(who("usr_frame"));
    folders.set([personal]);
    await openVideo();
    await openMore();
    expect(await screen.findByRole("menuitem", { name: "Save frame" })).toBeTruthy();
  });

  it("offers no Save frame while impersonating", async () => {
    session.set({ ...who("usr_frame"), impersonation: { endsAt: "2026-12-01T00:00:00Z" } } as Session);
    folders.set([personal]);
    await openVideo();
    await openMore();
    expect(screen.queryByRole("menuitem", { name: "Save frame" })).toBeNull();
  });

  it("offers no Save frame when signed out", async () => {
    session.set(null);
    folders.set([personal]);
    await openVideo();
    await openMore();
    expect(screen.queryByRole("menuitem", { name: "Save frame" })).toBeNull();
  });

  it("offers no Save frame without a My files space", async () => {
    session.set(who("usr_frame"));
    folders.set([{ id: "fld_team", name: "Team", kind: "team", access: "write", role: "manager", members_only: false, sharing_managers_only: false, no_download_for_viewers: false, allow_links: true } as never]);
    await openVideo();
    await openMore();
    expect(screen.queryByRole("menuitem", { name: "Save frame" })).toBeNull();
  });

  it("offers no Save frame for a file the person may not download", async () => {
    session.set(who("usr_frame"));
    folders.set([personal]);
    await openVideo({ ...file("clip.mp4", "video/mp4"), no_download: true, role: "viewer" } as Node);
    await openMore();
    expect(screen.queryByRole("menuitem", { name: "Save frame" })).toBeNull();
  });

  it("queues the frame on the shared upload manager at the top of My files, and says so", async () => {
    session.set(who("usr_frame"));
    folders.set([personal]);
    stubCanvas();
    const add = vi.spyOn(manager, "add").mockImplementation(() => {});
    const video = await openVideo();
    Object.defineProperty(video, "videoWidth", { value: 160, configurable: true });
    Object.defineProperty(video, "videoHeight", { value: 120, configurable: true });
    Object.defineProperty(video, "readyState", { value: 4, configurable: true });
    Object.defineProperty(video, "currentTime", { value: 1.2, writable: true, configurable: true });
    await openMore();
    fireEvent.click(await screen.findByRole("menuitem", { name: "Save frame" }));
    await waitFor(() => expect(add).toHaveBeenCalledTimes(1));
    const queued = add.mock.calls[0][0];
    expect(queued).toHaveLength(1);
    expect(queued[0].file.name).toBe("clip 0-01.png");
    expect(queued[0].file.type).toBe("image/png");
    expect(queued[0].target).toEqual({ folder: "fld_mine" });
    expect(await screen.findByText("Saving clip 0-01.png to My files")).toBeTruthy();
    expect(document.querySelector("canvas")).toBeNull();
  });
});

describe("a link fetched ahead records its view on its first read", () => {
  it("asks for view_on_read on the prefetch only, and gives no element the prefetched address before its track", async () => {
    signedLink.mockImplementation(async (id: string) => ({ url: `https://content.example/${id}`, disposition: "inline", expires_at: "" }));
    const a = file("a.mp4", "video/mp4");
    const b = file("b.mp4", "video/mp4");
    render(<MediaHost />);
    act(() => startPlayback({ start: a, folder: folderOf([a, b]) }));
    const video = await element("video");
    fireEvent.playing(video);
    await waitFor(() => expect(signedLink).toHaveBeenCalledWith("n-b.mp4", "inline", 7200, { view_on_read: true }));
    // The play mint of the file the person opened is the call it always was: three arguments, no view_on_read.
    expect(signedLink).toHaveBeenCalledWith("n-a.mp4", "inline", 7200);
    expect(signedLink.mock.calls.filter((c) => c[0] === "n-a.mp4" && c.length !== 3)).toEqual([]);
    for (const el of document.querySelectorAll("video, audio")) {
      expect((el as HTMLMediaElement).src).not.toContain("n-b.mp4");
    }
  });
});
