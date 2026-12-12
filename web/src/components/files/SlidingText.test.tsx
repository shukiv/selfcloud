// SPDX-License-Identifier: AGPL-3.0-or-later

// A name too long for its box slides to its end and back a set number of times, then rests at its start (decision 273). jsdom
// lays nothing out, so each test gives the text and the box their widths; jsdom does not load index.css either, so the tests
// read the class and the variables the component sets for the animation.

import { act, render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import SlidingText, { SLIDE_PASSES, SLIDE_RATE, SLIDE_REST } from "./SlidingText";

// The widths the tests lay out: the text's own width (the bdi) and the room in its box.
const size = { text: 0, box: 100 };
let resize: (() => void) | null = null;
const savedRO = globalThis.ResizeObserver;
const savedMatch = window.matchMedia;

beforeEach(() => {
  size.text = 0;
  size.box = 100;
  vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockImplementation(function (this: HTMLElement) {
    return this.tagName === "BDI" ? size.text : 0;
  });
  vi.spyOn(Element.prototype, "clientWidth", "get").mockImplementation(function (this: Element) {
    return this.classList.contains("sliding-text") ? size.box : 0;
  });
  // The box's ResizeObserver, kept so a test can say the box changed size.
  globalThis.ResizeObserver = class {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe() {
      resize = () => this.cb([], this as unknown as ResizeObserver);
    }
    unobserve() {}
    disconnect() {
      resize = null;
    }
  } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  vi.restoreAllMocks();
  globalThis.ResizeObserver = savedRO;
  window.matchMedia = savedMatch;
  document.head.querySelectorAll("style[data-test]").forEach((s) => s.remove());
});

const draw = (text: string, replay = 0) => {
  const view = render(<SlidingText className="media-mini-title" text={text} replay={replay} />);
  const box = () => view.container.querySelector(".media-mini-title") as HTMLElement;
  const inner = () => box().querySelector("bdi") as HTMLElement;
  return { ...view, box, inner };
};
// The end of the passes. React listens for the prefixed event in jsdom, which has no AnimationEvent; a browser sends animationend.
const ended = (el: HTMLElement) => act(() => void el.dispatchEvent(new Event("webkitAnimationEnd", { bubbles: true })));
const slide = (el: HTMLElement) => ({
  slide: el.style.getPropertyValue("--slide"),
  time: el.style.getPropertyValue("--slide-time"),
  ease: el.style.getPropertyValue("--slide-ease"),
  passes: el.style.getPropertyValue("--slide-passes"),
});

describe("a name that fits its box", () => {
  it("stands still: no slide class, no variables, the page's own direction", () => {
    size.text = 80;
    const { box, inner } = draw("Short name");
    expect(box().classList.contains("sliding-text-run")).toBe(false);
    expect(slide(inner())).toEqual({ slide: "", time: "", ease: "", passes: "" });
    expect(box().style.direction).toBe("");
    expect(box().getAttribute("title")).toBe("Short name");
    expect(inner().getAttribute("dir")).toBe("auto");
  });
});

describe("a name too long for its box", () => {
  it("slides by its overflow, at the reading rate with a rest at each end, two passes that end at the start", () => {
    size.text = 160;
    const { box, inner } = draw("A very long name indeed");
    expect(box().classList.contains("sliding-text-run")).toBe(true);
    // 60 px over: a pass is 2 s, 60 px at 30 px/s, 2 s and 60 px back, 8 s; each rest is a quarter of it.
    expect(slide(inner())).toEqual({ slide: "-60px", time: "8s", ease: "linear(0, 0 25%, 1 50%, 1 75%, 0)", passes: "2" });
    expect(SLIDE_RATE).toBe(30);
    expect(SLIDE_REST).toBe(2);
    expect(SLIDE_PASSES).toBe(2);
    expect(box().style.direction).toBe("ltr");
    // The text is in the page once: no second copy for the motion.
    expect(box().textContent).toBe("A very long name indeed");
    expect(box().querySelectorAll("bdi")).toHaveLength(1);
  });

  it("stops at the end of its passes and rests at the start with the ellipsis", () => {
    size.text = 160;
    const { box, inner } = draw("A very long name indeed");
    ended(inner());
    expect(box().classList.contains("sliding-text-run")).toBe(false);
    expect(slide(inner()).slide).toBe("");
  });

  it("slides a right-to-left name the mirrored way, its box in the text's direction", () => {
    const style = document.createElement("style");
    style.dataset.test = "";
    style.textContent = "bdi { direction: rtl; }";
    document.head.append(style);
    size.text = 160;
    const { box, inner } = draw("שם ארוך מאוד של שיר");
    expect(slide(inner()).slide).toBe("60px");
    expect(box().style.direction).toBe("rtl");
  });

  it("does not move when the person asks for reduced motion", () => {
    window.matchMedia = ((query: string) => ({
      matches: query === "(prefers-reduced-motion: reduce)",
      media: query,
      onchange: null,
      addListener: () => undefined,
      removeListener: () => undefined,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
      dispatchEvent: () => false,
    })) as unknown as typeof window.matchMedia;
    size.text = 160;
    const { box, inner } = draw("A very long name indeed");
    expect(box().classList.contains("sliding-text-run")).toBe(false);
    expect(slide(inner())).toEqual({ slide: "", time: "", ease: "", passes: "" });
  });
});

describe("a new run", () => {
  it("measures a new text and starts its passes on a new element", () => {
    size.text = 80;
    const view = draw("Short name");
    const first = view.inner();
    expect(view.box().classList.contains("sliding-text-run")).toBe(false);
    size.text = 190;
    view.rerender(<SlidingText className="media-mini-title" text="A much longer name than before" />);
    expect(view.box().classList.contains("sliding-text-run")).toBe(true);
    expect(slide(view.inner()).slide).toBe("-90px");
    expect(view.inner()).not.toBe(first);
  });

  it("restarts the passes on a replay once they have ended, and leaves a running pass alone", () => {
    size.text = 160;
    const view = draw("A very long name indeed", 0);
    const running = view.inner();
    view.rerender(<SlidingText className="media-mini-title" text="A very long name indeed" replay={1} />);
    expect(view.inner()).toBe(running);
    ended(view.inner());
    expect(view.box().classList.contains("sliding-text-run")).toBe(false);
    view.rerender(<SlidingText className="media-mini-title" text="A very long name indeed" replay={2} />);
    expect(view.box().classList.contains("sliding-text-run")).toBe(true);
    expect(view.inner()).not.toBe(running);
  });

  it("measures again when the box changes size", () => {
    size.text = 160;
    const { inner } = draw("A very long name indeed");
    expect(slide(inner()).slide).toBe("-60px");
    size.box = 130;
    act(() => resize?.());
    expect(slide(inner()).slide).toBe("-30px");
    expect(slide(inner()).time).toBe("6s");
  });
});
