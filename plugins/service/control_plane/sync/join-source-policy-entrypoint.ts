// No public fetch handler, no key/receipt contents, no grant issuance.
import {WorkerEntrypoint} from 'cloudflare:workers';
import {createJoinSourcePolicy} from './join-source-policy.ts';
import type {JoinSourcePolicyEnv} from './join-source-policy.ts';
export class JoinOwnerPolicy extends WorkerEntrypoint<JoinSourcePolicyEnv>{
 verifyOwner(...args:Parameters<ReturnType<typeof createJoinSourcePolicy>['verifyOwner']>){return createJoinSourcePolicy(this.env).verifyOwner(...args);}
}
export class JoinSourceCustody extends WorkerEntrypoint<JoinSourcePolicyEnv>{
 strategyReady(...args:Parameters<ReturnType<typeof createJoinSourcePolicy>['strategyReady']>){return createJoinSourcePolicy(this.env).strategyReady(...args);}
 verifiedSource(...args:Parameters<ReturnType<typeof createJoinSourcePolicy>['verifiedSource']>){return createJoinSourcePolicy(this.env).verifiedSource(...args);}
}
