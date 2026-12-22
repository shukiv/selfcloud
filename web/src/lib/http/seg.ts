// SPDX-License-Identifier: AGPL-3.0-or-later

// seg encodes an id or name pasted into a path segment of an address. A whole path is never seg'd: encode it
// per segment (split on "/", seg each, join with "/").
export function seg(value: string): string {
  return encodeURIComponent(value);
}
