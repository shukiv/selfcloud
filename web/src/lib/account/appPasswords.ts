// SPDX-License-Identifier: AGPL-3.0-or-later

// The app-password routes the browser calls (decision 236): credentials for the read-only WebDAV mount and OPDS
// catalog, on the person's own session only. Each returns what the server answers, or throws an ApiError. The secret
// is in the create answer alone, shown once; the list and the row never carry it.
import { api } from '../api';
import { seg } from '../http/seg';

// AppPassword is one credential as the list and the create answer carry it (without the secret). A revoked one is
// deleted, so the list holds only live ones and there is no revocation time.
export interface AppPassword {
  id: string;
  name: string;
  access: 'read' | 'write';
  prefix: string;
  created_at: string;
  last_used_at: string | null;
}

// listAppPasswords reads the person's app passwords and whether the drive mount and reading-app catalog are on. The
// flags are the live dav.enabled and opds.enabled values, so the page can show their states without another settings read.
// Listing keeps working while both are off, so a leaked app password can always be ended.
export function listAppPasswords(): Promise<{ items: AppPassword[]; mount_enabled: boolean; opds_enabled: boolean }> {
  return api<{ items: AppPassword[]; mount_enabled: boolean; opds_enabled: boolean }>('GET', '/api/v1/me/app-passwords');
}

// opdsCatalogAddress makes the URL shown to reading apps from the installation's public URL. Only absolute HTTP(S)
// URLs are trusted; an absent or invalid value falls back to the origin that opened this page.
export function opdsCatalogAddress(raw: string, pageOrigin: string): string {
  let root = pageOrigin;
  try {
    const parsed = new URL(raw);
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      root = `${parsed.origin}${parsed.pathname.replace(/\/+$/, '')}`;
    }
  } catch {
    // The page's own origin is the safe fallback when the installation has no usable public URL.
  }
  return `${root.replace(/\/+$/, '')}/opds/`;
}

// createAppPassword makes an app password and returns it with its secret, shown once. No access field is sent: the mount
// is read-only today, and the server's default is read.
export function createAppPassword(name: string): Promise<{ app_password: AppPassword; secret: string }> {
  return api<{ app_password: AppPassword; secret: string }>('POST', '/api/v1/me/app-passwords', { body: { name } });
}

// revokeAppPassword ends one app password: the row is deleted and the mount stops accepting it at once. Revoking keeps
// working while the mount is off.
export function revokeAppPassword(id: string): Promise<void> {
  return api<void>('DELETE', `/api/v1/me/app-passwords/${seg(id)}`);
}
