// SPDX-License-Identifier: AGPL-3.0-or-later
import { deflateRawSync } from 'node:zlib';

const q = (value) => JSON.stringify(value);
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
  for (const b of bytes) c = crcTable[(c ^ b) & 255] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}
function zip(entries) {
  const local = [], central = [];
  let offset = 0;
  for (const [name, value] of entries) {
    const filename = Buffer.from(name), input = Buffer.from(value);
    const method = name === 'mimetype' ? 0 : 8;
    const body = method === 0 ? input : deflateRawSync(input), crc = crc32(input);
    const header = Buffer.alloc(30);
    header.writeUInt32LE(0x04034b50, 0); header.writeUInt16LE(20, 4); header.writeUInt16LE(0x800, 6);
    header.writeUInt16LE(method, 8); header.writeUInt32LE(crc, 14); header.writeUInt32LE(body.length, 18);
    header.writeUInt32LE(input.length, 22); header.writeUInt16LE(filename.length, 26);
    local.push(header, filename, body);
    const record = Buffer.alloc(46);
    record.writeUInt32LE(0x02014b50, 0); record.writeUInt16LE(20, 4); record.writeUInt16LE(20, 6);
    record.writeUInt16LE(0x800, 8); record.writeUInt16LE(method, 10); record.writeUInt32LE(crc, 16);
    record.writeUInt32LE(body.length, 20); record.writeUInt32LE(input.length, 24); record.writeUInt16LE(filename.length, 28);
    record.writeUInt32LE(offset, 42); central.push(record, filename);
    offset += header.length + filename.length + body.length;
  }
  const centralSize = central.reduce((n, part) => n + part.length, 0), end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0); end.writeUInt16LE(entries.length, 8); end.writeUInt16LE(entries.length, 10);
  end.writeUInt32LE(centralSize, 12); end.writeUInt32LE(offset, 16);
  return Buffer.concat([...local, ...central, end]);
}
function ebook() {
  const opf = '<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="uid">bk2</dc:identifier><dc:title>bk2 annotations book</dc:title><dc:language>en</dc:language></metadata><manifest><item id="nav" href="nav.xhtml" properties="nav" media-type="application/xhtml+xml"/><item id="c1" href="chapter.xhtml" media-type="application/xhtml+xml"/></manifest><spine><itemref idref="c1"/></spine></package>';
  const chapter = '<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Chapter Label</title></head><body><h1>Chapter Label</h1><p>The careful reader highlights this complete sentence for a private note.</p><p>A second paragraph verifies multiline annotation quotes.</p></body></html>';
  return zip([
    ['mimetype', 'application/epub+zip'],
    ['META-INF/container.xml', '<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container" version="1.0"><rootfiles><rootfile full-path="OEBPS/book.opf" media-type="application/oebps-package+xml"/></rootfiles></container>'],
    ['OEBPS/book.opf', opf],
    ['OEBPS/nav.xhtml', '<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><body><nav epub:type="toc"><ol><li><a href="chapter.xhtml">Chapter Label</a></li></ol></nav></body></html>'],
    ['OEBPS/chapter.xhtml', chapter],
  ]);
}
async function waitForText(page, expression, timeout = 15000) {
  await page.waitFor(expression, timeout);
}
async function closeReader(page) {
  await page.evaluate(`document.querySelector('.reader-toolbar button:first-of-type')?.click()`);
  await waitForText(page, `location.pathname.startsWith('/files') && !document.querySelector('.reader-page')`, 10000);
}
async function listAsSignedInUser(page, id) {
  return page.evaluate(`fetch(${q(`/api/v1/nodes/${id}/annotations`)}, { credentials: 'same-origin' }).then(async (response) => ({ status: response.status, body: await response.json() }))`);
}

export async function bk2Checks(h, { page, base, accountKey, teamA, signIn, signOut, MEMBER, OWNER }) {
  const { check, api, rawPut } = h;
  const name = `bk2-${Date.now().toString(36)}.epub`;
  let id = null;
  try {
    const bytes = ebook();
    await rawPut(base, `/api/v1/folders/${teamA}/files?path=${encodeURIComponent(`/${name}`)}`, accountKey, bytes, 'application/epub+zip');
    const listed = await api(base, 'GET', `/api/v1/folders/${teamA}/children`, accountKey);
    id = listed.items.find((item) => item.name === name)?.id ?? null;
    check(id !== null, 'the annotations EPUB uploaded to a folder both users can reach');
    if (!id) return;

    await page.evaluate(`(() => { history.pushState({}, '', ${q(`/read/${id}`)}); window.dispatchEvent(new PopStateEvent('popstate', { state: {} })); })()`);
    await waitForText(page, `!!document.querySelector('iframe.reader-frame') && document.querySelector('.reader-title')?.textContent.includes('bk2 annotations book')`);
    await waitForText(page, `!!document.querySelector('.reader-page iframe')`);
    const sentence = 'The careful reader highlights this complete sentence for a private note.';
    const selectionRect = await page.evaluate(`(() => {
      const frame = document.querySelector('iframe.reader-frame');
      const doc = frame?.contentDocument?.querySelector('foliate-view')?.renderer?.getContents?.()[0]?.doc;
      const walker = doc?.createTreeWalker(doc.body, NodeFilter.SHOW_TEXT);
      let text; while (walker && (text = walker.nextNode())) { const start = text.textContent.indexOf(${q(sentence)}); if (start >= 0) {
        const range = doc.createRange(); range.setStart(text, start); range.setEnd(text, start + ${sentence.length});
        const selected = range.getBoundingClientRect(); let top = selected.top, bottom = selected.bottom;
        let win = doc.defaultView;
        while (win && win !== frame.contentWindow) {
          const chapterFrame = win.frameElement; if (!chapterFrame) break;
          const box = chapterFrame.getBoundingClientRect(); top += box.top; bottom += box.top;
          win = chapterFrame.ownerDocument.defaultView;
        }
        const readerBox = frame.getBoundingClientRect(); top += readerBox.top; bottom += readerBox.top;
        const selection = doc.getSelection(); selection.removeAllRanges(); selection.addRange(range);
        doc.dispatchEvent(new PointerEvent('pointerup', { bubbles: true })); return { top, bottom };
      }} return null;
    })()`);
    await waitForText(page, `!!document.querySelector('[role="toolbar"] [data-testid="highlight-color-green"]')`, 8000);
    const barRect = await page.evaluate(`(() => { const rect = document.querySelector('[role="toolbar"]')?.getBoundingClientRect(); return rect ? { top: rect.top, bottom: rect.bottom } : null; })()`);
    check(Boolean(selectionRect && barRect && barRect.top >= selectionRect.top - 80 && barRect.top <= selectionRect.bottom + 80),
      `the highlight bar tracks the selected sentence in page coordinates (${JSON.stringify({ selectionRect, barRect })})`);
    await page.evaluate(`document.querySelector('[data-testid="highlight-color-green"]')?.click()`);
    await waitForText(page, `document.querySelector('[role="toolbar"]') === null`, 8000);
    const first = await listAsSignedInUser(page, id);
    check(first.status === 200 && first.body.annotations?.length === 1 && first.body.annotations[0].color === 'green' && first.body.annotations[0].quote === sentence,
      `selecting text creates one green highlight with the selected sentence (${JSON.stringify(first.body)})`);

    await page.send('Page.reload');
    await waitForText(page, `!!document.querySelector('.reader-title') && document.querySelector('.reader-title')?.textContent.includes('bk2 annotations book')`);
    await page.evaluate(`document.querySelector('[data-testid="reader-notes"]')?.click()`);
    await waitForText(page, `document.querySelector('.ant-drawer-open')?.textContent.includes('Chapter Label') && document.querySelector('.ant-drawer-open')?.textContent.includes(${q(sentence)})`);
    check(true, 'reload shows the saved highlight and its chapter label in Notes');

    await page.evaluate(`document.querySelector('.ant-drawer-open button[aria-label="Edit note"]')?.click()`);
    await waitForText(page, `!!document.querySelector('[role="dialog"] textarea')`);
    const note = 'A private note after reload.';
    await page.setInput('[role="dialog"] textarea', note);
    const clickedSave = await page.evaluate(`(() => { const button = document.querySelector('.ant-modal-footer button:last-child'); button?.click(); return { clicked: Boolean(button), label: button?.textContent.trim() ?? '', dialog: document.querySelector('[role="dialog"]')?.textContent ?? '' }; })()`);
    check(clickedSave.clicked, `the note dialog offers Save (${JSON.stringify(clickedSave)})`);
    await waitForText(page, `fetch(${q(`/api/v1/nodes/${id}/annotations`)}, { credentials: 'same-origin' }).then((r) => r.json()).then((body) => body.annotations?.some((row) => row.note === ${q(note)}))`, 8000);
    await page.send('Page.reload');
    await waitForText(page, `!!document.querySelector('.reader-title') && document.querySelector('.reader-title')?.textContent.includes('bk2 annotations book')`);
    await page.evaluate(`document.querySelector('[data-testid="reader-notes"]')?.click()`);
    await waitForText(page, `document.querySelector('.ant-drawer-open')?.textContent.includes(${q(note)})`);
    check(true, 'the saved note remains after reloading the book');

    await page.evaluate(`document.querySelector('.ant-drawer-open button[aria-label="Delete highlight"]')?.click()`);
    await waitForText(page, `document.querySelector('.ant-drawer-open')?.textContent.includes('Select text in the book to highlight it')`);
    const afterDelete = await listAsSignedInUser(page, id);
    check(afterDelete.status === 200 && afterDelete.body.annotations?.length === 0, 'deleting the highlight empties the API list');

    await page.evaluate(`(() => {
      const frame = document.querySelector('iframe.reader-frame');
      const doc = frame?.contentDocument?.querySelector('foliate-view')?.renderer?.getContents?.()[0]?.doc;
      const paragraphs = doc?.querySelectorAll('p');
      if (!paragraphs || paragraphs.length < 2) return false;
      const range = doc.createRange(); range.setStart(paragraphs[0].firstChild, 0);
      range.setEnd(paragraphs[1].firstChild, paragraphs[1].firstChild.textContent.length);
      const selection = doc.getSelection(); selection.removeAllRanges(); selection.addRange(range);
      doc.dispatchEvent(new PointerEvent('pointerup', { bubbles: true }));
      return selection.toString();
    })()`);
    await waitForText(page, `!!document.querySelector('[role="toolbar"] [data-testid="highlight-color-blue"]')`, 8000);
    await page.evaluate(`document.querySelector('[data-testid="highlight-color-blue"]')?.click()`);
    await waitForText(page, `fetch(${q(`/api/v1/nodes/${id}/annotations`)}, { credentials: 'same-origin' }).then((r) => r.json()).then((body) => body.annotations?.some((row) => row.quote.includes('\\n')))`, 8000);
    const multilineList = await listAsSignedInUser(page, id);
    check(multilineList.status === 200 && multilineList.body.annotations?.length === 1 && multilineList.body.annotations[0].color === 'blue' && multilineList.body.annotations[0].quote.includes('\n'),
      `selecting across paragraphs stores a newline in the API quote (${JSON.stringify(multilineList.body)})`);
    await closeReader(page);

    await signOut(page);
    await signIn(page, OWNER);
    const otherUser = await listAsSignedInUser(page, id);
    check(otherUser.status === 200 && otherUser.body.annotations?.length === 0, `another user with access sees no private annotations (${JSON.stringify(otherUser.body)})`);
    await signOut(page);
    await signIn(page, MEMBER);
  } finally {
    const inReader = await page.evaluate(`location.pathname.startsWith('/read/')`).catch(() => true);
    if (inReader) await closeReader(page).catch(() => undefined);
    await page.send('Page.navigate', { url: `${base}/files` }).catch(() => undefined);
    await page.waitFor(`location.pathname.startsWith('/files') && !!document.querySelector('[data-testid="theme"]')`, 10000).catch(() => undefined);
    if (id) await api(base, 'DELETE', `/api/v1/nodes/${id}`, accountKey).catch(() => undefined);
  }
}
