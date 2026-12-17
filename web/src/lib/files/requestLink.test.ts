// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it, vi } from "vitest";
import { ApiError } from "../apiError";
import { requestLink } from "./requestLink";

describe("requestLink", () => {
  it("returns the asked life after success", async () => {
    const ask = vi.fn(async () => ({ url: "/file" }));
    await expect(requestLink(ask, 300)).resolves.toEqual({ url: "/file", ttl: 300 });
    expect(ask.mock.calls).toEqual([[300]]);
  });

  it("retries once at a smaller positive integer server maximum", async () => {
    const ask = vi.fn()
      .mockRejectedValueOnce(new ApiError(400, "invalid_request", { max_ttl_seconds: 120 }, 0))
      .mockResolvedValueOnce({ url: "/file" });
    await expect(requestLink(ask, 300)).resolves.toEqual({ url: "/file", ttl: 120 });
    expect(ask.mock.calls).toEqual([[300], [120]]);
  });

  it.each([
    ["not an integer", { max_ttl_seconds: 12.5 }, 400],
    ["zero", { max_ttl_seconds: 0 }, 400],
    ["negative", { max_ttl_seconds: -1 }, 400],
    ["equal to the asked life", { max_ttl_seconds: 300 }, 400],
    ["above the asked life", { max_ttl_seconds: 301 }, 400],
    ["missing", {}, 400],
    ["a different status", { max_ttl_seconds: 120 }, 403],
  ])("does not retry when the refusal is %s", async (_label, details, status) => {
    const refused = new ApiError(status, "invalid_request", details, 0);
    const ask = vi.fn().mockRejectedValue(refused);
    await expect(requestLink(ask, 300)).rejects.toBe(refused);
    expect(ask).toHaveBeenCalledTimes(1);
  });

  it("propagates a failed retry and never makes a third request", async () => {
    const second = new ApiError(403, "forbidden", {}, 0);
    const ask = vi.fn()
      .mockRejectedValueOnce(new ApiError(400, "invalid_request", { max_ttl_seconds: 120 }, 0))
      .mockRejectedValueOnce(second);
    await expect(requestLink(ask, 300)).rejects.toBe(second);
    expect(ask.mock.calls).toEqual([[300], [120]]);
  });
});
