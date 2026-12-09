import { Space, Typography, message } from "antd";
import { AuthService } from "./bindings";

type Words = Record<string, string>;
interface Props {
  t: Words;
  msg: ReturnType<typeof message.useMessage>[0];
}

export default function AboutTab({ t, msg }: Props) {
  const open = async (action: () => Promise<void>) => {
    try {
      await action();
    } catch (error) {
      msg.error(error instanceof Error ? error.message : String(error));
    }
  };

  return (
    <Space direction="vertical" className="about-content">
      <Typography.Text>
        {t.version} 0.1.0
      </Typography.Text>
      <Typography.Text>{t.license}</Typography.Text>
      <Typography.Link onClick={() => void open(() => AuthService().OpenSource())}>
        {t.source}
      </Typography.Link>
      <Typography.Text className="about-winfsp">
        {t.winfspLabel}: <Typography.Link href="https://github.com/winfsp/winfsp" target="_blank" rel="noreferrer">
          WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos
        </Typography.Link>
      </Typography.Text>
    </Space>
  );
}
