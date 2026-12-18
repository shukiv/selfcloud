import { describe, expect, it, vi } from "vitest";

vi.mock("/wails/runtime.js", () => ({ Events: { On: () => () => undefined } }));

import { startupErrorOnce } from "./App";

describe("App startup error", () => {
  it("shows the startup error once when refreshes overlap", async () => {
    const checked = { current: false };
    const read = vi.fn(async () => "startup failed");
    const show = vi.fn();

    await Promise.all([
      startupErrorOnce(checked, read, show),
      startupErrorOnce(checked, read, show),
    ]);

    expect(read).toHaveBeenCalledTimes(1);
    expect(show).toHaveBeenCalledTimes(1);
    expect(show).toHaveBeenCalledWith("startup failed");
  });
});
