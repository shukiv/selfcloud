// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useRef, useState, type FocusEvent, type ReactNode } from "react";
import { ConfigProvider, Dropdown, Select, Slider, theme as antdTheme, type MenuProps } from "antd";
import type { MenuItemType } from "antd/es/menu/interface";
import { Airplay, Captions, Cast, Check, Maximize, Minimize, Pause, PictureInPicture2, Play, SkipBack, SkipForward } from "lucide-react";
import IconButton from "../IconButton";
import MediaExtras from "./MediaExtras";
import MediaVolume from "./MediaVolume";
import CastButton from "./CastButton";
import Lyrics from "./Lyrics";
import { useTagState } from "./TagCover";
import { useRemotePlayback } from "./useRemotePlayback";
import { useT } from "../../lib/i18n";
import { useMT } from "../../lib/media/i18n";
import { readNonce } from "../../csp/nonce";
import { usePaletteOrLight } from "../../theme/theme";
import { playerBox } from "../../lib/files/playerBox";
import type { SubtitleSize } from "./MediaPlayer";
import type { Marks } from "../../lib/files/bookmarks";
import type { Frames } from "../../lib/files/frame";
import type { Playback } from "../../lib/files/media";
import type { MediaChapter } from "../../lib/files/api";
import type { EmbeddedSubtitleList, EmbeddedSubtitleTrack } from "../../lib/files/api";
import type { LyricsGetter } from "../../lib/media/api";
import {
  HIDE_MS,
  SPEEDS,
  refusedPlay,
  VOLUME_STEP,
  bufferedEnd,
  clamp,
  formatTime,
  ignoredTarget,
  keyCommand,
  playerPrefs,
  saveVolumePrefs,
  type Command,
} from "../../lib/files/mediaKeys";

// MediaControls is the player's own control bar, in place of the browser's. It reads the element's state from the
// element's events and changes the element; it keeps no media state of its own beyond what the screen shows. The bar
// reads left to right in every language (dir="ltr" on the bar, and its labels are translated).
// On a video the bar hides while the video plays, and comes back on a pointer move or when keyboard focus is in it. It
// never hides while focus is in it. Audio shows its bar always, since there is no picture to uncover.
// The keys are read at the window, and a key typed into a field, or aimed at a control that takes it, is left alone
// (ignoredTarget). The volume, the mute and the speed are the person's choice and are kept for the next file (playerPrefs).

export interface Nav {
  next: () => void;
  previous: () => void;
}

// WebkitVideo is a video element with the iPhone's full screen, which is not in the standard type.
type WebkitVideo = HTMLVideoElement & { webkitEnterFullscreen?: () => void };

interface Snap {
  playing: boolean;
  time: number;
  duration: number;
  buffered: number;
  volume: number;
  muted: boolean;
  rate: number;
  full: boolean;
  pip: boolean;
}

// REPEATS are the commands a held key repeats: the seeks and the volume. The others act once per press.
const REPEATS = new Set<Command>(["back10", "forward10", "back5", "forward5", "volumeUp", "volumeDown"]);
const isSpace = (key: string) => key === " " || key === "Spacebar";

// SubRadioItem is a menu item of the radio kind (Off, a track, a size): it carries its role and its checked state, which
// the menu's own types do not name.
type SubRadioItem = MenuItemType & { role: "menuitemradio"; "aria-checked": boolean };

// formatOffset writes the timing offset with its sign and one decimal: +0.3, -0.2, 0.0.
const formatOffset = (v: number) => `${v > 0 ? "+" : ""}${v.toFixed(1)}`;

const EMPTY: Snap = { playing: false, time: 0, duration: 0, buffered: 0, volume: 1, muted: false, rate: 1, full: false, pip: false };

// The events that change what the bar shows.
const EVENTS = [
  "play",
  "pause",
  "ended",
  "timeupdate",
  "durationchange",
  "loadedmetadata",
  "progress",
  "volumechange",
  "ratechange",
  "seeked",
  "emptied",
  "enterpictureinpicture",
  "leavepictureinpicture",
];

interface Props {
  media: Playback | null;
  cast?: React.ComponentProps<typeof CastButton>;
  fileKey?: string;
  kind: "video" | "audio";
  // stage is the element that goes full screen: the video with its bar, so the bar stays on the screen.
  stage: HTMLElement | null;
  // nav, when there is a playlist, adds Previous and Next to the bar.
  nav?: Nav;
  // needPress says the browser refused to play for want of a press: the bar says so. onNeedPress sets or clears it.
  needPress?: boolean;
  onNeedPress?: (v: boolean) => void;
  // subtitles is the video's Subtitles menu: the tracks' labels, which one shows (-1 for none) and the pick; a file from
  // this device; a file from the drive (onChoose, when the player is given one); the timing offset of every cue; and the
  // person's cue size. Every video has the menu, audio none.
  subtitles?: {
    labels: string[];
    baseCount?: number;
    active: number;
    onPick: (i: number) => void;
    onLoad: (file: File) => void;
    onChoose?: () => void;
    offset: number;
    onOffset: (next: number) => void;
    size: SubtitleSize;
    onSize: (s: SubtitleSize) => void;
    embedded?: Array<EmbeddedSubtitleTrack & { displayLabel: string }>;
    embeddedState?: EmbeddedSubtitleList["state"];
    embeddedLoaded?: Record<number, number>;
    preparing?: number;
    notice?: boolean;
    onPickEmbedded?: (index: number) => void;
  };
  // active says whether the keys are read here. A player kept for audio alone, with its viewer closed, reads none.
  active?: boolean;
  // keysInBox says the player sits in the session's box on the Media page (decision 186): a key aimed outside the box is
  // the page's, not the player's. The body is the exception, where a page shortcut lands with no target of its own.
  keysInBox?: boolean;
  // phone says the album-page layout is on (mp7): the bar keeps only its seek row, and the large transport and the actions
  // are drawn by MediaPhone instead. The bar never fades at phone width, since its seek row is always in view. A share page
  // and every wider window leave this false and keep the whole bar.
  phone?: boolean;
  // marks, when the signed-in person may keep bookmarks (decision 218), draws a tick per bookmark on the seek bar and gives
  // the More menu its Add a bookmark and Bookmarks items. A share link and an impersonated session get none.
  marks?: Marks;
  // frames, when the signed-in person may keep a frame in their own My files (decision 231), gives the More menu its
  // Save frame item on a video. A share link, an impersonated session and a person without a personal space get none.
  frames?: Frames;
  // lyrics, when the signed-in person may read lyrics (mu3b), gives an audio file whose tags say it has lyrics the
  // Lyrics button and its panel. Share pages and impersonated sessions are given none (see LyricsGetter).
  lyrics?: LyricsGetter;
  chapters?: MediaChapter[];
}

export default function MediaControls({ media, cast, fileKey, kind, stage, nav, needPress = false, onNeedPress, subtitles, active = true, keysInBox = false, phone = false, marks, frames, lyrics, chapters = [] }: Props) {
  const { t } = useT();
  const { t: mt } = useMT();
  // The tags of the file on the bar (decision 56): an audio file's has_lyrics decides whether the Lyrics button shows.
  const tags = useTagState(fileKey ?? "");
  const remotePlayback = useRemotePlayback(cast?.local ?? media);
  const p = usePaletteOrLight();
  const [snap, setSnap] = useState<Snap>(EMPTY);
  // drag is the seek position while the person drags the bar; the element moves when the drag ends.
  const [drag, setDrag] = useState<number | null>(null);
  const [shown, setShown] = useState(true);
  const [subsVisible, setSubsVisible] = useState(false);
  const root = useRef<HTMLDivElement | null>(null);
  const within = useRef(false);
  // pointed says a press landed on the bar and its focus has not come yet. A press gives a button the focus on a phone,
  // but that is not keyboard focus, so the bar still hides; only focus that came from the keyboard keeps it shown.
  const pointed = useRef(false);
  const playingRef = useRef(false);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const navRef = useRef(nav);
  navRef.current = nav;
  const needRef = useRef(onNeedPress);
  needRef.current = onNeedPress;
  // swallowSpaceUp is set by a Space the player took on its keydown, until that Space's keyup comes.
  const swallowSpaceUp = useRef(false);
  // fileInput is the hidden picker of the Subtitles menu's "Load from this device"; subsOpen says its menu is open, which
  // keeps the bar shown while the person reads it, as focus in the bar does.
  const fileInput = useRef<HTMLInputElement | null>(null);
  const subsOpen = useRef(false);
  const keepSubsOpen = useRef(false);
  const preparingSeen = useRef(false);

  // read copies the element's state into the bar, and the volume and mute into the player's preferences. Only a
  // change of volume or mute is written to the browser's storage: the time and the other events are read without a write.
  const read = (m: Playback) => {
    const changed = m.volume !== playerPrefs.volume || m.muted !== playerPrefs.muted;
    playerPrefs.volume = m.volume;
    playerPrefs.muted = m.muted;
    if (changed) saveVolumePrefs();
    setSnap({
      playing: !m.paused && !m.ended,
      time: m.currentTime,
      duration: Number.isFinite(m.duration) ? m.duration : 0,
      buffered: bufferedEnd(m.buffered, m.currentTime),
      volume: m.volume,
      muted: m.muted,
      rate: m.playbackRate,
      full: stage !== null && document.fullscreenElement === stage,
      pip: m instanceof HTMLMediaElement && document.pictureInPictureElement === m,
    });
  };

  useEffect(() => {
    if (!media) return;
    // A new file takes the volume, mute and speed the person last chose.
    media.volume = playerPrefs.volume;
    media.muted = playerPrefs.muted;
    media.playbackRate = playerPrefs.rate;
    const on = () => read(media);
    // The file has started: a note that the browser waited for a press is no longer true.
    const started = () => needRef.current?.(false);
    for (const e of EVENTS) media.addEventListener(e, on);
    media.addEventListener("play", started);
    document.addEventListener("fullscreenchange", on);
    read(media);
    return () => {
      for (const e of EVENTS) media.removeEventListener(e, on);
      media.removeEventListener("play", started);
      document.removeEventListener("fullscreenchange", on);
    };
    // read is rebuilt on each render, and only the element and the stage it reads matter here.
  }, [media, stage]);

  playingRef.current = snap.playing;

  const clearTimer = () => {
    if (timer.current !== null) clearTimeout(timer.current);
    timer.current = null;
  };
  // wake shows the bar, and on a playing video starts the count to hide it again. An open Subtitles menu keeps it shown:
  // the menu's focus is in its popup, outside the bar, and the bar must not fade under it.
  const wake = () => {
    setShown(true);
    clearTimer();
    if (kind === "video" && playingRef.current && !within.current && !subsOpen.current) {
      timer.current = setTimeout(() => {
        // Keyboard focus that came into the bar while the count ran keeps it shown.
        if (playingRef.current && !within.current) setShown(false);
      }, HIDE_MS);
    }
  };

  // A change of play state shows the bar: a paused video keeps it, a playing one counts to hide it.
  useEffect(() => {
    wake();
    // wake reads only refs and the kind, which the dependencies below cover.
  }, [snap.playing, kind]);

  // A pointer move or press on the picture shows the bar.
  useEffect(() => {
    if (!stage) return;
    const show = () => wake();
    stage.addEventListener("pointermove", show);
    stage.addEventListener("pointerdown", show);
    return () => {
      stage.removeEventListener("pointermove", show);
      stage.removeEventListener("pointerdown", show);
      clearTimer();
    };
  }, [stage, kind]);

  useEffect(() => () => clearTimer(), []);

  // The bar's height, published on the stage so the no-subtitles note can sit just above the bar (the bar overlays the
  // picture's foot, so a note in the flow there would be covered by it). A ResizeObserver keeps it right on a finger.
  useEffect(() => {
    const bar = root.current;
    if (kind !== "video" || !stage || !bar) return;
    const publish = () => stage.style.setProperty("--media-bar-h", `${bar.offsetHeight}px`);
    publish();
    const ro = new ResizeObserver(publish);
    ro.observe(bar);
    return () => {
      ro.disconnect();
      stage.style.removeProperty("--media-bar-h");
    };
  }, [stage, kind]);

  const seek = (m: Playback, to: number) => {
    const end = Number.isFinite(m.duration) ? m.duration : Infinity;
    m.currentTime = clamp(to, 0, end);
  };

  const togglePlay = (m: Playback) => {
    if (m.paused) m.play().catch((err: unknown) => onNeedPress?.(refusedPlay(err)));
    else m.pause();
  };

  // toggleFull puts the stage (the picture with its bar) in full screen. Where the page cannot do that, as on iPhone, the
  // video takes the system's own full screen, which the browser provides for a video element alone.
  const toggleFull = () => {
    if (document.fullscreenElement) {
      void document.exitFullscreen().catch(() => undefined);
    } else if (stage && typeof stage.requestFullscreen === "function") {
      void stage.requestFullscreen().catch(() => undefined);
    } else if (media && kind === "video" && typeof (media as WebkitVideo).webkitEnterFullscreen === "function") {
      (media as WebkitVideo).webkitEnterFullscreen?.();
    }
  };

  const togglePip = () => {
    if (!media) return;
    if (document.pictureInPictureElement) {
      void document.exitPictureInPicture().catch(() => undefined);
    } else if (kind === "video" && typeof (media as HTMLVideoElement).requestPictureInPicture === "function") {
      void (media as HTMLVideoElement).requestPictureInPicture().catch(() => undefined);
    }
  };

  // run does what a key or a button asks. It reads the element when the key comes, so it sees the current state.
  const run = (cmd: Command) => {
    const m = media;
    if (!m) return;
    switch (cmd) {
      case "toggle":
        togglePlay(m);
        break;
      case "back10":
        seek(m, m.currentTime - 10);
        break;
      case "forward10":
        seek(m, m.currentTime + 10);
        break;
      case "back5":
        seek(m, m.currentTime - 5);
        break;
      case "forward5":
        seek(m, m.currentTime + 5);
        break;
      case "volumeUp":
        m.volume = clamp(m.volume + VOLUME_STEP, 0, 1);
        m.muted = false;
        break;
      case "volumeDown":
        m.volume = clamp(m.volume - VOLUME_STEP, 0, 1);
        break;
      case "mute":
        m.muted = !m.muted;
        break;
      case "fullscreen":
        if (kind === "video") toggleFull();
        break;
      case "next":
        navRef.current?.next();
        break;
      case "previous":
        navRef.current?.previous();
        break;
    }
    // The bar and the preferences follow the change at once, not only when the element reports it.
    read(m);
  };

  // The window reads the keys. The handler is rebuilt when the element changes, so it always acts on the current one.
  useEffect(() => {
    if (!media || !active) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented) return;
      if (keysInBox && e.target !== document.body && !(e.target instanceof Node && playerBox().contains(e.target))) return;
      if (e.shiftKey && !e.altKey && !e.ctrlKey && !e.metaKey && !ignoredTarget(e.target, e.key) && (e.key.toLowerCase() === "n" || e.key.toLowerCase() === "p")) {
        if (chapters.length > 0) {
          const index = e.key.toLowerCase() === "n"
            ? chapters.findIndex((c) => c.start > media.currentTime + 0.25)
            : chapters.reduce((prev, c, i) => c.start < media.currentTime - 0.25 ? i : prev, -1);
          if (index >= 0) {
            e.preventDefault();
            seek(media, chapters[index].start);
            return;
          }
        }
      }
      const cmd = keyCommand(e);
      if (cmd === null || ignoredTarget(e.target, e.key)) return;
      e.preventDefault();
      // A key held down repeats. Seeks and volume follow the repeat; a toggle, a fullscreen or mute, and a step to another
      // file do once per press, so holding the key does not toggle or step over and over. The repeat is consumed here.
      if (e.repeat && !REPEATS.has(cmd)) return;
      if (isSpace(e.key)) swallowSpaceUp.current = true;
      wake();
      run(cmd);
    };
    // A Space the player took on its keydown is taken on its keyup too: a browser that clicks the focused button on the
    // keyup (Firefox does, Chrome does not) would otherwise press the button the pointer last hit.
    const onKeyUp = (e: KeyboardEvent) => {
      if (!isSpace(e.key) || !swallowSpaceUp.current) return;
      swallowSpaceUp.current = false;
      e.preventDefault();
    };
    window.addEventListener("keydown", onKey);
    window.addEventListener("keyup", onKeyUp);
    return () => {
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("keyup", onKeyUp);
    };
    // run and wake read the element, the kind and the stage, which are the dependencies here.
  }, [media, kind, stage, active, keysInBox, chapters]);

  const onPointerDown = () => {
    pointed.current = true;
    // The focus a press gives comes in the same task. A press whose focus never comes is not held for a later key press.
    setTimeout(() => {
      pointed.current = false;
    }, 0);
    wake();
  };
  const onFocus = () => {
    if (pointed.current) {
      pointed.current = false;
      wake();
      return;
    }
    within.current = true;
    wake();
  };
  const onBlur = (e: FocusEvent) => {
    if (root.current && e.relatedTarget instanceof Node && root.current.contains(e.relatedTarget)) return;
    within.current = false;
    wake();
  };

  const m = media;
  const duration = snap.duration;
  // A popup (the speed list, a tooltip) opens on the page, except in full screen: there the page is not shown, so it opens
  // on the stage, which is what is shown. The stage clips nothing outside full screen, so the page is the right place.
  const popupHost = () => (stage !== null && document.fullscreenElement === stage ? stage : document.body);
  // A video's bar is a dark control set whatever the page's theme: the dark algorithm, with the bar's own colours. The bar
  // always reads left to right (direction ltr), so its sliders do too, in every language.
  const barTheme =
    kind === "video" && !phone
      ? {
          algorithm: antdTheme.darkAlgorithm,
          token: {
            colorPrimary: p.accent,
            colorBgContainer: "#000000",
            colorBgElevated: "#1f1f1f",
            colorText: "#ffffff",
            colorTextSecondary: "#d9d9d9",
            colorBorder: "#595959",
          },
        }
      : undefined;
  const shownTime = drag ?? snap.time;
  const pct = (v: number) => (duration > 0 ? `${Math.min(100, (v / duration) * 100)}%` : "0%");
  const casting = cast && media !== cast.local;
  const hidden = kind === "video" && !shown && !phone && !casting;

  // Each control is an icon with its name as its tooltip (decision 68); the tooltip is drawn in the full-screen element.
  const button = (label: string, icon: ReactNode, onClick: () => void, extra: { pressed?: boolean; disabled?: boolean } = {}) => (
    <IconButton className="media-btn" label={label} pressed={extra.pressed} disabled={extra.disabled} onClick={onClick} icon={icon} popupHost={popupHost} />
  );

  // The Subtitles menu: Off, beside-file tracks, embedded tracks and loaded files, with the shown one checked; a file from
  // this device; a file from the drive (when onChoose is given); the timing offset; and the cue size. The check mark keeps
  // every label on one edge, checked or not.
  const sub = subtitles;
  const subLabel = (text: string, checked: boolean) => (
    <span className="media-subs-label">
      <Check size={16} aria-hidden="true" className={checked ? "media-subs-check" : "media-subs-check media-subs-check--off"} />
      <span className="media-subs-text">{text}</span>
    </span>
  );
  const subRadio = (key: string, text: string, checked: boolean): SubRadioItem => ({
    key,
    label: subLabel(text, checked),
    role: "menuitemradio",
    "aria-checked": checked,
  });
  const subItems: MenuProps["items"] = [];
  const subSelected: string[] = [];
  if (sub) {
    subItems.push(subRadio("off", t("files.media.subtitlesOff"), sub.active === -1));
    const baseCount = sub.baseCount ?? sub.labels.length;
    sub.labels.slice(0, baseCount).forEach((label, i) => {
      subItems.push(subRadio(`track-${i}`, label, sub.active === i));
    });
    (sub.embedded ?? []).forEach((track) => {
      const label = `${track.displayLabel}${track.forced ? `, ${mt("media.tr2.forced")}` : ""}`;
      if (!track.supported) subItems.push({ key: `embedded-${track.index}`, label: `${label} — ${mt("media.tr2.notSupported")}`, disabled: true });
      else subItems.push(subRadio(`embedded-${track.index}`, label, sub.active === sub.embeddedLoaded?.[track.index]));
    });
    sub.labels.slice(baseCount).forEach((label, offset) => {
      const i = baseCount + offset;
      if (!Object.values(sub.embeddedLoaded ?? {}).includes(i)) subItems.push(subRadio(`track-${i}`, label, sub.active === i));
    });
    if (sub.embeddedState === "pending") subItems.push({ key: "embedded-pending", label: mt("media.tr2.subtitlesSearching"), disabled: true });
    if (sub.preparing !== undefined) subItems.push({ key: "embedded-preparing", label: mt("media.tr2.subtitlesPreparing"), disabled: true });
    if (sub.notice) subItems.push({ key: "embedded-notice", label: mt("media.tr2.subtitlesUnreadable"), disabled: true });
    subItems.push({ type: "divider" });
    subItems.push({ key: "load", label: t("files.media.subtitlesLoad") });
    if (sub.onChoose) subItems.push({ key: "choose", label: t("files.media.subtitlesChoose") });
    subItems.push({ type: "divider" });
    subItems.push({
      key: "timing",
      label: t("files.media.subtitlesTiming"),
      children: [
        { key: "offset-now", label: t("files.media.subtitlesOffset", { offset: formatOffset(sub.offset) }), disabled: true },
        { key: "earlier", label: t("files.media.subtitlesEarlier") },
        { key: "later", label: t("files.media.subtitlesLater") },
        { key: "reset", label: t("files.media.subtitlesReset") },
      ],
    });
    subItems.push({
      key: "size",
      label: t("files.media.subtitlesSize"),
      children: [
        subRadio("size-s", t("files.media.subtitlesSmall"), sub.size === "s"),
        subRadio("size-m", t("files.media.subtitlesMedium"), sub.size === "m"),
        subRadio("size-l", t("files.media.subtitlesLarge"), sub.size === "l"),
      ],
    });
    const selectedEmbedded = Object.entries(sub.embeddedLoaded ?? {}).find(([, v]) => v === sub.active);
    subSelected.push(sub.active === -1 ? "off" : selectedEmbedded ? `embedded-${selectedEmbedded[0]}` : `track-${sub.active}`, `size-${sub.size}`);
  }
  const onSubClick = ({ key }: { key: string }) => {
    if (!sub) return;
    if (key === "off") sub.onPick(-1);
    else if (key.startsWith("track-")) sub.onPick(Number(key.slice(6)));
    else if (/^embedded-\d+$/.test(key)) {
      const index = Number(key.slice(9));
      if (sub.embeddedLoaded?.[index] === undefined) keepSubsOpen.current = true;
      sub.onPickEmbedded?.(index);
    }
    else if (key === "load") fileInput.current?.click();
    else if (key === "choose") sub.onChoose?.();
    else if (key === "earlier") sub.onOffset(sub.offset - 0.1);
    else if (key === "later") sub.onOffset(sub.offset + 0.1);
    else if (key === "reset") sub.onOffset(0);
    else if (key === "size-s" || key === "size-m" || key === "size-l") sub.onSize(key.slice(5) as SubtitleSize);
  };
  const onSubsOpen = (open: boolean) => {
    if (!open && keepSubsOpen.current) { keepSubsOpen.current = false; return; }
    setSubsVisible(open);
    subsOpen.current = open;
    wake();
  };

  useEffect(() => {
    if (subtitles?.preparing !== undefined) {
      preparingSeen.current = true;
      return;
    }
    if (!preparingSeen.current) return;
    preparingSeen.current = false;
    keepSubsOpen.current = false;
    subsOpen.current = false;
    setSubsVisible(false);
  }, [subtitles?.preparing]);

  return (
    <ConfigProvider direction="ltr" theme={barTheme} csp={{ nonce: readNonce() }}>
    <div
      ref={root}
      className={`media-controls${hidden ? " media-controls--hidden" : ""}`}
      style={kind === "audio" ? { background: p.card, color: p.text, borderColor: p.line } : undefined}
      role="group"
      aria-label={t("files.media.controls")}
      dir="ltr"
      data-testid="media-controls"
      onFocus={onFocus}
      onBlur={onBlur}
      onPointerDown={onPointerDown}
    >
      {needPress && (
        <p role="status" className="media-press" data-testid="media-press">
          {t("files.media.pressPlay")}
        </p>
      )}
      <div className="media-seek-row">
        <span className="media-time" data-testid="media-time">
          {formatTime(shownTime)}
        </span>
        <div className="media-seek">
          <div className="media-buffered" data-testid="media-buffered" style={{ width: pct(snap.buffered) }} />
          {chapters.length > 0 && duration > 0 && chapters.map((chapter, index) => (
            <span key={`${chapter.start}-${index}`} className="media-chapter-tick" data-testid="media-chapter-tick" aria-hidden="true" style={{ insetInlineStart: pct(chapter.start), pointerEvents: "none" }} />
          ))}
          {marks &&
            duration > 0 &&
            marks.items.map((bm) => (
              <span
                key={bm.id}
                className="media-bookmark-tick"
                data-testid="media-bookmark-tick"
                aria-hidden="true"
                style={{ insetInlineStart: pct(bm.position_seconds), pointerEvents: "none" }}
              />
            ))}
          <Slider
            min={0}
            max={duration || 0}
            step={1}
            value={shownTime}
            disabled={!m || duration === 0}
            tooltip={{ formatter: (v) => {
              const at = v ?? 0;
              const chapter = chapters.filter((item) => item.start <= at).at(-1);
              return chapter ? <>{chapter.title} · {formatTime(at)}</> : formatTime(at);
            }, getPopupContainer: popupHost }}
            ariaLabelForHandle={t("files.media.position")}
            ariaValueTextFormatterForHandle={(v: number) => formatTime(v)}
            onChange={(v) => setDrag(v)}
            onChangeComplete={(v) => {
              setDrag(null);
              if (m) seek(m, v);
            }}
          />
        </div>
        <span className="media-time" dir="ltr">
          {formatTime(duration)}
        </span>
      </div>

      {!phone && (
      <div className="media-buttons">
        {nav && button(t("files.media.previous"), <SkipBack size={18} aria-hidden="true" />, () => nav.previous())}
        {button(
          snap.playing ? t("files.media.pause") : t("files.media.play"),
          snap.playing ? <Pause size={18} aria-hidden="true" /> : <Play size={18} aria-hidden="true" />,
          () => m && togglePlay(m),
          { disabled: !m },
        )}
        {nav && button(t("files.media.next"), <SkipForward size={18} aria-hidden="true" />, () => nav.next())}

        <MediaVolume media={m} popupHost={popupHost} />

        <span className="media-spacer" />

        {lyrics && kind === "audio" && fileKey !== undefined && tags?.state === "ready" && tags.has_lyrics === true && (
          <Lyrics nod={fileKey} get={lyrics} phone={phone} popupHost={popupHost} />
        )}

        {kind === "video" && subtitles && (
          <>
            <Dropdown
              trigger={["click"]}
              placement="topRight"
              destroyOnHidden
              open={subsVisible}
              getPopupContainer={popupHost}
              onOpenChange={onSubsOpen}
              menu={{
                items: subItems,
                selectedKeys: subSelected,
                onClick: onSubClick,
                triggerSubMenuAction: "click",
                // The submenus' popups open on the same host as the menu, so they show in full screen too.
                getPopupContainer: popupHost,
              }}
            >
              <IconButton
                className="media-btn media-subs"
                data-testid="media-subs"
                label={t("files.media.subtitles")}
                icon={<Captions size={18} aria-hidden="true" />}
                popupHost={popupHost}
                aria-haspopup="menu"
                disabled={!m}
              />
            </Dropdown>
            {/* The device's file is read in the browser only; nothing is sent to the server. */}
            <input
              ref={fileInput}
              type="file"
              accept=".srt,.vtt,text/vtt,application/x-subrip"
              hidden
              data-testid="media-subs-file"
              onChange={(e) => {
                const f = e.target.files?.[0];
                e.target.value = "";
                if (f) subtitles.onLoad(f);
              }}
            />
          </>
        )}

        <Select
          size="small"
          className="media-speed"
          aria-label={t("files.media.speed")}
          value={snap.rate}
          disabled={!m || casting}
          popupMatchSelectWidth={false}
          getPopupContainer={popupHost}
          options={SPEEDS.map((v) => ({ value: v, label: `${v}×` }))}
          onChange={(v: number) => {
            if (m) {
              playerPrefs.rate = v;
              m.playbackRate = v;
            }
          }}
        />

        <MediaExtras media={m} fileKey={fileKey} popupHost={popupHost} marks={marks} frames={frames} chapters={chapters.map((ch, i) => ({ start: ch.start, title: ch.title || mt("media.tr2.chapterN", { n: i + 1 }) }))} onChapter={(i) => { if (m && chapters[i]) seek(m, chapters[i].start); }} />

        {/* Picture-in-picture is a video element's own: the decoder frame's playback (no element) has none. */}
        {kind === "video" &&
          (m === null || m instanceof HTMLMediaElement) &&
          typeof document !== "undefined" &&
          document.pictureInPictureEnabled &&
          button(snap.pip ? t("files.media.pipExit") : t("files.media.pip"), <PictureInPicture2 size={18} aria-hidden="true" />, togglePip, {
            pressed: snap.pip,
            disabled: !m,
          })}
        {cast && !phone && !remotePlayback.picker && !remotePlayback.connected && <CastButton {...cast} />}
        {remotePlayback.picker &&
          button(
            t("files.media.playOnTv"),
            remotePlayback.picker === "airplay"
              ? <Airplay size={18} aria-hidden="true" data-testid="media-play-on-tv-airplay" />
              : <Cast size={18} aria-hidden="true" data-testid="media-play-on-tv-cast" />,
            remotePlayback.open,
          )}
        {kind === "video" &&
          button(
            snap.full ? t("files.media.exitFullscreen") : t("files.media.fullscreen"),
            snap.full ? <Minimize size={18} aria-hidden="true" /> : <Maximize size={18} aria-hidden="true" />,
            toggleFull,
            { pressed: snap.full },
          )}
      </div>
      )}
    </div>
    </ConfigProvider>
  );
}
