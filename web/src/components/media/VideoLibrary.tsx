// SPDX-License-Identifier: AGPL-3.0-or-later

// The Videos tab's Movies and TV shows views (mtv2, decision 286): the videos of the caller's library grouped by the
// server from file and folder names, and one show's seasons and episodes. The server's orders are kept. A poster is the
// thumbnail of the node the group names (never a raw file). A movie group carries IDs only, so a play, and the copies
// menu, read the nodes first. Search off, a rate limit, an over-large library and an empty library each keep the table's
// frame and say what they mean, as the Music views do.

import { useCallback, useEffect, useState, type ReactNode } from "react";
import { Alert, Breadcrumb, Button, Dropdown, Segmented, Skeleton, theme as antdTheme, type MenuProps } from "antd";
import { Copy, FolderOpen, LayoutGrid, List, Play } from "lucide-react";
import { useNavigate } from "react-router-dom";
import { ApiError } from "../../lib/api";
import { useDriveText } from "../../lib/drive/driveText";
import { useLocationSpaces } from "../../lib/drive/spaces";
import { statNode } from "../../lib/files/api";
import { fileErrorText } from "../../lib/files/fileErrors";
import { formatTime } from "../../lib/files/mediaKeys";
import { Pager } from "../../lib/files/pager";
import { startPlayback } from "../../lib/files/playback";
import { filesURL } from "../../lib/files/route";
import type { Node } from "../../lib/files/types";
import { useLang, useT } from "../../lib/i18n";
import {
  getVideoMovies,
  getVideoShow,
  getVideoShows,
  listPlayed,
  type PlayedItem,
  type VideoEpisode,
  type VideoMovieGroup,
  type VideoSeason,
  type VideoShowGroup,
} from "../../lib/media/api";
import { useMT } from "../../lib/media/i18n";
import { session, sessionKey } from "../../lib/session";
import { useCoarsePointer } from "../../lib/pointer";
import { useStore } from "../../lib/store";
import DriveTextFailure from "../drive/DriveTextFailure";
import IconButton from "../IconButton";
import Listing, { type ListColumn, type ListEmpty } from "../files/Listing";
import TagCover from "../files/TagCover";

// VideoGroupKind is which of the Videos tab's grouped views is shown.
export type VideoGroupKind = "movies" | "shows";

// PLAYED_LIMIT is how many played entries the show page reads once, for its progress column.
const PLAYED_LIMIT = 200;

// emptyPager is the folder of a library play: the selection is the queue, so the folder has nothing to read.
function emptyPager(): Pager {
  return new Pager([], null, async () => ({ items: [] }));
}

type MovieRow = VideoMovieGroup & { id: string };
type ShowRow = VideoShowGroup & { id: string };
type EpisodeRow = VideoEpisode & { id: string };

// groupName is a group's name as a text node: the server's name is shown as given, never as markup.
function groupName(name: string) {
  return <bdi dir="auto">{name}</bdi>;
}

// episodeNumber is "E02", or "E02–E03" for a file that holds several episodes.
function episodeNumber(e: VideoEpisode): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return e.last_episode > e.episode ? `E${pad(e.episode)}–E${pad(e.last_episode)}` : `E${pad(e.episode)}`;
}

// CopiesState is what a movie's copies menu knows: the nodes read when it opened, or why it has none.
type CopiesState = { state: "loading" } | { state: "ready"; nodes: Node[] } | { state: "failed"; error: unknown };

// CopiesMenu is the icon button of a file with other copies, and its menu of the files by name. The first entry is the main
// file. The tooltip and the accessible name are the same text. Enter and Space press the button, as for any button.
function CopiesMenu({
  names,
  onChoose,
  onOpen,
  state,
}: {
  names: string[];
  onChoose: (i: number) => void;
  onOpen?: () => void;
  state?: CopiesState;
}) {
  const { t } = useMT();
  const lang = useLang();
  let items: MenuProps["items"];
  if (state?.state === "loading") items = [{ key: "state", label: t("media.vd.copiesLoading"), disabled: true }];
  else if (state?.state === "failed") items = [{ key: "state", label: fileErrorText(state.error, lang), disabled: true }];
  else items = names.map((name, i) => ({ key: String(i), label: <bdi dir="auto">{name}</bdi> }));
  return (
    <Dropdown trigger={["click"]} menu={{ items, onClick: ({ key }) => onChoose(Number(key)) }} onOpenChange={(o) => o && onOpen?.()}>
      <IconButton label={t("media.vd.copies")} icon={<Copy size={18} aria-hidden="true" focusable="false" />} />
    </Dropdown>
  );
}

// MovieCopies reads the movie's nodes when its menu opens (the group carries IDs only), then plays the chosen one alone.
function MovieCopies({ g, play }: { g: VideoMovieGroup; play: (start: Node, selection: Node[]) => void }) {
  const [state, setState] = useState<CopiesState | undefined>(undefined);
  const read = () => {
    setState({ state: "loading" });
    Promise.all([g.node_id, ...g.copy_ids].map((id) => statNode(id))).then(
      (nodes) => setState({ state: "ready", nodes }),
      (error: unknown) => setState({ state: "failed", error }),
    );
  };
  const nodes = state?.state === "ready" ? state.nodes : [];
  return (
    <CopiesMenu
      names={nodes.map((n) => n.name)}
      state={state}
      onOpen={read}
      onChoose={(i) => {
        const chosen = nodes[i];
        if (chosen !== undefined) play(chosen, [chosen]);
      }}
    />
  );
}

export default function VideoLibrary({ kind, onPlay }: { kind: VideoGroupKind; onPlay: () => void }) {
  const { t } = useMT();
  const { t: mt } = useT();
  const lang = useLang();
  const { token } = antdTheme.useToken();
  const coarse = useCoarsePointer();
  const me = useStore(session);
  const sk = sessionKey(me);
  const spaces = useLocationSpaces(me !== null);
  const drive = useDriveText();
  const navigate = useNavigate();

  const [openShow, setOpenShow] = useState<string | null>(null);
  const [layout, setLayout] = useState<"tiles" | "list">("tiles");
  const [movies, setMovies] = useState<VideoMovieGroup[]>([]);
  const [shows, setShows] = useState<VideoShowGroup[]>([]);
  const [seasons, setSeasons] = useState<VideoSeason[]>([]);
  const [truncated, setTruncated] = useState(false);
  const [loading, setLoading] = useState(true);
  const [failure, setFailure] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  // played maps a node to the place the person stopped at; it is read once when a show's page opens.
  const [played, setPlayed] = useState<Map<string, PlayedItem>>(new Map());
  const [playFailure, setPlayFailure] = useState<unknown>(null);

  // A change of view closes the open show: its seasons belong to the other view.
  useEffect(() => {
    setOpenShow(null);
  }, [kind]);

  const show = kind === "shows" ? openShow : null;

  useEffect(() => {
    const ctl = new AbortController();
    let live = true;
    setLoading(true);
    setFailure(null);
    setTruncated(false);
    setMovies([]);
    setShows([]);
    setSeasons([]);
    const run = async () => {
      try {
        if (kind === "movies") {
          const res = await getVideoMovies(ctl.signal);
          if (!live) return;
          setMovies(res.groups);
          setTruncated(res.truncated);
        } else if (show === null) {
          const res = await getVideoShows(ctl.signal);
          if (!live) return;
          setShows(res.groups);
          setTruncated(res.truncated);
        } else {
          const res = await getVideoShow(show, ctl.signal);
          if (!live) return;
          setSeasons(res.seasons);
          setTruncated(res.truncated);
        }
      } catch (err) {
        if (!live || ctl.signal.aborted) return;
        setFailure(err);
      } finally {
        if (live) setLoading(false);
      }
    };
    void run();
    return () => {
      live = false;
      ctl.abort();
    };
  }, [kind, show, attempt, sk]);

  // The progress column's source: one page of the played list, read when a show's page opens. A failed read leaves dashes.
  useEffect(() => {
    setPlayed(new Map());
    if (show === null) return;
    let live = true;
    const p = new URLSearchParams();
    p.set("limit", String(PLAYED_LIMIT));
    listPlayed(p).then(
      (page) => live && setPlayed(new Map(page.items.map((n) => [n.id, n]))),
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [show, sk]);

  const play = useCallback(
    (start: Node, selection: Node[]) => {
      setPlayFailure(null);
      startPlayback({ start, folder: emptyPager(), selection });
      onPlay();
    },
    [onPlay],
  );

  // playMovie reads the movie's node (the group carries its ID only) and starts it alone.
  const playMovie = useCallback(
    async (nod: string) => {
      try {
        const node = await statNode(nod);
        play(node, [node]);
      } catch (err) {
        setPlayFailure(err);
      }
    },
    [play],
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

  const retry = () => setAttempt((n) => n + 1);

  const goFiles = { label: t("media.empty.action"), onClick: () => navigate("/files") };
  const moviesEmpty: ListEmpty = { title: t("media.vd.empty.movies.title"), description: t("media.vd.empty.movies.body"), action: goFiles, className: "empty" };
  const showsEmpty: ListEmpty = { title: t("media.vd.empty.shows.title"), description: t("media.vd.empty.shows.body"), action: goFiles, className: "empty" };
  const searchOffEmpty: ListEmpty = { title: t("media.lib.searchOff.title"), description: t("media.lib.searchOff.body"), className: "empty" };
  const emptyFor = (own: ListEmpty): ListEmpty => (searchOff ? searchOffEmpty : own);

  const poster = (nod: string, size: number) => <TagCover nod={nod} kind="video" size={size} enabled={nod !== ""} />;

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
      {playFailure !== null && <Alert type="error" showIcon role="alert" message={fileErrorText(playFailure, lang)} style={{ marginBlockEnd: 12 }} />}
      {truncated && <Alert type="warning" showIcon message={t("media.vd.truncated")} style={{ marginBlockEnd: 12 }} />}
    </>
  );

  if (loading || (failure !== null && !searchOff)) {
    return (
      <div>
        {alerts}
        {loading && <Skeleton active />}
      </div>
    );
  }

  const layoutSwitch = (
    <Segmented
      style={{ marginBlockEnd: 12 }}
      value={layout}
      onChange={(v) => setLayout(v === "list" ? "list" : "tiles")}
      options={[
        { label: t("media.vd.tiles"), value: "tiles", icon: <LayoutGrid size={16} aria-hidden="true" focusable="false" /> },
        { label: t("media.vd.list"), value: "list", icon: <List size={16} aria-hidden="true" focusable="false" /> },
      ]}
    />
  );

  const tileGrid = (children: ReactNode) => (
    <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fill, minmax(160px, 1fr))", gap: 12 }}>{children}</div>
  );

  const tileButton = (name: string, nod: string, onClick: () => void, line: string) => (
    <button
      type="button"
      aria-label={name}
      onClick={onClick}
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
      {poster(nod, 160)}
      <bdi dir="auto" title={name} style={{ maxWidth: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontWeight: 500 }}>
        {name}
      </bdi>
      <span style={{ color: token.colorTextSecondary, fontSize: token.fontSizeSM }}>{line}</span>
    </button>
  );

  // The movies view.
  if (kind === "movies") {
    const rows: MovieRow[] = movies.map((g, i) => ({ ...g, id: `${g.node_id}-${i}` }));
    const columns: ListColumn<MovieRow>[] = [
      { key: "name", title: mt("files.col.name"), render: (g) => groupName(g.name) },
      { key: "year", title: t("media.mu.col.year"), secondary: true, render: (g) => (g.year > 0 ? String(g.year) : "—") },
      { key: "copies", title: t("media.vd.col.copies"), secondary: true, align: "end", render: (g) => (g.copy_ids.length > 0 ? <MovieCopies g={g} play={play} /> : null) },
    ];
    const grouped = rows.length > 0 && !truncated;
    return (
      <div>
        {alerts}
        {grouped && layoutSwitch}
        {grouped && layout === "tiles" ? (
          tileGrid(
            rows.map((g) => (
              <div key={g.id} style={{ position: "relative" }}>
                {tileButton(g.name, g.poster_node_id, () => void playMovie(g.node_id), g.year > 0 ? String(g.year) : "")}
                {g.copy_ids.length > 0 && (
                  <div style={{ position: "absolute", insetBlockStart: 4, insetInlineEnd: 4 }}>
                    <MovieCopies g={g} play={play} />
                  </div>
                )}
              </div>
            )),
          )
        ) : (
          <div className="items">
            <Listing<MovieRow>
              label={t("media.vd.movies")}
              items={rows}
              rowLabel={(g) => g.name}
              columns={columns}
              icon={(g) => poster(g.poster_node_id, 40)}
              onOpen={(g) => void playMovie(g.node_id)}
              empty={emptyFor(moviesEmpty)}
            />
          </div>
        )}
      </div>
    );
  }

  // The shows view: the groups.
  if (show === null) {
    const rows: ShowRow[] = shows.map((g, i) => ({ ...g, id: `show-${i}` }));
    const columns: ListColumn<ShowRow>[] = [
      { key: "name", title: mt("files.col.name"), render: (g) => groupName(g.name) },
      { key: "seasons", title: t("media.vd.col.seasons"), secondary: true, align: "end", render: (g) => g.season_count },
      { key: "episodes", title: t("media.vd.col.episodes"), secondary: true, align: "end", render: (g) => g.episode_count },
    ];
    const grouped = rows.length > 0 && !truncated;
    return (
      <div>
        {alerts}
        {grouped && layoutSwitch}
        {grouped && layout === "tiles" ? (
          tileGrid(
            rows.map((g) => (
              <div key={g.id}>
                {tileButton(g.name, g.poster_node_id, () => setOpenShow(g.name), `${t("media.vd.seasonCount", { count: g.season_count })} · ${t("media.vd.episodeCount", { count: g.episode_count })}`)}
              </div>
            )),
          )
        ) : (
          <div className="items">
            <Listing<ShowRow>
              label={t("media.vd.shows")}
              items={rows}
              rowLabel={(g) => g.name}
              columns={columns}
              icon={(g) => poster(g.poster_node_id, 40)}
              onOpen={(g) => setOpenShow(g.name)}
              empty={emptyFor(showsEmpty)}
            />
          </div>
        )}
      </div>
    );
  }

  // One show's page: each season under its heading, one table of episodes.
  const progressOf = (e: VideoEpisode): string => {
    const p = played.get(e.node.id);
    if (p === undefined) return "—";
    const pos = formatTime(p.position_seconds);
    return p.duration_seconds > 0 ? t("media.lib.progressOf", { position: pos, duration: formatTime(p.duration_seconds) }) : pos;
  };

  // seasonQueue is the season's files in order: each episode's own first file, or the chosen copy in its place.
  const seasonQueue = (s: VideoSeason, swap?: { at: number; node: Node }): Node[] => s.episodes.map((e, i) => (swap !== undefined && swap.at === i ? swap.node : e.node));

  const columns = (s: VideoSeason | null): ListColumn<EpisodeRow>[] => [
    { key: "number", title: t("media.vd.col.episode"), width: 96, render: (e) => episodeNumber(e) },
    {
      key: "title",
      title: t("media.mu.col.title"),
      render: (e) => (
        <bdi dir="auto" title={e.node.name}>
          {e.title !== "" ? e.title : e.node.name}
        </bdi>
      ),
    },
    { key: "progress", title: t("media.lib.col.progress"), secondary: true, render: (e) => progressOf(e) },
    {
      key: "copies",
      title: t("media.vd.col.copies"),
      secondary: true,
      align: "end",
      render: (e) => {
        if (s === null || e.copies.length === 0) return null;
        const files = [e.node, ...e.copies];
        const at = s.episodes.findIndex((x) => x.node.id === e.node.id);
        return (
          <CopiesMenu
            names={files.map((n) => n.name)}
            onChoose={(i) => {
              const chosen = files[i];
              if (chosen !== undefined) play(chosen, seasonQueue(s, at >= 0 ? { at, node: chosen } : undefined));
            }}
          />
        );
      },
    },
  ];

  const crumbs = (
    <Breadcrumb
      style={{ marginBlockEnd: 12 }}
      items={[
        {
          title: (
            <Button type="link" size="small" style={coarse ? { padding: 0, minHeight: 44, minWidth: 44 } : { padding: 0 }} onClick={() => setOpenShow(null)}>
              {t("media.vd.shows")}
            </Button>
          ),
        },
        { title: <bdi dir="auto">{show}</bdi> },
      ]}
    />
  );

  if (seasons.length === 0 || truncated) {
    return (
      <div>
        {alerts}
        {crumbs}
        <div className="items">
          <Listing<EpisodeRow> label={show} items={[]} rowLabel={(e) => e.node.name} columns={columns(null)} empty={emptyFor(showsEmpty)} />
        </div>
      </div>
    );
  }

  return (
    <div>
      {alerts}
      {crumbs}
      {seasons.map((s) => {
        const heading = s.season === 0 ? t("media.vd.specials") : t("media.vd.season", { n: s.season });
        const rows: EpisodeRow[] = s.episodes.map((e) => ({ ...e, id: e.node.id }));
        return (
          <section key={s.season} aria-label={heading} style={{ marginBlockEnd: 24 }}>
            <h3 style={{ margin: "0 0 8px" }}>{heading}</h3>
            <div className="items">
              <Listing<EpisodeRow>
                label={heading}
                items={rows}
                rowLabel={(e) => e.node.name}
                columns={columns(s)}
                actions={(e) => [
                  { key: "play", label: `${mt("files.act.play")}: ${e.node.name}`, icon: <Play size={18} aria-hidden="true" focusable="false" />, run: () => play(e.node, seasonQueue(s)) },
                  { key: "folder", label: `${t("media.lib.openFolder")}: ${e.node.name}`, icon: <FolderOpen size={18} aria-hidden="true" focusable="false" />, run: () => openFolder(e.node) },
                ]}
                onOpen={(e) => play(e.node, seasonQueue(s))}
                empty={showsEmpty}
              />
            </div>
          </section>
        );
      })}
    </div>
  );
}
