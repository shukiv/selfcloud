// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useState, type ComponentType, type ReactNode } from "react";
import { Alert, Button, Spin } from "antd";
import { holdSwitch, useT } from "../../lib/i18n";
import { loadAdminText, useAdminTextState } from "../../lib/manage/adminText";

// AdminText draws its children once the admin catalogue of the current language is there. Until then it shows a status,
// and a page's own words (its title included) are not drawn, so no raw key shows. A failed load shows the main catalogue's
// error with the retry useAdminTextState gives, which clears the error in the same update that starts the load again.
// Once the page has been drawn, a language switch keeps it mounted and hidden while the new language's texts load, so
// what is typed in an open form is kept; the dialog that portals to <body> keeps the English text under the new language
// until its own arrives, never a raw key.
export function AdminText({ children }: { children: ReactNode }) {
  const { t } = useT();
  const { ready, failed, retry } = useAdminTextState();
  // drawn: the page has been drawn in this gate, so it stays mounted from then on.
  const [drawn, setDrawn] = useState(ready);
  useEffect(() => {
    if (ready) setDrawn(true);
  }, [ready]);
  // While the gate is open, a language switch loads the new language's texts before the language changes, so the page
  // is not drawn in the new language before they are there. A failed load does not stop the switch: the gate shows the
  // error and its retry.
  useEffect(() => holdSwitch((l) => loadAdminText(l).catch(() => undefined)), []);

  const status = (
    <div role="status" style={{ display: "grid", placeItems: "center", minHeight: 240 }}>
      <Spin tip={t("app.loading")} />
    </div>
  );
  const alert = (
    <Alert
      type="error"
      showIcon
      role="alert"
      message={t("error.generic")}
      action={
        <Button size="small" onClick={retry}>
          {t("files.retry")}
        </Button>
      }
      style={{ margin: 16 }}
    />
  );

  if (!drawn) {
    if (failed) return alert;
    return status;
  }
  return (
    <>
      {!ready && (failed ? alert : status)}
      <div style={{ display: ready ? "contents" : "none" }}>{children}</div>
    </>
  );
}

// withAdminText wraps a page so that it is drawn only with its admin catalogue. The page's own hooks, its title included,
// run inside the gate, so they see the texts.
export function withAdminText<P extends object>(Page: ComponentType<P>): ComponentType<P> {
  function Gated(props: P) {
    return (
      <AdminText>
        <Page {...props} />
      </AdminText>
    );
  }
  Gated.displayName = `AdminText(${Page.displayName ?? Page.name})`;
  return Gated;
}
