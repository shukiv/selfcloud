// SPDX-License-Identifier: AGPL-3.0-or-later

import { OfflineButton } from "./Offline";
import { offlineURL } from "../../lib/offline/playback";
import { lazy, Suspense, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { createPortal } from "react-dom";
import { Alert, App, ConfigProvider, Drawer, Slider, theme } from "antd";
import { FastForward, ListMusic, Maximize2, Pause, Play, Rewind, Share2, SkipBack, SkipForward, X } from "lucide-react";
import HeadDownload from "./HeadDownload";
import IconButton from "../IconButton";
import SlidingText from "./SlidingText";
import { addBookmark, chapters, deleteBookmark, embeddedSubtitle, getResume, inlineRange, listBookmarks, listSubtitlesWithEmbedded, signedLink, putResume, relabelBookmark } from "../../lib/files/api";
import type { BookmarkApi } from "../../lib/files/bookmarks";
import type { Marks } from "../../lib/files/bookmarks";
import { frameName, type Frames } from "../../lib/files/frame";
import { manager } from "../../lib/files/uploads";
import { session } from "../../lib/session";
import { kindOf } from "../../lib/files/kind";
import { startDownload } from "../../lib/files/ops";
import { atLeast, downloadAllowed } from "../../lib/files/roles";
import { shareCap } from "../../lib/sharing/roles";
import { locationOf } from "../../lib/drive/location";
import { folders, hiddenFolders } from "../../lib/files/folders";
import { useStore } from "../../lib/store";
import { usePhoneWidth } from "../../lib/files/phone";
import { useMT } from "../../lib/media/i18n";
import {
  currentSessionKey,
  getPlayback,
  closeViewer,
  showViewer,
  setCurrent,
  setMedia,
  setNav,
  stopPlayback,
  subscribePlayback,
  type PlaybackNav,
} from "../../lib/files/playback";
import { isPopupTarget, refusedPlay } from "../../lib/files/mediaKeys";
import { formatTime, clamp } from "../../lib/files/mediaKeys";
import { placeBox, parkBox, playerBox } from "../../lib/files/playerBox";
import { bindMediaSession, setPlaybackState } from "../../lib/files/mediaSession";
import { MAX_SUBTITLE_BYTES, readTracks, type SubtitleTrack } from "../../lib/files/subtitles";
import type { Resume } from "../../lib/files/resume";
import type { Node } from "../../lib/files/types";
import { currentLang, directionOf, useLang, useT } from "../../lib/i18n";
import { SIDEBAR } from "../../theme/tokens";
import { inlineLink } from "./Preview";
import { linkCache, linkKey } from "../../lib/files/linkCache";
import MediaPlaylist from "./MediaPlaylist";
import MediaExtras from "./MediaExtras";
import MediaVolume from "./MediaVolume";
import Lyrics from "./Lyrics";
import { getLyrics, type LyricsGetter } from "../../lib/media/api";
import TagCover, { useTagState } from "./TagCover";
import { creditLine, displayAlbum, displayArtist, displayTitle, hasCover, loadTags, seedTags, subscribeTags } from "../../lib/files/tags";
import { thumbnailPath } from "../../lib/files/thumbnail";
import type { Playback } from "../../lib/files/media";

// The phone header's dialogs (mp7) are lazy: they load only when the person opens Share, Details or Versions, so the
// player's first load never carries them.
const ShareDialog = lazy(() => import("../share/ShareDialog"));
const Details = lazy(() => import("./Details"));
const Versions = lazy(() => import("./Versions"));

// MediaDock is the signed-in session drawn in the shell: the viewer (a full-window dialog with the playlist and its player)
// while it is open, the mini player bar at the bottom of the shell once it is closed, and — while the Media page holds the
// session (decision 186) — the page itself, with no dialog and no mini bar. One playlist and one player run for the whole
// session: its header and playlist live in one box (playerBox) that moves between the viewer and the page's stage, so the
// element that plays is never made again for a move. Closing the viewer only hides it, so audio goes on while the person
// browses. The player reads its place and saves it through the signed-in person's own routes, and reads its subtitles the
// same way. Share pages have their own playlist (PublicBrowse), with none of this.

// FOCUSABLE lists what Tab stops at inside the viewer.
const FOCUSABLE = 'button, [href], input, select, textarea, [tabindex]:not([tabindex="-1"])';

// fetchSessionLink asks for a link to a file of the playlist. A refused link is the error the playlist reads. A link still
// fresh (half its life) is reused, so a replay keeps its address and the browser revalidates instead of loading again; a
// renewal (the player's link failed or stalled) never gets the cached one.
async function fetchSessionLink(n: Node, renew = false, viewOnRead = false) {
  // A kept copy never expires; it counts as fresh for a media link's life, so a short stall does not ask again.
  const url = await offlineURL(n);
  if (url) return { url, at: performance.now(), ttl: 7200 };
  const ask = async () => {
    const link = await inlineLink(n.id, 7200, viewOnRead);
    if (link === null) return null;
    return { url: link.url, ttl: link.ttl ?? 7200 };
  };
  const key = linkKey(n, "inline");
  if (key === null) {
    const link = await ask();
    if (link === null) throw new Error("unsafe link");
    return link;
  }
  if (renew) linkCache.forget(key);
  const link = await linkCache.get(key, ask);
  if (link === null) throw new Error("unsafe link");
  return link;
}

// prefetchSessionLink warms the cache with the link of the file that plays next. Nothing else is loaded, and a failure
// is left for the moment the file is played. Its link asks for the view to be recorded on the first read, so a track
// fetched ahead is not a view; the cache may hand the same link to the play, whose first read is then the view.
function prefetchSessionLink(n: Node): void {
  void fetchSessionLink(n, false, true).catch(() => undefined);
}

// resumeSession reads the place the person stopped at in a file. A file with none, or a failure, has no place.
// A failed read is "unknown", not "none": nothing is saved over a place that may be stored (resume.ts, Resume).
async function resumeSession(n: Node): Promise<Resume> {
  try {
    const r = await getResume(n.id);
    return r.position_seconds > 0 ? { kind: "place", position: r.position_seconds, duration: r.duration_seconds } : { kind: "none" };
  } catch {
    return { kind: "unknown" };
  }
}

// saveSession keeps the place under the person the session started for. A session that has since changed person (or has
// ended: its player is still unmounting) writes nothing, so one person's place never goes to another's row. A failure is
// not shown: the place is kept again at the next pause or tick.
function saveSession(n: Node, position: number, duration: number, who: string): void {
  if (currentSessionKey() !== who) return;
  try {
    void putResume(n.id, position, duration).catch(() => undefined);
  } catch {
    // No session is left to keep a place for: nothing is saved.
  }
}

const subtitleInfoRequests = new Map<string, ReturnType<typeof listSubtitlesWithEmbedded>>();

function subtitleInfoSession(n: Node) {
  const existing = subtitleInfoRequests.get(n.id);
  if (existing) return existing;
  const request = listSubtitlesWithEmbedded(n.id);
  subtitleInfoRequests.set(n.id, request);
  void request.then(
    () => { if (subtitleInfoRequests.get(n.id) === request) subtitleInfoRequests.delete(n.id); },
    () => { if (subtitleInfoRequests.get(n.id) === request) subtitleInfoRequests.delete(n.id); },
  );
  return request;
}

// subtitlesSession reads the subtitle files beside a video, each through its own content route with the person's session.
async function subtitlesSession(n: Node): Promise<SubtitleTrack[]> {
  const { items } = await subtitleInfoSession(n);
  const tracks = await readTracks(items, inlineRange, currentLang());
  return tracks.map(track => ({
    ...track,
    vttId: items.find(item => item.format === "vtt" && item.name === track.label)?.id,
  }));
}

async function embeddedSubtitlesSession(n: Node) {
  return (await subtitleInfoSession(n)).embedded;
}

// sessionBookmarks is the signed-in person's bookmark routes (decision 218). An impersonated session gets none: the admin
// viewing as another person does not keep bookmarks under that person's row.
const sessionBookmarks: BookmarkApi = { list: listBookmarks, add: addBookmark, relabel: relabelBookmark, remove: deleteBookmark };

// seekBy moves one player's element by a bounded amount, for both the keyboard controls and the bar's ten-second buttons.
function seekBy(media: Playback, delta: number): void {
  const end = Number.isFinite(media.duration) ? media.duration : Infinity;
  media.currentTime = clamp(media.currentTime + delta, 0, end);
}

export default function MediaDock() {
  const snap = useSyncExternalStore(subscribePlayback, getPlayback, getPlayback);
  const sess = useStore(session);
  const { t } = useT();
  const { message } = App.useApp();
  const [pos, setPos] = useState<{ position: number; total: string }>({ position: 0, total: "0" });
  const [refused, setRefused] = useState<string | null>(null);
  // toggleSlot is the header's place for the playlist button (set while the viewer is open, see the header).
  const [toggleSlot, setToggleSlot] = useState<HTMLElement | null>(null);
  // press says the browser refused to start a file for want of a press: the note shows in the mini player too.
  const [press, setPress] = useState(false);
  const node = snap.current?.node ?? null;
  // Where the session is drawn (decision 186): the Media page holds it while the page is open — the box moves to the page's
  // stage, so there is no dialog and no mini bar; else the open viewer's dialog; else the mini bar. The page wins over an
  // open viewer, so a page reached by address or Back takes the player out of the dialog.
  const placement = snap.page ? "page" : snap.viewerOpen ? "dialog" : "mini";
  const viewing = placement === "dialog";
  // The bar's queue drawer (slice pb1). The host element exists while the drawer is open or has been opened; the queue
  // itself is drawn into it by MediaPlaylist, so the bar and the viewer share one queue list.
  const [barQueue, setBarQueue] = useState<HTMLElement | null>(null);
  const [barStatus, setBarStatus] = useState<HTMLElement | null>(null);
  const [queueOpen, setQueueOpen] = useState(false);
  const [marks, setMarks] = useState<Marks>();
  useEffect(() => {
    if (placement !== "mini") setQueueOpen(false);
  }, [placement]);
  // A queue that reaches a video while the bar is showing takes the viewer: a video has no bar (slice pb1). The page keeps
  // its own place, and a viewer that is already open is left alone.
  useEffect(() => {
    if (snap.page === null && !snap.viewerOpen && snap.current?.kind === "video") showViewer();
  }, [snap.page, snap.viewerOpen, snap.current?.node.id, snap.current?.kind]);
  const canDownload = node ? downloadAllowed(node) : false;
  // The tags of the file on screen (decision 56): its title and artist show when they are read, and its name until then.
  const tags = useTagState(node?.id ?? "");
  // The album-page layout (mp7) is for audio only: it is on at phone width while the player is in view (the viewer or the
  // Media page) and the playing file is audio, never for the mini bar. A video at phone width keeps the player it had before
  // the album page — the full-width picture, the bar that hides while it plays, the header and the Playlist toggle. The
  // header names the album, else the saved playlist, else the folder; Share shows only when allowed.
  const phone = usePhoneWidth();
  const audio = node !== null && kindOf(node) === "audio";
  const albumPhone = phone && placement !== "mini" && audio;
  const mt = useMT();
  const spaces = [...useStore(folders), ...useStore(hiddenFolders)];
  const space = node ? (spaces.find((f) => f.id === node.folder_id) ?? null) : null;
  // The frame save (decision 231) goes to the top of the person's own My files alone: the personal space the sidebar's
  // My files link finds. An impersonated session, a person without a personal space, and a file the person may not
  // download get no save, so the More menu draws no Save frame for them — a frame is a copy of the file's content, so
  // it is offered only where Download is (the same downloadAllowed). The PNG joins the shared upload queue, so the
  // tray shows it and the name-conflict question applies as to any upload.
  const personal = spaces.find((f) => f.kind === "personal") ?? null;
  const frames: Frames | undefined =
    sess && !sess.impersonation && personal && canDownload
      ? {
          save: (blob: Blob, seconds: number) => {
            const name = frameName(node?.name ?? "", seconds);
            manager.add([{ file: new File([blob], name, { type: "image/png" }), target: { folder: personal.id } }]);
            message.success(t("files.media.frameSaving", { name }));
          },
        }
      : undefined;
  const canShare = node ? shareCap({ role: node.role, editorsCanShare: node.editors_can_share, managersOnly: space?.sharing_managers_only ?? false }) !== null : false;
  const [sourceName, setSourceName] = useState<string | null>(null);
  const [shareOpen, setShareOpen] = useState(false);
  const [detailsOpen, setDetailsOpen] = useState(false);
  const [versionsOpen, setVersionsOpen] = useState(false);
  const album = displayAlbum(tags);
  const placeName = node ? locationOf(node, spaces, t("nav.files")) : "";
  const headName = album ?? sourceName ?? snap.seed?.folderName ?? placeName;
  const headArtist = displayArtist(tags);
  const coverSeen = useSyncExternalStore(subscribeTags, () => hasCover(node?.id ?? ""));
  useEffect(() => {
    if (!node || !audio) return;
    seedTags(node.id, node.tags);
    // A failed read keeps the name; playback does not wait for it.
    void loadTags([node.id]);
  }, [node?.id, audio]);

  // The session's system controls (the keys of a keyboard or headset, the lock screen) act on the file that plays.
  useEffect(() => {
    const media = snap.media;
    if (!media || node === null) return;
    const unbind = bindMediaSession(
      {
        title: displayTitle(node.name, tags),
        artist: displayArtist(tags),
        album: tags?.state === "ready" ? tags.album : undefined,
        // The lock screen shows the cover once the file is known to have one: the listing says so, or the player has seen it.
        artwork: audio && (node.has_thumbnail === true || coverSeen) ? thumbnailPath(node.id, 256, node.sha256 ?? "") : undefined,
      },
      {
      play: () => void media.play().catch((err: unknown) => refusedPlay(err) && setPress(true)),
      pause: () => media.pause(),
      previous: () => snap.nav?.previous(),
      next: () => snap.nav?.next(),
        seekBy: (delta) => seekBy(media, delta),
      seekTo: (sec) => {
        media.currentTime = clamp(sec, 0, Number.isFinite(media.duration) ? media.duration : sec);
      },
    });
    const report = () => setPlaybackState(!media.paused && !media.ended, media.currentTime, Number.isFinite(media.duration) ? media.duration : 0);
    const events = ["play", "pause", "ended", "timeupdate", "durationchange", "loadedmetadata"];
    // A play that starts clears the note, whichever control started it.
    const started = () => setPress(false);
    for (const e of events) media.addEventListener(e, report);
    media.addEventListener("play", started);
    report();
    return () => {
      for (const e of events) media.removeEventListener(e, report);
      media.removeEventListener("play", started);
      unbind();
    };
    // The bindings read the element and the file; the navigation is read at the time of each control.
  }, [snap.media, node?.id, tags, audio, coverSeen]);

  const download = async () => {
    if (!node) return;
    const ok = await startDownload(node.id);
    if (!ok) setRefused(node.id);
  };

  const playlist = snap.seed ? (
    <MediaPlaylist
      start={snap.seed.start}
      folder={snap.seed.folder}
      selection={snap.seed.selection}
      shuffle={snap.seed.shuffle}
      saved
      fetchLink={fetchSessionLink}
      prefetchLink={prefetchSessionLink}
      castLink={(id, cast_duration) => signedLink(id, "inline", { cast_duration })}
      onCurrent={(n: Node | null) => setCurrent(n ? { node: n, kind: kindOf(n) === "video" ? "video" : "audio" } : null)}
      onPosition={setPos}
      resumeOf={resumeSession}
      saveOf={(n: Node, position: number, duration: number) => saveSession(n, position, duration, snap.key)}
      onPress={setPress}
      subtitlesOf={subtitlesSession}
      embeddedSubtitlesOf={sess && !sess.impersonation ? embeddedSubtitlesSession : undefined}
      chaptersOf={sess && !sess.impersonation ? (n: Node) => chapters(n.id) : undefined}
      embeddedSubtitleOf={sess && !sess.impersonation ? embeddedSubtitle : undefined}
      driveSubtitles={
        sess
          ? { spaces, startAt: node?.folder_id, read: (n: Node) => inlineRange(n.id, "bytes=0-" + (MAX_SUBTITLE_BYTES - 1)) }
          : undefined
      }
      onElement={setMedia}
      onNav={(nav: PlaybackNav) => setNav(nav)}
      active={placement !== "mini"}
      toggleSlot={toggleSlot}
      queueSlot={snap.page ? snap.page.queue : undefined}
      barQueueSlot={placement === "mini" ? barQueue : undefined}
      barStatusSlot={placement === "mini" ? barStatus : undefined}
      phone={albumPhone}
      onDetails={() => setDetailsOpen(true)}
      onDownload={canDownload ? () => void download() : undefined}
      onSource={setSourceName}
      bookmarks={sess && !sess.impersonation ? sessionBookmarks : undefined}
      onMarks={setMarks}
      frames={frames}
      lyrics={sess && !sess.impersonation ? getLyrics : undefined}
    />
  ) : null;

  const viewerRef = useRef<HTMLDivElement>(null);
  const { token } = theme.useToken();
  // The session's box is moved to its place after every draw: the Media page's stage while the page holds it, the open
  // viewer while it is open, and the hidden parking place while only the bar shows (slice pb1). The box is parked rather
  // than left in the hidden dialog, so the bar never depends on the dialog's display. A move that pauses a playing file
  // resumes it (playerBox.placeBox).
  useLayoutEffect(() => {
    const target = snap.page ? snap.page.stage : placement === "mini" ? null : viewerRef.current;
    if (target !== null) placeBox(target);
    else parkBox();
  });
  // The album-page class is on the session's box only while the album layout is on — phone width and an audio file (mp7).
  // The phone styles hang off it, so a video at phone width, which keeps the player it had, never draws them. The box is
  // made once and kept for the whole page, so the class is toggled on it; the element that plays is never made again.
  useLayoutEffect(() => {
    playerBox().classList.toggle("media-box--album", albumPhone);
  }, [albumPhone]);
  // The viewer takes the focus on its container, not on Close, so a Space press reaches the player when it opens.
  useEffect(() => {
    if (viewing) viewerRef.current?.focus();
  }, [viewing]);
  // The page behind does not scroll while the viewer is open.
  useEffect(() => {
    if (!viewing) return;
    const was = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => {
      document.body.style.overflow = was;
    };
  }, [viewing]);

  // viewerKey gives the open viewer what a dialog gives: Escape closes it, and Tab stays inside it. A combo box that is open
  // takes its own Escape.
  const viewerKey = (e: ReactKeyboardEvent<HTMLDivElement>) => {
    if (e.key === "Escape") {
      if ((e.target as HTMLElement).getAttribute("aria-expanded") === "true") return;
      // A popup the page drew (a row's menu) takes its own Escape, through the portal this key bubbles through.
      if (isPopupTarget(e.target)) return;
      e.preventDefault();
      closeViewer();
      return;
    }
    if (e.key !== "Tab") return;
    const root = viewerRef.current;
    if (!root) return;
    // A closed drawer of the playlist is hidden, so its controls are not in the Tab order.
    const items = Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE)).filter((el) => !el.hasAttribute("disabled") && el.closest(".media-drawer--closed") === null);
    if (items.length === 0) {
      e.preventDefault();
      return;
    }
    const first = items[0];
    const last = items[items.length - 1];
    const at = document.activeElement;
    const outside = !root.contains(at);
    if (e.shiftKey && (outside || at === first || at === root)) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && (outside || at === last)) {
      e.preventDefault();
      first.focus();
    }
  };

  return (
    <>
      {/* One element for the viewer, kept mounted while it is closed: the player inside it is the session, so closing the viewer
          must not stop the audio. Open, it is a full-window dialog. Closed, it is hidden and bears no dialog role, no aria-modal
          and no test id, so nothing reads it as an open viewer, and no focus is trapped in it. The header and playlist are drawn
          into the session's box, which this element holds unless the Media page holds it (decision 186). */}
      <div
        ref={viewerRef}
        {...(viewing
          ? { role: "dialog", "aria-modal": true, "aria-label": node?.name ?? "", "data-testid": "preview", tabIndex: -1, onKeyDown: viewerKey }
          : {})}
        style={
          viewing
            ? { position: "fixed", inset: 0, zIndex: 1000, display: "flex", flexDirection: "column", gap: 12, padding: 12, background: token.colorBgElevated }
            : { display: "none" }
        }
      >
        {createPortal(
          <>
            {placement !== "mini" && (
              <>
                {albumPhone ? (
                  /* The album-page header at phone width (mp7): the viewer's Close at the start (the Media page has no back,
                     its tab bar stays above), the album — else the saved playlist, else the folder — with the artist under it,
                     and Share at the end only when the person may share the file. No count, no Playlist toggle, no Download:
                     those live in the action row below the player. */
                  <header className="media-viewer-head media-phone-head" data-testid="media-phone-head" style={{ display: "flex", flexWrap: "nowrap", alignItems: "center", gap: 12 }}>
                    {placement === "dialog" && (
                      <IconButton label={t("files.preview.close")} onClick={() => closeViewer()} icon={<X size={18} aria-hidden="true" focusable="false" />} />
                    )}
                    <div className="media-phone-titles">
                      <p className="media-phone-album" title={headName}>
                        <bdi dir="auto">{headName}</bdi>
                      </p>
                      {headArtist !== undefined && (
                        <p className="media-phone-by">
                          <bdi dir="auto">{mt.t("media.phone.by", { artist: headArtist })}</bdi>
                        </p>
                      )}
                    </div>
                    {canShare && node && (
                      <IconButton label={t("share.open")} data-testid="media-phone-share" onClick={() => setShareOpen(true)} icon={<Share2 size={18} aria-hidden="true" focusable="false" />} />
                    )}
                  </header>
                ) : (
                <header className="media-viewer-head" style={{ display: "flex", flexWrap: "nowrap", alignItems: "center", gap: 12 }}>
                  {/* No autoFocus: the player's Space must reach the player when the viewer opens, not press Close. On the page
                      the X ends the session ("Stop and close"); in the dialog it only closes the viewer. */}
                  <IconButton
                    label={placement === "page" ? t("files.mini.close") : t("files.preview.close")}
                    onClick={() => (placement === "page" ? stopPlayback() : closeViewer())}
                    icon={<X size={18} aria-hidden="true" focusable="false" />}
                  />
                  {/* An audio file's cover, title and artist are on its stage (MediaArt), so the header keeps the buttons and the count. */}
                  {audio ? (
                    <span className="media-spacer" />
                  ) : (
                    // The name is one line that ends in an ellipsis; its full text is in the title.
                    <p
                      className="media-head-name"
                      title={node ? displayTitle(node.name, tags) : ""}
                      style={{ flex: "1 1 0", margin: 0, fontWeight: 600, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}
                    >
                      <bdi dir="auto">{node ? displayTitle(node.name, tags) : ""}</bdi>
                    </p>
                  )}
                  {/* A playlist's count reads left to right in every language, as "2 / 5". */}
                  <span aria-live="polite" dir="ltr" data-testid="media-count" style={{ fontVariantNumeric: "tabular-nums" }}>
                    {pos.position} / {pos.total}
                  </span>
                  {/* The Playlist button is drawn into this slot by MediaPlaylist (toggleSlot), beside Download. On the page the
                      queue has its own place below the player, so no button is drawn here. */}
                  <span ref={setToggleSlot} className="media-toggle-slot" style={{ display: "contents" }} />
                  {node && canDownload && <OfflineButton node={node} />}
                  {canDownload && <HeadDownload label={t("files.act.download")} onClick={() => void download()} />}
                </header>
                )}
                {node && refused === node.id && <Alert type="info" role="status" showIcon message={t("files.err.downloadRestricted")} />}
              </>
            )}
            {/* Not clipped here: an open playlist drawer's shadow reaches past this box (decision 72). The closed drawer is clipped by the screen.
                At phone width the album page is taller than the window, so this box scrolls instead (mp7). */}
            <div style={{ flex: "1 1 auto", minHeight: 0, display: "flex", flexDirection: "column", overflow: albumPhone ? "auto" : "visible" }}>{playlist}</div>
          </>,
          playerBox(),
        )}
      </div>
      {/* The phone header's dialogs (mp7): Share, Details and Versions of the playing file, each lazy. They portal to the body,
          so they show whichever place holds the session. */}
      {node && (
        <Suspense fallback={null}>
          {shareOpen && <ShareDialog node={node} space={space} onclose={() => setShareOpen(false)} onchanged={() => {}} />}
          {detailsOpen && (
            <Details
              node={node}
              canVersions={atLeast(node.role, "viewer")}
              canShare={canShare}
              onClose={() => setDetailsOpen(false)}
              onVersions={() => {
                setDetailsOpen(false);
                setVersionsOpen(true);
              }}
              onShare={() => {
                setDetailsOpen(false);
                setShareOpen(true);
              }}
            />
          )}
          {versionsOpen && <Versions node={node} onClose={() => setVersionsOpen(false)} onChanged={() => {}} />}
        </Suspense>
      )}
      {placement === "mini" && (
        <MiniPlayer
          name={node?.name ?? ""}
          nod={node?.id ?? ""}
          node={node ?? undefined}
          audio={audio}
          media={snap.media}
          nav={snap.nav}
          press={press}
          onRefused={() => setPress(true)}
          phone={phone}
          queueOpen={queueOpen}
          onQueueOpen={setQueueOpen}
          queueHost={setBarQueue}
          statusHost={setBarStatus}
          marks={marks}
          lyrics={sess && !sess.impersonation ? getLyrics : undefined}
        />
      )}
    </>
  );
}

// MiniPlayer is the bar at the bottom of the shell while audio plays after the viewer closed. It drives the same element.
// Its controls read left to right in every language, as the viewer's bar does. The bar has three parts (slice pb1, owner
// 2026-12-07): the cover, title and credit at the start; the transport and the seek row in the centre; the queue, volume,
// More and Close at the end. Audio starts here, never in the viewer; Open the player is the person's choice to see it full
// screen, and closing the viewer brings it back here (slice pb2, owner 2026-12-10). It sits between More and Close, on a phone
// and on a desktop bar of 720 px and more inside; a narrower desktop bar keeps it after the title (decision 273).
function MiniPlayer({
  name,
  nod,
  node,
  audio,
  media,
  nav,
  press,
  onRefused,
  phone,
  queueOpen,
  onQueueOpen,
  queueHost,
  statusHost,
  marks,
  lyrics,
}: {
  name: string;
  nod: string;
  node?: Node;
  audio: boolean;
  media: Playback | null;
  nav: PlaybackNav | null;
  press: boolean;
  onRefused: () => void;
  phone: boolean;
  queueOpen: boolean;
  onQueueOpen: (open: boolean) => void;
  queueHost: (el: HTMLElement | null) => void;
  statusHost: (el: HTMLElement | null) => void;
  marks?: Marks;
  lyrics?: LyricsGetter;
}) {
  const lang = useLang();
  const { t } = useT();
  const mt = useMT();
  const tags = useTagState(nod);
  // The bar's second line is the same credit as the full-screen caption's: the artist and the album when both are known,
  // else whichever one is; nothing when neither is.
  const line = creditLine(displayArtist(tags), displayAlbum(tags), mt);
  const [playing, setPlaying] = useState(false);
  const queueButton = useRef<HTMLButtonElement | null>(null);
  // queueHidden says the bar hides its queue button for room (decision 273): the More menu then offers the drawer.
  const queueHidden = () => {
    const b = queueButton.current;
    return !b || getComputedStyle(b.closest(".icon-btn-wrap") ?? b).display === "none";
  };
  const drawerWasOpen = useRef(false);
  const [time, setTime] = useState(0);
  const [dur, setDur] = useState(0);
  const [drag, setDrag] = useState<number | null>(null);
  // A hover or a focus in the title's group plays a long title's slide again (decision 273).
  const [replay, setReplay] = useState(0);
  const again = () => setReplay((n) => n + 1);
  useEffect(() => {
    if (!media) return;
    const sync = () => {
      setPlaying(!media.paused && !media.ended);
      setTime(media.currentTime);
      setDur(Number.isFinite(media.duration) ? media.duration : 0);
    };
    const events = ["play", "pause", "ended", "timeupdate", "durationchange", "loadedmetadata", "emptied", "seeked"];
    for (const e of events) media.addEventListener(e, sync);
    sync();
    return () => {
      for (const e of events) media.removeEventListener(e, sync);
    };
  }, [media]);

  useEffect(() => {
    if (queueOpen) {
      drawerWasOpen.current = true;
      const id = window.setTimeout(() => {
        const drawer = document.querySelector<HTMLElement>(".media-mini-drawer");
        drawer?.closest<HTMLElement>(".ant-drawer")?.querySelectorAll<HTMLElement>("[data-sentinel]").forEach((sentinel) => { sentinel.tabIndex = -1; });
        drawer?.setAttribute("aria-modal", "false");
        document.querySelector<HTMLButtonElement>(".media-mini-drawer .ant-drawer-close")?.focus();
      }, 0);
      return () => window.clearTimeout(id);
    }
    if (drawerWasOpen.current) {
      drawerWasOpen.current = false;
      // Back to the control that opened the drawer: the queue button, or More where the bar hides the queue button.
      if (!queueHidden()) queueButton.current?.focus();
      else document.querySelector<HTMLButtonElement>('[data-testid="media-mini"] .media-mini-right button[aria-haspopup="menu"]')?.focus();
    }
  }, [queueOpen]);

  // A play the browser refuses for want of a press is said here, since the viewer's bar is out of view.
  const toggle = () => {
    if (!media) return;
    if (media.paused) void media.play().catch((err: unknown) => refusedPlay(err) && onRefused());
    else media.pause();
  };
  // The ten-second steps use the same clamp as the viewer's bar and the keys: no step goes past either end.
  const jump = (d: number) => {
    if (!media) return;
    seekBy(media, d);
  };
  const shown = drag ?? time;
  return (
    <div className="media-mini" role="region" aria-label={t("files.mini.label")} data-testid="media-mini" dir={directionOf(lang)} style={{ background: SIDEBAR.bg, color: SIDEBAR.text }}>
      <div className="media-mini-left" onMouseEnter={again} onFocus={again}>
        {audio && <TagCover nod={nod} kind="audio" size={phone ? 40 : 48} enabled fallbackEnabled node={node ?? undefined} folderFallback />}
        <p className="media-mini-name">
          <SlidingText className="media-mini-title" text={displayTitle(name, tags)} replay={replay} />
          {line !== undefined && <SlidingText className="media-mini-artist" text={line} replay={replay} />}
        </p>
        {/* Open the player after the title, for a desktop bar too narrow for it between More and Close: the CSS shows one of
            the two by the bar's width (decision 273), and the hidden one is out of the tab order and the accessibility tree. */}
        {!phone && <IconButton className="media-mini-btn media-mini-open-start" label={t("files.mini.open")} onClick={() => showViewer()} icon={<Maximize2 size={18} aria-hidden="true" focusable="false" />} />}
      </div>
      {press && (
        <p role="status" className="media-mini-press" data-testid="media-press">
          {t("files.media.pressPlay")}
        </p>
      )}
      <div className="media-mini-status-host" ref={statusHost} />
      <div className="media-mini-centre">
        <div className="media-mini-buttons">
          {nav && (
            <IconButton className="media-mini-btn" label={t("files.media.previous")} onClick={() => nav.previous()} icon={<SkipBack size={18} aria-hidden="true" focusable="false" />} />
          )}
          {!phone && <IconButton className="media-mini-btn" label={t("files.media.back10")} onClick={() => jump(-10)} disabled={!media} icon={<Rewind size={18} aria-hidden="true" focusable="false" />} />}
          {/* The play button stays filled and round: it is the bar's primary action. */}
          <IconButton
            className="media-mini-play"
            label={playing ? t("files.media.pause") : t("files.media.play")}
            onClick={toggle}
            disabled={!media}
            style={{ background: SIDEBAR.active, color: SIDEBAR.onActive }}
            icon={playing ? <Pause size={18} aria-hidden="true" focusable="false" /> : <Play size={18} aria-hidden="true" focusable="false" />}
          />
          {!phone && <IconButton className="media-mini-btn" label={t("files.media.forward10")} onClick={() => jump(10)} disabled={!media} icon={<FastForward size={18} aria-hidden="true" focusable="false" />} />}
          {nav && <IconButton className="media-mini-btn" label={t("files.media.next")} onClick={() => nav.next()} icon={<SkipForward size={18} aria-hidden="true" focusable="false" />} />}
        </div>
        <div className="media-mini-seek">
          <span className="media-mini-time" dir="ltr">
            {formatTime(shown)}
          </span>
          {/* antd reads a slider's direction from ConfigProvider, not from the DOM, so the bar's slider is wrapped in an ltr provider:
              left is the start in every language, as the time labels are. */}
          <div className="media-mini-slider">
          {marks && dur > 0 && (
            <div className="media-mini-bookmarks" aria-hidden="true">
              {marks.items.map((bookmark) => (
                <span
                  key={bookmark.id}
                  className="media-bookmark-tick"
                  data-testid="media-bookmark-tick"
                  style={{ insetInlineStart: `${Math.max(0, Math.min(100, (bookmark.position_seconds / dur) * 100))}%`, pointerEvents: "none" }}
                />
              ))}
            </div>
          )}
          <ConfigProvider direction="ltr">
            <Slider
              min={0}
              max={dur || 0}
              step={1}
              value={shown}
              disabled={!media || dur === 0}
              tooltip={{ open: false }}
              ariaLabelForHandle={t("files.media.position")}
              ariaValueTextFormatterForHandle={(v: number) => formatTime(v)}
              onChange={(v) => setDrag(v)}
              onChangeComplete={(v) => {
                setDrag(null);
                if (media) media.currentTime = clamp(v, 0, dur);
              }}
            />
          </ConfigProvider>
          </div>
          <span className="media-mini-time" dir="ltr">
            {formatTime(dur)}
          </span>
        </div>
      </div>
      <div className="media-mini-right">
        {!phone && <IconButton
          ref={queueButton}
          className="media-mini-btn media-mini-queue-btn"
          label={t("files.mini.queue")}
          aria-expanded={queueOpen}
          aria-haspopup="dialog"
          onClick={() => onQueueOpen(!queueOpen)}
          icon={<ListMusic size={18} aria-hidden="true" focusable="false" />}
        />}
        {!phone && <MediaVolume media={media} className="media-mini-volume" buttonClass="media-mini-btn" popupHost={() => document.body} />}
        {lyrics && audio && tags?.state === "ready" && tags.has_lyrics === true && (
          <Lyrics nod={nod} get={lyrics} phone={phone} className="media-mini-btn" popupHost={() => document.body} />
        )}
        {!phone && <MediaExtras media={media} fileKey={node?.id} popupHost={() => document.body} marks={marks} showSpeed showVolume onQueue={() => onQueueOpen(true)} queueHidden={queueHidden} />}
        <IconButton className={phone ? "media-mini-btn" : "media-mini-btn media-mini-open-end"} label={t("files.mini.open")} onClick={() => showViewer()} icon={<Maximize2 size={18} aria-hidden="true" focusable="false" />} />
        <IconButton className="media-mini-btn" label={t("files.mini.close")} onClick={() => stopPlayback()} icon={<X size={18} aria-hidden="true" focusable="false" />} />
      </div>
      {!phone && <Drawer
        className="media-mini-drawer"
        rootClassName="media-mini-drawer-root"
        open={queueOpen}
        onClose={() => onQueueOpen(false)}
        title={t("files.mini.queue")}
        placement="right"
        width={420}
        mask={false}
        maskClosable={false}
        zIndex={11}
        autoFocus={false}
      >
        <div ref={queueHost} className="media-mini-queue" />
      </Drawer>}
    </div>
  );
}
