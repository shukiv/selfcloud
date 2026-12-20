// SPDX-License-Identifier: AGPL-3.0-or-later

// The rules a kept copy must meet to be served, shared by the service worker (sw.js) and the offline page (offline.js).
// This is a classic script so the worker can load it with importScripts and the page with a script tag, both under the
// policy's script-src 'self'. It moves the worker's offlineType(), expired() and the condition list keptFile() used to
// apply before serving a copy, so the page lists only what the worker would answer.
(function () {
  const PIECE = 8 * 1024 * 1024;
  const NATIVE_VIDEO = ['video/mp4', 'video/webm', 'video/ogg', 'video/quicktime', 'video/x-m4v', 'video/3gpp', 'video/x-matroska'];

  function offlineType(type) {
    return type === 'application/pdf' || type === 'application/epub+zip' ||
      NATIVE_VIDEO.includes(type) || /^audio\/[a-z0-9.+_-]+$/.test(type);
  }

  // Fail closed: a missing or non-numeric date or limit counts as expired.
  function expired(file, current, now) {
    const at = now === undefined ? Date.now() : now;
    return !Number.isFinite(file.checkedAt) || !Number.isFinite(current.maxDays) ||
      file.checkedAt <= at - current.maxDays * 86400000;
  }

  // servable reports whether the worker would serve file as the kept copy of id for current at now: the owner matches,
  // the copy is whole, its type is one the page can play or open, it has not aged out, and its pieces are all there.
  function servable(file, current, id, now) {
    if (current === null || typeof current !== 'object') return false;
    if (typeof current.userId !== 'string' || current.userId === '') return false;
    if (typeof current.accountId !== 'string' || current.accountId === '') return false;
    if (file === null || typeof file !== 'object') return false;
    if (file.id !== id || file.userId !== current.userId || file.accountId !== current.accountId) return false;
    if (file.complete !== true) return false;
    if (!offlineType(file.mime)) return false;
    if (expired(file, current, now)) return false;
    if (!Number.isSafeInteger(file.size) || file.size < 0) return false;
    return file.chunks === Math.ceil(file.size / PIECE);
  }

  self.selfcloudOffline = { servable: servable, expired: expired };
})();
