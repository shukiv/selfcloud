// SPDX-License-Identifier: AGPL-3.0-or-later

import { useRef, useState } from "react";
import { App, Button, Modal, Select } from "antd";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { FileArchive } from "lucide-react";
import { useLang } from "../../lib/i18n";
import { useIT, type ImportsT } from "../../lib/imports/i18n";
import ImportsLoadFailed from "./ImportsLoadFailed";
import { myFolders, statOrNull } from "../../lib/files/api";
import { fileErrorText } from "../../lib/files/fileErrors";
import { manager } from "../../lib/files/uploads";
import { importSources, type OnConflict } from "../../lib/imports/api";
import { importErrorKey, type ImportTarget } from "../../lib/imports/entry";

// ACCEPT is what the file choice offers. The name is checked too, since a picker may let any file through.
const ACCEPT = ".zip,.tar,.tar.gz,.tgz";
const ARCHIVE_NAME = /\.(zip|tar|tar\.gz|tgz)$/i;

// MARK stands where a name goes in a sentence. The text is split at it, so the name can sit in its own bdi element, and the
// words around it keep the order of the language.
const MARK = "";
function around(sentence: string): [string, string] {
  const [before = "", after = ""] = sentence.split(MARK);
  return [before, after];
}

// ImportDialog imports an archive into the place it was opened for (decision 92). The target is the one the address
// named when Import was chosen (decision 92), passed in: the dialog reads no stored place. The archive goes through the upload tray, so a
// refusal of the archive is the dialog's own text, and a started import is a tray row that links to its progress page.
// The dialog draws once its texts (the imports catalogue) are loaded, so its body takes the translator.
export default function ImportDialog({ target, onClose }: { target: ImportTarget; onClose: () => void }) {
  const it = useIT();
  if (!it.ready) return it.failed ? <ImportsLoadFailed onRetry={it.retry} /> : null;
  return <ImportDialogBody target={target} onClose={onClose} t={it.t} />;
}

function ImportDialogBody({ target, onClose, t }: { target: ImportTarget; onClose: () => void; t: ImportsT["t"] }) {
  const lang = useLang();
  const { message } = App.useApp();
  const into = around(t("imports.into", { place: MARK }));
  const chosen = around(t("imports.file.chosen", { name: MARK }));
  const inputRef = useRef<HTMLInputElement | null>(null);
  const [file, setFile] = useState<File | null>(null);
  const [kindError, setKindError] = useState<string | null>(null);
  const [onConflict, setOnConflict] = useState<OnConflict>("rename");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const sources = useQuery({ queryKey: ["imports", "sources"], queryFn: importSources });
  const archiveOn = !!sources.data?.sources.some((s) => s.source === "archive" && s.enabled);
  // The names of the place: the folder from the caller's folders, the directory from its own record. A name not read yet is
  // left out of the line, so the line never shows an ID.
  const folders = useQuery({ queryKey: ["imports", "folders"], queryFn: () => myFolders() });
  const folderName = folders.data?.find((f) => f.id === target.folder)?.name ?? "";
  const dir = useQuery({
    queryKey: ["imports", "dir", target.parent],
    queryFn: () => statOrNull(target.parent as string),
    enabled: !!target.parent,
  });
  const place = [folderName, target.parent ? (dir.data?.name ?? "") : ""].filter((s) => s !== "").join(" / ");

  function choose(f: File | null) {
    if (!f) return;
    if (!ARCHIVE_NAME.test(f.name)) {
      setFile(null);
      setKindError(t("imports.file.kind"));
      return;
    }
    setKindError(null);
    setError(null);
    setFile(f);
  }

  async function start() {
    if (!file || busy) return;
    setBusy(true);
    setError(null);
    try {
      await manager.startImport(
        file,
        target.parent ? { folder: target.folder, parent: target.parent } : { folder: target.folder },
        { source: "archive", onConflict },
      );
      onClose();
      void message.success(t("imports.started"));
    } catch (err) {
      const key = importErrorKey(err);
      setError(key ? t(key) : fileErrorText(err, lang));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal
      open
      title={t("imports.title")}
      onCancel={onClose}
      maskClosable={false}
      destroyOnClose
      footer={[
        <Button key="cancel" onClick={onClose}>
          {t("common.cancel")}
        </Button>,
        <Button key="start" type="primary" disabled={!file || !archiveOn || busy} loading={busy} onClick={() => void start()}>
          {t("imports.start")}
        </Button>,
      ]}
    >
      <p style={{ margin: "0 0 12px" }}>
        {into[0]}
        <bdi>{place}</bdi>
        {into[1]}
      </p>
      {!archiveOn && sources.isSuccess && <p role="status">{t("imports.none")}</p>}
      <div style={{ display: "flex", gap: 12, alignItems: "center", marginBlockEnd: 12 }}>
        {archiveOn && (
          // The source is shown, not chosen: the archive is the only source, so its tile is an icon and its word, not a toggle.
          <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
            <FileArchive size={20} aria-hidden="true" focusable="false" />
            <span>{t("imports.source.archive")}</span>
          </span>
        )}
        <Button onClick={() => inputRef.current?.click()}>{t("imports.file.choose")}</Button>
        <input
          ref={inputRef}
          type="file"
          accept={ACCEPT}
          aria-label={t("imports.file.choose")}
          hidden
          onChange={(e) => choose(e.currentTarget.files?.[0] ?? null)}
        />
      </div>
      {file && (
        <p style={{ margin: "0 0 12px" }}>
          {chosen[0]}
          <bdi>{file.name}</bdi>
          {chosen[1]}
        </p>
      )}
      {kindError && <p role="alert" style={{ margin: "0 0 12px" }}>{kindError}</p>}
      <div style={{ display: "flex", flexDirection: "column", gap: 4, marginBlockEnd: 12 }}>
        <span>{t("imports.clash.label")}</span>
        <Select
          aria-label={t("imports.clash.label")}
          value={onConflict}
          onChange={(v: OnConflict) => setOnConflict(v)}
          options={[
            { value: "rename", label: t("imports.clash.rename") },
            { value: "replace", label: t("imports.clash.replace") },
            { value: "fail", label: t("imports.clash.fail") },
          ]}
        />
      </div>
      {error && <p role="alert" style={{ margin: 0 }}>{error}</p>}
      {/* The list of the caller's imports is one click away from the dialog too (decision 92); the dialog closes on the way. */}
      <p style={{ margin: "12px 0 0" }}>
        <Link to="/imports" onClick={onClose}>{t("imports.list.title")}</Link>
      </p>
    </Modal>
  );
}
