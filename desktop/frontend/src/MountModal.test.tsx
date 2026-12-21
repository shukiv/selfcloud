import { describe, expect, it, vi } from "vitest";
import { dictionaries } from "./i18n";
import { handleMountSaveError } from "./MountModal";

vi.mock("./bindings", () => ({ MountService: () => ({}) }));

describe("MountModal save errors", () => {
  it("puts the localized field error on the typed field", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message: "mount 1: cache size must be 1..1024 GiB", cause: { field: "cache_gib" } }, dictionaries.en, "linux", "drive", setFieldError, showError);
    expect(setFieldError).toHaveBeenCalledWith("cache_gib", dictionaries.en["validation.cacheError"]);
    expect(showError).not.toHaveBeenCalled();
  });

  it.each(["path is taken", "Name resolution failed"])("shows an untyped error without marking a field: %s", (message) => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message }, dictionaries.en, "linux", "drive", setFieldError, showError);
    expect(showError).toHaveBeenCalledWith(message);
    expect(setFieldError).not.toHaveBeenCalled();
  });

  it("ignores unknown field values", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message: "save failed", cause: { field: "other" } }, dictionaries.en, "linux", "drive", setFieldError, showError);
    expect(showError).toHaveBeenCalledWith("save failed");
    expect(setFieldError).not.toHaveBeenCalled();
  });

  it("does not mark a field for path text without a typed field", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message: "path is taken" }, dictionaries.en, "linux", "drive", setFieldError, showError);
    expect(showError).toHaveBeenCalledWith("path is taken");
    expect(setFieldError).not.toHaveBeenCalled();
  });

  it("puts the localized path error on the typed path field", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message: "save failed", cause: { field: "path" } }, dictionaries.en, "linux", "drive", setFieldError, showError);
    expect(setFieldError).toHaveBeenCalledWith("path", dictionaries.en["validation.pathError"]);
    expect(showError).not.toHaveBeenCalled();
  });

  it("toasts the localized fallback for an error without a message", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({}, dictionaries.en, "linux", "drive", setFieldError, showError);
    expect(showError).toHaveBeenCalledWith(dictionaries.en["error.unknown"]);
    expect(showError).not.toHaveBeenCalledWith("[object Object]");
    expect(setFieldError).not.toHaveBeenCalled();
  });

  it("toasts the localized letter error on path platforms without marking a field", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message: "letter is unavailable", cause: { field: "letter" } }, dictionaries.en, "linux", "drive", setFieldError, showError);
    expect(showError).toHaveBeenCalledWith(dictionaries.en["validation.letterError"]);
    expect(setFieldError).not.toHaveBeenCalled();
  });

  it("toasts the localized path error on Windows without marking a field", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message: "path is unavailable", cause: { field: "path" } }, dictionaries.en, "windows", "drive", setFieldError, showError);
    expect(showError).toHaveBeenCalledWith(dictionaries.en["validation.pathError"]);
    expect(setFieldError).not.toHaveBeenCalled();
  });

  it("puts the localized letter error on the typed Windows letter field", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message: "save failed", cause: { field: "letter" } }, dictionaries.en, "windows", "drive", setFieldError, showError);
    expect(setFieldError).toHaveBeenCalledWith("letter", dictionaries.en["validation.letterError"]);
    expect(showError).not.toHaveBeenCalled();
  });

  it("puts the localized folder error on the typed folder field for a folder mount", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message: "folder id is unavailable", cause: { field: "folder_id" } }, dictionaries.en, "linux", "folder", setFieldError, showError);
    expect(setFieldError).toHaveBeenCalledWith("folder_id", dictionaries.en["validation.folderError"]);
    expect(showError).not.toHaveBeenCalled();
  });

  it("toasts the localized folder error when a drive mount has no folder picker", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message: "folder id is unavailable", cause: { field: "folder_id" } }, dictionaries.en, "linux", "drive", setFieldError, showError);
    expect(setFieldError).not.toHaveBeenCalled();
    expect(showError).toHaveBeenCalledWith(dictionaries.en["validation.folderError"]);
  });
});
