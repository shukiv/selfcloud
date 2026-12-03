// SPDX-License-Identifier: AGPL-3.0-or-later

// The rules of the Import entry and the progress page (decision 92, im2). They are pure, so each rule is tested apart from
// the page that uses it.
import { ApiError } from '../apiError';
import { parseFilesPath, validID } from '../files/route';
import { atLeast } from '../files/roles';
import type { Role } from '../files/types';

// ImportTarget is the place an import writes into: a folder, and a directory of it (null for the folder's root).
export interface ImportTarget {
  folder: string;
  parent: string | null;
}

// importTargetOf reads the import target from an address (the pathname, without its query). It takes no stored place: the
// folder is the one the address names at the moment of the click (decision 92). My files is the caller's personal folder, which the
// caller passes in. An address that names no folder (a node, a search, Recent, Starred, Shared, the trash, Storage) has none.
export function importTargetOf(pathname: string, personalFolder: string | null): ImportTarget | null {
  const route = parseFilesPath(pathname);
  if (!route) return null;
  if (route.kind === 'my') {
    return personalFolder && validID('fld', personalFolder) ? { folder: personalFolder, parent: null } : null;
  }
  if (route.kind === 'folder') return { folder: route.folder, parent: null };
  if (route.kind === 'dir') return { folder: route.folder, parent: route.dir };
  return null;
}

// ImportEntryFacts is what the Import entry needs to decide whether it shows.
export interface ImportEntryFacts {
  target: ImportTarget | null;
  // role is the caller's role on the place the target names: the directory's, or the folder's at its root.
  role: string | null | undefined;
  folderKind: 'team' | 'personal';
  impersonating: boolean;
  admin: boolean;
  visitor: boolean;
  // sourceOn is whether GET /imports/sources lists an enabled source.
  sourceOn: boolean;
}

// importEntryVisible says whether Import shows. It mirrors the server rule (handleCreateImport): a contributor on the
// caller's own folder, or an editor on a team space, into a directory of it. A role above that passes too, since a role
// only rises down the chain. Impersonation, a share-link visitor, an installation admin and an off source hide it.
export function importEntryVisible(f: ImportEntryFacts): boolean {
  if (!f.target || f.impersonating || f.admin || f.visitor || !f.sourceOn) return false;
  const need: Role = f.folderKind === 'team' ? 'editor' : 'contributor';
  return atLeast(f.role, need);
}

// importStateKey is the text key of an import's state, as the list and the progress page show it.
const STATE_KEYS: Record<string, string> = {
  queued: "imports.state.queued",
  running: "imports.state.running",
  paused: "imports.state.paused",
  cancelled: "imports.state.cancelled",
  done: "imports.state.done",
  failed: "imports.state.failed",
};
export function importStateKey(state: string): string {
  return Object.prototype.hasOwnProperty.call(STATE_KEYS, state) ? STATE_KEYS[state] : "imports.state.unknown";
}

// pauseReasonKey is the text key that says why a paused import is paused, and what to do: a full quota or a full disk (decision
// 92). Any other reason gets the general sentence.
export function pauseReasonKey(reason: string): string {
  if (reason === "quota_exceeded") return "imports.pause.quota";
  if (reason === "storage_full") return "imports.pause.storage";
  return "imports.pause.other";
}

// IMPORT_POLL_MS is how often the progress page reads an import that can still change.
export const IMPORT_POLL_MS = 2000;

// importPollInterval is the read interval for an import in a state, or false when the page should not read it again:
// while it is queued or running the counts move, and while it is paused or ended they do not (decision 92).
export function importPollInterval(state: string): number | false {
  return state === 'queued' || state === 'running' ? IMPORT_POLL_MS : false;
}

// Each refusal of an import names its limit in details.reason. The text for each limit is a key of its own, so the dialog
// reads a sentence and not a code. A refusal with no reason of its own is left to the file errors (null here).
const REASON_KEYS: Record<string, string> = {
  too_many_archives: 'imports.err.archives',
  too_many_imports: 'imports.err.running',
  too_many_unfinished: 'imports.err.unfinished',
};

// importErrorKey is the text key of an import refusal, or null when the error has none of its own.
export function importErrorKey(err: unknown): string | null {
  if (!(err instanceof ApiError)) return null;
  const reason = err.details.reason;
  return typeof reason === 'string' && Object.prototype.hasOwnProperty.call(REASON_KEYS, reason) ? REASON_KEYS[reason] : null;
}
