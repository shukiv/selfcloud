// SPDX-License-Identifier: AGPL-3.0-or-later

import assert from 'node:assert/strict';
import test from 'node:test';
import { createPlayerCallQueue } from '../public/player/queue.js';

test('player calls run in order and a rejection does not stop the next call', async () => {
  const events = [];
  const errors = [];
  let rejectSeek;
  const invoke = createPlayerCallQueue(() => errors.push('internal'), 1000);
  const seek = invoke(() => {
    events.push('seek started');
    return new Promise((_, reject) => { rejectSeek = reject; });
  });
  const play = invoke(() => { events.push('play started'); });

  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(events, ['seek started']);
  rejectSeek(new Error('seek rejected'));
  await Promise.all([seek, play]);

  assert.deepEqual(errors, ['internal']);
  assert.deepEqual(events, ['seek started', 'play started']);
});

test('a never-settling player call times out and the next call runs', async () => {
  const events = [];
  const errors = [];
  const invoke = createPlayerCallQueue(() => errors.push('internal'), 5);
  const seek = invoke(() => new Promise(() => {}));
  const play = invoke(() => { events.push('play started'); });

  await Promise.all([seek, play]);

  assert.deepEqual(errors, ['internal']);
  assert.deepEqual(events, ['play started']);
});

test('synchronous initial calls stay ahead of a call queued while the first is running', async () => {
  const events = [];
  let finishA;
  const invoke = createPlayerCallQueue(() => {}, 1000);
  const a = invoke(() => {
    events.push('a');
    return new Promise((resolve) => { finishA = resolve; });
  });
  const b = invoke(() => { events.push('b'); });
  const c = invoke(() => { events.push('c'); });

  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(events, ['a']);
  const d = invoke(() => { events.push('d'); });
  finishA();
  await Promise.all([a, b, c, d]);

  assert.deepEqual(events, ['a', 'b', 'c', 'd']);
});
