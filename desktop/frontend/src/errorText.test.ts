import { describe, expect, it } from "vitest";
import { errorText } from "./errorText";

describe("errorText", () => {
  it("reads useful errors and uses the fallback for empty or malformed values", () => {
    const fallback = "Something went wrong.";
    expect(errorText(new Error("failure"), fallback)).toBe("failure");
    expect(errorText(new Error(""), fallback)).toBe(fallback);
    expect(errorText({ message: "x" }, fallback)).toBe("x");
    expect(errorText({ message: 5 }, fallback)).toBe(fallback);
    expect(errorText({}, fallback)).toBe(fallback);
    expect(errorText(null, fallback)).toBe(fallback);
    expect(errorText("text", fallback)).toBe("text");
  });
});
