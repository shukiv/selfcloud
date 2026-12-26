// SPDX-License-Identifier: AGPL-3.0-or-later

// The file routes the browser calls. Each returns what the server answers, or throws an ApiError.
import { sessionFetch } from "../offline/sessionFetch";
import { api, ApiError } from '../api';
import { seg } from '../http/seg';
import type { QueryClient } from '@tanstack/react-query';
import { get } from '../store';
import { session } from '../session';
import type { Page, FolderAccess, Job, Node, SignedLink, TrashItem, Version } from './types';
import type { SortDir, SortKey } from './sort';

// Every list is read in pages of this size.
export const PAGE = 200;

// listAll reads every page of a cursor-paged route. A cap stops a runaway list.
async function listAll<T>(path: string, maxPages = 40): Promise<T[]> {
  const out: T[] = [];
  let cursor: string | undefined;
  for (let i = 0; i < maxPages; i++) {
    const sep = path.includes('?') ? '&' : '?';
    const q = `${path}${sep}limit=500${cursor ? `&cursor=${seg(cursor)}` : ''}`;
    const page = await api<Page<T>>('GET', q);
    out.push(...(page.items ?? []));
    if (!page.next_cursor) break;
    cursor = page.next_cursor;
  }
  return out;
}

// myFolders reads the team spaces the caller reaches, and its personal folder. Hidden spaces are left out,
// unless hidden asks for only those.
// needSession refuses a read that would go out with no session: one still running when the person signed out.
// The server would answer 401 to it, and nothing is wanted from it.
function needSession(): void {
  if (get(session) === null) throw new ApiError(0, 'signed_out', {}, 0);
}

export async function myFolders(hidden = false): Promise<FolderAccess[]> {
  needSession();
  return listAll<FolderAccess>(hidden ? '/api/v1/folders?hidden=true' : '/api/v1/folders');
}

export function getMe(): Promise<{ personal_folder_id: string | null }> {
  return api<{ personal_folder_id: string | null }>('GET', '/api/v1/me');
}

// childrenPage reads one page of a directory's children. A null dir reads the folder's root. With sort, the server
// orders the whole directory (folders, then shortcuts, then files, each by the sort), and the cursor is for that sort;
// without it the server keeps its default order, as API clients always had.
// signal (fu8) ends the read when the caller no longer wants it, such as a page that has left the folder.
export async function childrenPage(
  folder: string,
  dir: string | null,
  cursor?: string,
  sort?: { key: SortKey; dir: SortDir },
  signal?: AbortSignal,
  limit: number = PAGE,
): Promise<Page<Node>> {
  needSession();
  const params = new URLSearchParams({ limit: String(limit) });
  if (sort) {
    params.set('sort', sort.key);
    params.set('order', sort.dir);
  }
  if (cursor) params.set('cursor', cursor);
  const q = params.toString();
  if (dir) return api<Page<Node>>('GET', `/api/v1/nodes/${seg(dir)}/children?${q}`, { signal });
  return api<Page<Node>>('GET', `/api/v1/folders/${seg(folder)}/children?path=%2F&${q}`, { signal });
}

export async function statNode(nod: string): Promise<Node> {
  needSession();
  return api<Node>('GET', `/api/v1/nodes/${seg(nod)}`);
}

// statOrNull reads a node, or null when the caller cannot reach it (not_found). Other errors throw.
export async function statOrNull(nod: string): Promise<Node | null> {
  try {
    return await statNode(nod);
  } catch (err) {
    if (err instanceof ApiError && err.code === 'not_found') return null;
    throw err;
  }
}

// Ancestors is the folders above a node the caller reaches, topmost first and the parent last. truncated says they are the
// 64 nearest, and the caller reaches more above them, so the first is not the folder's root (decision 140).
export interface Ancestors {
  ancestors: Node[];
  truncated: boolean;
}

// ancestors reads them in one answer (decision 132). The server stops at the first folder the caller does not reach, so
// nothing above it is returned. An answer with no truncated field reads as not truncated.
export async function ancestors(nod: string): Promise<Ancestors> {
  needSession();
  const out = await api<{ ancestors: Node[]; truncated?: boolean }>('GET', `/api/v1/nodes/${seg(nod)}/ancestors`);
  return { ancestors: out.ancestors, truncated: out.truncated === true };
}

// ancestorsOrNull reads them, or null when the caller cannot reach the node (not_found). Other errors throw.
export async function ancestorsOrNull(nod: string): Promise<Ancestors | null> {
  try {
    return await ancestors(nod);
  } catch (err) {
    if (err instanceof ApiError && err.code === 'not_found') return null;
    throw err;
  }
}

export function renameNode(nod: string, name: string, ifMatch?: string): Promise<Node> {
  return api<Node>('PATCH', `/api/v1/nodes/${seg(nod)}`, {
    body: { name },
    headers: ifMatch ? { 'If-Match': ifMatch } : undefined,
  });
}

// Transfer is the target of a move or copy: a folder, and a directory in it by ID or by path.
export interface Transfer {
  folder?: string;
  parent?: string;
  path?: string;
  name?: string;
  on_conflict?: 'fail' | 'rename' | 'replace';
}

export function moveNode(nod: string, body: Transfer, ifMatch?: string): Promise<Node> {
  return api<Node>('POST', `/api/v1/nodes/${seg(nod)}/move`, {
    body,
    headers: ifMatch ? { 'If-Match': ifMatch } : undefined,
  });
}

// copyNode answers the new node (201) or, for a large folder, the job that makes it (202).
export function copyNode(nod: string, body: Transfer): Promise<Node | Job> {
  return api<Node | Job>('POST', `/api/v1/nodes/${seg(nod)}/copy`, { body });
}

export function getJob(job: string): Promise<Job> {
  return api<Job>('GET', `/api/v1/jobs/${seg(job)}`);
}

// createZipJob asks for a zip of the nodes named. The answer is the job; its target is the zip.
export function createZipJob(nodes: string[]): Promise<Job> {
  return api<Job>('POST', '/api/v1/zips', { body: { nodes } });
}

export function deleteNode(nod: string): Promise<void> {
  return api<void>('DELETE', `/api/v1/nodes/${seg(nod)}`);
}

export function restoreNode(nod: string): Promise<Node> {
  return api<Node>('POST', `/api/v1/nodes/${seg(nod)}/restore`);
}

// createShortcut makes a shortcut to target in the directory dir. The name is the one the directory's readers will see.
export function createShortcut(dir: string, target: string, name: string): Promise<Node> {
  return api<Node>('POST', `/api/v1/nodes/${seg(dir)}/shortcuts`, { body: { target, name } });
}

// updateAppearance sets a node's colour and description. A null colour clears it; so does an empty description.
export function updateAppearance(nod: string, body: { color?: string | null; description?: string | null }): Promise<Node> {
  return api<Node>('PATCH', `/api/v1/nodes/${seg(nod)}`, { body });
}

export function mkdir(folder: string, path: string): Promise<Node> {
  return api<Node>('POST', `/api/v1/folders/${seg(folder)}/directories`, { body: { path, parents: false } });
}

// mkdirIn makes a folder named name in the directory parent (a node ID). The parent is named by its ID, so a rename or
// move made in another session a moment before cannot send the folder to an old path (decision 74).
export function mkdirIn(folder: string, parent: string, name: string): Promise<Node> {
  return api<Node>('POST', `/api/v1/folders/${seg(folder)}/directories`, { body: { parent, name } });
}

// createDocument makes a blank Office document of kind (docx, xlsx or pptx) in the folder's root or the directory nod, a
// node ID (decision 91). The server names it, and answers the new node.
export function createDocument(nod: string, kind: 'docx' | 'xlsx' | 'pptx' | 'odg' | 'txt'): Promise<Node> {
  return api<Node>('POST', `/api/v1/nodes/${seg(nod)}/documents`, { body: { type: kind } });
}

// contentPath is the same-origin download address. It carries no credential: the session cookie sends.
export function contentPath(nod: string, disposition: 'attachment' | 'inline' = 'attachment'): string {
  return `/api/v1/nodes/${seg(nod)}/content?disposition=${seg(disposition)}`;
}

// versionContentPath is the download address of a past version of a file, as an attachment.
export function versionContentPath(nod: string, ver: string): string {
  return `/api/v1/nodes/${seg(nod)}/versions/${seg(ver)}/content?disposition=attachment`;
}

// inlineRange reads part of a file's contents for the browser's viewers: the first bytes of a text preview, or a subtitle
// file. It is the content route with the range the caller asks for.
export function inlineRange(nod: string, range: string): Promise<Response> {
  return sessionFetch(contentPath(nod, 'inline'), { credentials: 'same-origin', cache: 'no-store', headers: { Range: range } });
}

// refreshNode reads a file's record again after a session end that may have gone through. It does not check the session
// first: the drawer that asks may be closing, and a read that fails is ignored.
export function refreshNode(nod: string): Promise<Node> {
  return api<Node>('GET', `/api/v1/nodes/${seg(nod)}`);
}

// unlockNode ends the editing session the person holds on a file.
export async function unlockNode(nod: string, signal?: AbortSignal): Promise<void> {
  await api('POST', `/api/v1/nodes/${seg(nod)}/unlock`, { signal });
}

// OfficeAnswer is the server's answer to a request for a file's editor: the editor's address and the token to post to it.
export interface OfficeAnswer {
  url: string;
  token: string;
  expires_at: string;
}

// requestOfficeEditor asks for a Collabora editor of a file, in the mode given. The page carries the token to the editor
// in a browser tab, and the token is not kept.
export function requestOfficeEditor(nod: string, mode: string): Promise<OfficeAnswer> {
  return api<OfficeAnswer>('POST', `/api/v1/nodes/${seg(nod)}/office`, { body: { mode } });
}

// signedLink asks for a short-lived link to a file's contents. The URL is for the caller to use at once;
// it is never stored or shown.
// opts.view_on_read asks that the person's view be recorded when the link is first read, not when it is made: a link
// fetched ahead for the next track. It is sent only when true, so every other call sends the body it always did.
export function signedLink(nod: string, disposition: 'attachment' | 'inline', ttl: number | { cast_duration: number }, opts?: { view_on_read?: boolean }): Promise<SignedLink> {
  const body = typeof ttl === "number" ? { disposition, ttl } : { disposition, ...ttl };
  return api<SignedLink>('POST', `/api/v1/nodes/${seg(nod)}/links`, { body: opts?.view_on_read ? { ...body, view_on_read: true } : body });
}

export function listTrash(folder: string | null, cursor?: string): Promise<Page<TrashItem>> {
  const params = new URLSearchParams({ limit: String(PAGE) });
  if (folder) params.set('folder', folder);
  if (cursor) params.set('cursor', cursor);
  return api<Page<TrashItem>>('GET', `/api/v1/trash?${params.toString()}`);
}

export function purgeTrashed(nod: string): Promise<void> {
  return api<void>('DELETE', `/api/v1/trash/${seg(nod)}`);
}

export interface EmptyTrashStep {
  purged: number;
  more: boolean;
  next_cursor?: string;
  trashed_before?: number;
}

// emptyTrashStep purges up to 1000 items and says whether more remain. trashedBefore (Unix milliseconds, inclusive)
// keeps every item trashed after it, so an item that reaches the trash during a long empty survives it. cursor is the
// previous step's next_cursor: the server goes on after the roots that step finished with.
export function emptyTrashStep(folder: string | null, trashedBefore: number, cursor?: string): Promise<EmptyTrashStep> {
  const params = new URLSearchParams({ trashed_before: String(trashedBefore) });
  if (folder) params.set('folder', folder);
  if (cursor) params.set('cursor', cursor);
  return api<EmptyTrashStep>('POST', `/api/v1/trash/empty?${params.toString()}`);
}

export function listVersions(nod: string): Promise<Page<Version>> {
  return api<Page<Version>>('GET', `/api/v1/nodes/${seg(nod)}/versions`);
}

export function updateVersion(nod: string, ver: string, body: { label?: string | null; keep_forever?: boolean }): Promise<Version> {
  return api<Version>('PATCH', `/api/v1/nodes/${seg(nod)}/versions/${seg(ver)}`, { body });
}

export function restoreVersion(nod: string, ver: string, ifMatch: string): Promise<Node> {
  return api<Node>('POST', `/api/v1/nodes/${seg(nod)}/versions/${seg(ver)}/restore`, { headers: { 'If-Match': ifMatch } });
}

export function deleteVersion(nod: string, ver: string): Promise<void> {
  return api<void>('DELETE', `/api/v1/nodes/${seg(nod)}/versions/${seg(ver)}`);
}

// COMMIT_TIMEOUT_MS is the wait for a commit. The server assembles a large file's pieces when it commits, which can take
// minutes; the default minute would mark the upload failed while the server may still finish it.
export const COMMIT_TIMEOUT_MS = 10 * 60_000;

export function commitUpload(uploadPath: string, body: { name?: string; on_conflict?: string }): Promise<Node> {
  return api<Node>('POST', `${uploadPath}/commit`, { body, timeoutMs: COMMIT_TIMEOUT_MS });
}

export interface ServerLimits {
  max_chunk_size: number;
  max_file_size: number;
}

// LIMITS_STALE_MS is how long the upload limits are used without a read. The boot read seeds them (seedLimits), so the files page
// does not read /info on each mount; after five minutes they are read again, since the Settings page can change them.
export const LIMITS_STALE_MS = 5 * 60_000;
const LIMITS_KEY = ['installation', 'upload-limits'];

async function fetchLimits(): Promise<ServerLimits> {
  const info = await api<{ limits?: ServerLimits }>('GET', '/api/v1/info', { noRedirect: true });
  return info.limits ?? { max_chunk_size: 8 * 1024 * 1024, max_file_size: 0 };
}

// readLimits answers the upload limits: the seeded or cached value while it is fresh, otherwise a read of /api/v1/info.
export function readLimits(qc: QueryClient): Promise<ServerLimits> {
  return qc.fetchQuery({ queryKey: LIMITS_KEY, queryFn: fetchLimits, staleTime: LIMITS_STALE_MS });
}

// seedLimits keeps limits the boot read of /api/v1/info gave, as read ageMs ago.
export function seedLimits(qc: QueryClient, limits: ServerLimits, ageMs = 0): void {
  qc.setQueryData<ServerLimits>(LIMITS_KEY, limits, { updatedAt: Date.now() - ageMs });
}

// A place in a video or audio file: the seconds the person stopped at and the file's length (0 when unknown).
export interface ResumePlace {
  position_seconds: number;
  duration_seconds: number;
  updated_at?: string;
}

// getResume reads the signed-in person's own place in a file. A file with none reads as 0 seconds.
export function getResume(nod: string): Promise<ResumePlace> {
  needSession();
  return api<ResumePlace>('GET', `/api/v1/nodes/${seg(nod)}/resume`);
}

// putResume stores the place. The server keeps the last one only.
export function putResume(nod: string, position: number, duration: number): Promise<void> {
  needSession();
  return api<void>('PUT', `/api/v1/nodes/${seg(nod)}/resume`, { body: { position_seconds: position, duration_seconds: duration } });
}

// Bookmark is a place the signed-in person marked in a file, with an optional label (decision 218).
export interface Bookmark {
  id: string;
  position_seconds: number;
  label: string;
  created_at: string;
}

// listBookmarks reads the person's own bookmarks for a file.
export function listBookmarks(nod: string): Promise<Bookmark[]> {
  needSession();
  return api<{ bookmarks: Bookmark[] }>('GET', `/api/v1/nodes/${seg(nod)}/bookmarks`).then((r) => r.bookmarks ?? []);
}

// addBookmark marks a place in the file. The server keeps at most BOOKMARK_LIMIT per person and file.
export function addBookmark(nod: string, position: number, label: string): Promise<Bookmark> {
  needSession();
  return api<Bookmark>('POST', `/api/v1/nodes/${seg(nod)}/bookmarks`, { body: { position_seconds: position, label } });
}

// relabelBookmark sets a bookmark's label.
export function relabelBookmark(nod: string, bmk: string, label: string): Promise<Bookmark> {
  needSession();
  return api<Bookmark>('PATCH', `/api/v1/nodes/${seg(nod)}/bookmarks/${seg(bmk)}`, { body: { label } });
}

// deleteBookmark removes a bookmark.
export function deleteBookmark(nod: string, bmk: string): Promise<void> {
  needSession();
  return api<void>('DELETE', `/api/v1/nodes/${seg(nod)}/bookmarks/${seg(bmk)}`);
}

// SubtitleFile is a .vtt or .srt file beside a video, with the same name.
export interface SubtitleFile {
  id: string;
  name: string;
  format: 'vtt' | 'srt';
}

export interface EmbeddedSubtitleTrack {
  index: number;
  language: string;
  title: string;
  forced: boolean;
  default: boolean;
  supported: boolean;
}

export interface EmbeddedSubtitleList {
  state: 'ready' | 'pending' | 'off' | 'failed';
  tracks: EmbeddedSubtitleTrack[];
  retryAfter: number;
}

export interface MediaChapter {
  start: number;
  end: number;
  title: string;
}

export interface ChapterList {
  state: 'ready' | 'pending' | 'off' | 'failed';
  chapters: MediaChapter[];
  retryAfter: number;
}

function cleanTitle(value: unknown): string | null {
  return typeof value === 'string' && [...value].length <= 200 && !/[\u0000-\u001f\u007f-\u009f]/u.test(value) ? value : null;
}

function embeddedTrack(value: unknown): EmbeddedSubtitleTrack | null {
  if (typeof value !== 'object' || value === null) return null;
  const v = value as Record<string, unknown>;
  const title = cleanTitle(v.title);
  if (!Number.isInteger(v.index) || (v.index as number) < 0 || (v.index as number) > 63 ||
    typeof v.language !== 'string' || !/^(?:[a-zA-Z]{2,3})?$/.test(v.language) || title === null ||
    typeof v.forced !== 'boolean' || typeof v.default !== 'boolean' || typeof v.supported !== 'boolean') return null;
  return { index: v.index as number, language: v.language, title, forced: v.forced, default: v.default, supported: v.supported };
}

function chapter(value: unknown): MediaChapter | null {
  if (typeof value !== 'object' || value === null) return null;
  const v = value as Record<string, unknown>;
  const title = cleanTitle(v.title);
  if (typeof v.start !== 'number' || !Number.isFinite(v.start) || v.start < 0 ||
    typeof v.end !== 'number' || !Number.isFinite(v.end) || v.end < v.start || title === null) return null;
  return { start: v.start, end: v.end, title };
}

function state(value: unknown): EmbeddedSubtitleList['state'] {
  return value === 'ready' || value === 'pending' || value === 'off' || value === 'failed' ? value : 'failed';
}

function subtitleFiles(value: unknown): SubtitleFile[] {
  if (!Array.isArray(value)) return [];
  return value.flatMap((item): SubtitleFile[] => {
      if (typeof item !== 'object' || item === null) return [];
      const v = item as Record<string, unknown>;
      return typeof v.id === 'string' && typeof v.name === 'string' && (v.format === 'vtt' || v.format === 'srt')
        ? [{ id: v.id, name: v.name, format: v.format }]
        : [];
  });
}

function embeddedBlock(raw: unknown, retryAfter: number): EmbeddedSubtitleList {
  if (typeof raw !== 'object' || raw === null) return { state: 'failed', tracks: [], retryAfter: 0 };
  const v = raw as Record<string, unknown>;
  const s = state(v.state);
  const tracks = Array.isArray(v.tracks) ? v.tracks.flatMap((x): EmbeddedSubtitleTrack[] => {
    const parsed = embeddedTrack(x);
    return parsed ? [parsed] : [];
  }).slice(0, 64) : [];
  return { state: s, tracks, retryAfter: s === 'pending' ? retryAfter : 0 };
}

// requestSubtitleInfo reads both subtitle lists in one request for callers that need either or both.
async function requestSubtitleInfo(nod: string): Promise<{ items: SubtitleFile[]; embedded: EmbeddedSubtitleList }> {
  needSession();
  const meta = { status: 0, retryAfter: 0 };
  const answer: unknown = await api<unknown>('GET', `/api/v1/nodes/${seg(nod)}/subtitles`, { meta });
  const r = typeof answer === 'object' && answer !== null ? answer as Record<string, unknown> : {};
  return { items: subtitleFiles(r.items), embedded: embeddedBlock(r.embedded, meta.retryAfter) };
}

// listSubtitlesWithEmbedded reads both subtitle lists in one request for a player opening a video.
export function listSubtitlesWithEmbedded(nod: string): Promise<{ items: SubtitleFile[]; embedded: EmbeddedSubtitleList }> {
  return requestSubtitleInfo(nod);
}

// listSubtitles names the subtitle files beside a file. Each is read by its own content route.
export function listSubtitles(nod: string): Promise<SubtitleFile[]> {
  return requestSubtitleInfo(nod).then(({ items }) => items);
}

// listEmbeddedSubtitles reads embedded metadata without changing listSubtitles' sidecar return value.
export function listEmbeddedSubtitles(nod: string): Promise<EmbeddedSubtitleList> {
  return requestSubtitleInfo(nod).then(({ embedded }) => embedded);
}

// embeddedSubtitle reads one embedded text track only when the viewer selects it.
export async function embeddedSubtitle(nod: string, index: number): Promise<{ state: 'ready'; text: string } | { state: 'pending'; retryAfter: number }> {
  needSession();
  if (!Number.isInteger(index) || index < 0 || index > 63) throw new ApiError(400, 'invalid_request', {}, 0);
  const meta = { status: 0, retryAfter: 0 };
  const text = await api<string>('GET', `/api/v1/nodes/${seg(nod)}/subtitles/embedded/${index}`, { headers: { Accept: 'text/vtt' }, meta, text: true });
  if (meta.status === 200) return { state: 'ready', text };
  if (meta.status === 202) return { state: 'pending', retryAfter: meta.retryAfter || 1 };
  throw new ApiError(meta.status, meta.status === 422 ? 'unavailable' : meta.status === 429 ? 'rate_limited' : 'request_failed', {}, meta.retryAfter);
}

// chapters reads cleaned chapter metadata for the player.
export async function chapters(nod: string): Promise<ChapterList> {
  needSession();
  const meta = { status: 0, retryAfter: 0 };
  const raw: unknown = await api<unknown>('GET', `/api/v1/nodes/${seg(nod)}/chapters`, { meta });
  if (meta.status === 202) return { state: 'pending', chapters: [], retryAfter: meta.retryAfter || 1 };
  if (typeof raw !== 'object' || raw === null) return { state: 'failed', chapters: [], retryAfter: 0 };
  const v = raw as Record<string, unknown>;
  const s = state(v.state);
  const items = Array.isArray(v.chapters) ? v.chapters.flatMap((x): MediaChapter[] => {
    const parsed = chapter(x);
    return parsed ? [parsed] : [];
  }).slice(0, 1000).sort((a, b) => a.start - b.start) : [];
  return { state: s, chapters: items, retryAfter: s === 'pending' ? meta.retryAfter || 1 : 0 };
}
