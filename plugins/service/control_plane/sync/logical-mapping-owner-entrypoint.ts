import {WorkerEntrypoint} from 'cloudflare:workers';
import {signMappingApproval} from './logical-mapping-owner-signer.ts';
import type {LogicalMappingSignerEnv} from './logical-mapping-owner-signer.ts';
// Bind only to the legacy passkey coordinator. No generic public signing RPC.
export class LogicalMappingOwnerSigner extends WorkerEntrypoint<LogicalMappingSignerEnv>{sign(p:unknown,proof:unknown,nonce:unknown){return signMappingApproval(p,proof,nonce,this.env);}}
