import { describe, it, expect } from "vitest";
import { bucketSeries, parseUsageSeries, projectRunOut } from "../usage/base/index.js";

const MIN = 60_000, HOUR = 60 * MIN;
const now = Date.parse("2030-01-01T12:00:00Z");

describe("parseUsageSeries", () => {
  it("normalises, sorts and drops empty windows", () => {
    const s = parseUsageSeries([
      { key: "five_hour", resets_at: "2030-01-01T15:00:00Z", points: [{ t: "2030-01-01T11:00:00Z", pct: 20 }, { t: now - 2 * HOUR, pct: 10 }] },
      { key: "seven_day", points: [] },
    ]);
    expect(s).toHaveLength(1);
    expect(s[0].points.map((p) => p.pct)).toEqual([10, 20]);
  });
  it("returns [] for a missing field", () => expect(parseUsageSeries(undefined)).toEqual([]));
});

describe("bucketSeries", () => {
  it("counts usage up and a reset as a drop", () => {
    const pts = [
      { t: now - 3 * MIN, pct: 10 },
      { t: now - 2 * MIN, pct: 14 },
      { t: now - 1 * MIN + 1, pct: 0 },
    ];
    const b = bucketSeries(pts, "minute", now);
    expect(b).toHaveLength(60);
    const last3 = b.slice(-3);
    expect(last3[1].up).toBe(4);
    expect(last3[2].down).toBe(-14);
    expect(last3[2].reset).toBe(true);
    expect(last3[2].value).toBe(0);
  });
});

describe("projectRunOut", () => {
  it("predicts running out before the reset", () => {
    const pts = [{ t: now - HOUR, pct: 50 }, { t: now, pct: 70 }];
    const p = projectRunOut(pts, new Date(now + 5 * HOUR).toISOString(), now, HOUR);
    expect(p.pacePerHour).toBe(20);
    expect(p.runsOutAt).toBe(now + 1.5 * HOUR);
  });
  it("reports the level at reset when it does not run out", () => {
    const pts = [{ t: now - HOUR, pct: 10 }, { t: now, pct: 12 }];
    const p = projectRunOut(pts, new Date(now + 4 * HOUR).toISOString(), now, HOUR);
    expect(p.runsOutAt).toBe(0);
    expect(p.atReset).toBe(20);
  });
  it("ignores drops when computing the pace", () => {
    const pts = [{ t: now - 30 * MIN, pct: 60 }, { t: now - 20 * MIN, pct: 0 }, { t: now, pct: 5 }];
    expect(projectRunOut(pts, "", now, HOUR).pacePerHour).toBe(5);
  });
});

import { clampView, zoomView, bucketStep, bucketRange, timeTicks, valueAt, VIEW_MIN_SPAN, VIEW_MAX_SPAN } from "../usage/base/usageSeries.js";

describe("chart viewport", () => {
  const H = 3_600_000;
  it("zooms around the anchor and keeps that time in place", () => {
    const v = { end: 100 * H, span: 24 * H };
    const z = zoomView(v, 0.5, 0.5);
    expect(z.span).toBe(12 * H);
    expect(z.end - z.span / 2).toBe(v.end - v.span / 2);
  });
  it("limits the span", () => {
    expect(zoomView({ end: 0, span: H }, 0.0001, 1).span).toBe(VIEW_MIN_SPAN);
    expect(zoomView({ end: 0, span: H }, 1e6, 1).span).toBe(VIEW_MAX_SPAN);
  });
  it("cannot move past now or before the first reading", () => {
    const now = 1000 * H;
    expect(clampView({ end: now + 100 * H, span: 4 * H }, 900 * H, now).end).toBe(now + H);
    expect(clampView({ end: 0, span: 4 * H }, 900 * H, now).end).toBe(900 * H + H);
  });
  it("picks a round bucket step", () => {
    expect(bucketStep(H)).toBe(60_000);
    expect(bucketStep(24 * H)).toBe(15 * 60_000);
    expect(bucketStep(7 * 24 * H)).toBe(3 * H);
  });
  it("buckets an arbitrary range", () => {
    const b = bucketRange([{ t: 0, pct: 10 }, { t: 30, pct: 15 }, { t: 70, pct: 5 }], 0, 50, 2);
    expect(b[0].up).toBe(5);
    expect(b[1].down).toBe(-10);
  });
  it("gives round ticks inside the range and the value at a time", () => {
    const ticks = timeTicks(0, 24 * H, 5);
    expect(ticks.length).toBeGreaterThan(2);
    expect(ticks.every((t) => t >= 0 && t <= 24 * H)).toBe(true);
    expect(valueAt([{ t: 0, pct: 1 }, { t: 10, pct: 2 }], 5)).toBe(1);
    expect(valueAt([{ t: 10, pct: 2 }], 5)).toBeNull();
  });
});

import { runOutLookback, runOutLabel } from "../usage/base/usageSeries.js";

describe("run-out projection helpers", () => {
  const H = 3_600_000;
  it("paces the 5h window on the last hour and longer windows on a full day", () => {
    expect(runOutLookback("five_hour")).toBe(H);
    expect(runOutLookback("seven_day")).toBe(24 * H);
  });
  it("does not warn about a 7d run-out from one busy hour", () => {
    const t0 = new Date(2030, 0, 7, 12, 0).getTime();
    const pts = [{ t: t0 - 25 * H, pct: 30 }, { t: t0 - H, pct: 30 }, { t: t0, pct: 37 }];
    const reset = new Date(t0 + 3 * 24 * H).toISOString();
    expect(projectRunOut(pts, reset, t0, 3 * H).runsOutAt).toBeGreaterThan(0);
    expect(projectRunOut(pts, reset, t0, runOutLookback("seven_day")).runsOutAt).toBe(0);
  });
  it("does not count readings that wobble around the same level as usage", () => {
    const t0 = new Date(2030, 0, 7, 8, 0).getTime();
    const pts = [8, 9, 8, 9, 8, 9, 8, 9, 9].map((pct, i) => ({ t: t0 - (8 - i) * 5 * 60_000, pct }));
    const p = projectRunOut(pts, new Date(t0 + 5 * H).toISOString(), t0, H);
    expect(p.pacePerHour).toBe(1);
    expect(p.runsOutAt).toBe(0);
  });
  it("labels the run-out in local time with the day and distance", () => {
    const now = new Date(2030, 0, 7, 16, 0).getTime();
    expect(runOutLabel(new Date(2030, 0, 7, 18, 30).getTime(), now)).toBe("today 18:30 (in 3h)");
    expect(runOutLabel(new Date(2030, 0, 8, 9, 16).getTime(), now)).toBe("tomorrow 09:16 (in 17h)");
    expect(runOutLabel(new Date(2030, 0, 7, 16, 20).getTime(), now)).toBe("today 16:20 (in 20m)");
    expect(runOutLabel(new Date(2030, 0, 10, 16, 3).getTime(), now)).toMatch(/^Thu, Jan 10 16:03 \(in 3d\)$/);
  });
});
