// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";
import { viewFor } from "../../App";

// The import pages are addresses of the drive: the list at /imports, and one import at /imports/{imp} (decision 92, im2, D5, D6).
describe("the import pages' addresses", () => {
  it("/imports is the list, and /imports/{imp} is one import's progress page", () => {
    expect(viewFor("/imports")).toBe("imports");
    expect(viewFor("/imports/imp_5m2k8x1v0c3d9q7r4t6w8y0z2a")).toBe("import");
  });

  it("an address that is not an import is not one of the import pages", () => {
    expect(viewFor("/imports/nod_5m2k8x1v0c3d9q7r4t6w8y0z2a")).toBe("notfound");
    expect(viewFor("/imports/imp_5m2k8x1v0c3d9q7r4t6w8y0z2a/extra")).toBe("notfound");
  });
});
