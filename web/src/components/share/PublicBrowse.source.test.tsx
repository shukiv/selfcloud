// SPDX-License-Identifier: AGPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/apiError";
import type { Node } from "../../lib/files/types";
import { requestLink } from "../../lib/files/requestLink";

const filesApi = vi.hoisted(() => ({
  statNode: vi.fn(),
  childrenPage: vi.fn(),
  signedLink: vi.fn(),
}));
vi.mock("../../lib/files/api", async (orig) => ({ ...(await orig<typeof import("../../lib/files/api")>()), ...filesApi }));

const sharingApi = vi.hoisted(() => ({
  visitorNode: vi.fn(),
  visitorChildren: vi.fn(),
  visitorLink: vi.fn(),
}));
vi.mock("../../lib/sharing/api", async (orig) => ({ ...(await orig<typeof import("../../lib/sharing/api")>()), ...sharingApi }));

// The playlist is a stand-in: the check is about the link it asks for, not the player.
const fetchedLinks = vi.hoisted(() => [] as Array<{ url: string; ttl?: number }>);
vi.mock("../files/MediaPlaylist", () => ({
  default: function StandIn({ start, fetchLink }: { start: Node; fetchLink: (node: Node) => Promise<{ url: string; ttl?: number }> }) {
    return <button onClick={() => void fetchLink(start).then((link) => fetchedLinks.push(link))}>Fetch playlist link</button>;
  },
}));

import PublicBrowse, { sessionSource, visitorSource } from "./PublicBrowse";

function dirNode(id: string, name: string): Node {
  return {
    id,
    folder_id: "fld_a",
    parent_id: null,
    name,
    kind: "dir",
    size: 0,
    mime_type: "",
    created_at: "2026-10-01T00:00:00Z",
    modified_at: "2026-10-01T00:00:00Z",
    role: "viewer",
    no_download: false,
    editors_can_share: false,
  } as unknown as Node;
}

function textFile(id: string, name: string): Node {
  return { ...dirNode(id, name), kind: "file", mime_type: "text/plain", size: 10 } as unknown as Node;
}

afterEach(() => {
  vi.clearAllMocks();
  fetchedLinks.length = 0;
});

describe("PublicBrowse over the signed-in source", () => {
  it("keeps the two-hour life on the signed-in playlist link", async () => {
    filesApi.signedLink.mockResolvedValue({ url: "https://content.example/clip", expires_at: "" });
    await expect(sessionSource().link("nod_clip", "inline", 7200)).resolves.toEqual({
      url: "https://content.example/clip",
      ttl: 7200,
    });
    expect(filesApi.signedLink).toHaveBeenCalledWith("nod_clip", "inline", 7200);
  });

  it("keeps the one-hour grant cap after the server refuses the two-hour playlist link", async () => {
    filesApi.signedLink
      .mockRejectedValueOnce(new ApiError(400, "invalid_request", { max_ttl_seconds: 3600 }, 0))
      .mockResolvedValueOnce({ url: "https://content.example/clip", expires_at: "" });
    const source = sessionSource();
    await expect(requestLink((ttl) => source.link("nod_clip", "inline", ttl), 7200)).resolves.toEqual({
      url: "https://content.example/clip",
      ttl: 3600,
    });
    expect(filesApi.signedLink.mock.calls).toEqual([
      ["nod_clip", "inline", 7200],
      ["nod_clip", "inline", 3600],
    ]);
  });

  it("asks the external reader's playlist link for the server's one-hour cap", async () => {
    filesApi.statNode.mockResolvedValue({ ...textFile("nod_clip", "clip.webm"), mime_type: "video/webm" });
    filesApi.signedLink.mockResolvedValue({ url: "https://content.example/clip", expires_at: "" });
    render(<PublicBrowse token="" root="nod_clip" source={sessionSource()} onlost={vi.fn()} />);
    fireEvent.click(await screen.findByRole("button", { name: "Fetch playlist link" }));
    await waitFor(() => expect(fetchedLinks).toEqual([{ url: "https://content.example/clip", ttl: 3600 }]));
    expect(filesApi.signedLink.mock.calls).toEqual([["nod_clip", "inline", 3600]]);
  });

  it("reads the folder through the drive's own calls, and lists it the same way", async () => {
    const root = dirNode("nod_root", "Plans");
    const child = dirNode("nod_child", "Notes");
    filesApi.statNode.mockResolvedValue(root);
    filesApi.childrenPage.mockResolvedValue({ items: [child], next_cursor: null });
    render(<PublicBrowse token="" root="nod_root" source={sessionSource()} onlost={vi.fn()} />);
    expect(await screen.findByRole("heading", { name: "Plans" })).toBeTruthy();
    expect(screen.getByRole("row", { name: "Notes" })).toBeTruthy();
    expect(filesApi.statNode).toHaveBeenCalledWith("nod_root");
    expect(filesApi.childrenPage).toHaveBeenCalledWith("", "nod_root", undefined);
    expect(sharingApi.visitorNode).not.toHaveBeenCalled();
    expect(sharingApi.visitorChildren).not.toHaveBeenCalled();
  });

  it("a plain file asks its download link only when Download is clicked", async () => {
    const file = textFile("nod_file", "notes.txt");
    filesApi.statNode.mockResolvedValue(file);
    filesApi.signedLink.mockResolvedValue({ url: "https://content.example/notes", expires_at: new Date(Date.now() + 300_000).toISOString() });
    const clicked: string[] = [];
    const realClick = HTMLAnchorElement.prototype.click;
    HTMLAnchorElement.prototype.click = function () {
      clicked.push(this.href);
    };
    try {
      render(<PublicBrowse token="" root="nod_file" source={sessionSource()} onlost={vi.fn()} />);
      const button = await screen.findByRole("button", { name: "Download" });
      // Nothing was asked for the file's contents before the click.
      expect(filesApi.signedLink).not.toHaveBeenCalled();
      fireEvent.click(button);
      await waitFor(() => expect(filesApi.signedLink).toHaveBeenCalledWith("nod_file", "attachment", expect.any(Number)));
      expect(clicked).toEqual(["https://content.example/notes"]);
    } finally {
      HTMLAnchorElement.prototype.click = realClick;
    }
  });

  it("the visitor source reads through the visitor's calls with its token", async () => {
    const root = dirNode("nod_root", "Plans");
    sharingApi.visitorNode.mockResolvedValue(root);
    sharingApi.visitorChildren.mockResolvedValue({ items: [], next_cursor: null });
    render(<PublicBrowse token="tok_v" root="nod_root" source={visitorSource("tok_v")} onlost={vi.fn()} />);
    expect(await screen.findByRole("heading", { name: "Plans" })).toBeTruthy();
    expect(sharingApi.visitorNode).toHaveBeenCalledWith("tok_v", "nod_root");
    expect(filesApi.statNode).not.toHaveBeenCalled();
  });
});

describe("PublicBrowse with no source keeps the visitor's way", () => {
  it("a plain file's download link is asked for at open, as before", async () => {
    const file = textFile("nod_file", "notes.txt");
    sharingApi.visitorNode.mockResolvedValue(file);
    sharingApi.visitorLink.mockResolvedValue({ url: "https://content.example/notes", expires_at: new Date(Date.now() + 300_000).toISOString() });
    render(<PublicBrowse token="tok_v" root="nod_file" onlost={vi.fn()} />);
    expect(await screen.findByText("Download")).toBeTruthy();
    expect(sharingApi.visitorLink).toHaveBeenCalledWith("tok_v", "nod_file", "attachment");
    expect(filesApi.signedLink).not.toHaveBeenCalled();
  });
});
