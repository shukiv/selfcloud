// SPDX-License-Identifier: AGPL-3.0-or-later

// One in-memory answer per node for this page load. Queue rows and the stage share the same request and image URL.
const answers = new Map<string, Promise<string | null>>();

export function albumCoverPath(nod: string): string {
  return `/api/v1/nodes/${nod}/album-cover`;
}

function retryDelay(res: Response): number {
  const seconds = Number(res.headers.get("Retry-After"));
  return Number.isFinite(seconds) && seconds > 0 ? seconds * 1000 : 5000;
}

async function read(nod: string): Promise<string | null> {
  const path = albumCoverPath(nod);
  try {
    let res = await fetch(path, { credentials: "same-origin" });
    if (res.status === 202) {
      await new Promise((resolve) => setTimeout(resolve, retryDelay(res)));
      res = await fetch(path, { credentials: "same-origin" });
    }
    if (res.status !== 200) return null;
    // Use the fetched body directly: this checks the status and avoids downloading the route a second time as an <img>.
    return URL.createObjectURL(await res.blob());
  } catch {
    return null;
  }
}

export function onlineAlbumCover(nod: string): Promise<string | null> {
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
