// SPDX-License-Identifier: AGPL-3.0-or-later

import { ApiError } from "../apiError";

// maxTTLFromRefusal reads a usable server cap from a refusal to the requested life.
export function maxTTLFromRefusal(err: unknown, wanted: number): number | null {
  if (!(err instanceof ApiError) || err.status !== 400 || err.code !== "invalid_request") return null;
  const max = err.details.max_ttl_seconds;
  return typeof max === "number" && Number.isInteger(max) && max > 0 && max < wanted ? max : null;
}

// requestLink asks for the wanted link life, retrying once only when the server gives a smaller usable cap.
export async function requestLink(
  ask: (ttl?: number) => Promise<{ url: string }>,
  wanted: number,
): Promise<{ url: string; ttl: number }> {
  try {
    return { ...(await ask(wanted)), ttl: wanted };
  } catch (err) {
    const max = maxTTLFromRefusal(err, wanted);
    if (max === null) throw err;
    return { ...(await ask(max)), ttl: max };
  }
}
