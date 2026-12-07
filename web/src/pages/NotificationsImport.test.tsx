// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App as AntdApp } from "antd";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest";

import { session, type Session } from "../lib/session";
import { fail, stubFetch, type Answer, type Call } from "../test/fetchStub";
import { loadNotifications } from "../lib/notifications/i18n";
import NotificationsPage from "./NotificationsPage";

beforeAll(async () => {
  await loadNotifications("en");
});

function signedIn(): Session {
  return {
    user: { id: "usr_olivia", email: "olivia@example.com", display_name: "Olivia", role: "member", locale: "en", status: "active" },
    account: { id: "acc_1", name: "Acme" },
    csrf: "csrf",
    publicLinks: false,
  } as unknown as Session;
}

beforeEach(() => session.set(signedIn()));
afterEach(() => session.set(null));

function client(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
}

function Where() {
  const l = useLocation();
  return <div data-testid="where">{l.pathname + l.search}</div>;
}

function mount() {
  return render(
    <QueryClientProvider client={client()}>
      <AntdApp>
        <MemoryRouter initialEntries={["/notifications"]}>
          <Where />
          <Routes>
            <Route path="/notifications" element={<NotificationsPage />} />
          </Routes>
        </MemoryRouter>
      </AntdApp>
    </QueryClientProvider>,
  );
}

const ok = (body: unknown): Answer => ({ status: 200, body });
const isList = (c: Call) => c.method === "GET" && (c.url.startsWith("/api/v1/notifications?") || c.url === "/api/v1/notifications");
const isSettings = (c: Call) => c.url === "/api/v1/notifications/settings";

const imported = {
  id: "ntf_abcdefgh",
  kind: "import_done",
  node_id: "nod_abcdefgh",
  item_name: "photos.zip",
  folder_name: "My files",
  import_id: "imp_abcdefgh",
  files: 12,
  dirs: 3,
  skipped: 1,
  created_at: "2026-11-07T10:00:00Z",
};

describe("the notifications page: an import's line", () => {
  it("says how the import ended, as a sentence, and shows no raw ID", async () => {
    stubFetch((c) => (isList(c) ? ok({ items: [imported] }) : isSettings(c) ? ok({ email: true }) : fail(404, "not_found")));
    const { container } = mount();
    await screen.findByRole("button", { name: /Your import of photos\.zip into My files finished: 12 files and 3 folders\. Not copied again, because they were already in the folder: 1 entry\./ });
    expect(container.textContent).not.toMatch(/ntf_|nod_|imp_/);
  });

  it("marks it read and goes to the report of its import", async () => {
    const { calls } = stubFetch((c) => {
      if (c.method === "POST" && c.url === "/api/v1/notifications/ntf_abcdefgh/read") return { status: 204 };
      if (isList(c)) return ok({ items: [imported] });
      return isSettings(c) ? ok({ email: true }) : fail(404, "not_found");
    });
    mount();
    fireEvent.click(await screen.findByRole("button", { name: /Your import of photos\.zip/ }));
    await waitFor(() => expect(screen.getByTestId("where").textContent).toBe("/imports/imp_abcdefgh"));
    expect(calls.some((c) => c.method === "POST" && c.url === "/api/v1/notifications/ntf_abcdefgh/read")).toBe(true);
  });

  it("does not open an import whose ID is not valid, and says so", async () => {
    stubFetch((c) =>
      isList(c) ? ok({ items: [{ ...imported, import_id: "../x" }] }) : isSettings(c) ? ok({ email: true }) : fail(404, "not_found"),
    );
    mount();
    fireEvent.click(await screen.findByRole("button", { name: /Your import of photos\.zip/ }));
    expect(screen.getByTestId("where").textContent).toBe("/notifications");
    expect(await screen.findByText("This notification has no file to open.")).toBeTruthy();
  });
});