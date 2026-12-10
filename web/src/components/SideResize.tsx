// SPDX-License-Identifier: AGPL-3.0-or-later

import { useRef, type CSSProperties, type RefObject } from "react";
import { SIDE_MIN, SIDE_STEP, clampSide } from "../lib/sideWidth";

interface Props {
  // The sider whose --sc-side-w the drag moves.
  sider: RefObject<HTMLElement | null>;
  // The width shown now, and the widest the window allows.
  width: number;
  max: number;
  rtl: boolean;
  label: string;
  // The line drawn on hover, focus and drag.
  colour: string;
  onCommit: (px: number) => void;
  onReset: () => void;
}

// SideResize is the sidebar's edge (sr1): a separator a person drags, or moves with the arrow keys, to set the sidebar's width.
// It sits outside the sider, on the content's side of the border, so it never covers the sidebar's own scrollbar. While
// dragging, the width goes straight to the sider's --sc-side-w once a frame; the Shell's state is set once, when the drag
// ends, so the sidebar's tree is not drawn again on every move. A cancelled drag puts the width back and keeps nothing.
export default function SideResize({ sider, width, max, rtl, label, colour, onCommit, onReset }: Props) {
  // x is where the press began and from the width then: the edge moves by as much as the pointer does, so a press anywhere on
  // the strip does not make the edge jump to the pointer.
  const drag = useRef<{ x: number; from: number; px: number; frame: number } | null>(null);
  const setVar = (px: number) => sider.current?.style.setProperty("--sc-side-w", `${px}px`);

  const end = (handle: HTMLElement, save: boolean) => {
    const d = drag.current;
    if (!d) return;
    drag.current = null;
    if (d.frame) cancelAnimationFrame(d.frame);
    sider.current?.classList.remove("shell-sider-dragging");
    document.body.classList.remove("side-resizing");
    handle.removeAttribute("data-dragging");
    if (save && d.px !== width) {
      setVar(d.px);
      onCommit(d.px);
    } else {
      setVar(width);
    }
  };

  return (
    <div
      role="separator"
      aria-orientation="vertical"
      aria-label={label}
      aria-controls="shell-sider"
      aria-valuemin={SIDE_MIN}
      aria-valuemax={max}
      aria-valuenow={width}
      tabIndex={0}
      className="side-resize"
      style={{ "--sc-resize-line": colour } as CSSProperties}
      onPointerDown={(e) => {
        if (e.button !== 0 || !sider.current) return;
        e.preventDefault();
        drag.current = { x: e.clientX, from: width, px: width, frame: 0 };
        // Capture keeps the moves coming when the pointer leaves the strip (optional only for test DOMs without it).
        e.currentTarget.setPointerCapture?.(e.pointerId);
        e.currentTarget.setAttribute("data-dragging", "");
        sider.current.classList.add("shell-sider-dragging");
        document.body.classList.add("side-resizing");
      }}
      onPointerMove={(e) => {
        const d = drag.current;
        if (!d) return;
        // Toward the content widens: rightward in a left-to-right page, leftward in a right-to-left one.
        const moved = e.clientX - d.x;
        d.px = clampSide(d.from + (rtl ? -moved : moved), window.innerWidth);
        if (!d.frame) {
          d.frame = requestAnimationFrame(() => {
            const now = drag.current;
            if (!now) return;
            now.frame = 0;
            setVar(now.px);
          });
        }
      }}
      onPointerUp={(e) => end(e.currentTarget, true)}
      onPointerCancel={(e) => end(e.currentTarget, false)}
      onDoubleClick={onReset}
      onKeyDown={(e) => {
        // The arrow toward the content widens the sidebar: right in a left-to-right page, left in a right-to-left one.
        const grow = rtl ? "ArrowLeft" : "ArrowRight";
        const shrink = rtl ? "ArrowRight" : "ArrowLeft";
        let next: number | null = null;
        if (e.key === grow) next = width + SIDE_STEP;
        else if (e.key === shrink) next = width - SIDE_STEP;
        else if (e.key === "Home") next = SIDE_MIN;
        else if (e.key === "End") next = max;
        if (next === null) return;
        e.preventDefault();
        const px = clampSide(next, window.innerWidth);
        if (px !== width) onCommit(px);
      }}
    />
  );
}
