// SPDX-License-Identifier: AGPL-3.0-or-later

// The Lyrics button and panel of an audio file (mu3b). The button is drawn only for the person who may read lyrics; the
// panel asks for the text when it opens, and again for another file. It aborts an ask when it closes or the file changes,
// and drops an answer that arrives afterwards. The text is shown as a text node, its lines kept, never as markup.
import { useEffect, useState } from "react";
import { Alert, Button, Drawer, Empty, Skeleton } from "antd";
import { ScrollText } from "lucide-react";
import IconButton from "../IconButton";
import { ApiError } from "../../lib/api";
import { fileErrorText } from "../../lib/files/fileErrors";
import { useLang } from "../../lib/i18n";
import { useMT } from "../../lib/media/i18n";
import type { LyricsGetter } from "../../lib/media/api";

// Load is what the panel shows: a read on its way, the text, a file with no lyrics, or a failure.
type Load = { state: "loading" } | { state: "ready"; text: string } | { state: "none" } | { state: "failed"; err: unknown };

interface Props {
  // nod is the audio file whose lyrics are read.
  nod: string;
  // get asks for the lyrics; the person was given it only when they may read them.
  get: LyricsGetter;
  // phone draws the panel from the bottom, as the player's phone layouts do; a wider window draws it on the right.
  phone?: boolean;
  // className is the button's own class where it sits: the viewer's bar or the mini bar.
  className?: string;
  popupHost?: () => HTMLElement;
}

export default function Lyrics({ nod, get, phone = false, className = "media-btn", popupHost }: Props) {
  const { t } = useMT();
  const lang = useLang();
  const [open, setOpen] = useState(false);
  const [load, setLoad] = useState<Load>({ state: "loading" });
  const [attempt, setAttempt] = useState(0);

  // Every opening, another file while open, and a Retry asks once. Closing aborts the ask on its way.
  useEffect(() => {
    if (!open) return;
    const ctl = new AbortController();
    let live = true;
    setLoad({ state: "loading" });
    get(nod, ctl.signal).then(
      (text) => {
        if (!live || ctl.signal.aborted) return;
        setLoad({ state: "ready", text });
      },
      (err: unknown) => {
        if (!live || ctl.signal.aborted) return;
        if (err instanceof ApiError && err.status === 404) setLoad({ state: "none" });
        else setLoad({ state: "failed", err });
      },
    );
    return () => {
      live = false;
      ctl.abort();
    };
  }, [open, nod, attempt, get]);

  // Escape closes the panel wherever the focus is, and does not reach the viewer around it (a dialog would close too).
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [open]);

  // A closed panel shows nothing of the last file when it opens again: it starts from the reading state.
  const toggle = () => {
    if (!open) setLoad({ state: "loading" });
    setOpen(!open);
  };

  const body = () => {
    if (load.state === "loading") return <Skeleton active />;
    if (load.state === "none") return <Empty description={t("media.lyrics.empty")} />;
    if (load.state === "failed") {
      return (
        <Alert
          type="error"
          showIcon
          role="alert"
          message={fileErrorText(load.err, lang)}
          action={
            <Button size="small" onClick={() => setAttempt((n) => n + 1)}>
              {t("media.lyrics.retry")}
            </Button>
          }
        />
      );
    }
    return (
      <div dir="auto" style={{ whiteSpace: "pre-wrap" }} data-testid="media-lyrics-text">
        {load.text}
      </div>
    );
  };

  return (
    <>
      <IconButton
        className={`${className} media-lyrics`}
        data-testid="media-lyrics"
        label={t("media.lyrics.title")}
        aria-expanded={open}
        onClick={toggle}
        icon={<ScrollText size={18} aria-hidden="true" />}
        popupHost={popupHost}
      />
      <Drawer
        className="media-lyrics-drawer"
        open={open}
        placement={phone ? "bottom" : "right"}
        width={420}
        height={phone ? "70%" : undefined}
        title={t("media.lyrics.title")}
        maskClosable={false}
        onClose={() => setOpen(false)}
      >
        {body()}
      </Drawer>
    </>
  );
}
