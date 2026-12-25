// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { Film, Music } from "lucide-react";
import { THUMB_SIZE, thumbnailPath, watchThumbnail } from "../../lib/files/thumbnail";
import { displayAlbum, getTags, loadTags, markCover, subscribeTags } from "../../lib/files/tags";
import type { Node } from "../../lib/files/types";
import Icon from "./Icon";
import { folderCovers, folderKeyOf, pickFolderCover, type Listing } from "../../lib/files/folderCover";
import { get } from "../../lib/store";
import { session } from "../../lib/session";
import { inlineLink } from "./Preview";
import { onlineAlbumCover } from "../../lib/files/onlineAlbumCover";

// TagCover is the cover of an audio file, the picture its server thumbnail shows (decision 56). The box has its size from the
// first render, with a plain icon under the picture, so nothing moves when the cover arrives. The image is decorative: the title
// beside it says what the file is. enabled says a cover is asked for: a player asks for its file's cover, and a playlist row asks
// only when the file is known to have one (the listing's has_thumbnail, or a cover seen in this session), so a long list makes
// no covers of its own. Like Thumb, it asks only while its box is in view (200 px around the window): it halts when it leaves
// before a picture is shown, and a picture once shown stays. Without an IntersectionObserver it asks at once.
export default function TagCover({
  nod,
  kind,
  size,
  enabled,
  node,
  folderFallback = false,
  fallbackEnabled = false,
}: {
  nod: string;
  kind: "audio" | "video";
  size: number;
  enabled: boolean;
  fallbackEnabled?: boolean;
  // node, when given, makes the placeholder the file's coloured type icon (decision 72), not the outline note.
  node?: Node;
  // folderFallback asks the containing album folder for its cover after the file's own cover is absent.
  folderFallback?: boolean;
}) {
  // shown is the cover and the node it belongs to. A cover is shown only for its own node, so when nod changes the previous
  // file's picture is not drawn beside the new title, not even for one frame before the effect runs.
  const [shown, setShown] = useState<{ nod: string; src: string } | null>(null);
  const src = shown !== null && shown.nod === nod ? shown.src : null;
  // loaded ends the browser's load of a redirected cover, which holds a request slot until it does (as Thumb does).
  const loaded = useRef<(() => void) | null>(null);
  const [ownState, setOwnState] = useState<{ nod: string; state: "pending" | "yes" | "no" }>({ nod, state: "pending" });
  const [listing, setListing] = useState<{ key: string; value: Listing | null } | null>(null);
  const [folderSrc, setFolderSrc] = useState<{ id: string; src: string; done: (() => void) | null } | null>(null);
  const tags = useTagState(nod);
  const box = useRef<HTMLDivElement>(null);
  const [visible, setVisible] = useState(typeof IntersectionObserver === "undefined");
  useEffect(() => {
    const el = box.current;
    if (!el || typeof IntersectionObserver === "undefined") return;
    const io = new IntersectionObserver(
      (entries) => {
        const last = entries[entries.length - 1];
        if (last) setVisible(last.isIntersecting);
      },
      { rootMargin: "200px" },
    );
    io.observe(el);
    return () => io.disconnect();
  }, []);
  const signedIn = get(session) !== null;
  const folderKey = node ? folderKeyOf(node) : "";
  // active is true while the box is in view, and for as long as a picture is shown: a picture that is on the page is
  // never stopped (its address would be revoked), and only the asking for one is halted.
  const active = visible || src !== null || folderSrc !== null;
  useEffect(() => {
    setShown(null);
    setOwnState({ nod, state: enabled ? "pending" : "no" });
    if (!enabled || !active) return;
    // The thumbnail watch asks until the cover is ready, or until it is known there is none; it stops with the row.
    const stop = watchThumbnail(thumbnailPath(nod, THUMB_SIZE, node?.sha256 ?? ""), {
      image: (s) => {
        loaded.current = null;
        markCover(nod);
        setOwnState({ nod, state: "yes" });
        setShown({ nod, src: s });
      },
      redirect: (s, done) => {
        loaded.current = done;
        markCover(nod);
        setOwnState({ nod, state: "yes" });
        setShown({ nod, src: s });
      },
      none: () => {
        setOwnState({ nod, state: "no" });
        setShown(null);
      },
    });
    return () => {
      stop();
      loaded.current = null;
    };
  }, [nod, enabled, active, node?.sha256]);
  useEffect(() => {
    if (!active || !(folderFallback || fallbackEnabled) || !node || !signedIn || (enabled && (ownState.nod !== nod || ownState.state !== "no"))) return;
    let live = true;
    const tagsReady = folderFallback ? Promise.resolve() : loadTags([nod]);
    void tagsReady.then(() => folderCovers.get(node)).then((value) => {
      if (live) setListing({ key: folderKey, value });
    });
    return () => { live = false; };
  }, [active, folderFallback, fallbackEnabled, node, folderKey, signedIn, enabled, ownState.nod, ownState.state, nod]);
  const folderPick = useMemo(() => {
    if (!listing || listing.key !== folderKey || !listing.value) return null;
    return pickFolderCover(listing.value.items, {
      album: displayAlbum(tags),
      folderName: listing.value.folderName,
      complete: listing.value.complete,
    });
  }, [listing, folderKey, tags]);
  useEffect(() => {
    if (!active || !folderPick || src) return;
    let live = true;
    let stop: () => void = () => undefined;
    if (/\.webp$/i.test(folderPick.name)) {
      void inlineLink(folderPick.id).then((link) => {
        if (live && link) setFolderSrc({ id: folderPick.id, src: link.url, done: null });
      }).catch(() => {
        if (fallbackEnabled) void onlineAlbumCover(nod).then((s) => s && setShown({ nod, src: s }));
      });
    } else {
      stop = watchThumbnail(thumbnailPath(folderPick.id, THUMB_SIZE, folderPick.sha256 ?? ""), {
        image: (s) => { if (live) setFolderSrc({ id: folderPick.id, src: s, done: null }); },
        redirect: (s, done) => { if (live) setFolderSrc({ id: folderPick.id, src: s, done }); },
        none: () => { if (fallbackEnabled) void onlineAlbumCover(nod).then((s) => s && setShown({ nod, src: s })); },
      });
    }
    return () => { live = false; stop(); };
  }, [active, folderPick, nod, src, fallbackEnabled]);
  const folderImage = folderPick && folderSrc?.id === folderPick.id ? folderSrc : null;
  const shownSrc = src ?? folderImage?.src ?? null;
  useEffect(() => {
    if (!active || !fallbackEnabled || !signedIn || src || (enabled && (ownState.nod !== nod || ownState.state !== "no"))) return;
    if ((folderFallback || fallbackEnabled) && node && (!listing || listing.key !== folderKey)) return;
    if (folderPick) return;
    let live = true;
    void onlineAlbumCover(nod).then((s) => {
      if (live && s !== null) setShown({ nod, src: s });
    });
    return () => { live = false; };
  }, [active, fallbackEnabled, signedIn, src, enabled, ownState.nod, ownState.state, nod, folderFallback, node, listing, folderKey, folderPick]);
  const Note = kind === "video" ? Film : Music;
  return (
    <div
      ref={box}
      className="tag-cover"
      data-testid="tag-cover"
      data-kind={kind}
      data-cover={shownSrc ? "yes" : "no"}
      style={{ width: size, height: size, flex: `0 0 ${size}px`, display: "flex", alignItems: "center", justifyContent: "center", overflow: "hidden" }}
    >
      {shownSrc ? (
        <img
          src={shownSrc}
          alt=""
          draggable={false}
          onLoad={() => (src ? loaded.current?.() : folderImage?.done?.())}
          onError={() => {
            setShown(null);
            if (src) loaded.current?.();
            else {
              folderImage?.done?.();
              if (fallbackEnabled) void onlineAlbumCover(nod).then((s) => s && setShown({ nod, src: s }));
            }
          }}
          style={{ width: "100%", height: "100%", objectFit: "cover" }}
        />
      ) : (
        node ? <Icon kind={kind} size={size} node={node} /> : <Note size={Math.round(size / 2)} aria-hidden="true" />
      )}
    </div>
  );
}

// useTagState reads what the tags cache knows of a node, and follows its changes.
export function useTagState(nod: string) {
  return useSyncExternalStore(subscribeTags, () => getTags(nod), () => getTags(nod));
}
