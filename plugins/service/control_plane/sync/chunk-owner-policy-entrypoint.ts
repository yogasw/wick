import {WorkerEntrypoint} from "cloudflare:workers";
import {mutateChunkOwnerPolicy} from "./chunk-owner-policy.ts";
import type {ChunkOwnerPolicyEnv} from "./chunk-owner-policy.ts";
// Only an independently reviewed, passkey-verified owner Gate adapter may
// possess this service binding. No public fetch handler.
export class ChunkOwnerPolicyManager extends WorkerEntrypoint<ChunkOwnerPolicyEnv>{
  initialApproved(proposal:unknown,proof:unknown){return mutateChunkOwnerPolicy(proposal,proof,this.env,{initialReadback:true});}
  mutate(proposal:unknown,proof:unknown){return mutateChunkOwnerPolicy(proposal,proof,this.env);}
}
