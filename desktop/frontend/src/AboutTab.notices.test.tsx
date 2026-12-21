import { Children, isValidElement, type ReactElement, type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import AboutTab from "./AboutTab";
import { dictionaries } from "./i18n";

const hookState = vi.hoisted(() => ({ values: [] as unknown[], cursor: 0 }));

vi.mock("react", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react")>();
  return {
    ...actual,
    useEffect: () => undefined,
    useState: (initial: unknown) => {
      const index = hookState.cursor;
      hookState.cursor += 1;
      if (index >= hookState.values.length) hookState.values[index] = initial;
      return [hookState.values[index], (next: unknown) => {
        hookState.values[index] = typeof next === "function"
          ? (next as (current: unknown) => unknown)(hookState.values[index])
          : next;
      }];
    },
  };
});

vi.mock("./bindings", () => ({
  AuthService: () => ({ OpenSource: async () => undefined }),
  SettingsService: () => ({ Version: async () => "1.2.3" }),
}));

type ElementProps = Record<string, unknown> & { children?: ReactNode };

function findElement(node: ReactNode, predicate: (element: ReactElement<ElementProps>) => boolean): ReactElement<ElementProps> | undefined {
  for (const child of Children.toArray(node)) {
    if (!isValidElement(child)) continue;
    const element = child as ReactElement<ElementProps>;
    if (predicate(element)) return element;
    const nested = findElement(element.props.children, predicate);
    if (nested) return nested;
  }
  return undefined;
}

function textContent(node: ReactNode): string {
  if (typeof node === "string" || typeof node === "number") return String(node);
  return Children.toArray(node).map((child) => {
    if (!isValidElement(child)) return textContent(child);
    return textContent((child.props as ElementProps).children);
  }).join("");
}

function renderAbout() {
  hookState.cursor = 0;
  return AboutTab({ t: dictionaries.en, msg: { error: () => undefined } as never });
}

async function clickNoticesLink() {
  const tree = renderAbout();
  const link = findElement(tree, (element) => element.props.children === dictionaries.en.thirdPartyNotices);
  const onClick = link?.props.onClick as ((event: { preventDefault: () => void }) => Promise<void>) | undefined;
  if (!onClick) throw new Error("third-party notices link is missing its click handler");
  await onClick({ preventDefault: () => undefined });
  return findElement(renderAbout(), (element) => element.props.title === dictionaries.en.thirdPartyNotices && element.props.open === true);
}

describe("AboutTab third-party notices", () => {
  beforeEach(() => {
    hookState.values = [];
    hookState.cursor = 0;
    vi.unstubAllGlobals();
  });

  it("opens the fetched notice text from the link", async () => {
    const noticeText = "MIT License\nPermission is hereby granted";
    const fetchMock = vi.fn().mockResolvedValue({ ok: true, text: async () => noticeText });
    vi.stubGlobal("fetch", fetchMock);

    const modal = await clickNoticesLink();

    expect(fetchMock).toHaveBeenCalledWith("/THIRD_PARTY_NOTICES.md");
    expect(textContent(modal?.props.children)).toContain(noticeText);
    const pre = findElement(modal?.props.children, (element) => element.type === "pre");
    expect((pre?.props.style as { maxHeight?: string } | undefined)?.maxHeight).toBe("70vh");
  });

  it("shows a short error line when loading the notice file fails", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new Error("offline")));

    const modal = await clickNoticesLink();

    expect(textContent(modal?.props.children)).toContain(dictionaries.en.thirdPartyNoticesError);
  });
});
