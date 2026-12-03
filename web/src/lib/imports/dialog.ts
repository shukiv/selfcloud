// SPDX-License-Identifier: AGPL-3.0-or-later

// The open request of the Import dialog (decision 92, im2, D2). It holds the target the address named at the moment the person
// chose Import, and nothing else: the place the files page shows is never read here. The shell mounts the dialog while it is set.
import { writable } from '../store';
import type { ImportTarget } from './entry';

export const importRequest = writable<ImportTarget | null>(null);

export function openImport(target: ImportTarget): void {
  importRequest.set(target);
}

export function closeImport(): void {
  importRequest.set(null);
}
