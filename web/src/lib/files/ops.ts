// SPDX-License-Identifier: AGPL-3.0-or-later

// Operations the file browser composes from the API: names, upload targets, dropped files and downloads.
// The server checks everything again; these checks only spare a round trip and give the person an early
// answer.
import { sessionFetch } from "../offline/sessionFetch";
import { contentPath } from './api';
import type { Here } from './location';
import { joinPath } from './location';
import type { UploadTarget } from './uploads';

const NAME_MAX_BYTES = 255;

// CONTROL matches control, format and line-separator characters, which a name may not hold. The left-to-right and
// right-to-left marks and the zero-width joiners (U+200C to U+200F) are allowed, so only U+200B is matched here.
const CONTROL = new RegExp('[\\u0000-\\u001f\\u007f-\\u009f\\u200b\\u2028-\\u202e\\u2060-\\u206f\\ufeff]');

export type NameProblem = 'empty' | 'slash' | 'dot' | 'long' | 'edge' | 'control';

// INVISIBLE matches the characters a local name may not keep on the server: format characters and the line and
// paragraph separators, except U+200C to U+200F, which a name may hold.
const INVISIBLE = /[\p{Cf}\p{Zl}\p{Zp}]/gu;
const INVISIBLE_ONE = /[\p{Cf}\p{Zl}\p{Zp}]/u;

// EDGE_SPACE is one of the runes Go's unicode.IsSpace counts, which the server refuses at either end of a name. It is
// written out rather than left to JS \s, which misses U+0085.
const EDGE_SPACE = /[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]/;
const LEADING_SPACES = /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+/;
const TRAILING_SPACES = /[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+$/;

// removedInvisible says whether uploadName drops this rune: a format, line or paragraph separator outside U+200C to U+200F,
// which a name may keep.
function removedInvisible(ch: string): boolean {
  const code = ch.codePointAt(0) ?? 0;
  if (code >= 0x200c && code <= 0x200f) return false;
  return INVISIBLE_ONE.test(ch);
}

// CP1252 maps the C1 control runes U+0080 to U+009F that Windows-1252 defines to the character each byte stands for. The
// five it leaves undefined (U+0081, U+008D, U+008F, U+0090 and U+009D) are absent, so they are dropped.
const CP1252: ReadonlyMap<number, string> = new Map([
  [0x80, '\u20ac'], [0x82, '\u201a'], [0x83, '\u0192'], [0x84, '\u201e'],
  [0x85, '\u2026'], [0x86, '\u2020'], [0x87, '\u2021'], [0x88, '\u02c6'],
  [0x89, '\u2030'], [0x8a, '\u0160'], [0x8b, '\u2039'], [0x8c, '\u0152'],
  [0x8e, '\u017d'], [0x91, '\u2018'], [0x92, '\u2019'], [0x93, '\u201c'],
  [0x94, '\u201d'], [0x95, '\u2022'], [0x96, '\u2013'], [0x97, '\u2014'],
  [0x98, '\u02dc'], [0x99, '\u2122'], [0x9a, '\u0161'], [0x9b, '\u203a'],
  [0x9c, '\u0153'], [0x9e, '\u017e'], [0x9f, '\u0178'],
]);

// removedControl says whether uploadName replaces or drops this rune: every control character (U+0000 to U+001F and
// U+007F), and the C1 range U+0080 to U+009F, where the defined slots take their Windows-1252 character.
function removedControl(ch: string): boolean {
  const code = ch.codePointAt(0) ?? 0;
  return code <= 0x1f || code === 0x7f || (code >= 0x80 && code <= 0x9f);
}

// uploadName removes from a local name the characters the server refuses. First the control characters: U+0080 to U+009F
// become the Windows-1252 character of that byte, except the five undefined slots, and every other control character is
// dropped. Then the invisible characters (format, line and paragraph separators) outside U+200C to U+200F, then the
// spaces at either end, as the command line does. changed says whether anything was replaced or removed.
export function uploadName(name: string): { name: string; changed: boolean } {
  let changed = false;
  const controls = name.replace(/[\u0000-\u001f\u007f-\u009f]/g, (ch) => {
    changed = true;
    return CP1252.get(ch.codePointAt(0) ?? 0) ?? '';
  });
  const clean = controls.replace(INVISIBLE, (ch) => {
    const code = ch.codePointAt(0) ?? 0;
    if (code >= 0x200c && code <= 0x200f) return ch;
    changed = true;
    return '';
  });
  const trimmed = clean.replace(LEADING_SPACES, '').replace(TRAILING_SPACES, '');
  if (trimmed !== clean) changed = true;
  return { name: trimmed, changed };
}

// visibleName writes a raw local name with every character uploadName would replace or remove shown as <U+XXXX>
// (upper-case hex, at least 4 digits), so a refusal can show a name the person can read. The spaces at either end count
// too.
export function visibleName(name: string): string {
  const chars = Array.from(name);
  const kept: number[] = [];
  chars.forEach((ch, i) => {
    if (!removedControl(ch) && !removedInvisible(ch)) kept.push(i);
  });
  const edge = new Set<number>();
  let lead = 0;
  while (lead < kept.length && EDGE_SPACE.test(chars[kept[lead]])) edge.add(kept[lead++]);
  let tail = kept.length;
  while (tail > lead && EDGE_SPACE.test(chars[kept[tail - 1]])) edge.add(kept[--tail]);
  return chars
    .map((ch, i) => {
      if (!removedControl(ch) && !removedInvisible(ch) && !edge.has(i)) return ch;
      const code = ch.codePointAt(0) ?? 0;
      return `<U+${code.toString(16).toUpperCase().padStart(4, '0')}>`;
    })
    .join('');
}

// nameProblem reports why a name cannot be used, or null when it can. The server's rules are the same.
export function nameProblem(raw: string): NameProblem | null {
  const name = raw.normalize('NFC');
  if (name.trim() === '') return 'empty';
  if (name.startsWith(' ') || name.endsWith(' ')) return 'edge';
  if (name.includes('/') || name.includes('\\')) return 'slash';
  if (name === '.' || name === '..') return 'dot';
  if (new TextEncoder().encode(name).length > NAME_MAX_BYTES) return 'long';
  if (CONTROL.test(name)) return 'control';
  return null;
}

// nameMessageKey is the catalogue key of a name problem.
export function nameMessageKey(p: NameProblem): string {
  return `files.name.${p}`;
}

// UploadWhere is a place a file can go into: its folder, the directory in it by ID (null for the folder's root), and the
// directory's path from the folder's root ("/" for the root), or null when the path is unknown.
export interface UploadWhere {
  folder: string;
  dirID: string | null;
  path: string | null;
}

// uploadTargetWhere is where a file goes when it is dropped or picked in a place. A file in a folder's subdirectory needs
// the place's path; without one, the upload cannot be made.
export function uploadTargetWhere(where: UploadWhere, relDir: string): UploadTarget | null {
  if (relDir === '') {
    if (where.dirID !== null) return { folder: where.folder, parent: where.dirID };
    return { folder: where.folder, path: '/' };
  }
  const base = where.path;
  if (base === null) return null;
  const path = relDir.split('/').reduce<string | null>((p, seg) => (p === null ? null : joinPath(p, seg)), base);
  if (path === null) return null;
  return { folder: where.folder, path, parents: true };
}

// uploadTargetFor is where a file goes when it is dropped or picked in the browser's current place.
export function uploadTargetFor(here: Here, relDir: string): UploadTarget | null {
  return uploadTargetWhere({ folder: here.folder, dirID: here.dir?.id ?? null, path: here.path }, relDir);
}

// DroppedFile is a file with the folders it sits in, relative to the place it was dropped on.
export interface DroppedFile {
  file: File;
  relDir: string;
}

// fromFileList reads a picked file list. A folder pick carries each file's relative path.
export function fromFileList(list: FileList | File[]): DroppedFile[] {
  return Array.from(list).map((file) => {
    const rel = (file as File & { webkitRelativePath?: string }).webkitRelativePath ?? '';
    const parts = rel.split('/');
    parts.pop();
    return { file, relDir: parts.join('/') };
  });
}

// fromDataTransfer reads files dropped on the browser, following dropped folders. Browsers without the
// entries API get the flat file list.
export async function fromDataTransfer(dt: DataTransfer): Promise<DroppedFile[]> {
  const entries: FileSystemEntry[] = [];
  for (const item of Array.from(dt.items ?? [])) {
    const entry = (item as DataTransferItem & { webkitGetAsEntry?: () => FileSystemEntry | null }).webkitGetAsEntry?.();
    if (entry) entries.push(entry);
  }
  if (entries.length === 0) return fromFileList(dt.files);
  const out: DroppedFile[] = [];
  for (const e of entries) await walk(e, '', out);
  return out;
}

async function walk(entry: FileSystemEntry, dir: string, out: DroppedFile[]): Promise<void> {
  if (entry.isFile) {
    const file = await new Promise<File>((resolve, reject) => (entry as FileSystemFileEntry).file(resolve, reject));
    out.push({ file, relDir: dir });
    return;
  }
  if (!entry.isDirectory) return;
  const reader = (entry as FileSystemDirectoryEntry).createReader();
  const name = dir === '' ? entry.name : `${dir}/${entry.name}`;
  // readEntries returns at most a batch at a time; read until it is empty.
  for (;;) {
    const batch = await new Promise<FileSystemEntry[]>((resolve, reject) => reader.readEntries(resolve, reject));
    if (batch.length === 0) break;
    for (const child of batch) await walk(child, name, out);
  }
}

// downloadNode starts a download of one file. It asks the server first: a download the no-download rule
// refuses answers 403, which a plain link could not show, so the request is made as a HEAD. A refusal
// resolves to false.
export async function startDownload(nod: string): Promise<boolean> {
  return startDownloadURL(contentPath(nod, 'attachment'));
}

// startDownloadURL is startDownload for any same-origin content address, such as an earlier version's.
export async function startDownloadURL(url: string): Promise<boolean> {
  const res = await sessionFetch(url, { method: 'HEAD', credentials: 'same-origin', cache: 'no-store' });
  if (!res.ok) return false;
  const a = document.createElement('a');
  a.href = url;
  a.setAttribute('download', '');
  a.rel = 'noopener';
  document.body.appendChild(a);
  a.click();
  a.remove();
  return true;
}
