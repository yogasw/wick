// Offline review only. Reuse the exact three existing deployed Workers and
// all Durable Object namespaces. No new account resources or secrets, no
// deploy, no flag activation. Existing matching bindings are idempotent;
// mismatched names/types are an explicit conflict, never overwritten.
import type {LiveWorker,ThreeWorkerNames,LiveBinding} from './three-worker-plan.ts';
export function r2JoinExistingWorkers(names:ThreeWorkerNames,workers:LiveWorker[]){
 const all=[names.gate,names.security,names.storage];
 if(new Set(all).size!==3||new Set(workers.map(w=>w.name)).size!==workers.length||!all.every(n=>workers.some(w=>w.name===n)))throw Error('existing three-worker graph required');
 const get=(n:string)=>workers.find(w=>w.name===n)!;
 if(get(names.security).publicRoutes||get(names.storage).publicRoutes||get(names.gate).bindings.some(b=>b.type==='secret_text'||b.type==='r2_bucket')||get(names.security).bindings.some(b=>b.type==='r2_bucket'))throw Error('invalid security boundary');
 const additions:Record<string,LiveBinding[]>={
  [names.gate]:[
   {name:'JOIN_R2_ENVELOPE',type:'service',service:names.security,entrypoint:'PrivateJoinR2Envelope'},
   {name:'JOIN_R2_CHUNK_READER',type:'service',service:names.security,entrypoint:'JoinR2ChunkReader'},
   {name:'JOIN_R2_RESTORE_OWNER',type:'service',service:names.security,entrypoint:'PrivateJoinR2RestoreOwner'},
   {name:'JOIN_R2_SOURCE_EVIDENCE',type:'service',service:names.security,entrypoint:'JoinBaselineEvidence'},
   {name:'GATE_JOIN_R2_RESTORE_ENABLED',type:'plain_text',text:'false'},
   {name:'GATE_LOGICAL_MATCH_ENABLED',type:'plain_text',text:'false'},
  ],
  [names.security]:[
   {name:'JOIN_R2_RESTORE_ACCESS',type:'service',service:names.security,entrypoint:'PrivateJoinR2RestoreAccess'},
   {name:'JOIN_R2_CHUNK_EVIDENCE',type:'service',service:names.security,entrypoint:'JoinR2ChunkEvidence'},
   {name:'LOGICAL_MATCH_HEADS',type:'service',service:names.security,entrypoint:'LogicalMatchHeads'},
   {name:'JOIN_R2_RESTORE_ENABLED',type:'plain_text',text:'false'},
   {name:'LOGICAL_MATCH_ENABLED',type:'plain_text',text:'false'},
  ],
  [names.storage]:[],
 };
 const added=workers.map(w=>{
  const next=[...w.bindings];
  for(const b of additions[w.name]??[]){
   const old=next.find(x=>x.name===b.name);
   if(old&&JSON.stringify(old)!==JSON.stringify(b))throw Error('existing binding differs: '+w.name+'/'+b.name);
   if(!old)next.push(b);
  }
  return {...w,bindings:next};
 });
 // These are required pre-existing security bindings, not newly generated
 // namespaces or secrets. Missing means block deployment.
 const required=['JOIN_REGISTRY','CHUNK_PROGRESS','LOGICAL_SYNC','LOGICAL_MAPPING_REGISTRY','OWNER_POLICY_STEPUP_STATE','JOIN_INVITATION_AUTHORIZATION','JOIN_SOURCE_BASELINE_EVIDENCE','SYNC_NODE_IDENTITY','JOIN_SIGNING_JWK'];
 const missing=required.filter(n=>!get(names.security).bindings.some(b=>b.name===n));
 return {workers:added,missing,ready:false,validationRequired:['private provider R2 restore','native protected scratch/import','owner passkey exact restore','two-device current data attestation','rollback readback']};
}
