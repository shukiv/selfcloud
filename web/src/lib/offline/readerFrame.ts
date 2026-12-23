// SPDX-License-Identifier: AGPL-3.0-or-later

import { get } from "../store";
import { currentReaderFrameURL, readerOrigin, safeReaderOrigin } from "../files/reader";
import { copies } from "./lifecycle";

// The sandbox's HTML is no-cache and may live on another origin. Leave an empty reader open
// while books are kept. Moving an iframe reloads it, so fit it to the reader's slot in place.
let standby: HTMLIFrameElement | undefined;
let ready = false;

function release() {
  standby?.remove();
  standby = undefined;
  ready = false;
}

export function prepareReader() {
  const origin = safeReaderOrigin(get(readerOrigin));
  if (!origin || standby || !navigator.onLine) return;
  const frame = document.createElement("iframe");
  frame.sandbox.add("allow-scripts", "allow-same-origin");
  frame.referrerPolicy = "no-referrer";
  frame.hidden = true;
  frame.src = currentReaderFrameURL(origin);
  standby = frame;
  const loaded = (event: MessageEvent) => {
    if (event.origin === origin && event.source === frame.contentWindow && event.data?.type === "ready") {
      ready = true;
      window.removeEventListener("message", loaded);
    }
  };
  window.addEventListener("message", loaded);
  document.body.append(frame);
  // These are the reader's immutable, lazily imported EPUB modules. They use the browser's
  // normal HTTP cache. The page's policy only permits reads on this origin.
  if (origin === location.origin) {
    for (const name of ["vendor/zip", "epub", "paginator", "section-chunks", "fixed-layout"]) {
      void fetch("/reader/foliate-c5685743/" + name + ".js", { cache: "force-cache" }).catch(() => undefined);
    }
  }
  const unsubscribe = copies.subscribe(files => {
    if ([...files.values()].some(row => row.mime === "application/epub+zip" && !row.missing)) return;
    window.removeEventListener("message", loaded);
    release();
    unsubscribe();
  });
}

export function preparedReader(origin: string | null) {
  return ready && origin !== null && standby?.src === currentReaderFrameURL(origin) ? standby : undefined;
}

export function showReader(frame: HTMLIFrameElement, slot: HTMLElement, title: string) {
  const fit = () => {
    const box = slot.getBoundingClientRect();
    Object.assign(frame.style, { position: "fixed", insetInlineStart: "0", top: box.y + "px",
      width: box.width + "px", height: box.height + "px", border: "0" });
  };
  frame.title = title;
  frame.className = "reader-frame";
  fit();
  frame.hidden = false;
  const observer = new ResizeObserver(fit);
  observer.observe(slot);
  return () => {
    observer.disconnect();
    frame.hidden = true;
    frame.className = "";
  };
}
