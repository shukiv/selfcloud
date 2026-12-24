// SPDX-License-Identifier: AGPL-3.0-or-later

import { beforeAll, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../apiError';

// fileErrors reaches the API client, which reads the window location when it loads; the test gives it a stub first.
let fileErrorText: typeof import('./fileErrors').fileErrorText;
beforeAll(async () => {
  vi.stubGlobal('window', { location: { pathname: '/', search: '', hash: '' }, addEventListener: () => undefined });
  ({ fileErrorText } = await import('./fileErrors'));
});

const refused = (details: Record<string, unknown>) => new ApiError(507, 'quota_exceeded', details, 0);

describe('fileErrorText for a person limit', () => {
  it('names no numbers when the caller may not see them', () => {
    const text = fileErrorText(refused({ scope: 'user' }), 'en');
    expect(text).toBe('Your storage limit is full. Free some space or ask the account owner to raise your limit.');
    expect(text).not.toMatch(/\d/);
  });

  it('gives the numbers to the charged person', () => {
    const text = fileErrorText(refused({ scope: 'user', required_bytes: 2_000_000_000, available_bytes: 500_000_000 }), 'en');
    expect(text).toContain('your storage limit');
    expect(text).toContain('2 GB');
  });

  it('keeps the account wording for an account refusal', () => {
    expect(fileErrorText(refused({ scope: 'quota', required_bytes: 1000, available_bytes: 0 }), 'en')).toContain('your quota');
  });

  it('names no numbers and no scope when the account refusal gives none to a member', () => {
    const text = fileErrorText(refused({}), 'en');
    expect(text).toBe('The account is out of space. Free some space or ask the account owner to raise the limit.');
    expect(text).not.toMatch(/\d/);
    expect(text).not.toContain('the server');
  });
});

describe('fileErrorText for held bytes', () => {
  const GiB = 1024 ** 3;
  const full = (details: Record<string, unknown>) => new ApiError(507, 'storage_full', details, 0);
  const base = { required_bytes: 2 * GiB, available_bytes: GiB };
  const old = 'The server is full: 1.1 GB free, 2.1 GB needed.';

  it('names the held bytes when deleted files are part of the refusal', async () => {
    const { formatBytes } = await import('./format');
    const text = fileErrorText(full({ ...base, scope: 'account', held_bytes: 5 * GiB }), 'en');
    expect(text).toContain(formatBytes(GiB, 'en'));
    expect(text).toContain(formatBytes(2 * GiB, 'en'));
    expect(text).toContain(formatBytes(5 * GiB, 'en'));
    expect(text).toContain('recently deleted files');
  });

  it('keeps the old text when held_bytes is 0 or absent', () => {
    expect(fileErrorText(full({ ...base, scope: 'account', held_bytes: 0 }), 'en')).toBe(old);
    expect(fileErrorText(full({ ...base, scope: 'account' }), 'en')).toBe(old);
  });

  it('keeps the old text for the server scope', () => {
    expect(fileErrorText(full({ ...base, scope: 'server', held_bytes: 5 * GiB }), 'en')).toBe(old);
  });

  it('fills the placeholders in Hebrew', async () => {
    const { formatBytes } = await import('./format');
    const { loadLang } = await import('../i18n');
    await loadLang('he');
    const text = fileErrorText(full({ ...base, scope: 'account', held_bytes: 5 * GiB }), 'he');
    // translate wraps each filled value in direction isolates.
    const [a, r, h] = [GiB, 2 * GiB, 5 * GiB].map((n) => `\u2068${formatBytes(n, 'he')}\u2069`);
    expect(text).toBe(
      `החשבון שלכם יכול להחזיק עד ${a} מהדיסק של השרת להעלאות, והפעולה הזו תביא אותו ל־${r}. זה כולל ${h} של קבצים שנמחקו לאחרונה או של ארכיוני ייבוא, שעדיין נספרים עד שהשרת מוחק אותם.`,
    );
  });
});
