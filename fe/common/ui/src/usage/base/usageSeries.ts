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
  return bucketRange(points, now - n * step, step, n);
}

export type Projection = {
  /** Percent per hour over the lookback (only increases count). */
  pacePerHour: number;
  /** When 100% is reached at this pace; 0 = not before the reset (or no pace). */
  runsOutAt: number;
  /** Utilization expected at the reset; null when the reset time is unknown. */
  atReset: number | null;
};

/** runOutLookback is how much recent history sets the pace for a window's
 *  run-out projection. The 5h window moves fast, so the last hour says
 *  enough. Longer windows (7d) average a full day: a busy hour
 *  stretched over several days, nights included, warns about a run-out
 *  that never comes. */
export function runOutLookback(key: string): number {
  return key === "five_hour" ? 3_600_000 : 24 * 3_600_000;
}

/** runOutLabel names a projected run-out in the viewer's local time, with
 *  the day when it is not today and how far away it is:
 *  "today 16:03 (in 2h)", "tomorrow 09:16 (in 17h)", "Fri, Dec 11 16:03 (in 2d)". */
export function runOutLabel(t: number, now: number): string {
  const d = new Date(t);
  const clock = `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
  const dayStart = (x: number) => {
    const y = new Date(x);
    y.setHours(0, 0, 0, 0);
    return y.getTime();
  };
  const days = Math.round((dayStart(t) - dayStart(now)) / 86_400_000);
  const day =
    days <= 0 ? "today" : days === 1 ? "tomorrow" : d.toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric" });
  const left = Math.max(0, t - now);
  const rel =
    left < 3_600_000 ? `${Math.max(1, Math.round(left / 60_000))}m` : left < 86_400_000 ? `${Math.round(left / 3_600_000)}h` : `${Math.round(left / 86_400_000)}d`;
  return `${day} ${clock} (in ${rel})`;
}

/** RESET_DROP is how far a reading must fall to count as a window reset
 *  rather than noise. */
const RESET_DROP = 5;

/** projectRunOut extends the recent pace until 100% or the window's reset. */
export function projectRunOut(points: UsagePoint[], resetsAt: string, now: number, lookbackMs = 3_600_000): Projection {
  const from = now - lookbackMs;
  // Readings wobble by a point or so (14 → 13 → 14). Counting every rise
  // would add that noise up as usage, so only a new high counts; a drop
  // bigger than RESET_DROP is a reset and starts a new high.
  let up = 0;
  let high: number | null = null;
  for (const p of points) {
    if (p.t > now) break;
    if (high === null || p.pct < high - RESET_DROP) {
      high = p.pct;
      continue;
    }
    if (p.pct > high) {
      if (p.t >= from) up += p.pct - high;
      high = p.pct;
    }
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

/* ---- Chart viewport: the visible time range a user pans and zooms like a
 * canvas (drag to move, pinch to zoom). Pure math so it can be tested. */

export type ChartView = { end: number; span: number }; // ms; range = [end - span, end]

export const VIEW_MIN_SPAN = 10 * 60_000;
export const VIEW_MAX_SPAN = 8 * 86_400_000;

/** RESOLUTION_SPAN is the range each preset button opens. */
export const RESOLUTION_SPAN: Record<Resolution, number> = {
  minute: RESOLUTION_STEP_MS.minute * RESOLUTION_BUCKETS.minute,
  hour: RESOLUTION_STEP_MS.hour * RESOLUTION_BUCKETS.hour,
  day: RESOLUTION_STEP_MS.day * RESOLUTION_BUCKETS.day,
};

/** clampView keeps the span within limits and the range over the data:
 * no further left than the first reading, no further right than a quarter
 * span past now (room for the projection). */
export function clampView(v: ChartView, first: number, now: number): ChartView {
  const span = Math.min(VIEW_MAX_SPAN, Math.max(VIEW_MIN_SPAN, v.span));
  const maxEnd = now + span * 0.25;
  const minEnd = Math.min(maxEnd, (Number.isFinite(first) ? first : now) + span * 0.25);
  return { span, end: Math.min(maxEnd, Math.max(minEnd, v.end)) };
}

/** zoomView scales the span by `factor` (<1 zooms in) keeping the time
 * under `anchor` (0..1 across the plot) in place. */
export function zoomView(v: ChartView, factor: number, anchor: number): ChartView {
  const span = Math.min(VIEW_MAX_SPAN, Math.max(VIEW_MIN_SPAN, v.span * factor));
  const a = Math.max(0, Math.min(1, anchor));
  const at = v.end - v.span * (1 - a);
  return { span, end: at + span * (1 - a) };
}

const STEPS = [1, 5, 15, 30, 60, 180, 360, 720, 1440].map((m) => m * 60_000);

/** bucketStep picks the smallest round step that cuts the span into at
 * most `max` buckets. */
export function bucketStep(span: number, max = 96): number {
  return STEPS.find((s) => span / s <= max) ?? Math.ceil(span / max / 86_400_000) * 86_400_000;
}

/** bucketRange is bucketSeries over an arbitrary range [from, from+n*step]. */
export function bucketRange(points: UsagePoint[], from: number, step: number, n: number): UsageBucket[] {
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

const TICK_STEPS = [5, 10, 15, 30, 60, 120, 180, 360, 720, 1440, 2880].map((m) => m * 60_000);

/** timeTicks returns round local times inside [from, to], about `want` of them. */
export function timeTicks(from: number, to: number, want = 5): number[] {
  const span = to - from;
  const step = TICK_STEPS.find((s) => span / s <= want) ?? Math.ceil(span / want / 86_400_000) * 86_400_000;
  const tz = new Date(from).getTimezoneOffset() * 60_000;
  let t = Math.ceil((from - tz) / step) * step + tz;
  const out: number[] = [];
  for (; t <= to; t += step) out.push(t);
  return out;
}

/** tickLabel: clock time for short ranges, day + clock or day for long. */
export function tickLabel(t: number, span: number): string {
  const d = new Date(t);
  const hm = `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
  const day = d.toLocaleDateString("en-US", { month: "short", day: "numeric" });
  if (span <= 36 * 3_600_000) return d.getHours() === 0 && d.getMinutes() === 0 ? day : hm;
  return d.getHours() === 0 && d.getMinutes() === 0 ? day : `${day} ${hm}`;
}

/** valueAt is the utilization at t: the latest reading at or before it. */
export function valueAt(points: UsagePoint[], t: number): number | null {
  let v: number | null = null;
  for (const p of points) {
    if (p.t > t) break;
    v = p.pct;
  }
  return v;
}
