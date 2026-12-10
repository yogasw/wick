import { apiGetE, apiPostE } from "@wick-fe/common-api";
import {
  parseSavedResets,
  parseUsageHistory,
  parseUsageSeries,
  type SavedResets,
  type UsageSeries,
  type WireUsageSeries,
  type UsageHistory,
  type WireSavedResets,
  type WireUsageHistory,
} from "@wick-fe/common-ui/usage";

/* Mirrors internal/tools/agents/api_composer_usage.go — GET
   /api/composer/usage. Backs the `/usage` popover: the session provider's
   account + rate-limit windows, read from the account's usage file (opening
   the popover costs an upstream request only for an account with no file). */
export type ComposerUsageWindow = {
  key: string;
  utilization: number;
  resetsAt: string;
  /* When the PROVIDER observed this figure, empty when that is the
     moment we asked. Codex publishes its limits only while it runs, so
     its numbers can be hours old and must be dated rather than shown
     under "last check just now". */
  observedAt?: string;
};

/* One account of a multi-account instance (omp's credential pool,
   opencode's account folders), with its own windows out of the same
   cached probe. `current` marks the account this session runs on. */
export type ComposerUsageAccount = {
  id: string;
  label: string;
  provider: string;
  email: string;
  plan: string;
  status: string; // active | disabled
  windows: ComposerUsageWindow[];
  error: string;
  /* The login's provider reports no usage (API key, Copilot) — not a failure. */
  noUsage: boolean;
  current: boolean;
};

export type ComposerUsage = {
  provider: string;
  /* supported=false means wick cannot read limits for this provider
     type at all (gemini, wick). `reason` says so in words. Not an
     error. Codex IS supported despite having no usage endpoint — its
     limits are read from the journal each turn writes. */
  supported: boolean;
  reason: string;
  account: {
    connected: boolean;
    email: string;
    plan: string;
    org: string;
    authMethod: string;
    expiresAt: string;
    /* Extra account rows the provider knows (seat tier, ...). */
    details: { label: string; value: string; hint: string }[];
  } | null;
  windows: ComposerUsageWindow[];
  error: string;
  pending: boolean;
  checking: boolean;
  fetchedAt: string;
  ageS: number;
  nextS: number;
  /* canManage gates the Re-check button — forcing a probe is a manage
     grant, reading the cached number is not. */
  canManage: boolean;
  /* Empty for single-account instances. */
  accounts: ComposerUsageAccount[];
  /* Who picks the account on Auto: "omp" | "wick"; "" when pinned. */
  rotation: string;
  /* Saved rate-limit resets (shared model); null = section hidden. */
  savedResets?: SavedResets | null;
  /* Recorded usage limit history per day; null = section hidden. */
  history?: UsageHistory | null;
  /* Every recorded reading per window (chart + run-out projection); [] = per-day history only. */
  series?: UsageSeries[];
};

type WireWindow = { key?: string; utilization?: number; resets_at?: string; observed_at?: string };

type WireComposerUsage = {
  provider?: string;
  supported?: boolean;
  reason?: string;
  account?: {
    connected?: boolean; email?: string; plan?: string; org?: string;
    auth_method?: string; expires_at?: string;
    details?: { label?: string; value?: string; hint?: string }[] | null;
  } | null;
  windows?: { key?: string; utilization?: number; resets_at?: string; observed_at?: string }[] | null;
  error?: string;
  pending?: boolean;
  checking?: boolean;
  fetched_at?: string;
  age_s?: number;
  next_s?: number;
  can_manage?: boolean;
  accounts?: {
    id?: string; label?: string; provider?: string; email?: string; plan?: string;
    status?: string; windows?: WireWindow[] | null; error?: string; no_usage?: boolean; current?: boolean;
  }[] | null;
  rotation?: string;
  saved_resets?: WireSavedResets | null;
  usage_history?: WireUsageHistory | null;
  usage_series?: WireUsageSeries[] | null;
};

function normalizeWindows(ws: WireWindow[] | null | undefined): ComposerUsageWindow[] {
  return (ws ?? []).map((x) => ({
    key: x.key ?? "",
    utilization: x.utilization ?? 0,
    resetsAt: x.resets_at ?? "",
    observedAt: x.observed_at ?? "",
  }));
}

export function normalizeComposerUsage(w: WireComposerUsage): ComposerUsage {
  return {
    provider: w.provider ?? "",
    supported: w.supported ?? false,
    reason: w.reason ?? "",
    account: w.account
      ? {
          connected: w.account.connected ?? false,
          email: w.account.email ?? "",
          plan: w.account.plan ?? "",
          org: w.account.org ?? "",
          authMethod: w.account.auth_method ?? "",
          expiresAt: w.account.expires_at ?? "",
          details: (w.account.details ?? [])
            .filter((d) => d.label && d.value)
            .map((d) => ({ label: d.label ?? "", value: d.value ?? "", hint: d.hint ?? "" })),
        }
      : null,
    windows: normalizeWindows(w.windows),
    error: w.error ?? "",
    pending: w.pending ?? false,
    checking: w.checking ?? false,
    fetchedAt: w.fetched_at ?? "",
    ageS: w.age_s ?? 0,
    nextS: w.next_s ?? 0,
    canManage: w.can_manage ?? false,
    accounts: (w.accounts ?? []).map((a) => ({
      id: a.id ?? "",
      label: a.label ?? "",
      provider: a.provider ?? "",
      email: a.email ?? "",
      plan: a.plan ?? "",
      status: a.status ?? "active",
      windows: normalizeWindows(a.windows),
      error: a.error ?? "",
      noUsage: a.no_usage ?? false,
      current: a.current ?? false,
    })),
    rotation: w.rotation ?? "",
    savedResets: parseSavedResets(w.saved_resets),
    history: parseUsageHistory(w.usage_history),
    series: parseUsageSeries(w.usage_series),
  };
}

/* UsageRefresh mirrors ComposerUsageRefreshResponse. accepted=false is
   NOT an error: the server's cache declined because a probe now would
   land inside a cooldown (its own 10s floor, or a Retry-After the
   upstream asked for). waitS says how long, which is what the popover
   shows instead of a dead button. */
export type UsageRefresh = { accepted: boolean; checking: boolean; waitS: number; supported: boolean };

export const refreshComposerUsage = (base: string, provider: string) =>
  apiPostE<{ accepted?: boolean; checking?: boolean; wait_s?: number; supported?: boolean }>(
    `${base}/api/composer/usage/refresh?provider=${encodeURIComponent(provider)}`,
    {},
  );

export function normalizeUsageRefresh(w: {
  accepted?: boolean; checking?: boolean; wait_s?: number; supported?: boolean;
}): UsageRefresh {
  return {
    accepted: w?.accepted ?? false,
    checking: w?.checking ?? false,
    waitS: w?.wait_s ?? 0,
    supported: w?.supported ?? false,
  };
}

/* model is the session's model pin; the server uses it only to mark which
   account row this session runs on. opened=true marks the read that comes
   from opening a panel: the server then probes once if the account has no
   usage file yet. Polls leave it off. */
export const getComposerUsage = (base: string, provider: string, model = "", opened = false) =>
  apiGetE<WireComposerUsage>(
    `${base}/api/composer/usage?provider=${encodeURIComponent(provider)}${model ? `&model=${encodeURIComponent(model)}` : ""}${opened ? "&open=1" : ""}`,
  );
