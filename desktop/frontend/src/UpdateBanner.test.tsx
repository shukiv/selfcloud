import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { Children, isValidElement, type ReactElement, type ReactNode } from "react";
import { Button } from "antd";
import en from "./i18n/en.json";
import he from "./i18n/he.json";
import UpdateBanner from "./UpdateBanner";

// findButton walks a rendered element tree (no DOM is needed) for the antd button that carries the click handler.
function findButton(node: ReactNode): ReactElement<{ href?: string; onClick: (e: unknown) => void }> | undefined {
  if (!isValidElement(node)) return undefined;
  const props = node.props as { children?: ReactNode; message?: ReactNode; onClick?: unknown };
  if (node.type === Button) return node as ReactElement<{ href?: string; onClick: (e: unknown) => void }>;
  for (const child of [props.message, ...Children.toArray(props.children)]) {
    const found = findButton(child);
    if (found) return found;
  }
  return undefined;
}

describe("UpdateBanner", () => {
  it("shows the version and a link to the release", () => {
    const markup = renderToStaticMarkup(
      <UpdateBanner
        t={en}
        notice={{ Version: "1.2.4", URL: "https://github.com/shukiv/selfcloud/releases/tag/v1.2.4" }}
        dismiss={vi.fn()}
        open={vi.fn()}
      />,
    );

    expect(markup).toContain("Selfcloud Desktop 1.2.4 is available");
    expect(markup).toContain("Download from");
    expect(markup).toContain("<bdi>github.com</bdi>");
  });

  it("renders the link as a button with no href", () => {
    const markup = renderToStaticMarkup(
      <UpdateBanner
        t={en}
        notice={{ Version: "1.2.4", URL: "https://github.com/shukiv/selfcloud/releases/tag/v1.2.4" }}
        dismiss={vi.fn()}
        open={vi.fn()}
      />,
    );

    expect(markup).not.toContain("href=");
    expect(markup).not.toContain("<a ");
    expect(markup).toMatch(/<button[^>]*>.*Download from.*<bdi>github.com<\/bdi>/);
  });

  it("opens the system browser once when the button is clicked", () => {
    const open = vi.fn();
    const tree = UpdateBanner({
      t: en,
      notice: { Version: "1.2.4", URL: "https://github.com/shukiv/selfcloud/releases/tag/v1.2.4" },
      dismiss: vi.fn(),
      open,
    });
    const button = findButton(tree);

    expect(button).toBeDefined();
    expect(button?.props.href).toBeUndefined();
    button?.props.onClick({ preventDefault: vi.fn() });
    expect(open).toHaveBeenCalledTimes(1);
  });

  it("names the host of a server link", () => {
    const markup = renderToStaticMarkup(
      <UpdateBanner
        t={en}
        notice={{ Version: "1.2.4", URL: "https://downloads.example.org/selfcloud/" }}
        dismiss={vi.fn()}
        open={vi.fn()}
      />,
    );

    expect(markup).toContain("<bdi>downloads.example.org</bdi>");
  });

  it("keeps the port in the host", () => {
    const markup = renderToStaticMarkup(
      <UpdateBanner
        t={en}
        notice={{ Version: "1.2.4", URL: "https://files.example.org:8443/get" }}
        dismiss={vi.fn()}
        open={vi.fn()}
      />,
    );

    expect(markup).toContain("<bdi>files.example.org:8443</bdi>");
  });

  it("falls back to plain Download when the url does not parse", () => {
    const markup = renderToStaticMarkup(
      <UpdateBanner
        t={en}
        notice={{ Version: "1.2.4", URL: "not a url" }}
        dismiss={vi.fn()}
        open={vi.fn()}
      />,
    );

    expect(markup).toContain("Download");
    expect(markup).not.toContain("<bdi>");
  });

  it("names the real host, not a userinfo look-alike", () => {
    const markup = renderToStaticMarkup(
      <UpdateBanner
        t={en}
        notice={{ Version: "1.2.4", URL: "https://github.com@evil.example/x" }}
        dismiss={vi.fn()}
        open={vi.fn()}
      />,
    );

    expect(markup).toContain("<bdi>evil.example</bdi>");
    expect(markup).not.toContain("<bdi>github.com</bdi>");
  });

  it("names the punycode host, not a Unicode look-alike", () => {
    const markup = renderToStaticMarkup(
      <UpdateBanner
        t={en}
        notice={{ Version: "1.2.4", URL: "https://g\u0456thub.com/x" }}
        dismiss={vi.fn()}
        open={vi.fn()}
      />,
    );

    const host = /<bdi>([^<]*)<\/bdi>/.exec(markup)?.[1] ?? "";
    expect(host.startsWith("xn--")).toBe(true);
    expect(host).not.toBe("g\u0456thub.com");
    expect(markup).not.toContain("<bdi>github.com</bdi>");
  });

  it("keeps the host left to right in Hebrew", () => {
    const markup = renderToStaticMarkup(
      <UpdateBanner
        t={he}
        notice={{ Version: "1.2.4", URL: "https://github.com/shukiv/selfcloud/releases/tag/v1.2.4" }}
        dismiss={vi.fn()}
        open={vi.fn()}
      />,
    );

    expect(markup).toContain("הורדה מ-");
    expect(markup).toContain("<bdi>github.com</bdi>");
  });
});
