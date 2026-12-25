// SPDX-License-Identifier: AGPL-3.0-or-later

import { lazy, Suspense, useEffect, useId, useRef, useState, type ChangeEvent, type CSSProperties, type ReactNode } from "react";
import { followTarget, keepInView } from "./menuScroll";
import { Alert as AntdAlert, App, Button, Checkbox, ConfigProvider, Drawer, Dropdown, Grid, Layout, Menu, Skeleton, theme as antdTheme } from "antd";
import type { MenuProps } from "antd";
import { Clock, Cloud, FolderOpen, Frame, HardDriveDownload, Inbox, MonitorPlay, Share2, Star, Tags, Trash2, Settings, Building2, Users, Menu as MenuIcon, ChevronsLeft, ChevronsRight, UserRound, Ellipsis } from "lucide-react";
import IconButton from "./IconButton";
import { accountLabel, initialOf } from "../lib/avatar";
import { useLocation, useNavigate } from "react-router-dom";
import { useT, useLang, directionOf, translatePlural } from "../lib/i18n";
import { splitParts } from "../lib/signin";
import { trailingLabel, useMenuHeaderInks } from "./menuHeader";
import { useStore } from "../lib/store";
import { flash, isAdmin, isOwner, session, sessionChanged, sessionKey } from "../lib/session";
import { failureText } from "../lib/manage/failure";
import { folders, hiddenFolders, loadFolders, loadHiddenFolders } from "../lib/files/folders";
import { setHidden } from "../lib/sharing/api";
import { pendingRequests, refreshPendingRequests } from "../lib/sharing/requestCount";
import type { FolderAccess } from "../lib/files/types";
import { signOut } from "../lib/auth";
import { goSignedOut } from "../lib/outsideSignIn";
import { canInstall, iosDialogOpen, isIOS, isStandalone, promptInstall } from "../lib/pwa/install";
import { endImpersonation } from "../lib/impersonation";
import { enabled as offlineOn, supported as offlineSupported } from "../lib/offline/lifecycle";

import { readPref, writePref } from "../lib/prefs";
import { readTree, writeTree, type TreeState } from "../lib/files/treeState";
import { clampSide, clearSideWidth, readSideWidth, sideMax, writeSideWidth } from "../lib/sideWidth";
import SideResize from "./SideResize";
import { filesURL } from "../lib/files/route";
import { treePlace } from "../lib/files/treePlace";
import { fromFileList, type DroppedFile, type UploadWhere } from "../lib/files/ops";
import { documentKinds, newPlace, newPlaceFailure, newPlaceFor, placeForRoute, queueInto } from "../lib/files/newPlace";
import { useNewDocument } from "../lib/files/documents";
import { officeEdit } from "../lib/files/editor";
import { uploads } from "../lib/files/uploads";
import { closeImport, importRequest, openImport } from "../lib/imports/dialog";
import { importTargetOf } from "../lib/imports/entry";
import { useImportEntry } from "../lib/imports/useImportEntry";
import { myStorage, refreshMyStorage } from "../lib/storage/api";
import { useSidebar } from "../theme/theme";
import { currentMark } from "../theme/currentMark";
import { sidebarRow } from "../theme/sidebarRow";
import { useCoarsePointer } from "../lib/pointer";
import { readGlobalKey } from "../lib/shortcuts";
import { chordBlocked } from "../lib/files/newShortcut";
import { isMacPlatform, shortcutHint, shortcutKeys } from "../lib/files/shortcutHint";
import Alert from "./Alert";
import LangSwitcher from "./LangSwitcher";
import Sentence from "./Sentence";
import ShellSearch, { SEARCH_PATH } from "./search/ShellSearch";
import ThemeMenu from "./ThemeMenu";
import UploadTrayHost from "./UploadTrayHost";
import MediaHost from "./files/MediaHost";
import BellBoundary from "./notifications/BellBoundary";
import SidebarNew from "./files/SidebarNew";
import SidebarBrand from "./SidebarBrand";
import SidebarStorage, { StorageRail } from "./storage/SidebarStorage";

// The new folder dialog is a lazy chunk: the sidebar's New opens it, and the first screen does not carry it (decision 66).
const NewFolderDialog = lazy(() => import("./files/NewFolderDialog"));
// The Import dialog is a lazy chunk too: it is mounted only while an import is being chosen (decision 92, im2).
const ImportDialog = lazy(() => import("./imports/ImportDialog"));
// The space settings dialog is loaded when a team space's settings are opened.
const SpaceSettings = lazy(() => import("./share/SpaceSettings"));
// The bell is a chunk of its own: the first screen does not carry it (decision 55 measures the first-load budget).
const NotificationsBell = lazy(() => import("./notifications/Bell"));
const IosInstallDialog = lazy(() => import("./pwa/IosInstallDialog"));
// The phone's install card (decision 179) is a chunk of its own, mounted only on a finger: a mouse never loads it.
const InstallPrompt = lazy(() => import("./InstallPrompt"));
// The folder tree is a lazy chunk: the sidebar loads it when a person who has a drive is signed in.
const FolderTree = lazy(() => import("./files/FolderTree"));
// The keyboard shortcuts list is a lazy chunk: it is loaded when the list is first opened (ks1, decision 174).
const ShortcutsDialog = lazy(() => import("./ShortcutsDialog"));

// The platform the key hints are drawn for: Apple's systems show the command sign (as the files page's menus do).
const MAC_KEYS = typeof navigator !== "undefined" && isMacPlatform(navigator);

// Below this width (the antd `lg` breakpoint, 992px) the sidebar is a drawer.
const SIDE_WIDTH = 264;
const RAIL_WIDTH = 88;
// The sider's and the drawer's inline padding, and the drawer's width (decision 193): the space S above and below the brand is this
// padding plus the rows' inline margin, and the brand's reserved height is read at the sider's or the drawer's own width.
const SIDE_PAD = 12;
const DRAWER_WIDTH = 280;
// The choice of the rail: "1" when the person folded the sidebar, "0" when it is open.
const PREF_NAV_RAIL = "selfcloud.navRail";

interface NavItem {
  key: string;
  label: ReactNode;
  icon: ReactNode;
  // drop holds the attributes that make the entry a drop target for the files' drag gesture (decision 104), such as the Trash's.
  drop?: Record<string, string>;
}

const icon = (C: typeof FolderOpen) => <C size={18} strokeWidth={1.75} aria-hidden="true" />;

// The sidebar's entries for the caller. An installation admin has no drive, so it sees the
// administration pages only; an owner also sees the owner's pages.
interface NavSection {
  section?: string;
  items: NavItem[];
}

// My files is the folder tree's first row, so it is an entry here only when the sidebar is folded to its icons (no tree).
// The Storage entry is not a menu row (decision 181): it is the block pinned at the bottom of the sidebar, drawn by renderSidebar.
function navFor(admin: boolean, owner: boolean, t: (k: string) => string, pending: number | null, waiting: (n: number) => string, filesEntry: boolean, offline: boolean): NavSection[] {
  if (admin) {
    return [
      {
        items: [
          { key: "/admin/tenants", label: t("nav.tenants"), icon: icon(Building2) },
          { key: "/admin/admins", label: t("nav.admins"), icon: icon(UserRound) },
          { key: "/admin/settings", label: t("nav.settings"), icon: icon(Settings) },
        ],
      },
    ];
  }
  const main: NavItem[] = [
    ...(filesEntry ? [{ key: "/files", label: t("nav.files"), icon: icon(FolderOpen) }] : []),
    { key: "/starred", label: t("nav.starred"), icon: icon(Star) },
    // Media is the page of the running session (decision 186), right after Starred for everyone who has Starred.
    { key: "/media", label: t("nav.media"), icon: icon(MonitorPlay) },
    { key: "/recent", label: t("nav.recent"), icon: icon(Clock) },
    // The Offline place (off3b) lists the files kept on this device. It is an entry only while the installation has
    // offline on and this browser can keep a file.
    ...(offline ? [{ key: "/kept", label: t("nav.offline"), icon: icon(HardDriveDownload) }] : []),
    { key: "/shared", label: t("nav.shared"), icon: icon(Share2) },
    // The Trash takes a drop from the files: an item dragged onto it is deleted (decision 104). Its name is the drop's ghost text.
    { key: "/trash", label: t("nav.trash"), icon: icon(Trash2), drop: { "data-drop-trash": "", "data-drop-name": t("nav.trash") } },
  ];
  // The access requests entry shows to an owner, and to anyone who has a request waiting to be decided, with its count.
  if (owner || (pending ?? 0) > 0) {
    const label =
      (pending ?? 0) > 0 ? (
        <>
          {t("nav.requests")}
          <span style={{ marginInlineStart: 8, fontSize: 12, opacity: 0.8 }}>{waiting(pending ?? 0)}</span>
        </>
      ) : (
        t("nav.requests")
      );
    main.push({ key: "/requests", label, icon: icon(Inbox) });
  }
  const sections: NavSection[] = [{ items: main }];
  if (owner) {
    sections.push({
      section: t("nav.manage"),
      items: [
        { key: "/manage", label: t("nav.overview"), icon: icon(Users) },
        { key: "/manage/people", label: t("nav.people"), icon: icon(Users) },
        { key: "/manage/groups", label: t("nav.groups"), icon: icon(Users) },
        { key: "/manage/spaces", label: t("nav.spaces"), icon: icon(FolderOpen) },
        // Storage is the Cloud everywhere (decision 193): the sidebar row, the folded rail and this Manage entry.
        { key: "/manage/storage", label: t("nav.manageStorage"), icon: icon(Cloud) },
        { key: "/manage/labels", label: t("nav.manageLabels"), icon: icon(Tags) },
        { key: "/manage/links", label: t("nav.links"), icon: icon(Share2) },
        { key: "/manage/embedding", label: t("nav.manageEmbedding"), icon: icon(Frame) },
        { key: "/manage/audit", label: t("nav.audit"), icon: icon(Settings) },
      ],
    });
  }
  return sections;
}

// menuLeaves turns nav entries into antd menu items; the icon is passed through with the label.
function menuLeaves(items: NavItem[]): NonNullable<MenuProps["items"]> {
  return items.map((it) => ({ key: it.key, label: it.label, icon: it.icon, ...it.drop }));
}

// Shell is the signed-in frame: the top bar with the account menu, and the sidebar. The sidebar
// is one tree shared by the desktop sider and the drawer below the lg breakpoint.
export default function Shell({ children }: { children: ReactNode }) {
  const { t } = useT();
  const { token } = antdTheme.useToken();
  const sidebar = useSidebar();
  const screens = Grid.useBreakpoint();
  const isMobile = !screens.lg;
  // On a finger the account button is a 44 pixel target; with a mouse it keeps the button's usual size.
  const coarse = useCoarsePointer();
  // The sidebar's row metrics (decision 81), read once for the sidebar's menu and its icon column.
  const row = sidebarRow(token, coarse);
  const lang = useLang();
  const offlineOnStore = useStore(offlineOn);
  const rtl = directionOf(lang) === "rtl";
  const me = useStore(session);
  const note = useStore(flash);
  const location = useLocation();
  const navigate = useNavigate();
  const [navOpen, setNavOpen] = useState(false);
  const [collapsed, setCollapsed] = useState(() => readPref(PREF_NAV_RAIL) === "1");

  const admin = isAdmin(me?.user);
  const owner = isOwner(me?.user);
  // While an installation admin is signed in as this person, the banner shows across every page, and the sign-out is not
  // offered: the server refuses it, and the banner's button goes back to the admin's session instead.
  const impersonating = !!me?.impersonation;
  const folderList = useStore(folders);
  const hiddenList = useStore(hiddenFolders);
  // The team spaces are listed under My files, from the folders the caller reaches. The hidden ones are listed
  // only when the caller asks to see them. An admin has no drive, so it reads neither list.
  const teams = admin ? [] : folderList.filter((f) => f.kind === "team");
  const hiddenTeams = admin ? [] : hiddenList.filter((f) => f.kind === "team");
  const personal = admin ? null : (folderList.find((f) => f.kind === "personal") ?? null);
  const [showHidden, setShowHidden] = useState(false);
  // openTeam is the team whose options are open (by a click, or the tree's menu key).
  const [openTeam, setOpenTeam] = useState<string | null>(null);
  // The folder tree's spaces are My files, then the teams, and the hidden teams while the person shows them.
  const treeSpaces = [...(personal ? [personal] : []), ...teams, ...(showHidden ? hiddenTeams : [])];
  // The tree's open folders are the person's own, kept under their id: another person on the browser has theirs.
  const userID = me?.user.id ?? "";
  const [treeBox, setTreeBox] = useState(() => ({ uid: userID, state: readTree(userID) }));
  const treeState: TreeState = treeBox.uid === userID ? treeBox.state : readTree(userID);
  // The desktop sidebar's width (sr1): the person's own, kept in this browser, shown clamped to the window of the moment.
  const siderRef = useRef<HTMLDivElement>(null);
  const [sideBox, setSideBox] = useState(() => ({ uid: userID, w: readSideWidth(userID) }));
  const storedSide = sideBox.uid === userID ? sideBox.w : readSideWidth(userID);
  const [windowWidth, setWindowWidth] = useState(() => window.innerWidth);
  useEffect(() => {
    const resized = () => setWindowWidth(window.innerWidth);
    window.addEventListener("resize", resized);
    return () => window.removeEventListener("resize", resized);
  }, []);
  const sideWidth = clampSide(storedSide ?? SIDE_WIDTH, windowWidth);
  const commitSide = (px: number) => {
    if (userID) writeSideWidth(userID, px);
    setSideBox({ uid: userID, w: px });
  };
  const resetSide = () => {
    if (userID) clearSideWidth(userID);
    setSideBox({ uid: userID, w: null });
    siderRef.current?.style.setProperty("--sc-side-w", `${SIDE_WIDTH}px`);
  };
  const changeTree = (next: TreeState) => {
    setTreeBox({ uid: userID, state: next });
    writeTree(userID, next);
  };
  // The Import entry (decision 92): its target is the address shown now, never a stored place (useImportEntry).
  const importEntry = useImportEntry(location.pathname, folderList);
  const importNow = useStore(importRequest);
  // The place the browser shows (written by the files page). It is marked only on the files pages.
  const place = useStore(treePlace);
  const onFiles = location.pathname.startsWith("/files");
  // The Storage page is the current place for the storage card and the folded rail's icon link (decision 181).
  const onStorage = location.pathname === "/storage" || location.pathname.startsWith("/storage/");
  // The sidebar's New acts on the folder shown on a files page, and on My files everywhere else (decision 66). The pickers and the
  // new-folder dialog belong here, not to the sidebar, so a click opens the picker in the same gesture.
  const shownPlace = useStore(newPlace);
  const placeFailure = useStore(newPlaceFailure);
  // The blank documents of the sidebar's New: only while office editing is on, and in a folder (decision 91).
  const editorOn = useStore(officeEdit);
  const makeDocument = useNewDocument();
  const storage = useStore(myStorage);
  const { message } = App.useApp();
  const filesInput = useRef<HTMLInputElement | null>(null);
  const foldersInput = useRef<HTMLInputElement | null>(null);
  const pickWhere = useRef<UploadWhere | null>(null);
  const [folderWhere, setFolderWhere] = useState<UploadWhere | null>(null);
  // The place the sidebar's New acts on: on a files page, only the place the page shows (placeForRoute); null
  // leaves the button disabled, so an upload or a New folder never goes to a place that is not on screen.
  const newWhere = admin ? null : newPlaceFor(onFiles, placeForRoute(shownPlace, location.pathname), personal?.id ?? null);
  const [settingsFor, setSettingsFor] = useState<FolderAccess | null>(null);
  // The iPhone instructions are open for the person who opened them: a change of person closes them (iosDialogOpen).
  const [iosFor, setIosFor] = useState<string | null>(null);
  // The keyboard shortcuts list (ks1, decision 174): opened by its keys or by the account menu, closed by Escape or its close.
  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  const who = me?.user.id ?? null;
  const iosOpen = iosDialogOpen(iosFor, who);
  // The install entries (decision 65): the browser's offer where it made one, and the iPhone instructions where Safari has no offer.
  const offerInstall = useStore(canInstall) && !impersonating && !isStandalone();
  const offerIosInstall = !impersonating && isIOS() && !isStandalone();
  // shellError is the text, by code, of a failed read of the spaces or a refused hide. The server's text is never shown.
  const [shellError, setShellError] = useState<string | null>(null);
  // A change of person closes the settings, clears the hidden toggle and the error: none of them belongs to the next person.
  const sessionID = sessionKey(me);
  useEffect(() => {
    setShowHidden(false);
    setSettingsFor(null);
    setShellError(null);
  }, [sessionID]);
  // A dialog belongs to the address it was opened at. A change of address (Back, a link) closes the sidebar's dialogs, as the files
  // page's own dialogs close (decision 77, item fu3b). Their menus do not navigate, so opening one does not close it.
  useEffect(() => {
    setFolderWhere(null);
    setSettingsFor(null);
    setIosFor(null);
    setShortcutsOpen(false);
  }, [location.pathname]);
  // The shell's global keys (ks1, decision 174): "/" focuses the search box, "?" shows the keyboard shortcuts list, and
  // Ctrl+/ (Command+/ on a Mac) toggles it. The reader is pure (lib/shortcuts.ts); the block is the New chord's own
  // (chordBlocked: a text field or an open overlay). The list itself is an overlay, so the reader is told it is open: the
  // toggle still closes it. A key another handler has already answered is left alone.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented) return;
      const accel = e.ctrlKey || e.metaKey;
      // Only the keys the reader answers are worth the overlay read.
      if (e.key !== "/" && e.key !== "?" && !(accel && (e.key === "/" || e.code === "Slash"))) return;
      const action = readGlobalKey(e, chordBlocked(e.target), { search: !admin, shortcutsOpen });
      if (!action) return;
      e.preventDefault();
      if (action === "shortcuts") {
        setShortcutsOpen(true);
        return;
      }
      if (action === "shortcutsToggle") {
        setShortcutsOpen((open) => !open);
        return;
      }
      // The search box: the top bar's on a wide window, the search page's own on a phone. Elsewhere the search page opens
      // and takes the focus itself (its focusSearch state, as the phone's search button does). An antd select's own search
      // input is not a search box.
      const box =
        document.querySelector<HTMLInputElement>('header input[type="search"]') ??
        document.querySelector<HTMLInputElement>('#main input[type="search"]:not(.ant-select-selection-search-input)');
      if (box) box.focus();
      else navigate(SEARCH_PATH, { state: { focusSearch: true } });
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [admin, shortcutsOpen, navigate]);
  // The width the middle's scrollbar takes from the rows inside it, at most the sider's end padding: the region reaches into that
  // padding by this much, so the rows keep the end edge of the brand above and the storage block below. Overlay scrollbars and touch
  // measure zero and change nothing.
  const [scrollInset, setScrollInset] = useState(0);
  // The sidebar's middle (the folder tree and the menu) scrolls inside the sider. When the address moves to a place below the
  // fold, its row is brought into view inside that scroll area alone, so the page does not move.
  // The last time the person scrolled the sidebar's area (a wheel, a touch or a key in it), in milliseconds.
  const scrolledAt = useRef(0);
  useEffect(() => {
    const follow = () => {
      // A person who scrolled the area within the last second keeps their position: a mark that moves then is not followed (decision 88).
      if (Date.now() - scrolledAt.current < 1000) return;
      const region = document.querySelector<HTMLElement>(".shell-scroll");
      const item = region ? followTarget(region) : null;
      if (region && item) keepInView(region, item);
    };
    follow();
    // The area is the sider's, or on a phone the drawer's, which exists only once the drawer has been opened: the effect runs again when it opens.
    const region = document.querySelector<HTMLElement>(".shell-scroll");
    if (!region) return;
    // The scrollbar's width is the region's border box less its content box (the region has no border). It is measured once here and
    // again on each resize below: a scrollbar that appears or goes changes the content box. The margin moves the border box and the
    // content box by the same amount, so the width holds and the state changes only when the scrollbar does.
    const measure = () => {
      const inset = Math.min(region.offsetWidth - region.clientWidth, SIDE_PAD);
      setScrollInset((was) => (was === inset ? was : inset));
    };
    measure();
    const observers: { disconnect: () => void }[] = [];
    const scrolled = () => {
      scrolledAt.current = Date.now();
    };
    const pointer = ["wheel", "touchstart", "keydown"] as const;
    for (const type of pointer) region.addEventListener(type, scrolled, { passive: true });
    // The region's height is settled by the sider's flex column after the first paint, so the scroll follows each resize of the box,
    // and the scrollbar's width is measured again on the same resize.
    if (typeof ResizeObserver !== "undefined") {
      const resize = new ResizeObserver(() => {
        measure();
        follow();
      });
      resize.observe(region);
      observers.push(resize);
    }
    // The tree opens the way to the place after the first paint (decision 88), so the place's row can come into being below the fold after
    // this effect ran. The mark moving is what the follow waits for: only a change of aria-current scrolls the box again.
    if (typeof MutationObserver !== "undefined") {
      const mark = new MutationObserver(() => follow());
      mark.observe(region, { subtree: true, attributes: true, attributeFilter: ["aria-current"] });
      observers.push(mark);
    }
    return () => {
      for (const type of pointer) region.removeEventListener(type, scrolled);
      observers.forEach((o) => o.disconnect());
    };
  }, [location.pathname, collapsed, isMobile, navOpen]);
  useEffect(() => {
    if (admin) return;
    const stale = sessionChanged();
    loadFolders().catch((err: unknown) => {
      if (!stale()) setShellError(failureText(err, lang));
    });
  }, [admin]);
  // The count of requests waiting for the caller is read for each person, so the entry shows the right count. An
  // installation admin has no requests of its own, and the server refuses the read: it is not sent (as Svelte). It is read
  // again when the person comes to My files, where Home read it until decision 53 made My files the landing page.
  // The read is spaced 30 s per session (also across loads and tabs), so moving in and out of the files area sends at most one in that time.
  const atFiles = location.pathname.startsWith("/files");
  useEffect(() => {
    if (me && !admin) void refreshPendingRequests();
  }, [sessionID, atFiles]);
  const pending = useStore(pendingRequests);
  // The storage meter of the sidebar is read at sign-in, and again when an upload batch ends (the queue empties). The other
  // changes that move bytes read it where they read the tree: a delete, a move to the trash and an upload (FilesPage's reload),
  // and a restore or an empty trash (TrashPage). There is no poll.
  useEffect(() => {
    if (me && !admin) void refreshMyStorage().catch(() => undefined);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionID]);
  useEffect(() => {
    if (admin) return;
    let busy = false;
    return uploads.subscribe((list) => {
      const now = list.some((u) => ["queued", "uploading", "paused", "waiting", "conflict", "awaiting_name"].includes(u.status));
      if (busy && !now) void refreshMyStorage().catch(() => undefined);
      busy = now;
    });
  }, [admin, sessionID]);
  // pick opens the picker for a New action. It is called straight from the menu's click, so the browser allows the picker: nothing
  // on this path waits for a render, a read or a navigation. The picked files go to the place the picker was opened for.
  const pick = (kind: "files" | "folders", where: UploadWhere) => {
    pickWhere.current = where;
    (kind === "files" ? filesInput : foldersInput).current?.click();
  };
  const onPicked = (e: ChangeEvent<HTMLInputElement>) => {
    const input = e.currentTarget;
    const files: DroppedFile[] = input.files ? fromFileList(input.files) : [];
    input.value = "";
    const where = pickWhere.current;
    pickWhere.current = null;
    if (where && files.length > 0 && queueInto(where, files) > 0) void message.warning(t("files.upload.noPath"));
  };
  // The menu's entries and its current one. My files is the tree's first row, so it is a menu entry only when the sidebar is
  // folded to icons; then it is current on the files pages where the place is the person's own space. The Storage entry is not
  // here (decision 181): it is the block pinned at the bottom, drawn by renderSidebar.
  const menuFor = (filesEntry: boolean) => {
    const offline = offlineOnStore && offlineSupported();
    const sections = navFor(admin, owner, t, pending, (n) => translatePlural(lang, "nav.requests.count", n), filesEntry, offline);
    const items: MenuProps["items"] = sections.flatMap((s, i) =>
      s.section
        ? [{ type: "group" as const, key: `group-${i}`, label: s.section, children: menuLeaves(s.items) }]
        : menuLeaves(s.items),
    );
    const current = sections
      .flatMap((s) => s.items)
      .filter((it) => it.key !== "/files" && (location.pathname === it.key || location.pathname.startsWith(it.key + "/")))
      .sort((a, c) => c.key.length - a.key.length)
      .slice(0, 1)
      .map((it) => it.key);
    const ownSpace = !!personal && onFiles && place?.folder === personal.id;
    return { items, selected: filesEntry && ownSpace ? ["/files", ...current] : current };
  };

  const toggleRail = () => {
    setCollapsed((c) => {
      writePref(PREF_NAV_RAIL, c ? "0" : "1");
      return !c;
    });
  };

  // toggleHidden shows or hides the hidden team spaces. Turning them on reads the hidden list.
  const toggleHidden = async (on: boolean) => {
    const stale = sessionChanged();
    setShowHidden(on);
    if (on) {
      await loadHiddenFolders().catch((err: unknown) => {
        if (!stale()) setShellError(failureText(err, lang));
      });
    }
  };

  // hideSpace hides a team space from the caller's own list, or shows it again. Access does not change. A refused
  // change leaves the lists as they are; both are read again either way, so they show the truth. A failed read
  // keeps the list it had. The hidden list is read even while the hidden spaces are not shown: the drive lists name a
  // location from it, and none mounts again to read it.
  // A failure is shown by its code, and a late answer after a change of person is dropped (sessionChanged is taken first).
  const hideSpace = async (team: FolderAccess, hidden: boolean) => {
    const stale = sessionChanged();
    const failed = (err: unknown) => {
      if (!stale()) setShellError(failureText(err, lang));
    };
    setShellError(null);
    await setHidden(team.id, hidden).catch(failed);
    await Promise.all([loadFolders().catch(failed), loadHiddenFolders().catch(failed)]);
  };

  const go = (key: string) => {
    setNavOpen(false);
    navigate(key);
  };

  async function logout() {
    try {
      await signOut();
    } finally {
      // The signed-out URL, the signed-out page, or today's sign-in page (decision 204).
      goSignedOut();
    }
  }

  // A team's row in the tree: a tag when it is hidden, and its options menu. The menu offers Hide or Show to anyone, and Space
  // settings to a manager of the space.
  const teamLabel = (team: FolderAccess) =>
    team.hidden ? <span style={{ marginInlineStart: 8, fontSize: 12, opacity: 0.8, flex: "none" }}>{t("nav.hiddenTag")}</span> : null;
  const teamEnd = (team: FolderAccess) => {
    // My files has no options: Hide and the settings are a team's.
    if (team.kind !== "team") return null;
    const items: MenuProps["items"] = [
      { key: "hide", label: team.hidden ? t("nav.show") : t("nav.hide") },
      ...(team.role === "manager" ? [{ key: "settings", label: t("nav.spaceSettings") }] : []),
    ];
    // The options open by a click on the button, and from the tree by its menu key (Shift+F10). The button is not a tab stop:
    // the tree is one, and its menu key reaches the options.
    return (
      <Dropdown
        trigger={["click"]}
        open={openTeam === team.id}
        onOpenChange={(open) => setOpenTeam(open ? team.id : null)}
        menu={{
          items,
          onClick: ({ key }) => {
            setOpenTeam(null);
            if (key === "hide") void hideSpace(team, !team.hidden);
            if (key === "settings") setSettingsFor(team);
          },
        }}
      >
        <IconButton
          tabIndex={-1}
          label={t("nav.spaceOptions", { name: team.name })}
          icon={<Ellipsis size={16} aria-hidden="true" focusable="false" />}
          // The button takes its row's ink: the sidebar's text, or the mark colour of the current row (decision 69).
          style={{ flex: "none", color: "inherit" }}
        />
      </Dropdown>
    );
  };

  // The sidebar in its two forms: the tree of My files and the teams (not when folded to icons, and not for an admin, who has
  // no drive), then the menu. Each part that scrolls is in one region; the storage block is pinned below it (decision 181). width is
  // the sider's or the drawer's own width, so the brand reserves its picture's height at the right content width (decision 193).
  const renderSidebar = (collapsedNow: boolean, width: number) => {
    const { items, selected } = menuFor(collapsedNow);
    const newShown = (onFiles || newWhere !== null) && !admin;
    const tree = !admin && !collapsedNow;
    // S, the space above and below the brand (decision 193): the sider's inline padding plus the rows' inline margin.
    const edge = SIDE_PAD + row.inline;
    return (
      <div
        className="shell-sider-body"
        style={{
          color: sidebar.text,
          "--sc-side-text": sidebar.text,
          "--sc-side-active": sidebar.active,
          "--sc-side-on-active": sidebar.onActive,
          // The mark colours from currentMark (decision 69): the storage block's focus ring (--sc-side-mark) and the group tint's
          // row text (--sc-side-ink), plus the menu's own hover tint. The current place itself is filled inline (decision 239).
          "--sc-side-mark": currentMark(sidebar).bar,
          "--sc-side-ink": currentMark(sidebar).ink,
          "--sc-side-hover": sidebar.hover,
          // The sidebar's own fill, for the tree's end controls, which cover the name under them with the row's look (sr1b).
          "--sc-side-bg": sidebar.bg,
          // The icon column of every row (New, the tree, the menu, the storage block) from the row's own start edge: the row's icon
          // indent, 24 px, or 44 px on a finger (decisions 66, 81 and 193). The rows' inline margin is outside it.
          "--sc-icon-col": `${row.indent}px`,
        } as CSSProperties}
      >
        {/* The brand's block carries the gap New leaves under it, so New is one edge below the brand (decisions 109 and 193). */}
        <SidebarBrand collapsed={collapsedNow} coarse={coarse} text={sidebar.text} background={sidebar.bg} inline={row.inline} edge={edge} width={width} />
        {newShown && <SidebarNew place={newWhere} failure={placeFailure} collapsed={collapsedNow} coarse={coarse} sidebar={sidebar} inline={row.inline} onPick={pick} onFolder={(where) => setFolderWhere(where)}
          documents={onFiles ? documentKinds(placeForRoute(shownPlace, location.pathname), editorOn, impersonating) : []} onDocument={makeDocument}
          importable={importEntry.visible}
          onImport={() => {
            // The target is read from the address at this click (decision 92).
            const target = importTargetOf(location.pathname, personal?.id ?? null);
            if (target) openImport(target);
          }} />}
        <div className="shell-scroll" style={{ marginInlineEnd: -scrollInset }}>
          {shellError && !collapsedNow && <AntdAlert type="error" showIcon role="alert" message={shellError} style={{ margin: "8px 0" }} />}
          {tree && (
            <div style={{ marginBlockEnd: 8 }}>
              <Suspense fallback={<Skeleton active title={false} paragraph={{ rows: 2 }} />}>
                <FolderTree
                  key={userID}
                  spaces={treeSpaces}
                  folder={place?.folder ?? ""}
                  chain={place?.chain ?? []}
                  top={place?.top}
                  marking={onFiles && place !== null}
                  state={treeState}
                  onChange={changeTree}
                  onOpen={(folder, dir) => {
                    setNavOpen(false);
                    navigate(filesURL(folder, dir));
                  }}
                  coarse={coarse}
                  colours={sidebar}
                  spaceLabel={teamLabel}
                  spaceEnd={teamEnd}
                  onMenu={(s) => {
                    if (s.kind === "team") setOpenTeam(s.id);
                  }}
                  onGone={() => {
                    // A space whose read says it is not there any more: the spaces are read again, and it leaves the tree.
                    const stale = sessionChanged();
                    loadFolders().catch((err: unknown) => {
                      if (!stale()) setShellError(failureText(err, lang));
                    });
                  }}
                />
              </Suspense>
              {(teams.length > 0 || showHidden) && (
                <Checkbox className="side-check" checked={showHidden} onChange={(e) => void toggleHidden(e.target.checked)} style={{ color: sidebar.text, margin: "4px 0 0 8px" }}>
                  {t("nav.showHidden")}
                </Checkbox>
              )}
            </div>
          )}
          {/* The menu's items take the sidebar's row metrics (decision 81), the same values the folder tree's rows read. */}
          <ConfigProvider
            theme={{
              components: {
                Menu: {
                  itemHeight: row.height,
                  itemMarginInline: row.inline,
                  itemBorderRadius: row.radius,
                },
              },
            }}
          >
            <Menu
              theme="dark"
              mode="inline"
              inlineIndent={row.indent}
              inlineCollapsed={collapsedNow}
              selectedKeys={selected}
              items={items}
              onClick={({ key }) => go(key)}
              className="shell-menu"
              style={{ border: "none", background: "transparent" }}
            />
          </ConfigProvider>
        </div>
        {/* The storage block is pinned below the scroll region (decision 181): the menu and the tree scroll, the block stays. Folded
            to the rail it is one icon link. An installation admin has no storage of its own, so it has neither. */}
        {!admin &&
          (collapsedNow ? (
            <StorageRail my={storage} sidebar={sidebar} selected={onStorage} onNavigate={() => setNavOpen(false)} />
          ) : (
            <SidebarStorage my={storage} sidebar={sidebar} inline={row.inline} selected={onStorage} onNavigate={() => setNavOpen(false)} />
          ))}
      </div>
    );
  };

  // The account's "Signed in as" is the title of the menu's group of items (decision 95), not an item: its label is the template's own
  // words, and its email is in a bdi, cut with an ellipsis (with the full address as its title) when long. The menu is named by both.
  // The inks are set here, from menuHeaderInks, because antd paints a group title in its description colour.
  const accountLabelId = useId();
  const accountEmailId = useId();
  const inks = useMenuHeaderInks();
  const email = me?.user.email ?? "";
  const signedInLabel = trailingLabel(splitParts(t("user.signedInAs"), { name: email }));
  const accountHeader = (
    <span style={{ display: "block", boxSizing: "border-box", minInlineSize: 180, maxInlineSize: 280 }}>
      <span id={accountLabelId} style={{ display: "block", color: inks.label, fontSize: token.fontSizeSM }}>
        {signedInLabel}
      </span>
      <span
        id={accountEmailId}
        className="account-menu-who"
        // The address is left to right in a right-to-left page, and the box that is cut must say so: its overflow runs to the end
        // side of the address. Without it, Hebrew cuts the start.
        dir="ltr"
        title={email}
        // The box is as wide as its address, up to the header's width, so a short address sits at the header's start edge in both
        // directions. A long one fills the header and is cut at its end.
        style={{ display: "block", width: "fit-content", maxInlineSize: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", color: inks.email, fontSize: 14 }}
      >
        <bdi>{email}</bdi>
      </span>
    </span>
  );
  // The keyboard shortcuts list's entry (ks1, decision 174), with its key at the right as the files page's menus draw theirs.
  // A finger has no keyboard to speak of, so the entry is not shown there.
  // A menu item is a finger's size on a coarse pointer (mob3): 44 px tall, its padding taken out of the height.
  const touchItem = coarse ? { height: 44, paddingBlock: 0, lineHeight: "44px" } : undefined;
  const shortcutsEntry = {
    key: "shortcuts",
    label: t("shell.shortcuts"),
    extra: <span aria-hidden="true" className="menu-hint" data-hint={shortcutHint("shortcuts", MAC_KEYS)} />,
    "aria-keyshortcuts": shortcutKeys("shortcuts", MAC_KEYS),
    style: touchItem,
  };
  const accountEntries: NonNullable<MenuProps["items"]> = [
    { key: "password", label: t("user.changePassword"), style: touchItem },
    // The caller's own imports (decision 92). Not for an admin, who has no drive, nor while impersonating.
    ...(!admin && !impersonating ? [{ key: "imports", label: t("imports.nav"), style: touchItem }] : []),
    // An installation admin holds no device sign-in, so the page is not theirs (App.tsx refuses it as a drive page).
    ...(me?.user.role === "admin" ? [] : [{ key: "devices", label: t("user.devices"), style: touchItem }]),
    ...(me?.user.role === "admin" ? [] : [{ key: "command-line", label: t("user.commandLine"), style: touchItem }]),
    // App passwords are the person's own (decision 236): an installation admin holds no account of its own, and while
    // signed in as another the routes refuse them, so the page is offered to neither.
    ...(me?.user.role === "admin" || impersonating ? [] : [{ key: "app-passwords", label: t("user.appPasswords"), style: touchItem }]),
    ...(offerInstall ? [{ key: "install", label: t("pwa.install"), style: touchItem }] : []),
    ...(offerIosInstall ? [{ key: "addHome", label: t("pwa.addToHome"), style: touchItem }] : []),
    ...(coarse ? [] : [shortcutsEntry]),
    ...(impersonating ? [] : [{ key: "signout", label: t("user.signOut"), style: touchItem }]),
  ];
  // One group, titled by the header: its title is not a stop for the keyboard, so the first stop is Change password.
  const userItems: MenuProps["items"] = [{ type: "group", key: "account", label: accountHeader, children: accountEntries }];

  // The banner is one line, 48px: the sider is 48px shorter below it, so its foot stays on the screen.
  return (
    <>
    {impersonating && (
      <div
        role="status"
        data-testid="impersonation-banner"
        style={{
          display: "flex",
          alignItems: "center",
          flexWrap: "wrap",
          gap: 12,
          // 48px on the desktop, where the sider below is offset by this height; a phone may wrap the name onto two lines.
          minHeight: 48,
          // Counted inside the 48px, so the shell beneath is exactly one banner shorter.
          boxSizing: "border-box",
          padding: "8px 16px",
          background: token.colorWarningBg,
          color: token.colorWarningText,
          borderBottom: `2px solid ${token.colorWarning}`,
          fontWeight: 600,
          minWidth: 0,
        }}
      >
        <span style={{ flex: "1 1 auto", minWidth: 0, overflowWrap: "anywhere" }}>
          <Sentence
            template={t("impersonation.banner")}
            names={{ name: me?.user.display_name || me?.user.email || "" }}
          />
        </span>
        <Button size="small" onClick={() => void endImpersonation()} style={{ flex: "none" }}>
          {t("impersonation.back")}
        </Button>
      </div>
    )}
      {/* While the banner shows, the shell fills the window below it, and its content column scrolls inside it, so the page
          itself never scrolls. Without the banner the page scrolls as before. */}
      <Layout
        style={
          impersonating
            ? { height: "calc(100vh - 48px)", overflow: "hidden", background: token.colorBgLayout }
            : { minHeight: "100vh", background: token.colorBgLayout }
        }
      >
        <a className="skip-link" href="#main">
          {t("app.skip")}
        </a>
        {!isMobile && (
          <Layout.Sider
            ref={siderRef}
            id="shell-sider"
            className="shell-sider"
            aria-label={t("nav.sidebar")}
            // The width is the sider's --sc-side-w, so a drag can move it without drawing the Shell again (sr1).
            width={`var(--sc-side-w, ${SIDE_WIDTH}px)`}
            collapsedWidth={RAIL_WIDTH}
            collapsed={collapsed}
            trigger={null}
            style={{
              "--sc-side-w": `${sideWidth}px`,
              background: sidebar.bg,
              color: sidebar.text,
              position: "sticky",
              top: 0,
              height: impersonating ? "calc(100vh - 48px)" : "100vh",
              overflow: "hidden",
              // No top padding: the brand's own space S starts at the top (decision 193).
              padding: collapsed ? "0 8px 16px" : `0 ${SIDE_PAD}px 16px`,
            } as CSSProperties}
          >
            {renderSidebar(collapsed, sideWidth)}
          </Layout.Sider>
        )}
        {/* The sidebar's edge (sr1): outside the sider, on the content's side, so it never covers the sidebar's scrollbar. */}
        {!isMobile && !collapsed && (
          <div className="side-resize-wrap" style={{ height: impersonating ? "calc(100vh - 48px)" : "100vh" }}>
            <SideResize
              sider={siderRef}
              width={sideWidth}
              max={sideMax(windowWidth)}
              rtl={rtl}
              label={t("nav.resize")}
              colour={token.colorPrimary}
              onCommit={commitSide}
              onReset={resetSide}
            />
          </div>
        )}
        {/* On a phone the sidebar is this drawer, and it holds the folder tree too. It is mounted only there, so the tree is
            one tree on the page at a time. */}
        {isMobile && (
          <Drawer
            placement={rtl ? "right" : "left"}
            open={navOpen}
            onClose={() => setNavOpen(false)}
            width={DRAWER_WIDTH}
            // The drawer's name is the sidebar's (antd names the dialog by its title, so a null title leaves it unnamed).
            title={<span className="sr-only">{t("nav.sidebar")}</span>}
            closable
            styles={{
              body: { padding: `0 ${SIDE_PAD}px 16px`, background: sidebar.bg, display: "flex", flexDirection: "column", minHeight: 0, overflow: "hidden" },
              header: { background: sidebar.bg, borderBottom: "none" },
            }}
          >
            {renderSidebar(false, DRAWER_WIDTH)}
          </Drawer>
        )}
        <Layout style={{ background: token.colorBgLayout, ...(impersonating ? { height: "100%", overflow: "auto" } : {}) }}>
          <Layout.Header
            style={{
              display: "flex",
              alignItems: "center",
              // A phone's bar has a menu button and four icons: the gap is 4 px there, so 320 px fits.
              gap: isMobile ? 4 : 12,
              padding: isMobile ? "0 12px" : "0 24px",
              background: token.colorBgContainer,
              borderBottom: `1px solid ${token.colorBorderSecondary}`,
              height: 56,
              lineHeight: "56px",
              // The top bar stays on screen as a long page scrolls: a file listing's toolbar sits just below it, at 56 pixels.
              position: "sticky",
              top: 0,
              zIndex: 10,
            }}
          >
            {isMobile && (
              <IconButton data-testid="nav-open" label={t("nav.openMenu")} onClick={() => setNavOpen(true)} icon={<MenuIcon size={18} aria-hidden="true" focusable="false" />} />
            )}
            {/* The rail toggle starts the top bar on a wide window, just before the search box (decision 181). A phone keeps its
                menu button and drawer, so it has no rail toggle. An installation admin folds the rail too. */}
            {!isMobile && (
              <IconButton
                onClick={toggleRail}
                label={collapsed ? t("nav.showSidebar") : t("nav.hideSidebar")}
                data-testid="rail-toggle"
                icon={
                  collapsed ? (
                    <ChevronsRight className="icon-dir" size={18} aria-hidden="true" focusable="false" />
                  ) : (
                    <ChevronsLeft className="icon-dir" size={18} aria-hidden="true" focusable="false" />
                  )
                }
                style={{ flex: "none" }}
              />
            )}
            {admin && <span style={{ color: token.colorTextSecondary, whiteSpace: "nowrap" }}>{t("admin.badge")}</span>}
            {!admin && <ShellSearch wide={!!screens.md} />}
            {/* A plain flex row, not antd's Space: Space wraps each child in an item that does not shrink, so a long account name
                would push the page wider than the window. Here the account button can shrink and its name is cut with an ellipsis. */}
            <div style={{ display: "flex", alignItems: "center", gap: isMobile ? 4 : 12, marginInlineStart: "auto", minWidth: 0 }}>
              {/* The bell is for the person of the drive: an installation admin, or a person signed in as another, has no inbox here. */}
              {/* The bell is for the person of the drive: an installation admin, or a person signed in as another, has no inbox here. */}
              {me && !admin && !impersonating && (
                <BellBoundary>
                  <Suspense fallback={null}>
                    <NotificationsBell />
                  </Suspense>
                </BellBoundary>
              )}
              {/* The top bar's language and theme are icons with tooltips at every width (decision 68). */}
              <LangSwitcher compact />
              {/* Below 360 px the row has no room for the theme icon, so it is not on the bar there (index.css, shell-theme-slot). */}
              <span className="shell-theme-slot">
                <ThemeMenu />
              </span>
              {me && (
                <Dropdown
                  menu={{
                    items: userItems,
                    onClick: ({ key }) => {
                      if (key === "imports") navigate("/imports");
                      if (key === "password") navigate("/change-password");
                      if (key === "devices") navigate("/devices");
                      if (key === "command-line") navigate("/command-line");
                      if (key === "app-passwords") navigate("/app-passwords");
                      if (key === "install") void promptInstall();
                      if (key === "addHome") setIosFor(who);
                      if (key === "shortcuts") setShortcutsOpen(true);
                      if (key === "signout") void logout();
                    },
                    "aria-labelledby": `${accountLabelId} ${accountEmailId}`,
                  }}
                  trigger={["click"]}
                >
                  {/* The account is a round avatar with the first letter of the name (of the email, with no name). Its name and tooltip
                      are the name, or the email, or "Account menu" when neither is set; with neither it shows a person (decision 68). */}
                  <IconButton
                    data-testid="account-menu"
                    label={accountLabel(me.user.display_name, me.user.email, t("user.menu"))}
                    icon={
                      initialOf(me.user.display_name, me.user.email) === "" ? (
                        <UserRound size={18} strokeWidth={1.75} aria-hidden="true" focusable="false" />
                      ) : (
                        <span
                          aria-hidden="true"
                          style={{ display: "inline-flex", alignItems: "center", justifyContent: "center", width: 28, height: 28, borderRadius: "50%", background: token.colorFillSecondary, color: token.colorText, fontSize: 14, fontWeight: 600 }}
                        >
                          {initialOf(me.user.display_name, me.user.email)}
                        </span>
                      )
                    }
                  />
                </Dropdown>
              )}
            </div>
          </Layout.Header>
          <Layout.Content id="main" tabIndex={-1} style={{ padding: isMobile ? 14 : 28, outline: "none", "--sc-page-pad": isMobile ? "14px" : "28px" } as CSSProperties}>
            {note && (
              <div style={{ marginBottom: 16 }}>
                <Alert message={{ key: note }} tone="success" />
              </div>
            )}
            {children}
          </Layout.Content>
          {/* The pickers of the sidebar's New. The shell owns them, so the drawer closing does not unmount one mid-pick, and
              the browser opens them inside the click (decision 66). */}
          {me && !admin && (
            <>
              <input ref={filesInput} data-testid="sidebar-file-input" type="file" multiple hidden tabIndex={-1} aria-hidden="true" onChange={onPicked} />
              <input
                data-testid="sidebar-folder-input"
                ref={(el) => {
                  foldersInput.current = el;
                  // The folder picker takes directories; the attribute is not in the typed attribute list.
                  el?.setAttribute("webkitdirectory", "");
                }}
                type="file"
                multiple
                hidden
                tabIndex={-1}
                aria-hidden="true"
                onChange={onPicked}
              />
            </>
          )}
          {folderWhere && (
            <Suspense fallback={null}>
              <NewFolderDialog where={folderWhere} openable={!onFiles} onClose={() => setFolderWhere(null)} />
            </Suspense>
          )}
          {importNow && (
            <Suspense fallback={null}>
              <ImportDialog target={importNow} onClose={closeImport} />
            </Suspense>
          )}
          <UploadTrayHost />
          {iosOpen && (
            <Suspense fallback={null}>
              <IosInstallDialog onClose={() => setIosFor(null)} />
            </Suspense>
          )}
          {/* The media session (a video or audio player, or the mini player bar) lives across pages; nothing draws without one. */}
          <MediaHost />
          {/* The install card offers itself on a phone (decision 179); its own gate reads the person, the pointer and the choice kept. */}
          {coarse && (
            <Suspense fallback={null}>
              <InstallPrompt />
            </Suspense>
          )}
          {settingsFor && (
            <Suspense fallback={null}>
              <SpaceSettings space={settingsFor} onclose={() => setSettingsFor(null)} onsaved={() => {
                  // The spaces are read again after a save; a failed read is shown like any other (pending 85-86).
                  const stale = sessionChanged();
                  void loadFolders().catch((err: unknown) => {
                    if (!stale()) setShellError(failureText(err, lang));
                  });
                }}
              />
            </Suspense>
          )}
          {shortcutsOpen && (
            <Suspense fallback={null}>
              <ShortcutsDialog onClose={() => setShortcutsOpen(false)} />
            </Suspense>
          )}
        </Layout>
      </Layout>
    </>
  );
}
