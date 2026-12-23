// Compact preflight contract for an independently owner-signed native runtime
// policy. It only checks current remote scope/readiness, never issues grants,
// opens local files or replaces the native signed policy/source fence.
export interface ChunkPolicyProbe {
  action:"verify_policy",workspace:string,actor_node:string,dataset:string,sender:string,receiver:string,
  keyId:string,keyEpoch:number,generation:number,recoveryFingerprint:string,envelopeSHA256:string,
  mode:"backup"|"restore",graphId:string,policyEpoch:number,
}
const id=/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/u;
const hash=/^[a-f0-9]{64}$/u;
export function parseChunkPolicyProbe(raw:unknown):ChunkPolicyProbe{
  if(raw===null||typeof raw!=="object"||Array.isArray(raw))throw Error("chunk_policy_probe_invalid");
  const {action,workspace,actor_node,dataset,sender,receiver,keyId,keyEpoch,generation,recoveryFingerprint,envelopeSHA256,mode,graphId,policyEpoch}=raw as ChunkPolicyProbe;
  const exact={action,workspace,actor_node,dataset,sender,receiver,keyId,keyEpoch,generation,recoveryFingerprint,envelopeSHA256,mode,graphId,policyEpoch};
  if(Object.keys(raw).length!==Object.keys(exact).length||!Object.keys(exact).every(k=>Object.hasOwn(raw,k))||
    action!=="verify_policy"||!["backup","restore"].includes(mode)||
    ![workspace,actor_node,dataset,sender,receiver,keyId].every(v=>typeof v==="string"&&id.test(v))||
    actor_node!==(mode==="backup"?sender:receiver)||
    !Number.isSafeInteger(keyEpoch)||keyEpoch<1||keyEpoch>0xffffffff||
    !Number.isSafeInteger(generation)||generation<1||
    !Number.isSafeInteger(policyEpoch)||policyEpoch<1||
    ![recoveryFingerprint,envelopeSHA256,graphId].every(v=>typeof v==="string"&&hash.test(v)))throw Error("chunk_policy_probe_invalid");
  return exact;
}
