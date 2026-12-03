// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { Modal } from "antd";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { createQueryClient } from "../../lib/query";
import { session, type Session } from "../../lib/session";
import { currentLang, setLang, SWITCH_STEP_TIMEOUT_MS, translate, useT } from "../../lib/i18n";
import { loadAdminText } from "../../lib/manage/adminText";
import { fail, stubFetch, type Call } from "../../test/fetchStub";
import OverviewPage from "../../pages/manage/OverviewPage";
import { withAdminText } from "./AdminTextGate";

// The admin catalogue's own JSON modules are the real ones, with two controls: a language's module can be held until the
// test releases it, and the first modules asked for can fail. Each language's module runs once, so the calls say how
// often a language's namespace was really fetched (a second page asking for a loaded language fetches nothing).
const gate = vi.hoisted(() => ({ calls: [] as string[], fail: 0, hold: null as Promise<void> | null }));

vi.mock("../../i18n/admin/en.json", async () => {
  gate.calls.push("en");
  if (gate.fail > 0) {
    gate.fail -= 1;
    throw new Error("the chunk did not load");
  }
  if (gate.hold !== null) await gate.hold;
  return await vi.importActual<typeof import("../../i18n/admin/en.json")>("../../i18n/admin/en.json");
});

vi.mock("../../i18n/admin/es.json", async () => {
  gate.calls.push("es");
  if (gate.fail > 0) {
    gate.fail -= 1;
    throw new Error("the chunk did not load");
  }
  if (gate.hold !== null) await gate.hold;
  return await vi.importActual<typeof import("../../i18n/admin/en.json")>("../../i18n/admin/es.json");
});

vi.mock("../../i18n/admin/fr.json", async () => {
  gate.calls.push("fr");
  if (gate.fail > 0) {
    gate.fail -= 1;
    throw new Error("the chunk did not load");
  }
  if (gate.hold !== null) await gate.hold;
  return await vi.importActual<typeof import("../../i18n/admin/en.json")>("../../i18n/admin/fr.json");
});

vi.mock("../../i18n/admin/pt.json", async () => {
  gate.calls.push("pt");
  if (gate.fail > 0) {
    gate.fail -= 1;
    throw new Error("the chunk did not load");
  }
  if (gate.hold !== null) await gate.hold;
  return await vi.importActual<typeof import("../../i18n/admin/en.json")>("../../i18n/admin/pt.json");
});

vi.mock("../../i18n/admin/ru.json", async () => {
  gate.calls.push("ru");
  if (gate.fail > 0) {
    gate.fail -= 1;
    throw new Error("the chunk did not load");
  }
  if (gate.hold !== null) await gate.hold;
  return await vi.importActual<typeof import("../../i18n/admin/en.json")>("../../i18n/admin/ru.json");
});

vi.mock("../../i18n/admin/ar.json", async () => {
  gate.calls.push("ar");
  if (gate.fail > 0) {
    gate.fail -= 1;
    throw new Error("the chunk did not load");
  }
  if (gate.hold !== null) await gate.hold;
  return await vi.importActual<typeof import("../../i18n/admin/en.json")>("../../i18n/admin/ar.json");
});

vi.mock("../../i18n/admin/he.json", async () => {
  gate.calls.push("he");
  if (gate.fail > 0) {
    gate.fail -= 1;
    throw new Error("the chunk did not load");
  }
  if (gate.hold !== null) await gate.hold;
  return await vi.importActual<typeof import("../../i18n/admin/en.json")>("../../i18n/admin/he.json");
});

// A page's title, as the admin and Manage pages draw it: the namespace's text, after the gate.
function Title() {
  const { t } = useT();
  return <h1>{t("manage.people.title")}</h1>;
}
const Wrapped = withAdminText(Title);

// A page with a field and an open dialog, as a Manage page with a form is. The dialog portals to <body>.
function Form() {
  const { t } = useT();
  return (
    <>
      <h1>{t("manage.people.title")}</h1>
      <input aria-label="person" />
      <Modal open title={t("manage.people.title")} maskClosable={false} footer={null}>
        {t("admin.empty.people")}
      </Modal>
    </>
  );
}
const WrappedForm = withAdminText(Form);

function signedAsOwner(): Session {
  return {
    user: { id: "usr_owen", email: "owen@example.com", display_name: "Owen", role: "owner", locale: "en", status: "active" },
    account: { id: "acc_1", name: "Acme" },
    csrf: "csrf-owen",
    publicLinks: true,
  } as unknown as Session;
}

let release: (() => void) | null = null;
beforeAll(async () => {
  // Every test needs English under the chosen language, as the app loads it before its first render. It is loaded through
  // the loader, not by the test setup.
  await loadAdminText("en");
});
beforeEach(() => {
  gate.calls = [];
  gate.fail = 0;
  gate.hold = null;
});
afterEach(async () => {
  // A held load is released, so the loader does not stay pending for the next test.
  release?.();
  release = null;
  gate.hold = null;
  await setLang("en");
  session.set(null);
});

function holdLoads() {
  gate.hold = new Promise<void>((resolve) => {
    release = resolve;
  });
}

describe("the admin namespace gate", () => {
  it("with its namespace pending, it shows a status and no raw key", async () => {
    await setLang("he");
    holdLoads();
    render(<Wrapped />);
    expect(screen.getByRole("status")).toBeTruthy();
    expect(document.body.textContent ?? "").not.toMatch(/manage\.|people\./);
    expect(screen.queryByRole("heading")).toBeNull();
    release?.();
    release = null;
    expect(await screen.findByRole("heading")).toBeTruthy();
  });

  it("with the load rejected, it shows the main catalogue's error with a retry, and a retry shows the page's title", async () => {
    await setLang("ar");
    gate.fail = 1;
    render(<Wrapped />);
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain(translate("ar", "error.generic"));
    const retry = screen.getByRole("button", { name: translate("ar", "files.retry") });
    expect(screen.queryByRole("heading")).toBeNull();

    // The retry starts the load again, and holds it: the error is gone while the load is out (a retry that keeps the
    // earlier failure on screen fails here).
    holdLoads();
    fireEvent.click(retry);
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(screen.getByRole("status")).toBeTruthy();
    release?.();
    release = null;

    const heading = await screen.findByRole("heading");
    expect(heading.textContent).toBe(translate("ar", "manage.people.title"));
    expect(gate.calls.filter((l) => l === "ar")).toHaveLength(2);
  });

  it("a language change loads that language's namespace, and the page then shows its text", async () => {
    render(<Wrapped />);
    expect(await screen.findByRole("heading")).toBeTruthy();
    expect(gate.calls).not.toContain("fr");

    await setLang("fr");
    await waitFor(() => expect(screen.getByRole("heading").textContent).toBe(translate("fr", "manage.people.title")));
    expect(gate.calls).toContain("fr");
  });

  it("a language's namespace is loaded once per page life, however many pages ask for it", async () => {
    await setLang("es");
    const { unmount } = render(<Wrapped />);
    await screen.findByRole("heading");
    unmount();
    render(<Wrapped />);
    render(<Wrapped />);
    await waitFor(() => expect(screen.getAllByRole("heading")).toHaveLength(2));
    expect(gate.calls.filter((l) => l === "es")).toHaveLength(1);
  });

  it("a real Manage page with its namespace pending shows the status, and no raw key", async () => {
    session.set(signedAsOwner());
    stubFetch((c: Call) => (c.url.includes("/usage") ? { status: 200, body: { quota_bytes: null, used_bytes: 0, reserved_bytes: 0, available_bytes: null, files: 0, folders: 0, users_active: 1, users_pending: 0 } } : fail(404, "not_found")));
    await setLang("he");
    holdLoads();
    render(
      <QueryClientProvider client={createQueryClient()}>
        <OverviewPage />
      </QueryClientProvider>,
    );
    expect(screen.getByRole("status")).toBeTruthy();
    expect(document.body.textContent ?? "").not.toMatch(/manage\.|overview\./);
    release?.();
    release = null;
    expect((await screen.findAllByRole("heading")).length).toBeGreaterThan(0);
  });

  // The page stays open through a language switch: its field keeps the node and the text typed in it, and while the new
  // language's strings load no raw key shows, in the page or in the dialog that portals to <body>.
  it("a language switch keeps the open page and its dialog, and shows no raw key", async () => {
    await setLang("en");
    render(<WrappedForm />);
    await screen.findByRole("heading");
    fireEvent.change(screen.getByLabelText("person"), { target: { value: "Ada" } });
    const field = screen.getByLabelText("person");
    expect(document.body.textContent).toContain(translate("en", "admin.empty.people"));

    holdLoads();
    void setLang("ru");
    await waitFor(() => expect(gate.calls).toContain("ru"));
    expect(screen.getByLabelText("person")).toBe(field);
    expect((field as HTMLInputElement).value).toBe("Ada");
    expect(document.body.textContent ?? "").not.toMatch(/manage\.|people\.|admin\./);
    expect(document.body.textContent).toContain(translate("en", "admin.empty.people"));

    release?.();
    release = null;
    await waitFor(() => expect(screen.getByRole("heading").textContent).toBe(translate("ru", "manage.people.title")));
    expect(screen.getByLabelText("person")).toBe(field);
    expect((field as HTMLInputElement).value).toBe("Ada");
  });

  it("a switch whose namespace load outlives the step's timeout shows the page's own text when the namespace arrives", async () => {
    await setLang("en");
    render(<Wrapped />);
    await screen.findByRole("heading");
    // The wrapper adds no box of its own: its children sit in the shell's layout as if it were not there.
    const wrapper = screen.getByRole("heading").parentElement as HTMLElement;
    expect(wrapper.style.display).toBe("contents");

    // Fake timers: the step's timeout is advanced, not waited for. pt is the one language no earlier test in this file
    // loads, so its namespace is really pending.
    holdLoads();
    vi.useFakeTimers();
    try {
      void setLang("pt");
      await vi.waitFor(() => expect(gate.calls).toContain("pt"));
      // The step is let go after SWITCH_STEP_TIMEOUT_MS, so the language changes while the namespace is still held.
      await vi.advanceTimersByTimeAsync(SWITCH_STEP_TIMEOUT_MS);
      await vi.waitFor(() => expect(currentLang()).toBe("pt"));
      // The new language's texts are not there yet, so the page is kept mounted and hidden with no box.
      await vi.waitFor(() => expect(wrapper.style.display).toBe("none"));
      release?.();
      release = null;
      await vi.waitFor(() => expect(screen.getByRole("heading").textContent).toBe(translate("pt", "manage.people.title")));
      expect(wrapper.style.display).toBe("contents");
    } finally {
      vi.useRealTimers();
    }
  });
});
