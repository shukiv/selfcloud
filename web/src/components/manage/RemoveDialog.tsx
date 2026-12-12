// SPDX-License-Identifier: AGPL-3.0-or-later

import { useState } from "react";
import { App, Alert, Button, Modal } from "antd";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError } from "../../lib/apiError";
import { useLang, useT } from "../../lib/i18n";
import { failureText } from "../../lib/manage/failure";
import { personLabel } from "../../lib/manage/people";
import { removePerson } from "../../lib/manage/api";
import { useFlight } from "../../lib/flight";
import type { Person } from "../../lib/manage/types";
import { sessionChanged } from "../../lib/session";
import Confirm from "../Confirm";
import { useOnce } from "./OwnerPage";

// RemoveDialog removes a person and deletes their private files when they have any.
export interface RemoveDialogProps {
  account: string;
  person: Person;
  onclose: () => void;
  ondone: () => void;
}

type Files = { delete_files?: boolean };

export default function RemoveDialog({ account, person, onclose, ondone }: RemoveDialogProps) {
  const { t } = useT();
  const lang = useLang();
  const [step, setStep] = useState<"confirm" | "files">("confirm");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const once = useOnce();
  const flight = useFlight();
  const { message } = App.useApp();
  const qc = useQueryClient();
  const label = personLabel(person);

  // cancel closes the dialog at once, busy or not. A removal on its way is aborted, and the page says it may or may not have happened.
  const cancel = () => {
    if (flight.abort()) {
      void message.warning(t("common.cancelledMaybe"));
      // The removal may have gone through: the lists are read again, so it shows.
      void qc.invalidateQueries();
    }
    onclose();
  };

  const go = (files?: Files) =>
    once(async () => {
      const stale = sessionChanged();
      setBusy(true);
      setError(null);
      try {
        await removePerson(account, person.id, files, flight.start());
        if (stale()) return;
        ondone();
      } catch (err) {
        if (stale()) return;
        // A conflict with no reason is the files question: the server did not remove the person.
        if (step === "confirm" && err instanceof ApiError && err.code === "conflict" && typeof err.details.reason !== "string") {
          setStep("files");
        } else {
          setError(failureText(err, lang));
        }
      } finally {
        flight.end();
        setBusy(false);
      }
    });

  if (step === "confirm") {
    return (
      <Confirm
        id="remove"
        title={t("people.remove.title", { name: label })}
        message={t("people.remove.message", { name: label })}
        action={t("people.remove.action")}
        danger
        busy={busy}
        error={error}
        onconfirm={() => void go()}
        onclose={onclose}
        oncancel={cancel}
      />
    );
  }

  const submit = () => {
    void go({ delete_files: true });
  };

  return (
    <Modal open title={t("people.remove.filesTitle", { name: label })} onCancel={cancel} maskClosable={false} footer={null} destroyOnClose>
      <form
        id="remove-files"
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
        style={{ display: "grid", gap: 12 }}
      >
        <p style={{ margin: 0 }}>{t("people.remove.filesMessage")}</p>
        {error && <Alert type="error" showIcon role="alert" message={error} />}
        <div style={{ display: "flex", flexWrap: "wrap", gap: 8, justifyContent: "flex-end" }}>
          <Button onClick={cancel}>
            {t("common.cancel")}
          </Button>
          <Button type="primary" danger htmlType="submit" loading={busy} disabled={busy}>
            {t("people.remove.action")}
          </Button>
        </div>
      </form>
    </Modal>
  );
}
