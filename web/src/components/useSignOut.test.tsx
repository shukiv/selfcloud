// SPDX-License-Identifier: AGPL-3.0-or-later

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, screen } from "@testing-library/react";
import { App } from "antd";
import type { ReactNode } from "react";
import { beforeEach, expect, it, vi } from "vitest";
import { signOut, SignOutFailedError } from "../lib/auth";
import { useSignOut } from "./useSignOut";

vi.mock("../lib/auth", async (original) => ({
  ...(await original<typeof import("../lib/auth")>()),
  signOut: vi.fn(),
}));

const DIALOG = { name: "You are still signed in" };

const client = new QueryClient();
const wrapper = ({ children }: { children: ReactNode }) => (
  <QueryClientProvider client={client}>
    <App>{children}</App>
  </QueryClientProvider>
);

beforeEach(() => {
  vi.mocked(signOut).mockReset();
});

it("leaves the page and rejects with the same error when sign-out fails after the session ended", async () => {
  const err = new Error("wipe failed");
  vi.mocked(signOut).mockRejectedValue(err);
  const after = vi.fn();
  const { result } = renderHook(() => useSignOut(), { wrapper });
  await act(async () => {
    await expect(result.current(after)).rejects.toBe(err);
  });
  expect(after).toHaveBeenCalledTimes(1);
  expect(screen.queryByRole("dialog", DIALOG)).toBeNull();
});

it("stays on the page and says so when the session did not end", async () => {
  vi.mocked(signOut).mockRejectedValue(new SignOutFailedError());
  const after = vi.fn();
  const { result } = renderHook(() => useSignOut(), { wrapper });
  await act(async () => {
    await result.current(after);
  });
  await screen.findByRole("dialog", DIALOG);
  expect(after).not.toHaveBeenCalled();
});

it("leaves the page once after a sign-out", async () => {
  vi.mocked(signOut).mockResolvedValue(undefined);
  const after = vi.fn();
  const { result } = renderHook(() => useSignOut(), { wrapper });
  await act(async () => {
    await result.current(after);
  });
  expect(after).toHaveBeenCalledTimes(1);
});
