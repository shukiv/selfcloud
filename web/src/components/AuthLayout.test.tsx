// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import AuthLayout from "./AuthLayout";
import { ThemeProvider } from "../theme/theme";
import { Direction } from "../App";
import { setLang } from "../lib/i18n";
import { brand, brandLoaded, DEFAULT_ACCENT } from "../lib/brand";

// The share variant (pb1): the open-link page asks for it, and the sign-in pages do not.
describe("AuthLayout share variant (pb1)", () => {
  it("adds auth-layout--share with variant=share, and no class without it", () => {
    const { container, rerender } = render(
      <ThemeProvider>
        <Direction>
          <AuthLayout variant="share">
            <p>form</p>
          </AuthLayout>
        </Direction>
      </ThemeProvider>,
    );
    expect(container.querySelector("main.auth-layout--share")).toBeTruthy();
    rerender(
      <ThemeProvider>
        <Direction>
          <AuthLayout>
            <p>form</p>
          </AuthLayout>
        </Direction>
      </ThemeProvider>,
    );
    expect(container.querySelector("main.auth-layout--share")).toBeNull();
    expect(container.querySelector("main.auth-layout")).toBeTruthy();
  });
});

// The sign-in brand panel (decision 245): an uploaded logo is drawn alone, as the sidebar draws it (decision 225), and the name
// is text only when there is no logo file. The brand block keeps one height, so nothing moves when the brand loads (decision 109).
function renderAuth() {
  return render(
    <ThemeProvider>
      <Direction>
        <AuthLayout>
          <p>form</p>
        </AuthLayout>
      </Direction>
    </ThemeProvider>,
  );
}

describe("AuthLayout brand (decision 245)", () => {
  beforeEach(async () => {
    window.localStorage.clear();
    await setLang("en");
    brandLoaded.set(true);
  });
  afterEach(() => {
    brandLoaded.set(false);
    brand.set({ name: "", accent: DEFAULT_ACCENT, logo_url: null, artwork: false });
  });

  it("draws an uploaded logo alone, at its own aspect, labelled with the name", () => {
    brand.set({ name: "Acme Drive", accent: DEFAULT_ACCENT, logo_url: "/brand/acme.svg", artwork: false });
    const { container } = renderAuth();
    const blocks = container.querySelectorAll(".auth-brand");
    expect(blocks.length).toBe(2);
    for (const block of blocks) {
      const img = block.querySelector("img");
      expect(img?.getAttribute("src")).toBe("/brand/acme.svg");
      expect(img?.getAttribute("alt")).toBe("Acme Drive");
      expect(img?.style.maxHeight).toBe("72px");
      expect(img?.style.maxWidth).toBe("min(320px, 100%)");
      expect(img?.style.width).toBe("auto");
      expect(img?.style.height).toBe("auto");
      expect(img?.style.objectFit).toBe("contain");
      expect(img?.getAttribute("width")).not.toBe("56");
      expect(img?.getAttribute("height")).not.toBe("56");
      expect(block.querySelector(".auth-brand-name")).toBeNull();
      expect(block.textContent).not.toContain("Acme Drive");
    }
  });

  it("draws the name as text when there is no logo file", () => {
    brand.set({ name: "Acme Drive", accent: DEFAULT_ACCENT, logo_url: null, artwork: false });
    const { container } = renderAuth();
    const blocks = container.querySelectorAll(".auth-brand");
    expect(blocks.length).toBe(2);
    for (const block of blocks) {
      expect(block.querySelector("img")).toBeNull();
      expect(block.querySelector(".auth-brand-name")?.textContent).toBe("Acme Drive");
    }
  });

  it("draws the artwork alone, from /brand/logo, with its name as alt and no name text", () => {
    brand.set({ name: "SelfCloud", accent: DEFAULT_ACCENT, logo_url: null, artwork: true });
    const { container } = renderAuth();
    for (const block of container.querySelectorAll(".auth-brand")) {
      const img = block.querySelector("img");
      expect(img?.getAttribute("src")).toBe("/brand/logo");
      expect(img?.getAttribute("alt")).toBe("SelfCloud");
      expect(img?.getAttribute("height")).toBe("64");
      expect(block.querySelector(".auth-brand-name")).toBeNull();
    }
  });

  it("keeps the brand block's height while loading and in every loaded case, so nothing moves", () => {
    brandLoaded.set(false);
    brand.set({ name: "", accent: DEFAULT_ACCENT, logo_url: null, artwork: false });
    const loading = renderAuth().container.querySelector<HTMLElement>(".auth-brand")?.style.minHeight;
    expect(loading).toBe("72px");
    const cases = [
      { name: "SelfCloud", logo_url: null, artwork: true },
      { name: "Acme Drive", logo_url: "/brand/acme.svg", artwork: false },
      { name: "Acme Drive", logo_url: null, artwork: false },
    ];
    for (const b of cases) {
      brandLoaded.set(true);
      brand.set({ name: b.name, accent: DEFAULT_ACCENT, logo_url: b.logo_url, artwork: b.artwork });
      const block = renderAuth().container.querySelector<HTMLElement>(".auth-brand");
      expect(block?.style.minHeight).toBe(loading);
    }
  });
});

// The sign-in pages use the shell's icon controls (ic2, decision 71): the language and the theme are icon buttons with a name,
// not the antd segmented switch with its words.
describe("AuthLayout controls (decision 71)", () => {
  beforeEach(async () => {
    window.localStorage.clear();
    await setLang("en");
  });

  it("shows the language and the theme as icon buttons, and no segmented switch", () => {
    const { container } = render(
      <ThemeProvider>
        <Direction>
          <AuthLayout>
            <p>form</p>
          </AuthLayout>
        </Direction>
      </ThemeProvider>,
    );
    expect(container.querySelector(".ant-segmented")).toBeNull();
    const theme = screen.getByRole("button", { name: "Theme: System" });
    expect(theme.textContent).toBe("");
    const language = screen.getByRole("button", { name: /Language/ });
    expect(language.textContent).toBe("");
  });
});
