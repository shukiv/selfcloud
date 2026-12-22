// SPDX-License-Identifier: AGPL-3.0-or-later

import { seg } from "../../lib/http/seg";
import { Button } from "antd";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "react-router-dom";
import { useLang } from "../../lib/i18n";
import { useIT, type ImportsT } from "../../lib/imports/i18n";
import ImportsLoadFailed from "./ImportsLoadFailed";
import Listing, { type ListColumn } from "../files/Listing";
import { formatDate } from "../../lib/files/format";
import { listImports, type ImportRow } from "../../lib/imports/api";
import { importStateKey } from "../../lib/imports/entry";

// ImportList is the caller's own imports, newest first (decision 92). Each row opens the import's progress page. The
// list is read a page at a time, with the token the last page answered; it shows only the caller's own imports, which is the
// server's rule, not a choice made here. It is the one table of the interface (decision 114), and an empty list keeps its
// headers with antd's Empty inside the body (the owner's rule of 2026-11-09).
// The list draws once its texts (the imports catalogue) are loaded, so its body takes the translator.
export default function ImportList() {
  const it = useIT();
  if (!it.ready) return it.failed ? <ImportsLoadFailed onRetry={it.retry} /> : null;
  return <ImportListBody t={it.t} />;
}

function ImportListBody({ t }: { t: ImportsT["t"] }) {
  const lang = useLang();
  const navigate = useNavigate();
  const list = useInfiniteQuery({
    queryKey: ["imports", "list"],
    queryFn: ({ pageParam }) => listImports(pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next ?? undefined,
  });
  const rows: ImportRow[] = list.data?.pages.flatMap((p) => p.imports) ?? [];

  const columns: ListColumn<ImportRow>[] = [
    {
      key: "state",
      title: t("imports.list.state"),
      render: (r) => <Link to={`/imports/${seg(r.id)}`}>{t(importStateKey(r.state))}</Link>,
    },
    {
      key: "started",
      title: t("imports.list.started"),
      secondary: true,
      ariaSort: "descending",
      render: (r) => <time dateTime={r.created_at}>{formatDate(r.created_at, lang)}</time>,
    },
    {
      key: "files",
      title: t("imports.list.files"),
      secondary: true,
      render: (r) => t("imports.count.files", { done: r.files, total: r.entries }),
    },
  ];

  return (
    <div>
      <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", justifyContent: "space-between", gap: "8px 12px", marginBlockEnd: 16 }}>
        <h1 style={{ margin: 0, fontSize: 20, fontWeight: 600 }}>{t("imports.list.title")}</h1>
      </div>
      {list.isError && <p role="alert">{t("imports.list.failed")}</p>}
      {list.isSuccess && (
        <>
          <Listing<ImportRow>
            label={t("imports.list.title")}
            items={rows}
            rowLabel={(r) => `${t(importStateKey(r.state))} ${formatDate(r.created_at, lang)}`}
            columns={columns}
            onOpen={(r) => navigate(`/imports/${seg(r.id)}`)}
            empty={{
              title: t("imports.list.empty"),
              description: t("imports.list.emptyDescription"),
              action: { label: t("imports.list.emptyAction"), onClick: () => navigate("/files") },
            }}
          />
          {list.hasNextPage && (
            <div style={{ display: "flex", justifyContent: "center", marginBlockStart: 16 }}>
              <Button loading={list.isFetchingNextPage} onClick={() => void list.fetchNextPage()}>
                {t("imports.list.more")}
              </Button>
            </div>
          )}
        </>
      )}
    </div>
  );
}
