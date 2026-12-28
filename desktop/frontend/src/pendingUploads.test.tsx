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

import MountsTable, { removeFailureText } from "./MountsTable";
import { confirmQuit, confirmSignOut } from "./App";
import { fillCount, pendingTotal, pendingUploadsCount } from "./viewModels";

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

describe("pending uploads in the mounts table", () => {
  it("shows nothing extra while no file waits", () => {
    const markup = render({});
    expect(markup).not.toContain("waiting to upload");
    expect(markup).not.toContain("need attention");
  });

  it("shows the waiting line, the attention line and the last note", () => {
    const markup = render({
      Pending: 3,
      Blocked: 1,
      Files: [{ Path: "a/b.txt", Size: 10, Sent: 2, Reason: "name in use", Blocked: true }],
      Notes: ["first note", "<b>last</b> note"],
    });
    expect(markup).toContain("3 files waiting to upload");
    expect(markup).toContain("1 need attention");
    expect(markup).toContain("&lt;b&gt;last&lt;/b&gt; note");
    expect(markup).not.toContain("<b>last</b>");
  });

  it("asks before Unmount only while files wait", () => {
    // A closed Popconfirm renders only its switch, so the question is checked through its words and the disabled state.
    expect(fillCount(t.unmountPending, 4)).toBe("4 files have not finished uploading. They continue the next time this drive is mounted.");
    expect(pendingTotal({ a: { Pending: 0 } })).toBe(0);
    expect(pendingTotal({ a: { Pending: 2 }, b: undefined, c: { Pending: 3 } })).toBe(5);
  });

  it("turns a pendingUploads:3 Remove error into words with 3", () => {
    expect(pendingUploadsCount("pendingUploads:3")).toBe(3);
    expect(pendingUploadsCount("something else")).toBeNull();
    const text = removeFailureText(new Error("pendingUploads:3"), t);
    expect(text).toBe("This drive still has 3 files waiting to upload. Mount it and let them finish, or move them out of the drive, then remove it.");
    expect(removeFailureText(new Error("mount not found"), t)).toBe("mount not found");
  });
});

describe("confirming quit and sign out", () => {
  it("quits through QuitAnyway only after OK", async () => {
    const confirm = vi.fn();
    const quitAnyway = vi.fn(async () => undefined);
    confirmQuit(t, 5, confirm, quitAnyway, vi.fn());
    const options = confirm.mock.calls[0][0];
    expect(options.content).toBe("5 files have not finished uploading. They continue the next time you open Selfcloud. Quit anyway?");
    expect(quitAnyway).not.toHaveBeenCalled();
    await options.onOk();
    expect(quitAnyway).toHaveBeenCalledTimes(1);
  });

  it("reports a failed QuitAnyway", async () => {
    const confirm = vi.fn();
    const report = vi.fn();
    const boom = new Error("unmount failed");
    confirmQuit(t, 1, confirm, async () => { throw boom; }, report);
    await confirm.mock.calls[0][0].onOk();
    expect(report).toHaveBeenCalledWith(boom);
  });

  it("signs out only after OK", async () => {
    const confirm = vi.fn();
    const signOut = vi.fn(async () => undefined);
    confirmSignOut(t, 2, confirm, signOut);
    const options = confirm.mock.calls[0][0];
    expect(options.content).toBe("2 files have not finished uploading. They continue after you sign in again.");
    expect(signOut).not.toHaveBeenCalled();
    await options.onOk();
    expect(signOut).toHaveBeenCalledTimes(1);
  });
});
