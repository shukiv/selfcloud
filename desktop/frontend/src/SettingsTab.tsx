import { Button, Form, Select, Space, message } from "antd";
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

export default function SettingsTab({ t, settings, setSettings, signOut, msg }: Props) {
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
      <Button danger onClick={() => void signOut()}>
        {t.signOut}
      </Button>
    </Space>
  );
}
