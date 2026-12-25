// Offline composition of the reviewed logical capabilities. One new private
// authority, with the existing private signing and R2 workers reused.
// Generates no keys, calls no account API and never enables Join.
import {logicalProviderPlan} from './logical-provider-plan.ts';
export type CompactNames={gate:string,baselineAuthority:string,baselineOwner:string,ownerStepup:string,authority:string,signer:string,storage:string};
const valid=(v:string)=>/^[a-z0-9][a-z0-9_-]{0,62}$/u.test(v);
const sourceRoles=new Set(['source-policy','join','mapping','policy','delivery']);
const signingRoles=new Set(['mapping-owner','receipt','permit','cohort']);
export function compactProviderPlan(graph:string,workspace:string,names:CompactNames,bucket:string){
 if(!/^[A-Za-z0-9_-]{1,64}$/u.test(workspace)||!valid(bucket)||Object.values(names).some(n=>!valid(n))||new Set(Object.values(names)).size!==7)throw Error('invalid compact graph identity');
 const reviewed=logicalProviderPlan(graph),prefix='wick-cp-logical-lab-';
 const role=(n:string)=>{if(!n.startsWith(prefix))throw Error('unexpected role');return n.slice(prefix.length);};
 const target=(r:string)=>sourceRoles.has(r)?names.authority:signingRoles.has(r)?names.signer:r==='storage'?names.storage:r==='gate'?names.gate:r==='baseline-authority'?names.baselineAuthority:r==='baseline-owner'?names.baselineOwner:r==='owner-stepup'?names.ownerStepup:(()=>{throw Error('unknown role')})();
 type Binding={binding:string,service:string,entrypoint:string};
 const remap=(s:Binding)=>({...s,service:target(role(s.service))});
 const groups=[{name:names.authority,main:'sync/compact-join-authority-entrypoint.ts',newWorker:true},{name:names.signer,main:'sync/compact-signing-entrypoint.ts',newWorker:false},{name:names.storage,main:'sync/compact-storage-entrypoint.ts',newWorker:false}];
 const output=groups.map(g=>{
  const inputs=reviewed.roles.filter(r=>target(role(r.name))===g.name);
  const vars:Record<string,string>={},services=new Map<string,Binding>(),requiredVars=new Set<string>(),secretNames=new Set<string>(),durables:{name:string,class_name:string}[]=[],r2:{binding:string,bucket_name:string}[]=[];
  for(const r of inputs){
   for(const [k,v] of Object.entries(r.vars)){const value=k==='WORKSPACE_ID'?workspace:v;if(Object.hasOwn(vars,k)&&vars[k]!==value)throw Error('inconsistent variable '+k);vars[k]=value;}
   for(const raw of r.services){const s=remap(raw),old=services.get(s.binding);if(old&&JSON.stringify(old)!==JSON.stringify(s))throw Error('inconsistent service '+s.binding);services.set(s.binding,s);}
   for(const v of reviewed.requiredVars[r.name]??[])requiredVars.add(v);
   for(const v of reviewed.secrets[r.name]??[])secretNames.add(v);
   durables.push(...(r.durable_objects?.bindings??[]));
   r2.push(...(r.r2_buckets??[]).map(b=>({...b,bucket_name:bucket})));
  }
  return {...g,workers_dev:false,preview_urls:false,vars,services:[...services.values()],requiredVars:[...requiredVars],secretNames:[...secretNames],durables,r2,roles:inputs.map(r=>role(r.name))};
 });
 if(output[0].durables.length!==4||output[0].r2.length||output[1].r2.length||output[2].r2.length!==1||output[2].secretNames.length||output[0].secretNames.join()!=='JOIN_SIGNING_JWK')throw Error('compact privilege boundary failed');
 return {status:'reviewed-default-off',names,workspace,graph,bucket,workers:output,gateBindings:reviewed.gateBindings.map(remap),stepupBindings:reviewed.stepupBindings.map(remap),
  gateFlags:Object.fromEntries(['GATE_DATABASE_JOIN_ENABLED','GATE_JOIN_CHALLENGE_INGRESS_ENABLED','GATE_LOGICAL_SYNC_INGRESS_ENABLED','GATE_LOGICAL_MAPPING_SETUP_ENABLED','GATE_LOGICAL_JOIN_TOKEN_ENABLED','GATE_LOGICAL_JOIN_AUTO_SOURCE_ENABLED'].map(k=>[k,'false'])),
  note:'Existing signer and storage bindings must be inherited; new logical signing keys are distinct from physical receipt and baseline owner keys. Four new logical DO namespaces only, no public routes.'};
}
