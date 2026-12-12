// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from "react";

// The slide's pace (decision 273): a rest at each end, a glide at a reading speed, and a fixed number of out-and-back passes,
// so the motion stops by itself (WCAG 2.2.2) and the name then rests at its start with the ellipsis.
export const SLIDE_RATE = 30; // px a second
export const SLIDE_REST = 2; // seconds at each end
export const SLIDE_PASSES = 2;

const REDUCED = "(prefers-reduced-motion: reduce)";

// useReducedMotion follows the person's reduced-motion setting, a change while the page is open included.
function useReducedMotion(): boolean {
  const supported = typeof window !== "undefined" && typeof window.matchMedia === "function";
  const [reduced, setReduced] = useState(() => supported && window.matchMedia(REDUCED).matches);
  useEffect(() => {
    if (!supported) return;
    const mq = window.matchMedia(REDUCED);
    const onChange = () => setReduced(mq.matches);
    onChange();
    mq.addEventListener("change", onChange);
    return () => mq.removeEventListener("change", onChange);
  }, [supported]);
  return reduced;
}

// slideStyle is one pass's variables for the CSS animation (index.css, sliding-text): the distance, the pass's length, the
// pass count, and a linear() easing that holds still for the rests (keyframe offsets cannot change with the distance, the easing's
// stops can). A right-to-left text moves the other way. The easing ends at 0, so the last pass ends at the start.
export function slideStyle(over: number, rtl: boolean): CSSProperties {
  const pass = 2 * SLIDE_REST + (2 * over) / SLIDE_RATE;
  const rest = (SLIDE_REST / pass) * 100;
  return {
    "--slide": `${rtl ? over : -over}px`,
    "--slide-time": `${pass}s`,
    "--slide-ease": `linear(0, 0 ${rest}%, 1 50%, 1 ${50 + rest}%, 0)`,
    "--slide-passes": String(SLIDE_PASSES),
  } as CSSProperties;
}

type Fit = { over: number; rtl: boolean };

// measure reads how far the text runs past its box and which way the text runs. It compares the text's own laid-out width with
// the box's, which the slide's transform never changes, so a measure taken mid-slide reads the same as one at rest.
function measure(box: HTMLElement | null, inner: HTMLElement | null): Fit | null {
  if (!box || !inner) return null;
  return { over: Math.max(0, inner.offsetWidth - box.clientWidth), rtl: getComputedStyle(inner).direction === "rtl" };
}

// SlidingText is a one-line name that, when it does not fit its box, glides to its end and back SLIDE_PASSES times and then
// rests at its start with the ellipsis (decision 273). A pass starts with the text and again on each change of replay (the
// caller's hover or focus) unless one is already running, so a hover never jumps a pass back. A text that fits stands still,
// and with reduced motion nothing moves. The text is in the page once, in a bdi; the box's title attribute holds it whole. A
// text that overflows takes its own direction on the box, so its start is what shows at rest whatever the page's direction.
export default function SlidingText({ text, className, replay = 0 }: { text: string; className: string; replay?: number }) {
  const box = useRef<HTMLSpanElement>(null);
  const inner = useRef<HTMLElement>(null);
  const reduced = useReducedMotion();
  const [fit, setFit] = useState<Fit>({ over: 0, rtl: false });
  const [run, setRun] = useState({ n: 0, on: true });
  const update = () => {
    const next = measure(box.current, inner.current);
    if (next) setFit((f) => (f.over === next.over && f.rtl === next.rtl ? f : next));
  };
  // A new text is measured and starts a new run; the key below makes a new element, which restarts the animation.
  useLayoutEffect(() => {
    update();
    setRun((r) => ({ n: r.n + 1, on: true }));
  }, [text]);
  useLayoutEffect(() => {
    setRun((r) => (r.on ? r : { n: r.n + 1, on: true }));
  }, [replay]);
  useEffect(() => {
    const el = box.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => update());
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  const moving = run.on && fit.over > 0 && !reduced;
  return (
    <span
      ref={box}
      className={`${className} sliding-text${moving ? " sliding-text-run" : ""}`}
      title={text}
      style={fit.over > 0 ? { direction: fit.rtl ? "rtl" : "ltr" } : undefined}
    >
      <bdi
        key={run.n}
        ref={inner}
        dir="auto"
        style={moving ? slideStyle(fit.over, fit.rtl) : undefined}
        onAnimationEnd={(e) => {
          if (e.target === e.currentTarget) setRun((r) => ({ ...r, on: false }));
        }}
      >
        {text}
      </bdi>
    </span>
  );
}
