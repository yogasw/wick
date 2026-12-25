// Integrate this named export into the *original* legacy worker, preserving
// its existing GatePasskeys DO class, migration and namespace. No routes,
// raw credential access or alternate counter.
import {WorkerEntrypoint} from "cloudflare:workers";
import {createLegacyGatePasskeyPolicy} from "./legacy-gate-passkey-policy.ts";
import type {LegacyGateOwnerEnv} from "./legacy-gate-passkey-policy.ts";
interface Env extends LegacyGateOwnerEnv { PASSKEY_STORE?:DurableObjectNamespace }
export class LegacyGatePasskeyPolicyVerifier extends WorkerEntrypoint<Env>{
  begin(...args:Parameters<ReturnType<typeof createLegacyGatePasskeyPolicy>["begin"]>){return createLegacyGatePasskeyPolicy(this.env).begin(...args);}
  finish(...args:Parameters<ReturnType<typeof createLegacyGatePasskeyPolicy>["finish"]>){return createLegacyGatePasskeyPolicy(this.env).finish(...args);}
  beginJoin(...args:Parameters<ReturnType<typeof createLegacyGatePasskeyPolicy>["beginJoin"]>){return createLegacyGatePasskeyPolicy(this.env).beginJoin(...args);}
  beginKMS(...args:Parameters<ReturnType<typeof createLegacyGatePasskeyPolicy>["beginKMS"]>){return createLegacyGatePasskeyPolicy(this.env).beginKMS(...args);}
  finishKMS(...args:Parameters<ReturnType<typeof createLegacyGatePasskeyPolicy>["finishKMS"]>){return createLegacyGatePasskeyPolicy(this.env).finishKMS(...args);}
  beginMapping(...args:Parameters<ReturnType<typeof createLegacyGatePasskeyPolicy>["beginMapping"]>){return createLegacyGatePasskeyPolicy(this.env).beginMapping(...args);}
  finishMapping(...args:Parameters<ReturnType<typeof createLegacyGatePasskeyPolicy>["finishMapping"]>){return createLegacyGatePasskeyPolicy(this.env).finishMapping(...args);}
  finishJoin(...args:Parameters<ReturnType<typeof createLegacyGatePasskeyPolicy>["finishJoin"]>){return createLegacyGatePasskeyPolicy(this.env).finishJoin(...args);}
}
