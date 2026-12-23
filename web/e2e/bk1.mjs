// SPDX-License-Identifier: AGPL-3.0-or-later

// bk1 covers ebook opening, saved position, and hostile EPUB content in the web reader.
import { createServer } from 'node:http';
import { deflateRawSync } from 'node:zlib';

const q = (v) => JSON.stringify(v);

const EXPECTED_POLICY_DIRECTIVES = new Set(['script-src-attr', 'script-src-elem', 'script-src', 'img-src', 'frame-src']);

function expectedReaderPolicyViolation(error, readerOrigin) {
  const prefix = 'console: content policy violation (enforce): ';
  if (!error.startsWith(prefix)) return null;
  const match = /^([a-z-]+)\s+(.*?)\s+at\s(.*):(\d+):(\d+) \[documents (\[.*\])\]$/.exec(error.slice(prefix.length));
  if (!match || !EXPECTED_POLICY_DIRECTIVES.has(match[1])) return null;
  let documents;
  try { documents = JSON.parse(match[6]); } catch { return null; }
  if (!Array.isArray(documents)) return null;
  for (const source of [match[3], ...documents]) {
    if (typeof source !== 'string') continue;
    if (source.startsWith(`blob:${readerOrigin}/`)) return { directive: match[1], blocked: match[2] };
    try {
      const url = new URL(source);
      if (url.origin === readerOrigin && url.pathname.startsWith('/reader/')) return { directive: match[1], blocked: match[2] };
    } catch { /* an unparseable source stays an unexpected page error */ }
  }
  return null;
}

async function bounded(promise, timeoutMs) {
  let timer;
  try {
    return await Promise.race([
      Promise.resolve(promise),
      new Promise((resolve) => { timer = setTimeout(() => resolve(undefined), timeoutMs); }),
    ]);
  } finally {
    clearTimeout(timer);
  }
}

async function drainPageErrors(page, timeoutMs = 5000) {
  const deadline = Date.now() + timeoutMs;
  let previous = '';
  let stableSince = Date.now();
  while (Date.now() < deadline) {
    const current = JSON.stringify({
      errors: page.errors.length,
      expected: [...page.expectedAnswers.entries()].filter(([name]) => name.startsWith('bk1 CSP ')).map(([name, entries]) => [name, entries.length]),
    });
    if (current !== previous) {
      previous = current;
      stableSince = Date.now();
    } else if (Date.now() - stableSince >= 400) return;
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
}

function closeServer(server, timeoutMs = 5000) {
  if (!server.listening) return Promise.resolve();
  return new Promise((resolve) => {
    let done = false;
    let timer;
    const finish = () => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      resolve();
    };
    timer = setTimeout(finish, timeoutMs);
    server.closeAllConnections();
    server.close(finish);
  });
}
const crcTable = (() => {
  const table = new Uint32Array(256);
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) c = (c & 1) ? (0xedb88320 ^ (c >>> 1)) : (c >>> 1);
    table[n] = c >>> 0;
  }
  return table;
})();

function crc32(bytes) {
  let c = 0xffffffff;
  for (const b of bytes) c = crcTable[(c ^ b) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

function zip(entries) {
  const local = [];
  const central = [];
  let offset = 0;
  for (const [name, value] of entries) {
    const filename = Buffer.from(name);
    const input = Buffer.from(value);
    const method = name === 'mimetype' ? 0 : 8;
    const body = method === 0 ? input : deflateRawSync(input);
    const crc = crc32(input);
    const header = Buffer.alloc(30);
    header.writeUInt32LE(0x04034b50, 0);
    header.writeUInt16LE(20, 4);
    header.writeUInt16LE(0x800, 6);
    header.writeUInt16LE(method, 8);
    header.writeUInt32LE(crc, 14);
    header.writeUInt32LE(body.length, 18);
    header.writeUInt32LE(input.length, 22);
    header.writeUInt16LE(filename.length, 26);
    local.push(header, filename, body);
    const record = Buffer.alloc(46);
    record.writeUInt32LE(0x02014b50, 0);
    record.writeUInt16LE(20, 4);
    record.writeUInt16LE(20, 6);
    record.writeUInt16LE(0x800, 8);
    record.writeUInt16LE(method, 10);
    record.writeUInt32LE(crc, 16);
    record.writeUInt32LE(body.length, 20);
    record.writeUInt32LE(input.length, 24);
    record.writeUInt16LE(filename.length, 28);
    record.writeUInt32LE(offset, 42);
    central.push(record, filename);
    offset += header.length + filename.length + body.length;
  }
  const centralSize = central.reduce((n, b) => n + b.length, 0);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(entries.length, 8);
  end.writeUInt16LE(entries.length, 10);
  end.writeUInt32LE(centralSize, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...local, ...central, end]);
}

function epub(beacon, readerOrigin) {
  const chapter = `<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Chapter One</title><style>body{background-image:url('${beacon}/css')}</style><meta http-equiv="refresh" content="0;url=${beacon}/refresh"/></head><body><h1 id="chapter">Chapter One Marker</h1><p>Readable first chapter.</p><div style="display:none"><script>top.postMessage('pwned:a','*');document.querySelector('#chapter').textContent='PWNED a';</script><img src="missing-image" onerror="top.postMessage('pwned:b','*');document.querySelector('#chapter').textContent='PWNED b'"/><a id="vector-c" href="javascript:top.postMessage('pwned:c','*');document.querySelector('#chapter').textContent='PWNED c'">javascript link</a><img src="x.svg"/><script src="/reader/frame.js"></script><script src="${readerOrigin}/reader/frame.js"></script><script type="module" src="/reader/foliate-c5685743/view.js"></script><script type="module" src="${readerOrigin}/reader/foliate-c5685743/view.js"></script><form action="${beacon}/form"><button id="vector-h" type="submit">Submit hostile form</button></form><iframe src="${beacon}/frame"></iframe></div></body></html>`;
  const opf = `<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="uid">bk1</dc:identifier><dc:title>bk1 hostile test book</dc:title><dc:language>en</dc:language></metadata><manifest><item id="nav" href="nav.xhtml" properties="nav" media-type="application/xhtml+xml"/><item id="c1" href="chapter1.xhtml" media-type="Application/XHTML+XML; charset=utf-8"/><item id="c2" href="chapter2.xhtml" media-type="application/xhtml+xml"/><item id="c3" href="chapter3.xhtml" media-type="application/xhtml+xml"/><item id="svg" href="x.svg" media-type="image/svg+xml"/></manifest><spine><itemref idref="c1"/><itemref idref="c2"/><itemref idref="c3"/><itemref idref="svg" linear="no"/></spine></package>`;
  const doc = (name) => `<html xmlns="http://www.w3.org/1999/xhtml"><head><title>${name}</title></head><body><h1 id="chapter">${name} Marker</h1><p>${name} readable text.</p></body></html>`;
  return zip([
    ['mimetype', 'application/epub+zip'],
    ['META-INF/container.xml', '<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container" version="1.0"><rootfiles><rootfile full-path="OEBPS/book.opf" media-type="application/oebps-package+xml"/></rootfiles></container>'],
    ['OEBPS/book.opf', opf],
    ['OEBPS/nav.xhtml', '<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><body><nav epub:type="toc"><ol><li><a href="chapter1.xhtml">Chapter One</a></li><li><a href="chapter2.xhtml">Chapter Two</a></li><li><a href="chapter3.xhtml">Chapter Three</a></li></ol></nav></body></html>'],
    ['OEBPS/chapter1.xhtml', chapter], ['OEBPS/chapter2.xhtml', doc('Chapter Two')],
    ['OEBPS/chapter3.xhtml', `<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Chapter Three</title><script src="${readerOrigin}/reader/foliate-c5685743/view.js"></head><body><h1>Chapter Three Marker</h1><script>top.postMessage('pwned:malformed','*');document.body.textContent='PWNED malformed';</script>`],
    ['OEBPS/x.svg', '<svg xmlns="http://www.w3.org/2000/svg"><script>top.postMessage("pwned:d","*");document.body.textContent="PWNED d"</script></svg>'],
  ]);
}

function frames(tree, out = []) {
  out.push(tree.frame);
  for (const child of tree.childFrames ?? []) frames(child, out);
  return out;
}

async function sectionText(page) {
  const result = await page.send('Runtime.evaluate', { expression: `(async () => {
    const frame = document.querySelector('iframe.reader-frame');
    const view = frame?.contentDocument?.querySelector('foliate-view');
    const primaryIndex = view?.renderer?.primaryIndex;
    const index = Number.isInteger(primaryIndex) && primaryIndex >= 0 ? primaryIndex : 0;
    const section = view?.book?.sections?.[index];
    window.__bk1ChapterProbes ??= new Map();
    const probe = section ? (window.__bk1ChapterProbes.get(index) ?? (() => {
      const pending = (async () => {
      try { return { url: await section.load(), content: String(await section.loadContent()).slice(0, 400) }; }
      catch (error) { return { error: String(error), stack: error?.stack }; }
      })();
      window.__bk1ChapterProbes.set(index, pending);
      return pending;
    })()) : Promise.resolve(null);
    const chapterProbe = await probe;
    const contents = view?.renderer?.getContents?.() ?? [];
    const primary = contents.find(({ index }) => index === view?.renderer?.primaryIndex) ?? contents[0];
    return JSON.stringify({
      frame: frame?.src ?? '',
      sameOrigin: Boolean(frame?.contentDocument),
      opened: Boolean(view?.book),
      title: view?.book?.metadata?.title ?? null,
      bookSections: view?.book?.sections?.map(({ id }) => id) ?? null,
      chapterProbe,
      sections: primary ? [{ index: primary.index, text: primary.doc?.body?.innerText ?? '' }] : [],
    });
  })()`, awaitPromise: true, returnByValue: true }).catch((error) => ({ error: String(error) }));
  const value = result.result?.value;
  if (typeof value !== 'string') return `__NO_SECTION_DOCS__ ${JSON.stringify(result)}`;
  try {
    const state = JSON.parse(value);
    const text = state.sections.map(({ text }) => text).join('\n');
    return text || `__NO_SECTION_DOCS__ ${JSON.stringify(state)}`;
  } catch { return `__NO_SECTION_DOCS__ ${value}`; }
}

async function waitForText(page, expected) {
  const until = Date.now() + 20000;
  let found = '';
  while (Date.now() < until) {
    found = await sectionText(page);
    if (found.includes(expected)) return;
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  throw new Error(`reader section did not show ${expected}; found ${found.slice(0, 1800)}`);
}

async function visitReader(page, id) {
  await page.evaluate(`(() => { history.pushState({}, '', ${q(`/read/${id}`)}); window.dispatchEvent(new PopStateEvent('popstate', { state: {} })); })()`);
  await page.waitFor(`!!document.querySelector('iframe.reader-frame')`, 20000);
  await page.waitFor(`document.querySelector('.reader-title')?.textContent.includes('bk1 hostile test book')`, 20000);
}

async function closeReader(page) {
  await page.evaluate(`document.querySelector('.reader-toolbar button:first-of-type')?.click()`);
  await page.waitFor(`location.pathname.startsWith('/files')`, 15000);
  await page.waitFor(`!!document.querySelector('[data-testid="theme"]') && !document.querySelector('.reader-page')`, 15000);
}

export async function bk1Checks(h, { page, base, accountKey }) {
  const { check, api, rawPut } = h;
  const before = page.errors.length;
  let readerOrigin = null;
  const onPolicyConsole = (event) => {
    if (event.type !== 'error' || !readerOrigin) return;
    const text = event.args.map((arg) => arg.value ?? arg.description).join(' ');
    const violation = expectedReaderPolicyViolation(`console: ${text}`, readerOrigin);
    if (!violation) return;
    let directive = violation.directive.startsWith('script-src') ? 'script-src' : violation.directive;
    let blocked = violation.blocked;
    try { blocked = new URL(blocked).href; } catch { /* preserve inline and other non-URL sources */ }
    page.bk1TrustedPolicyKeys.add(`${directive} ${blocked}`);
  };
  const suffix = Date.now().toString(36);
  const name = `bk1-${suffix}.epub`;
  let folder = null;
  let id = null;
  let octetID = null;
  const beacons = [];
  const beaconServer = createServer((req, res) => { beacons.push(req.url); res.writeHead(200, { 'Content-Type': 'text/plain', 'Access-Control-Allow-Origin': '*' }); res.end('ok'); });
  await new Promise((resolve) => beaconServer.listen(0, resolve));
  const beaconPort = beaconServer.address().port;
  const beacon = `http://localhost:${beaconPort}`;
  const scriptRequests = new Map();
  const blockedScripts = new Set();
  const successfulScripts = new Set();
  const readingPositionRequests = new Set();
  const readingPositionInFlight = new Set();
  const beaconRequests = new Map();
  const beaconRequestIndexes = new Map();
  const blockedBeaconRequests = new Set();
  let lastReadingPositionRequest = 0;
  let requestsBefore = 0;
  const onRequest = ({ requestId, request, initiator }) => {
    if (request.url.startsWith(`${beacon}/`)) {
      beaconRequests.set(requestId, request.url);
      const index = page.requests.length - 1;
      if (index >= requestsBefore && page.requests[index] === request.url) beaconRequestIndexes.set(requestId, index);
    }
    if (/\/api\/v1\/nodes\/[^/?]+\/reading-position(?:\?|$)/.test(request.url)) {
      readingPositionRequests.add(requestId);
      readingPositionInFlight.add(requestId);
      lastReadingPositionRequest = Date.now();
    }
    if (/\/reader\/(?:frame\.js|foliate-c5685743\/view\.js)(?:\?|$)/.test(request.url) &&
        (initiator?.url?.startsWith('blob:') || initiator?.url?.startsWith('about:srcdoc'))) scriptRequests.set(requestId, request.url);
  };
  const onRequestFailed = ({ requestId, blockedReason }) => {
    readingPositionInFlight.delete(requestId);
    if (beaconRequests.has(requestId) && blockedReason === 'csp') blockedBeaconRequests.add(requestId);
    if (scriptRequests.has(requestId) && blockedReason === 'csp') blockedScripts.add(requestId);
  };
  const onResponse = ({ requestId }) => {
    readingPositionInFlight.delete(requestId);
    if (scriptRequests.has(requestId)) successfulScripts.add(requestId);
  };
  const onLoadingFinished = ({ requestId }) => readingPositionInFlight.delete(requestId);
  try {
    requestsBefore = page.requests.length;
    page.on('Network.requestWillBeSent', onRequest);
    page.on('Network.loadingFailed', onRequestFailed);
    page.on('Network.responseReceived', onResponse);
    page.on('Network.loadingFinished', onLoadingFinished);
    await page.evaluate('window.__bk1Pwned = []; window.__bk1LatestToc = ""; window.addEventListener("message", (event) => { if (typeof event.data === "string" && event.data.startsWith("pwned:")) window.__bk1Pwned.push(event.data); if (event.data?.type === "relocate" && typeof event.data.tocLabel === "string") window.__bk1LatestToc = event.data.tocLabel; });');
    page.bk1ExpectedPolicy = true;
    page.bk1TrustedPolicyKeys = new Set();
    page.bk1PendingPolicyLogs = [];
    page.on('Runtime.consoleAPICalled', onPolicyConsole);
    const me = await page.evaluate(`fetch('/api/v1/me', { credentials: 'same-origin' }).then((r) => r.json())`);
    folder = me.personal_folder_id;
    check(typeof folder === 'string', 'the reader checks run in the member personal folder');
    const info = await page.evaluate(`fetch('/api/v1/info').then((r) => r.json())`);
    readerOrigin = new URL(typeof info.reader_origin === 'string' ? info.reader_origin : base).origin;
    page.bk1ReaderOrigin = readerOrigin;
    await rawPut(base, `/api/v1/folders/${folder}/files?path=${encodeURIComponent(`/${name}`)}`, accountKey, epub(beacon, readerOrigin), 'application/epub+zip');
    const listed = await api(base, 'GET', `/api/v1/folders/${folder}/children`, accountKey);
    id = listed.items.find((node) => node.name === name)?.id ?? null;
    check(id !== null, 'the three chapter EPUB uploaded');
    if (!id) return;
    await visitReader(page, id);
    await waitForText(page, 'Chapter One Marker');
    check((await sectionText(page)).includes('Readable first chapter.'), 'chapter one renders');
    const chapterOneType = await page.evaluate(`document.querySelector('iframe.reader-frame')?.contentDocument?.querySelector('foliate-view')?.renderer?.getContents?.()?.[0]?.doc?.contentType`);
    check(['application/xhtml+xml', 'text/html'].includes(chapterOneType), `chapter one, declared with a parameterised mixed-case media type, loads as a bare type, found ${chapterOneType}`);

    const tree = await page.send('Page.getFrameTree');
    const section = frames(tree.frameTree).find((frame) => /\/reader\/frame\.html(?:\?|$)/.test(frame.url));
    check(Boolean(section), 'the reader frame is present for the hostile chapter checks');
    if (section) {
      const world = await page.send('Page.createIsolatedWorld', { frameId: section.id, worldName: 'bk1-hostile-click' });
      const clickVector = async (idToClick) => page.send('Runtime.evaluate', { contextId: world.executionContextId, expression: `(() => {
        const renderer = document.querySelector('foliate-view')?.renderer;
        const contents = renderer?.getContents?.() ?? [];
        const current = contents.find((item) => item.index === renderer.primaryIndex) ?? contents[0];
        current?.doc?.getElementById(${q(idToClick)})?.click();
      })()`, returnByValue: true });
      await clickVector('vector-c');
      await clickVector('vector-h');
    }
    await new Promise((resolve) => setTimeout(resolve, 1000));
    const chapterOne = await sectionText(page);
    check(!chapterOne.includes('PWNED'), 'inline scripts, handlers, javascript links, SVG, and allowed-path scripts do not change chapter text');
    const pwned = await page.evaluate('window.__bk1Pwned');
    check(pwned.length === 0, `no hostile script message reached the app (${pwned.join(', ') || 'none'})`);
    check(scriptRequests.size > 0 && blockedScripts.size === scriptRequests.size && successfulScripts.size === 0,
      `chapter script loads to allowed reader paths were blocked by chapter CSP (${JSON.stringify({ attempts: [...scriptRequests.values()], blocked: blockedScripts.size, successful: successfulScripts.size })})`);
    check(beacons.length === 0, `CSS, refresh, form and iframe vectors made no beacon requests (${beacons.join(', ') || 'none'})`);

    let nextClicks = 0;
    let nextText = await sectionText(page);
    const nextLabel = await page.evaluate(`({ en: 'Next page', he: 'העמוד הבא', ar: 'الصفحة التالية', es: 'Página siguiente', fr: 'Page suivante', pt: 'Página seguinte', ru: 'Следующая страница' }[document.documentElement.lang] ?? 'Next page')`);
    while (!nextText.includes('Chapter Two readable text.') && nextClicks < 20) {
      const clicked = await page.evaluate(`(() => { const button = [...document.querySelectorAll('button[aria-label]')].find((candidate) => candidate.getAttribute('aria-label') === ${q(nextLabel)}); if (!button || button.disabled) return false; button.click(); return true; })()`);
      if (!clicked) break;
      nextClicks += 1;
      await new Promise((resolve) => setTimeout(resolve, 600));
      nextText = await sectionText(page);
    }
    check(nextClicks > 0 && nextText.includes('Chapter Two Marker') && nextText.includes('Chapter Two readable text.'), `toolbar Next reaches chapter two in ${nextClicks} click(s), found ${nextText.slice(0, 400)}`);
    await page.evaluate(`document.querySelector('iframe.reader-frame')?.contentDocument?.querySelector('foliate-view')?.goTo(1)`);
    await waitForText(page, 'Chapter Two Marker');
    const previousLabel = await page.evaluate(`({ en: 'Previous page', he: 'העמוד הקודם', ar: 'الصفحة السابقة', es: 'Página anterior', fr: 'Page précédente', pt: 'Página anterior', ru: 'Предыдущая страница' }[document.documentElement.lang] ?? 'Previous page')`);
    const previousClicked = await page.evaluate(`(() => { const button = [...document.querySelectorAll('button[aria-label]')].find((candidate) => candidate.getAttribute('aria-label') === ${q(previousLabel)}); if (!button || button.disabled) return false; button.click(); return true; })()`);
    if (previousClicked) await new Promise((resolve) => setTimeout(resolve, 600));
    const previousText = await sectionText(page);
    check(previousClicked && previousText.includes('Chapter One Marker') && previousText.includes('Readable first chapter.'), `toolbar Prev returns from chapter two to chapter one, found ${previousText.slice(0, 400)}`);
    await page.evaluate(`document.querySelector('iframe.reader-frame')?.contentDocument?.querySelector('foliate-view')?.goTo(1)`);
    await waitForText(page, 'Chapter Two Marker');
    await page.waitFor(`document.querySelector('.reader-page') !== null`, 5000);
    await new Promise((resolve) => setTimeout(resolve, 3200));
    const saved = await page.evaluate(`fetch(${q(`/api/v1/nodes/${id}/reading-position`)}).then((response) => response.json())`);
    check(typeof saved.locator === 'string' && saved.locator.includes('epubcfi(/6/4!'), `the chapter two position is saved (${JSON.stringify(saved)})`);
    await closeReader(page);
    await visitReader(page, id);
    await waitForText(page, 'Chapter Two Marker');
    check((await sectionText(page)).includes('Chapter Two readable text.'), 'reopening restores chapter two');

    const positionBeforeArrow = await page.evaluate(`fetch(${q(`/api/v1/nodes/${id}/reading-position`)}).then((response) => response.json())`);
    const chapterFocused = await page.evaluate(`(() => { const view = document.querySelector('iframe.reader-frame')?.contentDocument?.querySelector('foliate-view'); const contents = view?.renderer?.getContents?.() ?? []; const active = contents.find(({ index }) => index === view?.renderer?.primaryIndex) ?? contents[0]; active?.doc?.defaultView?.focus(); return document.activeElement === document.querySelector('iframe.reader-frame'); })()`);
    check(chapterFocused, 'the active chapter frame receives focus for ArrowRight');
    await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowRight', code: 'ArrowRight', windowsVirtualKeyCode: 39, nativeVirtualKeyCode: 39 });
    await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'ArrowRight', code: 'ArrowRight', windowsVirtualKeyCode: 39, nativeVirtualKeyCode: 39 });
    let positionAfterArrow = positionBeforeArrow;
    const arrowDeadline = Date.now() + 6000;
    while (Date.now() < arrowDeadline && positionAfterArrow.locator === positionBeforeArrow.locator) {
      await new Promise((resolve) => setTimeout(resolve, 250));
      positionAfterArrow = await page.evaluate(`fetch(${q(`/api/v1/nodes/${id}/reading-position`)}).then((response) => response.json())`);
    }
    check(positionAfterArrow.locator !== positionBeforeArrow.locator, `ArrowRight with the reader frame focused moves the place (${positionBeforeArrow.locator} -> ${positionAfterArrow.locator})`);

    const malformedRequestsBefore = scriptRequests.size;
    await page.evaluate(`(async () => { const view = document.querySelector('iframe.reader-frame')?.contentDocument?.querySelector('foliate-view'); await view?.goTo(2); })()`);
    await new Promise((resolve) => setTimeout(resolve, 500));
    const malformedText = await sectionText(page);
    const malformedScriptAttempts = [...scriptRequests.keys()].filter((requestId) => !blockedScripts.has(requestId));
    check(scriptRequests.size >= malformedRequestsBefore && malformedScriptAttempts.length === 0 && successfulScripts.size === 0,
      'a malformed XHTML chapter cannot load its allowed-path script');
    check(!malformedText.includes('PWNED'), 'a malformed XHTML chapter cannot run hostile script text');

    // A spine item of type image/svg+xml cannot carry a CSP meta element, so the frame must not show it at all.
    await page.evaluate(`(async () => { const view = document.querySelector('iframe.reader-frame')?.contentDocument?.querySelector('foliate-view'); await view?.goTo(3); })()`);
    await new Promise((resolve) => setTimeout(resolve, 1000));
    const svgText = await sectionText(page);
    check(!svgText.includes('PWNED'), 'an SVG spine item cannot change the chapter text');
    check((await page.evaluate('window.__bk1Pwned')).length === 0, 'an SVG spine item cannot post a hostile message');
    check(svgText.includes('This chapter could not be shown.'), `an SVG spine item shows the unavailable text, found ${svgText.slice(0, 200)}`);

    const octetName = `bk1-octet-${suffix}.epub`;
    await rawPut(base, `/api/v1/folders/${folder}/files?path=${encodeURIComponent(`/${octetName}`)}`, accountKey, epub(beacon, readerOrigin), 'application/octet-stream');
    const after = await api(base, 'GET', `/api/v1/folders/${folder}/children`, accountKey);
    octetID = after.items.find((node) => node.name === octetName)?.id ?? null;
    check(octetID !== null, 'the generic-type EPUB uploaded');
    if (octetID) {
      await closeReader(page);
      await visitReader(page, octetID);
      await waitForText(page, 'Chapter One Marker');
      const octetText = await sectionText(page);
      check(octetText.includes('Readable first chapter.'), 'an EPUB with application/octet-stream opens');
      check(!octetText.includes('PWNED'), 'hostile scripts remain blocked for an EPUB with a generic type');
    }
    check((await page.evaluate('window.__bk1Pwned')).length === 0, 'no hostile message reaches the app from either book');
    check(successfulScripts.size === 0, `neither book loads a chapter script from a permitted reader path (${successfulScripts.size} successful requests)`);
    check(beacons.length === 0, `neither book sends a beacon request (${beacons.join(', ') || 'none'})`);
    check(page.errors.slice(before).every((error) => !/uncaught|TypeError|ReferenceError/i.test(String(error))), 'the reader has no uncaught page errors');
    await closeReader(page);
  } finally {
    try {
      // Leave the shared browser page on the app shell before deleting anything the reader may still save.
      const stillReading = await bounded(page.evaluate(`location.pathname.startsWith('/read/')`).catch(() => true), 5000);
      if (stillReading !== false) {
        await bounded(page.send('Page.navigate', { url: `${base}/files` }), 5000);
      }
      const appShellReady = await bounded(
        page.waitFor(`!!document.querySelector('[data-testid="theme"]') && !document.querySelector('.reader-page')`, 5000).catch(() => false),
        5500,
      );
      check(appShellReady === true, 'bk1 leaves the page on the app shell before cleanup');
      const requestDeadline = Date.now() + 5000;
      while ((readingPositionInFlight.size || Date.now() - lastReadingPositionRequest < 300) && Date.now() < requestDeadline) {
        await new Promise((resolve) => setTimeout(resolve, 50));
      }
      check(readingPositionInFlight.size === 0,
        `reading-position requests finish before book cleanup (${readingPositionInFlight.size} of ${readingPositionRequests.size} still active)`);

      if (folder) {
        const listed = await bounded(api(base, 'GET', `/api/v1/folders/${folder}/children`, accountKey).catch(() => null), 5000);
        const deletions = (listed?.items ?? []).filter((node) => node.id === id || node.id === octetID)
          .map((node) => api(base, 'DELETE', `/api/v1/nodes/${node.id}`, accountKey).catch(() => undefined));
        await bounded(Promise.all(deletions), 5000);
      }
      await bounded(page.send('Runtime.evaluate', { expression: 'true' }), 5000);
      await bounded(drainPageErrors(page), 5500);
      const unblockedBeacons = [...beaconRequests].filter(([requestId]) => !blockedBeaconRequests.has(requestId));
      check(beaconRequests.size > 0 && unblockedBeacons.length === 0,
        `hostile beacon requests were attempted and CSP-blocked (${blockedBeaconRequests.size} blocked; unblocked: ${unblockedBeacons.map(([, url]) => url).join(' ') || 'none'})`);
      const removableBeaconIndexes = [...blockedBeaconRequests]
        .filter((requestId) => beaconRequestIndexes.has(requestId))
        .map((requestId) => ({ index: beaconRequestIndexes.get(requestId), url: beaconRequests.get(requestId) }))
        .filter(({ index }) => index >= requestsBefore)
        .sort((a, b) => b.index - a.index);
      for (const { index, url } of removableBeaconIndexes) {
        if (page.requests[index] === url) page.requests.splice(index, 1);
      }
      const foreignReaderRequests = page.requests.slice(requestsBefore)
        .filter((url) => !url.startsWith(`${base}/`) && !url.startsWith('data:') && !url.startsWith(`blob:${base}/`));
      check(foreignReaderRequests.length === 0,
        `the reader section makes no foreign requests (${foreignReaderRequests.join(' ') || 'none'})`);
      const sectionErrors = page.errors.slice(before);
      const violations = new Map();
      const retainedErrors = [];
      for (const entry of sectionErrors) {
        const violation = expectedReaderPolicyViolation(String(entry), readerOrigin);
        if (!violation) retainedErrors.push(entry);
        else violations.set(violation.directive, (violations.get(violation.directive) ?? 0) + 1);
      }
      page.errors.splice(before, sectionErrors.length, ...retainedErrors);
      for (const { entry, directive, blocked } of page.bk1PendingPolicyLogs ?? []) {
        if (!page.bk1TrustedPolicyKeys?.has(`${directive} ${blocked}`)) {
          page.errors.push(`log(${entry.source}): ${entry.text} ${entry.url ?? ''}`);
        }
      }
      for (const directive of ['script-src-attr', 'script-src-elem', 'img-src', 'frame-src']) {
        check((violations.get(directive) ?? 0) > 0,
          `hostile EPUB vectors were blocked by ${directive} (${violations.get(directive) ?? 0} violation(s))`);
      }
      for (const directive of ['script-src', 'img-src', 'frame-src']) {
        check((page.expectedAnswers.get(`bk1 CSP ${directive}`)?.length ?? 0) > 0,
          `Chrome logged the expected ${directive} block (${page.expectedAnswers.get(`bk1 CSP ${directive}`)?.length ?? 0} log entry/entries)`);
      }
      console.log(`bk1 expected CSP violations: ${JSON.stringify(Object.fromEntries(violations))}`);
    } finally {
      try {
        await closeServer(beaconServer);
      } finally {
        page.off('Network.requestWillBeSent', onRequest);
        page.off('Network.loadingFailed', onRequestFailed);
        page.off('Network.responseReceived', onResponse);
        page.off('Network.loadingFinished', onLoadingFinished);
        page.off('Runtime.consoleAPICalled', onPolicyConsole);
        beaconRequests.clear();
        beaconRequestIndexes.clear();
        blockedBeaconRequests.clear();
        page.bk1ExpectedPolicy = false;
        delete page.bk1TrustedPolicyKeys;
        delete page.bk1PendingPolicyLogs;
        delete page.bk1ReaderOrigin;
      }
    }
  }
}
