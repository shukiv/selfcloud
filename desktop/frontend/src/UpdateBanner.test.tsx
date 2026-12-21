import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import en from "./i18n/en.json";
import UpdateBanner from "./UpdateBanner";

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
    expect(markup).toContain("Download");
    expect(markup).toContain('href="https://github.com/shukiv/selfcloud/releases/tag/v1.2.4"');
  });
});
