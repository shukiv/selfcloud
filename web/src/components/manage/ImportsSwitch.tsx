// SPDX-License-Identifier: AGPL-3.0-or-later

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Checkbox } from "antd";
import { useLang, useT } from "../../lib/i18n";
import { useAdminTextState } from "../../lib/manage/adminText";
import { failureText } from "../../lib/manage/failure";
import { getAccountImportSwitch, setArchiveSwitch } from "../../lib/imports/api";
import { queryKey } from "../../lib/query";
import { sessionChanged } from "../../lib/session";

// ImportsSwitch is the owner's switch for the archive import source (decision 92). It sits with the account's other
// policies on Overview, and its words are the admin catalogue's (decision 97), loaded with the Manage pages. Off, the members
// cannot start an archive import; the installation may have the source turned off too, and then there is no switch to show.
export default function ImportsSwitch({ account }: { account: string }) {
  const { t } = useT();
  const { ready, failed: textFailed, retry } = useAdminTextState();
  const lang = useLang();
  const qc = useQueryClient();
  const key = queryKey("imports-switch", account);

  const read = useQuery({
    queryKey: key,
    queryFn: () => getAccountImportSwitch(account),
    refetchOnMount: "always",
  });

  const change = useMutation({
    mutationFn: (next: boolean) => setArchiveSwitch(account, next),
    // The answer is written only if the person is still the one who asked, as the other switches are.
    onMutate: () => ({ changed: sessionChanged() }),
    onSettled: (_data, _err, _next, ctx) => {
      if (!ctx?.changed()) void qc.invalidateQueries({ queryKey: key });
    },
  });

  // A page outside the Manage gate, or a failed catalogue, still draws the error with its retry, never a raw key.
  if (!ready) {
    return textFailed ? (
      <p role="alert">
        {t("error.generic")}{" "}
        <button type="button" onClick={retry}>
          {t("files.retry")}
        </button>
      </p>
    ) : null;
  }

  const shown = read.data;
  if (!shown) {
    return read.isError ? (
      <Alert type="error" showIcon role="alert" message={failureText(read.error, lang)} style={{ marginBlockStart: 16 }} />
    ) : null;
  }
  if (!shown.imports_archive_available) return null;

  const error = change.isError ? failureText(change.error, lang) : null;

  return (
    <section aria-labelledby="imports-switch-title" style={{ display: "grid", gap: 8, marginBlockStart: 16 }}>
      <h2 id="imports-switch-title" style={{ margin: "0 0 8px", fontSize: 18, fontWeight: 600 }}>
        {t("imports.switch.title")}
      </h2>
      {error && <Alert type="error" showIcon role="alert" message={error} />}
      <Checkbox
        checked={shown.imports_archive}
        disabled={change.isPending}
        onChange={(e) => change.mutate(e.target.checked)}
      >
        {t("imports.switch.label")}
      </Checkbox>
      <p className="hint" style={{ margin: 0, fontSize: 13 }}>
        {t("imports.switch.hint")}
      </p>
      {change.isSuccess && (
        <p role="status" style={{ margin: 0, fontSize: 13 }}>
          {t("policy.saved")}
        </p>
      )}
    </section>
  );
}
