// SPDX-License-Identifier: AGPL-3.0-or-later

import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Alert, Button, Modal, Space } from "antd";
import IconButton from "../IconButton";
import { ListMusic, X } from "lucide-react";
import { ApiError } from "../../lib/apiError";
import { useT } from "../../lib/i18n";
import { useMT } from "../../lib/media/i18n";
import { sessionChanged } from "../../lib/session";
import { kindOf } from "../../lib/files/kind";
import { Pager } from "../../lib/files/pager";
import { isPopupTarget } from "../../lib/files/mediaKeys";
import { setSleep, stopsAtEnd } from "../../lib/files/sleepTimer";
import {
  addEnd,
  addNext,
  advance,
  appendPage,
  back,
  choose,
  cycleRepeat,
  failed,
  move,
  newQueue,
  played,
  remove,
  restricted,
  toggleShuffle,
  type Entry,
  type Queue,
} from "../../lib/files/queue";
import { getQueueControl, setQueueControl } from "../../lib/files/queueControl";
import type { Node } from "../../lib/files/types";
import type { SubtitleTrack } from "../../lib/files/subtitles";
import type { ChapterList, EmbeddedSubtitleList } from "../../lib/files/api";
import type { Resume } from "../../lib/files/resume";
import MediaPlayer, { type DriveSubtitles, type Link, type MediaFailure } from "./MediaPlayer";
import type { Playback } from "../../lib/files/media";
import MediaQueue, { type MediaQueueProps } from "./MediaQueue";
import MediaPlaylists from "./MediaPlaylists";
import { replaceEntries as replaceQueueEntries } from "../../lib/files/queue";
import { usePaletteOrLight } from "../../theme/theme";
import MediaArt from "./MediaArt";
import MediaPhone from "./MediaPhone";
import { useBookmarks } from "./useBookmarks";
import type { BookmarkApi, Marks } from "../../lib/files/bookmarks";
import type { Frames } from "../../lib/files/frame";
import type { LyricsGetter } from "../../lib/media/api";

// The Media page's queue is a table (mp1b). It is lazy, so the viewer's drawer and the first load never load Listing for
// it; the drawer keeps the panel (MediaQueue).
const MediaQueueTable = lazy(() => import("./MediaQueueTable"));

// DRAWER_ID names the playlist drawer for the toggle's aria-controls.
const DRAWER_ID = "media-drawer";

// MediaPlaylist plays a list of video and audio files one after another, with the panel that shows the list. The list is
// the folder's playable files, read a page at a time as the player reaches their end (Pager), or the selection the person
// chose to play. The queue decides what plays (lib/files/queue.ts); this component starts the link of each file, reports
// the outcome back to the queue, and moves on. A file that fails is marked, its message stays on screen for SKIP_MS, and
// then the next file plays. A file the person may not download gets no link and is skipped at once.

// SKIP_MS is how long a failed file stays on screen, with its message, before the next file plays.
export const SKIP_MS = 2500;

// LOADING_GUARD_MS is how long the file on screen may show "loading" with no link request on its way before the playlist
// asks for its link once more; a file still loading after a second wait fails as a file that cannot play (decision 271).
export const LOADING_GUARD_MS = 20_000;

// Status is the state of the link of the file on screen.
// restricted: the server refused the link because the person may not download the file; it is shown, then skipped.
type Status = "loading" | "ready" | "error" | "unsupported" | "restricted";

interface Current {
  id: string;
  status: Status;
  link?: Link;
  // resume is what is known of the place stopped at (resume.ts); tracks are the file's subtitle tracks, when read.
  resume?: Resume;
  tracks?: SubtitleTrack[];
  embedded?: EmbeddedSubtitleList;
  chapters?: ChapterList;
}

export interface MediaPlaylistProps {
  castLink?: import("../../lib/files/chromecast").CastLink;
  // start is the file that plays first.
  start: Node;
  // folder reads the folder's playable files, a page at a time.
  folder: Pager;
  // selection, when given, is the list to play instead of the folder's files. The folder is then used only by the add
  // panel.
  selection?: Node[];
  // shuffle starts the queue with shuffle on, dealt as the queue's own Shuffle button deals it. Left out, the queue starts in
  // order. The Playlists tab's Shuffle and play sets it.
  shuffle?: boolean;
  // saved shows the saved playlists under the queue (decision 58). The signed-in player sets it; a share page does not,
  // since a share has no saved state.
  saved?: boolean;
  // fetchLink asks for a link to a file the person may play; it throws when the link is refused (ApiError
  // download_restricted, when the person may not download the file).
  fetchLink: (node: Node, renew?: boolean) => Promise<Link>;
  // prefetchLink, when given, is told the file that plays after the current one, once the current one plays, so its link
  // is ready. It loads no bytes. Share pages leave it out.
  prefetchLink?: (node: Node) => void;
  // onPosition is told the file on screen's place in the list, "2 / 3", so the viewer's header can show it.
  onPosition?: (pos: { position: number; total: string }) => void;
  // onCurrent is told which file is on screen, so the viewer can show its name.
  onCurrent?: (node: Node | null) => void;
  // onLost is asked when the link to a file is refused (401 or 404). It answers whether the share itself is gone, after
  // a check of the share: true stops the playlist; false makes the refusal that one file's failure, and the playlist moves on.
  onLost?: (err: unknown) => Promise<boolean>;
  // resumeOf reads where the person stopped in a file (Resume, resume.ts). It does not fail: a failed read is "unknown".
  // Only a signed-in session has one: a share page keeps no saved place.
  resumeOf?: (node: Node) => Promise<Resume>;
  // onPress is told whether the press-Play note shows for the file on screen.
  onPress?: (v: boolean) => void;
  // saveOf keeps the place in a file: its position and length, in seconds. Only a signed-in session keeps one.
  saveOf?: (node: Node, position: number, duration: number) => void;
  // subtitlesOf reads the subtitle tracks of a video; a failure gives none. Audio files are never asked.
  subtitlesOf?: (node: Node) => Promise<SubtitleTrack[]>;
  embeddedSubtitlesOf?: (node: Node) => Promise<EmbeddedSubtitleList>;
  chaptersOf?: (node: Node) => Promise<ChapterList>;
  embeddedSubtitleOf?: (nodeId: string, index: number) => Promise<{ state: "ready"; text: string } | { state: "pending"; retryAfter: number }>;
  // driveSubtitles, when given, lets the player's Subtitles menu choose a subtitle file from the drive. A share page
  // gives none, so its menu is unchanged.
  driveSubtitles?: DriveSubtitles;
  // onElement is given the player's element as it comes and goes, and onNav the playlist's Previous and Next, so the owner
  // of a session can play through them from outside the viewer.
  onElement?: (el: Playback | null) => void;
  onNav?: (nav: { next: () => void; previous: () => void }) => void;
  // active says the viewer shows the playlist, so the player reads its keys. A session kept for audio alone does not.
  active?: boolean;
  // toggleSlot is the element the Playlist button is drawn into, on the owner's head row beside Download (the viewer and
  // the share page each give one). Given as undefined, the button keeps a row of its own above the screen; given as null,
  // the slot is not on screen yet and no button is drawn.
  toggleSlot?: HTMLElement | null;
  // queueSlot is the Media page's place for the queue (decision 186). Given as an element, the queue is drawn into it,
  // below the player, with no drawer and no Playlist toggle; given as null, no queue is drawn. Undefined keeps the
  // viewer's drawer, exactly as before.
  queueSlot?: HTMLElement | null;
  // barQueueSlot is the mini bar's place for the queue panel (slice pb1). Given an element, the queue list the viewer's
  // drawer draws is drawn there instead, and the viewer's own drawer is not drawn: the bar shows one queue, not two.
  barQueueSlot?: HTMLElement | null;
  barStatusSlot?: HTMLElement | null;
  // phone says the album-page layout is on (mp7): the queue is the table in the flow below the player, the large transport
  // and the actions are drawn by MediaPhone, and the saved playlists open in a dialog from the Playlist action. A share
  // page and every wider window leave this false and keep the drawer and the bar as they were.
  phone?: boolean;
  // onDetails opens the playing file's Details, and onDownload downloads it; the phone action row draws them, and the
  // player's no-picture notice offers onDownload too (decision 271). onDownload is given only when the person may download
  // the file.
  onDetails?: () => void;
  onDownload?: () => void;
  // onSource is told the name of the saved playlist that replaced the queue (null when none), so the owner's header can
  // name it when the file's tags have no album.
  onSource?: (name: string | null) => void;
  // bookmarks, when the signed-in person may keep bookmarks (decision 218), gives the player its marks and its lazy list.
  // A share page and an impersonated session get none.
  bookmarks?: BookmarkApi;
  onMarks?: (marks: Marks | undefined) => void;
  // frames, when the signed-in person may keep a frame in their own My files (decision 231), gives the player's More
  // menu its Save frame item on a video. A share page, an impersonated session and a person without a personal space
  // get none; the phone album page is audio only and never draws it.
  frames?: Frames;
  // lyrics, when the signed-in person may read lyrics (mu3b), gives an audio file whose tags say it has lyrics the
  // player's Lyrics button and panel. A share page and an impersonated session get none.
  lyrics?: LyricsGetter;
}

export default function MediaPlaylist({
  start,
  folder,
  selection,
  shuffle = false,
  saved = false,
  fetchLink,
  prefetchLink,
  castLink,
  onPosition,
  onCurrent,
  onLost,
  resumeOf,
  saveOf,
  subtitlesOf,
  embeddedSubtitlesOf,
  chaptersOf,
  embeddedSubtitleOf,
  driveSubtitles,
  onPress,
  onElement,
  onNav,
  active = true,
  toggleSlot,
  queueSlot,
  barQueueSlot,
  barStatusSlot,
  phone = false,
  onDetails,
  onDownload,
  onSource,
  bookmarks,
  onMarks,
  frames,
  lyrics,
}: MediaPlaylistProps) {
  const castSession = useRef("");
  const { t } = useT();
  const { t: mt } = useMT();
  const palette = usePaletteOrLight();
  // drawer says the playlist drawer is open. It is closed on every opening of the viewer (active turns on), and it is not
  // kept: closing the viewer resets it (decision 63).
  const [drawer, setDrawer] = useState(false);
  const toggleRef = useRef<HTMLButtonElement | null>(null);
  const closeRef = useRef<HTMLButtonElement | null>(null);
  useEffect(() => {
    if (!active) setDrawer(false);
  }, [active]);
  // Opening moves the focus into the drawer; closing by the person returns it to the toggle. A close the viewer makes (the
  // viewer is hidden) does not move the focus.
  // The focus moves in the task after the open: a press moves the focus to the toggle as it lands. A closed drawer is inert (out of
  // the focus order and the accessibility tree) and off the screen, not visibility: hidden, which Chrome keeps hidden for a moment
  // after the open, so the focus failed.
  useEffect(() => {
    if (!drawer) return;
    const id = window.setTimeout(() => closeRef.current?.focus(), 0);
    return () => window.clearTimeout(id);
  }, [drawer]);
  const closeDrawer = () => {
    setDrawer(false);
    toggleRef.current?.focus();
  };
  // Escape closes the drawer first, and the viewer only with the drawer closed. It is read in the capture phase so the viewer's
  // own Escape never sees it. A combo box or menu that is open, and a dialog (not the viewer), take their own Escape.
  useEffect(() => {
    if (!drawer) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      const at = e.target instanceof HTMLElement ? e.target : null;
      if (at !== null && at !== toggleRef.current && at.getAttribute("aria-expanded") === "true") return;
      // A popup the page drew (a row's menu, a confirm) takes its own Escape.
      if (isPopupTarget(at)) return;
      e.preventDefault();
      e.stopPropagation();
      setDrawer(false);
      toggleRef.current?.focus();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [drawer]);
  const lostRef = useRef(onLost);
  lostRef.current = onLost;
  const resumeRef = useRef(resumeOf);
  resumeRef.current = resumeOf;
  const saveRef = useRef(saveOf);
  saveRef.current = saveOf;
  const subsRef = useRef(subtitlesOf);
  subsRef.current = subtitlesOf;
  // playing says whether the file on screen plays now; the queue's current row shows it.
  const [playing, setPlaying] = useState(false);
  // el is the element that plays, kept here so the phone transport can drive it; it is the same element the owner is given
  // through onElement, never made again for the phone layout.
  const [el, setEl] = useState<Playback | null>(null);
  const giveElement = (e: Playback | null) => {
    setEl(e);
    onElement?.(e);
  };
  // plOpen says the saved-playlists dialog is open (the phone Playlist action). It closes when the window leaves phone width.
  const [plOpen, setPlOpen] = useState(false);
  useEffect(() => {
    if (!phone) setPlOpen(false);
  }, [phone]);
  // fromSaved is set when a saved playlist replaces the queue. Such a queue ends at its own end: the folder it came from
  // is not read on, so the playlist never plays the folder's files after its own (slice x4).
  const [fromSaved, setFromSaved] = useState(false);
  const paged = selection === undefined && !fromSaved;
  const [q, setQ] = useState<Queue>(() => {
    // At mount no saved playlist has replaced the queue, so the list is the folder's when no selection was given.
    const base = selection === undefined ? folder.loaded : selection;
    const list = base.some((n) => n.id === start.id) ? base : [start, ...base];
    // shuffle deals the round through toggleShuffle, the same call the queue's own Shuffle button makes.
    return newQueue(list, start.id, { shuffle, repeat: "off" });
  });
  // qRef is the queue as it is now. Steps that wait for a page read it, not the value the render had.
  const qRef = useRef(q);
  const [current, setCurrent] = useState<Current | null>(null);
  // stop says why the playlist has no file to play: the end of the list, or no file in it could play. Null while a file plays.
  // "lost" is a share that has gone (the share's own check said so); "unreadable" is a page of the folder that could not be
  // read, so the playlist cannot tell whether a file is still to come. "session" is a session that ended or changed while the
  // playlist was on screen (decision 271). The others are the queue's reasons (lib/files/queue.ts).
  const [stop, setStop] = useState<null | "end" | "failed" | "none" | "empty" | "lost" | "unreadable" | "session">(null);
  const [busy, setBusy] = useState(false);
  const [moreFailed, setMoreFailed] = useState(false);
  const [adding, setAdding] = useState(false);
  // skip is the pause before a failed file is passed over, and the file it is for. The timer acts only while that file is
  // still on screen: a choice the person makes meanwhile cancels it (cancelSkip).
  const skip = useRef<{ timer: ReturnType<typeof setTimeout>; id: string } | null>(null);
  // epoch counts the files the playlist starts. The player is keyed by it, so a file that plays again (the only file under
  // repeat all) starts from the beginning.
  const [epoch, setEpoch] = useState(0);
  const fetchRef = useRef(fetchLink);
  fetchRef.current = fetchLink;
  // stale says the session the playlist mounted under has ended. The skip timer and the link fetch then send nothing
  // and report nothing, in the window between the sign-out and the owner's unmount (decision 224).
  const stale = useRef(sessionChanged()).current;
  // linkReq numbers the link requests of the file on screen: an answer acts only while its request is the latest one, and
  // busy says that request is still on its way. Leaving the file, or starting it again, makes every earlier answer stale.
  const linkReq = useRef({ n: 0, busy: false });
  // ticket numbers the steps and picks. A step that is not the latest one does nothing once its wait ends: a pick or a
  // newer Next made meanwhile wins.
  const ticket = useRef(0);
  // alive is false once the viewer has closed, so no page is read for a playlist nobody sees.
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      ticket.current++;
    };
  }, []);
  // shuffling is set while a shuffle is loading the folder for its round; a second press meanwhile does nothing.
  const shuffling = useRef(false);

  const commit = (next: Queue) => {
    qRef.current = next;
    setQ(next);
  };

  const cancelSkip = () => {
    if (skip.current !== null) clearTimeout(skip.current.timer);
    skip.current = null;
  };
  useEffect(() => cancelSkip, []);

  // The running queue's control for the page outside the player (the Playlists tab's Play next). It reads the queue as it is
  // at the call, so an add lands after whatever plays now. It is registered while the playlist is mounted and taken back on
  // unmount, only while it is still the one registered, so a newer session's control is never dropped by an older leave.
  useEffect(() => {
    const control = { addNext: (n: Node) => commit(addNext(qRef.current, n)) };
    setQueueControl(control);
    return () => {
      if (getQueueControl() === control) setQueueControl(null);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- the control reads the queue's own ref at each call
  }, []);

  const currentId = q.current;
  const currentNode = currentId === null ? undefined : q.entries.find((e) => e.node.id === currentId)?.node;

  // The bookmarks of the file that plays (decision 218): its marks for the bar and the phone, and the lazy list dialog.
  const { marks, dialog: bookmarksDialog } = useBookmarks(bookmarks, currentNode?.id ?? null, el);
  useEffect(() => onMarks?.(marks), [marks, onMarks]);

  // loadMore reads the next page of the folder into the queue. It says whether the folder gave a page ("ok"), had no more
  // ("end"), or could not be read ("failed": the panel offers to try again, and the folder keeps its page).
  const loadMore = async (): Promise<"ok" | "end" | "failed"> => {
    if (!paged || qRef.current.capped) return "end";
    setBusy(true);
    try {
      const r = await folder.more();
      if (!alive.current) return "end";
      if (r.kind === "failed") {
        setMoreFailed(true);
        return "failed";
      }
      setMoreFailed(false);
      if (r.kind === "end") return "end";
      commit(appendPage(qRef.current, r.items).queue);
      return "ok";
    } finally {
      if (alive.current) setBusy(false);
    }
  };

  // step moves to the next file that can play, reading pages of the folder while the queue has nothing further loaded.
  // It ends when a file is chosen, the queue stops, or a page cannot be read. Each page read is one step of the loop, and
  // the folder is finite. A step superseded by a later pick or step does nothing when its wait ends.
  const step = async (from: Queue): Promise<void> => {
    const my = ++ticket.current;
    let cur = from;
    for (;;) {
      const a = advance(cur, paged && !cur.capped && folder.hasMore);
      if (a.kind === "play") {
        if (my !== ticket.current) return;
        commit(a.queue);
        setStop(null);
        setEpoch((e) => e + 1);
        return;
      }
      if (a.kind === "stop") {
        if (my !== ticket.current) return;
        commit(a.queue);
        setStop(a.reason);
        return;
      }
      const r = await loadMore();
      if (my !== ticket.current || !alive.current) return;
      if (r === "failed") {
        setStop("unreadable");
        return;
      }
      cur = qRef.current;
    }
  };

  // endStale stops the playlist once its session has ended or changed: the file on screen shows the stopped state, never an
  // endless "loading" (decision 271). Nothing more is asked for.
  const endStale = () => {
    cancelSkip();
    setStop("session");
  };

  // failFile marks the file on screen as one that cannot play, shows it so, and moves on after the pause.
  const failFile = (id: string, status: "error" | "unsupported") => {
    setCurrent({ id, status });
    commit(failed(qRef.current, id));
    scheduleSkip(id);
  };

  // askLink asks for the link of the file on screen. A refused link marks the file restricted and moves on at once; any
  // other failure marks it failed and moves on after the pause. An answer whose request is no longer the latest does
  // nothing; the latest one always applies to the file it was asked for, even when the state on screen was left on
  // another file.
  const askLink = (node: Node) => {
    const id = node.id;
    const my = ++linkReq.current.n;
    linkReq.current.busy = true;
    const mine = () => linkReq.current.n === my;
    fetchRef.current(node).then(
      (link) => {
        if (!mine()) return;
        linkReq.current.busy = false;
        if (stale()) {
          endStale();
          return;
        }
        const stamped = { ...link, at: link.at ?? performance.now() };
        setCurrent((c) => (c && c.id === id ? { ...c, status: "ready", link: stamped } : { id, status: "ready", link: stamped, resume: { kind: "unknown" }, tracks: [] }));
      },
      (err: unknown) => {
        if (!mine()) return;
        linkReq.current.busy = false;
        if (stale()) {
          endStale();
          return;
        }
        if (err instanceof ApiError && err.code === "download_restricted") {
          setCurrent({ id, status: "restricted" });
          commit(restricted(qRef.current, id));
          scheduleSkip(id);
          return;
        }
        // A refused credential (401) or a link that is gone (404) may mean the share is gone. The share decides, after
        // its own check; a file's 404 alone is that file's failure, and so is a check that fails.
        if (lostRef.current && err instanceof ApiError && (err.status === 401 || err.status === 404)) {
          lostRef.current(err).then(
            (lost) => {
              if (!mine()) return;
              if (lost) {
                cancelSkip();
                setStop("lost");
                return;
              }
              failFile(id, "error");
            },
            () => {
              if (mine()) failFile(id, "error");
            },
          );
          return;
        }
        failFile(id, "error");
      },
    );
  };

  // The link of the file on screen, asked for when the file changes or starts again.
  useEffect(() => {
    if (!currentNode) return;
    if (stale()) {
      endStale();
      return;
    }
    const id = currentNode.id;
    // A file the person may not download gets no request at all: the queue already knows it.
    const mark = qRef.current.entries.find((e) => e.node.id === id)?.mark;
    if (mark !== "ok") {
      void step(qRef.current);
      return;
    }
    let live = true;
    setCurrent({ id, status: "loading", resume: resumeRef.current ? { kind: "pending" } : { kind: "none" }, tracks: [] });
    setPlaying(false);
    // The link comes first and starts the file. The place and the subtitles come with it, not before it: a place that
    // arrives later applies while the file is in its first seconds (MediaPlayer), and the tracks attach when they come.
    // Neither read fails the file. Subtitles are asked for a video only.
    if (resumeRef.current) {
      resumeRef.current(currentNode).then(
        (r) => {
          if (live) setCurrent((c) => (c && c.id === id ? { ...c, resume: r } : c));
        },
        () => {
          if (live) setCurrent((c) => (c && c.id === id ? { ...c, resume: { kind: "unknown" } } : c));
        },
      );
    }
    if (subsRef.current && kindOf(currentNode) === "video") {
      subsRef.current(currentNode).then(
        (tracks) => {
          if (live) setCurrent((c) => (c && c.id === id ? { ...c, tracks } : c));
        },
        () => undefined,
      );
    }
    if (kindOf(currentNode) === "video" && embeddedSubtitlesOf) {
      embeddedSubtitlesOf(currentNode).then((embedded) => {
        if (live) setCurrent((c) => (c && c.id === id ? { ...c, embedded } : c));
      }).catch(() => undefined);
    }
    if (kindOf(currentNode) === "video" && chaptersOf) {
      chaptersOf(currentNode).then((value) => {
        if (live) setCurrent((c) => (c && c.id === id ? { ...c, chapters: value } : c));
      }).catch(() => undefined);
    }
    askLink(currentNode);
    return () => {
      live = false;
      // The answers still on their way are for a file no longer on screen, or for an earlier start of this one.
      linkReq.current = { n: linkReq.current.n + 1, busy: false };
    };
    // The link is asked for when the file on screen changes, or when the playlist starts a file again. The other values
    // are read through refs.
  }, [currentId, epoch]);

  useEffect(() => {
    onCurrent?.(currentNode ?? null);
    // Only the file on screen matters here.
  }, [currentId]);

  // scheduleSkip moves on to the next file after the pause that lets the message be read. It acts only if the file that
  // failed is still the one on screen.
  const scheduleSkip = (id: string) => {
    cancelSkip();
    const timer = setTimeout(() => {
      skip.current = null;
      if (stale() || qRef.current.current !== id) return;
      void step(qRef.current);
    }, SKIP_MS);
    skip.current = { timer, id };
  };

  // pick makes a file the person chose the one on screen: any pending skip is cancelled, the failure run starts again,
  // and a stop is cleared, so the player mounts for the file.
  const pick = (next: Queue) => {
    cancelSkip();
    ticket.current++;
    commit({ ...next, run: 0 });
    setStop(null);
    setEpoch((e) => e + 1);
  };

  // onFail is the player's report that the file could not play. A link the player could not renew (401 or 404) is asked
  // of onLost, the same as a refused link on the file's first request: the share may be gone, and then the page answers.
  const onFail = (f: MediaFailure) => {
    if (currentId === null) return;
    const id = currentId;
    if (f.kind === "error" && f.err instanceof ApiError && f.err.code === "download_restricted") {
      setCurrent({ id, status: "restricted" });
      commit(restricted(qRef.current, id));
      scheduleSkip(id);
      return;
    }
    const fail = () => {
      if (qRef.current.current !== id) return;
      failFile(id, f.kind === "unsupported" ? "unsupported" : "error");
    };
    if (f.kind === "error" && lostRef.current && f.err instanceof ApiError && (f.err.status === 401 || f.err.status === 404)) {
      lostRef.current(f.err).then(
        (lost) => {
          if (!alive.current || qRef.current.current !== id) return;
          if (lost) {
            cancelSkip();
            setStop("lost");
            return;
          }
          fail();
        },
        // A share check that fails leaves the file's own failure.
        () => {
          if (alive.current) fail();
        },
      );
      return;
    }
    fail();
  };

  // onPlaying: the file has started, so a run of failures starts again.
  const onPlaying = () => {
    if (currentId !== null) commit(played(qRef.current, currentId));
    prefetchNext();
  };

  // prefetchNext asks for the link of the file step would play now, through advance, the call step makes. A repeat-one
  // file loops itself; a shuffle whose round is spent deals a new one at random when it ends, so nothing is known yet.
  // The pages of a folder not yet read are not read for this.
  const prefetchNext = () => {
    const q = qRef.current;
    if (!prefetchLink || q.repeat === "one" || (q.shuffle && !q.plan.some((id) => q.entries.some((e) => e.node.id === id && e.mark === "ok")))) return;
    const a = advance(q, false);
    if (a.kind !== "play" || a.again) return;
    const node = a.queue.entries.find((e) => e.node.id === a.id)?.node;
    if (node) prefetchLink(node);
  };

  // next and previous are the person's choices: a pending skip is cancelled, and the failure run starts again.
  const next = () => {
    cancelSkip();
    void step({ ...qRef.current, run: 0 });
  };
  const previous = () => {
    const b = back(qRef.current);
    if (b) pick(b.queue);
  };
  // The sleep timer's End of this file keeps the file ended instead of advancing: the choice is spent (Off again) and
  // the queue moves nothing. Any other choice ends the file as always, into the next one.
  const onFileEnded = () => {
    if (stopsAtEnd()) {
      setSleep("off");
      return;
    }
    next();
  };

  // The owner of a session reaches Previous and Next through onNav; the functions read the current ones when they run.
  const stepFns = useRef({ next, previous });
  stepFns.current = { next, previous };
  useEffect(() => {
    onNav?.({ next: () => stepFns.current.next(), previous: () => stepFns.current.previous() });
    // Registered once: the functions above read the current step through the ref.
  }, []);

  const kind = currentNode ? kindOf(currentNode) : "file";
  const playable = kind === "video" || kind === "audio";
  const shownStatus = current && currentNode && current.id === currentNode.id ? current.status : "loading";

  // The guard (decision 271): a file left "loading" with no link request on its way asks for its link once more after
  // LOADING_GUARD_MS, and fails as a file that cannot play if it is still loading after another wait. A request still on
  // its way is waited for: a slow answer is not a lost one.
  const loadingKey = stop === null && currentNode !== undefined && shownStatus === "loading" ? `${currentNode.id}:${epoch}` : null;
  useEffect(() => {
    if (loadingKey === null || currentNode === undefined) return;
    const node = currentNode;
    let asked = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const wait = () => {
      timer = setTimeout(() => {
        if (stale()) {
          endStale();
        } else if (linkReq.current.busy) {
          wait();
        } else if (asked) {
          failFile(node.id, "error");
        } else {
          asked = true;
          askLink(node);
          wait();
        }
      }, LOADING_GUARD_MS);
    };
    wait();
    return () => clearTimeout(timer);
    // The key names the file and its start; the rest is read through refs or is the same file's.
  }, [loadingKey]);

  // retry starts the failed file on screen again, as a pick of its row does.
  const retry = () => {
    if (currentId !== null) pick(choose(qRef.current, currentId));
  };
  const position = currentId === null ? 0 : q.entries.findIndex((e) => e.node.id === currentId) + 1;
  const total = `${q.entries.length}${paged && folder.hasMore ? "+" : ""}`;
  useEffect(() => {
    onPosition?.({ position, total });
    // Only the place in the list matters here.
  }, [position, total]);

  // The panel's actions. Each one is a change of the queue; the file on screen changes only when the queue says so.
  const removeEntry = (id: string) => {
    const was = qRef.current.current === id;
    commit(remove(qRef.current, id));
    if (was) {
      cancelSkip();
      void step({ ...remove(qRef.current, id), run: 0 });
    }
  };

  // shuffleToggle turns shuffle on or off. Turning it on reads the folder up to the queue's cap first, so the round covers
  // every file the queue can hold, not only the pages loaded so far. The reading stops at the cap or at the end of the
  // folder (or when a page cannot be read), so it is bounded. No link is asked for by reading a page.
  // A press while the folder is still being read does nothing: the round is already being dealt, and a second toggle would
  // turn it off again. The reading stops when the viewer closes, and when a page cannot be read (the round is then dealt
  // from the files loaded).
  const shuffleToggle = async () => {
    if (qRef.current.shuffle) {
      commit(toggleShuffle(qRef.current));
      return;
    }
    if (shuffling.current) return;
    shuffling.current = true;
    try {
      while (alive.current && paged && !qRef.current.capped && folder.hasMore) {
        if ((await loadMore()) === "failed") break;
      }
      if (alive.current) commit(toggleShuffle(qRef.current));
    } finally {
      shuffling.current = false;
    }
  };

  // The add panel offers the folder's files that are not in the queue, in a selection too: the folder is what it adds from.
  const candidates = folder.loaded.filter((n) => !q.entries.some((e) => e.node.id === n.id));

  // The Playlist button is the playlist icon at every width; its name is its label and its tooltip (decision 68).
  const toggle = (
    <IconButton
      ref={toggleRef}
      className="media-btn media-playlist-toggle"
      label={t("files.media.queue")}
      aria-expanded={drawer}
      aria-haspopup="dialog"
      aria-controls={DRAWER_ID}
      onClick={() => (drawer ? closeDrawer() : setDrawer(true))}
      icon={<ListMusic size={18} aria-hidden="true" focusable="false" />}
    />
  );

  // The queue's state and actions, built once and given to whichever view draws it: the viewer's drawer panel
  // (MediaQueue), or — when the Media page gives a slot — the page's table (MediaQueueTable, mp1b) below the player
  // (decision 186). The two share one props object, so the queue keeps its state across the move.
  const queueProps: MediaQueueProps = {
    entries: q.entries,
    currentId,
    repeat: q.repeat,
    shuffle: q.shuffle,
    capped: q.capped || (paged && folder.cut),
    moreLeft: paged && folder.hasMore && !q.capped && !folder.cut,
    busy,
    candidates,
    adding,
    playing,
    // The album-page switch (phone width and an audio file) reaches the queue table, so a video at phone width keeps the
    // table as it was, not the album page's numbered list (mp7).
    phone,
    onAddOpen: () => setAdding((v) => !v),
    onAdd: (n, where) => commit(where === "next" ? addNext(qRef.current, n) : addEnd(qRef.current, n)),
    onLoadMore: () => void loadMore(),
    onPlay: (id) => {
      const entry = qRef.current.entries.find((e) => e.node.id === id);
      if (entry && entry.mark !== "restricted" && entry.mark !== "unavailable") pick(choose(qRef.current, id));
    },
    onRemove: removeEntry,
    onMove: (id, delta) => commit(move(qRef.current, id, delta)),
    onShuffle: () => void shuffleToggle(),
    onRepeat: () => commit(cycleRepeat(qRef.current)),
    // At phone width the saved playlists are not under the queue: the Playlist action opens them in a dialog (below).
    saved: saved && !phone ? <MediaPlaylists queue={q.entries} onOpen={openSaved} /> : undefined,
  };
  const queue = <MediaQueue {...queueProps} />;

  const miniNotice = stop === "failed" ? (
    <span>{t("files.media.stoppedFailures")} <Button size="small" onClick={next}>{t("files.media.carryOn")}</Button></span>
  ) : stop === "unreadable" ? (
    <span>{t("files.media.stoppedUnreadable")} <Button size="small" onClick={() => void step({ ...qRef.current, run: 0 })}>{t("files.media.retry")}</Button></span>
  ) : moreFailed ? (
    <span>{t("files.media.stoppedUnreadable")} <Button size="small" onClick={() => void loadMore()}>{t("files.media.retry")}</Button></span>
  ) : shownStatus === "restricted" ? (
    <span>{t("files.err.downloadRestricted")} <Button size="small" onClick={next}>{t("files.media.next")}</Button></span>
  ) : shownStatus === "error" || shownStatus === "unsupported" ? (
    <span>{t("files.media.skipped")} <Button size="small" onClick={next}>{t("files.media.next")}</Button></span>
  ) : null;

  // openSaved puts a saved playlist's entries in place of the queue and plays its first playable file. The file that was on
  // screen is not in the list, so it would otherwise leave the player with no file to show. The owner is told the playlist's
  // name for its header, and the phone dialog closes.
  function openSaved(entries: Entry[], name: string) {
    setFromSaved(true);
    onSource?.(name);
    setPlOpen(false);
    const next = replaceQueueEntries(qRef.current, entries);
    const first = next.entries.find((e) => e.mark === "ok");
    if (first) pick(choose(next, first.node.id));
    else commit(next);
  }

  return (
    <div className="media-playlist" data-testid="media-playlist">
      <div className="media-main">
        {barStatusSlot && miniNotice && createPortal(<p role="status" className="media-mini-status">{miniNotice}</p>, barStatusSlot)}
        {!phone && queueSlot === undefined && (toggleSlot === undefined ? <div className="media-toolbar">{toggle}</div> : toggleSlot ? createPortal(toggle, toggleSlot) : null)}
        <div className={`media-screen${drawer ? " media-screen--drawer" : ""}${phone ? " media-screen--phone" : ""}`} data-testid="media-screen">
          {stop === "end" ? (
            <p role="status">{t("files.media.ended")}</p>
          ) : stop === "lost" ? (
            <Alert type="warning" role="alert" showIcon message={t("files.media.lost")} />
          ) : stop === "failed" ? (
            <Alert
              type="info"
              role="status"
              showIcon
              message={t("files.media.stoppedFailures")}
              action={
                <Button size="small" onClick={next}>
                  {t("files.media.carryOn")}
                </Button>
              }
            />
          ) : stop === "session" ? (
            <Alert type="info" role="status" showIcon message={mt("media.player.sessionEnded")} />
          ) : stop === "none" ? (
            <Alert type="info" role="status" showIcon message={t("files.media.stoppedNone")} />
          ) : stop === "empty" ? (
            <Alert type="info" role="status" showIcon message={t("files.media.stoppedEmpty")} />
          ) : stop === "unreadable" ? (
            <Alert
              type="warning"
              role="alert"
              showIcon
              message={t("files.media.stoppedUnreadable")}
              action={
                <Button size="small" onClick={() => void step({ ...qRef.current, run: 0 })}>
                  {t("files.media.retry")}
                </Button>
              }
            />
          ) : currentNode === undefined ? (
            <p role="status">{t("files.media.ended")}</p>
          ) : shownStatus === "loading" ? (
            <p role="status">{t("files.preview.loading")}</p>
          ) : shownStatus === "restricted" ? (
            <Alert
              type="info"
              role="alert"
              showIcon
              message={t("files.err.downloadRestricted")}
              action={
                <Button size="small" onClick={next}>
                  {t("files.media.next")}
                </Button>
              }
            />
          ) : shownStatus === "error" || shownStatus === "unsupported" ? (
            <div>
              <Alert
                type="warning"
                role="alert"
                showIcon
                message={t("files.media.skipped")}
                description={shownStatus === "unsupported" ? t("files.preview.unsupported") : undefined}
                action={
                  <Space size="small">
                    {/* A file that failed to load may load on a second try; a format the browser cannot read will not. */}
                    {shownStatus === "error" && (
                      <Button size="small" onClick={retry}>
                        {t("files.media.retry")}
                      </Button>
                    )}
                    <Button size="small" onClick={next}>
                      {t("files.media.next")}
                    </Button>
                  </Space>
                }
              />
            </div>
          ) : current?.link && playable ? (
            <MediaPlayer
              key={`${currentNode.id}:${epoch}`}
              kind={kind === "video" ? "video" : "audio"}
              name={currentNode.name}
              mimeType={currentNode.mime_type}
              castSource={castLink && currentNode.mime_type ? {
                session: castSession,
                id: currentNode.id,
                title: currentNode.name,
                contentType: currentNode.mime_type.split(";")[0].trim().toLowerCase(),
                mint: castLink,
                subtitles: current.tracks?.flatMap(track => track.vttId ? [{ id: track.vttId, title: track.label }] : []),
              } : undefined}
              link={current.link}
              mint={() => fetchRef.current(currentNode, true)}
              onFail={onFail}
              onEnded={onFileEnded}
              onPlaying={onPlaying}
              onPlayState={setPlaying}
              loop={q.repeat === "one"}
              // Every file the playlist starts plays on load, the first one the person opened included. The browser may
              // refuse that for want of a press; the player then shows the note.
              autoPlay
              resume={current.resume}
              tracks={current.tracks}
              embeddedTracks={current.embedded}
              chapters={current.chapters}
              embeddedSubtitlesListOf={embeddedSubtitlesOf ? () => embeddedSubtitlesOf(currentNode) : undefined}
              chaptersOf={chaptersOf ? () => chaptersOf(currentNode) : undefined}
              embeddedSubtitleOf={embeddedSubtitleOf ? (index) => embeddedSubtitleOf(currentNode.id, index) : undefined}
              subtitleKey={currentNode.id}
              driveSubtitles={driveSubtitles}
              onPress={onPress}
              onSave={saveRef.current ? (pos, dur) => saveRef.current?.(currentNode, pos, dur) : undefined}
              onElement={giveElement}
              active={active}
              keysInBox={queueSlot !== undefined}
              nav={{ next, previous }}
              art={kind === "audio" ? <MediaArt node={currentNode} /> : undefined}
              phone={phone}
              marks={marks}
              frames={frames}
              lyrics={lyrics}
              onDownload={onDownload}
            />
          ) : null}
          {/* A stopped audio list keeps the last track's cover and name under its message, as the header did before (decision 63). */}
          {stop !== null && kind === "audio" && currentNode !== undefined && <MediaArt node={currentNode} />}
          {/* The album-page parts at phone width (mp7): the line, the large transport and the action row. They drive the same
              element and the same navigation as the bar; the styles place them under the cover and the seek row. */}
          {phone && currentNode !== undefined && (
            <MediaPhone
              node={currentNode}
              position={position}
              media={el}
              playing={playing}
              nav={{ next, previous }}
              onPress={onPress ?? (() => {})}
              onPlaylist={() => setPlOpen(true)}
              onDownload={onDownload}
              onDetails={onDetails ?? (() => {})}
              shuffle={q.shuffle}
              repeat={q.repeat}
              onShuffle={() => void shuffleToggle()}
              onRepeat={() => commit(cycleRepeat(qRef.current))}
              marks={marks}
            />
          )}
          {bookmarksDialog}
        {/* The queue's place: the viewer's drawer as before, or the Media page's slot below the player (decision 186),
            where the queue is a table (mp1b), lazy so the drawer never loads Listing. A null slot draws no queue; the
            player keeps playing either way. At phone width the viewer's queue is the table in the flow below the player,
            not a drawer (mp7): the same div, never inert, so the list is always in view. */}
        {barQueueSlot !== undefined ? (
          barQueueSlot ? createPortal(queue, barQueueSlot) : null
        ) : queueSlot === undefined ? (
          phone ? (
            <div
              id={DRAWER_ID}
              className="media-drawer media-drawer--phone"
              data-media-drawer=""
              data-open="true"
              style={{ color: palette.text }}
            >
              <Suspense fallback={null}>
                <MediaQueueTable {...queueProps} />
              </Suspense>
            </div>
          ) : (
          <div
            id={DRAWER_ID}
            className={`media-drawer${drawer ? "" : " media-drawer--closed"}`}
            data-media-drawer=""
            data-open={drawer ? "true" : "false"}
            {...(drawer ? {} : { inert: "" })}
            style={{ background: palette.card, color: palette.text, borderColor: palette.line }}
          >
            <div className="media-drawer-head">
              <Button
                ref={closeRef}
                className="media-btn media-drawer-close"
                aria-label={t("files.media.closePlaylist")}
                onClick={closeDrawer}
                icon={<X size={18} aria-hidden="true" />}
              />
            </div>
            {queue}
          </div>
          )
        ) : queueSlot !== null ? (
          createPortal(
            <Suspense fallback={null}>
              <MediaQueueTable {...queueProps} />
            </Suspense>,
            queueSlot,
          )
        ) : null}
        </div>

        {/* One message for an unreadable folder: when the playlist has stopped as unreadable, its alert above says it. */}
        {moreFailed && stop !== "unreadable" && (
          <Alert
            type="warning"
            role="alert"
            showIcon
            message={t("files.media.stoppedUnreadable")}
            action={
              <Button size="small" onClick={() => void loadMore()}>
                {t("files.media.retry")}
              </Button>
            }
            style={{ marginTop: 8 }}
          />
        )}
      </div>

      {/* At phone width the saved playlists open from the Playlist action in a dialog of their own (mp7), since the queue
          below the player no longer carries them. Opening one plays it and closes the dialog (openSaved). */}
      {phone && saved && (
        <Modal open={plOpen} title={null} footer={null} onCancel={() => setPlOpen(false)} maskClosable={false} destroyOnHidden>
          <MediaPlaylists queue={q.entries} onOpen={openSaved} />
        </Modal>
      )}
    </div>
  );
}
