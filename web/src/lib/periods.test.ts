import { describe, expect, it } from "vitest";

import { finishedSince } from "./periods";

const utc = (iso: string) => Date.parse(iso);
const iso = (ms: number) => new Date(ms).toISOString();

// The windows RangeFor computes (internal/app/dashboard).
describe("finishedSince", () => {
  it("starts 24 hours at the hour 23 hours before the current one", () => {
    expect(iso(finishedSince("24h", utc("2026-12-22T09:55:30Z"), "UTC"))).toBe(
      "2026-12-21T10:00:00.000Z",
    );
    // A zone at half past the hour.
    expect(iso(finishedSince("24h", utc("2026-12-22T09:55:30Z"), "Asia/Kolkata"))).toBe(
      "2026-12-21T10:30:00.000Z",
    );
  });

  it("starts days at local midnight, today included", () => {
    expect(iso(finishedSince("7d", utc("2026-12-22T09:55:30Z"), "UTC"))).toBe(
      "2026-12-16T00:00:00.000Z",
    );
    // Across the end of daylight saving time (1 November) and of a month.
    expect(iso(finishedSince("7d", utc("2026-11-03T12:00:00Z"), "America/New_York"))).toBe(
      "2026-10-28T04:00:00.000Z",
    );
    expect(iso(finishedSince("30d", utc("2026-11-03T12:00:00Z"), "America/New_York"))).toBe(
      "2026-10-05T04:00:00.000Z",
    );
    // Still the day before in the zone.
    expect(iso(finishedSince("7d", utc("2026-12-22T03:00:00Z"), "America/New_York"))).toBe(
      "2026-12-15T05:00:00.000Z",
    );
  });
});
