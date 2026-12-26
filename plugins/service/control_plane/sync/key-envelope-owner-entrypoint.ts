import {WorkerEntrypoint} from "cloudflare:workers";
import {mutateKeyEnvelopePolicy} from "./key-envelope-owner-policy.ts";
import type {KeyEnvelopeOwnerEnv} from "./key-envelope-owner-policy.ts";
// Bind only to the reviewed Gate passkey-verified owner adapter.
export class KeyEnvelopeOwnerPolicy extends WorkerEntrypoint<KeyEnvelopeOwnerEnv>{
  initialApproved(proposal:unknown,proof:unknown){return mutateKeyEnvelopePolicy(proposal,proof,this.env,{initialReadback:true});}
  mutate(proposal:unknown,proof:unknown){return mutateKeyEnvelopePolicy(proposal,proof,this.env);}
}
