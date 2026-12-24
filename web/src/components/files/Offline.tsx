// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useState } from "react";
import { App, Progress } from "antd";
import { CircleArrowDown, CircleCheck, RefreshCw } from "lucide-react";
import { ApiError } from "../../lib/apiError";
import { useLang, useT } from "../../lib/i18n";
import { prepareReader } from "../../lib/offline/readerFrame";
import { loadMedia } from "../../lib/media/i18n";
import { available, copies, current, progress } from "../../lib/offline/lifecycle";
import { enqueue, remove, SpaceError } from "../../lib/offline/download";
import { playable, supportedFile } from "../../lib/offline/types";
import { formatBytes } from "../../lib/files/format";
import { baseType } from "../../lib/files/kind";
import { downloadAllowed } from "../../lib/files/roles";
import type { Node } from "../../lib/files/types";
import { useStore } from "../../lib/store";
import IconButton from "../IconButton";

const consent = "selfcloud.offline.consent";
function confirmed() {
  try { return localStorage.getItem(consent) === "yes"; } catch { return false; }
}

export function useOfflineActions() {
  const { t } = useT();
  const lang = useLang();
  const { modal, message } = App.useApp();
  const on = useStore(available);
  const files = useStore(copies);
  const busy = useStore(progress);
  const [online, setOnline] = useState(navigator.onLine);
  useEffect(() => {
    const update = () => setOnline(navigator.onLine);
    window.addEventListener("online", update);
    window.addEventListener("offline", update);
    return () => {
      window.removeEventListener("online", update);
      window.removeEventListener("offline", update);
    };
  }, []);

  return (node: Node | null) => {
    const who = current();
    if (!on || !who || node?.kind !== "file" || !downloadAllowed(node) || !node.etag || !supportedFile(node.mime_type)) return [];
    // A share link's visitor and another account's grant get the node without its folder (the API's outsider view).
    // The check route answers neither, so such a copy would be deleted at the next check.
    if (!node.folder_id) return [];
    const mime = baseType(node.mime_type);
    const row = files.get(node.id);
    // Interim: Firefox is found by user agent until a feature probe replaces this check.
    const disabled = /Firefox|FxiOS/i.test(navigator.userAgent) ? t("offline.browser") : !playable(mime) ? t("offline.decoder") : "";
    const failure = (err: unknown) => {
      if (current() !== who) return;
      void message.error(err instanceof SpaceError
        ? t("offline.space", { size: formatBytes(err.size, lang), free: formatBytes(err.free, lang) })
        : err instanceof ApiError && err.code === "download_restricted" ? t("files.err.downloadRestricted")
          : t("error.generic"));
    };
    const drop = {
      key: "removeOffline", label: t("offline.remove"), icon: <CircleCheck size={16} />, disabled: false,
      run: () => void remove(node.id).catch(failure),
    };
    if (busy?.id === node.id) return [];
    const changed = row?.complete && (row.outOfDate || node.etag !== row.etag);
    if (row?.complete && (!changed || !online)) return [drop];
    const keep = () => {
      if (current() !== who || disabled) return;
      void enqueue(who, { id: node.id, name: node.name, etag: node.etag!, mime, size: node.size }, row?.missing ? undefined : row).catch(failure);
    };
    const run = () => {
      if (confirmed()) return keep();
      modal.confirm({
        title: t("offline.keep"), content: t("offline.prompt"), maskClosable: false,
        okText: t("offline.keep"), cancelText: t("common.cancel"),
        onOk: () => {
          if (current() !== who) return;
          try { localStorage.setItem(consent, "yes"); } catch { /* Ask again if storage is blocked. */ }
          void navigator.storage?.persist?.().catch(() => false);
          keep();
        },
      });
    };
    const label = disabled ? t("offline.keep") + " — " + disabled
      : changed ? t("offline.update") : row?.missing ? t("offline.missing") + " — " + t("offline.again")
        : row ? t("offline.resume") : t("offline.keep");
    const save = { key: "offline", label, disabled: !!disabled, icon: changed ? <RefreshCw size={16} /> : <CircleArrowDown size={16} />, run };
    return row ? [save, drop] : [save];
  };
}

export function OfflineButton({ node }: { node: Node }) {
  const [action] = useOfflineActions()(node);
  if (!action) return null;
  return <IconButton label={action.label} icon={action.icon} disabled={action.disabled} onClick={action.run} />;
}

export function OfflineProgress() {
  const line = useStore(progress);
  const files = useStore(copies);
  const lang = useLang();
  // The first play after disconnecting must not need a lazy script or language download.
  useEffect(() => {
    const rows = [...files.values()];
    if (rows.some(file => /^(audio|video)\//.test(file.mime))) {
      void Promise.all([import("./MediaDock"), loadMedia(lang)]).catch(() => undefined);
    }
    if (rows.some(file => file.mime === "application/epub+zip" && !file.missing)) {
      prepareReader();
      void import("../../pages/ReaderPage").catch(() => undefined);
    }
  }, [files, lang]);
  if (!line) return null;
  return <div role="status"><bdi>{line.name}</bdi><Progress percent={line.percent} /></div>;
}
