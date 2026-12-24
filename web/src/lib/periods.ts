import { floorHour, localMidnight, localParts } from "@/lib/zone";

const HOUR = 3_600_000;

/** Period is a stretch of time up to now, as the dashboard and the lists offer it. */
export type Period = "24h" | "7d" | "30d";

/**
 * finishedSince is when a period of the dashboard begins, as the
 * controller computes it (RangeFor in internal/app/dashboard): the current
 * hour and the 23 before it, or the zone's current day and the 6 or 29
 * before it. A list of the jobs that finished since then holds the jobs the
 * dashboard counts.
 */
export function finishedSince(period: Period, now: number, timeZone: string): number {
  if (period === "24h") return floorHour(now, timeZone) - 23 * HOUR;
  const days = period === "7d" ? 7 : 30;
  const p = localParts(now, timeZone);
  return localMidnight(p.year, p.month, p.day - (days - 1), timeZone);
}
