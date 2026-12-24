// Offline phase-one consolidation. Preserve the deployed physical authority
// and its namespace; *add* four logical DO classes. Move only stateless
// owner-policy, ciphertext reader and metadata functions in this phase.
// Full consolidation of stateful/secret workers requires a separate
// verified namespace/key migration and is deliberately not executed here.
import {compactProviderPlan} from './logical-compact-provider-plan.ts';
import type {CompactNames} from './logical-compact-provider-plan.ts';
export type ExistingNames=CompactNames&{chunkOwner:string,envelopeOwner:string,reader:string,metadata:string,keyEnvelope:string,kms:string,commandSigner:string,legacyPasskey:string};
export function noNewWorkerPlan(graph:string,workspace:string,names:ExistingNames,bucket:string,temporaryBucket:string,authorityMigrationTag:string){
 const all=Object.entries(names).filter(([k])=>k!=='baselineAuthority').map(([,v])=>v);
 if(names.baselineAuthority!==names.authority||new Set(all).size!==all.length||!temporaryBucket||temporaryBucket===bucket||!authorityMigrationTag)throw Error('invalid existing graph or migration tag');
 const alias='baseline-alias-offline-only';if(all.includes(alias))throw Error('reserved alias');
 const base=compactProviderPlan(graph,workspace,{gate:names.gate,authority:names.authority,signer:names.signer,storage:names.storage,baselineAuthority:alias,baselineOwner:names.baselineOwner,ownerStepup:names.ownerStepup},bucket);
 for(const w of base.workers)w.services=w.services.map(s=>s.service===alias?{...s,service:names.authority}:s);
 base.names=names;
 const [control,signer,storage]=base.workers;
 const bindings=[
  {binding:'CHUNK_POLICY_MANAGER',service:names.authority,entrypoint:'ChunkPolicyManager'},
  {binding:'KEY_ENVELOPE_POLICY_MANAGER',service:names.keyEnvelope,entrypoint:'KeyEnvelopePolicyManager'},
 ];
 const newControl={...control,newWorker:false,main:'sync/consolidated-control-entrypoint.ts',services:[...control.services,...bindings],requiredVars:[...control.requiredVars,'CHUNK_OWNER_POLICY_ENABLED','KEY_ENVELOPE_OWNER_POLICY_ENABLED'],additiveMigration:{old_tag:authorityMigrationTag,new_tag:'logical-join-additive-v1',new_sqlite_classes:control.durables.map(d=>d.class_name)},keepPhysicalClass:'ChunkProgressRegistry'};
 const newStorage={...storage,services:[...storage.services,{binding:'CHUNK_READ_LEASE_VERIFIER',service:names.authority,entrypoint:'ChunkReadLeaseVerifier'}],vars:{...storage.vars,METADATA_BUCKET_NAME:bucket,TEMPORARY_METADATA_BUCKET_NAME:temporaryBucket},r2:[...storage.r2,{binding:'METADATA_BUCKET',bucket_name:bucket},{binding:'TEMPORARY_METADATA_BUCKET',bucket_name:temporaryBucket}]};
 // These named RPC rebindings preserve current access/policy. Do not retire
 // the old worker until readbacks, tests and rollback window are complete.
 const rebind=[
  {worker:names.authority,binding:'CHUNK_READER',from:names.reader,to:names.storage,entrypoint:'PrivateChunkReader'},
  {worker:names.gate,binding:'STORAGE_METADATA',from:names.metadata,to:names.storage,entrypoint:'StorageMetadata'},
  {worker:names.ownerStepup,binding:'CHUNK_OWNER_POLICY',from:names.chunkOwner,to:names.authority,entrypoint:'ChunkOwnerPolicyManager'},
  {worker:names.ownerStepup,binding:'KEY_ENVELOPE_OWNER_POLICY',from:names.envelopeOwner,to:names.authority,entrypoint:'KeyEnvelopeOwnerPolicy'}
 ];
 return {...base,status:'phase-one-default-off-no-new-workers',workers:[newControl,signer,newStorage],rebind,retireAfterVerification:[names.reader,names.metadata,names.chunkOwner,names.envelopeOwner],
  remainingMigrationGates:[
   {worker:names.keyEnvelope,class:'KeyEnvelopeRegistry',reason:'Transfer namespace preserving envelope indexes and revocations.'},
   {worker:names.ownerStepup,class:'OwnerPolicyStepUpState',reason:'Preserve one-use owner approval and exact baseline policy records.'},
   {worker:names.kms,class:'ApprovalState',reason:'Preserve approved/revoked nodes and key lifecycle.'},
   {worker:names.legacyPasskey,class:'GatePasskeys',reason:'Preserve WebAuthn credentials, counters and legacy RP; independently review original deployed class.'},
   {worker:names.signer,secret:'CHUNK_RECEIPT_PRIVATE_JWK',reason:'Verify existing recovery custody and receipt key pin before migration.'},
   {worker:names.baselineOwner,secret:'BASELINE_POLICY_SIGNING_PRIVATE_JWK',reason:'Never rotate source baseline trust root implicitly.'},
   {worker:names.commandSigner,secret:'COMMAND_SIGNING_JWK',reason:'Preserve command signing public pin; verify key custody first.'}
  ],
  finalTarget:{gate:names.gate,control:names.authority,storage:names.storage},
  prohibited:['delete Durable Object class','reset Registry or passkeys','copy unknown/unencrypted secret','enable Join before two-device proof','delete old Workers before rollback/readback validation']};
}
