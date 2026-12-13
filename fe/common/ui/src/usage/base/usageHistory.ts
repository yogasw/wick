/* Recorded usage limit history as the usage panels receive it
 * (`usage_history` on the provider Usage panel and the /usage popover):
 * per day, how much of each rate-limit window was used. Days start at the
 * weekly window's reset hour. Absent when recording is off. */

export type UsageHistoryWindow = {
  key: string;
  used: number; // percent spent that day, resets accounted for
  last: number; // utilization at the end of the day
  max: number;
  resets: number;
};

export type UsageHistoryDay = {
  start: string; // RFC3339
  readings: number;
  windows: UsageHistoryWindow[];
};

export type UsageHistory = { dayStartHour: number; days: UsageHistoryDay[] };

export type WireUsageHistory = {
  day_start_hour?: number;
  days?: Array<{
    start?: string;
    readings?: number;
    windows?: Array<{ key?: string; used?: number; last?: number; max?: number; resets?: number }> | null;
  }> | null;
};

export function parseUsageHistory(w: WireUsageHistory | null | undefined): UsageHistory | null {
  if (!w || !Array.isArray(w.days) || w.days.length === 0) return null;
  return {
    dayStartHour: w.day_start_hour ?? 0,
    days: w.days.map((d) => ({
      start: d.start ?? "",
      readings: d.readings ?? 0,
      windows: (d.windows ?? []).map((x) => ({
        key: x.key ?? "",
        used: x.used ?? 0,
        last: x.last ?? 0,
        max: x.max ?? 0,
        resets: x.resets ?? 0,
      })),
    })),
  };
}

/* historyWindowLabel names a window the way the usage bars do. */
export function historyWindowLabel(key: string): string {
  switch (key) {
    case "five_hour":
      return "Session (5hr)";
    case "seven_day":
      return "Weekly";
    case "seven_day_opus":
      return "Weekly Opus";
    case "seven_day_sonnet":
      return "Weekly Sonnet";
  }
  return key.replace(/_/g, " ");
}

/* historyRows is one row per day for the given window key, newest first,
 * with the day's label and what was used. */
export function historyRows(h: UsageHistory | null, key: string): Array<{ label: string; used: number; last: number; resets: number }> {
  if (!h) return [];
  const rows: Array<{ label: string; used: number; last: number; resets: number }> = [];
  for (const d of h.days) {
    const w = d.windows.find((x) => x.key === key);
    if (!w) continue;
    const t = new Date(d.start);
    const label = isNaN(t.getTime())
      ? d.start
      : t.toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short" });
    rows.push({ label, used: w.used, last: w.last, resets: w.resets });
  }
  return rows.reverse();
}

/* historyKeys lists the windows present in the history, weekly first. */
export function historyKeys(h: UsageHistory | null): string[] {
  if (!h) return [];
  const seen = new Set<string>();
  for (const d of h.days) for (const w of d.windows) seen.add(w.key);
  const order = ["seven_day", "five_hour"];
  return [...seen].sort((a, b) => {
    const ia = order.indexOf(a), ib = order.indexOf(b);
    return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib) || a.localeCompare(b);
  });
}
