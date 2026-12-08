export function validateServer(value: string): string | undefined {
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    return "validation.serverUrl";
  }

  const host = url.hostname.replace(/^\[|\]$/g, "");
  const loopback =
    host === "localhost" ||
    host === "::1" ||
    /^127(?:\.\d{1,3}){3}$/.test(host);
  const safeProtocol = url.protocol === "https:" || (url.protocol === "http:" && loopback);
  if (!safeProtocol) return "validation.serverProtocol";
  if (url.username || url.password || url.search || url.hash) {
    return "validation.serverParts";
  }
  return undefined;
}

export function validateLetter(value: string, used: string[]): string | undefined {
  if (!/^[D-Z]:$/.test(value)) return "validation.letterShape";
  if (used.some((letter) => letter.toUpperCase() === value.toUpperCase())) {
    return "validation.letterUsed";
  }
  return undefined;
}

function cleanPath(value: string): string | undefined {
  if (!value.startsWith("/")) return undefined;
  const parts: string[] = [];

  for (const part of value.split("/")) {
    if (!part || part === ".") continue;
    if (part === "..") {
      if (!parts.length) return undefined;
      parts.pop();
    } else {
      parts.push(part);
    }
  }
  return "/" + parts.join("/");
}

function contains(parent: string, child: string): boolean {
  const prefix = parent.endsWith("/") ? parent : parent + "/";
  return parent === child || child.startsWith(prefix);
}

export function validateMountPath(
  value: string,
  home: string,
  existing: string[],
): string | undefined {
  const cleaned = cleanPath(value);
  if (!cleaned || cleaned !== value) return "validation.pathAbsolute";
  if (cleaned === "/") return "validation.pathRoot";
  if (cleaned === home) return "validation.pathHome";

  const overlaps = existing.some(
    (path) => path && (contains(path, cleaned) || contains(cleaned, path)),
  );
  if (overlaps) return "validation.pathOverlap";
  return undefined;
}

export function signInView(
  signedIn: boolean,
  waiting: boolean,
  failed: boolean,
): "signed-in" | "waiting" | "failed" | "server" {
  if (signedIn) return "signed-in";
  if (failed) return "failed";
  return waiting ? "waiting" : "server";
}
