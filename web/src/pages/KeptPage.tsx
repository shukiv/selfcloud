// SPDX-License-Identifier: AGPL-3.0-or-later

// The Offline place (off3b): the copies this person keeps on this device, by name, with the action each one allows.
// The list is the lifecycle's store, so a finished download, an update or a removal shows here at once. Opening the
// place checks the kept nodes once, as the files page does at every start.

import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { App, Button, Table, Tooltip } from "antd";
import type { ColumnsType } from "antd/es/table";
import { Download, ExternalLink, Play, BookOpen, Trash2 } from "lucide-react";
import EmptyState from "../components/EmptyState";
import IconButton from "../components/IconButton";
import { brand } from "../lib/brand";
import { formatBytes, formatDate } from "../lib/files/format";
import { baseType } from "../lib/files/kind";
import { readerPath } from "../lib/files/reader";
import { useLang, useT } from "../lib/i18n";
import { checkAndResume, enqueue, remove, removeAll } from "../lib/offline/download";
import { copies, current, progress } from "../lib/offline/lifecycle";
import type { Copy } from "../lib/offline/store";
import { useStore } from "../lib/store";

const ID = /^[a-z0-9_]+$/;

type State = "ready" | "downloading" | "waiting" | "outOfDate" | "missing";

function stateOf(row: Copy, downloading: string | undefined): State {
  if (row.complete && !row.missing && !row.outOfDate) return "ready";
  if (downloading === row.id) return "downloading";
  if (!row.complete && !row.missing) return "waiting";
  if (row.outOfDate && !row.missing) return "outOfDate";
  return "missing";
}

export default function KeptPage() {
  const { t } = useT();
  const lang = useLang();
  const brandName = useStore(brand).name;
  const list = useStore(copies);
  const line = useStore(progress);
  const { modal } = App.useApp();
  const [space, setSpace] = useState<{ used: string; free: string } | null>(null);
  const [mayClear, setMayClear] = useState(false);
  const [player, setPlayer] = useState<{ id: string; mime: string } | null>(null);
  const media = useRef<HTMLMediaElement | null>(null);
  const rows = useMemo(() => [...list.values()].sort((a, b) => a.name.localeCompare(b.name, lang)), [list, lang]);
  const who = current();

  useEffect(() => {
    document.title = `${t("offline.place.title")} · ${brandName}`;
  }, [t, brandName]);

  // The design is that every open of the place re-checks the kept nodes, once: never on a render.
  useEffect(() => {
    const person = current();
    if (person && navigator.onLine) void checkAndResume(person).catch(() => undefined);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // The space the device reports, and whether the browser promises to keep the files.
  useEffect(() => {
    let live = true;
    const storage = navigator.storage;
    void (async () => {
      try {
        const estimate = await storage?.estimate?.();
        const usage = estimate?.usage;
        const quota = estimate?.quota;
        if (live && typeof usage === "number" && typeof quota === "number" && Number.isFinite(usage) && Number.isFinite(quota)) {
          setSpace({ used: formatBytes(usage, lang), free: formatBytes(Math.max(0, quota - usage), lang) });
        }
      } catch { /* The line stays off. */ }
      try {
        if (live && typeof storage?.persisted === "function") {
          const persisted = await storage.persisted();
          if (live && persisted === false) setMayClear(true);
        }
      } catch { /* No note when the browser does not answer. */ }
    })();
    return () => { live = false; };
  }, [lang]);

  // A new Play replaces the last: one player under the table, as the offline page has one. The controls start it too
  // when the browser refuses a start without a press.
  useEffect(() => {
    if (!player) return;
    const element = media.current;
    if (!element) return;
    try {
      const started = element.play();
      if (started && typeof started.catch === "function") started.catch(() => undefined);
    } catch { /* The controls can start it. */ }
  }, [player]);

  const stateText = (state: State) => {
    if (state === "ready") return t("offline.state.ready");
    if (state === "downloading") return `${line?.percent ?? 0}%`;
    if (state === "waiting") return t("offline.state.waiting");
    if (state === "outOfDate") return t("offline.state.outOfDate");
    return t("offline.missing");
  };

  const actionsFor = (row: Copy, state: State): ReactNode => {
    const acts: ReactNode[] = [];
    const mime = baseType(row.mime);
    if (state === "ready" && ID.test(row.id)) {
      if (mime.startsWith("audio/") || mime.startsWith("video/")) {
        acts.push(
          <IconButton key="play" label={t("offline.play")} icon={<Play size={18} aria-hidden="true" focusable="false" />}
            onClick={() => setPlayer({ id: row.id, mime })} />,
        );
      } else if (mime === "application/pdf") {
        acts.push(
          <Tooltip key="open" title={t("offline.open")}>
            <Button type="text" shape="circle" aria-label={t("offline.open")} href={`/offline/${row.id}`} target="_blank"
              rel="noopener noreferrer" icon={<ExternalLink size={18} aria-hidden="true" focusable="false" />} />
          </Tooltip>,
        );
      } else if (mime === "application/epub+zip") {
        acts.push(
          <Tooltip key="open" title={t("offline.open")}>
            <Button type="text" shape="circle" aria-label={t("offline.open")} href={readerPath(row.id, null)}
              icon={<BookOpen size={18} aria-hidden="true" focusable="false" />} />
          </Tooltip>,
        );
      }
    }
    if (state === "missing") {
      acts.push(
        <IconButton key="again" label={t("offline.again")} disabled={!who}
          icon={<Download size={18} aria-hidden="true" focusable="false" />}
          onClick={() => { if (who) void enqueue(who, row, row).catch(() => undefined); }} />,
      );
    }
    acts.push(
      <IconButton key="remove" label={t("offline.remove")} danger
        icon={<Trash2 size={18} aria-hidden="true" focusable="false" />}
        onClick={() => void remove(row.id).catch(() => undefined)} />,
    );
    return <span style={{ display: "inline-flex", gap: 4 }}>{acts}</span>;
  };

  const columns: ColumnsType<Copy> = [
    { key: "name", title: t("files.col.name"), render: (row) => <span dir="auto">{row.name}</span> },
    { key: "size", title: t("files.col.size"), render: (row) => formatBytes(row.size, lang) },
    { key: "kept", title: t("offline.place.kept"), render: (row) => <time dateTime={new Date(row.keptAt).toISOString()}>{formatDate(new Date(row.keptAt).toISOString(), lang)}</time> },
    { key: "state", title: t("offline.place.state"), render: (row) => stateText(stateOf(row, line?.id)) },
    { key: "actions", title: "", align: "end", render: (row) => actionsFor(row, stateOf(row, line?.id)) },
  ];

  const askRemoveAll = () => {
    modal.confirm({
      title: t("offline.place.removeAllConfirm", { count: rows.length }),
      okText: t("offline.place.removeAll"),
      cancelText: t("common.cancel"),
      maskClosable: false,
      okButtonProps: { danger: true },
      onOk: () => removeAll(),
    });
  };

  return (
    <div>
      <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", justifyContent: "space-between", gap: "8px 12px", marginBlockEnd: 16 }}>
        <h1 style={{ margin: 0, fontSize: 20, fontWeight: 600 }}>{t("offline.place.title")}</h1>
        {rows.length > 0 && <Button danger onClick={askRemoveAll}>{t("offline.place.removeAll")}</Button>}
      </div>
      {space && <p style={{ margin: "0 0 8px" }}>{t("offline.place.space", space)}</p>}
      {mayClear && <p style={{ margin: "0 0 16px" }}>{t("offline.place.mayClear")}</p>}
      <div role="region" aria-label={t("offline.place.title")}>
        <Table<Copy>
          rowKey="id"
          pagination={false}
          columns={columns}
          dataSource={rows}
          locale={{
            emptyText: (
              <EmptyState role="status" size="table" testId="kept-empty"
                text={t("offline.place.empty.title")} description={t("offline.place.empty.description")} />
            ),
          }}
        />
      </div>
      {player && (
        <div style={{ marginBlockStart: 16 }}>
          {player.mime.startsWith("video/") ? (
            <video controls autoPlay src={`/offline/${player.id}`} ref={(el) => { media.current = el; }} style={{ maxWidth: "100%" }} />
          ) : (
            <audio controls autoPlay src={`/offline/${player.id}`} ref={(el) => { media.current = el; }} />
          )}
        </div>
      )}
    </div>
  );
}
