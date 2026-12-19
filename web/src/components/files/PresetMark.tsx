// SPDX-License-Identifier: AGPL-3.0-or-later

import { memo } from "react";
import { theme as antdTheme } from "antd";
import { useT } from "../../lib/i18n";
import type { ListSelection } from "../../lib/lists";
import CheckBadge from "./CheckBadge";

export type PresetMarkProps = { id: string; checked: boolean; name: string; pick: ListSelection["pick"]; mode: boolean };

// presetMarkEqual is the mark's memo contract (decision 128): it redraws only when its row or selection mode changes.
// The row's icon is drawn outside the mark, so it always follows its item; it is not part of this comparison.
export const presetMarkEqual = (a: PresetMarkProps, b: PresetMarkProps) =>
  a.id === b.id && a.checked === b.checked && a.name === b.name && a.pick === b.pick && a.mode === b.mode;

// PresetMark covers the icon's box and toggles its row; its empty circle appears on hover or keyboard focus before selection.
// The row takes focus, and the mark is memoised on its own state and selection mode (decision 128).
const PresetMark = memo(function PresetMark({ id, checked, name, pick, mode }: PresetMarkProps) {
  const { t } = useT();
  const { token } = antdTheme.useToken();
  return (
    <button
      type="button"
      className="row-mark"
      data-idle={!checked && !mode ? "true" : undefined}
      tabIndex={-1}
      aria-pressed={checked}
      aria-label={t("files.select.item", { name })}
      style={{ position: "absolute", insetBlock: 0, insetInline: 0, opacity: !checked && !mode ? 0 : undefined, pointerEvents: !checked && !mode ? "none" : undefined }}
      onClick={(e) => {
        e.stopPropagation();
        pick(id, { toggle: true });
      }}
      onKeyDown={(e) => {
        // Enter and Space are the mark's own activation; the arrow keys reach the row, so they move on from the mark.
        if (e.key === "Enter" || e.key === " ") e.stopPropagation();
      }}
      onDoubleClick={(e) => e.stopPropagation()}
    >
      {checked ? (
        <CheckBadge size={17} ring={token.colorPrimaryBg} pos={{ insetBlockEnd: -3, insetInlineEnd: -3 }} />
      ) : (
        <CheckBadge size={17} ring={token.colorPrimaryBg} pos={{ insetBlockEnd: -3, insetInlineEnd: -3 }} empty />
      )}
    </button>
  );
}, presetMarkEqual);

export default PresetMark;
