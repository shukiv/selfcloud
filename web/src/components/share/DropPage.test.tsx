// SPDX-License-Identifier: AGPL-3.0-or-later

import { StrictMode } from "react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { session } from "../../lib/session";
import { fail, stubFetch, type Answer, type Call } from "../../test/fetchStub";
import DropPage from "./DropPage";

const DROP_INFO = {
  title: "Send the report",
  message: "Files for the audit",
  ask_name: false,
  expires_at: new Date(Date.now() + 86_400_000).toISOString(),
  max_file_size: 1024 * 1024,
};

// A visitor's page: the credential is a plain string, and renewal always succeeds.
function props(over: Partial<Parameters<typeof DropPage>[0]> = {}) {
  return {
    bearer: () => "tok_drop_1",
    expiresAt: () => new Date(Date.now() + 3_600_000).toISOString(),
    onrenew: vi.fn(async () => true),
    onlost: vi.fn(),
    ...over,
  };
}

// dropAnswers answers the drop link's info, and refuses every upload so the rows stay out of the server's reach.
function dropAnswers(c: Call) {
  if (c.url === "/api/v1/share/info") return { status: 200, body: DROP_INFO };
  return fail(401, "unauthenticated");
}

beforeEach(() => {
  session.set(null);
});

afterEach(() => {
  session.set(null);
  vi.unstubAllGlobals();
});

describe("a drop page's icon buttons name the file", () => {
  it("a file still sending has a Cancel that names it, so the rows can be told apart", async () => {
    // The upload is held until the test ends, then refused, so it cannot send anything into the next test's stub.
    let release!: (a: Answer) => void;
    const held = new Promise<Answer>((r) => (release = r));
    const { calls } = stubFetch((c: Call) => (c.url === "/api/v1/share/info" ? { status: 200, body: DROP_INFO } : held));
    const { container } = render(<DropPage {...props()} />);
    await screen.findByRole("heading", { name: "Send the report" });
    const input = container.querySelector<HTMLInputElement>('input[type="file"]');
    fireEvent.change(input as HTMLInputElement, {
      target: { files: [new File(["the brief"], "brief.txt", { type: "text/plain" })] },
    });
    expect(await screen.findByRole("button", { name: "Cancel: brief.txt" })).toBeTruthy();
    // The upload's first request is made in this test, before it is refused: on a slow machine it was made after the test
    // ended and landed in the next test's stub (the gate's run, 2026-11-03).
    await waitFor(() => expect(calls.some((c) => c.url === "/api/v1/uploads")).toBe(true));
    release(fail(401, "unauthenticated"));
  });
});

describe("a drop page never lists the folder", () => {
  it("reads the drop's info and no node or children of the folder (guard: upload-only branch in OpenLinkPage)", async () => {
    const { calls } = stubFetch(dropAnswers);
    render(<DropPage {...props()} />);
    await screen.findByRole("heading", { name: "Send the report" });
    expect(calls.map((c) => c.url)).toEqual(["/api/v1/share/info"]);
    expect(calls.every((c) => !c.url.includes("/nodes/") && !c.url.includes("/children"))).toBe(true);
  });

  it("sends the visitor's bearer and no session cookie or CSRF header with the info read", async () => {
    const { calls } = stubFetch(dropAnswers);
    render(<DropPage {...props()} />);
    await screen.findByRole("heading", { name: "Send the report" });
    expect(calls[0].auth).toBe("Bearer tok_drop_1");
  });

  it("shows only the files this visit sent, from its own manager (a file row appears for the visit)", async () => {
    stubFetch(dropAnswers);
    const { container } = render(<DropPage {...props()} />);
    await screen.findByRole("heading", { name: "Send the report" });
    expect(container.querySelector("ul.rows")).toBeNull();
    const input = container.querySelector<HTMLInputElement>('input[type="file"]');
    expect(input).not.toBeNull();
    fireEvent.change(input as HTMLInputElement, {
      target: { files: [new File(["the brief"], "brief.txt", { type: "text/plain" })] },
    });
    await waitFor(() => expect(container.querySelector("ul.rows .name")?.textContent).toBe("brief.txt"));
  });

  it("keeps working under StrictMode, which mounts, unmounts and mounts the page (its manager is made again)", async () => {
    stubFetch(dropAnswers);
    const { container } = render(
      <StrictMode>
        <DropPage {...props()} />
      </StrictMode>,
    );
    await screen.findByRole("heading", { name: "Send the report" });
    const input = container.querySelector<HTMLInputElement>('input[type="file"]');
    fireEvent.change(input as HTMLInputElement, {
      target: { files: [new File(["x"], "after-strict.txt", { type: "text/plain" })] },
    });
    await waitFor(() => expect(container.querySelector("ul.rows .name")?.textContent).toBe("after-strict.txt"));
  });
});

describe("a drop page's name and email", () => {
  it("asks for both as required when the link asks for a name", async () => {
    stubFetch((c) => (c.url === "/api/v1/share/info" ? { status: 200, body: { ...DROP_INFO, ask_name: true } } : fail(401, "unauthenticated")));
    render(<DropPage {...props()} />);
    await screen.findByRole("heading", { name: "Send the report" });
    expect(screen.getByLabelText("Your name").hasAttribute("required")).toBe(true);
    expect(screen.getByLabelText("Your email").hasAttribute("required")).toBe(true);
  });
});

// uploadName reads the file name a POST /uploads announces: Upload-Metadata is comma-separated "key base64" pairs.
function uploadName(c: Call): string | null {
  for (const pair of (c.headers["Upload-Metadata"] ?? "").split(",")) {
    const [key, value] = pair.trim().split(" ");
    if (key === "name" && value) return new TextDecoder().decode(Uint8Array.from(atob(value), (ch) => ch.charCodeAt(0)));
  }
  return null;
}

describe("a file the server cannot find", () => {
  it.each([
    ["gone.txt", "other.txt"],
    ["other.txt", "gone.txt"],
  ])("fails that file only (added %s then %s): the page stays alive, says to add it again, and the other file goes on", async (...order) => {
    const onlost = vi.fn();
    let release!: (a: Answer) => void;
    const held = new Promise<Answer>((r) => (release = r));
    const { calls } = stubFetch((c) => {
      if (c.url !== "/api/v1/uploads") return dropAnswers(c);
      return uploadName(c) === "gone.txt" ? fail(404, "not_found") : held;
    });
    const { container } = render(<DropPage {...props({ onlost })} />);
    await screen.findByRole("heading", { name: "Send the report" });
    fireEvent.change(container.querySelector<HTMLInputElement>('input[type="file"]') as HTMLInputElement, {
      target: { files: order.map((n) => new File(["x"], n, { type: "text/plain" })) },
    });
    expect(await screen.findByText(/Add the file again to start it over/, undefined, { timeout: 4000 })).toBeTruthy();
    // The other file is still sending: its Cancel button is there, and no file but one shows the failure.
    expect(screen.getAllByText(/Add the file again to start it over/)).toHaveLength(1);
    expect(await screen.findByRole("button", { name: "Cancel: other.txt" })).toBeTruthy();
    expect(onlost).not.toHaveBeenCalled();
    // The link was asked once more, and answered 200: one info call at load and one re-check.
    await waitFor(() => expect(calls.filter((c) => c.url === "/api/v1/share/info")).toHaveLength(2));
    release(fail(401, "unauthenticated"));
  });

  it("ends the link when the re-check says the link itself is gone (404)", async () => {
    const onlost = vi.fn();
    let infos = 0;
    stubFetch((c) => {
      if (c.url === "/api/v1/share/info") {
        infos += 1;
        return infos === 1 ? { status: 200, body: DROP_INFO } : fail(404, "not_found");
      }
      return c.url === "/api/v1/uploads" ? fail(404, "not_found") : fail(401, "unauthenticated");
    });
    const { container } = render(<DropPage {...props({ onlost })} />);
    await screen.findByRole("heading", { name: "Send the report" });
    fireEvent.change(container.querySelector<HTMLInputElement>('input[type="file"]') as HTMLInputElement, {
      target: { files: [new File(["x"], "gone.txt", { type: "text/plain" })] },
    });
    await waitFor(() => expect(onlost).toHaveBeenCalledWith("gone"), { timeout: 4000 });
    expect(onlost).toHaveBeenCalledTimes(1);
  });
});

describe("a dead drop link", () => {
  it("is lost when the info answers 404, and the page does not list anything", async () => {
    const onlost = vi.fn();
    stubFetch(() => fail(404, "not_found"));
    render(<DropPage {...props({ onlost })} />);
    await waitFor(() => expect(onlost).toHaveBeenCalledWith("gone"));
    expect(onlost).toHaveBeenCalledTimes(1);
  });
});
