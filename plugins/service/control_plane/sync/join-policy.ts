// Join policy: the ONE place that decides how long a device Join stays
// authorized and when it may resume without the owner. Worker, Security,
// signer and authority callers import these values instead of local caps.
//
// Rule: an owner-approved Join stays authorized until it completes or the
// owner revokes it. It only lapses after JOIN_NO_PROGRESS_MS without any
// recorded progress. Inside the owner-chosen auto-approve window an expired
// signed step (ticket, source trust) is renewed automatically; outside it the
// owner approves again with a passkey.

/** No-progress limit: a Join with no recorded progress for 24h lapses. */
export const JOIN_NO_PROGRESS_MS = 24 * 60 * 60_000;
/** Lifetime of one signed Join step (ticket, decision, source trust). */
export const JOIN_STEP_TTL_MS = JOIN_NO_PROGRESS_MS;
/** Interactive passkey ceremony window (challenge → assertion). */
export const JOIN_CEREMONY_MS = 5 * 60_000;
/** Edge clock skew tolerated on ceremony-bound intents. */
export const JOIN_CLOCK_SKEW_MS = 2_000;

export const joinAutoApproveWindows = ['1h', '24h', 'until-join-done'] as const;
export type JoinAutoApproveWindow = typeof joinAutoApproveWindows[number];
export const isJoinAutoApproveWindow = (v: unknown): v is JoinAutoApproveWindow =>
  joinAutoApproveWindows.some((w) => w === v);
/** Absolute end of the auto-approve window; null = until the Join completes. */
export function joinAutoApproveUntil(window: JoinAutoApproveWindow, approvedAt: number): number | null {
  if (window === '1h') return approvedAt + 60 * 60_000;
  if (window === '24h') return approvedAt + 24 * 60 * 60_000;
  return null;
}
/** Expiry for a newly signed Join step issued at `now`. */
export const joinStepExpiry = (now: number) => now + JOIN_STEP_TTL_MS;
/** True when a signed step's lifetime is within policy (not longer than one step). */
export const joinStepLifetimeOK = (issuedAt: number, expiresAt: number) =>
  Number.isSafeInteger(issuedAt) && Number.isSafeInteger(expiresAt) && expiresAt > issuedAt &&
  expiresAt - issuedAt <= JOIN_STEP_TTL_MS;
/** True when an absolute expiry is in the future and within one step from now. */
export const joinStepExpiryOK = (expiresAt: number, now: number) =>
  Number.isSafeInteger(expiresAt) && expiresAt > now && expiresAt <= now + JOIN_STEP_TTL_MS;
/** Ceremony-bound intent expiry check (passkey challenge lifetime + skew). */
export const joinCeremonyExpiryOK = (expiresAt: number, now: number) =>
  Number.isSafeInteger(expiresAt) && expiresAt > now && expiresAt <= now + JOIN_CEREMONY_MS + JOIN_CLOCK_SKEW_MS;

/** Durable owner grant recorded when the owner approves a Join with a window. */
export type JoinAutoApproveGrant = {
  ticketHash: string;
  window: JoinAutoApproveWindow;
  approvedAt: number;
  until: number | null;
  lastProgressAt: number;
  revokedAt: number | null;
  completedAt: number | null;
};
/** Specific reasons shown in Gate when an automatic Join step is refused. */
export type JoinAutoDenyReason =
  | 'join_auto_not_approved'
  | 'join_auto_revoked'
  | 'join_auto_completed'
  | 'join_auto_window_ended'
  | 'join_no_progress_24h'
  | 'join_auto_ticket_mismatch';
/** Evaluates whether an expired Join step may be renewed without the owner. */
export function joinAutoResumeDecision(
  g: JoinAutoApproveGrant | undefined | null,
  ticketHash: string,
  now: number
): { ok: true } | { ok: false; reason: JoinAutoDenyReason } {
  if (!g) return { ok: false, reason: 'join_auto_not_approved' };
  if (g.ticketHash !== ticketHash) return { ok: false, reason: 'join_auto_ticket_mismatch' };
  if (g.revokedAt !== null) return { ok: false, reason: 'join_auto_revoked' };
  if (g.completedAt !== null) return { ok: false, reason: 'join_auto_completed' };
  if (g.until !== null && now >= g.until) return { ok: false, reason: 'join_auto_window_ended' };
  if (now - g.lastProgressAt >= JOIN_NO_PROGRESS_MS) return { ok: false, reason: 'join_no_progress_24h' };
  return { ok: true };
}
/** Gate labels for every Join deny reason introduced by this policy. */
export const joinDenyLabels: Record<JoinAutoDenyReason | 'join_resume_unavailable' | 'join_passkey_required', string> = {
  join_auto_not_approved: 'Join needs owner approval (no auto-approve window)',
  join_auto_revoked: 'Join was revoked by the owner',
  join_auto_completed: 'Join already completed',
  join_auto_window_ended: 'Auto-approve window ended — approve again to continue',
  join_no_progress_24h: 'Join made no progress for 24h — approve again to continue',
  join_auto_ticket_mismatch: 'Auto-approve grant belongs to a different Join',
  join_resume_unavailable: 'Join cannot resume yet (source or recipient not ready)',
  join_passkey_required: 'Owner passkey required for this Join step'
};
