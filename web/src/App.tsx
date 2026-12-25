// SPDX-License-Identifier: AGPL-3.0-or-later

import { configure } from "./lib/offline/lifecycle";
import { lazy, Suspense, useEffect, useRef, useState, type ReactNode } from "react";
import { Navigate, useLocation, useNavigate } from "react-router-dom";
import { Spin, ConfigProvider, Button, Result } from "antd";
import type { Locale } from "antd/es/locale";
import enUS from "antd/locale/en_US";
import { ApiError } from "./lib/api";
import { applyMe, fetchMe, loadInfo, loadMe } from "./lib/auth";
import { seedLimits } from "./lib/files/api";
import { queryKey } from "./lib/query";
import { useQueryClient } from "@tanstack/react-query";
import { applyBrand, DEFAULT_BRAND, passwordMinLength } from "./lib/brand";
import { maxExpiryDays } from "./lib/sharing/limits";
import { CONVERT_FEATURE, featureOn, officeConvert } from "./lib/files/convert";
import { EDIT_FEATURE, officeEdit } from "./lib/files/editor";
import { readerOn, readerOrigin, READER_FEATURE, safeReaderOrigin } from "./lib/files/reader";
import { ALBUM_COVERS_FEATURE, albumCoversEnabled } from "./lib/files/onlineAlbumCover";
import { CHROMECAST_FEATURE, chromecastEnabled } from "./lib/files/chromecast";
import { BROWSER_DECODER_FEATURE, browserDecoderEnabled } from "./lib/files/browserDecoder";
import { go, signInURL } from "./lib/router";
import { afterSignIn } from "./lib/next";
import { outsideSignIn } from "./lib/outsideSignIn";
import { frameSession } from "./lib/frame";
import { session } from "./lib/session";
import { homeFor, mayOpen, targetOf, type ManageSection, type Target } from "./lib/routes";
import type { Me, User } from "./lib/types";
import { antdLocaleOf, directionOf, guessLang, matchLang, setLang, useLang, useT, type Lang } from "./lib/i18n";
import { PREF_LANG, readPref } from "./lib/prefs";
import { useStore } from "./lib/store";
import Shell from "./components/Shell";
import AuthLayout from "./components/AuthLayout";
import OutsideRedirect from "./components/OutsideRedirect";
import NotFoundPage from "./pages/NotFoundPage";
import { markSignedIn } from "./lib/pwa/cacheState";
import ShareHold from "./components/share/ShareHold";
import { warmImport } from "./lib/warm";

// The auth pages load on first use (decision 198): a signed-in person's first screen never draws them, and their antd
// Input, Radio and Typography stay out of the first load. A signed-out visitor's first screen is one of them, so Boot
// starts their chunks while it reads the session, and the signed-in shell warms them on idle for the sign-out to come.
const authLoaders = {
  login: () => import("./pages/LoginPage"),
  forgot: () => import("./pages/ForgotPage"),
  reset: () => import("./pages/ResetPage"),
  verify: () => import("./pages/VerifyPage"),
  confirmDevice: () => import("./pages/ConfirmDevicePage"),
  emailChange: () => import("./pages/EmailChangePage"),
  signIn: () => import("./pages/SignInPage"),
};
const LoginPage = lazy(authLoaders.login);
const ForgotPage = lazy(authLoaders.forgot);
const ResetPage = lazy(authLoaders.reset);
const VerifyPage = lazy(authLoaders.verify);
const ConfirmDevicePage = lazy(authLoaders.confirmDevice);
const EmailChangePage = lazy(authLoaders.emailChange);
const SignInPage = lazy(authLoaders.signIn);

// warmAuthPages starts every auth chunk; a failed one is left to its own page's load, which reports it where it draws.
function warmAuthPages(): Promise<unknown> {
  return Promise.all(Object.values(authLoaders).map((load) => load().catch(() => undefined)));
}

// Pages beyond the shell and the auth pages load on first use, so the first load of sign-in stays small.
const FilesPage = lazy(() => import("./pages/FilesPage"));
const NodeLinkPage = lazy(() => import("./pages/NodeLinkPage"));
const NewGalleryPage = lazy(() => import("./pages/NewGallery"));
// The /edit/ address: a code file opens the code editor, anything else the office editor (pages/EditRoute.tsx).
const EditRoute = lazy(() => import("./pages/EditRoute"));
const ReaderPage = lazy(() => import("./pages/ReaderPage"));
const NewDocumentWaitPage = lazy(() => import("./pages/NewDocumentWaitPage"));
const TrashPage = lazy(() => import("./pages/TrashPage"));
const SharedPage = lazy(() => import("./pages/SharedPage"));
const RequestsPage = lazy(() => import("./pages/RequestsPage"));
const OpenLinkPage = lazy(() => import("./pages/OpenLinkPage"));
const StarredPage = lazy(() => import("./pages/StarredPage"));
const MediaPage = lazy(() => import("./pages/MediaPage"));
const RecentPage = lazy(() => import("./pages/RecentPage"));
const KeptPage = lazy(() => import("./pages/KeptPage"));
const StoragePage = lazy(() => import("./pages/StoragePage"));
const SearchPage = lazy(() => import("./pages/SearchPage"));
const NotificationsPage = lazy(() => import("./pages/NotificationsPage"));
// The caller's imports: the list, and one import's progress page (decision 92, im2).
const ImportList = lazy(() => import("./components/imports/ImportList"));
const ImportProgress = lazy(() => import("./components/imports/ImportProgress"));
// The share page (decision 82) is the place the share sheet sends files to. Its code stays out of the first load.
const SharePage = lazy(() => import("./pages/SharePage"));
const ManageOverviewPage = lazy(() => import("./pages/manage/OverviewPage"));
const ManagePeoplePage = lazy(() => import("./pages/manage/PeoplePage"));
const ManageGroupsPage = lazy(() => import("./pages/manage/GroupsPage"));
const ManageSpacesPage = lazy(() => import("./pages/manage/SpacesPage"));
const ManageStoragePage = lazy(() => import("./pages/manage/StoragePage"));
const ManageLabelsPage = lazy(() => import("./pages/manage/LabelsPage"));
const ManageLinksPage = lazy(() => import("./pages/manage/LinksPage"));
const ManageEmbeddingPage = lazy(() => import("./pages/manage/EmbeddingPage"));
const ManageAuditPage = lazy(() => import("./pages/manage/AuditPage"));
const AdminTenantsPage = lazy(() => import("./pages/admin/TenantsPage"));
const AdminTenantPage = lazy(() => import("./pages/admin/TenantPage"));
const AdminAdminsPage = lazy(() => import("./pages/admin/AdminsPage"));
const AdminSettingsPage = lazy(() => import("./pages/admin/SettingsPage"));
const ChangePasswordPage = lazy(() => import("./pages/ChangePasswordPage"));
const CliApprovePage = lazy(() => import("./pages/CliApprovePage"));
const DevicesPage = lazy(() => import("./pages/DevicesPage"));
const CommandLinePage = lazy(() => import("./pages/CommandLinePage"));
const AppPasswordsPage = lazy(() => import("./pages/AppPasswordsPage"));
// The proof page redeems a mailed token; the external item page opens what another account shared (decision 189).
const ProvePage = lazy(() => import("./pages/ProvePage"));
const ExternalItemPage = lazy(() => import("./pages/ExternalItemPage"));
// The signed-out page (decision 204) is reached only with an outside sign-in page set, so it stays out of the first load.
const SignedOutPage = lazy(() => import("./pages/SignedOutPage"));
// The frame's session-ended view (decision 214) is drawn only in a frame session whose session ended, so it stays out of
// the first load.
const FrameEnded = lazy(() => import("./components/FrameEnded"));

// The views are the address's pages, read the way the Svelte build reads them, so both interfaces
// agree on what an address means.
type View =
  | "login" | "verify" | "reset" | "confirm-device" | "forgot" | "sign-in" | "share-link" | "email-change" | "prove" | "signed-out"
  | "files" | "node" | "starred" | "media" | "recent" | "kept" | "shared" | "requests" | "trash" | "storage" | "search" | "notifications"
  | "edit" | "read" | "new" | "manage" | "admin" | "change-password" | "share" | "devices" | "command-line" | "app-passwords" | "cli-approve" | "external" | "imports" | "import" | "notfound";

const PUBLIC_VIEWS: View[] = ["login", "verify", "reset", "confirm-device", "forgot", "sign-in", "share-link", "email-change", "prove", "signed-out"];

// The views of the drive: the files and the pages that list them. An installation admin is refused these.
const DRIVE_VIEWS: View[] = ["files", "node", "edit", "read", "new", "starred", "media", "recent", "kept", "shared", "requests", "trash", "storage", "search", "notifications", "share", "devices", "command-line", "app-passwords", "external", "imports", "import"];

export function viewFor(path: string): View {
  // The root is My files: the gate sends a person there (or to the admin's home) with a replace, so it is never drawn.
  if (path === "/" || path === "/files" || path.startsWith("/files/")) return "files";
  if (path.startsWith("/n/")) return "node";
  if (path.startsWith("/x/")) return "external";
  if (path.startsWith("/edit/")) return "edit";
  if (/^\/read\/nod_[A-Za-z0-9_-]+$/.test(path)) return "read";
  if (path.startsWith("/new/")) return "new";
  if (path === "/imports") return "imports";
  if (/^\/imports\/imp_[a-z0-9]{8,64}$/.test(path)) return "import";
  const target = targetOf(path);
  if (target !== null) return target.area;
  switch (path) {
    case "/login": return "login";
    case "/verify": return "verify";
    case "/prove": return "prove";
    case "/reset": return "reset";
    case "/confirm-device": return "confirm-device";
    case "/email-change": return "email-change";
    case "/forgot": return "forgot";
    case "/sign-in": return "sign-in";
    case "/signed-out": return "signed-out";
    case "/s": return "share-link";
    case "/shared": return "shared";
    case "/starred": return "starred";
    case "/media": return "media";
    case "/recent": return "recent";
    case "/kept": return "kept";
    case "/requests": return "requests";
    case "/trash": return "trash";
    case "/storage": return "storage";
    case "/search": return "search";
    case "/notifications": return "notifications";
    case "/share": return "share";
    case "/change-password": return "change-password";
    case "/devices": return "devices";
    case "/command-line": return "command-line";
    case "/app-passwords": return "app-passwords";
    case "/cli-approve": return "cli-approve";
    default: return "notfound";
  }
}

// chooseLang applies the first of: ?lang=, the signed-in person's language, this browser's saved
// choice, the browser's languages, English.
function chooseLang(account: { user: { locale: string } } | null): void {
  const query = new URLSearchParams(window.location.search).get("lang");
  const fromQuery = matchLang(query);
  const fromAccount = account ? matchLang(account.user.locale) : null;
  const rest = guessLang({ saved: readPref(PREF_LANG), browser: navigator.languages });
  void setLang(fromQuery ?? fromAccount ?? rest ?? "en");
}

// interceptLinks keeps in-app links inside the app: a same-origin link changes the page without a reload.
// Anything that leaves the site, or asks for a new tab, is left to the browser.
function interceptLinks(event: MouseEvent) {
  if (event.defaultPrevented || event.button !== 0) return;
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  const target = event.target as Element | null;
  const anchor = target?.closest?.("a[href]") as HTMLAnchorElement | null | undefined;
  if (!anchor || anchor.target || anchor.hasAttribute("download")) return;
  const url = new URL(anchor.href);
  if (url.origin !== window.location.origin) return;
  if (url.hash && url.pathname === window.location.pathname) return;
  event.preventDefault();
  go(url.pathname + url.search + url.hash);
}

function PageLoading() {
  const { t } = useT();
  return (
    <div role="status" style={{ display: "grid", placeItems: "center", minHeight: 240 }}>
      <Spin tip={t("app.loading")} />
    </div>
  );
}

function Loading() {
  const { t } = useT();
  return (
    <div role="status" style={{ display: "grid", placeItems: "center", minHeight: "100vh" }}>
      <Spin tip={t("app.loading")} size="large" />
    </div>
  );
}

// The waits between the start's reads of the signed-in person while the server cannot be reached: a second, doubling
// to sixteen, then every thirty. Retry and the window's online event read at once and start the waits again at a second.
const BOOT_RETRY_WAITS_MS = [1000, 2000, 4000, 8000, 16000, 30000];

// bootReadFailure names the cause of a failed read of the signed-in person: the answer's status, or "network" when no
// answer came. It never names the session or the answer's body.
function bootReadFailure(err: unknown): void {
  console.warn("boot: could not read the signed-in person", err instanceof ApiError && err.status > 0 ? err.status : "network");
}

// BootRetry is the start's "cannot reach" screen, in the same frame as Loading. Only a 401 means signed out; any other
// failure of the signed-in read keeps the session and shows this screen while the boot reads again on its own. The
// address is never moved, so the page opens where the person was once a read lands.
function BootRetry({ onRetry }: { onRetry: () => void }) {
  const { t } = useT();
  return (
    <div role="alert" data-testid="boot-retry" style={{ display: "grid", placeItems: "center", minHeight: "100vh" }}>
      <Result
        status="warning"
        title={t("app.bootRetry.title")}
        subTitle={t("app.bootRetry.body")}
        extra={
          <Button type="primary" onClick={onRetry}>
            {t("app.bootRetry.retry")}
          </Button>
        }
      />
    </div>
  );
}

// Boot loads the installation's brand and password rule, the signed-in person if there is one, and
// chooses the language, before anything else is drawn.
export function Boot({ children }: { children: ReactNode }) {
  const [ready, setReady] = useState(false);
  const [unreachable, setUnreachable] = useState(false);
  const qc = useQueryClient();
  const started = useRef(false);
  const retryRef = useRef<() => void>(() => {});
  // Links are listened to in their own effect: StrictMode runs an effect twice, and the boot below
  // must not run twice, since a failed second run would leave the page unready.
  useEffect(() => {
    document.addEventListener("click", interceptLinks);
    return () => document.removeEventListener("click", interceptLinks);
  }, []);
  // The boot's last step, shared by the first read and the retry screen's reads: a person is marked signed in, a
  // signed-out visitor's auth pages are started, the language is chosen, and the page is drawn.
  const finish = (me: Me | null) => {
    if (me) void markSignedIn();
    // A signed-out visitor's next screen is an auth page: start its chunks now, alongside the language read, so the
    // form waits for nothing the entry used to carry (decision 198).
    if (!me) void warmAuthPages();
    chooseLang(me);
    setReady(true);
  };
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    void (async () => {
      // The person's read goes out with the installation's, so the two cost one round trip, not two. Its failure is kept
      // and handled below, where the retry screen takes it; the catch here only keeps it from being reported while
      // /info is still pending.
      const meRead: Promise<{ me: Me | null } | { err: unknown }> = fetchMe().then(
        (me) => ({ me }),
        (err: unknown) => ({ err }),
      );
      let info: Awaited<ReturnType<typeof loadInfo>> | null = null;
      try {
        info = await loadInfo();
      } catch {
        info = null;
        await configure(undefined);
      }
      applyBrand(info?.brand ?? DEFAULT_BRAND);
      passwordMinLength.set(info?.passwordMinLength ?? 8);
      maxExpiryDays.set(info?.sharingMaxExpiryDays ?? 0);
      officeConvert.set(info !== null && featureOn(info.features, CONVERT_FEATURE));
      officeEdit.set(info !== null && featureOn(info.features, EDIT_FEATURE));
      const readerAvailable = info !== null && featureOn(info.features, READER_FEATURE);
      const origin = info !== null && readerAvailable ? safeReaderOrigin(info.readerOrigin) : null;
      readerOn.set(readerAvailable && origin !== null);
      readerOrigin.set(origin ?? "");
      albumCoversEnabled.set(info !== null && featureOn(info.features, ALBUM_COVERS_FEATURE));
      chromecastEnabled.set(info !== null && featureOn(info.features, CHROMECAST_FEATURE));
      browserDecoderEnabled.set(info !== null && featureOn(info.features, BROWSER_DECODER_FEATURE));
      // Only a 401 answers null (signed out); fetchMe throws every other failure, and the retry screen takes it from
      // there. The brand read above is kept: a retry repeats only this step. applyMe runs after /info is done, since
      // the offline copies' start reads what loadInfo configured.
      const read = await meRead;
      let me: Me | null;
      try {
        if ("err" in read) throw read.err;
        me = read.me;
        if (me) await applyMe(me);
      } catch (err) {
        bootReadFailure(err);
        setUnreachable(true);
        return;
      }
      // The person and the upload limits seed the files page, which uses them while they are fresh. They are set after
      // applyMe: the new session wipes the query cache (clearOnSessionChange), and so would have wiped them before.
      if (me) qc.setQueryData(queryKey("me"), me);
      if (info?.limits) seedLimits(qc, info.limits);
      finish(me);
    })();
  }, []);
  // The retry screen's own reads: one in flight at a time, on the growing wait, and at once on Retry and on the
  // window's online event. The timer and the listener go on success and on unmount, so nothing is sent after either.
  useEffect(() => {
    if (!unreachable) return;
    let live = true;
    let busy = false;
    let step = 0;
    let timer: number | undefined;
    const schedule = () => {
      timer = window.setTimeout(() => {
        void read();
      }, BOOT_RETRY_WAITS_MS[Math.min(step, BOOT_RETRY_WAITS_MS.length - 1)]);
      step += 1;
    };
    const read = async () => {
      if (!live || busy) return;
      busy = true;
      if (timer !== undefined) {
        window.clearTimeout(timer);
        timer = undefined;
      }
      try {
        const me = await loadMe();
        if (!live) return;
        setUnreachable(false);
        finish(me);
      } catch (err) {
        if (!live) return;
        bootReadFailure(err);
        schedule();
      } finally {
        busy = false;
      }
    };
    const retryNow = () => {
      step = 0;
      void read();
    };
    retryRef.current = retryNow;
    window.addEventListener("online", retryNow);
    schedule();
    return () => {
      live = false;
      if (timer !== undefined) window.clearTimeout(timer);
      window.removeEventListener("online", retryNow);
    };
  }, [unreachable]);
  if (unreachable) return <BootRetry onRetry={() => retryRef.current()} />;
  if (!ready) return <Loading />;
  return <>{children}</>;
}

// Directionality follows the language: antd's locale and direction for the current one.
export function Direction({ children }: { children: ReactNode }) {
  const lang = useLang();
  // Never undefined: antd adds its locale provider around the page only when it has a locale, so a locale that
  // arrives later would remount the page and lose what it holds.
  const [locale, setLocale] = useState<Locale>(enUS);
  useEffect(() => {
    let live = true;
    void antdLocaleOf(lang).then((l) => {
      if (live) setLocale(l);
    });
    return () => {
      live = false;
    };
  }, [lang]);
  const dir = directionOf(lang as Lang);
  useEffect(() => {
    document.documentElement.lang = lang;
    document.documentElement.dir = dir;
  }, [lang, dir]);
  return (
    <ConfigProvider locale={locale} direction={dir}>
      {children}
    </ConfigProvider>
  );
}

// The public pages a signed-out visitor may see; the shell and its pages need a session. The auth pages are lazy
// chunks (decision 198): while one is on its way, the boot's loading placeholder is what shows, not a blank page.
function Public({ view }: { view: View }) {
  switch (view) {
    case "login": return <Suspense fallback={<Loading />}><LoginPage /></Suspense>;
    case "verify": return <Suspense fallback={<Loading />}><VerifyPage /></Suspense>;
    case "prove":
      return (
        <Suspense fallback={<PageLoading />}>
          <ProvePage />
        </Suspense>
      );
    case "reset": return <Suspense fallback={<Loading />}><ResetPage /></Suspense>;
    case "confirm-device": return <Suspense fallback={<Loading />}><ConfirmDevicePage /></Suspense>;
    case "email-change": return <Suspense fallback={<Loading />}><EmailChangePage /></Suspense>;
    case "forgot": return <Suspense fallback={<Loading />}><ForgotPage /></Suspense>;
    case "sign-in": return <Suspense fallback={<Loading />}><SignInPage /></Suspense>;
    case "signed-out":
      return (
        <Suspense fallback={<PageLoading />}>
          <SignedOutPage />
        </Suspense>
      );
    case "share-link":
      return (
        <AuthLayout variant="share">
          <Suspense fallback={<PageLoading />}>
            <OpenLinkPage />
          </Suspense>
        </AuthLayout>
      );
    default: return <AuthLayout><NotFoundPage /></AuthLayout>;
  }
}

// ForcedPassword is the change-password page of a person who must change the password. It is drawn at any address, and an
// effect moves the address to the change-password page. The effect runs again whenever the address moves, so another
// navigation (the sign-in page's own redirect, for one) cannot leave the person on a blank page. A <Navigate> would not:
// it redirects once per mount, and a navigation that lands after it leaves nothing drawn.
function ForcedPassword({ path }: { path: string }) {
  const navigate = useNavigate();
  useEffect(() => {
    if (path !== "/change-password") navigate("/change-password", { replace: true });
  }, [path, navigate]);
  return (
    <AuthLayout>
      <Suspense fallback={<PageLoading />}>
        <ChangePasswordPage forced />
      </Suspense>
    </AuthLayout>
  );
}

// Gate decides what the address shows: a public page, the shell with its page, or a redirect.
export function Gate() {
  const loc = useLocation();
  const me = useStore(session);
  const path = loc.pathname;
  const search = loc.search;
  const view = viewFor(path);
  const signedIn = me !== null;

  // The signed-in first screen warms the auth pages on idle (decision 198), so the sign-out to come opens the sign-in
  // form with no wait. A signed-out visitor's pages are started by Boot instead: they are its first screen.
  useEffect(() => {
    if (signedIn) warmImport(warmAuthPages);
  }, [signedIn]);

  // A person who must change the password gets nothing else: the server refuses every route until it is changed, so
  // every other address goes to the change-password page, which is drawn without the shell (its sidebar reads the drive).
  if (signedIn && me.mustChange) {
    return <ForcedPassword path={path} />;
  }
  if (view === "login" && signedIn) {
    // Keyed by the location: a move that lands back on this address remounts the redirect, so its once-per-mount effect runs again instead of leaving the page blank.
    return <Navigate key={loc.key} to={afterSignIn(new URLSearchParams(search).get("next"), me.user)} replace />;
  }
  // A frame session whose session ended (decision 214): the frame draws the session-ended view at every address but the
  // link page, which may redeem a new link. No move leaves the frame: no sign-in page, no outside page, no share hold.
  if (!signedIn && frameSession() && view !== "sign-in") {
    return <Suspense fallback={<Loading />}><FrameEnded /></Suspense>;
  }
  if (view === "notfound" ? !signedIn : PUBLIC_VIEWS.includes(view)) {
    return <Public view={view} />;
  }
  // A share opened while signed out: its files are taken into the page's memory first, then the person signs in and the share
  // page shows them (decision 82).
  if (!signedIn && view === "share") {
    return <ShareHold id={new URLSearchParams(search).get("id") ?? ""} from={path + search} />;
  }
  if (!signedIn) {
    // The installation's outside sign-in page (decision 204): the move leaves the app, so it is made in an effect. With
    // no outside page set, the sign-in page is opened as today.
    const outside = outsideSignIn(path + search);
    if (outside !== null) return <OutsideRedirect url={outside} />;
    return <Navigate key={loc.key} to={signInURL(path + search)} replace />;
  }
  // The root is a person's home, not a page: My files, or the tenants list for an admin. A replace, so Back leaves the root.
  if (path === "/") {
    return <Navigate key={loc.key} to={homeFor(me.user)} replace />;
  }
  // The Installation page is Settings now (decision 143): its old address goes there, with a replace so Back leaves it.
  if (/^\/admin\/installation\/?$/.test(path)) {
    return <Navigate to={"/admin/settings" + search + loc.hash} replace />;
  }
  // The terminal-approval page draws its own layout and needs the signed-in person's session to approve (decision 244).
  // A signed-out visitor was sent to sign-in above, so the page itself never draws without a session.
  if (view === "cli-approve") {
    return (
      <Suspense fallback={<PageLoading />}>
        <CliApprovePage />
      </Suspense>
    );
  }
  if (view === "read") {
    return <Suspense fallback={<PageLoading />}>{me.user.role === "admin" ? <NotFoundPage /> : <ReaderPage />}</Suspense>;
  }
  // The office editor is a page of its own: full window, outside the shell, with its own slim bar (decision 102). The
  // installation admin's refusal is the one the drive pages give (DRIVE_VIEWS).
  if (view === "edit") {
    return <Suspense fallback={<PageLoading />}>{me.user.role === "admin" ? <NotFoundPage /> : path === "/edit/wait" ? <NewDocumentWaitPage /> : <EditRoute />}</Suspense>;
  }
  return (
    <Shell>
      <Suspense fallback={<PageLoading />}>{signedPage(view, path, me.user)}</Suspense>
    </Shell>
  );
}

// manageSection picks the owner page for a section. Each page checks the owner role itself as well.
function manageSection(section: ManageSection): ReactNode {
  switch (section) {
    case "overview": return <ManageOverviewPage />;
    case "people": return <ManagePeoplePage />;
    case "groups": return <ManageGroupsPage />;
    case "spaces": return <ManageSpacesPage />;
    case "storage": return <ManageStoragePage />;
    case "labels": return <ManageLabelsPage />;
    case "links": return <ManageLinksPage />;
    case "embedding": return <ManageEmbeddingPage />;
    case "audit": return <ManageAuditPage />;
  }
}

// adminSection picks the administration page. Each page checks the installation admin role itself as well.
function adminSection(target: Extract<Target, { area: "admin" }>): ReactNode {
  switch (target.section) {
    case "tenants": return <AdminTenantsPage />;
    case "tenant": return <AdminTenantPage account={target.account ?? ""} />;
    case "admins": return <AdminAdminsPage />;
    case "settings": return <AdminSettingsPage />;
  }
}

// signedPage is the page inside the shell. The pages not built yet show their placeholder, and an
// address the person may not open is the not-found page.
function signedPage(view: View, path: string, user: User): ReactNode {
  const target = targetOf(path);
  // An installation admin has no drive: the server refuses it every read of a file (internal/api/access.go), so the
  // drive pages are not its pages. The change-password page is open to every signed-in person.
  if (user.role === "admin" && DRIVE_VIEWS.includes(view)) return <NotFoundPage />;
  switch (view) {
    case "change-password": return <ChangePasswordPage />;
    case "files": return <FilesPage />;
    case "node": return <NodeLinkPage />;
    case "external": return <ExternalItemPage />;
    case "edit": return <EditRoute />;
    case "new": return <NewGalleryPage />;
    case "trash": return <TrashPage />;
    case "shared": return <SharedPage />;
    case "requests": return <RequestsPage />;
    case "notfound": return <NotFoundPage />;
    case "starred": return <StarredPage />;
    case "media": return <MediaPage />;
    case "recent": return <RecentPage />;
    case "kept": return <KeptPage />;
    case "storage": return <StoragePage />;
    case "search": return <SearchPage />;
    case "notifications": return <NotificationsPage />;
    case "imports": return <ImportList />;
    case "import": return <ImportProgress imp={path.slice("/imports/".length)} />;
    case "share": return <SharePage />;
    case "devices": return <DevicesPage />;
    case "command-line": return <CommandLinePage />;
    case "app-passwords": return <AppPasswordsPage />;
    case "manage":
      if (target === null || target.area !== "manage" || !mayOpen(target, user)) return <NotFoundPage />;
      return manageSection(target.section);
    case "admin":
      if (target === null || target.area !== "admin" || !mayOpen(target, user)) return <NotFoundPage />;
      return adminSection(target);
    default:
      return <NotFoundPage />;
  }
}
