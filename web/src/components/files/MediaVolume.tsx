// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useState } from "react";
import { ConfigProvider, Slider } from "antd";
import { Volume2, VolumeX } from "lucide-react";
import IconButton from "../IconButton";
import { useT } from "../../lib/i18n";
import { VOLUME_STEP } from "../../lib/files/mediaKeys";
import type { Playback } from "../../lib/files/media";

// MediaVolume is the mute button and its slider, shared by the viewer's bar and the mini player (slice pb1). It reads the
// element's volume and mute from the element itself, so both places show the same state and change the same element. A
// muted element keeps its volume: the slider shows 0 while it is muted, and moving it to a value unmutes.
export default function MediaVolume({
  media,
  className = "media-volume",
  buttonClass = "media-btn",
  popupHost,
}: {
  media: Playback | null;
  className?: string;
  buttonClass?: string;
  popupHost?: () => HTMLElement;
}) {
  const { t } = useT();
  const [state, setState] = useState({ volume: 1, muted: false });
  useEffect(() => {
    if (!media) return;
    const sync = () => setState({ volume: media.volume, muted: media.muted });
    const events = ["volumechange", "loadedmetadata", "emptied"];
    for (const e of events) media.addEventListener(e, sync);
    sync();
    return () => {
      for (const e of events) media.removeEventListener(e, sync);
    };
  }, [media]);
  const muted = state.muted || state.volume === 0;
  return (
    <ConfigProvider direction="ltr">
      <div className={className}>
        <IconButton
          className={buttonClass}
          popupHost={popupHost}
          label={muted ? t("files.media.unmute") : t("files.media.mute")}
          onClick={() => {
            if (media) media.muted = !media.muted;
          }}
          disabled={!media}
          icon={muted ? <VolumeX size={18} aria-hidden="true" /> : <Volume2 size={18} aria-hidden="true" />}
        />
        <Slider
          className="media-volume-slider"
          min={0}
          max={1}
          step={VOLUME_STEP}
          value={muted ? 0 : state.volume}
          disabled={!media}
          tooltip={{ open: false }}
          ariaLabelForHandle={t("files.media.volume")}
          ariaValueTextFormatterForHandle={(v: number) => `${Math.round(v * 100)}%`}
          onChange={(v) => {
            if (!media) return;
            media.volume = v;
            media.muted = v === 0;
          }}
        />
      </div>
    </ConfigProvider>
  );
}
