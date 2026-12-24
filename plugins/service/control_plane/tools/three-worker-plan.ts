// Offline topology reconciliation. No account API, secret values, data copies
// or feature toggles. Existing namespace IDs are required for state transfers.
export type LiveBinding = {
  name: string; type: string; service?: string; entrypoint?: string;
  namespace_id?: string; class_name?: string; script_name?: string;
  bucket_name?: string; text?: string;
};
export type LiveWorker = {name:string; bindings:LiveBinding[]; publicRoutes?:boolean};
export type ThreeWorkerNames = {gate:string; security:string; storage:string};
export function threeWorkerPlan(names:ThreeWorkerNames,live:LiveWorker[],securitySources:string[],retireStateless:string[]){
  const finalNames=Object.values(names),allNames=live.map(x=>x.name),sourceNames=new Set([names.security,...securitySources]);
  if(new Set(finalNames).size!==3||new Set(allNames).size!==allNames.length||
     [...finalNames,...sourceNames,...retireStateless].some(n=>!allNames.includes(n))||
     sourceNames.has(names.gate)||sourceNames.has(names.storage)||
     retireStateless.some(n=>finalNames.includes(n)||sourceNames.has(n)))throw Error('invalid topology');
  const get=(n:string)=>live.find(x=>x.name===n)!;
  const retired=new Set([...securitySources,...retireStateless].filter(n=>n!==names.security));
  const toSecurity=(b:LiveBinding):LiveBinding=>b.type==='service'&&b.service&&sourceNames.has(b.service)?{...b,service:names.security}:b;
  const merge=new Map<string,LiveBinding>();
  const moves:{from:string;to:string;className:string;namespaceId:string;binding:string}[]=[];
  const secretMoves:{from:string;to:string;name:string}[]=[];
  const idMap=new Map<string,string>();
  for(const n of sourceNames){
    const w=get(n);
    if(w.publicRoutes)throw Error('security source is public');
    for(const old of w.bindings){
      if(old.type==='r2_bucket')throw Error('security has R2 access');
      if(old.type==='secret_text'&&old.text!==undefined)throw Error('secret values not accepted');
      let b=toSecurity(old);
      if(b.type==='durable_object_namespace'){
        if(!b.namespace_id||!b.class_name||(b.script_name&&b.script_name!==n))throw Error('unknown or external namespace '+b.name);
        if(idMap.has(b.namespace_id)&&idMap.get(b.namespace_id)!==b.class_name)throw Error('namespace alias conflict');
        idMap.set(b.namespace_id,b.class_name);
        if(n!==names.security){moves.push({from:n,to:names.security,className:b.class_name,namespaceId:b.namespace_id,binding:b.name});b={...b,script_name:names.security};}
      }
      if(b.type==='secret_text'&&n!==names.security)secretMoves.push({from:n,to:names.security,name:b.name});
      const prev=merge.get(b.name);
      if(prev&&JSON.stringify(prev)!==JSON.stringify(b))throw Error('binding conflict '+b.name);
      if(!prev)merge.set(b.name,b);
    }
  }
  const gate=get(names.gate),storage=get(names.storage);
  if(storage.publicRoutes||storage.bindings.some(b=>b.type==='secret_text'||b.type==='durable_object_namespace'))throw Error('storage privilege violation');
  if(gate.bindings.some(b=>b.type==='r2_bucket'||b.type==='secret_text'))throw Error('public Gate holds sensitive capability');
  for(const n of retireStateless){
    if(get(n).publicRoutes||get(n).bindings.some(b=>b.type==='durable_object_namespace'||b.type==='secret_text'))throw Error('cannot retire stateful or public worker');
  }
  const workers=[{...gate,bindings:gate.bindings.map(toSecurity)},{name:names.security,publicRoutes:false,bindings:[...merge.values()]},{...storage,bindings:storage.bindings.map(toSecurity)}];
  for(const w of [...workers,...live.filter(w=>!finalNames.includes(w.name)&&!retired.has(w.name))]){
    for(const b of w.bindings)if((b.type==='service'&&retired.has(b.service??''))||(b.type==='durable_object_namespace'&&retired.has(b.script_name??'')))throw Error('unresolved retired dependency '+w.name+'/'+b.name);
  }
  return {workers,moves,secretMoves,retireAfterVerification:[...retired],status:'review-required' as const,
    prerequisites:['exact original legacy passkey implementation','verify private-key public pins or approved rotation','transfer namespace IDs in place','provider runtime tests and existing receipt readback','retire only after verified cutover']};
}
