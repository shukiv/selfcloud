// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { ApiError } from '../apiError';
import { importEntryVisible, importErrorKey, importPollInterval, importTargetOf } from './entry';

const ME = 'fld_mmmmmmmm';
const TEAM = 'fld_tttttttt';
const DIR = 'nod_dddddddd';
const OTHER = 'fld_oooooooo';

describe('where an import goes (D2: the address at the click, never a stored place)', () => {
  it('reads My files, a folder root and a directory from the route', () => {
    expect(importTargetOf('/files', ME)).toEqual({ folder: ME, parent: null });
    expect(importTargetOf(`/files/${TEAM}`, ME)).toEqual({ folder: TEAM, parent: null });
    expect(importTargetOf(`/files/${TEAM}/${DIR}`, ME)).toEqual({ folder: TEAM, parent: DIR });
  });

  it('names no folder on a route that is not a folder, so Import is hidden there', () => {
    expect(importTargetOf(`/n/${DIR}`, ME)).toBeNull();
    expect(importTargetOf('/recent', ME)).toBeNull();
    expect(importTargetOf('/starred', ME)).toBeNull();
    expect(importTargetOf('/trash', ME)).toBeNull();
    expect(importTargetOf('/storage', ME)).toBeNull();
    expect(importTargetOf('/imports', ME)).toBeNull();
    expect(importTargetOf('/files', null)).toBeNull();
  });

  it('takes the folder from the address alone: a previous page\'s folder cannot answer for this one', () => {
    // The first call stands for a page that showed folder OTHER; the second is the address now shown.
    expect(importTargetOf(`/files/${OTHER}`, ME)).toEqual({ folder: OTHER, parent: null });
    expect(importTargetOf(`/files/${TEAM}/${DIR}`, ME)).toEqual({ folder: TEAM, parent: DIR });
  });
});

describe('when Import shows (D1)', () => {
  const personal = { folder: ME, parent: null };
  const base = {
    target: personal,
    role: 'contributor',
    folderKind: 'personal',
    impersonating: false,
    admin: false,
    visitor: false,
    sourceOn: true,
  } as const;

  it('shows for a contributor in their own folder', () => {
    expect(importEntryVisible(base)).toBe(true);
  });

  it('is hidden when the caller has only view rights in the place', () => {
    expect(importEntryVisible({ ...base, role: 'viewer' })).toBe(false);
  });

  it('needs an editor on a team space, which a contributor is not', () => {
    const team = { ...base, target: { folder: TEAM, parent: null }, folderKind: 'team' as const };
    expect(importEntryVisible({ ...team, role: 'contributor' })).toBe(false);
    expect(importEntryVisible({ ...team, role: 'editor' })).toBe(true);
    expect(importEntryVisible({ ...team, role: 'manager' })).toBe(true);
  });

  it('is hidden while impersonating, for a share-link visitor, for an installation admin, and when no source is on', () => {
    expect(importEntryVisible({ ...base, impersonating: true })).toBe(false);
    expect(importEntryVisible({ ...base, visitor: true })).toBe(false);
    expect(importEntryVisible({ ...base, admin: true })).toBe(false);
    expect(importEntryVisible({ ...base, sourceOn: false })).toBe(false);
  });

  it('is hidden on a route that names no folder', () => {
    expect(importEntryVisible({ ...base, target: null })).toBe(false);
  });
});

describe('the progress page reads again only while the import can still change (D5)', () => {
  it('reads every 2 seconds while queued or running', () => {
    expect(importPollInterval('queued')).toBe(2000);
    expect(importPollInterval('running')).toBe(2000);
  });

  it('stops while paused, and when the import has ended', () => {
    expect(importPollInterval('paused')).toBe(false);
    expect(importPollInterval('done')).toBe(false);
    expect(importPollInterval('failed')).toBe(false);
    expect(importPollInterval('cancelled')).toBe(false);
  });

  it('stops for a state it does not know, rather than reading forever', () => {
    expect(importPollInterval('something_new')).toBe(false);
  });
});

describe('a refusal of the import shows as text, not as a code (the first error a real user hits)', () => {
  it('names the limit that refused the archive upload', () => {
    expect(importErrorKey(new ApiError(409, 'conflict', { reason: 'too_many_archives' }, 0))).toBe('imports.err.archives');
  });

  it('names the one-running and the unfinished limits', () => {
    expect(importErrorKey(new ApiError(409, 'conflict', { reason: 'too_many_imports' }, 0))).toBe('imports.err.running');
    expect(importErrorKey(new ApiError(409, 'conflict', { reason: 'too_many_unfinished' }, 0))).toBe(
      'imports.err.unfinished',
    );
  });

  it('leaves a code without its own text to the file errors, and a plain conflict has no import text', () => {
    expect(importErrorKey(new ApiError(507, 'quota_exceeded', {}, 0))).toBeNull();
    expect(importErrorKey(new ApiError(409, 'conflict', {}, 0))).toBeNull();
    expect(importErrorKey(new Error('x'))).toBeNull();
  });
});
