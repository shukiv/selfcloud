// SPDX-License-Identifier: AGPL-3.0-or-later

// The import routes the browser calls (decision 92, the web part im2). Each returns what the server answers, or throws an
// ApiError. The archive is the one source in im2; its upload is made by the upload manager (lib/files/uploads.ts), which
// then starts the import through createImport.
import { api, ApiError } from '../api';
import { seg } from '../http/seg';
import { validID } from '../files/route';

export type ImportState = 'queued' | 'running' | 'paused' | 'cancelled' | 'done' | 'failed';
export type OnConflict = 'fail' | 'rename' | 'replace';

// ImportRow is an import as the server shows it. The failure text is never sent: error_code names the failure.
export interface ImportRow {
  id: string;
  source: string;
  state: ImportState;
  pause_reason?: string;
  error_code?: string;
  folder: string;
  parent: string;
  on_conflict: OnConflict;
  format?: string;
  entries: number;
  declared_bytes: number;
  files: number;
  bytes: number;
  skipped: number;
  job: string;
  created_at: string;
  updated_at: string;
  finished_at: string | null;
}

// ImportItemRow is one entry an import wrote or skipped. Its error_code is the reason of a skip.
export interface ImportItemRow {
  seq: number;
  name: string;
  kind: 'file' | 'dir';
  state: 'done' | 'skipped';
  node: string | null;
  bytes: number;
  error_code: string | null;
}

export interface ImportSourceRow {
  source: string;
  enabled: boolean;
}

// The page size of the caller's list, and of an import's items: the server's defaults.
const LIST_LIMIT = 50;
const ITEMS_LIMIT = 100;

const IMP = /^imp_[a-z0-9]{8,64}$/;
const ACC = /^acc_[a-z0-9]{8,64}$/;

// impPath checks an import ID before it goes into a path: an ID that does not have the shape the server makes is refused.
// The callers are async, so the refusal is a rejected promise, as every other failure is.
function impPath(imp: string): string {
  if (!IMP.test(imp)) throw new ApiError(400, 'invalid_request', {}, 0);
  return `/api/v1/imports/${seg(imp)}`;
}

export function importSources(): Promise<{ sources: ImportSourceRow[] }> {
  return api<{ sources: ImportSourceRow[] }>('GET', '/api/v1/imports/sources');
}

// listImports reads one page of the caller's own imports, newest first. after is the token the last page answered.
export function listImports(after?: string): Promise<{ imports: ImportRow[]; next: string | null }> {
  const params = new URLSearchParams({ limit: String(LIST_LIMIT) });
  if (after) params.set('after', after);
  const q = params.toString();
  return api<{ imports: ImportRow[]; next: string | null }>('GET', `/api/v1/imports?${q}`);
}

export interface NewImport {
  upload: string;
  folder: string;
  // parent is a directory of the folder. Left out, the archive's top level goes to the folder's root.
  parent?: string;
  onConflict: OnConflict;
}

// createImport starts the import of a finished archive upload. The server answers 202 with the import, queued.
export async function createImport(body: NewImport): Promise<ImportRow> {
  if (!validID('fld', body.folder)) throw new ApiError(400, 'invalid_request', {}, 0);
  return api<ImportRow>('POST', '/api/v1/imports', {
    body: {
      source: 'archive',
      upload: body.upload,
      folder: body.folder,
      ...(body.parent ? { parent: body.parent } : {}),
      on_conflict: body.onConflict,
    },
  });
}

export async function getImport(imp: string): Promise<ImportRow> {
  return api<ImportRow>('GET', impPath(imp));
}

// listImportItems reads a page of an import's items. after is the seq of the last item the caller has.
export async function listImportItems(imp: string, after?: number): Promise<{ items: ImportItemRow[]; next: number | null }> {
  const params = new URLSearchParams({ limit: String(ITEMS_LIMIT) });
  if (after !== undefined) params.set('after', String(after));
  const q = params.toString();
  return api<{ items: ImportItemRow[]; next: number | null }>('GET', `${impPath(imp)}/items?${q}`);
}

export async function pauseImport(imp: string): Promise<ImportRow> {
  return api<ImportRow>('POST', `${impPath(imp)}/pause`);
}

export async function resumeImport(imp: string): Promise<ImportRow> {
  return api<ImportRow>('POST', `${impPath(imp)}/resume`);
}

export async function cancelImport(imp: string): Promise<ImportRow> {
  return api<ImportRow>('POST', `${impPath(imp)}/cancel`);
}

// ImportsSwitchRead is the account's archive switch as the account read carries it (GET /accounts/{acc}).
export interface ImportsSwitchRead {
  imports_archive: boolean;
  imports_archive_available: boolean;
}

// getAccountImportSwitch reads the account's own archive switch, and whether the installation offers the source at all (decision 92).
export async function getAccountImportSwitch(acc: string): Promise<ImportsSwitchRead> {
  if (!ACC.test(acc)) throw new ApiError(400, 'invalid_request', {}, 0);
  const a = await api<ImportsSwitchRead & { id: string }>('GET', `/api/v1/accounts/${seg(acc)}`);
  return { imports_archive: a.imports_archive, imports_archive_available: a.imports_archive_available };
}

// setArchiveSwitch turns the archive source on or off for an account. The server admits whoever manages the account (the
// owner, the account key, an installation admin: ManagesAccount, the rule for account settings). This page shows the switch to
// the owner only (decision 92).
export async function setArchiveSwitch(acc: string, enabled: boolean): Promise<{ source: string; enabled: boolean }> {
  if (!ACC.test(acc)) throw new ApiError(400, 'invalid_request', {}, 0);
  return api<{ source: string; enabled: boolean }>('PUT', `/api/v1/accounts/${seg(acc)}/imports/archive`, { body: { enabled } });
}
