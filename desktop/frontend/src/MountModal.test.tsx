import { describe, expect, it, vi } from "vitest";
import { dictionaries } from "./i18n";
import { handleMountSaveError } from "./MountModal";

vi.mock("./bindings", () => ({ MountService: () => ({}) }));

describe("MountModal save errors", () => {
  it("puts the localized path error on the path field", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({ message: "path is taken" }, dictionaries.en, setFieldError, showError);
    expect(setFieldError).toHaveBeenCalledWith("path", dictionaries.en["validation.pathError"]);
    expect(showError).not.toHaveBeenCalled();
  });

  it("toasts the localized fallback for an error without a message", () => {
    const setFieldError = vi.fn();
    const showError = vi.fn();
    handleMountSaveError({}, dictionaries.en, setFieldError, showError);
    expect(showError).toHaveBeenCalledWith(dictionaries.en["error.unknown"]);
    expect(showError).not.toHaveBeenCalledWith("[object Object]");
    expect(setFieldError).not.toHaveBeenCalled();
  });
});
