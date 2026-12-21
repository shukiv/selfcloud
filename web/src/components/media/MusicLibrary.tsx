// SPDX-License-Identifier: AGPL-3.0-or-later

// The Music tab's grouped views (mu3): the songs of the caller's library by artist, album or genre, and the tracks of one
// group. The server sorts the groups and the tracks, and both orders are kept. A group's tracks are seeded into the shared
// tags cache, so their covers and titles show as the Songs list's do. While some songs are still waiting for their first
// tags, the same ask is made again every ten seconds, but only while the page is visible. Search off, a rate limit, an
// over-large library and an empty library each keep the table's frame and say what they mean.

import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { Alert, Breadcrumb, Button, Skeleton, Tooltip, theme as antdTheme } from "antd";
import { FolderOpen, Play, Shuffle } from "lucide-react";
import { useNavigate } from "react-router-dom";
import { ApiError } from "../../lib/api";
import { useDriveText } from "../../lib/drive/driveText";
import { useLocationSpaces } from "../../lib/drive/spaces";
import { fileErrorText } from "../../lib/files/fileErrors";
import { formatTime } from "../../lib/files/mediaKeys";
import { Pager } from "../../lib/files/pager";
import { startPlayback } from "../../lib/files/playback";
import { filesURL } from "../../lib/files/route";
import { displayAlbum, displayArtist, displayTitle, getTags, parseTagState, seedTags, subscribeTags, tagsVersion } from "../../lib/files/tags";
import type { Node } from "../../lib/files/types";
import { useLang, useT } from "../../lib/i18n";
import { getMusicLibrary, type LibraryAnswer, type LibraryGroup, type LibraryGroupKind, type LibraryQuery } from "../../lib/media/api";
import { useMT } from "../../lib/media/i18n";
import { session } from "../../lib/session";
import { useStore } from "../../lib/store";
import DriveTextFailure from "../drive/DriveTextFailure";
import Listing, { type ListColumn, type ListEmpty } from "../files/Listing";
import TagCover from "../files/TagCover";

// POLL_MS is the least wait between two asks while songs are still waiting for their tags.
const POLL_MS = 10_000;

// OpenGroup is the group whose tracks are shown; null shows the groups of the view's kind.
interface OpenGroup {
  kind: LibraryGroupKind;
  name: string;
  album_artist?: string;
}

// TrackRow is one track of a group; its tags are read from the shared cache.
interface TrackRow {
  id: string;
  node: Node;
}

// GroupRow is a group with the row key the preset list needs.
type GroupRow = LibraryGroup & { id: string };

// The empty answer the view starts from, and returns to when the kind or the group changes.
const EMPTY: LibraryAnswer = { pending: 0, truncated: false, groups: [], tracks: [] };

// emptyPager is the folder of a group play: the selection is the tracks, so the folder has nothing to read.
function emptyPager(): Pager {
  return new Pager([], null, async () => ({ items: [] }));
}

// trackNumber is an album row's number: blank when the file has no track number, "1-03" when the album has more than one
// disc, and the track number alone otherwise.
function trackNumber(n: Node): string {
  const tags = getTags(n.id);
  if (tags?.state !== "ready" || tags.track === undefined || tags.track === 0) return "";
  const disc = tags.disc !== undefined && tags.disc > 0 ? tags.disc : 1;
  return (tags.disc_total ?? 0) > 1 ? `${disc}-${String(tags.track).padStart(2, "0")}` : String(tags.track);
}

// lengthOf writes the tags' length as m:ss, or a dash when it is not known.
function lengthOf(n: Node): string {
  const tags = getTags(n.id);
  const ms = tags?.state === "ready" ? tags.duration_ms : undefined;
  return ms === undefined ? "—" : formatTime(ms / 1000);
}

// groupName is a group's name as a text node: the server's name is shown as given, never as markup.
function groupName(g: LibraryGroup) {
  return <bdi dir="auto">{g.name}</bdi>;
}

function queryFor(kind: LibraryGroupKind, open: OpenGroup | null): LibraryQuery {
  if (open === null) return { group: kind };
  if (open.kind === "albums") return { album: open.name, album_artist: open.album_artist ?? "" };
  if (open.kind === "artists") return { artist: open.name };
  return { genre: open.name };
}

export default function MusicLibrary({ kind, onPlay }: { kind: LibraryGroupKind; onPlay: () => void }) {
  const { t } = useMT();
  const { t: mt } = useT();
  const lang = useLang();
  const { token } = antdTheme.useToken();
  const me = useStore(session);
  const spaces = useLocationSpaces(me !== null);
  const drive = useDriveText();
  const navigate = useNavigate();

  const [open, setOpen] = useState<OpenGroup | null>(null);
  const [answer, setAnswer] = useState<LibraryAnswer>(EMPTY);
  const [loading, setLoading] = useState(true);
  const [failure, setFailure] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);

  // A change of view closes the open group: its tracks belong to the other view.
  useEffect(() => {
    setOpen(null);
  }, [kind]);

  const query = useMemo(() => queryFor(kind, open?.kind === kind ? open : null), [kind, open]);
  const seq = useRef(0);

  useEffect(() => {
    const mine = ++seq.current;
    const ctl = new AbortController();
    let live = true;
    let timer: number | undefined;
    let asking = false;
    let waiting = false;

    setLoading(true);
    setFailure(null);
    setAnswer(EMPTY);

    const clearTimer = () => {
      if (timer !== undefined) {
        window.clearTimeout(timer);
        timer = undefined;
      }
    };

    const schedule = () => {
      clearTimer();
      if (!live || !waiting) return;
      if (document.visibilityState === "hidden") return;
      timer = window.setTimeout(() => {
        timer = undefined;
        if (document.visibilityState !== "hidden") void ask();
      }, POLL_MS);
    };

    const ask = async () => {
      if (asking) return;
      asking = true;
      clearTimer();
      try {
        const res = await getMusicLibrary(query, ctl.signal);
        if (!live || mine !== seq.current) return;
        for (const track of res.tracks) {
          const parsed = parseTagState(track.tags);
          if (parsed !== null && parsed.state === "ready") seedTags(track.node.id, parsed);
        }
        setAnswer(res);
        setFailure(null);
        waiting = res.pending > 0;
      } catch (err) {
        if (!live || mine !== seq.current || ctl.signal.aborted) return;
        setFailure(err);
        waiting = false;
      } finally {
        asking = false;
        if (live && mine === seq.current) {
          setLoading(false);
          schedule();
        }
      }
    };

    const onVisible = () => {
      if (!live || !waiting || document.visibilityState === "hidden") return;
      clearTimer();
      void ask();
    };

    document.addEventListener("visibilitychange", onVisible);
    void ask();
    return () => {
      live = false;
      ctl.abort();
      clearTimer();
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [query, attempt]);

  // The rows follow every change of the tags cache, as the Songs list does.
  useSyncExternalStore(subscribeTags, tagsVersion, tagsVersion);

  const kindLabel = t(`media.mu.${kind}`);

  const play = useCallback(
    (node: Node, rows: TrackRow[], shuffle = false) => {
      startPlayback({ start: node, folder: emptyPager(), selection: rows.map((r) => r.node), shuffle });
      onPlay();
    },
    [onPlay],
  );

  const openFolder = (n: Node) => {
    const root = spaces.find((f) => f.id === n.folder_id)?.root_node_id;
    const dir = n.parent_id !== null && n.parent_id !== root ? n.parent_id : null;
    navigate(filesURL(n.folder_id, dir));
  };

  const searchOff = failure instanceof ApiError && failure.code === "not_found";
  const failureMessage =
    failure === null || searchOff
      ? null
      : failure instanceof ApiError && failure.code === "rate_limited"
        ? t("media.lib.rateLimited")
        : fileErrorText(failure, lang);

  const musicEmpty: ListEmpty = {
    title: t("media.lib.empty.music.title"),
    description: t("media.lib.empty.music.body"),
    action: { label: t("media.empty.action"), onClick: () => navigate("/files") },
    className: "empty",
  };
  const searchOffEmpty: ListEmpty = {
    title: t("media.lib.searchOff.title"),
    description: t("media.lib.searchOff.body"),
    className: "empty",
  };
  const tableEmpty: ListEmpty = searchOff ? searchOffEmpty : musicEmpty;

  const groupRows: GroupRow[] = answer.groups.map((g, i) => ({ ...g, id: `${kind}-${i}` }));

  const groupColumns = useMemo<ListColumn<GroupRow>[]>(() => {
    const name: ListColumn<GroupRow> = { key: "name", title: mt("files.col.name"), render: groupName };
    if (kind === "artists") {
      return [
        name,
        { key: "albums", title: t("media.mu.col.albums"), secondary: true, align: "end", render: (g) => g.album_count },
        { key: "tracks", title: t("media.mu.col.tracks"), secondary: true, align: "end", render: (g) => g.track_count },
      ];
    }
    if (kind === "genres") {
      return [name, { key: "tracks", title: t("media.mu.col.tracks"), secondary: true, align: "end", render: (g) => g.track_count }];
    }
    return [
      name,
      { key: "artist", title: t("media.lib.col.artist"), secondary: true, render: (g) => (g.album_artist === undefined ? "—" : <bdi dir="auto">{g.album_artist}</bdi>) },
      { key: "year", title: t("media.mu.col.year"), secondary: true, render: (g) => (g.year !== undefined && g.year > 0 ? String(g.year) : "—") },
      { key: "tracks", title: t("media.mu.col.tracks"), secondary: true, align: "end", render: (g) => g.track_count },
    ];
  }, [kind, t, mt]);

  const rows: TrackRow[] = answer.tracks.map((track) => ({ id: track.node.id, node: track.node }));

  const trackColumns = useMemo<ListColumn<TrackRow>[]>(() => {
    const title: ListColumn<TrackRow> = {
      key: "title",
      title: t("media.mu.col.title"),
      render: (r) => (
        <bdi dir="auto" title={r.node.name}>
          {displayTitle(r.node.name, getTags(r.node.id))}
        </bdi>
      ),
    };
    const length: ListColumn<TrackRow> = { key: "length", title: t("media.lib.col.length"), secondary: true, align: "end", render: (r) => lengthOf(r.node) };
    if (open?.kind === "albums") {
      return [
        { key: "number", title: "#", align: "end", width: 64, render: (r) => trackNumber(r.node) },
        title,
        { key: "artist", title: t("media.lib.col.artist"), secondary: true, render: (r) => <bdi dir="auto">{displayArtist(getTags(r.node.id)) ?? "—"}</bdi> },
        length,
      ];
    }
    return [
      title,
      { key: "album", title: t("media.lib.col.album"), secondary: true, render: (r) => <bdi dir="auto">{displayAlbum(getTags(r.node.id)) ?? "—"}</bdi> },
      length,
    ];
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, t]);

  const retry = () => setAttempt((n) => n + 1);

  const alerts = (
    <>
      {drive.failed && <DriveTextFailure retry={drive.retry} />}
      {failureMessage !== null && (
        <Alert
          type="error"
          showIcon
          role="alert"
          message={failureMessage}
          action={
            <Button size="small" onClick={retry} disabled={loading}>
              {mt("files.retry")}
            </Button>
          }
          style={{ marginBlockEnd: 12 }}
        />
      )}
      {answer.pending > 0 && (
        <Alert type="info" showIcon message={t("media.mu.pending", { count: answer.pending })} style={{ marginBlockEnd: 12 }} />
      )}
      {answer.truncated && (
        <Alert type="warning" showIcon message={t("media.mu.truncated")} style={{ marginBlockEnd: 12 }} />
      )}
    </>
  );

  if (failure !== null && !searchOff) {
    return (
      <div>
        {alerts}
        {loading && <Skeleton active />}
      </div>
    );
  }

  if (loading) {
    return (
      <div>
        {alerts}
        <Skeleton active />
      </div>
    );
  }

  const showTiles = open === null && kind === "albums" && answer.groups.length > 0 && !answer.truncated;

  const tiles = showTiles && (
    <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fill, minmax(160px, 1fr))", gap: 12 }}>
      {answer.groups.map((g) => {
        const label = g.album_artist !== undefined && g.album_artist !== "" ? t("media.mu.tileLabel", { album: g.name, artist: g.album_artist }) : g.name;
        return (
          <button
            key={g.name}
            type="button"
            aria-label={label}
            onClick={() => setOpen({ kind: "albums", name: g.name, album_artist: g.album_artist })}
            style={{
              display: "flex",
              flexDirection: "column",
              alignItems: "flex-start",
              gap: 4,
              width: "100%",
              minWidth: 0,
              padding: 0,
              border: 0,
              background: "transparent",
              color: "inherit",
              font: "inherit",
              textAlign: "start",
              cursor: "pointer",
            }}
          >
            <TagCover nod={g.cover_node_id ?? ""} kind="audio" size={160} enabled={g.cover_node_id !== undefined} />
            <bdi dir="auto" title={g.name} style={{ maxWidth: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontWeight: 500 }}>
              {g.name}
            </bdi>
            {g.album_artist !== undefined && g.album_artist !== "" && (
              <bdi dir="auto" style={{ maxWidth: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", color: token.colorTextSecondary, fontSize: token.fontSizeSM }}>
                {g.album_artist}
              </bdi>
            )}
            <span style={{ color: token.colorTextSecondary, fontSize: token.fontSizeSM }}>
              {g.year !== undefined && g.year > 0 && `${g.year} · `}
              {t("media.mu.trackCount", { count: g.track_count })}
            </span>
          </button>
        );
      })}
    </div>
  );

  const groupTable = (
    <div className="items">
      <Listing<GroupRow>
        label={kindLabel}
        items={groupRows}
        rowLabel={(g) => g.name}
        columns={groupColumns}
        onOpen={(g) => setOpen({ kind, name: g.name, album_artist: g.album_artist })}
        empty={tableEmpty}
      />
    </div>
  );

  if (open === null) {
    return (
      <div>
        {alerts}
        {showTiles ? tiles : groupTable}
      </div>
    );
  }

  const first = rows[0];
  const trackTable = (
    <div className="items">
      <Listing<TrackRow>
        label={open.name}
        items={rows}
        rowLabel={(r) => r.node.name}
        columns={trackColumns}
        actions={(r) => [
          { key: "play", label: `${mt("files.act.play")}: ${r.node.name}`, icon: <Play size={18} aria-hidden="true" focusable="false" />, run: () => play(r.node, rows) },
          { key: "folder", label: `${t("media.lib.openFolder")}: ${r.node.name}`, icon: <FolderOpen size={18} aria-hidden="true" focusable="false" />, run: () => openFolder(r.node) },
        ]}
        onOpen={(r) => play(r.node, rows)}
        empty={musicEmpty}
      />
    </div>
  );

  return (
    <div>
      {alerts}
      <Breadcrumb
        style={{ marginBlockEnd: 12 }}
        items={[
          {
            title: (
              <Button type="link" size="small" style={{ padding: 0 }} onClick={() => setOpen(null)}>
                {kindLabel}
              </Button>
            ),
          },
          { title: <bdi dir="auto">{open.name}</bdi> },
        ]}
      />
      <div style={{ display: "flex", gap: 8, marginBlockEnd: 12 }}>
        <Tooltip title={t("media.mu.play")}>
          <Button type="primary" icon={<Play size={18} aria-hidden="true" focusable="false" />} aria-label={t("media.mu.play")} disabled={first === undefined} onClick={() => first !== undefined && play(first.node, rows)}>
            {t("media.mu.play")}
          </Button>
        </Tooltip>
        <Tooltip title={t("media.mu.shuffle")}>
          <Button icon={<Shuffle size={18} aria-hidden="true" focusable="false" />} aria-label={t("media.mu.shuffle")} disabled={first === undefined} onClick={() => first !== undefined && play(first.node, rows, true)}>
            {t("media.mu.shuffle")}
          </Button>
        </Tooltip>
      </div>
      {answer.truncated ? (
        <div className="items">
          <Listing<TrackRow> label={open.name} items={[]} rowLabel={(r) => r.node.name} columns={trackColumns} empty={musicEmpty} />
        </div>
      ) : (
        trackTable
      )}
    </div>
  );
}
