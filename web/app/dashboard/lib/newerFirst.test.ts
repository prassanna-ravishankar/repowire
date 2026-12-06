import { describe, expect, it } from "vitest";
import { newerFirst } from "./utils";

describe("newerFirst", () => {
  it("orders times, not their spellings", () => {
    // Go's RFC3339Nano drops trailing zeros; the store writes milliseconds.
    const times = ["2026-12-06T10:00:05.2Z", "2026-12-06T10:00:05.12345Z", "2026-12-06T10:00:05.100Z", "2026-12-06T10:00:05Z", "2026-12-06T10:00:06Z"];
    expect([...times].sort(newerFirst)).toEqual([
      "2026-12-06T10:00:06Z",
      "2026-12-06T10:00:05.2Z",
      "2026-12-06T10:00:05.12345Z",
      "2026-12-06T10:00:05.100Z",
      "2026-12-06T10:00:05Z",
    ]);
  });

  it("puts a missing or unreadable time last", () => {
    expect(["", "2026-12-06T10:00:05Z", "nope"].sort(newerFirst)[0]).toBe("2026-12-06T10:00:05Z");
    expect(newerFirst(null, undefined)).toBe(0);
  });
});
