// SPDX-License-Identifier: AGPL-3.0-or-later

import { makeBook } from './foliate-c5685743/view.js';
import { Overlayer } from './foliate-c5685743/overlayer.js';
import { compare as compareCFI } from './foliate-c5685743/epubcfi.js';

const parentOrigin = (() => {
  const raw = document.querySelector('meta[name="selfcloud-parent-origin"]')?.getAttribute('content') ?? '';
  if (!raw || raw === '__SELFCLOUD_READER_PARENT_ORIGIN__') return null;
  try {
    const url = new URL(raw);
    if ((url.protocol !== 'http:' && url.protocol !== 'https:') || url.username || url.password ||
        url.pathname !== '/' || url.search || url.hash || url.origin !== raw) return null;
    return url.origin;
  } catch {
    return null;
  }
})();

const view = document.querySelector('foliate-view');
const send = (message) => {
  if (parentOrigin) window.parent.postMessage(message, parentOrigin);
};
const MAX_TOC_ITEMS = 2000;
const MAX_TOC_DEPTH = 6;
const EPUB_NS = 'http://www.w3.org/1999/xhtml';
const annotationColors = { yellow: '#f2c94c', green: '#65bd78', blue: '#62a6e8', pink: '#e889b0' };
const annotations = new Map();
const annotationSections = new Map();
let selectionTimer = null;
let lastSelection = '';

function annotationShape(item) {
  return item !== null && typeof item === 'object' && exactShape(item, ['id', 'locator', 'color']) &&
    boundedString(item.id, 40) && /^ann_[0-9a-hjkmnp-tv-z]{26}$/.test(item.id) &&
    boundedString(item.locator, 1024) && typeof item.color === 'string' && Object.hasOwn(annotationColors, item.color);
}

function frameRect(rect, doc) {
  let x = rect.x, y = rect.y;
  let win = doc.defaultView;
  while (win && win !== window) {
    const frame = win.frameElement;
    if (!frame) break;
    const box = frame.getBoundingClientRect();
    x += box.left; y += box.top;
    win = frame.ownerDocument?.defaultView;
  }
  return { x, y, width: rect.width, height: rect.height };
}

function settleSelection(doc, index) {
  if (selectionTimer !== null) clearTimeout(selectionTimer);
  selectionTimer = setTimeout(() => {
    selectionTimer = null;
    const selection = doc.getSelection();
    if (!selection || selection.isCollapsed || !selection.rangeCount) { clearSelection(); return; }
    const range = selection.getRangeAt(0);
    const quote = selection.toString().replace(/\r\n?/g, '\n').replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f]/gu, '').trim().slice(0, 1000);
    if (!quote) return;
    const locator = view.getCFI(index, range);
    if (!boundedString(locator, 1024)) return;
    if ([...annotations.values()].some((item) => item.locator === locator)) {
      const existing = [...annotations.entries()].find(([, item]) => item.locator === locator);
      if (existing) send({ type: 'annotation-tap', id: existing[0], rect: frameRect(range.getBoundingClientRect(), doc) });
      return;
    }
    const rect = frameRect(range.getBoundingClientRect(), doc);
    const fingerprint = `${locator}\u0000${quote}\u0000${rect.x}:${rect.y}:${rect.width}:${rect.height}`;
    if (fingerprint === lastSelection) return;
    lastSelection = fingerprint;
    send({ type: 'selection', locator, quote, rect });
  }, 250);
}

function clearSelection() {
  if (selectionTimer !== null) clearTimeout(selectionTimer);
  selectionTimer = null;
  lastSelection = '';
  send({ type: 'selection-cleared' });
}

async function redrawAnnotations(items) {
  for (const item of annotations.values()) {
    try { await view.deleteAnnotation({ value: item.locator }); } catch { /* stale locator */ }
  }
  annotations.clear();
  annotationSections.clear();
  for (const item of items) annotations.set(item.id, item);
  const info = [];
  for (const item of items) {
    try {
      const resolved = await view.addAnnotation({ value: item.locator, color: item.color });
      if (Number.isInteger(resolved?.index)) annotationSections.set(item.id, resolved.index);
      const label = typeof resolved?.label === 'string' ? resolved.label.replace(/[\u0000-\u001f\u007f-\u009f]/gu, '').slice(0, 512) : '';
      info.push({ id: item.id, found: Boolean(resolved), label });
    } catch { info.push({ id: item.id, found: false, label: '' }); }
  }
  info.sort((a, b) => {
    const left = annotations.get(a.id)?.locator ?? '';
    const right = annotations.get(b.id)?.locator ?? '';
    try { return compareCFI(left, right); } catch { return left.localeCompare(right); }
  });
  send({ type: 'annotations-info', items: info });
}

function boundedString(value, max) {
  return typeof value === 'string' && value.length > 0 && value.length <= max && !/[\u0000-\u001f\u007f-\u009f]/u.test(value);
}

function settingsShape(value) {
  return value !== null && typeof value === 'object' && exactShape(value, ['theme', 'fontPercent', 'flow']) &&
    ['light', 'dark', 'sepia'].includes(value.theme) &&
    Number.isInteger(value.fontPercent) && value.fontPercent >= 80 && value.fontPercent <= 200 &&
    ['paginated', 'scrolled'].includes(value.flow);
}

function exactShape(value, keys) {
  return Object.keys(value).length === keys.length && keys.every((key) => Object.hasOwn(value, key));
}

function tocTree(items, depth = 1, total = { count: 0 }) {
  if (!Array.isArray(items) || depth > MAX_TOC_DEPTH) return [];
  const out = [];
  for (const item of items) {
    if (total.count >= MAX_TOC_ITEMS) break;
    if (!item || typeof item !== 'object') continue;
    total.count += 1;
    const label = typeof item.label === 'string' ? item.label.replace(/[\u0000-\u001f\u007f-\u009f]/gu, '').slice(0, 512) : '';
    const href = typeof item.href === 'string' ? item.href.slice(0, 2048) : '';
    out.push({ label, href, children: tocTree(item.subitems ?? item.children ?? [], depth + 1, total) });
  }
  return out;
}

function safeTitle(value) {
  if (typeof value === 'string') return value.slice(0, 1024);
  if (value && typeof value === 'object') {
    const first = Object.values(value).find((x) => typeof x === 'string');
    if (typeof first === 'string') return first.slice(0, 1024);
  }
  return 'Untitled';
}

function applySettings(settings) {
  if (!settingsShape(settings) || !view.renderer) return;
  view.renderer.setAttribute('flow', settings.flow);
  const themes = {
    light: { paper: '#ffffff', ink: '#1c1c1c', links: '#1756a9', scheme: 'light' },
    dark: { paper: '#161616', ink: '#e7e7e7', links: '#8ab4f8', scheme: 'dark' },
    sepia: { paper: '#f3ead8', ink: '#433522', links: '#75521b', scheme: 'light' },
  };
  const theme = themes[settings.theme];
  view.renderer.setStyles(`html { color-scheme: ${theme.scheme}; background: ${theme.paper} !important; color: ${theme.ink} !important; } body { background: ${theme.paper} !important; color: ${theme.ink} !important; font-size: ${settings.fontPercent}% !important; } a { color: ${theme.links} !important; }`);
}

function installChapterScriptBan(book) {
  const target = book?.transformTarget;
  if (!target || typeof target.addEventListener !== 'function') {
    const error = new Error('Chapter script protection is unavailable');
    error.name = 'UnsupportedTypeError';
    throw error;
  }
  target.addEventListener('data', (event) => {
    const detail = event.detail;
    if (!detail) return;
    const minimalSafeDocument = () => `<!doctype html><html xmlns="${EPUB_NS}"><head><meta http-equiv="Content-Security-Policy" content="script-src 'none'; object-src 'none'"></head><body>This chapter could not be shown.</body></html>`;
    // Manifest media types may carry parameters or any case; compare and parse only the bare lower-case type.
    const type = String(detail.type ?? '').split(';')[0].trim().toLowerCase();
    if (!['application/xhtml+xml', 'text/html'].includes(type)) {
      // A section of another type (an SVG or XML spine item) cannot carry the CSP meta element, so it is not shown.
      // Resources (stylesheets, images, fonts) keep passing: only a spine item's own href counts as a section.
      const isSection = typeof detail.name === 'string' && (book.sections ?? []).some((section) => section?.id === detail.name);
      if (isSection) {
        if (/^image\/(?:png|jpe?g|gif|webp|avif|bmp)$/.test(type)) {
          detail.type = type;
        } else {
          detail.type = 'application/xhtml+xml';
          detail.data = minimalSafeDocument();
        }
      }
      return;
    }
    detail.type = type;
    detail.data = Promise.resolve(detail.data).then(async (data) => {
      try {
        const source = data instanceof Blob ? await data.text() : data instanceof ArrayBuffer ? new TextDecoder().decode(data) : typeof data === 'string' ? data : null;
        if (source === null) return minimalSafeDocument();
        const parsed = new DOMParser().parseFromString(source, type);
        const head = parsed.head ?? parsed.getElementsByTagName('head')[0];
        if (parsed.getElementsByTagName('parsererror').length > 0 || !head) return minimalSafeDocument();
        for (const meta of parsed.querySelectorAll('meta[http-equiv]')) {
          if (meta.getAttribute('http-equiv')?.trim().toLowerCase() === 'refresh') meta.remove();
        }
        const policy = parsed.createElementNS(EPUB_NS, 'meta');
        policy.setAttribute('http-equiv', 'Content-Security-Policy');
        policy.setAttribute('content', "script-src 'none'; object-src 'none'");
        head.insertBefore(policy, head.firstChild);
        return new XMLSerializer().serializeToString(parsed);
      } catch {
        return minimalSafeDocument();
      }
    });
  });
}

function handleKeydown(event) {
  if (event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey) return;
  const rtl = view.book?.dir === 'rtl';
  const nextKeys = rtl ? ['ArrowLeft'] : ['ArrowRight'];
  const prevKeys = rtl ? ['ArrowRight'] : ['ArrowLeft'];
  if (nextKeys.includes(event.key) || event.key === 'PageDown' || event.key === ' ') {
    event.preventDefault();
    void turnNext();
  } else if (prevKeys.includes(event.key) || event.key === 'PageUp') {
    event.preventDefault();
    void turnPrevious();
  }
}

async function turnNext() {
  const renderer = view.renderer;
  const previousIndex = renderer?.primaryIndex;
  await view.next();
  if (!renderer || renderer.primaryIndex !== previousIndex || !renderer.atEnd) return;
  const sections = view.book?.sections ?? [];
  for (let index = Number.isInteger(previousIndex) ? previousIndex + 1 : 0; index < sections.length; index += 1) {
    if (sections[index]?.linear !== 'no') {
      await view.goTo(index);
      return;
    }
  }
}

async function turnPrevious() {
  const renderer = view.renderer;
  const previousIndex = renderer?.primaryIndex;
  await view.prev();
  if (!renderer || renderer.primaryIndex !== previousIndex || !renderer.atStart) return;
  const sections = view.book?.sections ?? [];
  for (let index = Number.isInteger(previousIndex) ? previousIndex - 1 : sections.length - 1; index >= 0; index -= 1) {
    if (sections[index]?.linear !== 'no') {
      if (typeof renderer.goTo === 'function') await renderer.goTo({ index, anchor: 1 });
      else await view.goTo(index);
      return;
    }
  }
}

view.addEventListener('relocate', (event) => {
  const detail = event.detail;
  const locator = detail?.cfi;
  const rawFraction = detail?.fraction;
  if (!boundedString(locator, 1024)) return;
  const fraction = Number.isFinite(rawFraction) ? Math.max(0, Math.min(1, rawFraction)) : 0;
  send({ type: 'relocate', locator, fraction, tocLabel: typeof detail?.tocItem?.label === 'string' ? detail.tocItem.label.slice(0, 512) : '' });
});
view.addEventListener('load', (event) => {
  event.detail.doc.addEventListener('keydown', handleKeydown);
});
view.addEventListener('external-link', (event) => {
  const href = event.detail?.href;
  if (!boundedString(href, 8192)) return;
  event.preventDefault();
  send({ type: 'link', href });
});
view.addEventListener('draw-annotation', (event) => {
  const color = annotationColors[event.detail?.annotation?.color] ?? annotationColors.yellow;
  event.detail.draw(Overlayer.highlight, { color });
});
view.addEventListener('create-overlay', (event) => {
  const index = event.detail?.index;
  for (const item of annotations.values()) {
    if (view.book?.sections?.[index] && (annotationSections.get(item.id) === undefined || annotationSections.get(item.id) === index)) {
      void view.addAnnotation({ value: item.locator, color: item.color })
        .then((resolved) => { if (Number.isInteger(resolved?.index)) annotationSections.set(item.id, resolved.index); })
        .catch(() => {});
    }
  }
});
view.addEventListener('show-annotation', (event) => {
  const value = event.detail?.value;
  const found = [...annotations.entries()].find(([, item]) => item.locator === value);
  if (!found) return;
  const { rect, range, index } = event.detail;
  const doc = range?.startContainer?.ownerDocument ?? range?.commonAncestorContainer?.ownerDocument;
  const box = rect ?? range?.getBoundingClientRect?.();
  if (!box || !doc) { send({ type: 'annotation-tap', id: found[0] }); return; }
  const primary = view.renderer?.getContents?.().find((content) => content.index === index);
  send({ type: 'annotation-tap', id: found[0], rect: frameRect(box, primary?.doc ?? doc) });
});
view.addEventListener('load', (event) => {
  const doc = event.detail?.doc;
  const index = event.detail?.index;
  if (!doc || !Number.isInteger(index)) return;
  const watch = (e) => {
    if (e.type === 'keyup' && e.key === 'Escape') { clearSelection(); return; }
    settleSelection(doc, index);
  };
  doc.addEventListener('pointerup', watch);
  doc.addEventListener('keyup', watch);
  doc.addEventListener('selectionchange', () => settleSelection(doc, index));
});

window.addEventListener('message', async (event) => {
  if (!parentOrigin || event.source !== window.parent || event.origin !== parentOrigin) return;
  const message = event.data;
  if (!message || typeof message !== 'object') return;
  if (message.type === 'open') {
    if (!exactShape(message, ['type', 'file', 'name', 'mime', 'locator', 'settings']) || !(message.file instanceof ArrayBuffer) || !boundedString(message.name, 255) ||
        typeof message.mime !== 'string' || message.mime.length > 128 ||
        !(message.locator === '' || boundedString(message.locator, 1024)) || !settingsShape(message.settings)) return;
    try {
      annotations.clear();
      annotationSections.clear();
      clearSelection();
      view.close();
      const file = new File([message.file], message.name, { type: message.mime });
      const book = await makeBook(file);
      installChapterScriptBan(book);
      await view.open(book);
      applySettings(message.settings);
      await view.init({ lastLocation: message.locator || undefined, showTextStart: !message.locator });
      send({ type: 'opened', title: safeTitle(view.book.metadata?.title), dir: view.book.dir === 'rtl' ? 'rtl' : 'ltr', toc: tocTree(view.book.toc ?? []) });
    } catch (error) {
      const unsupported = error?.name === 'UnsupportedTypeError' || error?.name === 'NotFoundError';
      send({ type: 'error', code: unsupported ? 'unsupported' : 'damaged' });
    }
    return;
  }
  if (message.type === 'annotations' && exactShape(message, ['type', 'items']) && Array.isArray(message.items) &&
      message.items.length <= 5000 && message.items.every(annotationShape)) {
    void redrawAnnotations(message.items).catch(() => {});
    return;
  }
  if (message.type === 'annotation-add' && exactShape(message, ['type', 'item']) && annotationShape(message.item)) {
    annotations.set(message.item.id, message.item);
    annotationSections.delete(message.item.id);
    void view.addAnnotation({ value: message.item.locator, color: message.item.color })
      .then((resolved) => { if (Number.isInteger(resolved?.index)) annotationSections.set(message.item.id, resolved.index); })
      .catch(() => {});
    return;
  }
  if (message.type === 'annotation-remove' && exactShape(message, ['type', 'id']) && typeof message.id === 'string' && /^ann_[0-9a-hjkmnp-tv-z]{26}$/.test(message.id)) {
    const item = annotations.get(message.id);
    if (item) void view.deleteAnnotation({ value: item.locator }).catch(() => {});
    annotations.delete(message.id);
    annotationSections.delete(message.id);
    return;
  }
  if (message.type === 'annotation-show' && exactShape(message, ['type', 'id']) && typeof message.id === 'string' && /^ann_[0-9a-hjkmnp-tv-z]{26}$/.test(message.id)) {
    const item = annotations.get(message.id);
    if (item) void view.showAnnotation({ value: item.locator }).catch(() => {});
    return;
  }
  if (message.type === 'clear-selection' && exactShape(message, ['type'])) {
    for (const content of view.renderer?.getContents?.() ?? []) content.doc?.getSelection()?.removeAllRanges();
    lastSelection = '';
    return;
  }
  if (message.type === 'next' && exactShape(message, ['type'])) void turnNext();
  else if (message.type === 'prev' && exactShape(message, ['type'])) void turnPrevious();
  else if (message.type === 'goto' && exactShape(message, ['type', 'href']) && boundedString(message.href, 4096)) void view.goTo(message.href, { focus: true });
  else if (message.type === 'settings' && exactShape(message, ['type', 'settings']) && settingsShape(message.settings)) applySettings(message.settings);
});

send({ type: 'ready' });
