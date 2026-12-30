// Metadata-only acknowledgement of an already recorded source candidate.
// Not a fresh proposal, approval, readiness, key or storage grant.
const hash=/^[a-f0-9]{64}$/u; const id=/^[A-Za-z0-9_-]{1,64}$/u;
const hex=(v:unknown):v is string=>typeof v==='string'&&hash.test(v);
const node=(v:unknown):v is string=>typeof v==='string'&&id.test(v);
const fail=()=>Error('rebaseline_ack_denied');
export type RebaselineCandidateAckIntent={action:'read_rebaseline_candidate_ack';workspace:string;actor_node:string;operationId:string;preparationSHA256:string;priorPhysicalProvisionSHA256:string;candidateSHA256:string};
export type RebaselineCandidateAck={status:'not-recorded'}|{status:'recorded-current'|'recorded-expired';proposalSHA256:string};
export function parseRebaselineCandidateAckIntent(raw:unknown):RebaselineCandidateAckIntent{
 if(!raw||typeof raw!=='object'||Array.isArray(raw))throw fail();
 const r=raw as RebaselineCandidateAckIntent;const out:RebaselineCandidateAckIntent={action:'read_rebaseline_candidate_ack',workspace:r.workspace,actor_node:r.actor_node,operationId:r.operationId,preparationSHA256:r.preparationSHA256,priorPhysicalProvisionSHA256:r.priorPhysicalProvisionSHA256,candidateSHA256:r.candidateSHA256};
 if(r.action!==out.action||!node(r.workspace)||!node(r.actor_node)||![r.operationId,r.preparationSHA256,r.priorPhysicalProvisionSHA256,r.candidateSHA256].every(hex)||JSON.stringify(raw)!==JSON.stringify(out)||Object.keys(raw).length!==7)throw fail();
 return out;
}
export function parseRebaselineCandidateAck(raw:unknown):RebaselineCandidateAck{
 if(!raw||typeof raw!=='object'||Array.isArray(raw))throw fail();
 const r=raw as RebaselineCandidateAck;
 if(r.status==='not-recorded'&&Object.keys(raw).length===1)return {status:r.status};
 if((r.status==='recorded-current'||r.status==='recorded-expired')&&hex(r.proposalSHA256)&&Object.keys(raw).length===2)return {status:r.status,proposalSHA256:r.proposalSHA256};
 throw fail();
}
