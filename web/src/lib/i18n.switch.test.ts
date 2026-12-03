// SPDX-License-Identifier: AGPL-3.0-or-later

import i18next from "i18next";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { currentLang, holdSwitch, loadLang, LANGUAGES, setLang, SWITCH_STEP_TIMEOUT_MS } from "./i18n";
import { change } from "../components/LangSwitcher";
import { PREF_LANG } from "./prefs";
import { session } from "./session";

beforeAll(async () => {
  for (const l of LANGUAGES) await loadLang(l);
});

afterEach(async () => {
  vi.useRealTimers();
  session.set(null);
  window.localStorage.clear();
  await setLang("en");
});

// M1: a second switch made while the first waits for its step ends on the second language, not the first.
describe("a language switch and its steps", () => {
  it("a fast second switch ends on its own language, when the first switch is held by a slower step", async () => {
    let release!: () => void;
    const slow = new Promise<void>((resolve) => {
      release = resolve;
    });
    const stop = holdSwitch(async (l) => {
      if (l === "he") await slow;
    });
    try {
      const first = setLang("he");
      await setLang("ru");
      expect(currentLang()).toBe("ru");
      release();
      await first;
      expect(currentLang()).toBe("ru");
    } finally {
      stop();
    }
  });

  // M1b: the store and i18next agree on the newest pick. A superseded slow switch must not set i18next to its own
  // language after the newer switch has finished (the store said the newer pick, i18next the older one).
  it("a superseded slow switch leaves i18next on the newer pick", async () => {
    let release!: () => void;
    const slow = new Promise<void>((resolve) => {
      release = resolve;
    });
    const stop = holdSwitch(async (l) => {
      if (l === "he") await slow;
    });
    try {
      const first = setLang("he");
      await setLang("ru");
      expect(currentLang()).toBe("ru");
      expect(i18next.language).toBe("ru");
      release();
      await first;
      expect(currentLang()).toBe("ru");
      expect(i18next.language).toBe("ru");
    } finally {
      stop();
    }
  });

  // M2: a step that never settles does not hold the language: after the timeout the language changes, and the page shows
  // its own status or error (the gate's business, not the picker's).
  it("a step that never settles lets the language change after the timeout", async () => {
    vi.useFakeTimers();
    const stop = holdSwitch(() => new Promise<void>(() => {}));
    try {
      const done = setLang("ru");
      await vi.advanceTimersByTimeAsync(SWITCH_STEP_TIMEOUT_MS);
      await done;
      expect(currentLang()).toBe("ru");
      // The timeout is cleared once it has fired or been raced away: no timer is left behind.
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      stop();
      vi.useRealTimers();
    }
  });

  // A step that settles in time leaves its timer pending until it is cleared; this is the case that shows it.
  it("a step that settles in time leaves no timer behind", async () => {
    vi.useFakeTimers();
    const stop = holdSwitch(() => Promise.resolve());
    try {
      await setLang("pt");
      expect(currentLang()).toBe("pt");
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      stop();
      vi.useRealTimers();
    }
  });

  // The picker's saved choice: only the newest pick saves, so a superseded slow pick cannot overwrite it.
  it("a fast double pick ends on the last one, on screen and in the saved choice", async () => {
    session.set(null);
    window.localStorage.clear();
    let release!: () => void;
    const slow = new Promise<void>((resolve) => {
      release = resolve;
    });
    const stop = holdSwitch(async (l) => {
      if (l === "he") await slow;
    });
    try {
      const first = change("he");
      await change("ru");
      expect(currentLang()).toBe("ru");
      release();
      await first;
      expect(currentLang()).toBe("ru");
      expect(window.localStorage.getItem(PREF_LANG)).toBe("ru");
    } finally {
      stop();
    }
  });
});
