import type { Mount } from "./bindings";

export type LocationField = "letter" | "path";
export type TextDirection = "ltr" | "rtl";
export type MountErrorField = keyof Mount;

export function localeDirection(language: string): TextDirection {
  return language === "he" || language === "ar" ? "rtl" : "ltr";
}

export function mountLocationField(platform: string): LocationField {
  return platform === "windows" ? "letter" : "path";
}

export function mountErrorField(message: string): MountErrorField | undefined {
  if (message.includes("path")) return "path";
  if (message.includes("letter")) return "letter";
  if (message.includes("folder id")) return "folder_id";
  if (message.includes("cache")) return "cache_gib";
  if (message.includes("name")) return "name";
  return undefined;
}

export function emptyMountCopy(words: { empty: string; emptyText: string; add: string }) {
  return { title: words.empty, description: words.emptyText, action: words.add };
}

export function validationPeers(mounts: Mount[], editingId: string | undefined): Mount[] {
  return editingId ? mounts.filter(mount => mount.id !== editingId) : mounts;
}

export function initialMountForm(path: string, letters: string[]): Partial<Mount> {
  return {
    what: "drive",
    name: "Selfcloud",
    auto_mount: true,
    cache_gib: 10,
    letter: letters.includes("R:") ? "R:" : letters[0],
    path,
  };
}
