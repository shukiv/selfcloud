// SPDX-License-Identifier: AGPL-3.0-or-later

// The offline start page (public/offline.html and offline.js) runs here against the IndexedDB stand-in: it lists the
// signed-in person's complete, servable copies, and nothing else, and plays or opens them through /offline/{id}.

import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { runInNewContext } from "node:vm";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { memoryDB } from "../../test/offlineDB";
import { DAY, type Copy } from "./store";

const RULES = readFileSync(resolve(process.cwd(), "public/offline-rules.js"), "utf8");
const PAGE = readFileSync(resolve(process.cwd(), "public/offline.js"), "utf8");
const OWNER = { userId: "usr_a", accountId: "acc_a" };
const CURRENT = { ...OWNER, maxDays: 30, epoch: "one" };

function copy(over: Partial<Copy> = {}): Copy {
  const now = Date.now();
  return {
    id: "nod_a", name: "tone.ogg", mime: "audio/ogg", etag: '"1"', size: 10,
    keptAt: now, checkedAt: now, chunks: 1, complete: true, outOfDate: false, ...OWNER, ...over,
  } as Copy;
}

interface Dom {
  title: HTMLElement;
  section: HTMLElement;
  heading: HTMLElement;
  list: HTMLElement;
  player: HTMLElement;
}

function buildDom(): Dom {
  document.body.textContent = "";
  const main = document.createElement("main");
  main.className = "offline";
  const brand = document.createElement("p");
  brand.className = "brand";
  const title = document.createElement("h1");
  title.id = "title";
  const body = document.createElement("p");
  body.id = "body";
  const retry = document.createElement("a");
  retry.id = "retry";
  const section = document.createElement("section");
  section.id = "kept";
  section.hidden = true;
  const heading = document.createElement("h2");
  heading.id = "kept-title";
  const list = document.createElement("ul");
  list.id = "kept-list";
  const player = document.createElement("div");
  player.id = "player";
  section.appendChild(heading);
  section.appendChild(list);
  main.appendChild(brand);
  main.appendChild(title);
  main.appendChild(body);
  main.appendChild(retry);
  main.appendChild(section);
  main.appendChild(player);
  document.body.appendChild(main);
  return { title, section, heading, list, player };
}

// render builds the page's DOM, then runs the rules and the page in a bare scope over it, with the stand-in database.
function render(db?: ReturnType<typeof memoryDB>): Dom {
  const dom = buildDom();
  const scope: Record<string, unknown> = {
    document,
    navigator,
    Date,
    Math,
    String,
    Number,
    Promise,
    localStorage: window.localStorage,
    setTimeout: globalThis.setTimeout,
    clearTimeout: globalThis.clearTimeout,
  };
  if (db) scope.indexedDB = db.indexedDB;
  scope.window = scope;
  scope.self = scope;
  runInNewContext(RULES, scope);
  runInNewContext(PAGE, scope);
  return dom;
}

function seed(db: ReturnType<typeof memoryDB>, files: Copy[], current: unknown = CURRENT) {
  if (current) db.meta.put(current, "current");
  for (const file of files) db.files.put(file, file.id);
}

const names = (dom: Dom) => [...dom.list.querySelectorAll(".kept-name")].map((n) => n.textContent);

beforeEach(() => {
  vi.restoreAllMocks();
});

describe("the offline page's list", () => {
  it("lists the person's audio, PDF and EPUB copies with one action each", async () => {
    const db = memoryDB();
    seed(db, [
      copy({ id: "nod_audio", name: "C tone.ogg", mime: "audio/ogg", size: 2048 }),
      copy({ id: "nod_pdf", name: "B page.pdf", mime: "application/pdf", size: 5 * 1024 * 1024 }),
      copy({ id: "nod_epub", name: "A book.epub", mime: "application/epub+zip", size: 10 }),
    ]);
    const dom = render(db);
    await vi.waitFor(() => expect(dom.list.querySelectorAll("li")).toHaveLength(3));
    expect(dom.section.hidden).toBe(false);
    expect(dom.heading.textContent).toBe("Kept on this device");
    expect(names(dom)).toEqual(["A book.epub", "B page.pdf", "C tone.ogg"]);

    const rows = [...dom.list.querySelectorAll("li")];
    expect(rows[0].textContent).toContain("Open when online");
    expect(rows[0].querySelector("a")).toBeNull();
    expect(rows[0].querySelector(".kept-size")?.textContent).toBe("10 B");

    const link = rows[1].querySelector("a");
    expect(link?.textContent).toBe("Open");
    expect(link?.getAttribute("href")).toBe("/offline/nod_pdf");
    expect(rows[1].querySelector(".kept-size")?.textContent).toBe("5.0 MB");

    const play = rows[2].querySelector("button");
    expect(play?.textContent).toBe("Play");
    expect(rows[2].querySelector(".kept-size")?.textContent).toBe("2.0 KB");
  });

  it("leaves an expired copy out, and lists the fresh one beside it", async () => {
    const db = memoryDB();
    seed(db, [
      copy({ id: "nod_fresh", name: "fresh.ogg" }),
      copy({ id: "nod_old", name: "old.ogg", checkedAt: Date.now() - 2 * DAY }),
    ], { ...CURRENT, maxDays: 1 });
    const dom = render(db);
    await vi.waitFor(() => expect(names(dom)).toEqual(["fresh.ogg"]));
  });

  it("leaves another user's copy out", async () => {
    const db = memoryDB();
    seed(db, [copy({ id: "nod_b", name: "theirs.ogg", userId: "usr_b" })]);
    const dom = render(db);
    await vi.waitFor(() => expect(dom.title.textContent).toBe("You are offline"));
    expect(dom.list.querySelectorAll("li")).toHaveLength(0);
    expect(dom.section.hidden).toBe(true);
  });

  it("shows a name as text, never as markup", async () => {
    const name = '<img src=x onerror=alert(1)>';
    const db = memoryDB();
    seed(db, [copy({ name })]);
    const dom = render(db);
    await vi.waitFor(() => expect(names(dom)).toEqual([name]));
    expect(document.querySelector("img")).toBeNull();
    expect(dom.list.textContent).toContain(name);
  });

  it("shows no list and today's message when there is no current record", async () => {
    const db = memoryDB();
    seed(db, [copy()], null);
    const dom = render(db);
    await vi.waitFor(() => expect(dom.title.textContent).toBe("You are offline"));
    expect(dom.list.querySelectorAll("li")).toHaveLength(0);
    expect(dom.section.hidden).toBe(true);
    expect(dom.heading.textContent).toBe("");
  });

  it("shows no list when the browser has no IndexedDB", async () => {
    const dom = render();
    await vi.waitFor(() => expect(dom.title.textContent).toBe("You are offline"));
    expect(dom.list.querySelectorAll("li")).toHaveLength(0);
    expect(dom.section.hidden).toBe(true);
  });

  it("opens the database with no version, so the page never creates a newer schema", async () => {
    const db = memoryDB();
    const open = vi.fn(db.indexedDB.open);
    db.indexedDB.open = open;
    render(db);
    await vi.waitFor(() => expect(document.getElementById("title")?.textContent).toBe("You are offline"));
    expect(open).toHaveBeenCalledWith("selfcloud-offline");
  });

  it("plays an audio copy through the worker, replacing the previous player", async () => {
    const play = vi.spyOn(window.HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
    const db = memoryDB();
    seed(db, [copy({ id: "nod_audio", name: "tone.ogg" })]);
    const dom = render(db);
    await vi.waitFor(() => expect(dom.list.querySelector("button")).not.toBeNull());
    const button = dom.list.querySelector("button")!;
    button.click();
    expect(dom.player.querySelectorAll("audio")).toHaveLength(1);
    expect(dom.player.querySelector("audio")?.getAttribute("src")).toBe("/offline/nod_audio");
    button.click();
    expect(dom.player.querySelectorAll("audio")).toHaveLength(1);
    expect(play).toHaveBeenCalledTimes(2);
  });
});
