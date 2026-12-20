// SPDX-License-Identifier: AGPL-3.0-or-later

import { preparedReader, showReader } from "../lib/offline/readerFrame";
import { offlineURL } from "../lib/offline/playback";
import { copies } from "../lib/offline/lifecycle";
import { get } from "../lib/store";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "react-router-dom";
import { Alert, Button, Drawer, Empty, Input, Modal, Select, Slider, Spin } from "antd";
import { ChevronLeft, ChevronRight, Highlighter, List, NotebookPen, Settings, Trash2, X } from "lucide-react";
import IconButton from "../components/IconButton";
import { ApiError } from "../lib/api";
import { contentPath, statNode } from "../lib/files/api";
import type { Node } from "../lib/files/types";
import { annotationText, bookBytes, createAnnotation, deleteAnnotation, listAnnotations, readerOrigin, readingPosition, safeReaderOrigin, saveReadingPosition, updateAnnotation, type Annotation, type AnnotationColor } from "../lib/files/reader";
import { safeFrom } from "../lib/files/editor";
import { useStore } from "../lib/store";
import { useLang, useT, directionOf } from "../lib/i18n";
import { go } from "../lib/router";

export const READER_MAX_BYTES = 200 * 1024 * 1024;
const SETTINGS_KEY = "selfcloud.reader.v1";
type Settings = { theme: "light" | "dark" | "sepia"; fontPercent: number; flow: "paginated" | "scrolled" };
type Toc = { label: string; href: string; children?: Toc[] };
type State = { node: Node | null; bytes: ArrayBuffer | null; error: string | null; tooLarge: boolean };
type AnnotationInfo = { id: string; found: boolean; label: string };
type ReaderRect = { x: number; y: number; width: number; height: number };
type AnnotationBar = { rect: ReaderRect; item: Annotation | null; locator: string; quote: string };
type AnnotationDialog = { item: Annotation | null; locator: string; quote: string; note: string };
const DEFAULT_SETTINGS: Settings = { theme: "light", fontPercent: 100, flow: "paginated" };
const COLORS: AnnotationColor[] = ["yellow", "green", "blue", "pink"];
const COLOR_HEX: Record<AnnotationColor, string> = { yellow: "#f2c94c", green: "#65bd78", blue: "#62a6e8", pink: "#e889b0" };

function exactMessage(value: Record<string, unknown>, keys: string[]): boolean {
  return Object.keys(value).length === keys.length && keys.every((key) => Object.hasOwn(value, key));
}

function validRect(value: unknown): value is ReaderRect {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const rect = value as Record<string, unknown>;
  return exactMessage(rect, ["x", "y", "width", "height"]) && Object.values(rect).every((v) => typeof v === "number" && Number.isFinite(v)) &&
    (rect.width as number) >= 0 && (rect.height as number) >= 0;
}

function validFrameId(value: unknown): value is string {
  return typeof value === "string" && /^ann_[0-9a-hjkmnp-tv-z]{26}$/.test(value);
}

function readSettings(): Settings {
  try {
    const raw: unknown = JSON.parse(localStorage.getItem(SETTINGS_KEY) ?? "null");
    if (typeof raw !== "object" || raw === null) return DEFAULT_SETTINGS;
    const s = raw as Partial<Settings>;
    return {
      theme: s.theme === "dark" || s.theme === "sepia" ? s.theme : "light",
      fontPercent: typeof s.fontPercent === "number" && Number.isFinite(s.fontPercent) ? Math.max(80, Math.min(200, s.fontPercent)) : 100,
      flow: s.flow === "scrolled" ? "scrolled" : "paginated",
    };
  } catch { return DEFAULT_SETTINGS; }
}

function text(value: unknown, max: number): value is string {
  return typeof value === "string" && value.length <= max && !/[\u0000-\u001f\u007f-\u009f]/.test(value);
}

function tocValid(value: unknown, depth = 1, count = { n: 0 }): value is Toc[] {
  if (!Array.isArray(value) || depth > 6) return false;
  for (const item of value) {
    count.n++;
    if (count.n > 2000 || typeof item !== "object" || item === null) return false;
    const entry = item as Record<string, unknown>;
    if (!text(entry.label, 512) || !text(entry.href, 2048)) return false;
    if (entry.children !== undefined && !tocValid(entry.children, depth + 1, count)) return false;
  }
  return true;
}

function failureText(err: unknown): "notFound" | "restricted" | "failed" {
  if (err instanceof ApiError && err.status === 404) return "notFound";
  if (err instanceof ApiError && err.status === 403 && err.code === "download_restricted") return "restricted";
  return "failed";
}

export default function ReaderPage() {
  const { t } = useT();
  const lang = useLang();
  const dir = directionOf(lang);
  const location = useLocation();
  const nod = /^\/read\/([^/]+)$/.exec(location.pathname)?.[1] ?? "";
  const currentNodRef = useRef(nod);
  currentNodRef.current = nod;
  const annotationsRef = useRef<Annotation[]>([]);
  const origin = useStore(readerOrigin);
  const frameRef = useRef<HTMLIFrameElement | null>(null);
  const slotRef = useRef<HTMLDivElement>(null);
  const [prepared, setPrepared] = useState<HTMLIFrameElement>();
  const bytesRef = useRef<ArrayBuffer | null>(null);
  const nodeRef = useRef<Node | null>(null);
  const locatorRef = useRef("");
  const fractionRef = useRef(0);
  const openedRef = useRef(false);
  const pendingOpenRef = useRef(false);
  const timerRef = useRef<number | null>(null);
  const goneRef = useRef(false);
  const [state, setState] = useState<State>({ node: null, bytes: null, error: null, tooLarge: false });
  const [settings, setSettings] = useState(readSettings);
  const [title, setTitle] = useState("");
  const [toc, setToc] = useState<Toc[]>([]);
  const [fraction, setFraction] = useState(0);
  const [gone, setGone] = useState(false);
  const [drawer, setDrawer] = useState<"toc" | "settings" | "notes" | null>(null);
  const [frameError, setFrameError] = useState("");
  const [annotations, setAnnotations] = useState<Annotation[]>([]);
  const [annotationInfo, setAnnotationInfo] = useState<AnnotationInfo[]>([]);
  const [annotationBar, setAnnotationBar] = useState<AnnotationBar | null>(null);
  const [annotationDialog, setAnnotationDialog] = useState<AnnotationDialog | null>(null);
  const [annotationNotice, setAnnotationNotice] = useState("");
  const [undoAnnotation, setUndoAnnotation] = useState<Annotation | null>(null);
  const [noteDraft, setNoteDraft] = useState("");
  annotationsRef.current = annotations;
  const parsedOrigin = safeReaderOrigin(origin);
  const query = useMemo(() => new URLSearchParams(location.search), [location.search]);
  const isCbz = state.node?.name.toLowerCase().endsWith(".cbz") ?? false;
  const orderedAnnotations = useMemo(() => {
    const order = new Map(annotationInfo.map((item, index) => [item.id, index]));
    return [...annotations].sort((a, b) => (order.get(a.id) ?? Number.MAX_SAFE_INTEGER) - (order.get(b.id) ?? Number.MAX_SAFE_INTEGER));
  }, [annotations, annotationInfo]);

  const annotationFailure = useCallback((err: unknown) => {
    if (err instanceof ApiError && (err.status === 404 || err.status === 410)) {
      if (!goneRef.current) { goneRef.current = true; setGone(true); }
      return;
    }
    setAnnotationNotice(err instanceof ApiError && err.status === 409 ? "files.reader.annotationCap" : "files.reader.annotationFailed");
  }, []);

  useEffect(() => {
    let live = true;
    void (async () => {
      try {
        const copy = !navigator.onLine && get(copies).get(nod);
        const node: Node = copy && copy.complete && copy.mime === "application/epub+zip"
          ? { id: nod, kind: "file", name: copy.name, mime_type: copy.mime, size: copy.size, etag: copy.etag,
              folder_id: "", parent_id: null, no_download: false, editors_can_share: false, created_at: "", modified_at: "" }
          : await statNode(nod);
        if (!live) return;
        if (node.kind !== "file") { setState({ node, bytes: null, error: "notFound", tooLarge: false }); return; }
        nodeRef.current = node;
        if (node.size > READER_MAX_BYTES) { setState({ node, bytes: null, error: null, tooLarge: true }); return; }
        const path = await offlineURL(node);
        const local = path && await fetch(path, { cache: "no-store" }).catch(() => null);
        if (live && local && local.ok && !navigator.onLine) setPrepared(preparedReader(parsedOrigin));
        const bytes = local && local.ok ? await local.arrayBuffer() : await bookBytes(nod);
        if (live) { bytesRef.current = bytes; setState({ node, bytes, error: null, tooLarge: false }); }
      } catch (err) {
        if (live) setState({ node: nodeRef.current, bytes: null, error: failureText(err), tooLarge: false });
      }
    })();
    return () => { live = false; };
  }, [nod]);

  useEffect(() => { try { localStorage.setItem(SETTINGS_KEY, JSON.stringify(settings)); } catch { /* storage may be unavailable */ } }, [settings]);

  useEffect(() => {
    const closeBar = (event: KeyboardEvent) => { if (event.key === "Escape") setAnnotationBar(null); };
    window.addEventListener("keydown", closeBar);
    return () => window.removeEventListener("keydown", closeBar);
  }, []);

  const post = useCallback((message: Record<string, unknown>, transfer?: Transferable[]) => {
    const frame = frameRef.current;
    if (!frame?.contentWindow || !parsedOrigin) return;
    frame.contentWindow.postMessage(message, parsedOrigin, transfer ?? []);
  }, [parsedOrigin]);

  const refreshAnnotations = useCallback(async (forNod: string) => {
    try {
      const rows = await listAnnotations(forNod);
      if (currentNodRef.current === forNod && !goneRef.current) {
        setAnnotations(rows);
        post({ type: "annotations", items: rows.map(({ id, locator, color }) => ({ id, locator, color })) });
      }
    } catch (err) { if (currentNodRef.current === forNod) annotationFailure(err); }
  }, [annotationFailure, post]);

  const save = useCallback((keepalive = false) => {
    if (goneRef.current || !locatorRef.current || !nod) return;
    const forNod = nod;
    void saveReadingPosition(forNod, locatorRef.current, fractionRef.current, keepalive).then((result) => {
      if (result === "gone" && currentNodRef.current === forNod && !goneRef.current) {
        goneRef.current = true;
        setGone(true);
      }
    });
  }, [nod]);

  const pickColor = useCallback(async (color: AnnotationColor) => {
    if (!annotationBar) return;
    try {
      if (annotationBar.item) {
        const updated = await updateAnnotation(nod, annotationBar.item.id, { color });
        setAnnotations((rows) => rows.map((row) => row.id === updated.id ? updated : row));
        post({ type: "annotation-add", item: { id: updated.id, locator: updated.locator, color: updated.color } });
      } else {
        if (annotations.some((row) => row.locator === annotationBar.locator)) return;
        const made = await createAnnotation(nod, { locator: annotationBar.locator, quote: annotationBar.quote, color, note: "" });
        setAnnotations((rows) => [...rows, made]);
        post({ type: "annotation-add", item: { id: made.id, locator: made.locator, color: made.color } });
        post({ type: "clear-selection" });
      }
      setAnnotationBar(null); setAnnotationNotice("");
    } catch (err) { annotationFailure(err); }
  }, [annotationBar, annotations, annotationFailure, nod, post]);

  const openNote = useCallback(() => {
    if (!annotationBar) return;
    setNoteDraft(annotationBar.item?.note ?? "");
    setAnnotationDialog({ item: annotationBar.item, locator: annotationBar.locator, quote: annotationBar.quote, note: annotationBar.item?.note ?? "" });
  }, [annotationBar]);

  const saveNote = useCallback(async () => {
    if (!annotationDialog) return;
    try {
      if (annotationDialog.item) {
        const updated = await updateAnnotation(nod, annotationDialog.item.id, { note: noteDraft });
        setAnnotations((rows) => rows.map((row) => row.id === updated.id ? updated : row));
        post({ type: "annotation-add", item: { id: updated.id, locator: updated.locator, color: updated.color } });
      } else {
        const made = await createAnnotation(nod, { locator: annotationDialog.locator, quote: annotationDialog.quote, color: "yellow", note: noteDraft });
        setAnnotations((rows) => [...rows, made]);
        post({ type: "annotation-add", item: { id: made.id, locator: made.locator, color: made.color } });
        post({ type: "clear-selection" });
      }
      setAnnotationDialog(null); setAnnotationBar(null); setAnnotationNotice("");
    } catch (err) { annotationFailure(err); }
  }, [annotationDialog, annotationFailure, nod, noteDraft, post]);

  const removeAnnotation = useCallback(async (item: Annotation) => {
    try {
      await deleteAnnotation(nod, item.id);
      setAnnotations((rows) => rows.filter((row) => row.id !== item.id));
      setAnnotationInfo((rows) => rows.filter((row) => row.id !== item.id));
      post({ type: "annotation-remove", id: item.id });
      setUndoAnnotation(item); setAnnotationBar(null); setAnnotationNotice("");
    } catch (err) { annotationFailure(err); }
  }, [annotationFailure, nod, post]);

  const restoreAnnotation = useCallback(async () => {
    if (!undoAnnotation) return;
    try {
      const made = await createAnnotation(nod, { locator: undoAnnotation.locator, color: undoAnnotation.color, quote: undoAnnotation.quote, note: undoAnnotation.note });
      setAnnotations((rows) => [...rows, made]);
      post({ type: "annotation-add", item: { id: made.id, locator: made.locator, color: made.color } });
      setUndoAnnotation(null); setAnnotationNotice("");
    } catch (err) { annotationFailure(err); }
  }, [annotationFailure, nod, post, undoAnnotation]);

  const openBook = useCallback(async () => {
    const bytes = bytesRef.current;
    const node = nodeRef.current;
    if (!bytes || !node || openedRef.current || !parsedOrigin) return;
    openedRef.current = true;
    let locator = "";
    try {
      locator = (await readingPosition(nod)).locator;
    } catch { /* opening at the beginning is still useful if position is unavailable */ }
    if (!frameRef.current?.contentWindow) { openedRef.current = false; return; }
    pendingOpenRef.current = true;
    post({ type: "open", file: bytes, name: node.name, mime: node.mime_type ?? "", locator, settings }, [bytes]);
  }, [nod, parsedOrigin, post, settings]);

  useEffect(() => {
    const listener = (event: MessageEvent<unknown>) => {
      const frame = frameRef.current;
      if (!frame?.contentWindow || event.source !== frame.contentWindow || !parsedOrigin || event.origin !== parsedOrigin) return;
      if (typeof event.data !== "object" || event.data === null) return;
      const message = event.data as Record<string, unknown>;
      if (message.type === "ready") { void openBook(); return; }
      if (message.type === "opened") {
        if (!exactMessage(message, ["type", "title", "dir", "toc"]) || !text(message.title, 1024) || (message.dir !== "ltr" && message.dir !== "rtl") || !tocValid(message.toc)) return;
        setTitle(message.title); setToc(message.toc); pendingOpenRef.current = false;
        if (!isCbz) void refreshAnnotations(nod);
        return;
      }
      if (message.type === "error") {
        if (message.code === "unsupported" || message.code === "damaged") setFrameError(message.code); return;
      }
      if (message.type === "relocate") {
        if (!text(message.locator, 1024) || message.locator.length === 0 || typeof message.fraction !== "number" || !Number.isFinite(message.fraction) || message.fraction < 0 || message.fraction > 1 || !text(message.tocLabel, 512)) return;
        locatorRef.current = message.locator; fractionRef.current = message.fraction; setFraction(message.fraction);
        if (timerRef.current !== null) window.clearTimeout(timerRef.current);
        timerRef.current = window.setTimeout(() => { timerRef.current = null; save(); }, 3000); return;
      }
      if (message.type === "link") {
        if (!exactMessage(message, ["type", "href"]) || !text(message.href, 4096)) return;
        try { const url = new URL(message.href); if (url.protocol === "https:" || url.protocol === "http:") window.open(url.href, "_blank", "noopener,noreferrer"); } catch { /* malformed link */ }
      }
      if (message.type === "selection") {
        if (isCbz || !exactMessage(message, ["type", "locator", "quote", "rect"]) || !text(message.locator, 1024) || !message.locator || !annotationText(message.quote, 1000, true) || !message.quote.trim() || !validRect(message.rect)) return;
        const existing = annotationsRef.current.find((row) => row.locator === message.locator) ?? null;
        setAnnotationBar({ rect: message.rect, item: existing, locator: message.locator, quote: message.quote });
        return;
      }
      if (message.type === "selection-cleared" && exactMessage(message, ["type"])) { setAnnotationBar(null); return; }
      if (message.type === "annotation-tap") {
        const allowed = exactMessage(message, ["type", "id"]) || exactMessage(message, ["type", "id", "rect"]);
        if (!allowed || isCbz || !validFrameId(message.id) || (message.rect !== undefined && !validRect(message.rect))) return;
        const item = annotationsRef.current.find((row) => row.id === message.id);
        if (item) setAnnotationBar({ rect: validRect(message.rect) ? message.rect : { x: window.innerWidth / 2, y: window.innerHeight / 2, width: 0, height: 0 }, item, locator: item.locator, quote: item.quote });
        return;
      }
      if (message.type === "annotations-info") {
        if (!exactMessage(message, ["type", "items"]) || !Array.isArray(message.items) || message.items.length > 5000 ||
          !message.items.every((item) => typeof item === "object" && item !== null && exactMessage(item as Record<string, unknown>, ["id", "found", "label"]) &&
            validFrameId((item as Record<string, unknown>).id) && typeof (item as Record<string, unknown>).found === "boolean" && text((item as Record<string, unknown>).label, 512))) return;
        setAnnotationInfo(message.items as AnnotationInfo[]); return;
      }
    };
    window.addEventListener("message", listener);
    const onHide = () => {
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
      timerRef.current = null;
      save(true);
    };
    window.addEventListener("pagehide", onHide);
    const onVisibility = () => { if (document.visibilityState === "hidden") save(true); };
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      window.removeEventListener("message", listener);
      window.removeEventListener("pagehide", onHide);
      document.removeEventListener("visibilitychange", onVisibility);
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
        timerRef.current = null;
        save(true);
      }
    };
  }, [isCbz, nod, openBook, parsedOrigin, refreshAnnotations, save]);

  useEffect(() => {
    setState({ node: null, bytes: null, error: null, tooLarge: false });
    openedRef.current = false;
    pendingOpenRef.current = false;
    bytesRef.current = null;
    nodeRef.current = null;
    locatorRef.current = "";
    fractionRef.current = 0;
    goneRef.current = false;
    setGone(false);
    setTitle("");
    setToc([]);
    setFraction(0);
    setFrameError("");
    setAnnotations([]); setAnnotationInfo([]); setAnnotationBar(null); setAnnotationDialog(null);
    setAnnotationNotice(""); setUndoAnnotation(null); setNoteDraft("");
  }, [nod]);
  useEffect(() => {
    if (!prepared || !slotRef.current || !state.node || !state.bytes) return;
    const hide = showReader(prepared, slotRef.current, state.node.name);
    frameRef.current = prepared;
    void openBook();
    return () => { frameRef.current = null; hide(); };
  }, [prepared, state, openBook]);
  const close = () => {
    if (query.get("tab") === "1") window.close();
    else go(safeFrom(query.get("from")) ?? "/files");
  };
  const download = () => { window.location.href = contentPath(nod, "attachment"); };
  const pct = Math.round(fraction * 100);

  if (!parsedOrigin) return <main className="reader-page" style={{ minHeight: "100vh", padding: 24 }}><Alert type="error" message={t("files.reader.unavailable")} /></main>;
  if (state.error) return <main className="reader-page" style={{ minHeight: "100vh", display: "grid", placeItems: "center" }}><Empty description={t(`files.reader.${state.error}`)}><Button onClick={close}>{t("files.reader.close")}</Button></Empty></main>;
  if (state.tooLarge) return <main className="reader-page" style={{ minHeight: "100vh", display: "grid", placeItems: "center" }}><Empty description={t("files.reader.tooLarge")}><Button onClick={download}>{t("files.reader.download")}</Button></Empty></main>;
  const node = state.node;
  const barWidth = 280;
  const frameBox = frameRef.current?.getBoundingClientRect();
  const rect = annotationBar?.rect;
  const barTop = rect && frameBox ? frameBox.top + rect.y : 0;
  const top = rect && frameBox ? (window.matchMedia?.("(pointer: coarse)").matches || barTop < 68 ? barTop + rect.height + 10 : barTop - 58) : 0;
  const leftEdge = rect && frameBox ? frameBox.left + rect.x + rect.width / 2 - barWidth / 2 : 0;
  const inlineStart = dir === "rtl" ? window.innerWidth - leftEdge - barWidth : leftEdge;
  const barStyle = annotationBar ? {
    position: "fixed" as const, zIndex: 1000, top: Math.max(8, Math.min(window.innerHeight - 64, top)),
    insetInlineStart: Math.max(8, Math.min(window.innerWidth - barWidth - 8, inlineStart)), display: "flex", alignItems: "center", gap: 2,
    padding: 4, borderRadius: 10, background: "var(--ant-color-bg-container, white)", boxShadow: "0 3px 16px #0004",
  } : undefined;

  return <main className="reader-page" dir={dir} style={{ height: "100vh", display: "flex", flexDirection: "column", overflow: "hidden", position: "relative" }}>
    <header className="reader-toolbar" style={{ display: "flex", alignItems: "center", gap: 8, minHeight: 48, padding: "4px 12px", borderBottom: "1px solid #ddd" }}>
      <IconButton label={t("files.reader.close")} onClick={close} icon={<X size={18} />} />
      <strong className="reader-title">{title || node?.name || t("files.reader.opening")}</strong>
      <IconButton label={t("files.reader.previous")} onClick={() => post({ type: "prev" })} icon={dir === "rtl" ? <ChevronRight size={18} /> : <ChevronLeft size={18} />} />
      <span aria-label={t("files.reader.progress")}>{pct}%</span>
      <IconButton label={t("files.reader.next")} onClick={() => post({ type: "next" })} icon={dir === "rtl" ? <ChevronLeft size={18} /> : <ChevronRight size={18} />} />
      <IconButton label={t("files.reader.contents")} onClick={() => setDrawer("toc")} icon={<List size={18} />} />
      <IconButton label={t("files.reader.settings")} onClick={() => setDrawer("settings")} icon={<Settings size={18} />} />
      {!isCbz && <IconButton data-testid="reader-notes" label={t("files.reader.notes")} onClick={() => setDrawer("notes")} icon={<Highlighter size={18} />} />}
    </header>
    {frameError && <Alert type="error" showIcon message={t(`files.reader.${frameError}`)} />}
    {gone && <Alert type="info" closable={false} showIcon message={t("files.reader.gone")} />}
    {annotationNotice && <Alert type="error" showIcon closable onClose={() => setAnnotationNotice("")} message={t(annotationNotice)} action={undoAnnotation ? <Button size="small" onClick={() => void restoreAnnotation()}>{t("files.undo.action")}</Button> : undefined} />}
    {undoAnnotation && !annotationNotice && <Alert type="info" showIcon closable onClose={() => setUndoAnnotation(null)} message={t("files.reader.annotationDeleted")} action={<Button size="small" onClick={() => void restoreAnnotation()}>{t("files.undo.action")}</Button>} />}
    {!state.bytes && !state.error ? <div className="reader-loading" style={{ display: "grid", placeItems: "center", flex: 1 }}><Spin /></div> : prepared ? <div ref={slotRef} style={{ flex: 1 }} /> : <iframe
      key={nod}
      ref={frameRef}
      title={node?.name ?? t("files.reader.title")}
      src={`${parsedOrigin}/reader/frame.html`}
      sandbox="allow-scripts allow-same-origin"
      referrerPolicy="no-referrer"
      className="reader-frame"
      style={{ display: "block", border: 0, width: "100%", flex: 1, minHeight: 0 }}
    />}
    <Drawer title={t("files.reader.contents")} open={drawer === "toc"} onClose={() => setDrawer(null)} maskClosable={false} placement={dir === "rtl" ? "right" : "left"}>
      <TocList entries={toc} onSelect={(href) => { post({ type: "goto", href }); setDrawer(null); }} />
    </Drawer>
    <Drawer title={t("files.reader.settings")} open={drawer === "settings"} onClose={() => setDrawer(null)} maskClosable={false} placement={dir === "rtl" ? "left" : "right"}>
      <label>{t("files.reader.theme")}</label><Select value={settings.theme} onChange={(theme: Settings["theme"]) => { const next = { ...settings, theme }; setSettings(next); post({ type: "settings", settings: next }); }} options={["light", "dark", "sepia"].map((value) => ({ value, label: t(`files.reader.${value}`) }))} style={{ width: "100%" }} />
      <label>{t("files.reader.fontSize")}</label><Slider min={80} max={200} step={10} value={settings.fontPercent} onChange={(fontPercent) => { const next = { ...settings, fontPercent }; setSettings(next); post({ type: "settings", settings: next }); }} />
      <label>{t("files.reader.flow")}</label><Select value={settings.flow} onChange={(flow: Settings["flow"]) => { const next = { ...settings, flow }; setSettings(next); post({ type: "settings", settings: next }); }} options={["paginated", "scrolled"].map((value) => ({ value, label: t(`files.reader.${value}`) }))} style={{ width: "100%" }} />
    </Drawer>
    <Drawer title={t("files.reader.notes")} open={drawer === "notes"} onClose={() => setDrawer(null)} maskClosable={false} placement={dir === "rtl" ? "right" : "left"}>
      {orderedAnnotations.length === 0 ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={<div><strong>{t("files.reader.notesEmpty")}</strong><div>{t("files.reader.notesEmptyDescription")}</div></div>} /> :
        <div className="reader-annotations">{orderedAnnotations.map((item) => {
          const info = annotationInfo.find((entry) => entry.id === item.id);
          return <article key={item.id} style={{ borderBottom: "1px solid #ddd", padding: "12px 0" }}>
            <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
              {info?.found === false ? <span>{t("files.reader.notFoundVersion")}</span> : <strong>{info?.label || t("files.reader.unknownChapter")}</strong>}
              <span style={{ flex: 1 }} />
              <IconButton label={t("files.reader.editNote")} onClick={() => { setAnnotationBar({ rect: { x: window.innerWidth / 2, y: window.innerHeight / 2, width: 0, height: 0 }, item, locator: item.locator, quote: item.quote }); setNoteDraft(item.note); setAnnotationDialog({ item, locator: item.locator, quote: item.quote, note: item.note }); }} icon={<NotebookPen size={16} />} />
              <IconButton label={t("files.reader.deleteHighlight")} onClick={() => void removeAnnotation(item)} icon={<Trash2 size={16} />} />
            </div>
            <button type="button" className="reader-annotation-open" style={{ display: "block", border: 0, background: "none", padding: "8px 0", textAlign: "start", width: "100%", cursor: "pointer" }} onClick={() => { post({ type: "annotation-show", id: item.id }); setAnnotationBar(null); if (window.matchMedia?.("(pointer: coarse)").matches) setDrawer(null); }}>
              <span style={{ display: "-webkit-box", WebkitLineClamp: 3, WebkitBoxOrient: "vertical", overflow: "hidden" }}>{item.quote}</span>
            </button>
            {item.note && <div style={{ whiteSpace: "pre-wrap" }}>{item.note}</div>}
          </article>;
        })}</div>}
    </Drawer>
    {annotationBar && !isCbz && <div role="toolbar" aria-label={t("files.reader.highlightActions")} style={barStyle}>
      {COLORS.map((color) => <IconButton key={color} data-testid={`highlight-color-${color}`} label={t(`files.reader.${color}Highlight`)} pressed={annotationBar.item?.color === color} onClick={() => void pickColor(color)} icon={<span aria-hidden="true" style={{ width: 18, height: 18, display: "inline-block", borderRadius: "50%", background: COLOR_HEX[color], border: "1px solid #555" }} />} />)}
      <IconButton label={t("files.reader.addNote")} onClick={openNote} icon={<NotebookPen size={18} />} />
      {annotationBar.item && <IconButton label={t("files.reader.deleteHighlight")} danger onClick={() => void removeAnnotation(annotationBar.item!)} icon={<Trash2 size={18} />} />}
    </div>}
    <Modal open={annotationDialog !== null} title={t("files.reader.noteTitle")} onCancel={() => setAnnotationDialog(null)} maskClosable={false} footer={[
      <Button key="cancel" onClick={() => setAnnotationDialog(null)}>{t("common.cancel")}</Button>,
      <Button key="save" type="primary" onClick={() => void saveNote()}>{t("files.reader.save")}</Button>,
    ]}>
      <Input.TextArea value={noteDraft} maxLength={4000} showCount rows={6} onChange={(event) => setNoteDraft(event.target.value)} />
    </Modal>
  </main>;
}

function TocList({ entries, onSelect }: { entries: Toc[]; onSelect: (href: string) => void }) {
  return <ul>{entries.map((entry) => <li key={`${entry.href}:${entry.label}`}><button type="button" onClick={() => onSelect(entry.href)}>{entry.label}</button>{entry.children?.length ? <TocList entries={entry.children} onSelect={onSelect} /> : null}</li>)}</ul>;
}
