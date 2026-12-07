// SPDX-License-Identifier: AGPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { myFilesPlace, newEntries, newPlaceFor, placeOfHere, queueInto, type NewPlace } from './newPlace';
import { fromDataTransfer, uploadTargetWhere } from './ops';
import { manager } from './uploads';
import type { Here } from './location';

const keys = (p: NewPlace) => newEntries(p).filter((e) => e.visible).map((e) => `${e.key}:${e.enabled ? 'on' : 'off'}`);

describe('where the New actions act', () => {
  it('acts on the folder shown on a files page', () => {
    const shown = myFilesPlace('fld_mine');
    expect(newPlaceFor(true, shown, 'fld_mine')).toBe(shown);
  });

  it('acts on My files off the files pages, never on a folder the page did not show', () => {
    const shown = myFilesPlace('fld_team');
    expect(newPlaceFor(false, shown, 'fld_mine')?.where).toEqual({ folder: 'fld_mine', dirID: null, path: '/' });
  });

  it('waits on a files page whose folder is not read yet, and does not fall back to My files', () => {
    expect(newPlaceFor(true, null, 'fld_mine')).toBeNull();
  });

  it('has no place for a person with no My files (an installation admin)', () => {
    expect(newPlaceFor(false, null, null)).toBeNull();
    expect(newPlaceFor(true, null, null)).toBeNull();
  });

  it('takes the place shown from the page: its folder, its directory by ID, and its path', () => {
    const here = { folder: 'fld_t', dir: { id: 'nod_d' }, path: '/a/b' } as unknown as Here;
    expect(placeOfHere(here, true, true).where).toEqual({ folder: 'fld_t', dirID: 'nod_d', path: '/a/b' });
    const root = { folder: 'fld_t', dir: null, path: '/' } as unknown as Here;
    expect(placeOfHere(root, true, true).where).toEqual({ folder: 'fld_t', dirID: null, path: '/' });
  });
});

describe('which entries the place takes (the toolbar rules)', () => {
  it('My files takes all three', () => {
    expect(keys(myFilesPlace('fld_mine'))).toEqual(['newFolder:on', 'upload:on', 'uploadFolder:on']);
  });

  it('a directory with no path takes files only: no folder can be made or uploaded there', () => {
    const p: NewPlace = { where: { folder: 'fld_t', dirID: 'nod_d', path: null }, canFolder: false, canUpload: true, canUploadFolder: false, readOnly: false, canEdit: true };
    expect(keys(p)).toEqual(['upload:on']);
  });

  it('a read-only folder shows every entry disabled, so the reason can show with them, and sends nothing elsewhere', () => {
    const p: NewPlace = { where: { folder: 'fld_t', dirID: null, path: '/' }, canFolder: false, canUpload: false, canUploadFolder: false, readOnly: true, canEdit: false };
    expect(keys(p)).toEqual(['newFolder:off', 'upload:off', 'uploadFolder:off']);
  });
});

describe('queueInto', () => {
  afterEach(() => vi.restoreAllMocks());

  const file = (name: string) => new File(['x'], name);

  it('puts a picked file at the root of My files, and a folder pick under the path of its place', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    const skipped = queueInto({ folder: 'fld_mine', dirID: null, path: '/' }, [
      { file: file('a.txt'), relDir: '' },
      { file: file('b.txt'), relDir: 'photos/2026' },
    ]);
    expect(skipped).toBe(0);
    expect(add).toHaveBeenCalledTimes(1);
    const batch = add.mock.calls[0][0];
    expect(batch.map((b) => b.target)).toEqual([
      { folder: 'fld_mine', path: '/' },
      { folder: 'fld_mine', path: '/photos/2026', parents: true },
    ]);
  });

  it('puts a file into the directory shown by its ID, and counts a folder it cannot place as skipped', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    const skipped = queueInto({ folder: 'fld_t', dirID: 'nod_d', path: null }, [
      { file: file('a.txt'), relDir: '' },
      { file: file('b.txt'), relDir: 'sub' },
    ]);
    expect(skipped).toBe(1);
    expect(add.mock.calls[0][0].map((b) => b.target)).toEqual([{ folder: 'fld_t', parent: 'nod_d' }]);
  });

  it('queues nothing when nothing could be placed', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    expect(queueInto({ folder: 'fld_t', dirID: null, path: null }, [{ file: file('a.txt'), relDir: 'x' }])).toBe(1);
    expect(add).not.toHaveBeenCalled();
  });

  it('keeps the upload target of a place the same as the one the page gives (uploadTargetWhere)', () => {
    expect(uploadTargetWhere({ folder: 'f', dirID: null, path: '/' }, '')).toEqual({ folder: 'f', path: '/' });
    expect(uploadTargetWhere({ folder: 'f', dirID: 'd', path: '/x' }, '')).toEqual({ folder: 'f', parent: 'd' });
    expect(uploadTargetWhere({ folder: 'f', dirID: null, path: '/x' }, 'y')).toEqual({ folder: 'f', path: '/x/y', parents: true });
  });
});

// A dropped folder holds its children, and a dropped file answers with its File, as the entries API does.
function dirEntry(name: string, children: FileSystemEntry[]): FileSystemEntry {
  return {
    isFile: false,
    isDirectory: true,
    name,
    createReader: () => {
      let read = false;
      return {
        readEntries: (resolve: (entries: FileSystemEntry[]) => void) => {
          resolve(read ? [] : children);
          read = true;
        },
      };
    },
  } as unknown as FileSystemEntry;
}

function fileEntry(file: File): FileSystemEntry {
  return {
    isFile: true,
    isDirectory: false,
    name: file.name,
    file: (resolve: (f: File) => void) => resolve(file),
  } as unknown as FileSystemEntry;
}

describe('queueInto and the invisible characters of local names', () => {
  afterEach(() => vi.restoreAllMocks());

  const file = (name: string) => new File(['x'], name);
  const where = { folder: 'fld_mine', dirID: null, path: '/' };

  it('cleans the file name and marks the row cleaned', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    queueInto(where, [{ file: file('a\u200bb.txt'), relDir: '' }]);
    const batch = add.mock.calls[0][0];
    expect(batch[0].name).toBe('ab.txt');
    expect(batch[0].cleaned).toBe(true);
    expect(batch[0].cleanedFolder).toBeUndefined();
  });

  it('cleans a control character in the file name and marks the row cleaned', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    queueInto(where, [{ file: file('Summer\u0092s Day.mp3'), relDir: '' }]);
    const batch = add.mock.calls[0][0];
    expect(batch[0].name).toBe('Summer\u2019s Day.mp3');
    expect(batch[0].cleaned).toBe(true);
    expect(batch[0].cleanedFolder).toBeUndefined();
  });

  it('cleans a control character in a folder segment and names the mapped segment', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    queueInto(where, [{ file: file('e.txt'), relDir: 'Disc\u0092s' }]);
    const batch = add.mock.calls[0][0];
    expect(batch[0].target.path).toBe('/Disc\u2019s');
    expect(batch[0].cleaned).toBe(false);
    expect(batch[0].cleanedFolder).toBe('Disc\u2019s');
  });

  it('refuses a file name that is only a dropped control character', () => {
    vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    const refuse = vi.spyOn(manager, 'refuseName').mockImplementation(() => undefined);
    const emptyName = file('\u0081');
    queueInto(where, [{ file: emptyName, relDir: '' }]);
    expect(refuse).toHaveBeenCalledWith(emptyName, 'fld_mine', { at: '<U+0081>', folder: false, problem: 'empty' });
  });

  it('cleans every folder segment before building the target path, naming the first changed one', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    queueInto(where, [{ file: file('e.txt'), relDir: 'c\u200bd' }]);
    const batch = add.mock.calls[0][0];
    expect(batch[0].target.path).toBe('/cd');
    expect(batch[0].cleaned).toBe(false);
    expect(batch[0].cleanedFolder).toBe('cd');
  });

  it('marks the file cleaned and names the first changed folder segment when both changed', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    queueInto(where, [{ file: file('z\u200b.txt'), relDir: 'x/c\u200bd/y\u200b' }]);
    const batch = add.mock.calls[0][0];
    expect(batch[0].target.path).toBe('/x/cd/y');
    expect(batch[0].cleaned).toBe(true);
    expect(batch[0].cleanedFolder).toBe('cd');
  });

  it('refuses a folder segment that becomes .. before any target is built', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    const refuse = vi.spyOn(manager, 'refuseName').mockImplementation(() => undefined);
    const f = file('f.txt');
    queueInto(where, [{ file: f, relDir: '..\u200b' }]);
    expect(add).not.toHaveBeenCalled();
    expect(refuse).toHaveBeenCalledWith(f, 'fld_mine', { at: '..<U+200B>', folder: true, problem: 'dot' });
    expect(JSON.stringify(add.mock.calls)).not.toContain('..');
  });

  it('refuses a folder segment that becomes empty and a file name that becomes empty', () => {
    vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    const refuse = vi.spyOn(manager, 'refuseName').mockImplementation(() => undefined);
    const underEmpty = file('a.txt');
    const emptyName = file('\u200b');
    queueInto(where, [
      { file: underEmpty, relDir: 'x/\u200b' },
      { file: emptyName, relDir: '' },
    ]);
    expect(refuse).toHaveBeenCalledWith(underEmpty, 'fld_mine', { at: '<U+200B>', folder: true, problem: 'empty' });
    expect(refuse).toHaveBeenCalledWith(emptyName, 'fld_mine', { at: '<U+200B>', folder: false, problem: 'empty' });
  });

  it('strips the spaces at the ends of a folder segment, refusing one that becomes ..', () => {
    vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    const refuse = vi.spyOn(manager, 'refuseName').mockImplementation(() => undefined);
    const trailing = file('t.txt');
    const leading = file('l.txt');
    queueInto(where, [
      { file: trailing, relDir: '.. ' },
      { file: leading, relDir: ' ..' },
    ]);
    expect(refuse).toHaveBeenCalledWith(trailing, 'fld_mine', { at: '..<U+0020>', folder: true, problem: 'dot' });
    expect(refuse).toHaveBeenCalledWith(leading, 'fld_mine', { at: '<U+0020>..', folder: true, problem: 'dot' });
  });

  it('strips the spaces at the end of a kept folder segment and names it cleaned', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    queueInto(where, [{ file: file('f.txt'), relDir: 'a ' }]);
    const batch = add.mock.calls[0][0];
    expect(batch[0].target.path).toBe('/a');
    expect(batch[0].cleanedFolder).toBe('a');
  });

  it('refuses a file name that is only spaces as empty', () => {
    vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    const refuse = vi.spyOn(manager, 'refuseName').mockImplementation(() => undefined);
    const spaces = file('   ');
    queueInto(where, [{ file: spaces, relDir: '' }]);
    expect(refuse).toHaveBeenCalledWith(spaces, 'fld_mine', { at: '<U+0020><U+0020><U+0020>', folder: false, problem: 'empty' });
  });

  it('keeps a plain name as it is, without the cleaned mark', () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    const plain = file('plain.txt');
    queueInto(where, [{ file: plain, relDir: '' }]);
    const batch = add.mock.calls[0][0];
    expect(batch[0].name).toBe(plain.name);
    expect(batch[0].cleaned).toBe(false);
    expect(batch[0].cleanedFolder).toBeUndefined();
  });
});

describe('queueInto after a drop of a folder', () => {
  afterEach(() => vi.restoreAllMocks());

  it('queues a plain file and refuses a folder whose name becomes .., adding nothing else', async () => {
    const add = vi.spyOn(manager, 'add').mockImplementation(() => undefined);
    const refuse = vi.spyOn(manager, 'refuseName').mockImplementation(() => undefined);
    const plain = new File(['x'], 'plain.txt');
    const nested = new File(['x'], 'f.txt');
    const dt = {
      items: [fileEntry(plain), dirEntry('..\u200b', [fileEntry(nested)])].map((entry) => ({
        webkitGetAsEntry: () => entry,
      })),
    } as unknown as DataTransfer;

    const dropped = await fromDataTransfer(dt);
    queueInto({ folder: 'fld_mine', dirID: null, path: '/' }, dropped);

    expect(add).toHaveBeenCalledTimes(1);
    expect(add.mock.calls[0][0].map((b) => b.name)).toEqual(['plain.txt']);
    expect(refuse).toHaveBeenCalledTimes(1);
    expect(refuse.mock.calls[0][0]).toBe(nested);
    expect(refuse.mock.calls[0][2]).toEqual({ at: '..<U+200B>', folder: true, problem: 'dot' });
  });
});
