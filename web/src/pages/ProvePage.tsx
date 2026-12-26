// SPDX-License-Identifier: AGPL-3.0-or-later

import { useRef, useState } from "react";
import { Button, Spin } from "antd";
import { confirmEmailProof } from "../lib/sharing/api";
import { errorMessage, type Message } from "../lib/errors";
import { go } from "../lib/router";
import { ApiError } from "../lib/apiError";
import { session } from "../lib/session";
import { useStore } from "../lib/store";
import { useT } from "../lib/i18n";
import AuthLayout from "../components/AuthLayout";
import Alert from "../components/Alert";
import DriveTextFailure from "../components/drive/DriveTextFailure";
import { useExternalText } from "../lib/share/externalText";
import { readFragmentToken } from "./linkToken";

// ProvePage asks the signed-in person to confirm the address a proof mail names. The link works only in a browser signed in
// as the user who asked for it (decision 187): another account's key can make a user with any address and ask for the mail,
// so opening the link proves nothing by itself. The token is in the address's fragment: it is read once, and removed from the
// address bar, and travels to the server in the body of the Confirm click only, never in an address or in storage. A person
// who is signed out, or signed in as another user, is told to sign in as the right one and open the mail's link again.
export default function ProvePage() {
  const { t } = useT();
  const me = useStore(session);
  const token = useRef<string | null>(null);
  if (token.current === null) token.current = readFragmentToken();
  const [done, setDone] = useState(false);
  const [wrongUser, setWrongUser] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Message | null>(token.current === "" ? { key: "error.linkInvalid" } : null);

  const confirm = () => {
    setBusy(true);
    setError(null);
    confirmEmailProof(token.current ?? "").then(
      () => {
        setBusy(false);
        setDone(true);
      },
      (err: unknown) => {
        setBusy(false);
        if (err instanceof ApiError && (err.status === 401 || err.status === 403) && err.code !== "user_disabled") setWrongUser(true);
        else setError(errorMessage(err, "link"));
      },
    );
  };

  // The page's own words load with it (decision 187); until they are there it draws the spinner, never a raw key.
  const ext = useExternalText();
  if (!ext.ready) {
    return <AuthLayout>{ext.failed ? <DriveTextFailure retry={ext.retry} /> : <Spin />}</AuthLayout>;
  }

  const signedIn = me !== null && !wrongUser;
  return (
    <AuthLayout>
      <h1 style={{ marginTop: 0, fontSize: 24 }}>{t("prove.title")}</h1>
      <Alert message={error} />
      {!done && token.current !== "" && !signedIn && (
        <>
          <p>{t("prove.signInFirst")}</p>
          <Button type="primary" onClick={() => go("/login")}>
            {t("prove.signIn")}
          </Button>
        </>
      )}
      {!done && token.current !== "" && signedIn && me !== null && (
        <>
          <p>
            {t("prove.confirmPrompt", {
              email: me.user.email,
              name: me.user.display_name,
              account: me.account?.name ?? "",
            })}
          </p>
          <Button type="primary" loading={busy} onClick={confirm}>
            {t("prove.confirm")}
          </Button>
        </>
      )}
      {done && (
        <>
          <Alert message={{ key: "prove.done" }} tone="success" />
          <Button type="primary" onClick={() => go("/shared")} style={{ marginTop: 16 }}>
            {t("nav.shared")}
          </Button>
        </>
      )}
    </AuthLayout>
  );
}
