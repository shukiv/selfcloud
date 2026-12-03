// SPDX-License-Identifier: AGPL-3.0-or-later

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { RouterProvider } from "react-router-dom";
import { loadCliText } from "../lib/cli/cliText";
import { session, type Session } from "../lib/session";
import { get } from "../lib/store";
import { fail, stubFetch, type Call } from "../test/fetchStub";
import CliApprovePage from "./CliApprovePage";
import { Gate } from "../App";
import { translate } from "../lib/i18n";
import { createAppRouter, location } from "../lib/router";
import { ThemeProvider } from "../theme/theme";

// The page keeps a typed code for this tab under this one key while a session ends and the person signs in again.
const KEPT_KEY = "selfcloud.cli.code";

const page = () => (
  <ThemeProvider>
    <CliApprovePage />
  </ThemeProvider>
);

function signedAs(id: string): Session {
  return {
    user: { id, email: `${id}@example.com`, display_name: id, role: "member", locale: "en", status: "active" },
    account: null,
    csrf: `csrf-${id}`,
    publicLinks: false,
  } as unknown as Session;
}

const request = {
  client_name: "selfcloud CLI on laptop",
  client_ip: "203.0.113.7",
  user_agent: "selfcloud/1.0",
  created_at: "2026-11-10T08:00:00Z",
  expires_at: "2026-11-10T08:10:00Z",
};

// The page's words are their own catalogue, which the page loads itself. These tests read them at once, so they preload it;
// the lazy path is tested in CliApprovePage.lazy.test.tsx.
beforeAll(() => loadCliText("en"));
beforeEach(() => {
  window.sessionStorage.clear();
  session.set(signedAs("olivia"));
});
afterEach(() => {
  session.set(null);
  window.sessionStorage.clear();
  window.history.replaceState(null, "", "/");
  location.set({ path: "/", search: "" });
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

// The code is typed into the page and sent in the body. It is never read from the address, and the page does not put it there.
describe("the approval page", () => {
  it("looks up the typed code in the body, never in the address", async () => {
    const before = window.location.href;
    const { calls } = stubFetch((c: Call) => {
      if (c.url === "/api/v1/auth/cli/lookup") return { status: 200, body: request };
      return fail(404, "not_found");
    });
    render(page());
    fireEvent.change(screen.getByLabelText("Code from the terminal"), { target: { value: "bcdf-ghjk" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByText("selfcloud CLI on laptop");
    expect(screen.getByText("203.0.113.7")).toBeTruthy();
    expect(calls).toHaveLength(1);
    expect(calls[0].body).toEqual({ user_code: "bcdf-ghjk" });
    expect(window.location.href).toBe(before);
  });

  // The name is the terminal's own choice, and the page says so; it warns against a code someone else gave the person
  // (device-code phishing, decision 125).
  it("says the terminal named the sign-in, and warns against a code someone else gave", async () => {
    stubFetch((c: Call) => {
      if (c.url === "/api/v1/auth/cli/lookup") return { status: 200, body: request };
      return fail(404, "not_found");
    });
    render(page());
    fireEvent.change(screen.getByLabelText("Code from the terminal"), { target: { value: "BCDFGHJK" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByText("selfcloud CLI on laptop");
    expect(screen.getByText("The name was chosen by the terminal. It is not checked.")).toBeTruthy();
    expect(screen.getByText(/Approve only a code you started yourself/)).toBeTruthy();
  });

  it("approves the shown sign-in with the same code, then says it is done", async () => {
    const { calls } = stubFetch((c: Call) => {
      if (c.url === "/api/v1/auth/cli/lookup") return { status: 200, body: request };
      if (c.url === "/api/v1/auth/cli/approve") return { status: 200, body: { status: "approved" } };
      return fail(404, "not_found");
    });
    render(page());
    fireEvent.change(screen.getByLabelText("Code from the terminal"), { target: { value: "BCDFGHJK" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("button", { name: "Approve sign-in" }));
    await screen.findByText("Approved. You can go back to the terminal.");
    const approve = calls.find((c) => c.url === "/api/v1/auth/cli/approve");
    expect(approve?.body).toEqual({ user_code: "BCDFGHJK" });
  });

  it("'Not me' leaves the sign-in unapproved and sends nothing", async () => {
    const { calls } = stubFetch((c: Call) => {
      if (c.url === "/api/v1/auth/cli/lookup") return { status: 200, body: request };
      return fail(404, "not_found");
    });
    render(page());
    fireEvent.change(screen.getByLabelText("Code from the terminal"), { target: { value: "BCDFGHJK" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("button", { name: "Not me" }));
    await waitFor(() => expect(screen.getByLabelText("Code from the terminal")).toBeTruthy());
    expect(calls.some((c) => c.url === "/api/v1/auth/cli/approve")).toBe(false);
  });

  it("a wrong code says so, and nothing is approved", async () => {
    const { calls } = stubFetch((c: Call) => {
      if (c.url === "/api/v1/auth/cli/lookup") return fail(400, "wrong_code", { reason: "wrong_code" });
      return fail(404, "not_found");
    });
    render(page());
    fireEvent.change(screen.getByLabelText("Code from the terminal"), { target: { value: "BCDFGHJK" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByText("That code doesn't match a sign-in. Check it and try again.");
    expect(calls.some((c) => c.url === "/api/v1/auth/cli/approve")).toBe(false);
  });

  it("a must-change user is told to change the password first", async () => {
    stubFetch((c: Call) => {
      if (c.url === "/api/v1/auth/cli/lookup") return { status: 200, body: request };
      if (c.url === "/api/v1/auth/cli/approve") return fail(403, "forbidden", { reason: "password_change_required" });
      return fail(404, "not_found");
    });
    render(page());
    fireEvent.change(screen.getByLabelText("Code from the terminal"), { target: { value: "BCDFGHJK" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("button", { name: "Approve sign-in" }));
    await screen.findByText("Change your password first, then approve the sign-in.");
  });
});

// renderApp renders the gate, so a 401 the page meets is answered by the same sign-in redirect the app uses.
function renderApp() {
  window.history.replaceState(null, "", "/cli-approve");
  location.set({ path: "/cli-approve", search: "" });
  const router = createAppRouter([{ path: "*", element: <Gate /> }]);
  render(
    <ThemeProvider>
      <RouterProvider router={router} />
    </ThemeProvider>,
  );
  return router;
}

describe("the page across a session that ends", () => {
  it("keeps the typed code for the sign-in return on a 401, then fills it after signing back in", async () => {
    stubFetch((c: Call) => {
      if (c.url === "/api/v1/auth/cli/lookup") return fail(401, "unauthenticated");
      return fail(404, "not_found");
    });
    renderApp();
    fireEvent.change(await screen.findByLabelText("Code from the terminal"), { target: { value: "BCDFGHJK" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(window.location.pathname).toBe("/login"));
    expect(new URLSearchParams(window.location.search).get("next")).toBe("/cli-approve");
    expect(get(session)).toBeNull();
    const kept = window.sessionStorage.getItem(KEPT_KEY);
    expect(kept).not.toBeNull();
    expect((JSON.parse(kept ?? "{}") as { code?: string }).code).toBe("BCDFGHJK");

    act(() => session.set(signedAs("olivia")));
    await waitFor(() => expect(window.location.pathname).toBe("/cli-approve"));
    await screen.findByLabelText("Code from the terminal");
    await waitFor(() => expect((screen.getByLabelText("Code from the terminal") as HTMLInputElement).value).toBe("BCDFGHJK"), { timeout: 20_000 });
    expect(window.sessionStorage.getItem(KEPT_KEY)).not.toBeNull();
    fireEvent.change(screen.getByLabelText("Code from the terminal"), { target: { value: "BCDFGHJK" } });
    expect(window.sessionStorage.getItem(KEPT_KEY)).toBeNull();
  });

  it("fills a code kept in this tab, and forgets it when the field changes", async () => {
    window.sessionStorage.setItem(KEPT_KEY, JSON.stringify({ code: "BCDFGHJK", at: Date.now(), user: "olivia" }));
    render(page());
    await waitFor(() => expect((screen.getByLabelText("Code from the terminal") as HTMLInputElement).value).toBe("BCDFGHJK"));
    expect(window.sessionStorage.getItem(KEPT_KEY)).not.toBeNull();
    fireEvent.change(screen.getByLabelText("Code from the terminal"), { target: { value: "BCDFGHJK" } });
    expect(window.sessionStorage.getItem(KEPT_KEY)).toBeNull();
  });

  it("fills the kept code when the page mounts again for the same person", async () => {
    window.sessionStorage.setItem(KEPT_KEY, JSON.stringify({ code: "BCDFGHJK", at: Date.now(), user: "olivia" }));
    const first = render(page());
    await waitFor(() => expect((screen.getByLabelText("Code from the terminal") as HTMLInputElement).value).toBe("BCDFGHJK"));
    first.unmount();
    render(page());
    await waitFor(() => expect((screen.getByLabelText("Code from the terminal") as HTMLInputElement).value).toBe("BCDFGHJK"));
  });

  it("does not fill a code kept for another person, and removes the key", async () => {
    window.sessionStorage.setItem(KEPT_KEY, JSON.stringify({ code: "BCDFGHJK", at: Date.now(), user: "marcus" }));
    render(page());
    await waitFor(() => expect(window.sessionStorage.getItem(KEPT_KEY)).toBeNull());
    expect((screen.getByLabelText("Code from the terminal") as HTMLInputElement).value).toBe("");
  });

  it("does not fill a code kept without a person, and removes the key", async () => {
    window.sessionStorage.setItem(KEPT_KEY, JSON.stringify({ code: "BCDFGHJK", at: Date.now() }));
    render(page());
    await waitFor(() => expect(window.sessionStorage.getItem(KEPT_KEY)).toBeNull());
    expect((screen.getByLabelText("Code from the terminal") as HTMLInputElement).value).toBe("");
  });

  it("does not fill a code kept longer than ten minutes, and removes it", () => {
    window.sessionStorage.setItem(KEPT_KEY, JSON.stringify({ code: "BCDFGHJK", at: Date.now() - 10 * 60_000 - 1, user: "olivia" }));
    render(page());
    const field = screen.getByLabelText("Code from the terminal") as HTMLInputElement;
    expect(field.value).toBe("");
    expect(window.sessionStorage.getItem(KEPT_KEY)).toBeNull();
  });
});

describe("the page's own words", () => {
  it("never says the password sentence, even for a 401 that cannot redirect", async () => {
    session.set(null);
    stubFetch((c: Call) => {
      if (c.url === "/api/v1/auth/cli/lookup") return fail(401, "unauthenticated");
      return fail(404, "not_found");
    });
    render(page());
    fireEvent.change(screen.getByLabelText("Code from the terminal"), { target: { value: "BCDFGHJK" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByText("Your session has ended. Sign in again.");
    expect(document.body.textContent ?? "").not.toContain(translate("en", "error.unauthenticated"));
  });

  it("an installation admin still gets the page's own refusal sentence", async () => {
    session.set({
      user: { id: "ada", email: "ada@example.com", display_name: "Ada", role: "admin", locale: "en", status: "active" },
      account: null,
      csrf: "csrf-ada",
      publicLinks: false,
    } as unknown as Session);
    stubFetch((c: Call) => {
      if (c.url === "/api/v1/auth/cli/lookup") return { status: 200, body: request };
      if (c.url === "/api/v1/auth/cli/approve") return fail(403, "forbidden");
      return fail(404, "not_found");
    });
    render(page());
    fireEvent.change(screen.getByLabelText("Code from the terminal"), { target: { value: "BCDFGHJK" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByRole("button", { name: "Approve sign-in" }));
    await screen.findByText("An installation admin can't approve a terminal sign-in.");
  });
});
