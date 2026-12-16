// SPDX-License-Identifier: AGPL-3.0-or-later
import assert from 'node:assert/strict';
import test from 'node:test';
import { isBundledEntry } from './npm-entries.mjs';

test('keeps devOptional packages outside @types', () => {
  assert.equal(isBundledEntry('node_modules/example-runtime', { devOptional: true }), true);
});

test('skips devOptional @types packages', () => {
  assert.equal(isBundledEntry('node_modules/@types/react', { devOptional: true }), false);
});

test('skips dev packages', () => {
  assert.equal(isBundledEntry('node_modules/example-tool', { dev: true }), false);
});

test('keeps production packages', () => {
  assert.equal(isBundledEntry('node_modules/example-runtime', {}), true);
});
