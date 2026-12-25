// SPDX-License-Identifier: AGPL-3.0-or-later

// The boot sends the installation read and the person's read together, then seeds what the files page reads (pf3b). The
// shell and the files page are stubs: this file is about the order of the boot's reads and what they leave in the cache.

import { act, render, screen } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// The order of the offline copies' two steps is recorded: configure (from /info) must come before start (from /me).
const order = vi.hoisted(() => [] as string[]);
vi.mock("./lib/offline/lifecycle", async (importOriginal) => {
  const real = await importOriginal<typeof import("./lib/offline/lifecycle")>();
  return {
    ...real,
    configure: vi.fn(async () => {
      order.push("configure");
    }),
    start: vi.fn(async () => {
      order.push("start");
    }),
  };
});
vi.mock("./components/Shell", async () => (await import("./test/stubPage")).stubShell());
vi.mock("./pages/FilesPage", async () => (await import("./test/stubPage")).stubPage("files"));

import { Boot, Gate } from "./App";
import { clearOnSessionChange, createQueryClient, queryKey } from "./lib/query";
import { getMe, readLimits } from "./lib/files/api";
import { session } from "./lib/session";
import { setLang } from "./lib/i18n";
import { stubFetch, fail, type Answer } from "./test/fetchStub";
import { ThemeProvider } from "./theme/theme";

const ME = {
  user: { id: "usr_m", email: "mateo@example.com", display_name: "Mateo", role: "member", locale: "en", status: "active" },
  account: null,
  csrf_token: "csrf",
  personal_folder_id: "fld_root",
};
const INFO = { limits: { max_chunk_size: 1048576, max_file_size: 5368709120 } };

// held is a read the test answers itself, when it chooses.
function held() {
  let release!: (a: Answer) => void;
  const answer = new Promise<Answer>((resolve) => (release = resolve));
  return { answer, release };
}

function mount(path: string, answer: (url: string) => Answer | Promise<Answer>) {
  const { calls } = stubFetch((c) => answer(c.url));
  const qc = createQueryClient();
  clearOnSessionChange(qc);
  const router = createMemoryRouter([{ path: "*", element: <Boot><Gate /></Boot> }], { initialEntries: [path] });
  render(
    <QueryClientProvider client={qc}>
      <ThemeProvider>
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  const count = (url: string) => calls.filter((c) => c.url === url).length;
  return { qc, calls, count };
}

async function flush() {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
}

async function settle(query: () => unknown) {
  for (let i = 0; i < 20 && query() === null; i++) await flush();
}

beforeEach(async () => {
  window.localStorage.clear();
  session.set(null);
  order.length = 0;
  await setLang("en");
  vi.useFakeTimers();
  vi.spyOn(console, "warn").mockImplementation(() => {});
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  session.set(null);
});

describe("the boot's two reads", () => {
  it("(a) sends /info and /me before either is answered", async () => {
    const info = held();
    const me = held();
    const { count } = mount("/files", (url) => (url === "/api/v1/info" ? info.answer : url === "/api/v1/me" ? me.answer : fail(404, "not_found")));
    await flush();
    expect(count("/api/v1/info")).toBe(1);
    expect(count("/api/v1/me")).toBe(1);
    info.release({ status: 200, body: INFO });
    me.release({ status: 200, body: ME });
    await settle(() => screen.queryByText("stub files"));
    expect(screen.getByText("stub files")).toBeTruthy();
  });

  it("(b) /me answering before /info still runs configure before start", async () => {
    const info = held();
    const { count } = mount("/files", (url) => (url === "/api/v1/info" ? info.answer : url === "/api/v1/me" ? { status: 200, body: ME } : fail(404, "not_found")));
    await flush();
    await flush();
    // The person's answer is in; nothing may start before the installation's answer.
    expect(count("/api/v1/me")).toBe(1);
    expect(order).toEqual([]);
    info.release({ status: 200, body: INFO });
    await settle(() => screen.queryByText("stub files"));
    expect(order).toEqual(["configure", "start"]);
  });

  it("(c) the files page finds /me and the upload limits seeded, and /info is read once", async () => {
    const { qc, count } = mount("/files", (url) => (url === "/api/v1/info" ? { status: 200, body: INFO } : url === "/api/v1/me" ? { status: 200, body: ME } : fail(404, "not_found")));
    await settle(() => screen.queryByText("stub files"));
    expect(count("/api/v1/info")).toBe(1);
    expect(count("/api/v1/me")).toBe(1);
    // What FilesPage's readMe and readLimits do: fetchQuery under the same keys, with the same freshness.
    const mine = await qc.fetchQuery({ queryKey: queryKey("me"), queryFn: () => getMe(), staleTime: 5 * 60_000 });
    const limits = await readLimits(qc);
    expect(mine.personal_folder_id).toBe("fld_root");
    expect(limits).toEqual(INFO.limits);
    expect(count("/api/v1/info")).toBe(1);
    expect(count("/api/v1/me")).toBe(1);
  });

  it("(d) a /me failure shows the retry screen", async () => {
    mount("/files", (url) => (url === "/api/v1/info" ? { status: 200, body: {} } : fail(503, "unavailable")));
    await flush();
    expect(screen.getByTestId("boot-retry")).toBeTruthy();
    expect(order).toEqual(["configure"]);
  });

  it("(d) a 401 on /me is signed out: no retry screen, nothing started", async () => {
    mount("/files", (url) => (url === "/api/v1/info" ? { status: 200, body: {} } : fail(401, "unauthorized")));
    await flush();
    await flush();
    expect(screen.queryByTestId("boot-retry")).toBeNull();
    expect(order).toEqual(["configure"]);
  });

  it("(d) a /me failure that arrives before /info is still the retry screen", async () => {
    const info = held();
    mount("/files", (url) => (url === "/api/v1/info" ? info.answer : fail(503, "unavailable")));
    await flush();
    await flush();
    expect(screen.queryByTestId("boot-retry")).toBeNull();
    info.release({ status: 200, body: {} });
    await flush();
    expect(screen.getByTestId("boot-retry")).toBeTruthy();
  });
});
