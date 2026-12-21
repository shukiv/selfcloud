import { useEffect, useState } from "react";
import { Modal, Space, Typography, message } from "antd";
import { AuthService, SettingsService } from "./bindings";
import { errorText } from "./errorText";

type Words = Record<string, string>;
interface Props {
  t: Words;
  msg: ReturnType<typeof message.useMessage>[0];
}

export default function AboutTab({ t, msg }: Props) {
  const [version, setVersion] = useState("dev");
  const [noticesOpen, setNoticesOpen] = useState(false);
  const [noticesText, setNoticesText] = useState("");
  const [noticesLoading, setNoticesLoading] = useState(false);
  const [noticesError, setNoticesError] = useState("");

  useEffect(() => {
    let active = true;
    void SettingsService().Version().then((value: string) => {
      if (active && value) setVersion(value);
    }).catch(() => undefined);
    return () => { active = false; };
  }, []);

  const open = async (action: () => Promise<void>) => {
    try {
      await action();
    } catch (error) {
      msg.error(errorText(error, t["error.unknown"]));
    }
  };

  const openNotices = async () => {
    setNoticesOpen(true);
    setNoticesLoading(true);
    setNoticesError("");
    try {
      const response = await fetch("/THIRD_PARTY_NOTICES.md");
      if (!response.ok) throw new Error("notices request failed");
      setNoticesText(await response.text());
    } catch {
      setNoticesText("");
      setNoticesError(t.thirdPartyNoticesError);
    } finally {
      setNoticesLoading(false);
    }
  };

  return (
    <Space direction="vertical" className="about-content">
      <Typography.Text>
        {t.version} {version}
      </Typography.Text>
      <Typography.Text>{t.license}</Typography.Text>
      <Typography.Text type="secondary">{t.updateCheckHelp}</Typography.Text>
      <Typography.Link href="#" onClick={(event) => { event.preventDefault(); return openNotices(); }}>
        {t.thirdPartyNotices}
      </Typography.Link>
      <Typography.Link onClick={() => void open(() => AuthService().OpenSource())}>
        {t.source}
      </Typography.Link>
      <Typography.Text className="about-winfsp">
        {t.winfspLabel}: <Typography.Link href="https://github.com/winfsp/winfsp" target="_blank" rel="noreferrer">
          WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos
        </Typography.Link>
      </Typography.Text>
      <Modal title={t.thirdPartyNotices} open={noticesOpen} onCancel={() => setNoticesOpen(false)} footer={null}>
        {noticesError ? (
          <Typography.Text role="alert" type="danger">{noticesError}</Typography.Text>
        ) : noticesLoading ? (
          <Typography.Text>{t.thirdPartyNoticesLoading}</Typography.Text>
        ) : (
          <pre style={{ maxHeight: "70vh", overflowY: "auto", whiteSpace: "pre-wrap", overflowWrap: "anywhere", fontFamily: "monospace", margin: 0 }}>
            {noticesText}
          </pre>
        )}
      </Modal>
    </Space>
  );
}
