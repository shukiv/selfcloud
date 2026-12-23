# Vendored reader source

Repository: `https://github.com/readest/foliate-js`
Commit: `c568574301191955df96c2e32ed5b9b5a50ff25e`
Commit date: `2026-12-12`
License: MIT (`LICENSE`)

These files are the files needed by `view.js` for EPUB, MOBI/KF8, FB2, and CBZ, including their static and dynamic imports. PDF support and the upstream reader UI, test suite, build files, and unrelated formats are not included.

| File | Why it is included |
| --- | --- |
| `LICENSE` | The pinned source's MIT license and copyright notice. |
| `view.js` | Main reader custom element and dispatch to supported book formats. |
| `epub.js` | EPUB and zipped FictionBook package parsing. |
| `epubcfi.js` | EPUB CFI navigation and position support. |
| `progress.js` | TOC, section, and page progress mapping. |
| `overlayer.js` | Reader overlays used by the view. |
| `text-walker.js` | Text traversal used by reading and search features. |
| `section-chunks.js` | Section chunking and navigation used by the paginator. |
| `paginator.js` | Reflowable book renderer. |
| `fixed-layout.js` | Fixed-layout EPUB renderer. |
| `mobi.js` | MOBI and KF8 parsing. |
| `fb2.js` | FictionBook parsing. |
| `comic-book.js` | CBZ parsing. |
| `search.js` | Search module dynamically loaded by the view. |
| `tts.js` | Text-to-speech module dynamically loaded by the view. |
| `vendor/zip.js` | ZIP reader used by EPUB and CBZ loading. |
| `vendor/fflate.js` | Decompression used by MOBI/KF8 loading. |
| `vendor/construct-style-sheets-polyfill/dist/adoptedStyleSheets.js` | Runtime module imported by the fixed-layout EPUB renderer. |
| `vendor/construct-style-sheets-polyfill/package.json` | Metadata for the vendored runtime module. |
| `vendor/construct-style-sheets-polyfill/LICENSE.md` | License notice for the vendored runtime module. |

`fixed-layout.js` imports `construct-style-sheets-polyfill`, which is a runtime dependency declared by the pinned source. To keep the browser modules self-contained without adding an application npm dependency or relying on ignored `node_modules`, its published 3.1.0 runtime module, package metadata, and MIT license are vendored at `vendor/construct-style-sheets-polyfill/`.

Local security and browser-loading patches:

- `fixed-layout.js`: changed the bare `construct-style-sheets-polyfill` import to the relative vendored module path so the browser can load it without an import map.
- `frame.js` uses the fork's `book.transformTarget` `data` event to place a `script-src 'none'; object-src 'none` CSP meta element first in each section document's `<head>` before the loader creates the section blob URL. The hook covers EPUB and MOBI/KF8 section documents. A spine item of another type, such as `image/svg+xml`, cannot carry the meta element, so the hook replaces it with a safe "This chapter could not be shown." document. `fb2.js` and `comic-book.js` have no transform hook, so their generated section HTML now carries the same CSP meta element in its head before each blob URL is made.
- `fb2.js` and `comic-book.js` expose an empty `transformTarget` so the frame refuses any book lacking the section transformation hook; their section generators already add the strict CSP meta element before producing the section document.

## Updating

When updating upstream, add the new commit under a new `foliate-<short sha>` directory and regenerate that directory's `SHA256SUMS`. Reapply and document the local patches: the relative polyfill import path, the FB2 and comic-book CSP meta elements, and the empty `transformTarget` on those two format loaders. The coordinator reviews upstream commits whenever the reader changes.
