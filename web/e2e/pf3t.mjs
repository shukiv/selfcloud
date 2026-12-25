// SPDX-License-Identifier: AGPL-3.0-or-later

// Slice pf3t: a thumbnail the browser has seen is not asked of the server again. The member opens a folder of pictures in
// tiles, waits for every thumbnail, goes to another folder and comes back, and the return makes no /thumbnail request that
// reaches the server: a request the browser answers from its memory or disk cache does not count (CDP's
// requestServedFromCache and responseReceived.fromDiskCache). The folders are removed at the end.
import { deflateSync } from 'node:zlib';

const q = (v) => JSON.stringify(v);
const NAMES = ['pf3t-a.png', 'pf3t-b.png', 'pf3t-c.png'];

// crc32 of a buffer, for a PNG chunk.
const TABLE = Array.from({ length: 256 }, (_, n) => {
  let c = n;
  for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
  return c >>> 0;
});
const crc32 = (buf) => {
  let c = 0xffffffff;
  for (const b of buf) c = TABLE[(c ^ b) & 255] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
};
const chunk = (type, data) => {
  const body = Buffer.concat([Buffer.from(type), data]);
  const out = Buffer.alloc(8 + data.length + 4);
  out.writeUInt32BE(data.length, 0);
  body.copy(out, 4);
  out.writeUInt32BE(crc32(body), 8 + data.length);
  return out;
};
// png makes a w by h picture whose colours depend on seed, so each file has its own checksum.
function png(w, h, seed) {
  const raw = Buffer.alloc((w * 3 + 1) * h);
  for (let y = 0; y < h; y++) {
    raw[y * (w * 3 + 1)] = 0;
    for (let x = 0; x < w; x++) {
      const o = y * (w * 3 + 1) + 1 + x * 3;
      raw[o] = (x * 2 + seed * 60) & 255;
      raw[o + 1] = (y * 3) & 255;
      raw[o + 2] = (seed * 90) & 255;
    }
  }
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(w, 0);
  ihdr.writeUInt32BE(h, 4);
  ihdr[8] = 8;
  ihdr[9] = 2;
  return Buffer.concat([Buffer.from('\x89PNG\r\n\x1a\n', 'latin1'), chunk('IHDR', ihdr), chunk('IDAT', deflateSync(raw)), chunk('IEND', Buffer.alloc(0))]);
}

export async function pf3tChecks(h, { page, base, accountKey, teamA }) {
  const { check, api, rawPut } = h;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const made = [];
  for (const dir of ['/pf3t-pics', '/pf3t-other']) {
    made.push((await api(base, 'POST', `/api/v1/folders/${teamA}/directories`, accountKey, { path: dir, parents: false })).id);
  }
  const [picsID, otherID] = made;
  try {
    for (const [i, name] of NAMES.entries()) {
      await rawPut(base, `/api/v1/folders/${teamA}/files?path=${encodeURIComponent(`/pf3t-pics/${name}`)}`, accountKey, png(160 + i * 8, 120, i), 'image/png');
    }
    const url = (id) => `${page.base}/files/${teamA}/${id}`;

    // Thumbnail requests, by request ID: sent, and those the browser answered from a cache.
    const sent = new Set();
    const cached = new Set();
    const isThumb = (u) => /\/api\/v1\/nodes\/[^/]+\/thumbnail\?/.test(u ?? '');
    const onSent = (p) => isThumb(p.request?.url) && sent.add(p.requestId);
    const onServed = (p) => cached.add(p.requestId);
    const onResponse = (p) => {
      if (isThumb(p.response?.url) && (p.response.fromDiskCache || p.response.fromPrefetchCache)) cached.add(p.requestId);
    };
    page.on('Network.requestWillBeSent', onSent);
    page.on('Network.requestServedFromCache', onServed);
    page.on('Network.responseReceived', onResponse);
    try {
      const tilesLoaded = () =>
        page.waitFor(
          `${q(NAMES)}.every((n) => { const t = document.querySelector('[role="option"][aria-label=' + JSON.stringify(n) + ']'); const i = t?.querySelector('img'); return !!i && i.complete && i.naturalWidth > 0; })`,
          30000,
        );
      const openTiles = async (id) => {
        await page.goto(url(id));
        await page.waitFor(`!!document.querySelector('[data-testid="view-toggle"]')?.dataset.view`, 15000);
        await page.evaluate(`(() => { const b = document.querySelector('[data-testid="view-toggle"]'); if (b.dataset.view === 'grid') b.click(); })()`);
      };

      await openTiles(picsID);
      await tilesLoaded();
      await sleep(500);
      const first = [...sent].filter((id) => !cached.has(id)).length;
      check(first >= NAMES.length, `the first view asked the server for ${first} thumbnails (at least ${NAMES.length})`);

      await openTiles(otherID);
      await sleep(500);
      sent.clear();
      cached.clear();
      await openTiles(picsID);
      await tilesLoaded();
      await sleep(1000);
      const toServer = [...sent].filter((id) => !cached.has(id)).length;
      check(toServer === 0, `returning to the folder made ${toServer} thumbnail requests to the server (${sent.size} asked, ${cached.size} from the browser cache)`);
    } finally {
      page.off('Network.requestWillBeSent', onSent);
      page.off('Network.requestServedFromCache', onServed);
      page.off('Network.responseReceived', onResponse);
    }
  } finally {
    for (const id of made) await api(base, 'DELETE', `/api/v1/nodes/${id}`, accountKey).catch(() => {});
  }
}
