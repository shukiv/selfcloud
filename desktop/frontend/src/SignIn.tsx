import { useState } from "react";
import { Button, Form, Input, Tooltip, Typography, message } from "antd";
import { Copy } from "lucide-react";
import { AuthService } from "./bindings";
import { validateServer } from "./validation";

type Words = Record<string, string>;
interface Props {
  t: Words;
  code: string;
  setCode: (code: string) => void;
  failed: boolean;
  dark: boolean;
  clearFailure: () => void;
  msg: ReturnType<typeof message.useMessage>[0];
}

export default function SignIn({
  t,
  code,
  setCode,
  failed,
  dark,
  clearFailure,
  msg,
}: Props) {
  const [server, setServer] = useState("");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);

  const begin = async () => {
    if (loading) return;
    const validation = validateServer(server);
    if (validation) {
      setError(t[validation] ?? validation);
      return;
    }

    setError("");
    setLoading(true);
    try {
      const result = await AuthService().Begin(server);
      setCode(result.UserCode);
    } catch (failure) {
      msg.error(failure instanceof Error ? failure.message : String(failure));
    } finally {
      setLoading(false);
    }
  };

  const copyCode = async () => {
    try {
      await navigator.clipboard.writeText(code);
      msg.success(t.copy);
    } catch (failure) {
      msg.error(failure instanceof Error ? failure.message : String(failure));
    }
  };

  const openPage = async () => {
    try {
      await AuthService().OpenVerificationPage();
    } catch (failure) {
      msg.error(failure instanceof Error ? failure.message : String(failure));
    }
  };

  const cancel = async () => {
    try {
      await AuthService().Cancel();
      setCode("");
    } catch (failure) {
      msg.error(failure instanceof Error ? failure.message : String(failure));
    }
  };

  const validateAddress = () => {
    const key = validateServer(server);
    setError(key ? t[key] ?? key : "");
  };

  return (
    <section className="signin">
      <img src={dark ? "/selfcloud-mark.svg" : "/selfcloud.png"} width={48} alt={t.appName} />
      <Typography.Title level={3}>{t.signIn}</Typography.Title>
      <Form layout="vertical">
        <Form.Item
          label={t.server}
          help={error}
          validateStatus={error ? "error" : ""}
        >
          <Input
            dir="ltr"
            classNames={{ input: "desktop-ltr-input" }}
            style={{ direction: "ltr", textAlign: "left" }}
            aria-label={t.server}
            placeholder="https://cloud.example"
            value={server}
            onChange={(event) => setServer(event.target.value)}
            onBlur={validateAddress}
          />
        </Form.Item>
      </Form>
      {failed ? (
        <>
          <Typography.Text type="danger">{t.denied}</Typography.Text>
          <Button
            onClick={() => {
              clearFailure();
              setCode("");
            }}
          >
            {t.startAgain}
          </Button>
        </>
      ) : null}
      {!failed && code ? (
        <>
          <Typography.Text className="code" dir="ltr">{code}</Typography.Text>
          <Tooltip title={t.copy}>
            <Button
              aria-label={t.copy}
              icon={<Copy size={16} />}
              onClick={() => void copyCode()}
            />
          </Tooltip>
          <Button type="link" onClick={() => void openPage()}>
            {t.openAgain}
          </Button>
          <Typography.Text>{t.waiting}</Typography.Text>
          <Button onClick={() => void cancel()}>{t.cancel}</Button>
        </>
      ) : null}
      {!failed && !code ? (
        <Button
          type="primary"
          loading={loading}
          disabled={loading}
          onClick={() => void begin()}
        >
          {t.signIn}
        </Button>
      ) : null}
    </section>
  );
}
