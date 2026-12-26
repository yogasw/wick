// Only safe, aggregate evidence from the private chunk authority. Never
// include manifest digests, object names, tokens, or recovery material.
export interface BackupProgress {
  nodeId:string;
  generation:number;
  totalChunks:number;
  stagedChunks:number;
  promotedChunks:number;
  verifiedChunks:number;
  cipherBytes:number;
  verifiedBytes:number;
  startedAt:number|null;
  updatedAt:number|null;
  receiptCommitted:boolean;
}
export function parseBackupProgress(raw:unknown):BackupProgress[]|null {
  if(!Array.isArray(raw)||raw.length>16)return null;
  const rows:BackupProgress[]=[];
  const keys=["nodeId","generation","totalChunks","stagedChunks","promotedChunks","verifiedChunks","cipherBytes","verifiedBytes","startedAt","updatedAt","receiptCommitted"];
  for(const r of raw){
    if(!r||typeof r!=="object"||Object.keys(r).length!==keys.length||keys.some(k=>!Object.hasOwn(r,k))||
      typeof r.nodeId!=="string"||!/^[A-Za-z0-9_-]{1,64}$/u.test(r.nodeId)||
      ![r.generation,r.totalChunks,r.stagedChunks,r.promotedChunks,r.verifiedChunks,r.cipherBytes,r.verifiedBytes].every(Number.isSafeInteger)||
      r.generation<1||r.totalChunks<1||r.verifiedChunks<0||r.promotedChunks<r.verifiedChunks||r.stagedChunks<r.promotedChunks||r.stagedChunks>r.totalChunks||
      r.cipherBytes<1||r.verifiedBytes<0||r.verifiedBytes>r.cipherBytes||
      typeof r.receiptCommitted!=="boolean"||(r.receiptCommitted&&(r.verifiedChunks!==r.totalChunks||r.verifiedBytes!==r.cipherBytes))||
      ![r.startedAt,r.updatedAt].every(v=>v===null||(Number.isSafeInteger(v)&&v>0))||
      (r.startedAt!==null&&r.updatedAt!==null&&r.startedAt>r.updatedAt))return null;
    rows.push({nodeId:r.nodeId,generation:r.generation,totalChunks:r.totalChunks,stagedChunks:r.stagedChunks,promotedChunks:r.promotedChunks,verifiedChunks:r.verifiedChunks,cipherBytes:r.cipherBytes,verifiedBytes:r.verifiedBytes,startedAt:r.startedAt,updatedAt:r.updatedAt,receiptCommitted:r.receiptCommitted});
  }
  return rows;
}
