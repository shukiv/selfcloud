import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { ConfigProvider } from "antd";
import type { ReactNode } from "react";
import { dictionaries } from "./i18n";
import MountModal, { MountPathInput } from "./MountModal";
import SignIn from "./SignIn";
import MountsTable from "./MountsTable";
import AboutTab from "./AboutTab";
import { elideMountLocation } from "./viewModels";

vi.mock("antd", async (importOriginal) => {
  const antd = await importOriginal<typeof import("antd")>();
  return { ...antd, Modal: ({ children }: { children?: ReactNode }) => <div>{children}</div> };
});

vi.mock("./bindings", () => ({
  MountService: () => ({}),
  AuthService: () => ({}),
}));

const idle = { ReadOnly: false, Pending: 0, Blocked: 0, Files: null, Notes: null };

describe("mount layout", () => {
  it("shows the WinFsp notice with its translated label", () => {
    const markup = renderToStaticMarkup(
      <ConfigProvider>
        <AboutTab t={dictionaries.en} msg={{ error: () => undefined } as never} />
      </ConfigProvider>,
    );
    expect(markup).toContain("Windows filesystem support");
    expect(markup).toContain("WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos");
    expect(markup).toContain('href="https://github.com/winfsp/winfsp"');
    expect(markup).toContain("Third-party notices");
    for (const [locale, words] of Object.entries(dictionaries)) {
      expect(words.winfspLabel, locale).toBeTruthy();
      expect(words.thirdPartyNotices, locale).toBeTruthy();
      expect(words.thirdPartyNoticesLoading, locale).toBeTruthy();
      expect(words.thirdPartyNoticesError, locale).toBeTruthy();
    }
  });

  it("keeps Hebrew path and server inputs left-to-right on the input elements", () => {
    const t = dictionaries.he;
    const msg = { error: () => undefined, success: () => undefined } as never;
    const pathInput = renderToStaticMarkup(
      <ConfigProvider direction="rtl">
        <label>
          {t.path}
          <MountPathInput browse={t.browse} onBrowse={() => undefined} />
        </label>
      </ConfigProvider>,
    );
    const signIn = renderToStaticMarkup(
      <ConfigProvider direction="rtl">
        <SignIn
          t={t}
          code=""
          setCode={() => undefined}
          failed={false}
          dark={false}
          clearFailure={() => undefined}
          msg={msg}
        />
      </ConfigProvider>,
    );

    expect(pathInput).toMatch(/<input(?=[^>]*dir="ltr")(?=[^>]*desktop-ltr-input)[^>]*>/);
    expect(signIn).toMatch(/<input(?=[^>]*dir="ltr")(?=[^>]*desktop-ltr-input)[^>]*>/);
  });

  it("renders the drive letter Select as the named form item's control", () => {
    const markup = renderToStaticMarkup(
      <ConfigProvider direction="rtl">
        <MountModal
          t={dictionaries.he}
          open
          mount={null}
          mounts={[]}
          platform="windows"
          home="C:\\Users\\Test"
          close={() => undefined}
          saved={async () => undefined}
          msg={{ error: () => undefined } as never}
        />
      </ConfigProvider>,
    );

    expect(markup).toContain("ant-select");
    expect(markup).not.toMatch(/<div dir="ltr"><div class="ant-select/);
  });

  it("keeps the last path segment whole whenever it fits", () => {
    expect(elideMountLocation("/home/user/Research", 32)).toBe("/home/user/Research");
    expect(elideMountLocation("/home/dana/projects/Research", 17)).toBe("/home/…/Research");
    expect(elideMountLocation("/home/dana/projects/Research", 10)).toBe("…/Research");
    expect(elideMountLocation("/home/dana/projects/Research", 7)).toBe("…/Research");
    expect(elideMountLocation("R:", 1)).toBe("R:");
  });

  it("labels each mount switch with its mount name and state", () => {
    const markup = renderToStaticMarkup(
      <ConfigProvider>
        <MountsTable
          t={dictionaries.en}
          mounts={[
            { id: "projects", what: "drive", name: "Projects", path: "/home/user/Projects", auto_mount: true, cache_gib: 10 },
            { id: "research", what: "folder", folder_id: "research", name: "Research", path: "/home/user/Research", auto_mount: false, cache_gib: 5 },
          ]}
          states={{
            projects: { Mounted: true, Err: "", ...idle },
            research: { Mounted: false, Err: "", ...idle },
          }}
          availability={[true, ""]}
          refresh={async () => undefined}
          add={async () => undefined}
          edit={async () => undefined}
          msg={{ error: () => undefined }}
        />
      </ConfigProvider>,
    );

    expect(markup).toContain('aria-label="Projects: mounted"');
    expect(markup).toContain('aria-label="Research: not mounted"');
  });

  it("shows unavailable mounts as off and keeps the reason visible", () => {
    const markup = renderToStaticMarkup(
      <ConfigProvider>
        <MountsTable
          t={dictionaries.en}
          mounts={[{ id: "projects", what: "drive", name: "Projects", letter: "R:", auto_mount: true, cache_gib: 10 }]}
          states={{ projects: { Mounted: true, Err: "", ...idle } }}
          availability={[false, "windowsUnavailable"]}
          refresh={async () => undefined}
          add={async () => undefined}
          edit={async () => undefined}
          msg={{ error: () => undefined }}
        />
      </ConfigProvider>,
    );

    expect(markup).toContain('aria-checked="false"');
    expect(markup).toContain("Mounting on Windows comes in a later version.");
  });
});
