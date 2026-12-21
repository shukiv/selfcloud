import { useEffect, useRef, useState } from "react";
import {
  App as AntApp,
  Alert,
  ConfigProvider,
  Modal,
  Space,
  Tabs,
  message,
  theme,
} from "antd";
import {
  AuthService,
  MountService,
  SettingsService,
  UpdateService,
  type Mount,
  type Status,
} from "./bindings";
// @ts-expect-error Wails provides this runtime module.
import { Events } from "/wails/runtime.js";
import { dictionaries } from "./i18n";
import { errorText } from "./errorText";
import AboutTab from "./AboutTab";
import MountModal from "./MountModal";
import MountsTable from "./MountsTable";
import SettingsTab from "./SettingsTab";
import SignIn from "./SignIn";
import UpdateBanner, { type UpdateNotice } from "./UpdateBanner";
import "antd/dist/reset.css";
import "./style.css";

export async function startupErrorOnce(
  checked: { current: boolean },
  read: () => Promise<string>,
  show: (text: string) => void,
): Promise<void> {
  if (checked.current) return;
  checked.current = true;
  const startupError = await read();
  if (startupError) show(startupError);
}

export default function App() {
  const [status, setStatus] = useState<Status>({
    SignedIn: false,
    Server: "",
    Name: "",
    Email: "",
  });
  const [code, setCode] = useState("");
  const [mounts, setMounts] = useState<Mount[]>([]);
  const [mountStates, setMountStates] = useState<Record<string, { Mounted: boolean; Err: string }>>({});
  const [mountAvailability, setMountAvailability] = useState<[boolean, string]>([false, "mounting"]);
  const [tab, setTab] = useState("mounts");
  const [modalOpen, setModalOpen] = useState(false);
  const [editing, setEditing] = useState<Mount | null>(null);
  const [settings, setSettings] = useState({ language: "en", theme: "system" });
  const [platform, setPlatform] = useState("linux");
  const [home, setHome] = useState("");
  const [failed, setFailed] = useState(false);
  const [updateNotice, setUpdateNotice] = useState<UpdateNotice | null>(null);
  const [dismissedUpdate, setDismissedUpdate] = useState("");
  const startupErrorChecked = useRef(false);
  const [keychainUnavailable, setKeychainUnavailable] = useState(false);
  const [systemDark, setSystemDark] = useState(
    () => window.matchMedia?.("(prefers-color-scheme: dark)").matches ?? false,
  );
  const [msg, context] = message.useMessage();
  const warned = useRef(false);
  const language = settings.language in dictionaries ? settings.language : "en";
  const t = dictionaries[language as keyof typeof dictionaries];
  const dark = settings.theme === "dark" || (settings.theme === "system" && systemDark);

  const report = (error: unknown) => {
    msg.error(errorText(error, t["error.unknown"]));
  };

  const refresh = async () => {
    try {
      const [auth, currentMounts, currentSettings, osName, defaultPath, available, states] = await Promise.all([
        AuthService().Status(),
        MountService().List(),
        SettingsService().Get(),
        MountService().Platform(),
        MountService().DefaultMountPath(),
        MountService().Availability(),
        MountService().States(),
      ]);
      setStatus(auth);
      setMounts(currentMounts ?? []);
      setMountAvailability(available);
      setMountStates(states ?? {});
      setSettings({ language: currentSettings.language, theme: currentSettings.theme });
      setPlatform(osName);
      setHome(defaultPath.replace(/[\\/]Selfcloud$/, ""));

      await startupErrorOnce(startupErrorChecked, () => AuthService().StartupError(), (text) => msg.error(text));
    } catch (error) {
      report(error);
    }
  };

  useEffect(() => {
    void refresh();
    const offAuth = Events.On("auth", (event: { data: Status }) => {
      setStatus(event.data);
      setCode("");
      setFailed(false);
      void refresh();
    });
    const offError = Events.On("authError", (event: { data: string }) => {
      const text = String(event.data);
      if (text.includes("expired") || text.includes("denied")) {
        setFailed(true);
      } else {
        msg.error(text);
      }
    });
    const offMounts = Events.On("mountsChanged", () => {
      void refresh();
    });
    const offStates = Events.On("mounts", (event: { data: Record<string, { Mounted: boolean; Err: string }> }) => {
      setMountStates(event.data ?? {});
    });
    const offMessage = Events.On("authMessage", (event: { data: string }) => {
      msg.info(String(event.data));
    });
    const offUpdate = Events.On("update", (event: { data: UpdateNotice | null }) => {
      setUpdateNotice(event.data ?? null);
    });
    void UpdateService().Notice().then((notice: UpdateNotice | null) => {
      if (notice) setUpdateNotice(notice);
    }).catch(() => undefined);

    return () => {
      offAuth();
      offError();
      offMounts();
      offStates();
      offMessage();
      offUpdate();
    };
  }, []);

  useEffect(() => {
    const media = window.matchMedia?.("(prefers-color-scheme: dark)");
    if (!media) return;

    const changed = (event: MediaQueryListEvent) => setSystemDark(event.matches);
    media.addEventListener("change", changed);
    return () => media.removeEventListener("change", changed);
  }, []);

  useEffect(() => {
    if (!status.SignedIn || warned.current) return;
    warned.current = true;
    void AuthService()
      .KeychainAvailable()
      .then((available: boolean) => {
        setKeychainUnavailable(!available);
      })
      .catch(report);
  }, [status.SignedIn, t.keychain]);

  const openAdd = async () => {
    setEditing(null);
    setModalOpen(true);
  };

  const openEdit = async (mount: Mount) => {
    setEditing(mount);
    setModalOpen(true);
  };

  const signOut = async () => {
    try {
      await AuthService().SignOut();
      await refresh();
    } catch (error) {
      report(error);
      Modal.confirm({
        title: t.signOut,
        content: t.localSignOutHelp,
        okText: t.localSignOut,
        cancelText: t.cancel,
        onOk: async () => {
          try {
            await AuthService().SignOutLocalOnly();
            await refresh();
          } catch (localError) {
            report(localError);
          }
        },
      });
    }
  };

  const changeSettings = async (next: typeof settings) => {
    setSettings(next);
    try {
      await SettingsService().Set(next.language, next.theme);
    } catch (error) {
      report(error);
    }
  };

  const direction = settings.language === "he" || settings.language === "ar" ? "rtl" : "ltr";
  const color = dark ? "#FFFFFF" : "#0D2142";
  const background = dark ? "#071531" : "#EDF0F6";

  return (
    <ConfigProvider
      direction={direction}
      theme={{
        algorithm: dark ? theme.darkAlgorithm : theme.defaultAlgorithm,
        token: {
          colorPrimary: dark ? "#2A5AA6" : "#053D8E",
          borderRadius: 4,
          colorBgLayout: background,
          colorBgContainer: dark ? "#0D2142" : "#FFFFFF",
          colorBgElevated: dark ? "#0D2142" : "#FFFFFF",
          colorText: color,
        },
      }}
    >
      <AntApp>
        {context}
        <main style={{ background, color }} dir={direction}>
          {updateNotice && updateNotice.Version !== dismissedUpdate ? (
            <UpdateBanner
              t={t}
              notice={updateNotice}
              dismiss={() => setDismissedUpdate(updateNotice.Version)}
              open={() => void UpdateService().OpenNotice().catch(report)}
            />
          ) : null}
          {!status.SignedIn ? (
            <SignIn
              t={t}
              code={code}
              setCode={setCode}
              failed={failed}
              dark={dark}
              clearFailure={() => setFailed(false)}
              msg={msg}
            />
          ) : (
            <>
              <header>
                <Space>
                  <img src={dark ? "/selfcloud-mark.svg" : "/selfcloud.png"} width={30} alt={t.appName} />
                  <div>
                    <b>{status.Name || status.Email || status.Server}</b>
                    <br />
                    <small dir="ltr">{status.Server}</small>
                  </div>
                </Space>
              </header>
              {keychainUnavailable ? (
                <Alert type="warning" showIcon message={t.keychain} closable={false} />
              ) : null}
              <Tabs
                activeKey={tab}
                onChange={setTab}
                items={[
                  {
                    key: "mounts",
                    label: t.mounts,
                    children: (
                      <MountsTable
                        t={t}
                        mounts={mounts}
                        states={mountStates}
                        availability={mountAvailability}
                        refresh={refresh}
                        add={openAdd}
                        edit={openEdit}
                        msg={msg}
                      />
                    ),
                  },
                  {
                    key: "settings",
                    label: t.settings,
                    children: (
                      <SettingsTab
                        t={t}
                        settings={settings}
                        setSettings={changeSettings}
                        signOut={signOut}
                        msg={msg}
                      />
                    ),
                  },
                  {
                    key: "about",
                    label: t.about,
                    children: <AboutTab t={t} msg={msg} />,
                  },
                ]}
              />
            </>
          )}
          <MountModal
            t={t}
            open={modalOpen}
            mount={editing}
            mounts={mounts}
            platform={platform}
            home={home}
            close={() => setModalOpen(false)}
            saved={refresh}
            msg={msg}
          />
        </main>
      </AntApp>
    </ConfigProvider>
  );
}
