// SPDX-License-Identifier: AGPL-3.0-or-later

import { baseType } from "../files/kind";

// Match public/sw.js. A container can be kept only if this browser can play it without the decoder.
const videos = new Set(["video/mp4", "video/webm", "video/ogg", "video/quicktime", "video/x-m4v", "video/3gpp", "video/x-matroska"]);
const native = new Map<string, boolean>();

export function playable(mime: string) {
  if (mime === "application/pdf" || mime === "application/epub+zip" || /^audio\/[a-z0-9.+_-]+$/.test(mime)) return true;
  if (!videos.has(mime)) return false;
  if (!native.has(mime)) native.set(mime, !!document.createElement("video").canPlayType(mime));
  return native.get(mime);
}

export function supportedFile(type: string | undefined) {
  const mime = baseType(type);
  return playable(mime) || mime.startsWith("video/");
}
