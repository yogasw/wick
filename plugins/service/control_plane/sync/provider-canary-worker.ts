// Isolated scheduled-only canary. No public operation route.
import {runProviderCanary} from "./provider-canary.ts";
import type {CanaryEnv} from "./provider-canary.ts";

interface Env extends CanaryEnv {
  CANARY_RUN_ID?: string,
  CANARY_SCHEDULED_MINUTE?: string,
}
export default {
  fetch() { return new Response("Not found",{status:404}); },
  async scheduled(event: {scheduledTime:number}, env:Env) {
    // Both trusted values must be set by the operator on the temporary
    // reviewed version. A persistent run claim prevents repeat executions.
    if (!env.CANARY_RUN_ID || !/^\d{13}$/u.test(env.CANARY_SCHEDULED_MINUTE ?? "")) return;
    const expected = Number(env.CANARY_SCHEDULED_MINUTE);
    if (!Number.isSafeInteger(expected) || expected % 60_000 !== 0 ||
        Math.floor(event.scheduledTime / 60_000) * 60_000 !== expected ||
        Math.abs(Date.now() - expected) > 15 * 60_000) return;
    const outcome = await runProviderCanary(env,env.CANARY_RUN_ID,{signal:AbortSignal.timeout(12*60_000)});
    console.log(JSON.stringify({providerCanary:outcome}));
  },
};
