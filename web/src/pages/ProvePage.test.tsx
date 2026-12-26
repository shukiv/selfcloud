// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { ThemeProvider } from "../theme/theme";
import { setLang } from "../lib/i18n";
import { session } from "../lib/session";
import { fail, stubFetch } from "../test/fetchStub";
import ProvePage from "./ProvePage";

const BAD_LINK = "This link has expired or was already used. Ask whoever invited you to send a new one.";

function renderPage() {
  return render(
    <ThemeProvider>
      <ProvePage />
    </ThemeProvider>,
  );
}

const PROOF_URL = "/api/v1/auth/email-proof";
const SIGN_IN_FIRST = "Sign in as the user who asked for this link, then open the link from the mail again.";

function signIn() {
  session.set({
    user: { id: "usr_1", email: "ann@example.com", display_name: "Ann", locale: "en", role: "member", status: "active" },
    account: { id: "acc_1", name: "Acme" },
    csrf: "csrf-1",
    publicLinks: false,
  });
}

describe("ProvePage asks the signed-in person to confirm the address from its mailed link", () => {
  beforeEach(async () => {
    await setLang("en");
    window.history.replaceState(null, "", "/prove");
  });
  afterEach(() => {
    session.set(null);
    window.history.replaceState(null, "", "/");
  });

  it("does not call the server on load; Confirm posts the fragment's token once and shows done", async () => {
    signIn();
    const { calls } = stubFetch(() => ({ status: 204 }));
    window.history.replaceState(null, "", "/prove#token=tok_proof");
    renderPage();
    expect(await screen.findByText("Prove that ann@example.com is your address, for Ann in Acme.")).toBeTruthy();
    expect(window.location.hash).toBe("");
    expect(calls.filter((c) => c.url === PROOF_URL)).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    expect(await screen.findByText("Your email address is proved.")).toBeTruthy();
    const posts = calls.filter((c) => c.url === PROOF_URL);
    expect(posts).toHaveLength(1);
    expect(posts[0].method).toBe("POST");
    expect(posts[0].body).toEqual({ token: "tok_proof" });
    // The token travels in the body only, never in an address.
    expect(calls.every((c) => !c.url.includes("tok_proof"))).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Shared with me" }));
    await waitFor(() => expect(window.location.pathname).toBe("/shared"));
  });

  it("signed out it shows the sign-in message and a Sign in button, and sends nothing", async () => {
    const { calls } = stubFetch(() => ({ status: 204 }));
    window.history.replaceState(null, "", "/prove#token=tok_out");
    renderPage();
    expect(await screen.findByText(SIGN_IN_FIRST)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Confirm" })).toBeNull();
    expect(calls).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    await waitFor(() => expect(window.location.pathname).toBe("/login"));
    expect(window.location.search).toBe("");
  });

  it("a Forbidden answer shows the sign-in message", async () => {
    signIn();
    stubFetch(() => fail(403, "forbidden"));
    window.history.replaceState(null, "", "/prove#token=tok_other");
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Confirm" }));
    expect(await screen.findByText(SIGN_IN_FIRST)).toBeTruthy();
  });

  it("a disabled user is told so, not sent to sign in again", async () => {
    signIn();
    stubFetch(() => fail(403, "user_disabled"));
    window.history.replaceState(null, "", "/prove#token=tok_off");
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Confirm" }));
    expect(await screen.findByText("This account cannot sign in. Ask the account owner for help.")).toBeTruthy();
    expect(screen.queryByText(SIGN_IN_FIRST)).toBeNull();
  });

  it("a refused token shows the bad-link message the verify page shows", async () => {
    signIn();
    stubFetch(() => fail(400, "invalid_request"));
    window.history.replaceState(null, "", "/prove#token=tok_bad");
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Confirm" }));
    expect(await screen.findByText(BAD_LINK)).toBeTruthy();
  });

  it("a link with no token is the bad-link message, and nothing is sent", async () => {
    signIn();
    const { calls } = stubFetch(() => ({ status: 204 }));
    renderPage();
    expect(await screen.findByText(BAD_LINK)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Confirm" })).toBeNull();
    expect(calls).toHaveLength(0);
  });
});
