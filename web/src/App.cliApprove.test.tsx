// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, render, screen, waitFor } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router-dom";
import { beforeAll, beforeEach, describe, expect, it } from "vitest";
import { Direction, Gate } from "./App";
import { loadCliText } from "./lib/cli/cliText";
import { setLang } from "./lib/i18n";
import { session, type Session } from "./lib/session";
import type { User } from "./lib/types";
import { ThemeProvider } from "./theme/theme";

function renderAt(path: string) {
  const router = createMemoryRouter([{ path: "*", element: <Gate /> }], { initialEntries: [path] });
  render(
    <ThemeProvider>
      <Direction>
        <RouterProvider router={router} />
      </Direction>
    </ThemeProvider>,
  );
  return router;
}

function signedAs(role: User["role"]): Session {
  return {
    user: { id: `usr_${role}`, email: `${role}@example.com`, display_name: role, locale: "en", role, status: "active" } as unknown as User,
    account: role === "admin" ? null : { id: "acc_1", name: "Acme" },
    csrf: `csrf-${role}`,
    publicLinks: false,
  } as unknown as Session;
}

beforeAll(async () => {
  await loadCliText("en");
});
beforeEach(async () => {
  window.localStorage.clear();
  window.sessionStorage.clear();
  session.set(null);
  await setLang("en");
});

describe("the approval page and the sign-in gate", () => {
  it("sends a signed-out visitor from /cli-approve to sign-in, with the page as the way back", async () => {
    const router = renderAt("/cli-approve");
    await waitFor(() => expect(router.state.location.pathname).toBe("/login"));
    expect(router.state.location.search).toBe("?next=%2Fcli-approve");
  });

  it("shows the approval form after the sign-in the gate asked for", async () => {
    const router = renderAt("/cli-approve");
    await waitFor(() => expect(router.state.location.pathname).toBe("/login"));
    act(() => session.set(signedAs("member")));
    await waitFor(() => expect(router.state.location.pathname).toBe("/cli-approve"));
    expect(await screen.findByLabelText("Code from the terminal")).toBeTruthy();
  });

  it("lets a signed-in installation admin reach the page", async () => {
    session.set(signedAs("admin"));
    renderAt("/cli-approve");
    expect(await screen.findByLabelText("Code from the terminal")).toBeTruthy();
    expect(screen.queryByText("Page not found")).toBeNull();
  });
});
