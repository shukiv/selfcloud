// SPDX-License-Identifier: AGPL-3.0-or-later

import { lazy, Suspense } from "react";
import { Alert, Skeleton } from "antd";
import { useQuery } from "@tanstack/react-query";
import { useLang, useT } from "../../lib/i18n";
import { useAT } from "../../lib/audit/i18n";
import { useAdminText } from "../../lib/manage/adminText";
import { formatNumber } from "../../lib/files/format";
import { auditLog, listSpaces, usage } from "../../lib/manage/api";
import { collectAll } from "../../lib/manage/paging";
import { loadNames, NO_NAMES } from "../../lib/manage/names";
import { failureText } from "../../lib/manage/failure";
import { queryKey } from "../../lib/query";
import type { Usage } from "../../lib/manage/types";
import { withAdminText } from "../../components/manage/AdminTextGate";
import UsageMeter from "../../components/UsageMeter";
import { auditColumns, auditSaid, type AuditRow } from "../../components/manage/auditColumns";
import AuditTextFailure from "../../components/manage/AuditTextFailure";
import Listing from "../../components/files/Listing";
import PublicLinksSwitch from "../../components/share/PublicLinksSwitch";
import ImportsSwitch from "../../components/manage/ImportsSwitch";
import TemplatesFolderSetting from "../../components/manage/TemplatesFolderSetting";
// The comments and who-viewed switches (decisions 39 and 51) are a chunk of their own, with the comments catalogue.
const SharingSwitches = lazy(() => import("../../components/comments/SharingSwitches"));
import { OwnerOnly, useAccountID, useManageTitle } from "../../components/manage/OwnerPage";

// Overview: the account's usage and people, its recent activity, and the next steps while it is new. The names for the
// activity are read apart from the figures, so a failed names read leaves the figures and falls back to NO_NAMES.
interface Overview {
  usage: Usage;
  spaceCount: number;
  activity: AuditRow[];
}

async function readOverview(account: string): Promise<Overview> {
  const [u, spaces, log] = await Promise.all([
    usage(account),
    collectAll((c) => listSpaces(account, c)),
    auditLog(account, { limit: 10 }),
  ]);
  return { usage: u, spaceCount: spaces.items.length, activity: log.items };
}

function OverviewView() {
  const { t, tp } = useT();
  const { ready: auditReady, failed: auditFailed, t: at } = useAT();
  const adminText = useAdminText();
  const lang = useLang();
  const account = useAccountID();
  useManageTitle("manage.overview.title");

  const q = useQuery({
    queryKey: queryKey("manage", account, "overview"),
    queryFn: () => readOverview(account),
    enabled: account !== "",
    refetchOnMount: "always",
  });
  const names = useQuery({
    queryKey: queryKey("manage", account, "names"),
    queryFn: () => loadNames(account),
    enabled: account !== "",
    refetchOnMount: "always",
  });
  const lookup = names.data?.names ?? NO_NAMES;
  const said = (e: AuditRow) => auditSaid(e, lookup, t, at);
  const data = q.data;
  const people = data ? data.usage.users_active + data.usage.users_pending : 0;
  const fresh = data !== undefined && people <= 1 && data.spaceCount === 0;

  return (
    <div>
      <h1 className="page-title" style={{ fontSize: 20, fontWeight: 600, margin: "0 0 16px" }}>
        {t("manage.overview.title")}
      </h1>

      {q.isError && (
        <Alert type={data ? "warning" : "error"} showIcon role="alert" message={failureText(q.error, lang)} style={{ marginBottom: 12 }} />
      )}

      {q.isPending && account !== "" && <p role="status">{t("app.loading")}</p>}

      {account !== "" && <TemplatesFolderSetting account={account} />}

      {data && (
        <>
          <section aria-labelledby="usage-title" style={{ marginBlockEnd: 24 }}>
            <h2 id="usage-title" style={{ fontSize: 16, fontWeight: 600, margin: "0 0 8px" }}>
              {t("manage.overview.usage")}
            </h2>
            <UsageMeter used={data.usage.used_bytes} quota={data.usage.quota_bytes} />
          </section>

          <dl style={{ display: "grid", gap: 12, gridTemplateColumns: "repeat(auto-fit, minmax(160px, 1fr))", margin: 0 }}>
            <div>
              <dt>{t("manage.overview.people")}</dt>
              <dd style={{ margin: 0, fontSize: 20 }}>{formatNumber(data.usage.users_active, lang)}</dd>
              <dd style={{ margin: 0, color: "var(--ant-color-text-secondary)" }}>
                {tp("manage.overview.pending", data.usage.users_pending)}
              </dd>
            </div>
            <div>
              <dt>{t("manage.overview.spaces")}</dt>
              <dd style={{ margin: 0, fontSize: 20 }}>{formatNumber(data.spaceCount, lang)}</dd>
            </div>
            <div>
              <dt>{t("manage.overview.files")}</dt>
              <dd style={{ margin: 0, fontSize: 20 }}>{formatNumber(data.usage.files, lang)}</dd>
            </div>
          </dl>

          {account !== "" && (
            <>
              <div style={{ marginBlockStart: 16 }}>
                <PublicLinksSwitch account={account} />
              </div>
              <Suspense fallback={null}>
                <SharingSwitches account={account} />
              </Suspense>
              <p style={{ margin: "8px 0", fontSize: 14 }}>
                <a href="/manage/links">{t("links.openList")}</a>
              </p>
              <div style={{ marginBlockStart: 16 }}>
                <ImportsSwitch account={account} />
              </div>
            </>
          )}

          {fresh && (
            <section aria-labelledby="next-title" style={{ marginBlockStart: 24 }}>
              <h2 id="next-title" style={{ fontSize: 16, fontWeight: 600, margin: "0 0 8px" }}>
                {t("manage.overview.next")}
              </h2>
              <p style={{ display: "flex", flexWrap: "wrap", gap: 8, margin: 0 }}>
                <a className="btn primary" href="/manage/people">{t("manage.overview.inviteFirst")}</a>
                <a className="btn secondary" href="/manage/spaces">{t("manage.overview.createSpace")}</a>
              </p>
            </section>
          )}

          {/* The table is the region: it carries the section's name, so the section is not a second region (decision 122). */}
          <section style={{ marginBlockStart: 24 }}>
            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "baseline", gap: 8 }}>
              <h2 id="activity-title" style={{ margin: 0, fontSize: 16, fontWeight: 600 }}>
                {t("manage.overview.activity")}
              </h2>
              <a href="/manage/audit">{t("manage.overview.fullLog")}</a>
            </div>
            {/* The sentences wait for their catalogue: a skeleton until it is there, and the main catalogue's error
                with Retry when it fails. The figures above do not wait. */}
            {auditFailed ? (
              <AuditTextFailure />
            ) : !auditReady ? (
              <div role="status" aria-busy="true">
                <span className="sr-only">{t("app.loading")}</span>
                <Skeleton active paragraph={{ rows: 4 }} />
              </div>
            ) : (
              <Listing
                label={t("manage.overview.activity")}
                items={data.activity}
                rowLabel={said}
                columns={auditColumns(at, lang, said, { whenSecondary: true })}
                empty={{ title: t("manage.overview.noActivity"), description: adminText ? t("manage.empty.activity") : undefined }}
              />
            )}
          </section>
        </>
      )}
    </div>
  );
}

function OverviewPage() {
  return (
    <OwnerOnly section="overview">
      <OverviewView />
    </OwnerOnly>
  );
}

export default withAdminText(OverviewPage);
