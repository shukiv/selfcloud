// SPDX-License-Identifier: AGPL-3.0-or-later
// This screenshot config imports the Node URL helper without @types/node.
declare module "node:url" {
  export function fileURLToPath(url: URL): string;
}
