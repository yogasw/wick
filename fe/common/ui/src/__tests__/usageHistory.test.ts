import { describe, it, expect } from "vitest";
import { render, screen, fireEvent } from "@testing-library/svelte";
import { parseUsageHistory, historyRows, historyKeys } from "../usage/base/usageHistory.js";
import UsageHistorySection from "../usage/UsageHistorySection.svelte";

const wire = {
  day_start_hour: 6,
  days: [
    { start: "2026-01-09T23:00:00Z", readings: 4, windows: [{ key: "seven_day", used: 13, last: 13, max: 13 }, { key: "five_hour", used: 40, last: 5, max: 30, resets: 2 }] },
    { start: "2026-01-10T23:00:00Z", readings: 6, windows: [{ key: "seven_day", used: 33, last: 46, max: 46 }] },
  ],
};

describe("usage history", () => {
  it("parses the wire form and returns null when empty", () => {
    expect(parseUsageHistory(null)).toBeNull();
    expect(parseUsageHistory({ days: [] })).toBeNull();
    const h = parseUsageHistory(wire)!;
    expect(h.dayStartHour).toBe(6);
    expect(h.days[1].windows[0]).toEqual({ key: "seven_day", used: 33, last: 46, max: 46, resets: 0 });
  });

  it("lists weekly first and rows newest first", () => {
    const h = parseUsageHistory(wire);
    expect(historyKeys(h)).toEqual(["seven_day", "five_hour"]);
    const rows = historyRows(h, "seven_day");
    expect(rows.map((r) => r.used)).toEqual([33, 13]);
    expect(historyRows(h, "five_hour")).toHaveLength(1);
  });

  it("renders the weekly rows with a total and switches window", async () => {
    render(UsageHistorySection, { props: { history: parseUsageHistory(wire) } });
    expect(screen.getByTestId("usage-history-section")).toBeTruthy();
    expect(screen.getByText("+33%")).toBeTruthy();
    expect(screen.getByText("total +46%")).toBeTruthy();
    const keys = screen.getAllByTestId("usage-history-key");
    await fireEvent.click(keys[1]);
    expect(screen.getByText("total +40%")).toBeTruthy();
  });

  it("renders nothing without history", () => {
    render(UsageHistorySection, { props: { history: null } });
    expect(screen.queryByTestId("usage-history-section")).toBeNull();
  });
});
