import { Alert, Typography } from "antd";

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

export default function UpdateBanner({ t, notice, dismiss, open }: Props) {
  return (
    <Alert
      type="info"
      showIcon
      closable
      onClose={dismiss}
      message={
        <span>
          {t.updateAvailable.replace("{version}", notice.Version)}{" "}
          <Typography.Link
            href={notice.URL}
            onClick={(event) => {
              event.preventDefault();
              open();
            }}
          >
            {t.updateDownload}
          </Typography.Link>
        </span>
      }
    />
  );
}
