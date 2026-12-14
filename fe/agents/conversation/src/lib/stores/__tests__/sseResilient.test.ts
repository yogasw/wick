import { afterEach, describe, expect, it, vi } from "vitest";
import { connectSession } from "../sse";

/* A SharedWorker that exists but never answers must not leave a chat without
   live updates: after a few seconds the session switches to a direct stream. */
describe("connectSession with a silent SharedWorker", () => {
  const made: string[] = [];
  class SilentWorker {
    port = { start() {}, postMessage() {}, close() {}, onmessage: null as unknown };
  }
  class FakeEventSource {
    static CLOSED = 2;
    static OPEN = 1;
    readyState = 0;
    onopen: (() => void) | null = null;
    onerror: (() => void) | null = null;
    constructor(public url: string) { made.push(url); }
    addEventListener() {}
    close() {}
  }

  afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); made.length = 0; });

  it("opens a direct EventSource when the worker stays silent", () => {
    vi.useFakeTimers();
    vi.stubGlobal("SharedWorker", SilentWorker);
    vi.stubGlobal("EventSource", FakeEventSource);
    const stream = connectSession("/base", "s1");
    expect(made).toEqual([]);
    vi.advanceTimersByTime(6100);
    expect(made).toHaveLength(1);
    expect(made[0]).toContain("/base/stream?session=s1");
    stream.close();
  });
});
