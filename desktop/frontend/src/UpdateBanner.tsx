import { Alert, Button } from "antd";

type Words = Record<string, string>;
export interface UpdateNotice {
  Version: string;
  URL: string;
}
interface Props {
  t: Words;
  notice: UpdateNotice;
  dismiss: () => void;
  open: () => void;
}

function hostOf(url: string): string {
  try {
    return new URL(url).host;
  } catch {
    return "";
  }
}

function DownloadFrom({ words, host }: { words: string; host: string }) {
  const parts = words.split("{host}");
  return (
    <>
      {parts[0]}
      <bdi>{host}</bdi>
      {parts.slice(1).join("{host}")}
    </>
  );
}

export default function UpdateBanner({ t, notice, dismiss, open }: Props) {
  const host = hostOf(notice.URL);
  return (
    <Alert
      type="info"
      showIcon
      closable
      onClose={dismiss}
      message={
        <span>
          {t.updateAvailable.replace("{version}", notice.Version)}{" "}
          {/* A button, not an anchor: the link comes from the server and must never be a real href in the app window. */}
          <Button type="link" size="small" style={{ padding: 0, height: "auto" }} onClick={() => open()}>
            {host ? <DownloadFrom words={t.updateDownloadFrom} host={host} /> : t.updateDownload}
          </Button>
        </span>
      }
    />
  );
}
