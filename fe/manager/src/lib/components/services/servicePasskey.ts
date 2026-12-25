import { APIError } from "@wick-fe/common-api";

/** Only a server-issued challenge for this exact service may open step-up. */
export function servicePasskeyHref(error: unknown, serviceKey: string): string {
  if (!(error instanceof APIError) || error.status !== 428 ||
      !/^[a-z0-9][a-z0-9_-]{0,63}$/.test(serviceKey) ||
      error.sensitiveGate !== `plugin:${serviceKey}`) return "";
  const query = new URLSearchParams({
    gate: error.sensitiveGate,
    next: `/manager/services/${encodeURIComponent(serviceKey)}`,
  });
  return `/auth/passkey/verify?${query}`;
}

const marker = (serviceKey: string) => `wick.manager.passkey-attempt:${serviceKey}`;

/** Do not bounce back to a cancelled step-up when the user returns here. */
export function claimServicePasskeyAutoPrompt(serviceKey: string): boolean {
  try {
    if (window.sessionStorage.getItem(marker(serviceKey))) return false;
    window.sessionStorage.setItem(marker(serviceKey), "1");
    return true;
  } catch {
    // If session storage is disabled, only the explicit Verify action is safe.
    return false;
  }
}

export function clearServicePasskeyAutoPrompt(serviceKey: string): void {
  try {
    window.sessionStorage.removeItem(marker(serviceKey));
  } catch {
    // Storage is optional and never carries a grant or credential.
  }
}

export function openServicePasskey(href: string): void {
  window.location.assign(href);
}
