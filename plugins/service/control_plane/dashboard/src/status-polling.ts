// Only status reads use this scheduler. Authorization and mutation results
// remain uncached and require their existing server-side proof checks.

/** Automatic reads must not spend requests from hidden or offline tabs. */
export const ACTIVE_STATUS_POLL_MS = 30_000;
export const ACTIVE_STATUS_WINDOW_MS = 10 * 60_000;

export function canAutoPoll(): boolean {
  return typeof document !== 'undefined' && !document.hidden && navigator.onLine !== false;
}

/** Bound exponential backoff, even after extended provider unavailability. */
export function pollDelay(base: number, failures: number): number {
  return Math.min(15 * 60_000, base * 2 ** Math.min(4, failures));
}

/** Schedule one read at a time; false or rejection backs off without retrying a mutation. */
export function startStatusPolling(
  read: () => Promise<boolean | void>,
  interval: () => number,
  eligible: () => boolean = () => true,
): () => void {
  let disposed = false;
  let running = false;
  let failures = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let nextAt = 0;

  const schedule = () => {
    clearTimeout(timer);
    if (disposed || running || !canAutoPoll()) return;
    timer = setTimeout(() => void run(), Math.max(0, nextAt - Date.now()));
  };
  const run = async () => {
    if (disposed || running || !canAutoPoll()) return;
    running = true;
    try {
      if (eligible()) {
        const result = await read();
        failures = result === false ? failures + 1 : 0;
      }
    } catch {
      failures++;
    } finally {
      running = false;
      nextAt = Date.now() + pollDelay(interval(), failures);
      schedule();
    }
  };

  const visibility = () => {
    if (canAutoPoll()) schedule();
    else clearTimeout(timer);
  };
  const reconnect = () => {
    // Do not reset the outstanding failure delay on network changes.
    if (failures === 0) nextAt = 0;
    visibility();
  };

  document.addEventListener('visibilitychange', visibility);
  window.addEventListener('online', reconnect);
  window.addEventListener('offline', visibility);
  schedule();
  return () => {
    disposed = true;
    clearTimeout(timer);
    document.removeEventListener('visibilitychange', visibility);
    window.removeEventListener('online', reconnect);
    window.removeEventListener('offline', visibility);
  };
}

// Check once on entry, then poll only when the panel reports actual progress.
// A stalled operation cannot consume requests indefinitely. Manual Refresh
// remains available even after this bounded automatic window has elapsed.
export function startActiveStatusPolling(
  read: () => Promise<boolean | void>,
  active: () => boolean,
  initialEligible: () => boolean = () => true,
): () => void {
  let initial = true;
  let activeSince: number | null = null;
  return startStatusPolling(async () => {
    initial = false;
    return read();
  }, () => ACTIVE_STATUS_POLL_MS, () => {
    if (initial) return initialEligible();
    if (!active()) return false;
    // Keep the original deadline across temporary inactivity, route changes,
    // visibility and reconnect. Never restart a stalled window on the clock.
    activeSince ??= Date.now();
    return Date.now() - activeSince < ACTIVE_STATUS_WINDOW_MS;
  });
}
