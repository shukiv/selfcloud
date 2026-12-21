import { Button, Form, Select, Space, Switch, Typography, message } from "antd";
import { useEffect, useState } from "react";
import { SettingsService } from "./bindings";
import { errorText } from "./errorText";

type Words = Record<string, string>;
interface Props {
  t: Words;
  settings: { language: string; theme: string };
  setSettings: (value: { language: string; theme: string }) => void;
  signOut: () => Promise<void>;
  msg: ReturnType<typeof message.useMessage>[0];
}
const languages = ["ar", "en", "es", "fr", "he", "pt", "ru"];
const languageNames: Record<string, string> = {
  ar: "العربية",
  en: "English",
  es: "Español",
  fr: "Français",
  he: "עברית",
  pt: "Português",
  ru: "Русский",
};

export async function applyStartAtLoginChange(
  enabled: boolean,
  previous: boolean,
  setValue: (value: boolean) => void,
  save: (value: boolean) => Promise<void>,
  reload: () => Promise<boolean>,
  reportError: (error: unknown) => void,
  setSaving: (saving: boolean) => void,
): Promise<void> {
  setValue(enabled);
  setSaving(true);
  try {
    await save(enabled);
  } catch (error) {
    reportError(error);
    try {
      setValue(await reload());
    } catch {
      setValue(previous);
    }
  } finally {
    setSaving(false);
  }
}

export async function applyUpdateCheckChange(
  enabled: boolean,
  previous: boolean,
  setValue: (value: boolean) => void,
  save: (value: boolean) => Promise<void>,
  reload: () => Promise<boolean>,
  reportError: (error: unknown) => void,
  setSaving: (saving: boolean) => void,
): Promise<void> {
  setValue(enabled);
  setSaving(true);
  try {
    await save(enabled);
  } catch (error) {
    reportError(error);
    try {
      setValue(await reload());
    } catch {
      setValue(previous);
    }
  } finally {
    setSaving(false);
  }
}

export default function SettingsTab({ t, settings, setSettings, signOut, msg }: Props) {
  const [startAtLogin, setStartAtLogin] = useState(false);
  const [startAtLoginLoaded, setStartAtLoginLoaded] = useState(false);
  const [updateCheck, setUpdateCheck] = useState(true);
  const [updateCheckLoaded, setUpdateCheckLoaded] = useState(false);
  const [saving, setSaving] = useState(false);
  useEffect(() => {
    let active = true;
    void SettingsService().StartAtLogin().then((enabled: boolean) => {
      if (active) setStartAtLogin(enabled);
    }).catch((error: unknown) => {
      if (active) msg.error(errorText(error, t["error.unknown"]));
    }).finally(() => {
      if (active) setStartAtLoginLoaded(true);
    });
    return () => { active = false; };
  }, [msg, t]);

  useEffect(() => {
    let active = true;
    void SettingsService().UpdateCheck().then((enabled: boolean) => {
      if (active) setUpdateCheck(enabled);
    }).catch((error: unknown) => {
      if (active) msg.error(errorText(error, t["error.unknown"]));
    }).finally(() => {
      if (active) setUpdateCheckLoaded(true);
    });
    return () => { active = false; };
  }, [msg, t]);

  const changeUpdateCheck = async (enabled: boolean) => {
    const previous = updateCheck;
    await applyUpdateCheckChange(
      enabled,
      previous,
      setUpdateCheck,
      (value) => SettingsService().SetUpdateCheck(value),
      () => SettingsService().UpdateCheck(),
      (error) => msg.error(errorText(error, t["error.unknown"])),
      setSaving,
    );
  };

  const changeStartAtLogin = async (enabled: boolean) => {
    const previous = startAtLogin;
    await applyStartAtLoginChange(
      enabled,
      previous,
      setStartAtLogin,
      (value) => SettingsService().SetStartAtLogin(value),
      () => SettingsService().StartAtLogin(),
      (error) => msg.error(errorText(error, t["error.unknown"])),
      setSaving,
    );
  };

  const change = async (next: { language: string; theme: string }) => {
    setSettings(next);
    try {
      await SettingsService().Set(next.language, next.theme);
    } catch (error) {
      msg.error(errorText(error, t["error.unknown"]));
    }
  };

  return (
    <Space direction="vertical" className="settings-content">
      <Form layout="vertical">
        <Form.Item label={t.language}>
          <Select
            value={settings.language}
            options={languages.map((value) => ({
              value,
              label: languageNames[value],
            }))}
            onChange={(language) =>
              void change({ ...settings, language })
            }
          />
        </Form.Item>
        <Form.Item label={t.theme}>
          <Select
            value={settings.theme}
            options={["light", "dark", "system"].map((value) => ({
              value,
              label: t[value],
            }))}
            onChange={(theme) => void change({ ...settings, theme })}
          />
        </Form.Item>
      </Form>
      <div className="start-at-login-setting">
        <div>
          <div>{t.startAtLogin}</div>
          <Typography.Text type="secondary">{t.startAtLoginHelp}</Typography.Text>
        </div>
        <Switch
          aria-label={t.startAtLogin}
          checked={startAtLogin}
          loading={saving}
          disabled={!startAtLoginLoaded || saving}
          onChange={(enabled) => void changeStartAtLogin(enabled)}
        />
      </div>
      <div className="start-at-login-setting">
        <div>
          <div>{t.updateCheck}</div>
          <Typography.Text type="secondary">{t.updateCheckHelp}</Typography.Text>
        </div>
        <Switch
          aria-label={t.updateCheck}
          checked={updateCheck}
          loading={saving}
          disabled={!updateCheckLoaded || saving}
          onChange={(enabled) => void changeUpdateCheck(enabled)}
        />
      </div>
      <Button danger onClick={() => void signOut()}>
        {t.signOut}
      </Button>
    </Space>
  );
}
