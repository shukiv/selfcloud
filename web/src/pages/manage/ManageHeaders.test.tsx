// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, screen, within } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { App } from "antd";
import { afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { createQueryClient } from "../../lib/query";
import { session, type Session } from "../../lib/session";
import { loadAdminText } from "../../lib/manage/adminText";
import { stubFetch } from "../../test/fetchStub";
import { DESKTOP, setViewport } from "../../test/viewport";
import LabelsPage from "./LabelsPage";
import SpacesPage from "./SpacesPage";

// A Manage page is drawn with its admin catalogue, and its column titles come from the main catalogue with the rest of
// the page's words.
function signedAs(): Session {
  return {
    user: { id: "usr_owen", email: "owen@example.com", display_name: "Owen", role: "owner", locale: "en", status: "active" },
    account: { id: "acc_1", name: "Acme" },
    csrf: "csrf-owen",
    publicLinks: false,
  } as unknown as Session;
}

function renderIn(page: "labels" | "spaces") {
  const qc = createQueryClient();
  render(
    <App>
      <QueryClientProvider client={qc}>{page === "labels" ? <LabelsPage /> : <SpacesPage />}</QueryClientProvider>
    </App>,
  );
}

beforeAll(async () => {
  await loadAdminText("en");
});

let restoreViewport: () => void = () => undefined;
beforeEach(() => {
  session.set(signedAs());
  restoreViewport = setViewport(DESKTOP);
});
afterEach(() => {
  session.set(null);
  restoreViewport();
});

const NOTE = { id: "lbf_note", name: "Note", type: "text", restricted: false, choices: [], values: 0 };
const SPACE = {
  id: "fld_1",
  name: "Plans",
  kind: "team",
  root_node_id: "nod_1",
  members_only: false,
  sharing_managers_only: false,
  no_download_for_viewers: false,
  allow_links: true,
  created_at: "2026-10-01T00:00:00Z",
  updated_at: "2026-10-01T00:00:00Z",
};

describe("the column titles of a Manage list are named in words", () => {
  it("Labels names its columns in words, never with a key", async () => {
    stubFetch(() => ({ status: 200, body: { items: [NOTE] } }));
    renderIn("labels");
    const region = await screen.findByRole("region", { name: "Labels" });
    expect(within(region).getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Name", "Type", "Restricted", "Items with a value", "Actions"]);
  });

  it("Team spaces names its columns in words, never with a key", async () => {
    stubFetch((c) => (c.url.startsWith("/api/v1/accounts/acc_1/folders") ? { status: 200, body: { items: [SPACE] } } : { status: 404, body: {} }));
    renderIn("spaces");
    const region = await screen.findByRole("region", { name: "Team spaces" });
    expect(within(region).getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Name", "Access", "Actions"]);
  });
});
