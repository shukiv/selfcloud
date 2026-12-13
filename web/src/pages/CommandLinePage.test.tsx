// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeAll, afterEach, describe, expect, it } from "vitest";
import { loadCliText } from "../lib/cli/cliText";
import { publicUrl } from "../lib/auth";
import CommandLinePage from "./CommandLinePage";

beforeAll(() => loadCliText("en"));
afterEach(() => publicUrl.set(""));

function renderPage() {
  return render(<MemoryRouter><CommandLinePage /></MemoryRouter>);
}

describe("Command line and desktop", () => {
  it("shows all five sections and uses public_url in install and sign-in commands", async () => {
    publicUrl.set("https://drive.example/base/");
    renderPage();
    expect(await screen.findByRole("heading", { name: "Command line and desktop" })).toBeTruthy();
    for (const title of ["Install on Linux", "Sign in", "Mount the drive", "Update", "Windows desktop"]) {
      expect(screen.getByRole("heading", { name: title })).toBeTruthy();
    }
    expect(screen.getByText("curl -fsSL https://drive.example/base/install.sh | sh")).toBeTruthy();
    expect(screen.getByText("selfcloud login --url https://drive.example/base")).toBeTruthy();
    expect(screen.getByText("selfcloud update")).toBeTruthy();
    expect(screen.getByText("Not available to download yet.")).toBeTruthy();
  });

  it.each(["javascript:alert(1)", ""]) ("falls back to the page origin for an unsafe or empty public_url (%s)", async (value) => {
    publicUrl.set(value);
    renderPage();
    expect(await screen.findByText(`curl -fsSL ${window.location.origin}/install.sh | sh`)).toBeTruthy();
    expect(screen.getByText(`selfcloud login --url ${window.location.origin}`)).toBeTruthy();
  });

  it.each([
    ["https://h.example/a;b", "https://h.example"],
    ["https://h.example/sub/", "https://h.example/sub"],
    ["https://h.example:8443/sub/", "https://h.example:8443/sub"],
  ])("uses only a plain URL path for %s", async (value, expected) => {
    publicUrl.set(value);
    renderPage();
    expect(await screen.findByText(`curl -fsSL ${expected}/install.sh | sh`)).toBeTruthy();
    expect(screen.getByText(`selfcloud login --url ${expected}`)).toBeTruthy();
  });

  it("falls back for a hostname containing shell metacharacters", async () => {
    publicUrl.set("https://x$(id).com");
    renderPage();
    expect(await screen.findByText(`curl -fsSL ${window.location.origin}/install.sh | sh`)).toBeTruthy();
    expect(screen.getByText(`selfcloud login --url ${window.location.origin}`)).toBeTruthy();
  });

  it("links to Signed-in devices from the introduction", async () => {
    renderPage();
    const intro = await screen.findByText(/Install the command-line client/);
    expect(within(intro.parentElement as HTMLElement).getAllByRole("link", { name: "Signed-in devices" })[0].getAttribute("href")).toBe("/devices");
  });
});
