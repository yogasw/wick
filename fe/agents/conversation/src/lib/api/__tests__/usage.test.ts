import { describe, it, expect } from "vitest";
import { normalizeComposerUsage, normalizeUsageRefresh } from "../usage.js";

describe("normalizeComposerUsage", () => {
  it("maps per-account rows and the rotation owner", () => {
    const got = normalizeComposerUsage({
      rotation: "wick",
      accounts: [{ id: "a2/openai", label: "Account a2", provider: "openai", no_usage: false, current: true,
        windows: [{ key: "five_hour", utilization: 7, resets_at: "2026-10-01T00:00:00Z" }] }, { id: "main/openrouter", no_usage: true }],
    });
    expect(got.rotation).toBe("wick");
    expect(got.accounts[0]).toMatchObject({ id: "a2/openai", current: true, status: "active", email: "", error: "" });
    expect(got.accounts[0].windows[0]).toEqual({ key: "five_hour", utilization: 7, resetsAt: "2026-10-01T00:00:00Z", observedAt: "" });
    expect(got.accounts[1]).toMatchObject({ noUsage: true, windows: [] });
    expect(normalizeComposerUsage({}).accounts).toEqual([]);
  });

  it("maps the account's detail rows and drops empty ones", () => {
    const got = normalizeComposerUsage({
      account: {
        connected: true,
        details: [{ label: "Seat", value: "Premium", hint: "team_tier_1" }, { label: "Extra usage", value: "" }],
      },
    });
    expect(got.account?.details).toEqual([{ label: "Seat", value: "Premium", hint: "team_tier_1" }]);
    expect(normalizeComposerUsage({ account: { connected: true } }).account?.details).toEqual([]);
  });

  it("maps a supported provider's windows and cache provenance", () => {
    const got = normalizeComposerUsage({
      provider: "claude/enginer",
      supported: true,
      account: { connected: true, email: "dev@abc.com", plan: "Claude team" },
      windows: [{ key: "five_hour", utilization: 23, resets_at: "2030-01-01T00:00:00Z" }],
      fetched_at: "2026-09-13T00:00:00Z",
      age_s: 5,
      next_s: 55,
      can_manage: true,
    });

    expect(got.supported).toBe(true);
    expect(got.account?.email).toBe("dev@abc.com");
    expect(got.windows).toHaveLength(1);
    expect(got.windows[0].resetsAt).toBe("2030-01-01T00:00:00Z");
    // The reading is cached and shared, so its age rides along.
    expect(got.ageS).toBe(5);
    expect(got.nextS).toBe(55);
  });

  // The case this command had to get right: a provider type with no usage
  // API is not an error and must not render as 0% used.
  it("carries an unsupported provider's reason through", () => {
    const got = normalizeComposerUsage({
      provider: "codex/codex",
      supported: false,
      reason: "codex does not report usage limits",
    });
    expect(got.supported).toBe(false);
    expect(got.reason).toBe("codex does not report usage limits");
    expect(got.windows).toEqual([]);
    expect(got.error).toBe("");
  });

  it("defaults every field when the payload is empty", () => {
    const got = normalizeComposerUsage({});
    expect(got.supported).toBe(false);
    expect(got.account).toBeNull();
    expect(got.windows).toEqual([]);
    expect(got.canManage).toBe(false);
  });
});

describe("normalizeUsageRefresh", () => {
  it("reports an accepted re-check", () => {
    const got = normalizeUsageRefresh({ accepted: true, checking: true, supported: true });
    expect(got.accepted).toBe(true);
    expect(got.waitS).toBe(0);
  });

  // A refusal is information, not a failure: the cache declined because a
  // probe now would land inside a cooldown, and says for how long.
  it("carries the wait when the server declines", () => {
    const got = normalizeUsageRefresh({ accepted: false, supported: true, wait_s: 240 });
    expect(got.accepted).toBe(false);
    expect(got.waitS).toBe(240);
  });

  it("defaults to a refusal when the payload is empty", () => {
    expect(normalizeUsageRefresh({})).toEqual({ accepted: false, checking: false, waitS: 0, supported: false });
  });
});
