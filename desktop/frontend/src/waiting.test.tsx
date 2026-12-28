import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { ConfigProvider } from "antd";
import { dictionaries } from "./i18n";

vi.mock("/wails/runtime.js", () => ({ Events: { On: () => () => undefined } }));
vi.mock("./bindings", () => ({
  MountService: () => ({}),
  AuthService: () => ({}),
  SettingsService: () => ({}),
  UpdateService: () => ({}),
}));

import MountsTable from "./MountsTable";
import { WaitingLine } from "./App";

const t = dictionaries.en;
const mount = { id: "m1", what: "drive", name: "Projects", path: "/home/user/Projects", auto_mount: true, cache_gib: 10 };
const render = (state: object) =>
  renderToStaticMarkup(
    <ConfigProvider>
      <MountsTable
        t={t}
        mounts={[mount]}
        states={{ m1: { Mounted: true, Err: "", ReadOnly: false, Pending: 0, Blocked: 0, Files: null, Notes: null, ...state } }}
        availability={[true, ""]}
        refresh={async () => undefined}
        add={async () => undefined}
        edit={async () => undefined}
        msg={{ error: () => undefined }}
      />
    </ConfigProvider>,
  );

describe("read-only mount row", () => {
  it("says the server did not identify the account", () => {
    expect(t.readOnlyNoIdentity).toBe("read-only: the server did not identify this account");
    expect(render({ ReadOnly: true })).toContain(t.readOnlyNoIdentity);
  });
  it("shows no read-only line for a writable mount", () => {
    expect(render({})).not.toContain(t.readOnlyNoIdentity);
  });
});

describe("waiting for the server", () => {
  it("shows the not-answering message on the row, not as a toast", () => {
    const markup = render({ Mounted: false, Err: "serverNotAnswering" });
    expect(markup).toContain(t.serverNotAnswering);
    expect(markup).toContain("ant-alert-warning");
  });
  it("shows one short line on the account area only while waiting", () => {
    expect(renderToStaticMarkup(<WaitingLine t={t} waiting={true} />)).toContain(t.waitingForServer);
    expect(renderToStaticMarkup(<WaitingLine t={t} waiting={false} />)).toBe("");
  });
});
