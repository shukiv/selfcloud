// SPDX-License-Identifier: AGPL-3.0-or-later

// The admin lists' own strings: the descriptions of their empty tables, and a tenant person's "Remove from account…" (decision
// 114). They are a catalogue of their own,
// loaded with the admin pages, so the main catalogues (which every page loads) do not grow with them: the Russian one is at
// its budget. The keys are read with the main translator once loaded. English is loaded with each language, as the fallback.
import { useEffect, useReducer, useState } from "react";
import { addCatalogue, useLang, type Lang } from "../i18n";

type Catalogue = { default: Record<string, string> };
const loaders: Record<Lang, () => Promise<Catalogue>> = {
  en: () => import("../../i18n/admin/en.json"),
  es: () => import("../../i18n/admin/es.json"),
  fr: () => import("../../i18n/admin/fr.json"),
  pt: () => import("../../i18n/admin/pt.json"),
  ru: () => import("../../i18n/admin/ru.json"),
  ar: () => import("../../i18n/admin/ar.json"),
  he: () => import("../../i18n/admin/he.json"),
};

const loaded = new Set<Lang>();
const pending = new Map<Lang, Promise<void>>();

// loadAdminText makes the admin strings of l (and of English) available. It is idempotent, and two calls for the same
// language share one load.
export async function loadAdminText(l: Lang): Promise<void> {
  if (loaded.has(l)) return;
  const running = pending.get(l);
  if (running) return running;
  const job = (async () => {
    const wanted: Lang[] = l === "en" ? ["en"] : ["en", l];
    for (const want of wanted) {
      if (loaded.has(want)) continue;
      const mod = await loaders[want]();
      addCatalogue(want, mod.default);
      loaded.add(want);
    }
  })().finally(() => pending.delete(l));
  pending.set(l, job);
  return job;
}

// useAdminText loads the admin strings of the current language and says whether they are there. The component re-renders
// when they arrive. Until then, or if the load fails, a caller leaves out what they say: an empty table keeps its title.
export function useAdminText(): boolean {
  return useAdminTextState().ready;
}

// useAdminTextState is useAdminText that also says when the load failed, and can try it again: a page whose whole body is
// made of these strings shows an error with a retry instead of waiting for ever.
export function useAdminTextState(): { ready: boolean; failed: boolean; retry: () => void } {
  const l = useLang();
  const [, bump] = useReducer((n: number) => n + 1, 0);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const ready = loaded.has(l) && loaded.has("en");
  useEffect(() => {
    if (ready) return;
    let live = true;
    loadAdminText(l).then(
      () => live && bump(),
      () => live && setFailed(true),
    );
    return () => {
      live = false;
    };
  }, [l, ready, attempt]);
  return {
    ready,
    failed: failed && !ready,
    retry: () => {
      setFailed(false);
      setAttempt((n) => n + 1);
    },
  };
}
