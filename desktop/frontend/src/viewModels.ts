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

export function elideMountLocation(location: string, maxChars: number): string {
  if (location.length <= maxChars || maxChars < 1) return location;
  if (/^[a-z]:$/i.test(location)) return location;

  const separator = location.includes("\\") ? "\\" : "/";
  const parts = location.split(/[\\/]/).filter(Boolean);
  const last = parts.at(-1) ?? location;
  if (last.length >= maxChars) {
    const available = Math.max(0, maxChars - 1);
    const head = Math.ceil(available / 2);
    const tail = Math.floor(available / 2);
    return `${last.slice(0, head)}…${tail ? last.slice(-tail) : ""}`;
  }

  const root = location.startsWith(separator) ? separator : "";
  const short = `…${separator}${last}`;
  if (root && parts.length > 1) {
    const rooted = `${root}${parts[0]}${separator}…${separator}${last}`;
    if (rooted.length <= maxChars) return rooted;
  }
  return short.length <= maxChars ? short : last;
}
