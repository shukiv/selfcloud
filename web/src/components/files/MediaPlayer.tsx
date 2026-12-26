// SPDX-License-Identifier: AGPL-3.0-or-later

import { lazy, Suspense, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { Alert, Button, Space } from "antd";
import {
  Gate,
  MEDIA_ERR_NETWORK,
  NO_RENEWALS,
  PROGRESS_SECONDS,
  afterProgress,
  insideLife,
  isFresh,
  mediaVerdict,
  noFrames,
  noPicture,
  servesBytes,
  stallRenews,
  takeRenewal,
  type Playback,
  type Renewals,
} from "../../lib/files/media";
import type { CastPlayback, CastSource } from "../../lib/files/chromecast";
import { browserDecoderEnabled, phoneSaidPlay, rememberPhonePlay } from "../../lib/files/browserDecoder";
import { FramePlayback, NO_FRAME_TYPES, decoderSupported, goesStraightToFrame } from "../../lib/files/decoderFrame";
import { baseType } from "../../lib/files/kind";
import { PHONE_QUERY } from "../../lib/files/phone";
import { clamp, refusedPlay } from "../../lib/files/mediaKeys";
import { LATE_START_S, SaveClock, startAt as placeToStart, type Resume } from "../../lib/files/resume";
import { MAX_SUBTITLE_BYTES, decodeSubtitle, parseCues, placeCue, type Cue, type SubtitleTrack } from "../../lib/files/subtitles";
import { currentLang, useT } from "../../lib/i18n";
import { ApiError } from "../../lib/apiError";
import { useMT } from "../../lib/media/i18n";
import { readPref, writePref } from "../../lib/prefs";
import { session, sessionChanged } from "../../lib/session";
import { get, useStoreSelect } from "../../lib/store";
import MediaControls, { type Nav } from "./MediaControls";
import { playsRemotely } from "./useRemotePlayback";
import type { Marks } from "../../lib/files/bookmarks";
import type { Frames } from "../../lib/files/frame";
import type { ChapterList, EmbeddedSubtitleList, EmbeddedSubtitleTrack } from "../../lib/files/api";
import type { LyricsGetter } from "../../lib/media/api";
import type { FolderAccess, Node } from "../../lib/files/types";

// The drive's file picker is a lazy chunk of its own, so the player's first load never carries it (decision 227).
const PickFiles = lazy(() => import("./PickFiles"));

// MediaPlayer plays one video or audio file from a signed link. The link ends at a fixed time, and the server refuses
// every request for it after that, so a seek or a resume past the end fails. Then the player asks for a new link and
// goes on at the same place, playing or paused as it was. Its decisions compare no server time (lib/files/media.ts); they
// read only how long ago this browser received the link, against the life the server granted it. A failure is renewed
// once if playback had not moved on, unless a link received less than half its life ago fails as a format. Before the
// player calls a format unplayable it reads one byte of the link (servesBytes), since a browser reports a server's HTTP
// error with the same code. A stall on a link past half its life is renewed a few times at most; a stall on a fresh link
// keeps buffering while data still arrives, and is renewed only when none comes for NO_DATA_MS. Only a media error, or a
// link that shows no sign of data for NO_DATA_MS before its metadata, reaches onFail; a stall never does, and the player
// simply keeps buffering when it has no links left to ask for.
// The owner of the player keys it by file, so moving to another file unmounts this one, which pauses it.
// The bar under the picture is MediaControls. The element has no controls of its own.
// A video in a format the browser cannot play may play in the decoder frame instead (decision 269, frameStart): a sandboxed
// frame with the decoders built for the browser, which the bar drives as it drives the element (FramePlayback). A type the
// frame reads and the browser does not goes to it at once; any other goes once the element's try fails as a format. The
// Each file gets at most three fresh document reloads per minute; a renewed link gets a new frame at the same place.

export interface Link {
  url: string;
  // at is performance.now() when the link's answer arrived, and ttl the life the server granted, in seconds. A link
  // without both is never fresh (isFresh).
  at?: number;
  ttl?: number;
}

export type MediaFailure = { kind: "unsupported" } | { kind: "error"; err: unknown };

// A subtitle track (SubtitleTrack) is added to the element as a text track, so the browser draws its cues; no address is
// given to the element. A file loaded from this device is read in the browser only and lasts for this viewing.

// SubtitleSize is the cue text's size: small, medium (the browser's own) and large, a class on the video (index.css).
export type SubtitleSize = "s" | "m" | "l";

// OFFSET_LIMIT bounds the timing offset either way, in seconds; the offset steps and rests on tenths.
const OFFSET_LIMIT = 60;

// cueOriginals keeps each cue's own start and end, so an offset shifts from the file's times, never from the last shift.
const cueOriginals = new WeakMap<TextTrackCue, { start: number; end: number }>();

function clampOffset(v: number): number {
  return Math.round(clamp(v, -OFFSET_LIMIT, OFFSET_LIMIT) * 10) / 10;
}

// readOffset reads the offset kept for a video file in this browser. Without a key, or with a value that does not read,
// the offset is 0.
function readOffset(userId: string | null, nodeId?: string): number {
  if (!nodeId) return 0;
  const raw = readPref(`selfcloud.subtitleOffset.${userId ?? "visitor"}.${nodeId}`);
  const v = raw === null ? NaN : Number(raw);
  return Number.isFinite(v) ? clampOffset(v) : 0;
}

// readSize reads the person's cue size; anyone else's key is never read. Medium is the default.
function readSize(userId: string | null): SubtitleSize {
  const v = readPref(`selfcloud.subtitleSize.${userId ?? "visitor"}`);
  return v === "s" || v === "l" ? v : "m";
}

// shiftCue moves one cue to its own time plus the offset, never below 0, on the millisecond the formats keep.
function shiftCue(cue: TextTrackCue, off: number): void {
  const orig = cueOriginals.get(cue);
  if (!orig) return;
  cue.startTime = Math.max(0, Math.round((orig.start + off) * 1000) / 1000);
  cue.endTime = Math.max(0, Math.round((orig.end + off) * 1000) / 1000);
}

function shiftTrack(tt: TextTrack, off: number): void {
  const cues = tt.cues;
  if (!cues) return;
  for (let i = 0; i < cues.length; i++) shiftCue(cues[i], off);
}

// DriveSubtitles is the drive a video's subtitles may be chosen from: the spaces the picker offers, the space it opens
// at (the video's own), and read, which asks for a file's first bytes. The player reads the chosen file itself; nothing
// is uploaded or saved, and the track lasts while this video is open, as a device file's does.
export interface DriveSubtitles {
  spaces: FolderAccess[];
  startAt?: string;
  read: (n: Node) => Promise<Response>;
}

interface Props {
  kind: "video" | "audio";
  name: string;
  // mimeType is the file's media type. A video of a type the decoder frame reads, which the browser cannot play, goes
  // to the frame without the browser's own try.
  mimeType?: string;
  castSource?: CastSource;
  link: Link;
  // mint asks for a new link to the same file. It may throw; the player reports the throw as an error.
  mint: () => Promise<Link>;
  onFail: (f: MediaFailure) => void;
  // nav adds Previous and Next to the bar, when the player is in a playlist.
  nav?: Nav;
  // loop repeats the file by the element's own loop, so the repeat needs no request and no new file.
  loop?: boolean;
  // onEnded and onPlaying tell the playlist when the file ends and when it has started to play.
  onEnded?: () => void;
  onPlaying?: () => void;
  // autoPlay starts the file once it has loaded. The browser may refuse, for want of a press: the note shows then.
  autoPlay?: boolean;
  // resume is what is known of the place the person stopped at (resume.ts). A place applies once it is known and the person
  // has not moved the playhead: at the first load, or later while the file is in its first seconds. A renewed link resumes
  // at its own place.
  resume?: Resume;
  // onPress tells the owner whether the press-Play note shows, so a bar that is out of view can show it too.
  onPress?: (v: boolean) => void;
  // onSave is told a place to keep: the position and the length, in seconds (0 when unknown). The player decides when:
  // at most every 15 seconds while the file plays, on pause, and at the end (position 0). Not given, nothing is saved.
  onSave?: (position: number, duration: number) => void;
  // onPlayState tells the owner whether the file plays now: true on play, false on pause and at the end.
  onPlayState?: (playing: boolean) => void;
  // onElement is given the element once it exists, and null when the player goes; the owner of a session plays through it.
  // In the decoder frame it is given the frame's playback, which the session drives the same way.
  onElement?: (el: Playback | null) => void;
  // tracks are the subtitle files of a video, read already. The bar offers them; none is shown until the person picks one.
  tracks?: SubtitleTrack[];
  embeddedTracks?: EmbeddedSubtitleList;
  chapters?: ChapterList;
  embeddedSubtitlesListOf?: () => Promise<EmbeddedSubtitleList>;
  chaptersOf?: () => Promise<ChapterList>;
  embeddedSubtitleOf?: (index: number) => Promise<{ state: "ready"; text: string } | { state: "pending"; retryAfter: number }>;
  // subtitleKey is the video file's node id: the timing offset is kept under this person's key for that file, so it opens
  // with the offset they left. Without it the offset lasts for this viewing only.
  subtitleKey?: string;
  // driveSubtitles, when given, adds Choose from my files… to the Subtitles menu: the picker chooses a .srt or .vtt from
  // the drive, and the player reads it as it reads a device file. A share page and audio are given none.
  driveSubtitles?: DriveSubtitles;
  // active says the viewer shows the player, so its keys are read. A player kept on the page for audio alone is not active.
  active?: boolean;
  // keysInBox says the player sits in the session's box on the Media page, so a key aimed outside the box is the page's.
  keysInBox?: boolean;
  // art is the audio file's stage above its bar: the cover, the name and the tags (MediaArt). Nothing for a video.
  art?: ReactNode;
  // phone says the album-page layout is on (mp7): the bar keeps only its seek row, the rest is drawn by MediaPhone.
  phone?: boolean;
  // marks, when the person may keep bookmarks (decision 218), gives the bar its ticks and its More-menu items.
  marks?: Marks;
  // frames, when the person may keep a frame in their own My files (decision 231), gives the More menu its Save frame
  // item on a video. A share page and an impersonated session get none.
  frames?: Frames;
  // lyrics, when the person may read lyrics (mu3b), gives an audio file whose tags say it has lyrics the Lyrics button.
  // A share page and an impersonated session get none.
  lyrics?: LyricsGetter;
  // onDownload, when the person may download the file, puts Download on the no-picture notice (decision 271).
  onDownload?: () => void;
}

// STALL_MS is how long a player whose link is past half its life (not isFresh) may wait for data while playing before it
// asks for a new link. Some browsers report a refused range as a stall and no error at all. A fresh link has not ended,
// so its stall is a slow connection and the element keeps buffering: it is renewed only after NO_DATA_MS with no sign of
// data (stallRenews), since a new link throws the buffer away and a large file on a slow connection would never play.
const STALL_MS = 4000;
const FRAME_RELOAD_WINDOW_MS = 60_000;
const MAX_FRAME_RESTARTS = 3;

// CACHED_LINK_MS is how old a first link may be, when the player mounts, and still count as minted for this play.
const CACHED_LINK_MS = 5_000;

// NO_DATA_MS is how long a player whose link is set may show no sign of data (no load start, no progress, no growth of its
// buffered range, no metadata) before the file fails as one that cannot play (decision 271). A file still arriving,
// however slowly, is never called broken: each sign starts the wait again. A paused element that is not fetching waits, for
// whatever reason it is paused: a phone may load nothing until Play is pressed (its network state idle or empty), and a
// refused autoplay leaves the element paused. A fetch under way with no sign of data for the whole wait is a hung fetch,
// paused or not: before its metadata the player has not called play() yet, so a desktop autoplay is paused then too.
const NO_DATA_MS = 30_000;

// bufferedEnd is where the element's last buffered range ends, in seconds; 0 when nothing is buffered.
function bufferedEnd(media: Playback): number {
  const b = media.buffered;
  return b && b.length > 0 ? b.end(b.length - 1) : 0;
}

// FrameState says where a video plays: "no" in the element, "ask" while a phone's prompt waits, "yes" in the decoder frame.
type FrameState = "no" | "ask" | "yes";

// frameStart says how a video of this type goes to the decoder frame, or "no" when it may not: the server must offer the
// decoder, this browser must run it, and the type must not be one the frame cannot read (NO_FRAME_TYPES). At phone width
// (the phone layout, PHONE_QUERY) the person is asked first, once a tab: software decoding costs a phone's battery.
function frameStart(type: string): FrameState {
  if (!get(browserDecoderEnabled) || (NO_FRAME_TYPES as readonly string[]).includes(type) || !decoderSupported()) return "no";
  const phone = typeof window.matchMedia === "function" && window.matchMedia(PHONE_QUERY).matches;
  return phone && !phoneSaidPlay() ? "ask" : "yes";
}

// decodedFrames is the browser's count of frames the element decoded, or null when the browser gives none.
function decodedFrames(media: HTMLVideoElement): number | null {
  return media.getVideoPlaybackQuality?.()?.totalVideoFrames ?? null;
}

// FRAME_EVENTS are the frame's events the player answers, as it answers the element's.
const FRAME_EVENTS = ["loadedmetadata", "play", "playing", "pause", "seeking", "timeupdate", "ended", "error", "framereload"];

export default function MediaPlayer({
  kind,
  name,
  mimeType,
  castSource,
  link,
  mint,
  onFail,
  nav,
  loop = false,
  onEnded,
  onPlaying,
  autoPlay = false,
  resume: placeKnown = { kind: "none" },
  onPress,
  onSave,
  onPlayState,
  onElement,
  tracks,
  embeddedTracks,
  chapters,
  embeddedSubtitlesListOf,
  chaptersOf,
  embeddedSubtitleOf,
  subtitleKey,
  driveSubtitles,
  active = true,
  keysInBox = false,
  art,
  phone = false,
  marks,
  frames,
  lyrics,
  onDownload,
}: Props) {
  const { t } = useT();
  const { t: mt } = useMT();
  const embeddedTrackLabel = (track: EmbeddedSubtitleTrack) => {
    let languageName = "";
    if (track.language && typeof Intl.DisplayNames !== "undefined") {
      try { languageName = new Intl.DisplayNames([currentLang()], { type: "language" }).of(track.language) ?? ""; } catch { /* Use the title when the browser cannot name this language. */ }
    }
    const name = languageName || track.title || mt("media.tr2.trackN", { n: track.index + 1 });
    return `${name} (${mt("media.tr2.inFile")})`;
  };
  const el = useRef<Playback | null>(null);
  // mediaEl and stageEl are the same elements as state, so the bar renders once they exist.
  const [mediaEl, setMediaEl] = useState<Playback | null>(null);
  const [cast, setCast] = useState<CastPlayback | null>(null);
  const type = baseType(mimeType);
  // frame says whether the video plays in the decoder frame (FrameState). A type the frame reads that the browser cannot
  // play starts there; frameHost is the box the frame is made in, where the video would be.
  const [frame, setFrame] = useState<FrameState>(() =>
    kind === "video" && goesStraightToFrame(type, (t) => document.createElement("video").canPlayType(t)) ? frameStart(type) : "no",
  );
  const [frameHost, setFrameHost] = useState<HTMLDivElement | null>(null);
  const [frameRestart, setFrameRestart] = useState(0);
  const frameRestarts = useRef(new Map<string, number[]>());
  const frameFileKey = useRef(subtitleKey ?? link.url);
  frameFileKey.current = subtitleKey ?? link.url;
  const [stageEl, setStageEl] = useState<HTMLDivElement | null>(null);
  // needPress is set when the browser refused to play for want of a gesture: the bar says so until the file plays.
  const [needPress, setNeedPress] = useState(false);
  const [current, setCurrent] = useState<Link>(link);
  const renewals = useRef<Renewals>(NO_RENEWALS);
  const gate = useRef(new Gate());
  // resume is where playback goes back to once a renewed link has loaded, and whether it was playing.
  const resume = useRef<{ at: number; play: boolean } | null>(null);
  // base is the playback place the current link began at, and renewed says whether the current link was asked for
  // after a failure. Together with the position they tell a failure before progress from one after it.
  const base = useRef(0);
  const renewed = useRef(false);
  // cached says the first link was not minted for this play: it came from the link cache and is older than CACHED_LINK_MS
  // when the player mounts. The server may refuse it for a reason the age cannot show (the file's content changed, or the
  // device slept), so its failure before progress is renewed once before any format verdict.
  const cached = useRef(link.at !== undefined && performance.now() - link.at > CACHED_LINK_MS);
  // pending is set while a new link is being asked for: a failure reported meanwhile is the same one, not a new one.
  const pending = useRef(false);
  const stall = useRef<ReturnType<typeof setTimeout> | null>(null);
  // stallWatch says the stall timer is a fresh link's watch for data (NO_DATA_MS), and stallSeen is the buffered end it
  // last saw.
  const stallWatch = useRef(false);
  const stallSeen = useRef(0);
  // probe aborts the one-byte read in flight (servesBytes) when the player goes.
  const probe = useRef<AbortController | null>(null);
  // stale says the session the player mounted under has ended. The watchdog and the renewal then send nothing and
  // report nothing, in the window between the sign-out and the owner's unmount (decision 224).
  const stale = useRef(sessionChanged()).current;
  // The callbacks are read through refs, so a render with new ones does not restart a request in flight.
  const mintRef = useRef(mint);
  mintRef.current = mint;
  const failRef = useRef(onFail);
  failRef.current = onFail;
  const currentRef = useRef(current);
  currentRef.current = current;
  const endedRef = useRef(onEnded);
  endedRef.current = onEnded;
  const playingRef = useRef(onPlaying);
  playingRef.current = onPlaying;
  const saveRef = useRef(onSave);
  saveRef.current = onSave;
  const playStateRef = useRef(onPlayState);
  playStateRef.current = onPlayState;
  const elementRef = useRef(onElement);
  elementRef.current = onElement;
  // clock decides when a place is kept; started says the first load has happened (the start place and the play apply once).
  const clock = useRef(new SaveClock());
  const started = useRef(false);
  const resumeRef = useRef<Resume>(placeKnown);
  resumeRef.current = placeKnown;
  // moved says the person moved the playhead (a seek that was not the player's own). ownSeek marks the player's next seek.
  // placed says the place was decided for this file: it applies once.
  const moved = useRef(false);
  const ownSeek = useRef(false);
  const placed = useRef(false);
  const pressRef = useRef(onPress);
  pressRef.current = onPress;
  const embeddedListRef = useRef(embeddedSubtitlesListOf);
  embeddedListRef.current = embeddedSubtitlesListOf;
  const chaptersOfRef = useRef(chaptersOf);
  chaptersOfRef.current = chaptersOf;
  const autoRef = useRef(autoPlay);
  autoRef.current = autoPlay;
  const loopRef = useRef(loop);
  loopRef.current = loop;
  // subs are the subtitle tracks the element has, and which one is shown (-1 for none).
  const textTracks = useRef<TextTrack[]>([]);
  const [subs, setSubs] = useState<{ labels: string[]; baseCount: number; active: number; embedded: EmbeddedSubtitleTrack[]; embeddedState: EmbeddedSubtitleList["state"]; preparing?: number }>({ labels: [], baseCount: 0, active: -1, embedded: [], embeddedState: "off" });
  const [chapterItems, setChapterItems] = useState(chapters?.chapters ?? []);
  const [chapterState, setChapterState] = useState(chapters?.state ?? "off");
  const [embeddedNotice, setEmbeddedNotice] = useState(false);
  // loaded are the tracks read from this device or the drive, plus embedded tracks selected for this viewing. Their text
  // is never sent back to the server, and they go when the player does.
  const loaded = useRef<{ label: string; tt: TextTrack; embeddedIndex?: number }[]>([]);
  const embeddedLoaded = useRef(new Map<number, number>());
  const embeddedFetching = useRef(new Set<number>());
  const embeddedFailed = useRef(new Set<number>());
  const embeddedCancelled = useRef(false);
  const finishEmbeddedWaits = useRef(new Set<() => void>());
  // embeddedPickGeneration names the newest choice, and embeddedWanted is the embedded track it wants, or null for a track
  // beside the file, Off or a loaded file. An embedded read that arrives shows itself only while its index is still wanted.
  const embeddedPickGeneration = useRef(0);
  const embeddedWanted = useRef<number | null>(null);
  useEffect(() => () => {
    embeddedCancelled.current = true;
    for (const finish of [...finishEmbeddedWaits.current]) finish();
  }, []);
  // offset is the timing shift of every cue of this video, and size the person's cue size. subsNote says a loaded file
  // held no cues. pickOpen says the drive's picker is on screen.
  const [offset, setOffset] = useState(0);
  const offsetRef = useRef(0);
  const userId = useStoreSelect(session, (s) => s?.user.id ?? null);
  const [size, setSize] = useState<SubtitleSize>("m");
  const [subsNote, setSubsNote] = useState(false);
  const [pickOpen, setPickOpen] = useState(false);
  // noPic says a video plays its sound with no picture; once set it stays for this file. pictureFrom is the media time the
  // check counts from: the first time reported, and again after every seek, so a jump is not counted as playback.
  // framesFrom is the browser's count of decoded frames at that time (null when it gives none): a picture size with no
  // new frame is a video the browser plays as sound only.
  const [noPic, setNoPic] = useState(false);
  const pictureFrom = useRef<number | null>(null);
  const framesFrom = useRef<number | null>(null);
  // The no-data watchdog (NO_DATA_MS): its timer, whether metadata has come (data has arrived, so it is done), and the
  // buffered end it last saw.
  const noData = useRef<ReturnType<typeof setTimeout> | null>(null);
  const gotMeta = useRef(false);
  const bufferedSeen = useRef(0);

  // The offset is the file's own, read once for it; a player handed another file's key reads that one's.
  useEffect(() => {
    const off = readOffset(userId, subtitleKey);
    offsetRef.current = off;
    setOffset(off);
    for (const tt of textTracks.current) shiftTrack(tt, off);
  }, [subtitleKey, userId]);

  // The size is the signed-in person's own; a visitor has a key of their own, and one person's choice never reads for
  // another.
  useEffect(() => {
    setSize(readSize(userId));
  }, [userId]);

  const clearStall = () => {
    if (stall.current !== null) clearTimeout(stall.current);
    stall.current = null;
    stallWatch.current = false;
  };

  const clearNoData = () => {
    if (noData.current !== null) clearTimeout(noData.current);
    noData.current = null;
  };
  // armNoData starts the no-data wait again. When it ends with metadata still to come, a buffered range that has not
  // grown, no new link on its way, and an element that is playing or still fetching, the file fails as one that cannot play.
  const armNoData = () => {
    clearNoData();
    if (gotMeta.current) return;
    noData.current = setTimeout(() => {
      noData.current = null;
      const media = el.current;
      // The decoder frame has a wait of its own for its first load (decoderFrame.ts).
      if (stale() || !(media instanceof HTMLMediaElement) || gotMeta.current) return;
      const end = bufferedEnd(media);
      if (end > bufferedSeen.current || pending.current || (media.paused && media.networkState !== media.NETWORK_LOADING)) {
        bufferedSeen.current = Math.max(bufferedSeen.current, end);
        armNoData();
        return;
      }
      failRef.current({ kind: "error", err: null });
    }, NO_DATA_MS);
  };
  // Each link the element is given starts the wait.
  useEffect(() => {
    armNoData();
    return clearNoData;
    // armNoData reads only refs; the link is the dependency.
  }, [current]);

  // Leaving the page or moving to another file: no request is still wanted, and nothing keeps playing. This runs before
  // the element leaves the page, so the element is still there to pause.
  useLayoutEffect(() => {
    const g = gate.current;
    return () => {
      g.cancel();
      probe.current?.abort();
      clearStall();
      clearNoData();
      const media = el.current;
      // The place is kept before the pause, so closing a file that plays keeps where it was.
      if (
        media &&
        media.readyState >= 1 &&
        !pending.current &&
        canSave() &&
        !media.ended &&
        clock.current.pause(performance.now(), media.currentTime)
      ) {
        saveNow(media);
      }
      media?.pause();
      pressRef.current?.(false);
    };
  }, []);

  // seekOwn moves the playhead for the player itself (a place, a renewed link): it is not the person's move.
  const seekOwn = (media: Playback, to: number) => {
    if (Math.abs(media.currentTime - to) < 0.5) return;
    ownSeek.current = true;
    media.currentTime = to;
  };
  // canSave says a place may be kept now: a save is wanted, and the place is known, or the read failed and the person has
  // moved the playhead since (see Resume in resume.ts).
  const canSave = () => {
    if (!saveRef.current) return false;
    const r = resumeRef.current;
    return r.kind === "none" || r.kind === "place" || (r.kind === "unknown" && moved.current);
  };
  // placeFrom applies the place once it is known, if the person has not moved the playhead and the file is still in its first
  // seconds. Before the first load it waits for that load.
  const placeFrom = (media: Playback) => {
    if (placed.current || media.readyState < 1) return;
    const r = resumeRef.current;
    if (r.kind === "pending") return;
    placed.current = true;
    if (r.kind !== "place" || moved.current || media.currentTime >= LATE_START_S) return;
    const dur = Number.isFinite(media.duration) ? media.duration : 0;
    const at = placeToStart({ position: r.position, duration: r.duration }, dur);
    if (at > 0) seekOwn(media, at);
  };

  // saveNow passes the element's place to the owner, with its length (0 when the browser does not know it).
  const saveNow = (media: Playback) => {
    const dur = Number.isFinite(media.duration) ? media.duration : 0;
    saveRef.current?.(media.currentTime, dur);
  };

  // renew asks for a new link and resumes at the place playback had reached. A failure reports itself when no link is
  // left to ask for or the ask fails; a stall does not, since the player keeps buffering.
  const renew = async (media: Playback, after: "error" | "stall") => {
    if (stale() || pending.current) return;
    const at = media.currentTime;
    const next = takeRenewal(afterProgress(renewals.current, at), at);
    if (!next.allowed) {
      if (after === "error") failRef.current({ kind: "error", err: null });
      return;
    }
    renewals.current = next.next;
    resume.current = { at, play: !media.paused };
    pending.current = true;
    const id = gate.current.begin();
    try {
      const fresh = await mintRef.current();
      if (stale() || !gate.current.current(id)) return;
      pending.current = false;
      if (media instanceof HTMLMediaElement && fresh.url === currentRef.current.url) {
        // The same address as the link that failed: the browser keeps the element's error and loads nothing, so no
        // event comes for this link. It failed the same way, and is treated as the fresh link that did. A decoder frame
        // is made anew for every link, so it loads the same address again.
        resume.current = null;
        if (after === "error") {
          const progressed = at > base.current + PROGRESS_SECONDS;
          const v = mediaVerdict(media.error?.code ?? null, progressed, true, false, false);
          if (v === "unsupported") void formatOr(fresh.url, () => failRef.current({ kind: "error", err: null }));
          else failRef.current({ kind: "error", err: null });
        }
        return;
      }
      base.current = at;
      renewed.current = true;
      setCurrent({ ...fresh, at: performance.now() });
    } catch (err) {
      if (stale() || !gate.current.current(id)) return;
      pending.current = false;
      resume.current = null;
      if (after === "error") failRef.current({ kind: "error", err });
    }
  };

  const onError = () => {
    const media = el.current;
    if (!(media instanceof HTMLMediaElement) || pending.current) return;
    clearStall();
    const at = media.currentTime;
    const progressed = at > base.current + PROGRESS_SECONDS;
    const mayRenew = takeRenewal(afterProgress(renewals.current, at), at).allowed;
    const verdict = mediaVerdict(media.error?.code ?? null, progressed, renewed.current, mayRenew, isFresh(currentRef.current.at, currentRef.current.ttl, performance.now()));
    if (verdict === "renew") void renew(media, "error");
    else if (verdict === "unsupported" && cached.current && !renewed.current && !progressed && mayRenew) void renew(media, "error");
    else if (verdict === "unsupported") {
      // A server that refused the read: a first link takes its one renewal, a renewed link is an error.
      const first = !renewed.current;
      void formatOr(currentRef.current.url, () => (first ? void renew(media, "error") : failRef.current({ kind: "error", err: null })));
    } else failRef.current({ kind: "error", err: null });
  };

  // formatOr reads one byte of the link before the player calls its format unplayable (servesBytes), since a browser
  // reports an HTTP error on the media request (a proxy's 502 or 524 while the server restarts, a 403 once access was
  // revoked) with the same code as a format it cannot read. Bytes served: the format is the cause. Anything else: the
  // server is, and `otherwise` runs. While the read runs, pending is set, so a second error event for the same failure is
  // ignored; the answer is dropped when the player has gone, the session has ended or a newer request has begun. When the
  // links come from another origin (content_url), the page's policy (connect-src 'self') blocks the read, so it answers
  // false: a first link takes its one renewal, as before a fresh link skipped it, and a renewed link reports an error.
  const formatOr = async (url: string, otherwise: () => void) => {
    if (stale()) return;
    pending.current = true;
    const id = gate.current.begin();
    probe.current?.abort();
    const ctl = new AbortController();
    probe.current = ctl;
    const served = await servesBytes(url, ctl.signal);
    if (probe.current === ctl) probe.current = null;
    if (stale() || !gate.current.current(id)) return;
    pending.current = false;
    if (served) unsupported();
    else otherwise();
  };

  // unsupported ends the element's try at a format it cannot read. A video goes to the decoder frame when it may
  // (frameStart); otherwise the player says the format cannot play. The frame's first load is a first load: the place and
  // autoPlay apply to it.
  const unsupported = () => {
    const next = kind === "video" ? frameStart(type) : "no";
    if (next === "no") {
      failRef.current({ kind: "unsupported" });
      return;
    }
    toFrame(next, null);
  };

  // toFrame leaves the element for the decoder frame. The frame's first load applies the resume value (where the element
  // was, and whether it played), or the file's own place when there is none.
  const toFrame = (next: FrameState, at: { at: number; play: boolean } | null) => {
    clearStall();
    clearNoData();
    resume.current = at;
    started.current = false;
    placed.current = false;
    gotMeta.current = false;
    setFrame(next);
  };

  // framePlace is where the frame's first load starts: the place kept for the file, as placeFrom would apply it, when it is
  // known by then. A place that comes later applies through placeFrom once the frame has loaded.
  const framePlace = () => {
    const r = resumeRef.current;
    if (placed.current || r.kind === "pending") return 0;
    placed.current = true;
    if (r.kind !== "place" || moved.current) return 0;
    return placeToStart({ position: r.position, duration: r.duration }, r.duration);
  };

  // onFrameError: a frame takes one load, so a frame that failed is closed at once, before its own wait reports again. A
  // network failure (its link ended) is renewed as the element's is, from the same count; any other failure, a frame
  // that never loads among them, is a format this browser cannot play after all.
  const onFrameError = (playback: FramePlayback) => {
    if (stale() || pending.current) return;
    const network = playback.error?.code === MEDIA_ERR_NETWORK;
    playback.close();
    if (network) void renew(playback, "error");
    else failRef.current({ kind: "unsupported" });
  };

  // A moved iframe can reload in browsers without moveBefore, losing its document and message port. A fresh link can
  // start again directly; an old link takes the same renewal path as a network error.
  const onFrameReload = (playback: FramePlayback) => {
    if (stale() || pending.current) return;
    playback.close();
    if (!isFresh(currentRef.current.at, currentRef.current.ttl, performance.now())) {
      void renew(playback, "error");
      return;
    }
    const now = performance.now();
    const recent = (frameRestarts.current.get(frameFileKey.current) ?? []).filter((at) => now - at < FRAME_RELOAD_WINDOW_MS);
    if (recent.length >= MAX_FRAME_RESTARTS) {
      failRef.current({ kind: "unsupported" });
      return;
    }
    recent.push(now);
    frameRestarts.current.set(frameFileKey.current, recent);
    resume.current = { at: playback.currentTime, play: playback.playIntent };
    setFrameRestart((value) => value + 1);
  };

  // onFrameEnded: the element repeats by its own loop; the frame has none, so a looped file starts again here.
  const onFrameEnded = (playback: FramePlayback) => {
    if (!loopRef.current) {
      onEnd();
      return;
    }
    seekOwn(playback, 0);
    playNow(playback);
  };

  // playNow starts the file. A refusal for want of a press shows the note; any other refusal is the element's own error.
  const playNow = (media: Playback) => {
    Promise.resolve(media.play()).catch((err: unknown) => refusedNote(err));
  };

  const onLoaded = () => {
    const media = el.current;
    if (!media) return;
    gotMeta.current = true;
    clearNoData();
    const r = resume.current;
    if (r) {
      resume.current = null;
      seekOwn(media, r.at);
      if (r.play) playNow(media);
      return;
    }
    // The first load: the place applies if it is known, and the file starts when autoPlay asks for it.
    if (started.current) return;
    started.current = true;
    placeFrom(media);
    if (autoRef.current) playNow(media);
  };

  // A place that arrives after the first load applies now, as placeFrom decides.
  useEffect(() => {
    const media = el.current;
    if (media && started.current) placeFrom(media);
    // placeFrom reads only refs; the resume value is the dependency.
  }, [placeKnown]);

  // onSeeking: a seek that is not the player's own is the person's move.
  const onSeeking = () => {
    pictureFrom.current = null;
    framesFrom.current = null;
    if (ownSeek.current) {
      ownSeek.current = false;
      return;
    }
    moved.current = true;
  };

  // armStall starts the stall timer while the element waits for data. A link that is not fresh may have ended: after
  // STALL_MS it is renewed. A fresh link has not, so the element keeps buffering: the timer watches its data for
  // NO_DATA_MS, and each sign of data (a progress event, a buffered range that grew) starts the watch again. A watch that
  // ends with none renews the link all the same (stallRenews), within the count, so a hung connection does not wait for
  // ever. canplay, playing, a new source or an error ends the wait (clearStall).
  const armStall = () => {
    clearStall();
    const watch = insideLife(currentRef.current.at, currentRef.current.ttl, performance.now());
    stallWatch.current = watch;
    stallSeen.current = el.current ? bufferedEnd(el.current) : 0;
    stall.current = setTimeout(
      () => {
        stall.current = null;
        if (stale()) return;
        const media = el.current;
        if (!media || media.paused) return;
        const starved = watch && bufferedEnd(media) <= stallSeen.current;
        if (stallRenews(insideLife(currentRef.current.at, currentRef.current.ttl, performance.now()), starved)) void renew(media, "stall");
        else armStall();
      },
      watch ? NO_DATA_MS : STALL_MS,
    );
  };

  const onWaiting = armStall;

  const onTime = () => {
    const media = el.current;
    if (!media) return;
    renewals.current = afterProgress(renewals.current, media.currentTime);
    if (canSave() && !media.paused && !media.ended && clock.current.tick(performance.now(), media.currentTime)) saveNow(media);
    // The picture check (decision 271): by media time, once per file, for a video only.
    // A hidden page or an element that plays on another device decodes no video here, so nothing is counted; the count starts again when it shows / comes back.
    if (kind === "video" && !noPic && media instanceof HTMLVideoElement) {
      if (document.visibilityState !== "visible" || playsRemotely(media)) {
        pictureFrom.current = null;
        framesFrom.current = null;
      } else if (pictureFrom.current === null) {
        pictureFrom.current = media.currentTime;
        framesFrom.current = decodedFrames(media);
      } else if (noPicture(pictureFrom.current, media.currentTime, media.videoWidth, media.videoHeight)) setNoPic(true);
      else if (noFrames(pictureFrom.current, media.currentTime, framesFrom.current, decodedFrames(media), media.videoWidth, media.videoHeight)) {
        // A picture size with no decoded frame (a file the browser reads as sound only): the decoder frame takes over at
        // the element's place when it may run, else the notice says the picture is missing.
        const next = frameStart(type);
        if (next === "no") setNoPic(true);
        else {
          const place = { at: media.currentTime, play: !media.paused };
          media.pause();
          toFrame(next, place);
        }
      }
    }
  };

  const onPlay = () => {
    clearStall();
    setNeedPress(false);
    playStateRef.current?.(true);
    playingRef.current?.();
  };

  const onPause = () => {
    playStateRef.current?.(false);
    const media = el.current;
    if (
      media &&
      media.readyState >= 1 &&
      !pending.current &&
      canSave() &&
      !media.ended &&
      clock.current.pause(performance.now(), media.currentTime)
    ) {
      saveNow(media);
    }
  };

  const onEnd = () => {
    playStateRef.current?.(false);
    // A file that ends keeps position 0, so its next play starts at the beginning.
    clock.current.ended(performance.now());
    const media = el.current;
    if (media && canSave()) saveRef.current?.(0, Number.isFinite(media.duration) ? media.duration : 0);
    endedRef.current?.();
  };
  // refusedNote shows the press-Play note when the browser refused to play for want of a gesture. Any other rejection is
  // left as it was (the element's own error events report a file that cannot play).
  const refusedNote = (err: unknown) => {
    if (refusedPlay(err)) setNeedPress(true);
  };
  // The owner hears the note too, so a bar that is out of view can show it. It is cleared with the note.
  useEffect(() => {
    pressRef.current?.(needPress);
  }, [needPress]);

  const attach = (node: HTMLMediaElement | null) => {
    el.current = node;
    setMediaEl(node);
  };
  useEffect(() => {
    elementRef.current?.(cast ?? mediaEl);
    return () => elementRef.current?.(null);
  }, [mediaEl, cast]);

  useEffect(() => {
    if (!cast) return;
    const play = () => onPlay();
    const pause = () => playStateRef.current?.(false);
    const end = () => {
      if (loop) {
        cast.currentTime = 0;
        void cast.play();
      } else onEnd();
    };
    cast.addEventListener("play", play);
    cast.addEventListener("pause", pause);
    cast.addEventListener("ended", end);
    return () => {
      cast.removeEventListener("play", play);
      cast.removeEventListener("pause", pause);
      cast.removeEventListener("ended", end);
    };
  }, [cast, loop]);

  // addCues turns parsed cues into the element's own, placed above the bar and shifted by the offset in force. A cue the
  // browser will not take is left out; the others show.
  const addCues = (tt: TextTrack, cues: Cue[]) => {
    const coarse = window.matchMedia?.("(pointer: coarse)").matches ?? false;
    for (const c of cues) {
      try {
        const cue = new window.VTTCue(c.start, c.end, c.text);
        placeCue(cue, coarse);
        cueOriginals.set(cue, { start: c.start, end: c.end });
        shiftCue(cue, offsetRef.current);
        tt.addCue(cue);
      } catch {
        // A cue the browser will not take is left out; the others show.
      }
    }
  };

  // The subtitle tracks are added to the element once it exists. The browser draws their cues; none is shown until picked.
  // Beside files come first, then tracks loaded for this viewing.
  useEffect(() => {
    const media = mediaEl;
    if (!(media instanceof HTMLMediaElement) || kind !== "video" || !tracks || tracks.length === 0 || typeof window.VTTCue === "undefined") return;
    const made: TextTrack[] = [];
    for (const track of tracks) {
      const tt = media.addTextTrack("subtitles", track.label);
      addCues(tt, track.cues);
      tt.mode = "disabled";
      made.push(tt);
    }
    textTracks.current = [...made, ...loaded.current.map((l) => l.tt)];
    const selectedEmbedded = [...embeddedLoaded.current].find(([, trackIndex]) => trackIndex === subs.active)?.[0];
    embeddedLoaded.current.clear();
    loaded.current.forEach((item, i) => {
      if (item.embeddedIndex !== undefined) embeddedLoaded.current.set(item.embeddedIndex, made.length + i);
    });
    const active = selectedEmbedded !== undefined ? embeddedLoaded.current.get(selectedEmbedded) ?? -1 : subs.active;
    textTracks.current.forEach((tt, i) => { tt.mode = i === active ? "showing" : "disabled"; });
    setSubs((s) => ({ ...s, labels: [...tracks.map((track) => track.label), ...loaded.current.map((l) => l.label)], baseCount: tracks.length, active }));
    return () => {
      for (const tt of made) tt.mode = "disabled";
      textTracks.current = [];
    };
  }, [mediaEl, tracks, kind]);

  useEffect(() => {
    setSubs((s) => ({ ...s, embedded: embeddedTracks?.tracks ?? [], embeddedState: embeddedTracks?.state ?? "off" }));
  }, [embeddedTracks]);

  useEffect(() => {
    if (!embeddedSubtitlesListOf || embeddedTracks?.state !== "pending") return;
    let live = true;
    let count = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const poll = async () => {
      if (!live || count >= 10) return;
      count++;
      try {
        const next = await embeddedListRef.current?.();
        if (!next) return;
        if (!live) return;
        setSubs((s) => ({ ...s, embedded: next.tracks, embeddedState: next.state }));
        if (next.state === "pending") timer = setTimeout(() => void poll(), Math.max(1, next.retryAfter) * 1000);
      } catch { /* A later file open can retry a failed metadata request. */ }
    };
    timer = setTimeout(() => void poll(), Math.max(1, embeddedTracks.retryAfter) * 1000);
    return () => { live = false; if (timer) clearTimeout(timer); };
  }, [embeddedTracks?.state, embeddedTracks?.retryAfter]);

  useEffect(() => {
    setChapterItems(chapters?.chapters ?? []);
    setChapterState(chapters?.state ?? "off");
  }, [chapters]);

  useEffect(() => {
    if (!chaptersOf || chapters?.state !== "pending") return;
    let live = true;
    let count = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const poll = async () => {
      if (!live || count >= 10) return;
      count++;
      try {
        const next = await chaptersOfRef.current?.();
        if (!next) return;
        if (!live) return;
        setChapterItems(next.chapters);
        setChapterState(next.state);
        if (next.state === "pending") timer = setTimeout(() => void poll(), Math.max(1, next.retryAfter) * 1000);
      } catch { /* Chapter metadata does not affect playback. */ }
    };
    timer = setTimeout(() => void poll(), Math.max(1, chapters.retryAfter) * 1000);
    return () => { live = false; if (timer) clearTimeout(timer); };
  }, [chapters?.state, chapters?.retryAfter]);

  // pickTrack shows the chosen subtitle track, or none for -1.
  const pickTrack = (i: number) => {
    textTracks.current.forEach((tt, j) => {
      tt.mode = j === i ? "showing" : "disabled";
    });
    setSubs((s) => { const { preparing: _preparing, ...next } = s; return { ...next, active: i }; });
  };

  const waitForEmbedded = (seconds: number) => new Promise<void>((resolve) => {
    let timer: number;
    const finish = () => {
      window.clearTimeout(timer);
      finishEmbeddedWaits.current.delete(finish);
      resolve();
    };
    timer = window.setTimeout(finish, Math.max(1, seconds) * 1000);
    finishEmbeddedWaits.current.add(finish);
  });

  // markChoice makes the pick just made the newest one, and returns its generation, so a loaded file can tell whether its
  // read is still the newest choice when it ends. An embedded pick records the index it wants; anything else wants none.
  const markChoice = (embedded: number | null): number => {
    embeddedPickGeneration.current++;
    embeddedWanted.current = embedded;
    return embeddedPickGeneration.current;
  };

  const pickEmbedded = async (index: number) => {
    markChoice(index);
    if (embeddedFetching.current.has(index)) {
      setSubs((s) => ({ ...s, preparing: index }));
      return;
    }
    const loadedIndex = embeddedLoaded.current.get(index);
    if (loadedIndex !== undefined) { pickTrack(loadedIndex); return; }
    if (embeddedFailed.current.has(index)) {
      setSubs((s) => { const { preparing: _preparing, ...next } = s; return next; });
      setEmbeddedNotice(true);
      return;
    }
    if (!embeddedSubtitleOf || !el.current) return;
    embeddedFetching.current.add(index);
    embeddedCancelled.current = false;
    setEmbeddedNotice(false);
    setSubs((s) => ({ ...s, preparing: index }));
    const began = Date.now();
    try {
      while (Date.now() - began < 15 * 60 * 1000 && el.current && !embeddedCancelled.current) {
        let result: { state: "ready"; text: string } | { state: "pending"; retryAfter: number };
        try {
          result = await embeddedSubtitleOf(index);
        } catch (err) {
          if (embeddedCancelled.current) return;
          if (err instanceof ApiError && err.status === 429) {
            await waitForEmbedded(err.retryAfter);
            continue;
          }
          embeddedFailed.current.add(index);
          if (embeddedWanted.current === index) setEmbeddedNotice(true);
          return;
        }
        if (embeddedCancelled.current) return;
        if (result.state === "ready") {
          const cues = parseCues(result.text);
          if (cues.length === 0) {
            embeddedFailed.current.add(index);
            if (embeddedWanted.current === index) setEmbeddedNotice(true);
            return;
          }
          const media = el.current;
          if (!(media instanceof HTMLMediaElement) || kind !== "video" || typeof window.VTTCue === "undefined") return;
          const tr = subs.embedded.find((item) => item.index === index);
          const title = tr ? embeddedTrackLabel(tr) : mt("media.tr2.trackN", { n: index + 1 });
          const tt = media.addTextTrack("subtitles", title);
          addCues(tt, cues);
          tt.mode = "disabled";
          loaded.current.push({ label: title, tt, embeddedIndex: index });
          textTracks.current.push(tt);
          const globalIndex = textTracks.current.length - 1;
          embeddedLoaded.current.set(index, globalIndex);
          if (embeddedWanted.current === index) pickTrack(globalIndex);
          setSubs((s) => ({ ...s, labels: [...s.labels, title] }));
          return;
        }
        await waitForEmbedded(result.retryAfter);
      }
      if (!embeddedCancelled.current) {
        embeddedFailed.current.add(index);
        if (embeddedWanted.current === index) setEmbeddedNotice(true);
      }
    } catch {
      if (!embeddedCancelled.current) {
        embeddedFailed.current.add(index);
        if (embeddedWanted.current === index) setEmbeddedNotice(true);
      }
    } finally {
      embeddedFetching.current.delete(index);
      setSubs((s) => {
        if (s.preparing !== index) return s;
        const { preparing: _preparing, ...next } = s;
        return next;
      });
    }
  };

  // setOffsetTo shifts every cue of every track of this video to the offset, clamped and on tenths, and keeps it for the
  // file when its key is known. A storage that refuses keeps the choice for this page.
  const setOffsetTo = (v: number) => {
    const off = clampOffset(v);
    offsetRef.current = off;
    setOffset(off);
    for (const tt of textTracks.current) shiftTrack(tt, off);
    if (subtitleKey) writePref(`selfcloud.subtitleOffset.${userId ?? "visitor"}.${subtitleKey}`, String(off));
  };

  // pickSize applies the person's cue size and keeps it under their own key.
  const pickSize = (s: SubtitleSize) => {
    setSize(s);
    writePref(`selfcloud.subtitleSize.${userId ?? "visitor"}`, s);
  };

  // addLoadedTrack is the shared tail of a loaded subtitle file (from this device or the drive): with cues it becomes a
  // track named after the file and shown at once; with none, the note under the bar says so and nothing is added. It
  // lasts while this video is open.
  const addLoadedTrack = (name: string, cues: Cue[], generation: number) => {
    const media = el.current;
    if (!(media instanceof HTMLMediaElement)) return;
    if (cues.length === 0) {
      setSubsNote(true);
      return;
    }
    const tt = media.addTextTrack("subtitles", name);
    addCues(tt, cues);
    tt.mode = "disabled";
    loaded.current.push({ label: name, tt });
    textTracks.current.push(tt);
    const i = textTracks.current.length - 1;
    setSubs((s) => ({ ...s, labels: [...s.labels, name] }));
    // A read that ends after a newer choice was made adds its track but does not show it.
    if (generation === embeddedPickGeneration.current) pickTrack(i);
  };

  // loadFile reads a subtitle file from this device, in the browser only: no request of any kind carries the file or its
  // text. Only its first MAX_SUBTITLE_BYTES are read.
  const loadFile = async (file: File, generation: number) => {
    const media = el.current;
    if (!media || kind !== "video" || typeof window.VTTCue === "undefined") return;
    setSubsNote(false);
    let cues: Cue[] = [];
    try {
      const bytes = new Uint8Array(await file.slice(0, MAX_SUBTITLE_BYTES).arrayBuffer());
      cues = parseCues(decodeSubtitle(bytes, currentLang(), file.size > MAX_SUBTITLE_BYTES));
    } catch {
      // A file that cannot be read gives no track; the note says none were found.
    }
    addLoadedTrack(file.name, cues, generation);
  };

  // pickDriveSubtitle reads the subtitle file the picker chose from the drive, through the read the owner gave (a byte
  // range of the file's first MAX_SUBTITLE_BYTES). An answer of 200 or 206 gives its bytes, decoded and parsed as a
  // device file's; no cues, another status or a failed read gives the note. Nothing is uploaded or saved. The session
  // guard (decision 222) sends no read once the session has changed, and drops an answer that arrives after it has.
  const pickDriveSubtitle = async (node: Node, generation: number) => {
    setPickOpen(false);
    const media = el.current;
    if (!media || kind !== "video" || typeof window.VTTCue === "undefined" || !driveSubtitles) return;
    if (stale()) return;
    setSubsNote(false);
    let cues: Cue[] = [];
    try {
      const res = await driveSubtitles.read(node);
      if (stale()) return;
      if (res.status === 200 || res.status === 206) {
        const all = new Uint8Array(await res.arrayBuffer());
        const bytes = all.length > MAX_SUBTITLE_BYTES ? all.subarray(0, MAX_SUBTITLE_BYTES) : all;
        cues = parseCues(decodeSubtitle(bytes, currentLang(), node.size > MAX_SUBTITLE_BYTES));
      }
    } catch {
      // A read that fails gives no track; the note says none were found.
    }
    if (stale()) return;
    addLoadedTrack(node.name, cues, generation);
  };

  // A sign of data (the load starts, or more arrives) starts the no-data wait again, and a fresh link's stall watch.
  const onData = () => {
    const media = el.current;
    if (media) bufferedSeen.current = Math.max(bufferedSeen.current, bufferedEnd(media));
    armNoData();
    if (stall.current !== null && stallWatch.current) armStall();
  };

  const handlers = {
    onError,
    onLoadStart: onData,
    onProgress: onData,
    onLoadedMetadata: onLoaded,
    onWaiting,
    onPlay,
    // A resumed file (after a wait) reports playing too; the state is the same as on play.
    onPlaying: onPlay,
    onPause,
    onSeeking,
    onCanPlay: clearStall,
    onEmptied: clearStall,
    onTimeUpdate: onTime,
    onEnded: onEnd,
  };

  // frameEvent answers the frame's events as handlers answers the element's. It is read through a ref, so a frame's
  // listeners, set once, reach this render's handlers; an event from a frame that is no longer the player's is dropped.
  const frameEvent = useRef<(name: string, playback: FramePlayback) => void>(() => {});
  frameEvent.current = (name, playback) => {
    if (el.current !== playback) return;
    if (name === "error") onFrameError(playback);
    else if (name === "framereload") onFrameReload(playback);
    else if (name === "ended") onFrameEnded(playback);
    else if (name === "loadedmetadata") onLoaded();
    else if (name === "play" || name === "playing") onPlay();
    else if (name === "pause") onPause();
    else if (name === "seeking") onSeeking();
    else if (name === "timeupdate") onTime();
  };

  // The decoder frame: every link gets a frame of its own, made in the frame's box. It loads at the place a renewal resumes
  // at, or at the file's own place (framePlace), and goes when the link, the file, its document or the player does. A frame that cannot
  // be made (the browser refused it, or it never answered) is a format that cannot play.
  useEffect(() => {
    if (frame !== "yes" || !frameHost) return;
    const ctl = new AbortController();
    const r = resume.current;
    resume.current = null;
    const at = r ? r.at : framePlace();
    let playback: FramePlayback | null = null;
    FramePlayback.open(frameHost, { signal: ctl.signal }).then(
      (opened) => {
        if (ctl.signal.aborted) {
          opened.close();
          return;
        }
        playback = opened;
        for (const name of FRAME_EVENTS) opened.addEventListener(name, () => frameEvent.current(name, opened));
        el.current = opened;
        opened.load(current.url, at * 1000);
        if (r?.play) playNow(opened);
        setMediaEl(opened);
      },
      () => {
        if (ctl.signal.aborted || stale()) return;
        failRef.current({ kind: "unsupported" });
      },
    );
    return () => {
      ctl.abort();
      playback?.close();
      if (playback !== null && el.current === playback) {
        el.current = null;
        setMediaEl(null);
      }
    };
    // The place is read once, as the frame starts (resume, framePlace): the frame's box is set after the player mounts, so
    // StrictMode's second run of a mount never reaches here. A new link, a new box or the switch to the frame makes a frame.
  }, [frame, frameHost, current, frameRestart]);

  // The phone's prompt: Play is kept for the tab, so the next frame starts at once; Cancel leaves the player's message.
  const playInFrame = () => {
    rememberPhonePlay();
    setFrame("yes");
  };
  // A timeline reads left to right in every language, so the controls are not mirrored.
  return (
    <div ref={setStageEl} className="media-stage" data-kind={kind} dir="ltr" data-testid="media-stage">
      {kind === "video" && frame === "yes" ? (
        // The decoder frame's box, where the video would be. The frame inside takes no input: the bar and the keys drive it.
        <div ref={setFrameHost} className="media-picture" role="img" aria-label={name} data-testid="media-decoder" />
      ) : kind === "video" && frame === "ask" ? (
        <div className="media-picture media-decoder-ask" data-testid="media-decoder-ask">
          <Alert
            type="info"
            message={mt("media.player.decoderAsk")}
            action={
              <Space direction="vertical">
                <Button size="small" type="primary" onClick={playInFrame}>
                  {t("files.media.play")}
                </Button>
                <Button size="small" onClick={() => failRef.current({ kind: "unsupported" })}>
                  {t("common.cancel")}
                </Button>
              </Space>
            }
          />
        </div>
      ) : kind === "video" ? (
        // playsInline keeps the picture in its place on iPhone, where a video would otherwise open the system player.
        // Explicitly allow AirPlay so legacy Safari hosts keep this video eligible for the native picker.
        <video ref={attach} src={current.url} aria-label={name} dir="ltr" loop={loop} playsInline x-webkit-airplay="allow" className={`media-picture media-cue-${size}`} {...handlers} />
      ) : (
        <audio ref={attach} src={current.url} aria-label={name} dir="ltr" loop={loop} className="media-sound" {...handlers} />
      )}
      {kind === "audio" && art}
      {/* The sound plays with no picture (decision 271): said once, above the bar, without stopping the sound. The words
          never claim the file has a picture: one with no video track looks the same to the browser. */}
      {kind === "video" && noPic && (
        <Alert
          className="media-picture-note"
          type="info"
          role="status"
          message={mt("media.player.noPicture")}
          action={
            onDownload ? (
              <Button size="small" onClick={onDownload}>
                {t("files.act.download")}
              </Button>
            ) : undefined
          }
        />
      )}
      <MediaControls
        media={cast ?? mediaEl}
        cast={castSource && mediaEl instanceof HTMLMediaElement ? { source: castSource, local: mediaEl, onPlayback: setCast } : undefined}
        fileKey={subtitleKey}
        kind={kind}
        stage={stageEl}
        nav={nav}
        needPress={needPress}
        onNeedPress={setNeedPress}
        subtitles={
          // Subtitles are the element's text tracks: the decoder frame has none, so its bar has no Subtitles menu.
          !cast && kind === "video" && frame === "no"
            ? {
                ...subs,
                onPick: (i: number) => { markChoice(null); pickTrack(i); },
                onLoad: (f: File) => {
                  const generation = markChoice(null);
                  setSubs((s) => { const { preparing: _preparing, ...next } = s; return next; });
                  void loadFile(f, generation);
                },
                onChoose: driveSubtitles ? () => setPickOpen(true) : undefined,
                embedded: subs.embedded.map((track) => ({ ...track, displayLabel: embeddedTrackLabel(track) })),
                embeddedState: subs.embeddedState,
                embeddedLoaded: Object.fromEntries(embeddedLoaded.current),
                preparing: subs.preparing,
                notice: embeddedNotice,
                onPickEmbedded: (i) => void pickEmbedded(i),
                offset,
                onOffset: setOffsetTo,
                size,
                onSize: pickSize,
              }
            : undefined
        }
        active={active}
        keysInBox={keysInBox}
        phone={phone}
        marks={marks}
        frames={frames}
        lyrics={lyrics}
        chapters={chapterState === "ready" ? chapterItems.map((item, i) => ({ ...item, title: item.title || mt("media.tr2.chapterN", { n: i + 1 }) })) : []}
      />
      {kind === "video" && subsNote && (
        <p role="status" className="media-subs-note" data-testid="media-subs-none">
          {t("files.media.subtitlesNone")}
        </p>
      )}
      {kind === "video" && driveSubtitles && pickOpen && (
        <Suspense fallback={null}>
          <PickFiles
            title={t("files.media.subtitlesChooseTitle")}
            action={t("files.media.subtitlesChooseUse")}
            spaces={driveSubtitles.spaces}
            startAt={driveSubtitles.startAt}
            accept={(n: Node) => /\.(srt|vtt)$/i.test(n.name)}
            onPick={(nodes) => {
              const n = nodes[0];
              if (n) {
                const generation = markChoice(null);
                setSubs((s) => { const { preparing: _preparing, ...next } = s; return next; });
                void pickDriveSubtitle(n, generation);
              }
            }}
            onClose={() => setPickOpen(false)}
          />
        </Suspense>
      )}
    </div>
  );
}
