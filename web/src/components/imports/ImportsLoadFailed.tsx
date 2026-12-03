// SPDX-License-Identifier: AGPL-3.0-or-later

import { Button } from "antd";
import { useT } from "../../lib/i18n";

// ImportsLoadFailed is what an import screen shows when its own texts did not load: the main catalogue's generic error and a
// retry, which reads the texts again. The main catalogue is always there, so the screen never goes blank (decision 92, im2).
export default function ImportsLoadFailed({ onRetry }: { onRetry: () => void }) {
  const { t } = useT();
  return (
    <div role="alert" style={{ padding: 16, display: "grid", gap: 8, justifyItems: "start" }}>
      <p style={{ margin: 0 }}>{t("error.generic")}</p>
      <Button onClick={onRetry}>{t("files.retry")}</Button>
    </div>
  );
}
