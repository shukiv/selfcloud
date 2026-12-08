import type { Mount as MountModel } from "../bindings/github.com/shukiv/selfcloud/desktop/internal/config/models.js";
import type { FolderEntry } from "../bindings/github.com/shukiv/selfcloud/internal/cli/files/models.js";
import type { Status as StatusModel } from "../bindings/github.com/shukiv/selfcloud/desktop/internal/app/models.js";

export type Mount = MountModel;
export type Status = StatusModel;
export type Space = FolderEntry;

const params = new URLSearchParams(window.location.search);
const scene = params.get("scene") ?? "signed-out";
const platform = "linux";
const server = "https://cloud.example.com";
const status: Status = scene === "signed-out" || scene === "waiting"
  ? { SignedIn: false, Server: "", Name: "", Email: "" }
  : { SignedIn: true, Server: server, Name: "Dana Levi", Email: "dana@example.com" };
const mounts: (Mount & { mounted?: boolean })[] = scene === "two-mounts" ? [
  { id: "drive-r", what: "drive", name: "Projects", letter: "R:", path: "", auto_mount: true, cache_gib: 10, mounted: true },
  { id: "folder-research", what: "folder", folder_id: "space-research", name: "Research", path: "/home/dana/Research", auto_mount: false, cache_gib: 5, mounted: false },
] : [];
const spaces: Space[] = [
  { ID: "space-projects", Name: "Projects", Kind: "folder", Role: "owner" },
  { ID: "space-research", Name: "Research", Kind: "folder", Role: "member" },
];

export const AuthService = () => ({
  Begin: async (_address: string) => ({ UserCode: "ABCD-EFGH", VerificationURL: `${server}/approve`, ExpiresIn: 600 }),
  Cancel: async () => undefined,
  KeychainAvailable: async () => scene !== "keychain-unavailable",
  OpenSource: async () => undefined,
  OpenVerificationPage: async () => undefined,
  OpenWinFSP: async () => undefined,
  Restore: async () => undefined,
  SignOut: async () => undefined,
  SignOutLocalOnly: async () => undefined,
  StartupError: async () => "",
  Status: async () => status,
});

export const MountService = () => ({
  Add: async (_mount: Mount) => undefined,
  Availability: async () => [true, "" ] as [boolean, string],
  DefaultMountPath: async () => "/home/dana/Selfcloud",
  FreeLetters: async () => ["R:", "S:", "T:"],
  List: async () => mounts,
  PickFolder: async (_title: string) => "/home/dana/Projects",
  Platform: async () => platform,
  Remove: async (_id: string) => undefined,
  Spaces: async () => spaces,
  Update: async (_mount: Mount) => undefined,
});

export const SettingsService = () => ({
  Get: async () => ({ version: 1, server, language: params.get("lang") ?? "en", theme: params.get("theme") ?? "light", mounts }),
  Set: async (_language: string, _theme: string) => undefined,
});
