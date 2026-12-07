// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useRef, useState } from "react";
import { App, Button } from "antd";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { Pause, Play, X } from "lucide-react";
import IconButton from "../IconButton";
import { ApiError } from "../../lib/apiError";
import { useLang } from "../../lib/i18n";
import { useIT, type ImportsT } from "../../lib/imports/i18n";
import ImportsLoadFailed from "./ImportsLoadFailed";
import { fileErrorText } from "../../lib/files/fileErrors";
import { formatBytes } from "../../lib/files/format";
import { statOrNull } from "../../lib/files/api";
import {
  cancelImport,
  getImport,
  listImportItems,
  pauseImport,
  resumeImport,
  type ImportItemRow,
  type ImportRow,
} from "../../lib/imports/api";
import { importPollInterval, importStateKey, pauseReasonKey } from "../../lib/imports/entry";

// ImportProgress is one import's page (decision 92): its state and counts, the bytes, the controls its state allows,
// and at the end the report and the folder it wrote. The state is read again every 2 seconds while it can still change, and not
// while it is paused or has ended. The state changes are announced politely, once each, not on every read.
// The page draws once its texts (the imports catalogue) are loaded, so its body takes the translator.
export default function ImportProgress({ imp }: { imp: string }) {
  const it = useIT();
  if (!it.ready) return it.failed ? <ImportsLoadFailed onRetry={it.retry} /> : null;
  return <ImportProgressBody imp={imp} t={it.t} />;
}

function ImportProgressBody({ imp, t }: { imp: string; t: ImportsT["t"] }) {
  const lang = useLang();
  const qc = useQueryClient();
  const { modal, message } = App.useApp();
  const key = ["imports", "one", imp];

  const read = useQuery({
    queryKey: key,
    queryFn: () => getImport(imp),
    refetchInterval: (q) => importPollInterval(q.state.data?.state ?? "queued"),
  });
  const im: ImportRow | undefined = read.data;
  const ended = im !== undefined && im.state !== "queued" && im.state !== "running" && im.state !== "paused";

  const items = useInfiniteQuery({
    queryKey: ["imports", "items", imp],
    queryFn: ({ pageParam }) => listImportItems(imp, pageParam),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (last) => last.next ?? undefined,
    enabled: ended,
  });
  const skipped: ImportItemRow[] = (items.data?.pages.flatMap((p) => p.items) ?? []).filter((it) => it.state === "skipped");

  // The folder the import wrote: the root of the folder, or the directory it wrote into (its parent is a directory, the root
  // included, so the root is told from a directory by its own record).
  const parent = useQuery({
    queryKey: ["imports", "parent", im?.parent],
    queryFn: () => statOrNull(im?.parent ?? ""),
    enabled: ended && im?.state === "done" && !!im.parent,
  });
  // The IDs of the server go into the address encoded, so no character of one can change the path.
  const openHref = im
    ? parent.data && parent.data.parent_id !== null
      ? `/files/${encodeURIComponent(im.folder)}/${encodeURIComponent(im.parent ?? "")}`
      : `/files/${encodeURIComponent(im.folder)}`
    : "/files";

  // The state change is announced once: the region is set when the state moves, and not on each read of the same state.
  const [announce, setAnnounce] = useState("");
  const last = useRef<string | null>(null);
  useEffect(() => {
    if (!im) return;
    if (last.current !== null && last.current !== im.state) setAnnounce(t(importStateKey(im.state)));
    last.current = im.state;
  }, [im, t]);

  // blocked is the import that keeps this one paused: the server refuses a resume while another import of the source is
  // queued or running, and names it. The page links to it, so the person can wait for it or cancel it (decision 92).
  const [blocked, setBlocked] = useState<{ id: string; state: string } | null>(null);
  // trashed is the resume refused because the import's target folder is in the trash: the import stays paused, and the
  // page says to restore the folder first. A later action clears it.
  const [trashed, setTrashed] = useState(false);
  const act = useMutation({
    mutationFn: (action: "pause" | "resume" | "cancel") =>
      action === "pause" ? pauseImport(imp) : action === "resume" ? resumeImport(imp) : cancelImport(imp),
    onSuccess: async (next) => {
      // A read that was on its way answers the state before the action, so it is cancelled before the new state is written.
      await qc.cancelQueries({ queryKey: key });
      qc.setQueryData(key, next);
      setBlocked(null);
      setTrashed(false);
    },
    onError: (err: unknown) => {
      const e = err instanceof ApiError ? err : new ApiError(0, "internal", {}, 0);
      if (e.status === 409 && e.details.reason === "target_in_trash") {
        setBlocked(null);
        setTrashed(true);
        return;
      }
      if (e.status === 409 && e.details.reason === "too_many_imports" && typeof e.details.import === "string") {
        setTrashed(false);
        setBlocked({ id: e.details.import, state: typeof e.details.state === "string" ? e.details.state : "running" });
        return;
      }
      void message.error(fileErrorText(e, lang));
    },
  });

  function cancel() {
    modal.confirm({
      title: t("imports.cancel.ask"),
      okText: t("imports.cancel.yes"),
      cancelText: t("imports.cancel.keep"),
      okButtonProps: { danger: true },
      onOk: () => act.mutateAsync("cancel"),
    });
  }

  if (read.isError) return <p role="alert" style={{ padding: 16 }}>{t("imports.progress.failed")}</p>;
  if (!im) return <p style={{ padding: 16 }}>{t("imports.progress.loading")}</p>;

  const live = im.state === "queued" || im.state === "running";
  const running = live || im.state === "paused";
  return (
    <section style={{ padding: 16, maxWidth: 760, margin: "0 auto", minWidth: 0, display: "grid", gap: 12 }}>
      <h1 style={{ fontSize: 20, margin: 0 }}>{t("imports.title")}</h1>
      <div style={{ display: "flex", flexWrap: "wrap", gap: 8, alignItems: "center" }}>
        <p data-testid="import-state" style={{ margin: 0, fontWeight: 600 }}>{t(importStateKey(im.state))}</p>
        {running && (
          <span style={{ display: "inline-flex", gap: 8 }}>
            {/* The controls are off while a request is pending, so a second press cannot send a second action. */}
            {live && (
              <IconButton label={t("imports.pause")} disabled={act.isPending} onClick={() => act.mutate("pause")} icon={<Pause size={18} aria-hidden="true" focusable="false" />} />
            )}
            {im.state === "paused" && (
              <IconButton label={t("imports.resume")} disabled={act.isPending} onClick={() => act.mutate("resume")} icon={<Play size={18} aria-hidden="true" focusable="false" />} />
            )}
            <IconButton label={t("imports.cancelAction")} disabled={act.isPending} onClick={cancel} icon={<X size={18} aria-hidden="true" focusable="false" />} />
          </span>
        )}
      </div>
      <div aria-live="polite" style={{ position: "absolute", width: 1, height: 1, overflow: "hidden", clip: "rect(0 0 0 0)" }}>
        {announce}
      </div>
      {blocked && (
        <p role="alert" style={{ margin: 0 }}>
          {t("imports.block.text", { state: t(importStateKey(blocked.state)) })}{" "}
          <Link to={`/imports/${encodeURIComponent(blocked.id)}`}>{t("imports.block.open", { id: blocked.id })}</Link>
        </p>
      )}
      {trashed && (
        <p role="alert" style={{ margin: 0 }}>
          {t("imports.resume.trashed")}
        </p>
      )}
      {im.state === "paused" && <p style={{ margin: 0 }}>{t(pauseReasonKey(im.pause_reason ?? ""))}</p>}
      {im.state === "failed" && <p role="alert" style={{ margin: 0 }}>{fileErrorText(new ApiError(0, im.error_code ?? "internal", {}, 0), lang)}</p>}
      <p style={{ margin: 0 }}>{t("imports.count.files", { done: im.files, total: im.entries })}</p>
      <p style={{ margin: 0 }}>{t("imports.count.skipped", { n: im.skipped })}</p>
      <progress
        aria-label={t("imports.progress.label")}
        max={Math.max(1, im.declared_bytes)}
        value={im.bytes}
        style={{ width: "100%" }}
      />
      <p style={{ margin: 0, fontVariantNumeric: "tabular-nums" }}>
        {formatBytes(im.bytes, lang)} / {formatBytes(im.declared_bytes, lang)}
      </p>
      {ended && (
        <section aria-label={t("imports.report.title")} style={{ display: "grid", gap: 8 }}>
          <h2 style={{ fontSize: 16, margin: "8px 0 0" }}>{t("imports.report.title")}</h2>
          {im.state === "done" && !parent.isPending && (
            // The link waits for the directory's read, so it never points at the root for a directory of the folder.
            <Link to={openHref} style={{ justifySelf: "start" }}>
              {t("imports.open.folder")}
            </Link>
          )}
          {skipped.length === 0 && <p style={{ margin: 0 }}>{t("imports.report.none")}</p>}
          {skipped.length > 0 && (
            <ul style={{ listStyle: "none", margin: 0, padding: 0, display: "grid", gap: 6 }}>
              {skipped.map((it) => (
                <li key={it.seq} style={{ display: "flex", flexWrap: "wrap", gap: 8 }}>
                  <bdi style={{ overflowWrap: "anywhere" }}>{it.name}</bdi>
                  <span>{t("imports.report.skipped")}</span>
                </li>
              ))}
            </ul>
          )}
          {items.hasNextPage && (
            <Button style={{ justifySelf: "start" }} loading={items.isFetchingNextPage} onClick={() => void items.fetchNextPage()}>
              {t("imports.report.more")}
            </Button>
          )}
        </section>
      )}
    </section>
  );
}
