export function validateServer(value: string): string | undefined {
  let url: URL;
  try { url = new URL(value); } catch { return "Enter a valid server URL."; }
  const loopback = url.hostname === "localhost" || url.hostname === "::1" || /^127(?:\.\d{1,3}){3}$/.test(url.hostname);
  if (url.protocol !== "https:" && !(url.protocol === "http:" && loopback)) return "Use https, or http on a loopback server.";
  if (url.username || url.password || url.search || url.hash) return "The server URL cannot include credentials, a query, or a fragment.";
  return undefined;
}

export function validateLetter(value: string, used: string[]): string | undefined {
  if (!/^[D-Z]:$/.test(value)) return "Choose a drive letter from D: through Z:.";
  if (used.some(letter => letter.toUpperCase() === value.toUpperCase())) return "That drive letter is already assigned.";
  return undefined;
}

function cleanPath(value: string): string | undefined {
  if (!value.startsWith("/")) return undefined;
  const parts: string[] = [];
  for (const part of value.split("/")) {
    if (!part || part === ".") continue;
    if (part === "..") { if (!parts.length) return undefined; parts.pop(); }
    else parts.push(part);
  }
  return "/" + parts.join("/");
}
function contains(parent: string, child: string): boolean { return parent === child || child.startsWith(parent.endsWith("/") ? parent : parent + "/"); }
export function validateMountPath(value: string, home: string, existing: string[]): string | undefined {
  const cleaned = cleanPath(value);
  if (!cleaned || cleaned !== value) return "Enter an absolute, cleaned folder path.";
  if (cleaned === "/") return "The mount folder cannot be /.";
  if (cleaned === home) return "The mount folder cannot be your home directory.";
  if (existing.some(path => path && (contains(path, cleaned) || contains(cleaned, path)))) return "Mount folders cannot contain or be inside another mount.";
  return undefined;
}

export function signInView(signedIn: boolean, waiting: boolean, failed: boolean): "signed-in" | "waiting" | "failed" | "server" {
  if (signedIn) return "signed-in";
  if (failed) return "failed";
  return waiting ? "waiting" : "server";
}
