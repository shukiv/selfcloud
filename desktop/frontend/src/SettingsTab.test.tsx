import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";

const { setStartAtLogin, setUpdateCheck } = vi.hoisted(() => ({
  setStartAtLogin: vi.fn(async (_value: boolean) => undefined),
  setUpdateCheck: vi.fn(async (_value: boolean) => undefined),
}));
vi.mock("./bindings", () => ({
  SettingsService: () => ({
    StartAtLogin: vi.fn(async () => false),
    SetStartAtLogin: setStartAtLogin,
    UpdateCheck: vi.fn(async () => true),
    SetUpdateCheck: setUpdateCheck,
  }),
}));

import en from "./i18n/en.json";
import SettingsTab, { applyStartAtLoginChange, applyUpdateCheckChange } from "./SettingsTab";
import { SettingsService } from "./bindings";

describe("SettingsTab update check", () => {
  it("renders the check on by default with its help", () => {
    const markup = renderToStaticMarkup(
      <SettingsTab
        t={en}
        settings={{ language: "en", theme: "system" }}
        setSettings={() => undefined}
        signOut={async () => undefined}
        msg={{ error: () => undefined } as never}
      />,
    );

    expect(markup).toContain('aria-label="Check for updates"');
    expect(markup).toContain('aria-checked="true"');
    expect(markup).toContain("Nothing is sent about you or this computer.");
  });

  it("writes the setting through the binding", async () => {
    setUpdateCheck.mockClear();
    const setValue = vi.fn();
    const setSaving = vi.fn();
    await applyUpdateCheckChange(
      false,
      true,
      setValue,
      (value) => SettingsService().SetUpdateCheck(value),
      async () => true,
      () => undefined,
      setSaving,
    );

    expect(setValue).toHaveBeenCalledWith(false);
    expect(setUpdateCheck).toHaveBeenCalledWith(false);
    expect(setSaving.mock.calls).toEqual([[true], [false]]);
  });
});

describe("SettingsTab start at login", () => {
  it("renders the switch off by default", () => {
    const markup = renderToStaticMarkup(
      <SettingsTab
        t={en}
        settings={{ language: "en", theme: "system" }}
        setSettings={() => undefined}
        signOut={async () => undefined}
        msg={{ error: () => undefined } as never}
      />,
    );

    expect(markup).toContain('aria-label="Start at login"');
    expect(markup).toContain('aria-checked="false"');
  });

  it("calls the binding when changed", async () => {
    setStartAtLogin.mockClear();
    const setValue = vi.fn();
    const setSaving = vi.fn();
    await applyStartAtLoginChange(
      true,
      false,
      setValue,
      (value) => SettingsService().SetStartAtLogin(value),
      async () => false,
      () => undefined,
      setSaving,
    );

    expect(setValue).toHaveBeenCalledWith(true);
    expect(setStartAtLogin).toHaveBeenCalledWith(true);
    expect(setSaving.mock.calls).toEqual([[true], [false]]);
    expect(setSaving.mock.invocationCallOrder[0])
      .toBeLessThan(setStartAtLogin.mock.invocationCallOrder[0]);
  });

  it("shows the re-read state and reports an error when saving fails", async () => {
    const failure = new Error("registry write failed");
    const setValue = vi.fn();
    const reportError = vi.fn();
    const setSaving = vi.fn();
    await applyStartAtLoginChange(
      true,
      true,
      setValue,
      async () => { throw failure; },
      async () => false,
      reportError,
      setSaving,
    );

    expect(setValue.mock.calls).toEqual([[true], [false]]);
    expect(reportError).toHaveBeenCalledWith(failure);
    expect(setSaving.mock.calls).toEqual([[true], [false]]);
    expect(setSaving.mock.invocationCallOrder[0])
      .toBeLessThan(setValue.mock.invocationCallOrder[1]);
    expect(setSaving.mock.invocationCallOrder[1])
      .toBeGreaterThan(setValue.mock.invocationCallOrder[1]);
  });

  it("falls back to the previous state when the re-read also fails", async () => {
    const failure = new Error("registry write failed");
    const setValue = vi.fn();
    const reportError = vi.fn();
    const setSaving = vi.fn();
    await applyStartAtLoginChange(
      false,
      true,
      setValue,
      async () => { throw failure; },
      async () => { throw new Error("read failed"); },
      reportError,
      setSaving,
    );

    expect(setValue.mock.calls).toEqual([[false], [true]]);
    expect(reportError).toHaveBeenCalledWith(failure);
    expect(setSaving.mock.calls).toEqual([[true], [false]]);
    expect(setSaving.mock.invocationCallOrder[1])
      .toBeGreaterThan(setValue.mock.invocationCallOrder[1]);
  });
});
