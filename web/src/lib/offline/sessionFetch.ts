// SPDX-License-Identifier: AGPL-3.0-or-later

import { sessionChanged } from "../session";
import { wipe } from "./lifecycle";

// Raw file operations, unlike JSON calls, return the response (including refusal codes) to the caller.
// Visitor uploads use credentials: omit. They cannot tell us anything about the user's session.
export const sessionFetch: typeof fetch = async (input, init) => {
  const changed = sessionChanged();
  const response = await fetch(input, init);
  if (response.status === 401 && init?.credentials !== "omit" && !changed()) await wipe();
  return response;
};
