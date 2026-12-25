// SPDX-License-Identifier: AGPL-3.0-or-later

import i18next, { type FormatterModule } from 'i18next';
import { useMemo } from 'react';
import type { Locale as AntdLocale } from 'antd/es/locale';
import { useStore, derived, get, writable } from './store';
import { PREF_LANG, readPref, writePref } from './prefs';

export const LANGUAGES = ['en', 'es', 'fr', 'pt', 'ru', 'ar', 'he'] as const;
export type Lang = (typeof LANGUAGES)[number];

// NATIVE_NAMES names each language in itself, for the language picker.
export const NATIVE_NAMES: Record<Lang, string> = {
  en: 'English',
  es: 'Español',
  fr: 'Français',
  pt: 'Português (Portugal)',
  ru: 'Русский',
  ar: 'العربية',
  he: 'עברית',
};

export type Params = Record<string, string | number>;

// matchLang returns the supported language for a tag: the exact tag, then its base language, else
// null. "pt-BR" is Portuguese; "pt-PT" is too, since the only Portuguese text is European.
export function matchLang(tag: string | null | undefined): Lang | null {
  if (!tag) return null;
  const t = tag.trim().toLowerCase();
  if (t === '') return null;
  if ((LANGUAGES as readonly string[]).includes(t)) return t as Lang;
  const base = t.split('-')[0];
  return (LANGUAGES as readonly string[]).includes(base) ? (base as Lang) : null;
}

export function directionOf(l: Lang): 'ltr' | 'rtl' {
  return l === 'ar' || l === 'he' ? 'rtl' : 'ltr';
}

// Catalogues load on first use, before the language is set. English is the fallback for every language, so the entry
// point reads it before the first render (main.tsx): no raw key is shown while a catalogue is on its way.
type Catalogue = { default: Record<string, string> };
const loaders: Record<Lang, () => Promise<Catalogue>> = {
  en: () => import('../i18n/en.json'),
  es: () => import('../i18n/es.json'),
  fr: () => import('../i18n/fr.json'),
  pt: () => import('../i18n/pt.json'),
  ru: () => import('../i18n/ru.json'),
  ar: () => import('../i18n/ar.json'),
  he: () => import('../i18n/he.json'),
};

const loaded = new Set<Lang>();

// FSI and PDI are the Unicode isolate marks. The text between them keeps its own direction inside a sentence of the other
// direction (decision 67).
const FSI = '\u2068';
const PDI = '\u2069';

// isolate wraps text shown inside a sentence of lang when lang is right to left, so that a size, a number or a Latin name keeps
// its own order. A left-to-right language gets the text unchanged, and empty text stays empty.
export function isolate(lang: string | null | undefined, text: string): string {
  if (text === '') return '';
  const l = matchLang(lang);
  return l !== null && directionOf(l) === 'rtl' ? `${FSI}${text}${PDI}` : text;
}

// formatValue writes a number with the digits of its language, and isolates every value shown in a right-to-left sentence.
// The formatter runs on every placeholder (alwaysFormat), so this is the one place the values are isolated.
function formatValue(value: unknown, _format: string | undefined, lng: string | undefined): string {
  if (value === undefined) return value as unknown as string; // no value: i18next handles it
  if (typeof value === 'number') return isolate(lng, new Intl.NumberFormat(lng).format(value));
  return isolate(lng, String(value));
}

// The formatter is a module, so the placeholder formatting goes through i18next's own pipeline.
const formatter = {
  type: 'formatter',
  init() {},
  add() {},
  addCached() {},
  format: formatValue,
} as unknown as FormatterModule;

i18next.use(formatter).init({
  lng: 'en',
  fallbackLng: 'en',
  // The catalogues are added by loadLang: English before the first render, the others when they are chosen.
  resources: {},
  defaultNS: 'common',
  ns: ['common'],
  keySeparator: false,
  nsSeparator: false,
  interpolation: {
    prefix: '{',
    suffix: '}',
    escapeValue: false,
    alwaysFormat: true,
  },
  // A placeholder with no value is left as written.
  missingInterpolationHandler: (_text: string, match: RegExpExecArray) => match[0],
});

// toOptions turns every parameter into text except count, which stays a number so it is formatted
// (and selects the plural form).
function toOptions(params?: Params): Record<string, string | number> {
  const out: Record<string, string | number> = {};
  for (const [k, v] of Object.entries(params ?? {})) out[k] = k === 'count' ? v : String(v);
  return out;
}

// translate returns the text for key in l, falling back to English, then to the key itself. A
// placeholder with no value stays in the text.
export function translate(l: Lang, key: string, params?: Params): string {
  return String(i18next.getFixedT(l, 'common')(key, toOptions(params)));
}

// translatePlural picks the form of key that count needs in l, and fills {count} with the number
// formatted for l.
export function translatePlural(l: Lang, key: string, count: number, params?: Params): string {
  return String(i18next.getFixedT(l, 'common')(key, { ...toOptions(params), count }));
}

// loadLang makes the catalogue of l available. It is idempotent.
export async function loadLang(l: Lang): Promise<void> {
  if (loaded.has(l)) return;
  const mod = await loaders[l]();
  i18next.addResourceBundle(l, 'common', mod.default, true, true);
  loaded.add(l);
  catalogueVersion.update((n) => n + 1);
}

// catalogueVersion counts the catalogues that have arrived. A component that is drawn with a fallback while its catalogue
// is on its way is drawn again when one arrives (useT reads it), since the language itself has not changed.
const catalogueVersion = writable(0);

// addCatalogue adds a part of the strings of l, such as the search page's own catalogue (lib/search/text.ts). Its keys
// are read with the same translators as the main catalogue.
export function addCatalogue(l: Lang, strings: Record<string, string>): void {
  i18next.addResourceBundle(l, 'common', strings, true, true);
  catalogueVersion.update((n) => n + 1);
}

// lang is the language the interface is shown in.
export const lang = writable<Lang>('en');

// A switch step is a load a language switch waits for before the language changes. An open page that has its own strings
// (the admin and Manage pages) registers one, so the page is not drawn in the new language before its strings are there.
// The function it returns removes the step.
const switchSteps = new Set<(l: Lang) => Promise<void>>();
export function holdSwitch(step: (l: Lang) => Promise<void>): () => void {
  switchSteps.add(step);
  return () => {
    switchSteps.delete(step);
  };
}

// SWITCH_STEP_TIMEOUT_MS is how long a switch waits for one step (a page's own strings). A step that has not settled by
// then is let go, and the language changes anyway: the open page then shows its own status, or its error with Retry.
export const SWITCH_STEP_TIMEOUT_MS = 3000;
function settleStep(step: (l: Lang) => Promise<void>, l: Lang): Promise<void> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const timeout = new Promise<void>((resolve) => {
    timer = setTimeout(resolve, SWITCH_STEP_TIMEOUT_MS);
  });
  const run = Promise.resolve()
    .then(() => step(l))
    .catch(() => undefined);
  return Promise.race([run, timeout]).finally(() => clearTimeout(timer));
}

// switchCall numbers the calls to setLang. Only the newest call applies its language: a call that is still waiting for
// its steps when a newer call has been made does nothing, so a slow earlier switch cannot end on its own language last.
let switchCall = 0;

// setLang loads the language if needed, then waits for the open pages' own strings, then switches to it and sets the
// document's lang and dir, which the layout depends on. It resolves true when l was applied, and false when a newer call
// superseded it: a superseded call applies nothing, so its caller must save nothing either.
export async function setLang(l: Lang): Promise<boolean> {
  const call = ++switchCall;
  await loadLang(l);
  for (const step of [...switchSteps]) await settleStep(step, l);
  // A newer call may have been made while this one waited for its steps: then it must not change i18next's language
  // either, or the store and i18next would disagree after the newer call finished. The check after changeLanguage
  // covers a newer call that starts while changeLanguage runs.
  if (call !== switchCall) return false;
  await i18next.changeLanguage(l);
  if (call !== switchCall) return false;
  lang.set(l);
  document.documentElement.lang = l;
  document.documentElement.dir = directionOf(l);
  return true;
}

// chooseLang applies the start-up order: ?lang=, then the signed-in person's locale, then the saved
// choice, then the browser's languages in order, then English.
export function chooseLang(input: {
  query?: string | null;
  userLocale?: string | null;
  saved?: string | null;
  browser?: readonly string[];
}): Lang {
  const candidates = [input.query, input.userLocale, input.saved, ...(input.browser ?? [])];
  for (const c of candidates) {
    const m = matchLang(c);
    if (m) return m;
  }
  return 'en';
}

// guessLang is the language a person will probably get before the account is known: ?lang=, then the saved choice, then the
// browser's languages in order; null when none matches. The account's own locale, which comes between ?lang= and the saved
// choice, is not known yet.
export function guessLang(input: { query?: string | null; saved?: string | null; browser?: readonly string[] }): Lang | null {
  for (const c of [input.query, input.saved, ...(input.browser ?? [])]) {
    const m = matchLang(c);
    if (m) return m;
  }
  return null;
}

// savedLang reads the language chosen while signed out, or null.
export function savedLang(): string | null {
  return readPref(PREF_LANG);
}

// rememberLang saves the language chosen while signed out.
export function rememberLang(l: Lang): void {
  writePref(PREF_LANG, l);
}

// antdLocaleOf loads the antd locale for l (its own strings for pickers, pagination and forms).
const antdLoaders: Record<Lang, () => Promise<{ default: AntdLocale }>> = {
  en: () => import('antd/locale/en_US'),
  es: () => import('antd/locale/es_ES'),
  fr: () => import('antd/locale/fr_FR'),
  pt: () => import('antd/locale/pt_PT'),
  ru: () => import('antd/locale/ru_RU'),
  ar: () => import('antd/locale/ar_EG'),
  he: () => import('antd/locale/he_IL'),
};

export async function antdLocaleOf(l: Lang): Promise<AntdLocale> {
  return (await antdLoaders[l]()).default;
}

// useLang returns the current language, and re-renders when it changes.
export function useLang(): Lang {
  return useStore(lang);
}

// useT returns the translators of the current language: t for text, tp for a plural key. A component
// that uses them re-renders when the language changes.
export function useT(): {
  t: (key: string, params?: Params) => string;
  tp: (key: string, count: number, params?: Params) => string;
} {
  const current = useLang();
  // A catalogue that arrives after the language changed (a page whose switch timed out) re-renders the text too.
  const version = useStore(catalogueVersion);
  return useMemo(
    () => ({
      t: (key: string, params?: Params) => translate(current, key, params),
      tp: (key: string, count: number, params?: Params) => translatePlural(current, key, count, params),
    }),
    [current, version],
  );
}

// tr and tp are the store forms of t and tp, for code outside React.
export const tr = derived(lang, ($l) => (key: string, params?: Params) => translate($l, key, params));
export const tp = derived(
  lang,
  ($l) => (key: string, count: number, params?: Params) => translatePlural($l, key, count, params),
);

// currentLang reads the language without subscribing.
export function currentLang(): Lang {
  return get(lang);
}
