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
  type MountState,
  type Status,
} from "./bindings";
// @ts-expect-error Wails provides this runtime module.
import { Events } from "/wails/runtime.js";
import { dictionaries } from "./i18n";
import { errorText } from "./errorText";
import { fillCount, pendingTotal } from "./viewModels";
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

type Words = Record<string, string>;
type Confirm = (options: { title: string; content: string; okText: string; cancelText: string; onOk: () => Promise<void> | void }) => unknown;

/** One short line under the server name while the server is not answering yet. */
export function WaitingLine({ t, waiting }: { t: Words; waiting: boolean }) {
  return waiting ? <div className="account-waiting"><small>{t.waitingForServer}</small></div> : null;
}

/** Asks before quitting while files still wait to upload; OK unmounts everything and quits. */
export function confirmQuit(t: Words, n: number, confirm: Confirm, quitAnyway: () => Promise<void>, report: (error: unknown) => void): void {
  confirm({
    title: t.quitTitle,
    content: fillCount(t.quitPending, n),
    okText: t.quitAnyway,
    cancelText: t.cancel,
    onOk: async () => {
      try {
        await quitAnyway();
      } catch (error) {
        report(error);
      }
    },
  });
}

/** Asks before signing out while files still wait to upload; OK runs the normal sign-out. */
export function confirmSignOut(t: Words, n: number, confirm: Confirm, signOut: () => Promise<void>): void {
  confirm({
    title: t.signOut,
    content: fillCount(t.signOutPending, n),
    okText: t.signOut,
    cancelText: t.cancel,
    onOk: signOut,
  });
}

export default function App() {
  const [status, setStatus] = useState<Status>({
    SignedIn: false,
    Server: "",
    Name: "",
    Email: "",
    Waiting: false,
  });
  const [code, setCode] = useState("");
  const [mounts, setMounts] = useState<Mount[]>([]);
  const [mountStates, setMountStates] = useState<Record<string, MountState>>({});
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
  // The event handlers are registered once; they read the newest words and actions from here.
  const latest = useRef<{ t: Words; report: (error: unknown) => void; signOut: () => Promise<void> }>({
    t,
    report,
    signOut: async () => undefined,
  });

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
    const offStates = Events.On("mounts", (event: { data: Record<string, MountState> }) => {
      setMountStates(event.data ?? {});
    });
    const offConfirmQuit = Events.On("confirmQuit", (event: { data: number }) => {
      const { t: words, report: fail } = latest.current;
      confirmQuit(words, Number(event.data), Modal.confirm, () => MountService().QuitAnyway(), fail);
    });
    const offConfirmSignOut = Events.On("confirmSignOut", (event: { data: number }) => {
      const { t: words, signOut: out } = latest.current;
      confirmSignOut(words, Number(event.data), Modal.confirm, out);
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
      offConfirmQuit();
      offConfirmSignOut();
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

  const requestSignOut = async () => {
    const waiting = pendingTotal(mountStates);
    if (waiting > 0) confirmSignOut(t, waiting, Modal.confirm, signOut);
    else await signOut();
  };

  latest.current = { t, report, signOut };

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
                    <WaitingLine t={t} waiting={status.Waiting} />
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
                        signOut={requestSignOut}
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
