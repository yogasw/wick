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
