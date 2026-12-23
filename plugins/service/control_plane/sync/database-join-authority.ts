// Private authority foundation: no public routes, no storage grant methods.
// Signed decisions are derived from independently verified source receipts
// and an owner ceremony, never from a browser-provided receipt.
import type {DatabaseJoinAuthority,DatabaseJoinDecision,JoinIssueIntent,JoinRecipient} from "../worker/src/database-join.ts"
import {parseJoinDecision,parseRecoveryPublic} from "../worker/src/database-join.ts"
import {createJoinPossession} from "./recovery-possession.ts"
import type {SignedSourceJoinTrust} from '../worker/src/join-token.ts';
import type {ChallengeAuth} from "./recovery-possession.ts"
import type {Store} from "../worker/src/types.ts"
import {bytes,encode,isToken} from "../worker/src/auth.ts"

const ID=/^[a-zA-Z0-9_-]{1,64}$/
const HASH=/^[a-f0-9]{64}$/
const MAX_RECORDS=200
const DENY=()=>Error("database_join_not_authorized")
const prefix="join-authority:"
const key=(ticket:string)=>prefix+ticket
const enc=new TextEncoder()
const alg={name:"ECDSA",hash:"SHA-256"}

interface VerifiedSource {
  manifestDigest:string
  receiptDigest:string
  generation:number
  keyEpoch:number
}
type UnsignedDecision=Omit<DatabaseJoinDecision,"signature">
type Row={decision:DatabaseJoinDecision,recipient?:JoinRecipient,queuedAt?:number,sourceTrust?:SignedSourceJoinTrust}

function signingInput(c:UnsignedDecision):Uint8Array {
  return enc.encode(JSON.stringify(["wick-database-join-v1",c.workspace,c.sourceNode,c.dataset,c.strategy,
    c.graphId,c.ticketHash,c.expiresAt,c.manifestDigest,c.receiptDigest,c.generation,c.keyEpoch]))
}

function validIntent(i:JoinIssueIntent,graphId:string,now:number):boolean {
  const fields=['workspace','sourceNode','dataset','strategy','graphId','ticketHash','expiresAt']
  return !!i && Object.keys(i).length===fields.length && fields.every(k=>Object.hasOwn(i,k)) &&
    [i.workspace,i.sourceNode,i.dataset].every(v=>typeof v==='string'&&ID.test(v)) &&
    ['empty-bootstrap','logical-merge'].includes(i.strategy) && i.graphId===graphId && HASH.test(graphId) &&
    isToken(i.ticketHash) && Number.isSafeInteger(i.expiresAt) && i.expiresAt>now && i.expiresAt<=now+300_000
}

function sameSource(decision:DatabaseJoinDecision,source:VerifiedSource|null):boolean {
  return !!source && source.manifestDigest===decision.manifestDigest &&
    source.receiptDigest===decision.receiptDigest && source.generation===decision.generation &&
    source.keyEpoch===decision.keyEpoch
}

function sameDecision(a:DatabaseJoinDecision,b:DatabaseJoinDecision):boolean {
  return a.signature===b.signature && encode(signingInput(a))===encode(signingInput(b))
}

function intentOf(c:DatabaseJoinDecision):JoinIssueIntent {
  return {workspace:c.workspace,sourceNode:c.sourceNode,dataset:c.dataset,strategy:c.strategy,
    graphId:c.graphId,ticketHash:c.ticketHash,expiresAt:c.expiresAt}
}

export interface PrivateJoinDeps {
  store:Store
  graphId:string
  signingKey:CryptoKey
  verificationKey:CryptoKey
  now:()=>number
  // These must be independently authenticated private capabilities. A
  // verified source includes the exact retained receipt and custody's
  // ability/permission to derive a recipient-specific copy.
  strategyReady:(strategy:JoinIssueIntent["strategy"])=>Promise<boolean>
  verifyOwner:(intent:Readonly<JoinIssueIntent>,proof:{jwt:string,origin:string})=>Promise<boolean>
  verifiedSource:(intent:Readonly<JoinIssueIntent>,expected?:Readonly<VerifiedSource>)=>Promise<VerifiedSource|null>
  verifyRecipient:(decision:Readonly<DatabaseJoinDecision>,recipient:Readonly<JoinRecipient>)=>Promise<boolean>
  authenticateChallenge:ChallengeAuth
  signSourceTrust?:(decision:DatabaseJoinDecision,proof:{jwt:string,origin:string})=>Promise<SignedSourceJoinTrust|null>
}

// Creates signed, durable authority records and an idempotent pending job.
// Queue does not create a grant; the private artifact runner must perform
// recovery-key possession and recheck live source, policy and recipient
// before accessing any ciphertext or performing a scoped restore.
export function createPrivateDatabaseJoinAuthority(d:PrivateJoinDeps) {
  if(typeof d.authenticateChallenge!=="function")throw DENY()
  const possession=createJoinPossession({store:d.store,now:d.now,authenticate:d.authenticateChallenge,authorize:async(decision,recipient)=>{
    const row=d.store.get<Row>(key(decision.ticketHash));return !!row?.recipient&&sameDecision(row.decision,decision)&&JSON.stringify(row.recipient)===JSON.stringify(recipient)&&await d.strategyReady(decision.strategy)===true&&await d.verifyRecipient(decision,recipient)===true&&sameSource(decision,await d.verifiedSource(intentOf(decision),decision))
  }})
  const authority:DatabaseJoinAuthority={
    async readiness(){
      return {graphId:d.graphId,emptyBootstrap:await d.strategyReady("empty-bootstrap")===true,
        logicalMerge:await d.strategyReady("logical-merge")===true}
    },
    async issue(raw,proof){
      const i=Object.freeze({...raw})
      if (!validIntent(i,d.graphId,d.now()) || await d.strategyReady(i.strategy)!==true ||
          await d.verifyOwner(i,proof)!==true) throw DENY()
      const source=await d.verifiedSource(i)
      if (!source) throw DENY()
      const unsigned={...i,...source}
      const signature=encode(new Uint8Array(await crypto.subtle.sign(alg,d.signingKey,signingInput(unsigned))))
      const decision=parseJoinDecision({...unsigned,signature},i)
      if (!decision) throw DENY()
      const sourceTrust=decision.strategy==='logical-merge'&&d.signSourceTrust?await d.signSourceTrust(decision,proof):null;
      if(decision.strategy==='logical-merge'&&d.signSourceTrust&&(!sourceTrust||!sameDecision(sourceTrust.claims.decision,decision)||sourceTrust.claims.expiresAt<=d.now()))throw DENY()
      return d.store.atomic(tx=>{
        if (!validIntent(i,d.graphId,d.now()) || tx.get(key(i.ticketHash))) throw DENY()
        let active=0
        for (const [k,row] of tx.list<Row>(prefix,MAX_RECORDS+1)) {
          if (!row.recipient && row.decision.expiresAt<=d.now())tx.remove(k)
          else active++
        }
        if (active>=MAX_RECORDS)throw DENY()
        tx.put(key(i.ticketHash),{decision,...(sourceTrust?{sourceTrust}:{})} satisfies Row)
        return decision
      })
    },
    async queueJoin(raw,rawRecipient){
      const i=intentOf(raw)
      const checked=parseJoinDecision(raw,i)
      if (!checked)throw DENY()
      const decision=Object.freeze(checked)
      const recipient=Object.freeze({...rawRecipient})
      const pub=await parseRecoveryPublic(recipient.recoveryPublic)
      if (decision.graphId!==d.graphId || !pub || pub.recoveryFingerprint!==recipient.recoveryFingerprint ||
          Object.keys(recipient).length!==4 || !ID.test(recipient.nodeId) ||
          recipient.nodeId===decision.sourceNode || !isToken(recipient.fingerprint) ||
          !await crypto.subtle.verify(alg,d.verificationKey,bytes(decision.signature),signingInput(decision)) ||
          await d.strategyReady(decision.strategy)!==true || await d.verifyRecipient(decision,recipient)!==true ||
          !sameSource(decision,await d.verifiedSource(i,decision))) throw DENY()
      return d.store.atomic(tx=>{
        const prior=tx.get<Row>(key(decision.ticketHash))
        if (!prior || !sameDecision(prior.decision,decision))throw DENY()
        if (prior.recipient) {
          if (JSON.stringify(prior.recipient)!==JSON.stringify(recipient))throw DENY()
        } else {
          if (!validIntent(i,d.graphId,d.now()))throw DENY()
          tx.put(key(decision.ticketHash),{...prior,recipient,queuedAt:d.now()} satisfies Row)
        }
        const challenge=possession.register(tx,decision,recipient)
        return {status:possession.state(challenge),ticketHash:decision.ticketHash,nodeId:recipient.nodeId,
          recoveryFingerprint:recipient.recoveryFingerprint,receiptDigest:decision.receiptDigest}
      })
    },
  }
  // Private cohort issuer only: derive an exact pair from the retained
  // owner-signed invitation, enrolled claim and verified recovery possession.
  // No caller-selected source, recipient, ticket or record list.
  async function readyLogical(workspace:string,node:string){
    if(!ID.test(workspace)||!ID.test(node))throw DENY();
    const rows=d.store.list<Row>(prefix,MAX_RECORDS+1);if(rows.length>MAX_RECORDS)throw DENY();
    const matches:Row[]=[];
    for(const [,row] of rows){
      if(!row.recipient||row.decision.workspace!==workspace||row.decision.strategy!=="logical-merge"||(row.decision.sourceNode!==node&&row.recipient.nodeId!==node))continue;
      if(await possession.verified(row.decision,row.recipient)===true)matches.push(row);
    }
    if(matches.length!==1)throw DENY();
    const row=matches[0];return {decision:row.decision,recipient:row.recipient!};
  }
  async function challengeSource(workspace:string,actor:string,credential:unknown){
    const challenge=await possession.poll(workspace,actor,"source",credential);
    if(!challenge)return null;
    const row=d.store.get<Row>(key(challenge.decision.ticketHash));
    if(!row||!sameDecision(row.decision,challenge.decision)||row.decision.sourceNode!==actor)throw DENY();
    if(d.signSourceTrust&&row.decision.strategy==='logical-merge'&&(!row.sourceTrust||row.sourceTrust.claims.expiresAt<=d.now()))throw DENY();
    return {...challenge,...(row.sourceTrust?{sourceTrust:row.sourceTrust}:{})};
  }
  function sourceTrustFor(decision:DatabaseJoinDecision){const row=d.store.get<Row>(key(decision.ticketHash));if(!row?.sourceTrust||!sameDecision(row.decision,decision)||row.sourceTrust.claims.expiresAt<=d.now())throw DENY();return row.sourceTrust;}
  return {...authority,readyLogical,sourceTrustFor,challengeSource,challengeRecipient:(workspace:string,actor:string,credential:unknown)=>possession.poll(workspace,actor,"recipient",credential),offerChallenge:possession.offer,answerChallenge:possession.answer,verifiedPossession:possession.verified,revokePossession:possession.revoke}
}
