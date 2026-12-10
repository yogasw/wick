/* Usage base module: the provider-agnostic types, wire parser and the one
 * client-side usage cache. No Svelte components and nothing app-specific,
 * so TS-only code (API normalisers, other apps, a future provider's UI)
 * imports "@wick-fe/common-ui/usage" without pulling in the component
 * library. The components built on it live one level up (../usage/*.svelte)
 * and the per-app wiring stays in each app. */
export {
  parseSavedResets,
  soonestExpiry,
  expiresSoon,
  showSavedResetsChip,
  savedResetsTooltip,
  usableNowText,
  inCooldown,
  ringTone,
  usageColor,
  usageGradientStops,
  fmtResetDate,
  fmtResetDateTime,
  SAVED_RESET_SOON_DAYS,
} from "./savedResets.js";
export type { SavedResets, SavedResetItem, WireSavedResets, RingTone } from "./savedResets.js";
export { parseUsageHistory, historyRows, historyKeys, historyWindowLabel } from "./usageHistory.js";
export type { UsageHistory, UsageHistoryDay, UsageHistoryWindow, WireUsageHistory } from "./usageHistory.js";
export {
  parseUsageSeries,
  bucketSeries,
  projectRunOut,
  runOutLookback,
  runOutLabel,
  RESOLUTION_STEP_MS,
  RESOLUTION_BUCKETS,
  RESOLUTION_SPAN,
  VIEW_MIN_SPAN,
  VIEW_MAX_SPAN,
  clampView,
  zoomView,
  bucketStep,
  bucketRange,
  timeTicks,
  tickLabel,
  valueAt,
} from "./usageSeries.js";
export type { UsagePoint, UsageSeries, WireUsageSeries, Resolution, UsageBucket, Projection, ChartView } from "./usageSeries.js";
export {
  usageStore,
  loadUsage,
  seedUsage,
  peekUsage,
  glanceFromWire,
  resetUsageStore,
  USAGE_TTL_MS,
} from "./usageStore.js";
export type { UsageGlance, GlanceWindow, WireGlance } from "./usageStore.js";
