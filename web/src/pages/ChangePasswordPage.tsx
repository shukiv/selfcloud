// SPDX-License-Identifier: AGPL-3.0-or-later

import { useState, type FormEvent } from "react";
import { Button } from "antd";
import { changePassword, loadMe } from "../lib/auth";
import { goSignedOut } from "../lib/outsideSignIn";
import { errorMessage, type Message } from "../lib/errors";
import { go } from "../lib/router";
import { useT } from "../lib/i18n";
import { passwordMinLength } from "../lib/brand";
import { flash, session } from "../lib/session";
import { useStore, get } from "../lib/store";
import { useSignOut } from "../components/useSignOut";
import Alert from "../components/Alert";
import Field, { describedBy } from "../components/Field";
import NewPasswordFields from "../components/NewPasswordFields";
import PasswordField from "../components/PasswordField";
import { checkNewPassword } from "./passwordRules";

// ChangePasswordPage replaces the signed-in person's password. The current one is asked first. forced is the page a person
// is kept on until the password is changed: it says so, and offers a sign-out instead of the rest of the app.
// While an installation admin is signed in as this person, the change is refused, so the page says why and has no form.
export default function ChangePasswordPage({ forced = false }: { forced?: boolean }) {
  const { t } = useT();
  const signOut = useSignOut();
  const minLength = useStore(passwordMinLength);
  const impersonating = !!useStore(session)?.impersonation;
  const [current, setCurrent] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [currentError, setCurrentError] = useState<string | null>(null);
  const [passwordError, setPasswordError] = useState<string | null>(null);
  const [confirmError, setConfirmError] = useState<string | null>(null);
  const [error, setError] = useState<Message | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(event: FormEvent) {
    event.preventDefault();
    setError(null);
    setCurrentError(current === "" ? "error.passwordRequired" : null);
    const check = checkNewPassword(password, confirm, get(passwordMinLength));
    setPasswordError(check.password);
    setConfirmError(check.confirm);
    if (current === "" || check.password || check.confirm) {
      document.getElementById(current === "" ? "change-current" : check.password ? "change-password" : "change-confirm")?.focus();
      return;
    }
    setBusy(true);
    try {
      await changePassword(current, password);
      // The server replaces this session's cookie, so the token in memory is read again.
      await loadMe();
      flash.set("change.done");
      go("/", { replace: true });
    } catch (err) {
      setError(errorMessage(err, "password"));
    } finally {
      setBusy(false);
    }
  }

  if (impersonating) {
    return (
      <div style={{ maxWidth: 560 }}>
        <h1 style={{ fontSize: 24 }}>{t("change.title")}</h1>
        <Alert message={{ key: "error.impersonation" }} />
      </div>
    );
  }

  return (
    <div style={{ maxWidth: 560 }}>
      <h1 style={{ fontSize: 24 }}>{t("change.title")}</h1>
      {forced && <p>{t("change.forced")}</p>}
      <Alert message={error} />
      <form onSubmit={submit} noValidate>
        <Field id="change-current" label={t("change.current")} error={currentError ? t(currentError) : null}>
          <PasswordField
            id="change-current"
            value={current}
            onChange={setCurrent}
            autoComplete="current-password"
            invalid={!!currentError}
            describedBy={describedBy("change-current", null, currentError)}
          />
        </Field>
        <NewPasswordFields
          idPrefix="change"
          password={password}
          confirm={confirm}
          onPassword={setPassword}
          onConfirm={setConfirm}
          labels={{ password: t("change.new"), confirm: t("change.confirm") }}
          passwordError={passwordError ? t(passwordError, { min: minLength }) : null}
          confirmError={confirmError ? t(confirmError) : null}
        />
        <Button type="primary" htmlType="submit" loading={busy} disabled={busy}>
          {t("change.submit")}
        </Button>
      </form>
      {forced && (
        <p style={{ marginBlockStart: 16 }}>
          {/* The accent link colour is faint on the dark card, so the text takes the paragraph's colour, underlined. */}
          <Button type="link" style={{ padding: 0, color: "inherit", textDecoration: "underline" }} onClick={() => void signOut(goSignedOut)}>
            {t("user.signOut")}
          </Button>
        </p>
      )}
    </div>
  );
}
