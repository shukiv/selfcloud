// SPDX-License-Identifier: AGPL-3.0-or-later
// Type-only @types packages are never bundled; other devOptional packages may be.
export function isBundledEntry(key, entry) {
  if (!key || entry.dev) return false;
  if (entry.devOptional && key.includes('node_modules/@types/')) return false;
  return true;
}
