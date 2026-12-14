// SPDX-License-Identifier: AGPL-3.0-or-later

import { makeBook } from './foliate-c5685743/view.js';

const parentOrigin = (() => {
  const raw = new URLSearchParams(location.search).get('parent') ?? '';
  if (!raw) return null;
  try {
    const url = new URL(raw);
    if ((url.protocol !== 'http:' && url.protocol !== 'https:') || url.username || url.password ||
        url.pathname !== '/' || url.search || url.hash || url.origin !== raw) return null;
    if (document.referrer && new URL(document.referrer).origin !== url.origin) return null;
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
    const label = typeof item.label === 'string' ? item.label.slice(0, 512) : '';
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
    if (!detail || !['application/xhtml+xml', 'text/html'].includes(detail.type)) return;
    detail.data = Promise.resolve(detail.data).then(async (data) => {
      const minimalSafeDocument = () => `<!doctype html><html xmlns="${EPUB_NS}"><head><meta http-equiv="Content-Security-Policy" content="script-src 'none'; object-src 'none'"></head><body>This chapter could not be shown.</body></html>`;
      try {
        const source = data instanceof Blob ? await data.text() : data instanceof ArrayBuffer ? new TextDecoder().decode(data) : typeof data === 'string' ? data : null;
        if (source === null) return minimalSafeDocument();
        const parsed = new DOMParser().parseFromString(source, detail.type);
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

window.addEventListener('message', async (event) => {
  if (!parentOrigin || event.source !== window.parent || event.origin !== parentOrigin) return;
  const message = event.data;
  if (!message || typeof message !== 'object') return;
  if (message.type === 'open') {
    if (!exactShape(message, ['type', 'file', 'name', 'mime', 'locator', 'settings']) || !(message.file instanceof ArrayBuffer) || !boundedString(message.name, 255) ||
        typeof message.mime !== 'string' || message.mime.length > 128 ||
        !(message.locator === '' || boundedString(message.locator, 1024)) || !settingsShape(message.settings)) return;
    try {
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
  if (message.type === 'next' && exactShape(message, ['type'])) void turnNext();
  else if (message.type === 'prev' && exactShape(message, ['type'])) void turnPrevious();
  else if (message.type === 'goto' && exactShape(message, ['type', 'href']) && boundedString(message.href, 4096)) void view.goTo(message.href, { focus: true });
  else if (message.type === 'settings' && exactShape(message, ['type', 'settings']) && settingsShape(message.settings)) applySettings(message.settings);
});

send({ type: 'ready' });
