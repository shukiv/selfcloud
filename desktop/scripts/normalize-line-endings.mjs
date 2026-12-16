// SPDX-License-Identifier: AGPL-3.0-or-later
export function normalizeLineEndings(text) {
  return text.replaceAll('\r\n', '\n');
}
