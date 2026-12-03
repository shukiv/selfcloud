// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useState, type FormEvent } from "react";
import { Button, Input, Spin, Typography } from "antd";
import { cliApprove, cliLookup, type CliRequest } from "../lib/cli";
import { dropCode, keepCode, readCode } from "../lib/cli/keptCode";
import { useCliText } from "../lib/cli/cliText";
import { ApiError } from "../lib/api";
import { errorMessage, type Message } from "../lib/errors";
import { useT } from "../lib/i18n";
import { session } from "../lib/session";
import { useStore } from "../lib/store";
import AuthLayout from "../components/AuthLayout";
import Alert from "../components/Alert";

// CliApprovePage approves a terminal's sign-in (decision 125). The person types the code the terminal shows; the code is
// never in the address. The page shows the sign-in first, so the person can see the terminal's name, the address it came
// from, and when it started, and approves or leaves it. Nothing is approved on a wrong code, and a must-change user is
// told to change the password first.
export default function CliApprovePage() {
  const cliReady = useCliText();
  const { t } = useT();
  const me = useStore(session);
  const userId = me?.user.id ?? "";
  const [code, setCode] = useState("");
  const [request, setRequest] = useState<CliRequest | null>(null);
  const [done, setDone] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Message | null>(null);

  // The sign-in return can mount this page more than once: read the code the tab kept while the session ended without
  // removing it, so every mount fills it. Sending the code or changing the field forgets it.
  useEffect(() => {
    const kept = readCode(userId);
    if (kept !== null) setCode(kept);
  }, [userId]);

  // problem turns a refusal into the sentence that says why. A wrong code and an expired one have their own sentences.
  function problem(err: unknown): Message {
    if (err instanceof ApiError) {
      if (err.details.reason === "wrong_code" || err.details.reason === "malformed_code") return { key: "cliApprove.wrong" };
      if (err.details.reason === "expired") return { key: "cliApprove.expired" };
      if (err.details.reason === "already_approved") return { key: "cliApprove.alreadyDone" };
      if (err.details.reason === "password_change_required") return { key: "cliApprove.mustChange" };
      if (err.status === 403 && err.code === "forbidden") return { key: "cliApprove.admin" };
    }
    return errorMessage(err);
  }

  // keepOnExpiry keeps the typed code for the sign-in return when the session ended under the request (decision 244).
  // The person is the one the request was sent for, read before the await because the 401 clears the session.
  function keepOnExpiry(err: unknown, user: string): void {
    if (err instanceof ApiError && err.status === 401) keepCode(code, user);
  }

  // lookup shows the sign-in the typed code names. A wrong code is refused here, with nothing approved.
  async function lookup(e: FormEvent) {
    e.preventDefault();
    const user = userId;
    dropCode();
    setError(null);
    setBusy(true);
    try {
      setRequest(await cliLookup(code));
    } catch (err) {
      keepOnExpiry(err, user);
      setError(problem(err));
    } finally {
      setBusy(false);
    }
  }

  // approve approves the shown sign-in for the person whose session this browser holds.
  async function approve() {
    const user = userId;
    dropCode();
    setError(null);
    setBusy(true);
    try {
      await cliApprove(code);
      setDone(true);
    } catch (err) {
      keepOnExpiry(err, user);
      setError(problem(err));
    } finally {
      setBusy(false);
    }
  }

  // leave forgets the shown sign-in and the code. Nothing is sent, so the terminal's request stays until it ends.
  function leave() {
    dropCode();
    setRequest(null);
    setCode("");
    setError(null);
  }

  // The page's words are in their own catalogue, which loads with the page: until it is there, a spinner stands in for them.
  if (!cliReady) {
    return (
      <AuthLayout>
        <div style={{ textAlign: "center", padding: 24 }}>
          <Spin />
        </div>
      </AuthLayout>
    );
  }

  return (
    <AuthLayout>
      <h1 style={{ marginTop: 0, fontSize: 24 }}>{t("cliApprove.title")}</h1>
      {done ? (
        <p>{t("cliApprove.done")}</p>
      ) : request === null ? (
        <form onSubmit={(e) => void lookup(e)}>
          <p>{t("cliApprove.body")}</p>
          <label htmlFor="cli-code" style={{ display: "block", marginBottom: 4 }}>{t("cliApprove.codeLabel")}</label>
          <Input
            id="cli-code"
            value={code}
            autoComplete="off"
            autoCapitalize="characters"
            spellCheck={false}
            maxLength={12}
            onChange={(e) => {
              setCode(e.target.value);
              dropCode();
            }}
            style={{ marginBottom: 12, fontFamily: "monospace", letterSpacing: 2 }}
          />
          <Alert message={error} />
          <Button type="primary" htmlType="submit" block loading={busy} disabled={busy || code.trim() === ""}>
            {t("cliApprove.lookup")}
          </Button>
        </form>
      ) : (
        <div>
          <p>{t("cliApprove.check")}</p>
          <dl style={{ margin: "0 0 12px" }}>
            <dt>{t("cliApprove.client")}</dt>
            <dd style={{ margin: "0 0 8px" }}>{request.client_name}</dd>
            <dt>{t("cliApprove.ip")}</dt>
            <dd style={{ margin: "0 0 8px" }}>{request.client_ip}</dd>
            <dt>{t("cliApprove.agent")}</dt>
            <dd style={{ margin: "0 0 8px" }}>{request.user_agent}</dd>
            <dt>{t("cliApprove.started")}</dt>
            <dd style={{ margin: "0 0 8px" }}>{new Date(request.created_at).toLocaleString()}</dd>
          </dl>
          <p role="note" style={{ color: "var(--ant-color-text-secondary)", margin: "0 0 8px" }}>{t("cliApprove.named")}</p>
          <p role="note" style={{ fontWeight: 600, margin: "0 0 12px" }}>{t("cliApprove.warning")}</p>
          <p>{t("cliApprove.scope")}</p>
          <Alert message={error} />
          <Button type="primary" block loading={busy} disabled={busy} onClick={() => void approve()}>
            {t("cliApprove.approve")}
          </Button>
          <Typography.Paragraph style={{ marginTop: 12 }}>
            <Button type="link" onClick={leave}>{t("cliApprove.notMe")}</Button>
          </Typography.Paragraph>
        </div>
      )}
    </AuthLayout>
  );
}
