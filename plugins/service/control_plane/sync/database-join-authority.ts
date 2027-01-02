import {joinStepExpiryOK,joinStepLifetimeOK} from "./join-policy.ts";
import {matchesSource,joinRestorePreviewInput,type JoinRestoreIntent,type JoinRestorePreview} from "./join-r2-restore-policy.ts";
import {exactJoinSourceEvidence,type JoinSourceEvidence} from './logical-policy.ts';
import {joinSuccessorIndexKey,type JoinRestoreRowObservation} from './join-restore-observation.ts';
// Private authority foundation: no public routes, no storage grant methods.
// Signed decisions are derived from independently verified source receipts
// and an owner ceremony, never from a browser-provided receipt.
import type {DatabaseJoinAuthority,DatabaseJoinDecision,JoinIssueIntent,JoinRecipient,JoinOwnerProof,JoinResumeIntent,JoinResumeStatus} from "../worker/src/database-join.ts"
import {parseJoinDecision,parseRecoveryPublic,validResumeJoinIntent,sameResumeJoinIntent} from "../worker/src/database-join.ts"
import {createJoinPossession} from "./recovery-possession.ts"
import {matchesSuccessorScope,successorIssue,successorRestore,successorDecisionMatches,joinSuccessorBody,
    sameSuccessorRecord,signJoinSuccessor,verifyJoinSuccessor} from "../worker/src/join-successor.ts";
import type {JoinSuccessorIntent,SignedJoinSuccessor} from "../worker/src/join-successor.ts";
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
  restoreEvidence?:JoinSourceEvidence|null
}
type UnsignedDecision=Omit<DatabaseJoinDecision,"signature">
type Row={decision:DatabaseJoinDecision,recipient?:JoinRecipient,queuedAt?:number,sourceTrust?:
    SignedSourceJoinTrust;
    successor?:{intent:JoinSuccessorIntent;
      old:DatabaseJoinDecision;
      signed:SignedJoinSuccessor}}

function signingInput(c:UnsignedDecision):Uint8Array {
  return enc.encode(JSON.stringify(["wick-database-join-v1",c.workspace,c.sourceNode,c.dataset,c.strategy,
    c.graphId,c.ticketHash,c.expiresAt,c.manifestDigest,c.receiptDigest,c.generation,c.keyEpoch]))
}

function validIntent(i:JoinIssueIntent,graphId:string,now:number):boolean {
  const fields=['workspace','sourceNode','dataset','strategy','graphId','ticketHash','expiresAt']
  return !!i && Object.keys(i).length===fields.length && fields.every(k=>Object.hasOwn(i,k)) &&
    [i.workspace,i.sourceNode,i.dataset].every(v=>typeof v==='string'&&ID.test(v)) &&
    ['empty-bootstrap','logical-merge'].includes(i.strategy) && i.graphId===graphId && HASH.test(graphId) &&
    isToken(i.ticketHash) && joinStepExpiryOK(i.expiresAt,now)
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
  verifyOwner:(intent:Readonly<JoinIssueIntent>,proof:JoinOwnerProof)=>Promise<boolean>
  verifiedSource:(intent:Readonly<JoinIssueIntent>,expected?:Readonly<VerifiedSource>)=>Promise<VerifiedSource|null>
  verifyRecipient:(decision:Readonly<DatabaseJoinDecision>,recipient:Readonly<JoinRecipient>)=>Promise<boolean>
  // Synchronous, read-only observation in the exact claim transaction.
  observeRestoreRow?:(tx:Store,decision:DatabaseJoinDecision,recipient:JoinRecipient)=>JoinRestoreRowObservation
  successorPreview?:(decision:DatabaseJoinDecision,recipient:JoinRecipient)=>Promise<{intent:JoinRestoreIntent;
      preview:JoinRestorePreview;
      signature:string}|null>
  observeRestoreRenewal?:(tx:Store,decision:DatabaseJoinDecision,recipient:JoinRecipient)=>JoinResumeStatus['restoreRenewalCandidate']
  authenticateChallenge:ChallengeAuth
  signSourceTrust?:(decision:DatabaseJoinDecision,proof:JoinOwnerProof)=>Promise<SignedSourceJoinTrust|null>
  verifyResumeOwner?:(intent:JoinResumeIntent,proof:JoinOwnerProof)=>Promise<boolean>
  verifySuccessorOwner?:(intent:JoinSuccessorIntent,proof:JoinOwnerProof)=>Promise<boolean>;
  successorCurrent?:(old:DatabaseJoinDecision,recipient:JoinRecipient)=>Promise<JoinSourceEvidence|null>;
  signSuccessorSourceTrust?:(decision:DatabaseJoinDecision,old:DatabaseJoinDecision,recipient:JoinRecipient,intent:
    JoinSuccessorIntent,proof:JoinOwnerProof)=>Promise<SignedSourceJoinTrust|null>;
  signResumeSourceTrust?:(decision:DatabaseJoinDecision,recipient:JoinRecipient,intent:JoinResumeIntent,proof:JoinOwnerProof)=>Promise<SignedSourceJoinTrust|null>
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
      const unsigned={...i,manifestDigest:source.manifestDigest,receiptDigest:source.receiptDigest,generation:source.generation,keyEpoch:source.keyEpoch}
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
        const rt=prior.sourceTrust?.claims;
        const until=rt?.resume?.recipientNode===recipient.nodeId&&rt.resume.recipientFingerprint===recipient.fingerprint&&rt.resume.recoveryFingerprint===recipient.recoveryFingerprint?rt.expiresAt:undefined;
        const challenge=possession.register(tx,decision,recipient,until)
        return {status:possession.state(challenge),ticketHash:decision.ticketHash,nodeId:recipient.nodeId,
          recoveryFingerprint:recipient.recoveryFingerprint,receiptDigest:decision.receiptDigest}
      })
    },
  }
  // Verify the original signed decision and the exact live Gate claim even
  // if the original enrollment ticket has expired. No new identity or grant.
  async function confirmedResumeClaim(decision:DatabaseJoinDecision,recipient:JoinRecipient){
    const parsed=parseJoinDecision(decision,intentOf(decision)),pub=await parseRecoveryPublic(recipient?.recoveryPublic);
    if(!parsed||decision.strategy!=='logical-merge'||decision.graphId!==d.graphId||!pub||pub.recoveryFingerprint!==recipient.recoveryFingerprint||Object.keys(recipient).length!==4||!ID.test(recipient.nodeId)||recipient.nodeId===decision.sourceNode||!isToken(recipient.fingerprint)||
      !await crypto.subtle.verify(alg,d.verificationKey,bytes(decision.signature),signingInput(decision)))throw DENY()
    // Independent read-only proof checks run concurrently after the signed
    // invitation and the recipient's exact public recovery identity validate.
    const [ready,claimed,source]=await Promise.all([
      d.strategyReady(decision.strategy),d.verifyRecipient(decision,recipient),
      d.verifiedSource(intentOf(decision),decision)
    ])
    if(ready!==true||claimed!==true||!sameSource(decision,source))throw DENY()
    const row=d.store.get<Row>(key(decision.ticketHash))
    if(!row||!sameDecision(row.decision,decision)||row.recipient&&JSON.stringify(row.recipient)!==JSON.stringify(recipient))throw DENY()
    return {row,source}
  }
  function resumable(row:Row,status:'queued'|'challenged'|'expired'|null){
    return status!=='queued'&&!(row.sourceTrust?.claims.resume&&row.sourceTrust.claims.expiresAt>d.now())&&(!row.sourceTrust||row.sourceTrust.claims.expiresAt<=d.now()||status==='expired')
  }
  async function resumeStatus(decision:DatabaseJoinDecision,recipient:JoinRecipient):Promise<JoinResumeStatus>{
    const {row,source}=await confirmedResumeClaim(decision,recipient)
    return d.store.atomic(tx=>{
      const current=tx.get<Row>(key(decision.ticketHash));if(!current||JSON.stringify(current)!==JSON.stringify(row))throw DENY()
      const state=possession.status(tx,decision,recipient),available=resumable(row,state)&&!!d.verifyResumeOwner&&!!d.signResumeSourceTrust;
      // Only an already possession-verified, exact current claim can carry
      // the observation. Missing or failed restore lookups never imply absence.
      let restoreRowObservation:JoinRestoreRowObservation|undefined;
      if(state==='queued'&&current.recipient&&d.observeRestoreRow)try{
        restoreRowObservation=d.observeRestoreRow(tx,decision,recipient);
      }catch{restoreRowObservation='invalid';}
      let restoreRenewalCandidate:JoinResumeStatus['restoreRenewalCandidate'];
      if(restoreRowObservation==='recorded-expired'&&d.observeRestoreRenewal)try{
        restoreRenewalCandidate=d.observeRestoreRenewal(tx,decision,recipient);
      }catch{/* candidate is unavailable, never infer authorization */}
      const restoreNoPermit=restoreRowObservation==='absent';
      const successorRestorePending=restoreNoPermit&&current.successor&&
        current.successor.intent.restoreExpiresAt>d.now()&&matchesSource(successorRestore(current.successor.intent),source?.restoreEvidence??null);
      // A modern verifier carries the exact evidence it just read. Null is
      // an explicit invalid observation, not a legacy missing field.
      const restoreSourceEvidence=(restoreNoPermit||restoreRenewalCandidate)&&source&&Object.hasOwn(source,'restoreEvidence')
        ?exactJoinSourceEvidence(source.restoreEvidence,decision)?source.restoreEvidence:null:undefined;
      return {state:state==='queued'?'awaiting-artifact':available?'resume-required':state==='challenged'||
          state==='expired'&&!!row.sourceTrust?.claims.resume&&row.sourceTrust.claims.expiresAt>d.now()?
          'awaiting-recovery-proof':'awaiting-authority',sourceTrustExpiresAt:row.sourceTrust?.claims.expiresAt??null,
          resumeAvailable:available,...(restoreNoPermit?{restoreNoPermit:true as const}:{}),...(successorRestorePending?{
            successorRestorePending:true as const}:{}),...(restoreRowObservation?{restoreRowObservation}:{}),
          ...(restoreRenewalCandidate?{restoreRenewalCandidate}:{}),...(restoreSourceEvidence!==undefined?{restoreSourceEvidence}:{})}
    })
  }
  async function resumeJoin(intent:JoinResumeIntent,decision:DatabaseJoinDecision,recipient:JoinRecipient,proof:JoinOwnerProof){
    if(!d.verifyResumeOwner||!d.signResumeSourceTrust||!validResumeJoinIntent(intent,decision.workspace,d.graphId,d.now())||!sameResumeJoinIntent(intent,decision,recipient))throw DENY()
    const {row}=await confirmedResumeClaim(decision,recipient)
    const prior=d.store.atomic(tx=>possession.status(tx,decision,recipient))
    if(!resumable(row,prior)||await d.verifyResumeOwner(intent,proof)!==true)throw DENY()
    const trust=await d.signResumeSourceTrust(decision,recipient,intent,proof);
    const a=trust?.claims.resume
    if(!trust||!sameDecision(trust.claims.decision,decision)||!a||a.recipientNode!==recipient.nodeId||a.recipientFingerprint!==recipient.fingerprint||a.recoveryFingerprint!==recipient.recoveryFingerprint||trust.claims.issuedAt>d.now()||trust.claims.expiresAt<=d.now()||!joinStepLifetimeOK(trust.claims.issuedAt,trust.claims.expiresAt)||!validResumeJoinIntent(intent,decision.workspace,d.graphId,d.now())||JSON.stringify((await confirmedResumeClaim(decision,recipient)).row)!==JSON.stringify(row))throw DENY()
    return d.store.atomic(tx=>{
      const current=tx.get<Row>(key(decision.ticketHash));
      if(!current||JSON.stringify(current)!==JSON.stringify(row)||!resumable(current,possession.status(tx,decision,recipient)))throw DENY()
      tx.put(key(decision.ticketHash),{...current,recipient,queuedAt:current.queuedAt??d.now(),sourceTrust:trust} satisfies Row)
      const challenge=possession.resume(tx,decision,recipient,trust.claims.expiresAt)
      return {status:possession.state(challenge),ticketHash:decision.ticketHash,nodeId:recipient.nodeId,recoveryFingerprint:recipient.recoveryFingerprint,receiptDigest:decision.receiptDigest}
    })
  }
  // The old immutable signed claim and exact expired, unfinished R2 permit
  // are necessary; pairing, an absent/unknown row or completed preview is
  // never permission to create a successor. Current finalized source is an
  // independently verified private read, not browser-supplied evidence.
  async function successorCandidate(old: DatabaseJoinDecision, r: JoinRecipient) {
    try {
      if (
        !d.successorCurrent ||
        !d.verifySuccessorOwner ||
        !d.signSuccessorSourceTrust ||
        !d.observeRestoreRow ||
        old.strategy !== 'logical-merge' ||
        old.expiresAt > d.now() ||
        old.graphId !== d.graphId ||
        !parseJoinDecision(old, intentOf(old)) ||
        !(await crypto.subtle.verify(
          alg,
          d.verificationKey,
          bytes(old.signature),
          signingInput(old),
        )) ||
        (await d.verifyRecipient(old, r)) !== true
      )
        return null
      const row = d.store.get<Row>(key(old.ticketHash))
      if (
        !row?.recipient ||
        !sameDecision(row.decision, old) ||
        JSON.stringify(row.recipient) !== JSON.stringify(r) ||
        d.store.atomic((tx) => d.observeRestoreRow!(tx, old, r)) !== 'recorded-expired'
      )
        return null
      const e = await d.successorCurrent(old, r)
      if (
        !e ||
        e.generation !== 1 ||
        e.keyEpoch <= old.keyEpoch ||
        e.manifestDigest === old.manifestDigest ||
        e.receiptDigest === old.receiptDigest ||
        !e.workspaceRecoveryKeyId?.startsWith('rb-data-') ||
        !e.workspaceRecoveryFingerprint ||
        !e.workspaceRecoveryEnvelopeSHA256 ||
        (await d.verifyRecipient(old, r)) !== true ||
        !d.store.atomic(
          (tx) =>
            JSON.stringify(tx.get(key(old.ticketHash))) === JSON.stringify(row) &&
            d.observeRestoreRow!(tx, old, r) === 'recorded-expired',
        )
      )
        return null
      return e
    } catch {
      return null
    }
  }
  // Lost acknowledgement after the private signer committed: return only the
  // exact existing reviewed successor, still live, without consuming another
  // passkey or issuing a new decision. Gate may CAS its old active pointer.
  async function recoverSuccessor(old: DatabaseJoinDecision, r: JoinRecipient) {
    try {
      const e = await successorCandidate(old, r),
        ticket = d.store.get<string>(joinSuccessorIndexKey(old.ticketHash)),
        row = ticket ? d.store.get<Row>(key(ticket)) : undefined,
        s = row?.successor
      if (
        !e ||
        !row ||
        !s ||
        !sameDecision(s.old, old) ||
        JSON.stringify(row.recipient) !== JSON.stringify(r) ||
        s.signed.body.expiresAt <= d.now() ||
        !matchesSuccessorScope(s.intent, old, r, e, s.signed.body.issuedAt) ||
        !(await verifyJoinSuccessor(s.signed, s.intent, row.decision, d.verificationKey)) ||
        (await d.verifyRecipient(old, r)) !== true ||
        JSON.stringify(d.store.get(key(ticket!))) !== JSON.stringify(row)
      )
        return null
      return { intent: s.intent, signed: s.signed }
    } catch {
      return null
    }
  }
  async function issueSuccessor(
    i: JoinSuccessorIntent,
    old: DatabaseJoinDecision,
    r: JoinRecipient,
    proof: JoinOwnerProof,
  ) {
    const e = await successorCandidate(old, r)
    if (!e || !matchesSuccessorScope(i, old, r, e, d.now())) throw DENY()
    const index = joinSuccessorIndexKey(old.ticketHash)
    const existing = d.store.get<string>(index)
    if (existing) {
      const row = d.store.get<Row>(key(existing))
      if (
        existing !== i.newTicketHash ||
        !row?.successor ||
        !sameSuccessorRecord(row.successor.intent,i) ||
        !sameDecision(row.successor.old, old) ||
        JSON.stringify(row.recipient) !== JSON.stringify(r) ||
        !(await verifyJoinSuccessor(row.successor.signed, i, row.decision, d.verificationKey))
      )
        throw DENY()
      return row.successor.signed
    }
    if ((await d.verifySuccessorOwner!(i, proof)) !== true) throw DENY()
    const unsigned = {
      ...successorIssue(i),
      manifestDigest: i.manifestDigest,
      receiptDigest: i.receiptDigest,
      generation: i.generation,
      keyEpoch: i.keyEpoch,
    }
    const signature = encode(
        new Uint8Array(await crypto.subtle.sign(alg, d.signingKey, signingInput(unsigned))),
      ),
      parsed = parseJoinDecision({ ...unsigned, signature }, successorIssue(i))
    if (!parsed) throw DENY()
    const decision = joinSuccessorBody(i, parsed, d.now()).decision
    const trust = await d.signSuccessorSourceTrust!(decision, old, r, i, proof),
      resume = trust?.claims.resume
    if (
      !trust ||
      !sameDecision(trust.claims.decision, decision) ||
      !resume ||
      resume.recipientNode !== r.nodeId ||
      resume.recipientFingerprint !== r.fingerprint ||
      resume.recoveryFingerprint !== r.recoveryFingerprint ||
      trust.claims.expiresAt <= d.now() ||
      !joinStepLifetimeOK(trust.claims.issuedAt, trust.claims.expiresAt)
    )
      throw DENY()
    const signed = await signJoinSuccessor(i, decision, d.signingKey, d.now()),
      fresh = await successorCandidate(old, r)
    if (
      !fresh ||
      !matchesSuccessorScope(i, old, r, fresh, d.now()) ||
      !(await verifyJoinSuccessor(signed, i, decision, d.verificationKey))
    )
      throw DENY()
    return d.store.atomic((tx) => {
      if (
        tx.get(index) ||
        tx.get(key(i.newTicketHash)) ||
        tx.list<Row>(prefix, MAX_RECORDS + 1).length >= MAX_RECORDS ||
        d.observeRestoreRow!(tx, old, r) !== 'recorded-expired'
      )
        throw DENY()
      const prior = tx.get<Row>(key(old.ticketHash))
      if (
        !prior?.recipient ||
        !sameDecision(prior.decision, old) ||
        JSON.stringify(prior.recipient) !== JSON.stringify(r)
      )
        throw DENY()
      tx.put(key(i.newTicketHash), {
        decision,
        recipient: r,
        queuedAt: d.now(),
        sourceTrust: trust,
        successor: { intent: i, old, signed },
      } satisfies Row)
      tx.put(index, i.newTicketHash)
      possession.resume(tx, decision, r, trust.claims.expiresAt)
      return signed
    })
  }
  async function activeSuccessor(actor: string, ticket: string, forRestore = false) {
    try {
      const row = d.store.get<Row>(key(ticket)),
        s = row?.successor,
        r = row?.recipient
      if (
        !row ||
        !s ||
        !r ||
        actor !== r.nodeId ||
        ticket !== s.intent.newTicketHash ||
        !successorDecisionMatches(s.intent, row.decision) ||
        (forRestore ? s.intent.restoreExpiresAt : s.signed.body.expiresAt) <= d.now() ||
        !(await verifyJoinSuccessor(s.signed, s.intent, row.decision, d.verificationKey)) ||
        (await d.verifyRecipient(row.decision, r)) !== true ||
        !matchesSource(
          successorRestore(s.intent),
          (await d.verifiedSource(intentOf(row.decision), row.decision))?.restoreEvidence ?? null,
        ) ||
        (forRestore && (await possession.verified(row.decision, r)) !== true) ||
        JSON.stringify(d.store.get(key(ticket))) !== JSON.stringify(row)
      )
        return null
      return row as Row & { successor: NonNullable<Row['successor']>; recipient: JoinRecipient }
    } catch {
      return null
    }
  }
  async function pollSuccessor(workspace: string, actor: string, ticket: string, c: unknown) {
    if (
      !ID.test(actor) ||
      !isToken(ticket) ||
      (await d.authenticateChallenge(
        workspace,
        actor,
        JSON.stringify({
          action: 'join_challenge_successor',
          workspace,
          actor_node: actor,
          reference: ticket,
        }),
        c,
      )) !== true
    )
      throw DENY()
    const row = await activeSuccessor(actor, ticket)
    return row?.decision.workspace === workspace ? row.successor.signed : null
  }
  async function successorRestoreAuthorization(actor: string, ticket: string) {
    const row = await activeSuccessor(actor, ticket, true)
    return row
      ? {
          intent: successorRestore(row.successor.intent),
          decision: row.decision,
          recipient: row.recipient,
        }
      : null
  }
  // Private cohort issuer only: derive an exact pair from the retained
  // owner-signed invitation, enrolled claim and verified recovery possession.
  // No caller-selected source, recipient, ticket or record list.
  async function readyLogical(workspace: string, node: string) {
    if (!ID.test(workspace) || !ID.test(node)) throw DENY()
    const rows = d.store.list<Row>(prefix, MAX_RECORDS + 1)
    if (rows.length > MAX_RECORDS) throw DENY()
    const matches: Row[] = []
    for (const [, row] of rows) {
      if (
        d.store.get(joinSuccessorIndexKey(row.decision.ticketHash)) ||
        !row.recipient ||
        row.decision.workspace !== workspace ||
        row.decision.strategy !== 'logical-merge' ||
        (row.decision.sourceNode !== node && row.recipient.nodeId !== node)
      )
        continue
      // The successor checks possession once at the final signed-preview fence.
      if (row.successor || (await possession.verified(row.decision, row.recipient)) === true)
        matches.push(row)
    }
    if (matches.length !== 1) throw DENY()
    const row = matches[0],
      recipient = row.recipient!
    if (!row.successor) return { decision: row.decision, recipient }
    const s = row.successor
    const evidence = await d.successorPreview?.(row.decision, recipient)
    if (!evidence) throw DENY()
    const source = await d.verifiedSource(intentOf(row.decision), row.decision)
    if (
      !sameSource(row.decision, source) ||
      !matchesSource(evidence.intent, source?.restoreEvidence ?? null) ||
      JSON.stringify(evidence.intent) !== JSON.stringify(successorRestore(s.intent)) ||
      !(await verifyJoinSuccessor(s.signed, s.intent, row.decision, d.verificationKey)) ||
      !/^[A-Za-z0-9_-]{86}$/.test(evidence.signature) ||
      !(await crypto.subtle.verify(
        alg,
        d.verificationKey,
        bytes(evidence.signature),
        enc.encode(joinRestorePreviewInput(evidence.intent, evidence.preview)),
      ))
    )
      throw DENY()
    const previewSHA256 = Array.from(
      new Uint8Array(
        await crypto.subtle.digest(
          'SHA-256',
          enc.encode(joinRestorePreviewInput(evidence.intent, evidence.preview)),
        ),
      ),
      (x) => x.toString(16).padStart(2, '0'),
    ).join('')
    if (
      (await possession.verified(row.decision, recipient)) !== true ||
      !d.store.atomic(
        (tx) =>
          JSON.stringify(tx.get(key(row.decision.ticketHash))) === JSON.stringify(row) &&
          tx.get(joinSuccessorIndexKey(s.old.ticketHash)) === row.decision.ticketHash &&
          d.observeRestoreRow?.(tx, row.decision, recipient) === 'recorded-preview',
      )
    )
      throw DENY()
    return {
      decision: row.decision,
      recipient,
      successor: { oldDecision: s.old, epoch: 2 as const, previewSHA256 },
    }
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
  return {...authority,successorCandidate,recoverSuccessor,issueSuccessor,pollSuccessor,
      successorRestoreAuthorization,resume:resumeJoin,resumeStatus,readyLogical,sourceTrustFor,challengeSource,
      challengeRecipient:(workspace:string,actor:string,credential:unknown,reference?:string)=>possession.poll(workspace,
      actor,"recipient",credential,reference),offerChallenge:possession.offer,answerChallenge:possession.answer,
      verifiedPossession:possession.verified,revokePossession:possession.revoke}
}
