// Shared public envelope scope contract, independent of the private registry.
export const WORKSPACE_RECOVERY_RECIPIENT="workspace-recovery";
export type EnvelopePurpose="snapshot"|"delta"|"workspace-recovery"|"workspace-delta";
export interface EnvelopeScope {
  purpose:EnvelopePurpose,workspace:string,dataset:string,sender:string,receiver:string,
  keyId:string,keyEpoch:number,recoveryFingerprint:string,envelopeSHA256:string,
}
const id=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const hash=/^[a-f0-9]{64}$/u;
const deny=()=>Error("key_envelope_not_authorized");
export function parseEnvelopeScope(raw:unknown):EnvelopeScope {
  if(raw===null||typeof raw!=="object"||Array.isArray(raw))throw deny();
  const {purpose,workspace,dataset,sender,receiver,keyId,keyEpoch,recoveryFingerprint,envelopeSHA256}=raw as EnvelopeScope;
  const s={purpose,workspace,dataset,sender,receiver,keyId,keyEpoch,recoveryFingerprint,envelopeSHA256};
  if(Object.keys(raw).length!==Object.keys(s).length||!Object.keys(s).every(k=>Object.hasOwn(raw,k))||
    !["snapshot","delta","workspace-recovery","workspace-delta"].includes(purpose)||
    sender===WORKSPACE_RECOVERY_RECIPIENT||(purpose==="workspace-recovery"||purpose==="workspace-delta"?receiver!==WORKSPACE_RECOVERY_RECIPIENT:receiver===WORKSPACE_RECOVERY_RECIPIENT)||
    ![workspace,dataset,sender,receiver,keyId].every(v=>typeof v==="string"&&id.test(v))||
    !Number.isSafeInteger(keyEpoch)||keyEpoch<1||keyEpoch>0xffffffff||
    typeof recoveryFingerprint!=="string"||!hash.test(recoveryFingerprint)||
    typeof envelopeSHA256!=="string"||!hash.test(envelopeSHA256))throw deny();
  return s;
}

// Owner-safe fixed diagnostics for one historical immutable replica check.
// No object path, scope, provider exception, bytes or credential is returned.
export const envelopeReplicaStorageStages = [
  "old-root-mirror-storage-scope", "old-root-mirror-storage-precommit",
  "old-root-mirror-provider-get", "old-root-mirror-provider-missing",
  "old-root-mirror-provider-metadata", "old-root-mirror-provider-body",
  "old-root-mirror-storage-postcommit"
] as const;
export const envelopeReplicaStages = [
  "old-root-mirror-readiness-rpc", "old-root-mirror-registry-precommit", "old-root-mirror-storage-rpc",
  ...envelopeReplicaStorageStages, "old-root-mirror-registry-postcommit"
] as const;
export type EnvelopeReplicaStorageStage = typeof envelopeReplicaStorageStages[number];
export type EnvelopeReplicaStage = typeof envelopeReplicaStages[number];
export type EnvelopeReplicaDiagnostic = {verified:true}|{verified:false;stage:EnvelopeReplicaStage};
export const isEnvelopeReplicaStorageStage = (v:unknown):v is EnvelopeReplicaStorageStage =>
  envelopeReplicaStorageStages.some(s=>s===v);
export const isEnvelopeReplicaStage = (v:unknown):v is EnvelopeReplicaStage =>
  envelopeReplicaStages.some(s=>s===v);

// Internal exact readiness fence around one Storage verification. The
// normal path uses the same committed checks and receives a boolean.
export async function verifyEnvelopeReplicaDiagnostic(
  raw:unknown, committed:(scope:EnvelopeScope)=>Promise<boolean>,
  mirror:undefined|{verify(scope:EnvelopeScope):Promise<boolean>;verifyDiagnostic?(scope:EnvelopeScope):Promise<EnvelopeReplicaDiagnostic>}
):Promise<EnvelopeReplicaDiagnostic>{
  let stage:EnvelopeReplicaStage="old-root-mirror-registry-precommit";
  try {
    const scope=parseEnvelopeScope(raw);
    if(await committed(scope)!==true)return {verified:false,stage};
    stage="old-root-mirror-storage-rpc";
    if(!mirror)return {verified:false,stage};
    if(typeof mirror.verifyDiagnostic==="function"){
      const value=await mirror.verifyDiagnostic(scope);
      if(value?.verified!==true)return {verified:false,stage:value?.verified===false&&isEnvelopeReplicaStorageStage(value.stage)?value.stage:stage};
      if(Object.keys(value).length!==1)return {verified:false,stage};
    }else if(await mirror.verify(scope)!==true)return {verified:false,stage};
    stage="old-root-mirror-registry-postcommit";
    return await committed(scope)===true?{verified:true}:{verified:false,stage};
  }catch{return {verified:false,stage};}
}


// Shared private readiness implementation. The legacy named service and
// the same-Security local namespace path must execute exactly the same
// committed checks and one provider verification, including diagnostic
// failures; no capability is exposed to a machine or public HTTP route.
export type EnvelopeReadinessRegistry = {
  committed(scope:unknown):Promise<boolean>;
  resolveCommitted(scope:unknown):Promise<EnvelopeScope|null>;
};
export type EnvelopeReadinessMirror = {
  verify(scope:EnvelopeScope):Promise<boolean>;
  verifyDiagnostic?(scope:EnvelopeScope):Promise<EnvelopeReplicaDiagnostic>;
};
export type EnvelopeReadinessClient = {
  resolveCommitted(scope:Omit<EnvelopeScope,"recoveryFingerprint"|"envelopeSHA256">):Promise<EnvelopeScope|null>;
  verifyReplica?(scope:EnvelopeScope):Promise<boolean>;
  verifyReplicaDiagnostic?(scope:EnvelopeScope):Promise<EnvelopeReplicaDiagnostic>;
};
export function createEnvelopeReadiness(
  registry:()=>EnvelopeReadinessRegistry,mirror?:EnvelopeReadinessMirror
) {
  return {
    resolveCommitted:(scope:Omit<EnvelopeScope,"recoveryFingerprint"|"envelopeSHA256">)=>
      registry().resolveCommitted(scope),
    async verifyReplica(raw:unknown){
      const scope=parseEnvelopeScope(raw);
      if(!mirror)throw Error("key_envelope_replica_unconfigured");
      return await registry().committed(scope)===true&&
        await mirror.verify(scope)===true&&await registry().committed(scope)===true;
    },
    verifyReplicaDiagnostic:(raw:unknown)=>
      verifyEnvelopeReplicaDiagnostic(raw,scope=>registry().committed(scope),mirror)
  };
}
// Only the existing production workspace-named DO with all local
// authority/mirror bindings and its already configured readiness service
// can elide the same-worker RPC. Legacy split deployments keep their
// original path. A selected local denial never retries through a service.
export function selectLocalEnvelopeReadiness(config:{
  enabled?:string;production:boolean;workspace:string;objectName?:string;
  registry?:{getByName(name:string):EnvelopeReadinessRegistry};mirror?:EnvelopeReadinessMirror;
},fallback?:EnvelopeReadinessClient):EnvelopeReadinessClient|undefined{
  const {enabled,production,workspace,objectName,registry,mirror}=config;
  if(enabled!=="true"||!production||!workspace||objectName!==workspace||
    typeof registry?.getByName!=="function"||typeof mirror?.verify!=="function"||
    typeof fallback?.resolveCommitted!=="function"||typeof fallback.verifyReplica!=="function")return fallback;
  return createEnvelopeReadiness(()=>registry.getByName(workspace),mirror);
}
