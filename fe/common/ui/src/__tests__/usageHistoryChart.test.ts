import { describe, it, expect } from "vitest";
import { render, screen, fireEvent } from "@testing-library/svelte";
import UsageHistoryChart from "../usage/UsageHistoryChart.svelte";

// jsdom has no PointerEvent: give fireEvent one that keeps clientX and pointerType
if (!("PointerEvent" in window)) {
  class PE extends MouseEvent {
    pointerId: number;
    pointerType: string;
    constructor(type: string, init: PointerEventInit = {}) {
      super(type, init);
      this.pointerId = init.pointerId ?? 0;
      this.pointerType = init.pointerType ?? "";
    }
  }
  (window as unknown as { PointerEvent: unknown }).PointerEvent = PE;
}

const now = Date.parse("2026-01-10T12:00:00Z");
const H = 3_600_000;
const series = [{ key: "seven_day", resetsAt: "", points: Array.from({ length: 25 }, (_, i) => ({ t: now - (24 - i) * H, pct: i })) }];

describe("UsageHistoryChart", () => {
  it("paints the line by the level each part sits at", () => {
    const { container } = render(UsageHistoryChart, { props: { series, now } });
    expect(screen.getByTestId("usage-chart-line").getAttribute("stroke")).toBe("url(#usage-level-grad)");
    const stops = [...container.querySelectorAll('[data-testid="usage-level-grad"] stop')];
    expect(stops[0].getAttribute("stop-color")).toBe("hsl(142 71% 45%)");
    expect(stops[stops.length - 1].getAttribute("offset")).toBe("1");
    expect(stops[stops.length - 1].getAttribute("stop-color")).toBe("hsl(0 84% 58%)");
  });

  it("shows the value under the pointer as an HTML label", async () => {
    render(UsageHistoryChart, { props: { series, now } });
    const svg = screen.getByRole("img");
    await fireEvent.pointerMove(svg, { clientX: 400, pointerType: "mouse" });
    const label = screen.getByTestId("usage-chart-highlight-label");
    expect(label.textContent).toMatch(/used \d+% · \d+% left/);
    await fireEvent.pointerLeave(svg, { pointerType: "mouse" });
    expect(screen.queryByTestId("usage-chart-highlight-label")).toBeNull();
  });

  it("goes back to the live range from a moved view", async () => {
    render(UsageHistoryChart, { props: { series, now } });
    const svg = screen.getByRole("img");
    await fireEvent.pointerDown(svg, { pointerId: 1, clientX: 300, button: 0, pointerType: "mouse" });
    await fireEvent.pointerMove(svg, { pointerId: 1, clientX: 400, pointerType: "mouse" });
    await fireEvent.pointerUp(svg, { pointerId: 1, clientX: 400, pointerType: "mouse" });
    await fireEvent.click(screen.getByTestId("usage-chart-reset-view"));
    expect(screen.queryByTestId("usage-chart-reset-view")).toBeNull();
  });
});
