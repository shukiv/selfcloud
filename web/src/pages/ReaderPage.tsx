// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "react-router-dom";
import { Alert, Button, Drawer, Empty, Select, Slider, Spin } from "antd";
import { ChevronLeft, ChevronRight, List, Settings, X } from "lucide-react";
import IconButton from "../components/IconButton";
import { ApiError, api } from "../lib/api";
import { contentPath, statNode } from "../lib/files/api";
import { currentCsrf } from "../lib/session";
import type { Node } from "../lib/files/types";
import { readerOrigin, safeReaderOrigin } from "../lib/files/reader";
import { safeFrom } from "../lib/files/editor";
import { useStore } from "../lib/store";
import { useLang, useT, directionOf } from "../lib/i18n";
import { go } from "../lib/router";

export const READER_MAX_BYTES = 200 * 1024 * 1024;
const SETTINGS_KEY = "selfcloud.reader.v1";
type Settings = { theme: "light" | "dark" | "sepia"; fontPercent: number; flow: "paginated" | "scrolled" };
type Toc = { label: string; href: string; children?: Toc[] };
type State = { node: Node | null; bytes: ArrayBuffer | null; error: string | null; tooLarge: boolean };
const DEFAULT_SETTINGS: Settings = { theme: "light", fontPercent: 100, flow: "paginated" };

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
  const origin = useStore(readerOrigin);
  const frameRef = useRef<HTMLIFrameElement>(null);
  const bytesRef = useRef<ArrayBuffer | null>(null);
  const nodeRef = useRef<Node | null>(null);
  const locatorRef = useRef("");
  const fractionRef = useRef(0);
  const openedRef = useRef(false);
  const pendingOpenRef = useRef(false);
  const timerRef = useRef<number | null>(null);
  const [state, setState] = useState<State>({ node: null, bytes: null, error: null, tooLarge: false });
  const [settings, setSettings] = useState(readSettings);
  const [title, setTitle] = useState("");
  const [toc, setToc] = useState<Toc[]>([]);
  const [fraction, setFraction] = useState(0);
  const [drawer, setDrawer] = useState<"toc" | "settings" | null>(null);
  const [frameError, setFrameError] = useState("");
  const parsedOrigin = safeReaderOrigin(origin);
  const query = useMemo(() => new URLSearchParams(location.search), [location.search]);

  useEffect(() => {
    let live = true;
    void (async () => {
      try {
        const node = await statNode(nod);
        if (!live) return;
        if (node.kind !== "file") { setState({ node, bytes: null, error: "notFound", tooLarge: false }); return; }
        nodeRef.current = node;
        if (node.size > READER_MAX_BYTES) { setState({ node, bytes: null, error: null, tooLarge: true }); return; }
        const response = await fetch(contentPath(nod), { credentials: "same-origin", cache: "no-store" });
        if (!response.ok) {
          let code = "";
          try { code = (await response.json() as { error?: { code?: string } }).error?.code ?? ""; } catch { /* status is enough */ }
          const error = new ApiError(response.status, code || (response.status === 404 ? "not_found" : "failed"), {}, 0);
          if (live) setState({ node, bytes: null, error: failureText(error), tooLarge: false });
          return;
        }
        const bytes = await response.arrayBuffer();
        if (live) { bytesRef.current = bytes; setState({ node, bytes, error: null, tooLarge: false }); }
      } catch (err) {
        if (live) setState({ node: nodeRef.current, bytes: null, error: failureText(err), tooLarge: false });
      }
    })();
    return () => { live = false; };
  }, [nod]);

  useEffect(() => { try { localStorage.setItem(SETTINGS_KEY, JSON.stringify(settings)); } catch { /* storage may be unavailable */ } }, [settings]);

  const post = useCallback((message: Record<string, unknown>, transfer?: Transferable[]) => {
    const frame = frameRef.current;
    if (!frame?.contentWindow || !parsedOrigin) return;
    frame.contentWindow.postMessage(message, parsedOrigin, transfer ?? []);
  }, [parsedOrigin]);

  const save = useCallback((keepalive = false) => {
    if (!locatorRef.current || !nod) return;
    const body = JSON.stringify({ locator: locatorRef.current, fraction: fractionRef.current });
    const csrf = currentCsrf();
    void fetch(`/api/v1/nodes/${encodeURIComponent(nod)}/reading-position`, {
      method: "PUT", credentials: "same-origin", keepalive, cache: "no-store",
      headers: { "Content-Type": "application/json", Accept: "application/json", ...(csrf ? { "X-CSRF-Token": csrf } : {}) }, body,
    }).catch(() => undefined);
  }, [nod]);

  const openBook = useCallback(async () => {
    const bytes = bytesRef.current;
    const node = nodeRef.current;
    if (!bytes || !node || openedRef.current || !parsedOrigin) return;
    openedRef.current = true;
    let locator = "";
    try {
      const saved = await api<{ locator?: unknown }>("GET", `/api/v1/nodes/${encodeURIComponent(nod)}/reading-position`);
      if (typeof saved.locator === "string" && saved.locator.length <= 1024) locator = saved.locator;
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
        if (!text(message.title, 1024) || (message.dir !== "ltr" && message.dir !== "rtl") || !tocValid(message.toc)) return;
        setTitle(message.title); setToc(message.toc); pendingOpenRef.current = false; return;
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
        if (!text(message.href, 4096)) return;
        try { const url = new URL(message.href); if (url.protocol === "https:" || url.protocol === "http:") window.open(url.href, "_blank", "noopener,noreferrer"); } catch { /* malformed link */ }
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
  }, [openBook, parsedOrigin, save]);

  useEffect(() => {
    setState({ node: null, bytes: null, error: null, tooLarge: false });
    openedRef.current = false;
    pendingOpenRef.current = false;
    bytesRef.current = null;
    nodeRef.current = null;
    locatorRef.current = "";
    fractionRef.current = 0;
    setTitle("");
    setToc([]);
    setFraction(0);
    setFrameError("");
  }, [nod]);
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
  return <main className="reader-page" dir={dir} style={{ height: "100vh", display: "flex", flexDirection: "column", overflow: "hidden" }}>
    <header className="reader-toolbar" style={{ display: "flex", alignItems: "center", gap: 8, minHeight: 48, padding: "4px 12px", borderBottom: "1px solid #ddd" }}>
      <IconButton label={t("files.reader.close")} onClick={close} icon={<X size={18} />} />
      <strong className="reader-title">{title || node?.name || t("files.reader.opening")}</strong>
      <IconButton label={t("files.reader.previous")} onClick={() => post({ type: "prev" })} icon={dir === "rtl" ? <ChevronRight size={18} /> : <ChevronLeft size={18} />} />
      <span aria-label={t("files.reader.progress")}>{pct}%</span>
      <IconButton label={t("files.reader.next")} onClick={() => post({ type: "next" })} icon={dir === "rtl" ? <ChevronLeft size={18} /> : <ChevronRight size={18} />} />
      <IconButton label={t("files.reader.contents")} onClick={() => setDrawer("toc")} icon={<List size={18} />} />
      <IconButton label={t("files.reader.settings")} onClick={() => setDrawer("settings")} icon={<Settings size={18} />} />
    </header>
    {frameError && <Alert type="error" showIcon message={t(`files.reader.${frameError}`)} />}
    {!state.bytes && !state.error ? <div className="reader-loading" style={{ display: "grid", placeItems: "center", flex: 1 }}><Spin /></div> : <iframe
      key={nod}
      ref={frameRef}
      title={node?.name ?? t("files.reader.title")}
      src={`${parsedOrigin}/reader/frame.html?parent=${encodeURIComponent(window.location.origin)}`}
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
  </main>;
}

function TocList({ entries, onSelect }: { entries: Toc[]; onSelect: (href: string) => void }) {
  return <ul>{entries.map((entry) => <li key={`${entry.href}:${entry.label}`}><button type="button" onClick={() => onSelect(entry.href)}>{entry.label}</button>{entry.children?.length ? <TocList entries={entry.children} onSelect={onSelect} /> : null}</li>)}</ul>;
}
