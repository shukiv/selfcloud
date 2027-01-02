// SPDX-License-Identifier: AGPL-3.0-or-later

import { useQueryClient } from "@tanstack/react-query";
import { App } from "antd";
import { signOut, SignOutFailedError } from "../lib/auth";
import { useT } from "../lib/i18n";

export function useSignOut(): (after: () => void) => Promise<void> {
  const queryClient = useQueryClient();
  const { modal } = App.useApp();
  const { t } = useT();

  return async function attempt(after) {
    try {
      await signOut();
    } catch (err) {
      if (!(err instanceof SignOutFailedError)) {
        // Any other error comes after the server ended the session, so the person must still leave the page.
        after();
        throw err;
      }
      // Restart active reads after the guard drops. Repeating a write could apply it twice.
      void queryClient.invalidateQueries();
      modal.confirm({
        title: t("user.signOutFailedTitle"),
        content: err.offline ? t("user.signOutOffline") : t("user.signOutFailed"),
        okText: t("user.signOutRetry"),
        cancelText: t("common.close"),
        maskClosable: false,
        onOk: () => attempt(after),
      });
      return;
    }
    after();
  };
}
