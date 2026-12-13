// SPDX-License-Identifier: AGPL-3.0-or-later

import { Spin, Typography } from "antd";
import { Link } from "react-router-dom";
import { useCliText } from "../lib/cli/cliText";
import { useT } from "../lib/i18n";
import { publicUrl } from "../lib/auth";
import { useStore } from "../lib/store";

export function commandServer(raw: string): string {
  try {
    const parsed = new URL(raw);
    if (parsed.protocol === "http:" || parsed.protocol === "https:") {
      const validHostname = /^[A-Za-z0-9.-]+$/.test(parsed.hostname) || /^\[[0-9A-Fa-f:.]+\]$/.test(parsed.hostname);
      const port = parsed.port;
      if (!validHostname || (port !== "" && !/^\d+$/.test(port))) return window.location.origin;
      const path = /^[A-Za-z0-9._~/%-]*$/.test(parsed.pathname) ? parsed.pathname.replace(/\/+$/, "") : "";
      return `${parsed.protocol}//${parsed.hostname}${port === "" ? "" : `:${port}`}${path}`;
    }
  } catch {
    // An invalid server address uses the address that opened this page.
  }
  return window.location.origin;
}

export default function CommandLinePage() {
  const cliReady = useCliText();
  const { t } = useT();
  const raw = useStore(publicUrl);
  if (!cliReady) return <div style={{ textAlign: "center", padding: 24 }}><Spin /></div>;
  const server = commandServer(raw);
  const sections = [
    { key: "install", command: `curl -fsSL ${server}/install.sh | sh` },
    { key: "login", command: `selfcloud login --url ${server}` },
    { key: "mount", command: "mkdir ~/drive && selfcloud mount ~/drive" },
    { key: "update", command: "selfcloud update" },
  ] as const;
  return (
    <div>
      <h1 style={{ fontSize: 20, fontWeight: 600, margin: "0 0 4px" }}>{t("commandLine.title")}</h1>
      <p style={{ margin: "0 0 16px" }}>{t("commandLine.intro")} <Link to="/devices">{t("commandLine.devicesLink")}</Link></p>
      {sections.map(({ key, command }) => (
        <section key={key} aria-labelledby={`command-line-${key}`} style={{ marginBlockEnd: 20 }}>
          <h2 id={`command-line-${key}`} style={{ fontSize: 16, margin: "0 0 4px" }}>{t(`commandLine.${key}.title`)}</h2>
          <p style={{ margin: "0 0 8px" }}>{key === "login" ? <>{t("commandLine.login.body")} <Link to="/devices">{t("commandLine.devicesLink")}</Link>.</> : t(`commandLine.${key}.body`)}</p>
          <Typography.Text
            code
            dir="ltr"
            copyable={{ text: command, tooltips: [t("commandLine.copy"), t("commandLine.copied")] }}
            style={{ display: "block", padding: 12, overflowX: "auto", unicodeBidi: "isolate" }}
          >{command}</Typography.Text>
        </section>
      ))}
      <section aria-labelledby="command-line-windows">
        <h2 id="command-line-windows" style={{ fontSize: 16, margin: "0 0 4px" }}>{t("commandLine.windows.title")}</h2>
        <p>{t("commandLine.windows.body")}</p>
        <p>{t("commandLine.windows.unavailable")}</p>
      </section>
    </div>
  );
}
