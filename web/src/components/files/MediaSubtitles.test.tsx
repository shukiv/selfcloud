// SPDX-License-Identifier: AGPL-3.0-or-later

// The player's Subtitles menu: one button for every video, the tracks beside the file and a file from this device, the
// timing offset kept per video file, and the size kept per person. The element's text tracks are stubbed as the browser
// holds them (real cue objects), so an offset's shift of every cue can be read.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ConfigProvider } from "antd";
import type { ReactElement } from "react";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { decodeSubtitle, MAX_SUBTITLE_BYTES, type SubtitleTrack } from "../../lib/files/subtitles";
import type { FolderAccess, Node } from "../../lib/files/types";
import { session, type Session } from "../../lib/session";
import { ApiError } from "../../lib/apiError";
import { loadMedia } from "../../lib/media/i18n";
import MediaPlayer from "./MediaPlayer";

// The drive's picker is mocked: it keeps its props so a test can read them and hand back a pick at once, as the real
// picker hands the chosen file. The subtitles module is spied on with its own implementations kept, so a test can read
// the truncated flag a decode was given.
const picker = vi.hoisted(() => ({
  props: null as null | {
    title: string;
    action: string;
    spaces: FolderAccess[];
    startAt?: string;
    accept: (n: Node) => boolean;
    multiple?: boolean;
    onPick: (nodes: Node[]) => void;
    onClose: () => void;
  },
}));
vi.mock("./PickFiles", () => ({
  default: (props: NonNullable<typeof picker.props>) => {
    picker.props = props;
    return null;
  },
}));
vi.mock("../../lib/files/subtitles", { spy: true });

const LINK = { url: "https://content.example/clip.webm" };
const mint = async () => LINK;

class StubCue {
  snapToLines = true;
  line: number | string = 0;
  lineAlign = "start";
  constructor(public startTime: number, public endTime: number, public text: string) {}
}
interface StubTrack {
  kind: string;
  label: string;
  mode: string;
  cues: StubCue[];
  addCue(c: StubCue): void;
}

let made: StubTrack[];

beforeAll(async () => { await loadMedia("en"); });

const who = (id: string): Session => ({ user: { id, email: `${id}@x.test` }, account: null, csrf: `c-${id}`, publicLinks: false }) as unknown as Session;

const TRACKS: SubtitleTrack[] = [
  { label: "clip.vtt", cues: [{ start: 1, end: 25, text: "Hello there" }] },
  { label: "clip.srt", cues: [{ start: 2, end: 26, text: "שלום" }] },
];

const SRT = "1\n00:00:01,000 --> 00:00:02,000\nHi there\n";

function video(): HTMLVideoElement {
  return document.querySelector("video") as HTMLVideoElement;
}
function subsButton(): HTMLElement {
  return screen.getByRole("button", { name: "Subtitles" });
}
// openMenu opens the Subtitles menu and returns it. The popup is destroyed when it closes, so one menu is on the page.
async function openMenu(): Promise<HTMLElement> {
  fireEvent.click(subsButton());
  return screen.findByRole("menu");
}
function itemOf(menu: HTMLElement, name: string): HTMLElement {
  return within(menu).getByText(name).closest("li") as HTMLElement;
}
// timingClick opens the menu, opens its Timing submenu, and clicks the item named.
async function timingClick(name: string): Promise<void> {
  const menu = await openMenu();
  fireEvent.click(within(menu).getByText("Timing").closest(".ant-dropdown-menu-submenu-title") as Element);
  fireEvent.click((await screen.findByText(name)).closest("li") as Element);
}
// sizeClick opens the menu, opens its Size submenu, and clicks the item named.
async function sizeClick(name: string): Promise<void> {
  const menu = await openMenu();
  fireEvent.click(within(menu).getByText("Size").closest(".ant-dropdown-menu-submenu-title") as Element);
  fireEvent.click((await screen.findByText(name)).closest("li") as Element);
}
function fileInput(): HTMLInputElement {
  return screen.getByTestId("media-subs-file") as HTMLInputElement;
}
function loadFile(file: File): void {
  fireEvent.change(fileInput(), { target: { files: [file] } });
}
// renderPlayer draws the player with antd's motion off. jsdom never fires transitionend, so a popup's leave motion would
// never finish and destroyOnHidden would never run; with motion off the popup is destroyed on close, as in a browser.
function renderPlayer(ui: ReactElement) {
  return render(<ConfigProvider theme={{ token: { motion: false } }}>{ui}</ConfigProvider>);
}

beforeEach(() => {
  made = [];
  vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(() => Promise.resolve());
  vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
  Object.defineProperty(HTMLMediaElement.prototype, "addTextTrack", {
    configurable: true,
    value(kind: string, label: string) {
      const t: StubTrack = { kind, label, mode: "hidden", cues: [], addCue(c: StubCue) { t.cues.push(c); } };
      made.push(t);
      return t;
    },
  });
  vi.stubGlobal("VTTCue", StubCue);
  localStorage.clear();
  session.set(null);
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  delete (HTMLMediaElement.prototype as { addTextTrack?: unknown }).addTextTrack;
  Object.defineProperty(document, "fullscreenElement", { configurable: true, value: null });
  localStorage.clear();
  session.set(null);
});

describe("the Subtitles button", () => {
  it("shows for a video with no subtitle files beside it, and never for audio", () => {
    const { unmount } = renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} />);
    expect(subsButton().getAttribute("aria-haspopup")).toBe("menu");
    unmount();
    renderPlayer(<MediaPlayer kind="audio" name="song.mp3" link={LINK} mint={mint} onFail={() => {}} />);
    expect(screen.queryByRole("button", { name: "Subtitles" })).toBeNull();
  });

  it("opens its popup on the stage in full screen, so the menu shows there", async () => {
    const { container } = renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} />);
    const stage = container.querySelector('[data-testid="media-stage"]') as HTMLElement;
    Object.defineProperty(document, "fullscreenElement", { configurable: true, value: stage });
    const menu = await openMenu();
    expect(stage.contains(menu.closest(".ant-dropdown"))).toBe(true);
  });
});

describe("embedded subtitles", () => {
  const embeddedTracks = {
    state: "ready" as const,
    retryAfter: 0,
    tracks: [
      { index: 0, language: "eng", title: "English title", forced: false, default: false, supported: true },
      { index: 1, language: "", title: "Picture Track", forced: false, default: false, supported: false },
    ],
  };

  it("lists supported tracks and disables a picture track", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} embeddedTracks={embeddedTracks} />);
    const menu = await openMenu();
    expect(within(menu).getByText("English (in the file)")).toBeTruthy();
    expect(menu.textContent?.indexOf("clip.vtt")).toBeLessThan(menu.textContent?.indexOf("English (in the file)"));
    const picture = within(menu).getByText("Picture Track (in the file) — not supported").closest("li");
    expect(picture?.getAttribute("aria-disabled")).toBe("true");
  });

  it("uses the translated track number when the file has no language or title", async () => {
    const tracks = { ...embeddedTracks, tracks: [{ index: 3, language: "", title: "", forced: false, default: false, supported: true }] };
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} embeddedTracks={tracks} />);
    expect(within(await openMenu()).getByText("Track 4 (in the file)")).toBeTruthy();
  });

  it("shows the pending metadata row", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} embeddedTracks={{ ...embeddedTracks, state: "pending" }} />);
    const menu = await openMenu();
    expect(within(menu).getByText("Looking for subtitles in the file…").closest("li")?.getAttribute("aria-disabled")).toBe("true");
  });

  it("fetches only after selection, retries 202 and adds returned cues through a text track", async () => {
    const read = vi.fn()
      .mockResolvedValueOnce({ state: "pending", retryAfter: 0.01 } as const)
      .mockResolvedValueOnce({ state: "ready", text: "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nIn file\n" } as const);
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} embeddedTracks={embeddedTracks} embeddedSubtitleOf={read} />);
    const menu = await openMenu();
    expect(read).not.toHaveBeenCalled();
    fireEvent.click(within(menu).getByText("English (in the file)").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2), { timeout: 5000 });
    await waitFor(() => expect(made.some((track) => track.label === "English (in the file)" && track.cues[0]?.text === "In file")).toBe(true));
  });

  it("keeps the most recently picked track selected when the earlier read finishes last", async () => {
    const pendingReads = new Map<number, (result: { state: "ready"; text: string }) => void>();
    const read = vi.fn((index: number) => new Promise<{ state: "ready"; text: string }>((resolve) => pendingReads.set(index, resolve)));
    const tracks = {
      ...embeddedTracks,
      tracks: [
        { index: 0, language: "eng", title: "English title", forced: false, default: false, supported: true },
        { index: 2, language: "heb", title: "Hebrew title", forced: true, default: false, supported: true },
      ],
    };
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} embeddedTracks={tracks} embeddedSubtitleOf={read} />);
    const menu = await openMenu();
    fireEvent.click(within(menu).getByText("English (in the file)").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledWith(0));
    fireEvent.click(within(await screen.findByRole("menu")).getByText("Hebrew (in the file), forced").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledWith(2));

    await act(async () => pendingReads.get(0)?.({ state: "ready", text: "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nEnglish cue\n" }));
    await waitFor(() => expect(made.some((track) => track.cues[0]?.text === "English cue")).toBe(true));
    expect(made.find((track) => track.cues[0]?.text === "English cue")?.mode).toBe("disabled");

    await act(async () => pendingReads.get(2)?.({ state: "ready", text: "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nHebrew cue\n" }));
    await waitFor(() => expect(made.find((track) => track.cues[0]?.text === "Hebrew cue")?.mode).toBe("showing"));
    expect(made.find((track) => track.cues[0]?.text === "English cue")?.mode).toBe("disabled");
  });

  it("clears Preparing when another track is picked while an embedded read is pending", async () => {
    let finish!: (result: { state: "ready"; text: string }) => void;
    const read = vi.fn(() => new Promise<{ state: "ready"; text: string }>((resolve) => { finish = resolve; }));
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} embeddedTracks={embeddedTracks} embeddedSubtitleOf={read} />);
    const menu = await openMenu();
    fireEvent.click(within(menu).getByText("English (in the file)").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledOnce());
    fireEvent.click(itemOf(await screen.findByRole("menu"), "clip.vtt"));
    expect(screen.queryByText("Preparing subtitles…")).toBeNull();

    await act(async () => finish({ state: "ready", text: "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nEmbedded cue\n" }));
    await waitFor(() => expect(made.some((track) => track.cues[0]?.text === "Embedded cue")).toBe(true));
    expect(made.find((track) => track.label === "clip.vtt")?.mode).toBe("showing");
    expect(screen.queryByText("Preparing subtitles…")).toBeNull();
  });

  it("keeps Off selected when an earlier embedded read finishes after Off is picked", async () => {
    let finish!: (result: { state: "ready"; text: string }) => void;
    const read = vi.fn(() => new Promise<{ state: "ready"; text: string }>((resolve) => { finish = resolve; }));
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} embeddedTracks={embeddedTracks} embeddedSubtitleOf={read} />);
    const menu = await openMenu();
    fireEvent.click(within(menu).getByText("English (in the file)").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledOnce());
    fireEvent.click(itemOf(await screen.findByRole("menu"), "Off"));

    await act(async () => finish({ state: "ready", text: "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nEnglish cue\n" }));
    await waitFor(() => expect(made.some((track) => track.cues[0]?.text === "English cue")).toBe(true));
    expect(made.find((track) => track.cues[0]?.text === "English cue")?.mode).toBe("disabled");
    expect(itemOf(await openMenu(), "Off").getAttribute("aria-checked")).toBe("true");
  });

  it("keeps polling pending metadata across renders with new callback identities and stops after ten tries", async () => {
    vi.useFakeTimers();
    const pending = () => Promise.resolve({ state: "pending" as const, tracks: [], retryAfter: 1 });
    const first = vi.fn(pending);
    const second = vi.fn(pending);
    const props = { kind: "video" as const, name: "clip.mkv", link: LINK, mint, onFail: () => {}, embeddedTracks: { ...embeddedTracks, state: "pending" as const, retryAfter: 1 } };
    const view = renderPlayer(<MediaPlayer {...props} embeddedSubtitlesListOf={first} />);
    view.rerender(<ConfigProvider theme={{ token: { motion: false } }}><MediaPlayer {...props} embeddedSubtitlesListOf={second} /></ConfigProvider>);
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
    expect(first).not.toHaveBeenCalled();
    expect(second).toHaveBeenCalledTimes(10);
    vi.useRealTimers();
  });

  it("shows the unreadable notice after a 422 response", async () => {
    const read = vi.fn().mockRejectedValue(new ApiError(422, "unavailable", {}, 0));
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} embeddedTracks={embeddedTracks} embeddedSubtitleOf={read} />);
    const menu = await openMenu();
    fireEvent.click(within(menu).getByText("English (in the file)").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledOnce());
    expect(await screen.findByText("These subtitles could not be read")).toBeTruthy();
  });

  // oneEmbedded is a single supported track at index 1: a read of it can be held open, so a test can pick another
  // choice while it is still being fetched.
  const oneEmbedded = {
    state: "ready" as const,
    retryAfter: 0,
    tracks: [{ index: 1, language: "fra", title: "French title", forced: false, default: false, supported: true }],
  };

  it("keeps a loaded file's track when the embedded read that began before it arrives later", async () => {
    let finish!: (result: { state: "ready"; text: string }) => void;
    const read = vi.fn(() => new Promise<{ state: "ready"; text: string }>((resolve) => { finish = resolve; }));
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} embeddedTracks={oneEmbedded} embeddedSubtitleOf={read} />);
    const menu = await openMenu();
    fireEvent.click(within(menu).getByText("French (in the file)").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledOnce());
    loadFile(new File([SRT], "local.srt"));
    await waitFor(() => expect(made.some((track) => track.label === "local.srt")).toBe(true));

    await act(async () => finish({ state: "ready", text: "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nEmbedded cue\n" }));
    await waitFor(() => expect(made.some((track) => track.cues[0]?.text === "Embedded cue")).toBe(true));
    expect(made.find((track) => track.label === "local.srt")?.mode).toBe("showing");
    expect(made.find((track) => track.label === "French (in the file)")?.mode).toBe("disabled");
  });

  it("keeps a loaded file from replacing an embedded track picked while the file was being read", async () => {
    let finishFile!: (bytes: ArrayBuffer) => void;
    const file = new File([SRT], "slow.srt");
    vi.spyOn(file, "slice").mockReturnValue({
      arrayBuffer: () => new Promise<ArrayBuffer>((resolve) => { finishFile = resolve; }),
    } as unknown as Blob);
    let finishEmbedded!: (result: { state: "ready"; text: string }) => void;
    const read = vi.fn(() => new Promise<{ state: "ready"; text: string }>((resolve) => { finishEmbedded = resolve; }));
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} embeddedTracks={oneEmbedded} embeddedSubtitleOf={read} />);
    loadFile(file);
    fireEvent.click(within(await openMenu()).getByText("French (in the file)").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledOnce());

    await act(async () => finishEmbedded({ state: "ready", text: "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nEmbedded cue\n" }));
    await waitFor(() => expect(made.find((track) => track.cues[0]?.text === "Embedded cue")?.mode).toBe("showing"));

    await act(async () => finishFile(new TextEncoder().encode(SRT).buffer));
    await waitFor(() => expect(made.some((track) => track.label === "slow.srt")).toBe(true));
    expect(made.find((track) => track.cues[0]?.text === "Embedded cue")?.mode).toBe("showing");
    expect(made.find((track) => track.label === "slow.srt")?.mode).toBe("disabled");
  });

  it("re-picking a track that is still being fetched prepares it again, shows it when it arrives, and fetches it once", async () => {
    let finish!: (result: { state: "ready"; text: string }) => void;
    const read = vi.fn(() => new Promise<{ state: "ready"; text: string }>((resolve) => { finish = resolve; }));
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} embeddedTracks={oneEmbedded} embeddedSubtitleOf={read} />);
    const menu = await openMenu();
    fireEvent.click(within(menu).getByText("French (in the file)").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledOnce());
    fireEvent.click(itemOf(await screen.findByRole("menu"), "Off"));
    fireEvent.click(itemOf(await openMenu(), "French (in the file)"));
    expect(await screen.findByText("Preparing subtitles…")).toBeTruthy();

    await act(async () => finish({ state: "ready", text: "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nFrench cue\n" }));
    await waitFor(() => expect(made.find((track) => track.cues[0]?.text === "French cue")?.mode).toBe("showing"));
    expect(read).toHaveBeenCalledOnce();
  });

  it("shows no notice for an embedded read that arrives with no cues after another track was picked", async () => {
    const finishes = new Map<number, (result: { state: "ready"; text: string }) => void>();
    const read = vi.fn((index: number) => new Promise<{ state: "ready"; text: string }>((resolve) => finishes.set(index, resolve)));
    const two = {
      ...oneEmbedded,
      tracks: [...oneEmbedded.tracks, { index: 2, language: "spa", title: "Spanish title", forced: false, default: false, supported: true }],
    };
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} embeddedTracks={two} embeddedSubtitleOf={read} />);
    const menu = await openMenu();
    fireEvent.click(within(menu).getByText("French (in the file)").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledWith(1));
    fireEvent.click(within(await screen.findByRole("menu")).getByText("Spanish (in the file)").closest("li") as Element);
    await waitFor(() => expect(read).toHaveBeenCalledWith(2));

    await act(async () => finishes.get(1)?.({ state: "ready", text: "not a subtitle file" }));
    expect(screen.queryByText("These subtitles could not be read")).toBeNull();
  });
});

describe("chapters", () => {
  it("uses Chapter n for untitled chapters and offers jumps in the More menu", async () => {
    const jumpTo = [{ start: 0, end: 10, title: "" }, { start: 10, end: 20, title: "Second" }];
    renderPlayer(<MediaPlayer kind="video" name="clip.mkv" link={LINK} mint={mint} onFail={() => {}} chapters={{ state: "ready", retryAfter: 0, chapters: jumpTo }} />);
    fireEvent.click(screen.getByRole("button", { name: "More options" }));
    const chapterMenu = await screen.findByText("Chapters");
    fireEvent.mouseEnter(chapterMenu.closest(".ant-dropdown-menu-submenu-title") as HTMLElement);
    expect(await screen.findByText("Chapter 1 · 0:00")).toBeTruthy();
    const second = screen.getByText("Second · 0:10").closest("li") as Element;
    fireEvent.click(second);
    await waitFor(() => expect(video().currentTime).toBe(10));
  });
});

describe("the tracks in the menu", () => {
  it("lists Off and each track, and picking one shows it and disables the others", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} />);
    expect(made.map((t) => t.mode)).toEqual(["disabled", "disabled"]);
    const menu = await openMenu();
    const off = itemOf(menu, "Off");
    const a = itemOf(menu, "clip.vtt");
    const b = itemOf(menu, "clip.srt");
    expect(off.getAttribute("role")).toBe("menuitemradio");
    expect(a.getAttribute("role")).toBe("menuitemradio");
    expect(off.getAttribute("aria-checked")).toBe("true");
    expect(a.getAttribute("aria-checked")).toBe("false");
    expect(b.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(a);
    await waitFor(() => expect(made[0].mode).toBe("showing"));
    expect(made[1].mode).toBe("disabled");
    const again = await openMenu();
    expect(itemOf(again, "clip.vtt").getAttribute("aria-checked")).toBe("true");
    expect(itemOf(again, "Off").getAttribute("aria-checked")).toBe("false");
    fireEvent.click(itemOf(again, "Off"));
    await waitFor(() => expect(made[0].mode).toBe("disabled"));
  });
});

describe("a file from this device", () => {
  it("adds a track named after the file, shows it at once, and makes no request", async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal("fetch", fetchSpy);
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} />);
    loadFile(new File([SRT], "local.srt", { type: "application/x-subrip" }));
    await waitFor(() => expect(made).toHaveLength(3));
    expect(made[2].label).toBe("local.srt");
    expect(made[2].mode).toBe("showing");
    expect(made[0].mode).toBe("disabled");
    expect(made[2].cues[0].text).toBe("Hi there");
    expect(fetchSpy).not.toHaveBeenCalled();
    // Beside files first, then the device's file, and the device's file is the checked one.
    const menu = await openMenu();
    const radios = within(menu).getAllByRole("menuitemradio");
    expect(radios.map((r) => r.textContent?.trim())).toEqual(["Off", "clip.vtt", "clip.srt", "local.srt"]);
    expect(radios[3].getAttribute("aria-checked")).toBe("true");
  });

  it("shows the note and adds nothing for a file with no cues", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} />);
    loadFile(new File(["not a subtitle file"], "empty.srt"));
    expect(await screen.findByText("No subtitles were found in that file")).toBeTruthy();
    expect(made).toHaveLength(0);
    // A file with cues after it clears the note and adds its track.
    loadFile(new File([SRT], "local.srt"));
    await waitFor(() => expect(made).toHaveLength(1));
    expect(screen.queryByText("No subtitles were found in that file")).toBeNull();
  });

  it("reads a file over the limit only up to the limit", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} />);
    const big = new File([SRT + "\n" + "x".repeat(MAX_SUBTITLE_BYTES)], "big.srt");
    expect(big.size).toBeGreaterThan(MAX_SUBTITLE_BYTES);
    const slice = vi.spyOn(big, "slice");
    loadFile(big);
    await waitFor(() => expect(made).toHaveLength(1));
    expect(slice).toHaveBeenCalledWith(0, MAX_SUBTITLE_BYTES);
    expect(made[0].cues[0].text).toBe("Hi there");
  });
});

describe("the timing offset", () => {
  it("Later 0.1 s twice moves every cue of every track by +0.2 and writes it under the node's key", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    await timingClick("Later 0.1 s");
    await timingClick("Later 0.1 s");
    expect(made[0].cues[0].startTime).toBeCloseTo(1.2, 5);
    expect(made[0].cues[0].endTime).toBeCloseTo(25.2, 5);
    expect(made[1].cues[0].startTime).toBeCloseTo(2.2, 5);
    expect(made[1].cues[0].endTime).toBeCloseTo(26.2, 5);
    expect(localStorage.getItem("selfcloud.subtitleOffset.visitor.node-1")).toBe("0.2");
  });

  it("applies the saved offset when the same node opens again, and not to another node", async () => {
    localStorage.setItem("selfcloud.subtitleOffset.visitor.node-1", "0.2");
    const first = renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    expect(made[0].cues[0].startTime).toBeCloseTo(1.2, 5);
    expect(made[0].cues[0].endTime).toBeCloseTo(25.2, 5);
    first.unmount();
    made = [];
    renderPlayer(<MediaPlayer kind="video" name="other.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-2" />);
    expect(made[0].cues[0].startTime).toBe(1);
    expect(made[0].cues[0].endTime).toBe(25);
  });

  it("clamps at +60 and -60, and a cue never starts below 0", async () => {
    localStorage.setItem("selfcloud.subtitleOffset.visitor.node-1", "59.9");
    const first = renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    await timingClick("Later 0.1 s");
    expect(localStorage.getItem("selfcloud.subtitleOffset.visitor.node-1")).toBe("60");
    await timingClick("Later 0.1 s");
    expect(localStorage.getItem("selfcloud.subtitleOffset.visitor.node-1")).toBe("60");
    first.unmount();
    made = [];
    localStorage.setItem("selfcloud.subtitleOffset.visitor.node-1", "-60");
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    expect(made[0].cues[0].startTime).toBe(0);
    expect(made[0].cues[0].endTime).toBe(0);
    await timingClick("Earlier 0.1 s");
    expect(localStorage.getItem("selfcloud.subtitleOffset.visitor.node-1")).toBe("-60");
  });

  it("Reset writes 0 and puts every cue back at its own time", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    await timingClick("Later 0.1 s");
    await timingClick("Reset");
    expect(localStorage.getItem("selfcloud.subtitleOffset.visitor.node-1")).toBe("0");
    expect(made[0].cues[0].startTime).toBe(1);
    expect(made[0].cues[0].endTime).toBe(25);
  });

  it("shows the offset in the Timing submenu's first item, disabled", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    await timingClick("Later 0.1 s");
    const menu = await openMenu();
    fireEvent.click(within(menu).getByText("Timing").closest(".ant-dropdown-menu-submenu-title") as Element);
    const shown = (await screen.findByText("Offset +0.1 s")).closest("li") as HTMLElement;
    expect(shown.getAttribute("aria-disabled")).toBe("true");
  });

  it("without a node key the offset lasts for this viewing only", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} />);
    await timingClick("Later 0.1 s");
    expect(made[0].cues[0].startTime).toBeCloseTo(1.1, 5);
    expect(localStorage.getItem("selfcloud.subtitleOffset.visitor.node-1")).toBeNull();
  });

  it("keeps an offset private to the person who wrote it", async () => {
    session.set(who("a"));
    const first = renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    await timingClick("Later 0.1 s");
    expect(localStorage.getItem("selfcloud.subtitleOffset.a.node-1")).toBe("0.1");
    first.unmount();

    made = [];
    session.set(who("b"));
    const second = renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    expect(made[0].cues[0].startTime).toBe(1);
    second.unmount();

    made = [];
    session.set(null);
    const visitor = renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    expect(made[0].cues[0].startTime).toBe(1);
    visitor.unmount();

    made = [];
    session.set(who("a"));
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    expect(made[0].cues[0].startTime).toBeCloseTo(1.1, 5);
  });
});

describe("the size", () => {
  it("Large sets media-cue-l and saves under the person's key; a second person keeps their own", async () => {
    session.set(who("a"));
    const first = renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} />);
    expect(video().className).toContain("media-cue-m");
    await sizeClick("Large");
    expect(video().className).toContain("media-cue-l");
    expect(localStorage.getItem("selfcloud.subtitleSize.a")).toBe("l");
    first.unmount();
    session.set(who("b"));
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} />);
    expect(video().className).toContain("media-cue-m");
    expect(video().className).not.toContain("media-cue-l");
    await sizeClick("Small");
    expect(video().className).toContain("media-cue-s");
    expect(localStorage.getItem("selfcloud.subtitleSize.b")).toBe("s");
    expect(localStorage.getItem("selfcloud.subtitleSize.a")).toBe("l");
  });

  it("a visitor's size is kept under the visitor key", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} />);
    await sizeClick("Large");
    expect(localStorage.getItem("selfcloud.subtitleSize.visitor")).toBe("l");
  });

  it("the chosen size is the checked one in the Size submenu", async () => {
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} />);
    const menu = await openMenu();
    fireEvent.click(within(menu).getByText("Size").closest(".ant-dropdown-menu-submenu-title") as Element);
    const medium = (await screen.findByText("Medium")).closest("li") as HTMLElement;
    expect(medium.getAttribute("role")).toBe("menuitemradio");
    expect(medium.getAttribute("aria-checked")).toBe("true");
    expect((screen.getByText("Large").closest("li") as HTMLElement).getAttribute("aria-checked")).toBe("false");
  });
});

describe("a storage that throws", () => {
  it("still applies the size and the offset for this page", async () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} tracks={TRACKS} subtitleKey="node-1" />);
    await sizeClick("Large");
    expect(video().className).toContain("media-cue-l");
    await timingClick("Later 0.1 s");
    expect(made[0].cues[0].startTime).toBeCloseTo(1.1, 5);
  });
});

// A subtitle file from the drive: the Choose item opens the lazy picker, and the picked file is read through the
// driveSubtitles read, decoded and parsed exactly as a device file, becoming a track named after it. The session guard
// (decision 222) keeps a read from going out, and an answer from landing, once the session has changed.
const DRIVE_VTT = "WEBVTT\n\n00:00:01.000 --> 00:00:25.000\nFrom the drive\n";

const driveSpaces: FolderAccess[] = [
  { id: "f1", name: "My files", kind: "personal", access: "write", role: "manager", members_only: false, sharing_managers_only: false, no_download_for_viewers: false, allow_links: false },
];

function driveNode(name: string, size = 64): Node {
  return {
    id: "drive-sub",
    folder_id: "f1",
    parent_id: null,
    name,
    kind: "file",
    size,
    mime_type: "text/vtt",
    created_at: "2026-10-01T00:00:00Z",
    modified_at: "2026-10-01T00:00:00Z",
    no_download: false,
    editors_can_share: false,
  };
}

describe("a subtitle file from the drive", () => {
  const read = vi.fn();
  const drive = { spaces: driveSpaces, startAt: "f1", read };

  beforeEach(() => {
    picker.props = null;
    read.mockReset();
    vi.mocked(decodeSubtitle).mockClear();
  });

  // openPicker presses the Choose item and waits for the lazy picker's props; pick hands back the chosen file as the
  // picker's Use does.
  async function openPicker(): Promise<void> {
    const menu = await openMenu();
    fireEvent.click(itemOf(menu, "Choose from my files…"));
    await waitFor(() => expect(picker.props).not.toBeNull());
  }
  function pick(node: Node): void {
    const p = picker.props;
    if (!p) throw new Error("the picker is not open");
    act(() => p.onPick([node]));
  }

  it("shows the Choose item right after Load only with driveSubtitles, and opens the single picker on the video's space", async () => {
    const { unmount } = renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} driveSubtitles={drive} />);
    expect(picker.props).toBeNull();
    const menu = await openMenu();
    const load = itemOf(menu, "Load from this device…");
    const choose = itemOf(menu, "Choose from my files…");
    expect(load.nextElementSibling).toBe(choose);
    fireEvent.click(choose);
    await waitFor(() => expect(picker.props).not.toBeNull());
    const p = picker.props;
    expect(p?.title).toBe("Choose subtitles");
    expect(p?.action).toBe("Use");
    expect(p?.spaces).toBe(driveSpaces);
    expect(p?.startAt).toBe("f1");
    expect(p?.multiple).toBeFalsy();
    expect(p?.accept(driveNode("a.SRT"))).toBe(true);
    expect(p?.accept(driveNode("b.VtT"))).toBe(true);
    expect(p?.accept(driveNode("c.txt"))).toBe(false);
    expect(p?.accept(driveNode("d.srtx"))).toBe(false);
    unmount();
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} />);
    const plain = await openMenu();
    expect(within(plain).queryByText("Choose from my files…")).toBeNull();
    expect(within(plain).getByText("Load from this device…")).toBeTruthy();
  });

  it("has no Subtitles button on audio, even with driveSubtitles", () => {
    renderPlayer(<MediaPlayer kind="audio" name="song.mp3" link={LINK} mint={mint} onFail={() => {}} driveSubtitles={drive} />);
    expect(screen.queryByRole("button", { name: "Subtitles" })).toBeNull();
  });

  it("reads the picked file once and shows its track named after the file at once", async () => {
    read.mockResolvedValue(new Response(DRIVE_VTT, { status: 200 }));
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} driveSubtitles={drive} />);
    await openPicker();
    pick(driveNode("drive.vtt"));
    await waitFor(() => expect(made).toHaveLength(1));
    expect(read).toHaveBeenCalledTimes(1);
    expect(read).toHaveBeenCalledWith(expect.objectContaining({ id: "drive-sub", name: "drive.vtt" }));
    expect(made[0].label).toBe("drive.vtt");
    expect(made[0].mode).toBe("showing");
    expect(made[0].cues[0].text).toBe("From the drive");
    const menu = await openMenu();
    expect(itemOf(menu, "drive.vtt").getAttribute("aria-checked")).toBe("true");
    expect(screen.queryByText("No subtitles were found in that file")).toBeNull();
  });

  it("a 206 answer works like a 200", async () => {
    read.mockResolvedValue(new Response(DRIVE_VTT, { status: 206 }));
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} driveSubtitles={drive} />);
    await openPicker();
    pick(driveNode("drive.vtt"));
    await waitFor(() => expect(made).toHaveLength(1));
    expect(made[0].label).toBe("drive.vtt");
    expect(made[0].mode).toBe("showing");
    expect(made[0].cues[0].text).toBe("From the drive");
  });

  it("shows the note and adds nothing when the file holds no cues", async () => {
    read.mockResolvedValue(new Response("not a subtitle file", { status: 200 }));
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} driveSubtitles={drive} />);
    await openPicker();
    pick(driveNode("empty.vtt"));
    expect(await screen.findByText("No subtitles were found in that file")).toBeTruthy();
    expect(made).toHaveLength(0);
  });

  it("shows the note and adds nothing when the answer is not 200 or 206", async () => {
    read.mockResolvedValue(new Response(DRIVE_VTT, { status: 404 }));
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} driveSubtitles={drive} />);
    await openPicker();
    pick(driveNode("drive.vtt"));
    expect(await screen.findByText("No subtitles were found in that file")).toBeTruthy();
    expect(made).toHaveLength(0);
    expect(read).toHaveBeenCalledTimes(1);
  });

  it("shows the note and adds nothing when the read throws", async () => {
    read.mockRejectedValue(new Error("down"));
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} driveSubtitles={drive} />);
    await openPicker();
    pick(driveNode("drive.vtt"));
    expect(await screen.findByText("No subtitles were found in that file")).toBeTruthy();
    expect(made).toHaveLength(0);
  });

  it("a file over the cap is decoded with the truncated flag, its first bytes only", async () => {
    read.mockResolvedValue(new Response(DRIVE_VTT + "\n" + "x".repeat(MAX_SUBTITLE_BYTES), { status: 206 }));
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} driveSubtitles={drive} />);
    await openPicker();
    pick(driveNode("big.vtt", MAX_SUBTITLE_BYTES + 100));
    await waitFor(() => expect(made).toHaveLength(1));
    const call = vi.mocked(decodeSubtitle).mock.calls.at(-1);
    expect(call?.[1]).toBe("en");
    expect(call?.[2]).toBe(true);
    expect((call?.[0] as Uint8Array).length).toBe(MAX_SUBTITLE_BYTES);
    expect(made[0].cues[0].text).toBe("From the drive");
  });

  it("sends no read when the session ended before the pick", async () => {
    session.set(who("a"));
    read.mockResolvedValue(new Response(DRIVE_VTT, { status: 200 }));
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} driveSubtitles={drive} />);
    await openPicker();
    act(() => session.set(null));
    pick(driveNode("drive.vtt"));
    await act(async () => {
      await Promise.resolve();
    });
    expect(read).not.toHaveBeenCalled();
    expect(made).toHaveLength(0);
    expect(screen.queryByText("No subtitles were found in that file")).toBeNull();
  });

  it("drops an answer that arrives after the session ended: no track, no note", async () => {
    session.set(who("a"));
    let answer: (r: Response) => void = () => {};
    read.mockImplementation(() => new Promise<Response>((resolve) => (answer = resolve)));
    renderPlayer(<MediaPlayer kind="video" name="clip.webm" link={LINK} mint={mint} onFail={() => {}} driveSubtitles={drive} />);
    await openPicker();
    pick(driveNode("drive.vtt"));
    await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
    act(() => session.set(null));
    await act(async () => {
      answer(new Response(DRIVE_VTT, { status: 200 }));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(made).toHaveLength(0);
    expect(screen.queryByText("No subtitles were found in that file")).toBeNull();
  });
});
