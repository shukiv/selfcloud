// SPDX-License-Identifier: AGPL-3.0-or-later

import { useCallback, useEffect, useReducer, useMemo, useState } from "react";
import i18next from "i18next";
import { useLang, type Lang, type Params } from "../i18n";

// The texts of the import dialog, the progress and list pages, and the owner's archive switch are a separate catalogue
// (namespace "imports"), loaded with those components as a chunk of their own. The main catalogues are close to their
// size budget, and these texts are not needed until an import is started or read. Only the three keys the shell and the
// upload tray draw (imports.nav, imports.act.import and imports.open) stay in the main catalogues. English is always loaded
// with a language, so a missing text falls back to English, as the other namespaces do.
type Catalogue = { default: Record<string, string> };
const NS = "imports";
const loaders: Record<Lang, () => Promise<Catalogue>> = {
  en: () => import("../../i18n/imports/en.json"),
  es: () => import("../../i18n/imports/es.json"),
  fr: () => import("../../i18n/imports/fr.json"),
  pt: () => import("../../i18n/imports/pt.json"),
  ru: () => import("../../i18n/imports/ru.json"),
  ar: () => import("../../i18n/imports/ar.json"),
  he: () => import("../../i18n/imports/he.json"),
};

const loaded = new Set<Lang>();
const pending = new Map<Lang, Promise<void>>();

// loadImports makes the imports catalogue of l available, and English under it. It is idempotent.
export function loadImports(l: Lang): Promise<void> {
  if (loaded.has(l)) return Promise.resolve();
  const running = pending.get(l);
  if (running) return running;
  const job = (async () => {
    if (!loaded.has("en")) {
      const en = await loaders.en();
      i18next.addResourceBundle("en", NS, en.default, true, true);
      loaded.add("en");
    }
    if (l !== "en") {
      const mod = await loaders[l]();
      i18next.addResourceBundle(l, NS, mod.default, true, true);
    }
    loaded.add(l);
  })().finally(() => pending.delete(l));
  pending.set(l, job);
  return job;
}

// itranslate reads a text of the imports catalogue in l. A key with no text in any catalogue is shown as the key.
export function itranslate(l: Lang, key: string, params?: Params): string {
  const opts: Record<string, string> = {};
  for (const [k, v] of Object.entries(params ?? {})) opts[k] = String(v);
  // The imports namespace first, then the main one (common), which holds the shared texts the switch also shows.
  return String(i18next.getFixedT(l, [NS, "common"])(key, opts));
}

export interface ImportsT {
  // ready is false until the catalogue of the current language has loaded. A component draws nothing until then.
  ready: boolean;
  // failed is true when that load failed. The components then say so, in the main catalogue, which is always there.
  failed: boolean;
  // retry reads the catalogue again, after a failed load.
  retry: () => void;
  t: (key: string, params?: Params) => string;
}

// useIT returns the translator of the imports catalogue for the current language, and re-renders when the language
// changes or its catalogue arrives.
export function useIT(): ImportsT {
  const l = useLang();
  const [, bump] = useReducer((n: number) => n + 1, 0);
  const [failedFor, setFailedFor] = useState<Lang | null>(null);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (loaded.has(l)) return;
    let live = true;
    void loadImports(l).then(
      () => live && bump(),
      () => live && setFailedFor(l),
    );
    return () => {
      live = false;
    };
    // attempt changes only when the person asks to read the catalogue again.
  }, [l, attempt]);
  const retry = useCallback(() => {
    setFailedFor(null);
    setAttempt((n) => n + 1);
  }, []);
  return useMemo(
    () => ({
      ready: loaded.has(l),
      failed: failedFor === l && !loaded.has(l),
      retry,
      t: (key: string, params?: Params) => itranslate(l, key, params),
    }),
    // The arrival of the catalogue re-renders the hook, and the ready flag is read again then.
    [l, loaded.has(l), failedFor, retry],
  );
}
