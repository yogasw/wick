// Shared public envelope scope contract, independent of the private registry.
export const WORKSPACE_RECOVERY_RECIPIENT="workspace-recovery";
export type EnvelopePurpose="snapshot"|"delta"|"workspace-recovery";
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
    !["snapshot","delta","workspace-recovery"].includes(purpose)||
    sender===WORKSPACE_RECOVERY_RECIPIENT||(purpose==="workspace-recovery"?receiver!==WORKSPACE_RECOVERY_RECIPIENT:receiver===WORKSPACE_RECOVERY_RECIPIENT)||
    ![workspace,dataset,sender,receiver,keyId].every(v=>typeof v==="string"&&id.test(v))||
    !Number.isSafeInteger(keyEpoch)||keyEpoch<1||keyEpoch>0xffffffff||
    typeof recoveryFingerprint!=="string"||!hash.test(recoveryFingerprint)||
    typeof envelopeSHA256!=="string"||!hash.test(envelopeSHA256))throw deny();
  return s;
}
