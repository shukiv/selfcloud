// SPDX-License-Identifier: AGPL-3.0-or-later

import { lazy, Suspense, useCallback, useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type RefObject, type TouchEvent as ReactTouchEvent } from "react";
import { Alert, Drawer, Dropdown, Modal, Tooltip } from "antd";
import IconButton from "../IconButton";
import SectionBoundary from "../SectionBoundary";
import { ChevronLeft, ChevronRight, Download, FileImage, Maximize, MessageCircle, Minus, MoreHorizontal, Plus, Printer, X, Minimize } from "lucide-react";
import { kindOf } from "../../lib/files/kind";
import { commentsVisibleForNode } from "../../lib/files/commentsVisibility";
import { clamp, nextStep, panClamp, prevStep, zoomAt, type Point } from "../../lib/files/zoom";
import type { Node } from "../../lib/files/types";
import { useT } from "../../lib/i18n";
import { thumbnailPath, watchThumbnail } from "../../lib/files/thumbnail";
import type { Link } from "./MediaPlayer";

const CommentsTabs = lazy(() => import("../comments/CommentsTabs"));
const SWIPE = 40;
const COUNT_SPACE = 32;
const PLACEHOLDER_SIZE = 1024;

// hasPlaceholder: the server can make a 1024 px picture of this node. An SVG is shown as is, and has_thumbnail false means none exists.
function hasPlaceholder(n: Node): boolean {
  return kindOf(n) === "image" && n.has_thumbnail !== false && n.mime_type !== "image/svg+xml" && !/\.svg$/i.test(n.name);
}

export type ImageView =
  | { status: "loading" }
  | { status: "ready"; link?: Link }
  | { status: "restricted" }
  | { status: "unsupported" }
  | { status: "error" };

export function useKeysAfterStep(stage: RefObject<HTMLElement | null>, id: string | undefined) {
  useEffect(() => {
    const active = document.activeElement;
    if (active === null || active === document.body || (active instanceof HTMLButtonElement && active.disabled)) stage.current?.focus({ preventScroll: true });
  }, [id]);
}

function distance(a: Point, b: Point): number {
  return Math.hypot(a.x - b.x, a.y - b.y);
}

function stageSize(picture: HTMLDivElement, countSpace: number): Point {
  // Use layout dimensions here. getBoundingClientRect includes the modal's opening scale
  // transform, which can make the initial fit incorrect while the image loads.
  const rect = picture.getBoundingClientRect();
  const width = picture.clientWidth || rect.width;
  const height = picture.clientHeight || rect.height;
  return { x: width, y: Math.max(0, height - countSpace) };
}

export default function ImageLightbox({
  items, index, view, canDownload, commentsAllowed = true, onClose, onIndex, onDownload,
}: {
  items: Node[];
  index: number;
  view: ImageView;
  canDownload: boolean;
  commentsAllowed?: boolean;
  onClose: () => void;
  onIndex: (i: number) => void;
  onDownload: () => void;
}) {
  const { t } = useT();
  const node = items[index];
  const images = items.flatMap((n, i) => (kindOf(n) === "image" ? [i] : []));
  const countSpace = images.length > 1 ? COUNT_SPACE : 0;
  const position = images.indexOf(index);
  const previous = position > 0 ? images[position - 1] : undefined;
  const next = position >= 0 && position < images.length - 1 ? images[position + 1] : undefined;
  const [failed, setFailed] = useState<string | null>(null);
  const [natural, setNatural] = useState<Point>({ x: 0, y: 0 });
  const [fit, setFit] = useState(100);
  // loadedId is the node whose original has loaded; the placeholder and the neighbours' prefetch follow it.
  const [loadedId, setLoadedId] = useState<string | null>(null);
  const [thumbs, setThumbs] = useState<Record<string, string>>({});
  const watches = useRef(new Map<string, () => void>());
  const userZoomed = useRef(false);
  const [percent, setPercent] = useState(100);
  const [pan, setPan] = useState<Point>({ x: 0, y: 0 });
  const [commentsOpen, setCommentsOpen] = useState(false);
  const [fullScreen, setFullScreen] = useState(false);
  const [phone, setPhone] = useState(() => typeof window !== "undefined" && window.matchMedia("(max-width: 599px)").matches);
  const stageRef = useRef<HTMLDivElement>(null);
  const pictureRef = useRef<HTMLDivElement>(null);
  const imageRef = useRef<HTMLImageElement>(null);
  const fitImageRef = useRef<() => void>(() => undefined);
  const panStart = useRef<{ point: Point; pan: Point } | null>(null);
  const touchStart = useRef<{ x: number; y: number; pan: Point } | null>(null);
  const pinchStart = useRef<{ distance: number; percent: number } | null>(null);
  const lastTap = useRef<{ at: number; point: Point } | null>(null);
  const announceTimer = useRef<number | undefined>(undefined);
  const [announcement, setAnnouncement] = useState("");
  useKeysAfterStep(stageRef, node.id);

  const fitNaturalImage = useCallback((size: Point) => {
    const picture = pictureRef.current;
    if (!picture || !size.x || !size.y) return;
    const available = stageSize(picture, countSpace);
    if (!available.x || !available.y) return;
    const value = Math.min(800, Math.min(available.x / size.x, available.y / size.y) * 100);
    userZoomed.current = false;
    setFit(value);
    setPercent(value);
    setPan({ x: 0, y: 0 });
  }, [countSpace]);
  const linkURL = view.status === "ready" ? view.link?.url : undefined;

  useLayoutEffect(() => {
    const image = imageRef.current;
    const size = image?.complete && image.naturalWidth ? { x: image.naturalWidth, y: image.naturalHeight } : { x: 0, y: 0 };
    setFailed(null);
    setLoadedId(null);
    setNatural(size);
    setPan({ x: 0, y: 0 });
    setCommentsOpen(false);
    userZoomed.current = false;
    setPercent(100);
    setFit(100);
    if (size.x && size.y) fitNaturalImage(size);
  }, [node.id]);
  useEffect(() => {
    if (!linkURL) return;
    const frame = window.requestAnimationFrame(() => {
      const image = imageRef.current;
      if (image?.complete && image.naturalWidth) {
        const size = { x: image.naturalWidth, y: image.naturalHeight };
        setNatural(size);
        setLoadedId(node.id);
        fitNaturalImage(size);
      }
    });
    return () => window.cancelAnimationFrame(frame);
  }, [node.id, linkURL, fitNaturalImage]);
  useEffect(() => {
    const mq = window.matchMedia("(max-width: 599px)");
    const change = () => setPhone(mq.matches);
    mq.addEventListener("change", change);
    return () => mq.removeEventListener("change", change);
  }, []);
  useEffect(() => {
    if (!stageRef.current || !natural.x || !natural.y) return;
    const calculate = () => {
      const picture = pictureRef.current;
      if (!picture) return;
      const size = stageSize(picture, countSpace);
      if (!size.x || !size.y) return;
      const value = Math.min(800, Math.min(size.x / natural.x, size.y / natural.y) * 100);
      setFit(value);
      if (userZoomed.current) setPercent((current) => clamp(current, Math.min(value, 10), 800));
      else setPercent(value);
      setPan((current) => panClamp(current, { x: natural.x * (percent / 100), y: natural.y * (percent / 100) }, size));
    };
    const observer = new ResizeObserver(calculate);
    observer.observe(stageRef.current);
    if (pictureRef.current) observer.observe(pictureRef.current);
    calculate();
    return () => observer.disconnect();
  }, [natural, commentsOpen, phone, fit, percent, countSpace]);
  useEffect(() => {
    const changed = () => setFullScreen(document.fullscreenElement === stageRef.current);
    document.addEventListener("fullscreenchange", changed);
    return () => document.removeEventListener("fullscreenchange", changed);
  }, []);
  useEffect(() => {
    const escape = (e: KeyboardEvent) => {
      if (!stageRef.current) return;
      if (e.key === "Tab" && phone && commentsOpen && e.target instanceof HTMLElement && e.target.closest(".lightbox-comments-sheet") && e.target.hasAttribute("data-sentinel")) {
        e.preventDefault();
        e.stopPropagation();
        document.querySelector<HTMLButtonElement>(".lightbox-comment")?.focus();
        return;
      }
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      if (document.fullscreenElement === stageRef.current || fullScreen) void document.exitFullscreen();
      else if (commentsOpen) {
        setCommentsOpen(false);
        document.querySelector<HTMLButtonElement>(".lightbox-comment")?.focus();
      } else onClose();
    };
    document.addEventListener("keydown", escape, true);
    return () => document.removeEventListener("keydown", escape, true);
  }, [commentsOpen, fullScreen, onClose, phone]);
  useEffect(() => () => window.clearTimeout(announceTimer.current), []);

  // The 1024 px thumbnail of the node shows until its original loads. Once the original has loaded, the previous and next
  // images are asked for too (at most 2 kept), so a step shows a picture at once. A watch stops, and revokes its address,
  // when its node is no longer wanted or the viewer closes.
  const shown = view.status === "loading" || view.status === "ready";
  // Each wanted entry is the id and the checksum, tab-separated: the checksum versions the address, so the browser keeps the picture.
  const entry = (n: Node) => `${n.id}\t${n.sha256 ?? ""}`;
  const neighbours = [previous, next].flatMap((i) => (i !== undefined && items[i] && hasPlaceholder(items[i]!) ? [items[i]!] : []));
  const wanted = [
    ...(shown && hasPlaceholder(node) ? [entry(node)] : []),
    ...(shown ? neighbours.filter((n) => loadedId === node.id || watches.current.has(n.id)).map(entry) : []),
  ];
  const wantedKey = wanted.join("\n");
  useEffect(() => {
    const want = new Map((wantedKey === "" ? [] : wantedKey.split("\n")).map((e) => e.split("\t") as [string, string]));
    for (const [id, stop] of watches.current) {
      if (want.has(id)) continue;
      stop();
      watches.current.delete(id);
      setThumbs((m) => { if (!(id in m)) return m; const { [id]: _gone, ...rest } = m; return rest; });
    }
    for (const [id, version] of want) {
      if (watches.current.has(id)) continue;
      const put = (src: string) => setThumbs((m) => ({ ...m, [id]: src }));
      watches.current.set(id, watchThumbnail(thumbnailPath(id, PLACEHOLDER_SIZE, version), { image: put, redirect: (src, done) => { put(src); done(); }, none: () => undefined }));
    }
  }, [wantedKey]);
  useEffect(() => () => {
    for (const stop of watches.current.values()) stop();
    watches.current.clear();
  }, []);

  const fitImage = useCallback((point?: Point) => {
    const picture = pictureRef.current;
    if (!picture || !natural.x || !natural.y) return;
    const size = stageSize(picture, countSpace);
    const value = Math.min(800, Math.min(size.x / natural.x, size.y / natural.y) * 100);
    userZoomed.current = false;
    setFit(value);
    setPercent(value);
    setPan(point ? zoomAt(point, pan, percent / 100, value / 100, { x: size.x / 2, y: size.y / 2 }) : { x: 0, y: 0 });
    window.clearTimeout(announceTimer.current);
    announceTimer.current = window.setTimeout(() => setAnnouncement(t("files.preview.zoomLevel", { n: Math.round(value) })), 180);
  }, [natural, pan, percent, t, countSpace]);
  fitImageRef.current = () => fitImage();

  function setZoom(nextPercent: number, point?: Point) {
    userZoomed.current = true;
    const picture = pictureRef.current;
    const floor = Math.min(fit, 10);
    const target = clamp(nextPercent, floor, 800);
    const size = picture ? stageSize(picture, countSpace) : null;
    if (point && size) setPan((current) => panClamp(zoomAt(point, current, percent / 100, target / 100, { x: size.x / 2, y: size.y / 2 }), { x: natural.x * target / 100, y: natural.y * target / 100 }, size));
    else setPan((current) => size ? panClamp(current, { x: natural.x * target / 100, y: natural.y * target / 100 }, size) : current);
    setPercent(target);
    window.clearTimeout(announceTimer.current);
    announceTimer.current = window.setTimeout(() => setAnnouncement(t("files.preview.zoomLevel", { n: Math.round(target) })), 180);
  }
  function toggleDoubleZoom(point: Point) {
    if (Math.abs(percent - fit) < 1) setZoom(100, point);
    else fitImage(point);
  }

  const rtl = () => document.documentElement.dir === "rtl";
  function step(target: number | undefined) { if (target !== undefined) onIndex(target); }
  async function toggleFullScreen() {
    if (document.fullscreenElement === stageRef.current) await document.exitFullscreen().catch(() => undefined);
    else await stageRef.current?.requestFullscreen?.().catch(() => undefined);
  }
  function keydown(e: ReactKeyboardEvent) {
    if (e.target instanceof HTMLElement && e.target.closest(".lightbox-comments")) return;
    if (e.target instanceof HTMLElement && e.target.closest("input, textarea, select, [contenteditable='true']")) return;
    if (e.key === "f" || e.key === "F") { e.preventDefault(); void toggleFullScreen(); return; }
    if (e.key === "0") { e.preventDefault(); fitImage(); return; }
    if (e.key === "+" || e.key === "=") { e.preventDefault(); setZoom(nextStep(percent)); return; }
    if (e.key === "-") { e.preventDefault(); setZoom(prevStep(percent, Math.min(fit, 10))); return; }
    if (percent > fit + 0.1 && e.key.startsWith("Arrow")) {
      e.preventDefault();
      const picture = pictureRef.current;
      if (picture) setPan((p) => panClamp({
        x: p.x + (e.key === "ArrowLeft" ? (rtl() ? 40 : -40) : e.key === "ArrowRight" ? (rtl() ? -40 : 40) : 0),
        y: p.y + (e.key === "ArrowUp" ? 40 : e.key === "ArrowDown" ? -40 : 0),
      }, { x: natural.x * percent / 100, y: natural.y * percent / 100 }, stageSize(picture, countSpace)));
      return;
    }
    const forward = rtl() ? "ArrowLeft" : "ArrowRight";
    const back = rtl() ? "ArrowRight" : "ArrowLeft";
    if (percent <= fit + 0.1 && e.key === forward) { e.preventDefault(); step(next); }
    else if (percent <= fit + 0.1 && e.key === back) { e.preventDefault(); step(previous); }
  }
  function wheel(e: WheelEvent) {
    e.preventDefault();
    const rect = pictureRef.current?.getBoundingClientRect();
    if (!rect) return;
    setZoom(percent * Math.exp(-e.deltaY * 0.001), { x: e.clientX - rect.left, y: e.clientY - rect.top });
  }
  useEffect(() => {
    const picture = pictureRef.current;
    if (!picture) return;
    picture.addEventListener("wheel", wheel, { passive: false });
    return () => picture.removeEventListener("wheel", wheel);
  }, [percent, fit, natural, pan]);
  function pointerDown(e: React.PointerEvent<HTMLDivElement>) {
    if (percent <= fit + 0.1 || e.button !== 0) return;
    panStart.current = { point: { x: e.clientX, y: e.clientY }, pan };
    e.currentTarget.setPointerCapture(e.pointerId);
  }
  function pointerMove(e: React.PointerEvent<HTMLDivElement>) {
    const start = panStart.current;
    const picture = pictureRef.current;
    if (!start || !picture) return;
    setPan(panClamp({ x: start.pan.x + e.clientX - start.point.x, y: start.pan.y + e.clientY - start.point.y }, { x: natural.x * percent / 100, y: natural.y * percent / 100 }, stageSize(picture, countSpace)));
  }
  function touchstart(e: ReactTouchEvent<HTMLDivElement>) {
    if (e.touches.length === 2) {
      const a = e.touches[0]; const b = e.touches[1];
      if (a && b) pinchStart.current = { distance: distance({ x: a.clientX, y: a.clientY }, { x: b.clientX, y: b.clientY }), percent };
      touchStart.current = null;
      return;
    }
    const p = e.touches[0];
    touchStart.current = p ? { x: p.clientX, y: p.clientY, pan } : null;
  }
  function touchmove(e: ReactTouchEvent<HTMLDivElement>) {
    const start = pinchStart.current;
    if (start && e.touches.length === 2) {
      e.preventDefault();
      const a = e.touches[0]; const b = e.touches[1]; const rect = pictureRef.current?.getBoundingClientRect();
      if (a && b && rect) setZoom(start.percent * distance({ x: a.clientX, y: a.clientY }, { x: b.clientX, y: b.clientY }) / start.distance, { x: (a.clientX + b.clientX) / 2 - rect.left, y: (a.clientY + b.clientY) / 2 - rect.top });
      return;
    }
    const drag = touchStart.current; const p = e.touches[0]; const picture = pictureRef.current;
    if (drag && p && picture && percent > fit + 0.1) {
      e.preventDefault();
      setPan(panClamp({ x: drag.pan.x + p.clientX - drag.x, y: drag.pan.y + p.clientY - drag.y }, { x: natural.x * percent / 100, y: natural.y * percent / 100 }, stageSize(picture, countSpace)));
    }
  }
  function touchend(e: ReactTouchEvent<HTMLDivElement>) {
    if (e.touches.length < 2) pinchStart.current = null;
    const from = touchStart.current; const p = e.changedTouches[0]; touchStart.current = null;
    if (!from || !p) return;
    const dx = p.clientX - from.x;
    const dy = p.clientY - from.y;
    if (Math.abs(dx) < 12 && Math.abs(dy) < 12) {
      const rect = pictureRef.current?.getBoundingClientRect();
      const point = rect ? { x: p.clientX - rect.left, y: p.clientY - rect.top } : undefined;
      const now = Date.now();
      if (lastTap.current && now - lastTap.current.at < 350 && point) {
        toggleDoubleZoom(point);
        lastTap.current = null;
      } else lastTap.current = { at: now, point: point ?? { x: 0, y: 0 } };
      return;
    }
    if (Math.abs(dx) < SWIPE || Math.abs(dx) < Math.abs(dy)) return;
    if (percent <= fit + 0.1) step(dx < 0 !== rtl() ? next : previous);
  }
  function doubleTap(e: React.MouseEvent<HTMLDivElement>) {
    const rect = pictureRef.current?.getBoundingClientRect();
    if (!rect) return;
    const point = { x: e.clientX - rect.left, y: e.clientY - rect.top };
    const now = Date.now(); const last = lastTap.current; lastTap.current = { at: now, point };
    if (last && now - last.at < 350) toggleDoubleZoom(point);
  }
  function print() {
    document.documentElement.classList.add("lightbox-print");
    const remove = () => document.documentElement.classList.remove("lightbox-print");
    window.addEventListener("afterprint", remove, { once: true });
    window.print();
  }

  const imageStyle: React.CSSProperties = natural.x ? {
    width: natural.x * percent / 100, height: natural.y * percent / 100,
    transform: `translate(calc(-50% + ${pan.x}px), calc(-50% + ${pan.y - countSpace / 2}px))`,
  } : {};
  // Until the original has loaded, a partial picture must not paint over the placeholder. A hidden img still loads.
  const placeholderShown = shown && failed !== node.id && loadedId !== node.id && Boolean(thumbs[node.id]);
  if (placeholderShown && !natural.x) imageStyle.visibility = "hidden";
  const moreItems = [
    ...(canDownload ? [{ key: "print", label: t("files.preview.print"), icon: <Printer size={16} aria-hidden="true" />, onClick: print }] : []),
    { key: "minus", label: t("files.preview.zoomOut"), icon: <Minus size={16} aria-hidden="true" />, onClick: () => setZoom(prevStep(percent, Math.min(fit, 10))) },
    { key: "plus", label: t("files.preview.zoomIn"), icon: <Plus size={16} aria-hidden="true" />, onClick: () => setZoom(nextStep(percent)) },
  ];

  return (
    <Modal open footer={null} closable={false} maskClosable={false} keyboard={false} onCancel={onClose}
      afterOpenChange={(open) => {
        if (open) {
          stageRef.current?.focus({ preventScroll: true });
          // A zoom made while the viewer opened is kept: the refit is for a picture still at its first fit. Each open mounts
          // the viewer afresh and each picture clears userZoomed (the layout effect on node.id), so no earlier zoom stops it.
          window.requestAnimationFrame(() => window.requestAnimationFrame(() => {
            if (!userZoomed.current) fitImageRef.current();
          }));
        }
      }}
      width="100%" rootClassName="lightbox" style={{ top: 0, margin: 0, maxWidth: "100%", paddingBlockEnd: 0 }}
      styles={{ wrapper: { overflow: "hidden" }, mask: { backgroundColor: "rgba(0, 0, 0, 0.9)" }, content: { height: "100dvh", padding: 0, overflow: "hidden", background: "transparent", boxShadow: "none" }, body: { padding: 0, height: "100%" }, header: { display: "none" } }}
      title={node.name} destroyOnHidden focusTriggerAfterClose={false} data-testid="preview">
      <div ref={stageRef} tabIndex={-1} className="lightbox-stage" onKeyDown={keydown} onTouchStart={touchstart} onTouchMove={touchmove} onTouchEnd={touchend}>
        <header className="lightbox-header">
          <div className="lightbox-title"><IconButton className="lightbox-btn" label={t("files.preview.close")} popupHost={() => stageRef.current ?? document.body} icon={<X size={20} aria-hidden="true" />} onClick={onClose} />
            <FileImage size={20} aria-hidden="true" /><bdi className="lightbox-name" title={node.name}>{node.name}</bdi></div>
          <div className="lightbox-controls">
            <div className="lightbox-toolbar" role="toolbar" aria-label={t("files.preview.toolbar")}>
              {canDownload && <IconButton className="lightbox-btn" label={t("files.act.download")} popupHost={() => stageRef.current ?? document.body} icon={<Download size={18} aria-hidden="true" />} onClick={onDownload} />}
              {canDownload && <IconButton className="lightbox-btn desktop-control" label={t("files.preview.print")} popupHost={() => stageRef.current ?? document.body} icon={<Printer size={18} aria-hidden="true" />} onClick={print} />}
              {document.fullscreenEnabled && <IconButton className="lightbox-btn" label={fullScreen ? t("files.preview.exitFullscreen") : t("files.preview.fullscreen")} popupHost={() => stageRef.current ?? document.body} icon={fullScreen ? <Minimize size={18} aria-hidden="true" /> : <Maximize size={18} aria-hidden="true" />} onClick={() => void toggleFullScreen()} />}
              <span className="lightbox-divider" aria-hidden="true" />
              <IconButton className="lightbox-btn desktop-control" label={t("files.preview.zoomOut")} popupHost={() => stageRef.current ?? document.body} icon={<Minus size={18} aria-hidden="true" />} onClick={() => setZoom(prevStep(percent, Math.min(fit, 10)))} />
              <Tooltip title={t("files.preview.zoomFit")} getPopupContainer={() => stageRef.current ?? document.body}><button className="lightbox-zoom-level" aria-label={t("files.preview.zoomFit")} onClick={() => fitImage()}><bdi dir="ltr">{t("files.preview.zoomLevel", { n: Math.round(percent) })}</bdi></button></Tooltip>
              <IconButton className="lightbox-btn desktop-control" label={t("files.preview.zoomIn")} popupHost={() => stageRef.current ?? document.body} icon={<Plus size={18} aria-hidden="true" />} onClick={() => setZoom(nextStep(percent))} />
              <Dropdown menu={{ items: moreItems }} trigger={["click"]} getPopupContainer={() => stageRef.current ?? document.body} className="lightbox-more"><IconButton className="lightbox-btn" label={t("files.preview.more")} popupHost={() => stageRef.current ?? document.body} icon={<MoreHorizontal size={18} aria-hidden="true" />} /></Dropdown>
            </div>
            {commentsAllowed && commentsVisibleForNode(node) && <button className="lightbox-comment" aria-pressed={commentsOpen} onClick={() => setCommentsOpen((open) => !open)}><MessageCircle size={18} aria-hidden="true" />{t("files.preview.comment")}</button>}
          </div>
        </header>
        <div className={`lightbox-main${commentsOpen && !phone ? " lightbox-main--comments" : ""}${countSpace ? " lightbox-main--counted" : ""}`}>
          {images.length > 1 && <IconButton className="lightbox-btn lightbox-edge lightbox-prev" label={t("files.preview.prev")} popupHost={() => stageRef.current ?? document.body} disabled={previous === undefined} onClick={() => step(previous)} icon={<ChevronLeft className="icon-dir" size={24} aria-hidden="true" />} />}
          <div ref={pictureRef} className={`lightbox-picture${percent > fit + 0.1 ? " lightbox-picture--pannable" : ""}${countSpace ? " lightbox-picture--counted" : ""}`} onPointerDown={pointerDown} onPointerMove={pointerMove} onPointerUp={() => { panStart.current = null; }} onPointerCancel={() => { panStart.current = null; }} onDoubleClick={doubleTap}>
            {placeholderShown && <img key={`thumb-${node.id}`} className="lightbox-placeholder" src={thumbs[node.id]} alt="" aria-hidden="true" style={{ height: `calc(100% - ${countSpace}px)` }} draggable={false} />}
            {view.status === "loading" ? <p role="status">{t("files.preview.loading")}</p> : view.status === "restricted" ? <Alert type="info" role="status" message={t("files.err.downloadRestricted")} /> : view.status === "error" || view.status === "unsupported" || failed === node.id ? <Alert type="error" role="alert" message={t("error.generic")} /> : view.link ? <img key={node.id} ref={imageRef} src={view.link.url} alt={node.name} style={imageStyle} draggable={false} onLoad={(e) => { const size = { x: e.currentTarget.naturalWidth, y: e.currentTarget.naturalHeight }; setNatural(size); setLoadedId(node.id); fitNaturalImage(size); }} onError={() => setFailed(node.id)} /> : null}
            {images.length > 1 && <span className="lightbox-count" aria-live="polite">{t("files.preview.count", { n: position + 1, total: images.length })}</span>}
          </div>
          {images.length > 1 && <IconButton className="lightbox-btn lightbox-edge lightbox-next" label={t("files.preview.next")} popupHost={() => stageRef.current ?? document.body} disabled={next === undefined} onClick={() => step(next)} icon={<ChevronRight className="icon-dir" size={24} aria-hidden="true" />} />}
          {commentsAllowed && commentsVisibleForNode(node) && !phone && commentsOpen && <aside className="lightbox-comments" aria-label={t("files.preview.comment")}><IconButton className="lightbox-panel-close" label={t("files.details.close")} popupHost={() => stageRef.current ?? document.body} icon={<X size={18} aria-hidden="true" />} onClick={() => { setCommentsOpen(false); document.querySelector<HTMLButtonElement>(".lightbox-comment")?.focus(); }} /><SectionBoundary><Suspense fallback={null}><CommentsTabs nodeID={node.id} role={node.role} /></Suspense></SectionBoundary></aside>}
        </div>
        <span className="sr-only" aria-live="polite">{announcement}</span>
        {commentsAllowed && commentsVisibleForNode(node) && phone && <Drawer open={commentsOpen} placement="bottom" height="70%" maskClosable={false} destroyOnHidden rootClassName="lightbox-comments-sheet" onClose={() => { setCommentsOpen(false); document.querySelector<HTMLButtonElement>(".lightbox-comment")?.focus(); }} title={t("files.preview.comment")}><SectionBoundary><Suspense fallback={null}><CommentsTabs nodeID={node.id} role={node.role} /></Suspense></SectionBoundary></Drawer>}
      </div>
    </Modal>
  );
}
