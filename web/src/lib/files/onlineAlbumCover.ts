// SPDX-License-Identifier: AGPL-3.0-or-later

// One in-memory answer per node for this page load. Queue rows and the stage share the same request and image URL.
import { sessionFetch } from "../offline/sessionFetch";
import { get, writable } from "../store";
import { seg } from "../http/seg";
import { session, sessionKey } from "../session";

// ALBUM_COVERS_FEATURE is the name the server gives online album-cover lookup in /api/v1/info.
export const ALBUM_COVERS_FEATURE = "album_covers";

// albumCoversEnabled stays false until /api/v1/info says the server offers online album covers.
export const albumCoversEnabled = writable(false);

const answers = new Map<string, Promise<string | null>>();
let answersSession: string | null = null;

function keepAnswersInCurrentSession(): void {
  const active = get(session);
  // sessionKey names the person and token; sign-in-as can change its impersonation flag without changing either.
  const current = `${sessionKey(active)}\n${active?.impersonation ? "impersonated" : "regular"}`;
  if (answersSession !== current) {
    resetOnlineAlbumCovers();
    answersSession = current;
  }
}

export function albumCoverPath(nod: string): string {
  return `/api/v1/nodes/${seg(nod)}/album-cover`;
}

function retryDelay(res: Response): number {
  const seconds = Number(res.headers.get("Retry-After"));
  return Number.isFinite(seconds) && seconds > 0 ? seconds * 1000 : 5000;
}

async function read(nod: string): Promise<string | null> {
  const path = albumCoverPath(nod);
  try {
    let res = await sessionFetch(path, { credentials: "same-origin" });
    if (res.status === 202) {
      await new Promise((resolve) => setTimeout(resolve, retryDelay(res)));
      if (!get(albumCoversEnabled)) {
        answers.delete(nod);
        return null;
      }
      res = await sessionFetch(path, { credentials: "same-origin" });
    }
    if (res.status === 404) {
      const body: unknown = await res.json().catch(() => null);
      if (typeof body === "object" && body !== null && "error" in body) {
        const error = body.error;
        if (typeof error === "object" && error !== null && "code" in error && error.code === "feature_off") {
          albumCoversEnabled.set(false);
          answers.delete(nod);
        }
      }
      return null;
    }
    if (res.status !== 200) return null;
    // Use the fetched body directly: this checks the status and avoids downloading the route a second time as an <img>.
    return URL.createObjectURL(await res.blob());
  } catch {
    return null;
  }
}

export function onlineAlbumCover(nod: string): Promise<string | null> {
  keepAnswersInCurrentSession();
  if (!get(albumCoversEnabled)) return Promise.resolve(null);
  let answer = answers.get(nod);
  if (answer === undefined) {
    answer = read(nod);
    answers.set(nod, answer);
  }
  return answer;
}

// Tests and a session change can discard this page's answers and release their blob URLs.
export function resetOnlineAlbumCovers(): void {
  for (const answer of answers.values()) void answer.then((url) => url !== null && URL.revokeObjectURL(url));
  answers.clear();
}
