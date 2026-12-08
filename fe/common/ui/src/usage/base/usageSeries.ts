/* Fine-grained usage readings for one rate-limit window: every reading the
 * server recorded (one per usage update), as utilization percent over time.
 * Feeds the usage chart (minute / hour / day buckets) and the run-out
 * projection. Absent when the server keeps only per-day history. */

export type UsagePoint = { t: number; pct: number }; // t = epoch ms

export type UsageSeries = { key: string; resetsAt: string; points: UsagePoint[] };

export type WireUsageSeries = {
  key?: string;
  resets_at?: string;
  points?: Array<{ t?: string | number; pct?: number }> | null;
};

export function parseUsageSeries(w: WireUsageSeries[] | null | undefined): UsageSeries[] {
  if (!Array.isArray(w)) return [];
  return w
    .map((s) => ({
      key: s.key ?? "",
      resetsAt: s.resets_at ?? "",
      points: (s.points ?? [])
        .map((p) => ({ t: typeof p.t === "number" ? p.t : Date.parse(p.t ?? ""), pct: Number(p.pct ?? 0) || 0 }))
        .filter((p) => Number.isFinite(p.t))
        .sort((a, b) => a.t - b.t),
    }))
    .filter((s) => s.key && s.points.length > 0);
}

export type Resolution = "minute" | "hour" | "day";
export const RESOLUTION_STEP_MS: Record<Resolution, number> = { minute: 60_000, hour: 3_600_000, day: 86_400_000 };
export const RESOLUTION_BUCKETS: Record<Resolution, number> = { minute: 60, hour: 24, day: 7 };

export type UsageBucket = {
  start: number;
  /** Utilization at the end of the bucket (carried forward when no reading). */
  value: number | null;
  /** Percent added inside the bucket. */
  up: number;
  /** Percent dropped inside the bucket (a reset or a saved reset), ≤ 0. */
  down: number;
  /** A drop happened inside the bucket. */
  reset: boolean;
};

/** bucketSeries splits the last n*step ms before `now` into n buckets. */
export function bucketSeries(points: UsagePoint[], res: Resolution, now: number): UsageBucket[] {
  const step = RESOLUTION_STEP_MS[res];
  const n = RESOLUTION_BUCKETS[res];
  const from = now - n * step;
  const out: UsageBucket[] = [];
  let i = 0;
  let last: number | null = null;
  while (i < points.length && points[i].t < from) last = points[i++].pct;
  for (let b = 0; b < n; b++) {
    const start = from + b * step;
    const end = start + step;
    let up = 0;
    let down = 0;
    while (i < points.length && points[i].t < end) {
      const p = points[i++];
      if (last !== null) {
        const d = p.pct - last;
        if (d >= 0) up += d;
        else down += d;
      }
      last = p.pct;
    }
    out.push({ start, value: last, up, down, reset: down < 0 });
  }
  return out;
}

export type Projection = {
  /** Percent per hour over the lookback (only increases count). */
  pacePerHour: number;
  /** When 100% is reached at this pace; 0 = not before the reset (or no pace). */
  runsOutAt: number;
  /** Utilization expected at the reset; null when the reset time is unknown. */
  atReset: number | null;
};

/** projectRunOut extends the recent pace until 100% or the window's reset. */
export function projectRunOut(points: UsagePoint[], resetsAt: string, now: number, lookbackMs = 3_600_000): Projection {
  const from = now - lookbackMs;
  let up = 0;
  let prev: number | null = null;
  for (const p of points) {
    if (p.t < from) {
      prev = p.pct;
      continue;
    }
    if (p.t > now) break;
    if (prev !== null && p.pct > prev) up += p.pct - prev;
    prev = p.pct;
  }
  const pacePerHour = up / (lookbackMs / 3_600_000);
  const cur = points.length ? points[points.length - 1].pct : 0;
  const reset = Date.parse(resetsAt);
  const hoursLeft = Number.isFinite(reset) ? Math.max(0, (reset - now) / 3_600_000) : null;
  const atReset = hoursLeft === null ? null : Math.min(100, cur + pacePerHour * hoursLeft);
  let runsOutAt = 0;
  if (pacePerHour > 0) {
    const t = now + ((100 - cur) / pacePerHour) * 3_600_000;
    if (hoursLeft === null || t < reset) runsOutAt = t;
  }
  return { pacePerHour, runsOutAt, atReset };
}
