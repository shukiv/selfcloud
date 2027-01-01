// SPDX-License-Identifier: AGPL-3.0-or-later

import { renderWithApp as render } from "../test/renderWithApp";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { session, type Session } from "../lib/session";
import { setLang } from "../lib/i18n";
import { fail, stubFetch, type Answer } from "../test/fetchStub";
import { setSignInInfo, SIGNED_OUT_PATH } from "../lib/outsideSignIn";
import { stubLocationAssign } from "../test/locationStub";
import ChangePasswordPage from "./ChangePasswordPage";

const member = { id: "usr_m", email: "mateo@example.com", display_name: "Mateo", role: "member", locale: "en", status: "active" };

function signedIn(extra: Partial<Session> = {}): Session {
  return { user: member, account: null, csrf: "csrf", publicLinks: false, ...extra } as unknown as Session;
}

beforeEach(async () => {
  stubFetch(({ url }) => url === "/api/v1/auth/logout" ? { status: 204 } : { status: 200, body: {} });
  await setLang("en");
});
afterEach(() => session.set(null));

describe("the change-password page", () => {
  it("when the person is forced to change, it says so and offers a sign-out", () => {
    session.set(signedIn({ mustChange: true }));
    render(<ChangePasswordPage forced />);
    expect(screen.getByText("Choose a new password before you continue. Nothing else is open until you do.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Sign out" })).toBeTruthy();
    expect(document.getElementById("change-current")).toBeTruthy();
  });

  it("during an impersonation it says why, and shows no form", () => {
    session.set(signedIn({ impersonation: { endsAt: "2026-10-31T13:00:00Z" } }));
    render(<ChangePasswordPage />);
    expect(screen.getByRole("alert").textContent).toContain("You can't do this while signed in as another person.");
    expect(document.getElementById("change-current")).toBeNull();
    expect(screen.queryByRole("button", { name: "Change password" })).toBeNull();
  });
});

describe("the forced page's sign-out with an outside sign-in page (decision 204)", () => {
  let assign: ReturnType<typeof stubLocationAssign>;

  beforeEach(() => {
    window.sessionStorage.clear();
    window.history.replaceState(null, "", "/change-password");
    setSignInInfo(null);
    assign = stubLocationAssign();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    setSignInInfo(null);
    window.sessionStorage.clear();
  });

  it("keeps the forced page open on failure and leaves when a retry succeeds", async () => {
    let attempts = 0;
    stubFetch(() => ++attempts === 1 ? fail(500, "internal") : { status: 204 });
    session.set(signedIn({ mustChange: true }));
    render(<ChangePasswordPage forced />);
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await screen.findByRole("dialog", { name: "You are still signed in" });
    expect(window.location.pathname).toBe("/change-password");
    expect(assign).not.toHaveBeenCalled();
    expect(document.getElementById("change-current")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(window.location.pathname).toBe("/login"));
  });

  it("stops an in-flight password change on failed sign-out and shows its error without resending it", async () => {
    const { calls } = stubFetch(({ url }) => url === "/api/v1/me/password"
      ? new Promise<Answer>(() => {})
      : fail(500, "internal"));
    session.set(signedIn({ mustChange: true }));
    render(<ChangePasswordPage forced />);
    for (const id of ["change-current", "change-password", "change-confirm"]) {
      fireEvent.change(document.getElementById(id)!, { target: { value: "a".repeat(16) } });
    }
    const submit = screen.getByRole("button", { name: "Change password" }) as HTMLButtonElement;
    fireEvent.click(submit);
    const writes = () => calls.filter((c) => c.url === "/api/v1/me/password");
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(submit.disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await screen.findByRole("dialog", { name: "You are still signed in" });
    expect(writes()[0].signal?.aborted).toBe(true);
    await screen.findByText("Something went wrong. Try again.");
    await waitFor(() => expect(submit.disabled).toBe(false));
    expect(submit.classList.contains("ant-btn-loading")).toBe(false);
    expect(writes()).toHaveLength(1);
  });

  it("goes to the signed-out URL when one is set", async () => {
    setSignInInfo({ externalUrl: "https://id.example.com/sign-in?next={next}", signedOutUrl: "https://id.example.com/signed-out", password: false });
    session.set(signedIn({ mustChange: true }));
    render(<ChangePasswordPage forced />);
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(assign).toHaveBeenCalledWith("https://id.example.com/signed-out"));
  });

  it("shows the signed-out page when only the outside sign-in page is set", async () => {
    setSignInInfo({ externalUrl: "https://id.example.com/sign-in?next={next}", signedOutUrl: "", password: false });
    session.set(signedIn({ mustChange: true }));
    render(<ChangePasswordPage forced />);
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(window.location.pathname).toBe(SIGNED_OUT_PATH));
    expect(assign).not.toHaveBeenCalled();
  });

  it("goes to /login when neither is set", async () => {
    session.set(signedIn({ mustChange: true }));
    render(<ChangePasswordPage forced />);
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(window.location.pathname).toBe("/login"));
    expect(assign).not.toHaveBeenCalled();
  });
});
