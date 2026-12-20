// SPDX-License-Identifier: AGPL-3.0-or-later

// The SDK and the activating click live together in this opaque document.
(() => {
  "use strict";
  if (window.parent === window) return;

  const button = document.querySelector("button");
  const labels = new URLSearchParams(location.hash.slice(1));
  const rejoin = window.name;
  window.name = "";
  const send = message => window.parent.postMessage(message, "*");
  const keys = (data, names) => data && typeof data === "object" && !Array.isArray(data)
    && Object.keys(data).length === names.length && names.every(name => Object.hasOwn(data, name));
  const link = url => typeof url === "string" && /^https?:\/\//.test(url);
  const track = item => keys(item, ["url", "title"]) && link(item.url) && typeof item.title === "string";

  let session = null;
  let media = null;
  let loading = false;
  let pendingSeek;
  const ignore = () => {};

  function status() {
    if (!media) return;
    const ended = media.idleReason === "FINISHED";
    send({ type: "media-status", time: media.getEstimatedTime(), paused: ended || media.playerState === "PAUSED", ended });
  }

  function seek(value) {
    if (loading) {
      pendingSeek = value;
    } else if (media) {
      const request = new chrome.cast.media.SeekRequest();
      request.currentTime = value;
      media.seek(request, ignore, ignore);
    }
  }

  async function load(current, data) {
    const sdk = chrome.cast.media;
    const info = new sdk.MediaInfo(data.url, data.contentType);
    info.metadata = new sdk.GenericMediaMetadata();
    info.metadata.title = data.title;
    info.tracks = data.tracks.map(({ url, title }, index) => {
      const text = new sdk.Track(index + 1, sdk.TrackType.TEXT);
      text.trackContentId = url;
      text.trackContentType = "text/vtt";
      text.subtype = sdk.TextTrackType.SUBTITLES;
      text.name = title;
      return text;
    });
    const request = new sdk.LoadRequest(info);
    if (info.tracks.length) request.activeTrackIds = [1];
    loading = true;
    try {
      await current.loadMedia(request);
      if (session !== current) return;
      loading = false;
      media = current.getMediaSession();
      if (pendingSeek !== undefined) seek(pendingSeek);
      pendingSeek = undefined;
      status();
    } catch {
      if (session === current) current.endSession(true);
    }
  }

  window.addEventListener("message", event => {
    if (event.source !== window.parent || !session) return;
    const data = event.data;
    if (keys(data, ["type", "url", "contentType", "title", "tracks"]) && data.type === "media"
      && link(data.url) && typeof data.contentType === "string" && typeof data.title === "string"
      && Array.isArray(data.tracks) && data.tracks.every(track) && !loading) {
      void load(session, data);
    } else if (keys(data, ["type", "value"]) && Number.isFinite(data.value) && data.value >= 0) {
      if (data.type === "seek") seek(data.value);
      if (data.type === "volume" && data.value <= 1) session.setVolume(data.value).catch(ignore);
    } else if (keys(data, ["type"])) {
      if (data.type === "stop") session.endSession(true);
      if (data.type === "play") media?.play(null, ignore, ignore);
      if (data.type === "pause") media?.pause(null, ignore, ignore);
    }
  });

  window.__onGCastApiAvailable = available => {
    const framework = window.cast?.framework;
    if (!available || !framework) return;
    const context = framework.CastContext.getInstance();
    context.setOptions({ receiverApplicationId: "CC1AD845", autoJoinPolicy: chrome.cast.AutoJoinPolicy.PAGE_SCOPED });
    function update() {
      const castState = context.getCastState();
      const next = castState === "CONNECTED" ? context.getCurrentSession() : null;
      const label = labels.get(next ? "stop" : "play") || "Chromecast";
      button.title = label;
      button.setAttribute("aria-label", label);
      button.setAttribute("aria-pressed", String(!!next));
      button.disabled = castState === "CONNECTING";
      send(next ? { type: "state", castState, device: next.getCastDevice().friendlyName } : { type: "state", castState });
      if (session === next) return;
      session = next;
      loading = false;
      pendingSeek = undefined;
      media = null;
      if (session) send({ type: "session", id: session.getSessionId() });
    }
    context.addEventListener(framework.CastContextEventType.CAST_STATE_CHANGED, update);
    context.addEventListener(framework.CastContextEventType.SESSION_STATE_CHANGED, update);
    button.addEventListener("click", () => {
      if (session) session.endSession(true);
      else context.requestSession().catch(ignore);
    });
    update();
    setInterval(status, 500);
    if (rejoin) chrome.cast.requestSessionById(rejoin);
  };

  // The loader requests cast_framework.js and the browser-version-specific sender.
  window.addEventListener("load", () => {
    const loader = document.createElement("script");
    loader.src = "https://www.gstatic.com/cv/js/sender/v1/cast_sender.js?loadCastFramework=1";
    document.head.append(loader);
  }, { once: true });
})();
