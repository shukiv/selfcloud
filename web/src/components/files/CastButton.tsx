// SPDX-License-Identifier: AGPL-3.0-or-later

import { useLayoutEffect, useRef, useState } from "react";
import { CastPlayback, castMessage, chromecastEnabled, supportsCast, type CastSource } from "../../lib/files/chromecast";
import { useStore } from "../../lib/store";
import { useT } from "../../lib/i18n";

interface Props {
  source: CastSource;
  local: HTMLMediaElement;
  onPlayback: (remote: CastPlayback | null) => void;
}

async function mediaRequest(source: CastSource, duration: number) {
  const seconds = Number.isFinite(duration) ? Math.max(0, Math.ceil(duration)) : 0;
  const link = async (id: string) => {
    const url = new URL((await source.mint(id, seconds)).url, location.href);
    if (url.protocol !== "https:" && url.protocol !== "http:") throw new Error("Invalid media link");
    return url.href;
  };
  const url = await link(source.id);
  const tracks = [];
  for (const track of source.subtitles ?? []) {
    try {
      tracks.push({ title: track.title, url: await link(track.id) });
    } catch {
      // A subtitle may have disappeared since the video opened.
    }
  }
  return { type: "media", url, title: source.title, contentType: source.contentType, tracks };
}

export default function CastButton(props: Props) {
  const enabled = useStore(chromecastEnabled);
  const { source } = props;
  return enabled && supportsCast(source.contentType, source.title) ? <Sender {...props} /> : null;
}

function Sender({ source, local, onPlayback }: Props) {
  const { t } = useT();
  const frame = useRef<HTMLIFrameElement>(null);
  const [removed, setRemoved] = useState(false);
  const [device, setDevice] = useState("");
  const [casting, setCasting] = useState(false);
  // Bootstrap only the fresh document. Its name holds a rejoin ID until the sender reads and clears it.
  const [rejoin] = useState(source.session.current);
  const play = t("files.media.playOnTv");
  const stop = t("files.media.stopCasting");
  const [src] = useState(() => "/cast/frame.html#" + new URLSearchParams({ play, stop }));
  const latest = useRef({ source, local, onPlayback });
  latest.current = { source, local, onPlayback };
  // The frame's load count and its session belong to the iframe, not to one run of the effect, so a re-render or a swapped
  // media element never starts the count again (decision 283).
  const loads = useRef(0);
  const torn = useRef(false);
  const active = useRef<CastPlayback | null>(null);

  useLayoutEffect(() => {
    const node = frame.current;
    if (!node) return;
    const open = () => !torn.current && loads.current === 1;
    const post = (message: unknown) => {
      if (open()) node.contentWindow?.postMessage(message, "*");
    };

    function disconnect() {
      const { source, local, onPlayback } = latest.current;
      source.session.current = "";
      const remote = active.current;
      active.current = null;
      if (remote) {
        local.currentTime = remote.currentTime;
        onPlayback(null);
        setCasting(false);
      }
      setDevice("");
    }
    function loaded() {
      // The WindowProxy survives navigation, so any later document is not ours: drop it and say nothing more to it.
      if (++loads.current === 1) return;
      torn.current = true;
      disconnect();
      setRemoved(true);
    }
    function receive(event: MessageEvent<unknown>) {
      if (!open()) return;
      const data = castMessage(event, node!, latest.current.local.duration);
      if (!data) return;
      if (data.type === "state") {
        if (data.castState === "CONNECTED") setDevice(data.device || "Chromecast");
        // A fresh frame reports NOT_CONNECTED before its rejoin lands, so only a session that was playing here ends here.
        else if (active.current) disconnect();
      } else if (data.type === "media-status") {
        active.current?.status(data);
      } else if (!active.current) {
        const { source, local, onPlayback } = latest.current;
        source.session.current = data.id;
        const remote: CastPlayback = new CastPlayback(local, message => {
          if (active.current === remote) post(message);
        });
        active.current = remote;
        // The cast link is made only now that the frame reports a session.
        void mediaRequest(source, local.duration).then(request => {
          if (active.current !== remote) return;
          local.pause();
          post(request);
          if (local.currentTime > 0) remote.currentTime = local.currentTime;
          onPlayback(remote);
          setCasting(true);
        }, () => {
          if (active.current !== remote) return;
          post({ type: "stop" });
          disconnect();
        });
      }
    }
    node.addEventListener("load", loaded);
    window.addEventListener("message", receive);
    return () => {
      node.removeEventListener("load", loaded);
      window.removeEventListener("message", receive);
      // The session id stays for the next file's frame to rejoin; only this player lets go of the session.
      const remote = active.current;
      active.current = null;
      if (remote) latest.current.onPlayback(null);
    };
  }, []);

  if (removed) return null;
  return (
    <>
      {casting && <span className="media-cast-status" role="status" dir="auto">{t("files.media.playingOn", { device: device || "Chromecast" })}</span>}
      <iframe ref={frame} title={casting ? stop : play} name={rejoin} className="media-cast" src={src}
        sandbox="allow-scripts allow-presentation" referrerPolicy="no-referrer" />
    </>
  );
}
