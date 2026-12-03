// SPDX-License-Identifier: AGPL-3.0-or-later

// The Import entry's state for the address shown (decision 92, im2): its target, read from the address on each render, and
// whether it shows. The shell's New menu and the files page's New menu both read it, so they agree.
import { useEffect, useState } from "react";
import { useStore } from "../store";
import { isAdmin, session } from "../session";
import type { FolderAccess } from "../files/types";
import { importSources } from "./api";
import { importEntryVisible, importTargetOf, type ImportTarget } from "./entry";

export interface ImportEntryState {
  target: ImportTarget | null;
  visible: boolean;
}

// The archive source is read on each mount, as the owner's switch may have changed since the last one (it can change from
// another page or another client). Mounts that happen together, such as the shell and the files page on one render, share
// the one request in flight. It is not a react-query read: the shell is drawn in tests without a query client.
let inflight: { uid: string; on: Promise<boolean> } | null = null;

function archiveOn(uid: string): Promise<boolean> {
  if (inflight?.uid === uid) return inflight.on;
  const on: Promise<boolean> = importSources()
    .then((r) => r.sources.some((s) => s.source === "archive" && s.enabled))
    .catch(() => false)
    .finally(() => {
      if (inflight?.on === on) inflight = null;
    });
  inflight = { uid, on };
  return on;
}

// useImportEntry reads the entry for the page at pathname. The folder's role is the one the caller has on it (the lower bound
// the list gives); the server answers for a directory with a role of its own.
export function useImportEntry(pathname: string, folders: FolderAccess[]): ImportEntryState {
  const me = useStore(session);
  const admin = isAdmin(me?.user);
  const impersonating = !!me?.impersonation;
  const uid = me?.user.id ?? null;
  const readable = !!me && !admin && !impersonating;
  const [source, setSource] = useState<{ uid: string | null; on: boolean }>({ uid: null, on: false });
  useEffect(() => {
    if (!readable || uid === null) return;
    let live = true;
    void archiveOn(uid).then((on) => {
      if (live) setSource({ uid, on });
    });
    return () => {
      live = false;
    };
  }, [readable, uid]);
  const personal = admin ? null : (folders.find((f) => f.kind === "personal") ?? null);
  const target = importTargetOf(pathname, personal?.id ?? null);
  const folder = folders.find((f) => f.id === target?.folder);
  const visible = importEntryVisible({
    target,
    role: folder?.role,
    folderKind: folder?.kind ?? "personal",
    impersonating,
    admin,
    // No session means no read of the source (readable is false), so the entry stays hidden on a signed-out page. The visitor flag is
    // passed as well, but that page is hidden by the source alone: useImportEntry.test.tsx passes on the earlier code, which passed
    // visitor as false, so it does not pin the flag (round 3, L4).
    visitor: me === null,
    sourceOn: readable && source.uid === uid && source.on,
  });
  return { target, visible };
}
