// SPDX-License-Identifier: AGPL-3.0-or-later

// The played list (mp4): the media files the signed-in person stopped at, the latest place first. A thin call through
// api(), as the search call is; the server keeps one place per person and file, and leaves out what the person no
// longer reaches.
import { api } from "../api";
import type { Node, Page } from "../files/types";
import { seg } from "../http/seg";

// PlayedItem is a played media file with the place the person stopped at, in seconds (the length 0 when unknown), and
// the time they stopped there.
export interface PlayedItem extends Node {
  position_seconds: number;
  duration_seconds: number;
  played_at: string;
}

// listPlayed reads one page of the played list. The params carry the limit and the cursor, as the other lists do.
export function listPlayed(params: URLSearchParams): Promise<Page<PlayedItem>> {
  return api<Page<PlayedItem>>("GET", `/api/v1/media/played?${params.toString()}`);
}

// LibraryGroupKind is how the music library groups songs: by artist, album or genre.
export type LibraryGroupKind = "artists" | "albums" | "genres";

// LibraryGroup is one group of the music library. The server sorts the groups and this keeps that order.
export interface LibraryGroup {
  name: string;
  album_artist?: string;
  year?: number;
  track_count: number;
  album_count: number;
  cover_node_id?: string;
}

// LibraryTrack is one song of a group: its node, and the tags the caller parses with parseTagState.
export interface LibraryTrack {
  node: Node;
  tags: unknown;
}

// LibraryAnswer is one answer of the music library: the groups or the tracks of one group, the songs still waiting for
// their tags, and whether the library is over its grouping limit.
export interface LibraryAnswer {
  pending: number;
  truncated: boolean;
  groups: LibraryGroup[];
  tracks: LibraryTrack[];
}

// LibraryQuery is what one call asks: the groups of a kind, or the tracks of one artist, genre or album.
export type LibraryQuery = { group: LibraryGroupKind } | { artist: string } | { genre: string } | { album: string; album_artist: string };

// LyricsGetter reads one audio file's lyrics. The player is given it only for a signed-in session. Share pages get none
// (the server refuses share links). An impersonated session gets none in the UI only: the server allows lyrics under
// impersonation, like /content and /tags, so this hide is not a control.
export type LyricsGetter = (nod: string, signal?: AbortSignal) => Promise<string>;

// getLyrics reads a file's lyrics (GET /api/v1/nodes/{nod}/lyrics): plain text, its lines kept. A file with none, one not
// read yet, or one the caller cannot reach answers 404. A share-link visitor is refused by the server.
export async function getLyrics(nod: string, signal?: AbortSignal): Promise<string> {
  const raw = await api<{ text?: unknown }>("GET", `/api/v1/nodes/${seg(nod)}/lyrics`, { signal });
  return typeof raw?.text === "string" ? raw.text : "";
}

// getMusicLibrary reads the music library (GET /api/v1/media/library). The query is built with URLSearchParams, so a
// name with a separator in it is sent as data, never as syntax. Arrays the answer leaves out become [].
export async function getMusicLibrary(q: LibraryQuery, signal?: AbortSignal): Promise<LibraryAnswer> {
  const params = new URLSearchParams();
  if ("group" in q) params.set("group", q.group);
  else if ("artist" in q) params.set("artist", q.artist);
  else if ("genre" in q) params.set("genre", q.genre);
  else {
    params.set("album", q.album);
    params.set("album_artist", q.album_artist);
  }
  const raw = await api<Partial<LibraryAnswer>>("GET", `/api/v1/media/library?${params.toString()}`, { signal });
  return {
    pending: raw.pending ?? 0,
    truncated: raw.truncated === true,
    groups: raw.groups ?? [],
    tracks: raw.tracks ?? [],
  };
}

// VideoQuery is what one ask of the video library carries: the show groups, the movie groups, or one show's seasons.
export type VideoQuery = { group: "shows" } | { group: "movies" } | { show: string };

// VideoShowGroup is one TV show of the video library: its seasons and episodes counted, and the node whose thumbnail is its poster.
export interface VideoShowGroup {
  name: string;
  season_count: number;
  episode_count: number;
  poster_node_id: string;
}

// VideoMovieGroup is one movie: its first file, the other copies' IDs (the web reads them when the copies menu opens), and the poster node.
export interface VideoMovieGroup {
  name: string;
  year: number;
  node_id: string;
  copy_ids: string[];
  poster_node_id: string;
}

// VideoEpisode is one episode of a show: its first file (node), the extra files of the same episode, and the parsed numbers and title.
export interface VideoEpisode {
  node: Node;
  season: number;
  episode: number;
  last_episode: number;
  title: string;
  copies: Node[];
}

// VideoSeason is one season of a show, in the server's order (season 0 last).
export interface VideoSeason {
  season: number;
  episodes: VideoEpisode[];
}

interface VideoAnswer {
  truncated?: boolean;
  groups?: unknown[];
  seasons?: unknown[];
}

// getVideos reads the video library (GET /api/v1/media/videos). The query is built with URLSearchParams, so a name with a
// separator in it is sent as data, never as syntax.
async function getVideos(q: VideoQuery, signal?: AbortSignal): Promise<VideoAnswer> {
  const params = new URLSearchParams();
  if ("group" in q) params.set("group", q.group);
  else params.set("show", q.show);
  return api<VideoAnswer>("GET", `/api/v1/media/videos?${params.toString()}`, { signal });
}

// getVideoShows reads the show groups, in the server's order. An array the answer leaves out becomes [].
export async function getVideoShows(signal?: AbortSignal): Promise<{ truncated: boolean; groups: VideoShowGroup[] }> {
  const raw = await getVideos({ group: "shows" }, signal);
  return { truncated: raw.truncated === true, groups: (raw.groups ?? []) as VideoShowGroup[] };
}

// getVideoMovies reads the movie groups, in the server's order. copy_ids a group leaves out becomes [].
export async function getVideoMovies(signal?: AbortSignal): Promise<{ truncated: boolean; groups: VideoMovieGroup[] }> {
  const raw = await getVideos({ group: "movies" }, signal);
  const groups = ((raw.groups ?? []) as VideoMovieGroup[]).map((g) => ({ ...g, copy_ids: g.copy_ids ?? [] }));
  return { truncated: raw.truncated === true, groups };
}

// getVideoShow reads one show's seasons by its display name. An unknown show has no seasons; an episode's copies left out becomes [].
export async function getVideoShow(name: string, signal?: AbortSignal): Promise<{ truncated: boolean; seasons: VideoSeason[] }> {
  const raw = await getVideos({ show: name }, signal);
  const seasons = ((raw.seasons ?? []) as VideoSeason[]).map((s) => ({
    ...s,
    episodes: (s.episodes ?? []).map((e) => ({ ...e, copies: e.copies ?? [] })),
  }));
  return { truncated: raw.truncated === true, seasons };
}
