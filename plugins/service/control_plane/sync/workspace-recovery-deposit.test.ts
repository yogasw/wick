import assert from "node:assert/strict";
import {test} from "node:test";
import {createHash} from "node:crypto";
import {createKeyEnvelopeRegistry,validEnvelopeBytes} from "./key-envelope-registry.ts";
import type {EnvelopeScope} from "./key-envelope-contract.ts";
import {
  canonicalWorkspaceRecoveryDeposit,configuredWorkspaceRecoveryDeposits,workspaceRecoveryDepositDigest,
  createWorkspaceRecoveryDepositWitness,retainWorkspaceRecoveryDepositWitness,consumeWorkspaceRecoveryDepositWitness,
  verifyOriginalWorkspaceRecoverySource,workspaceRecoveryDepositState,approveWorkspaceRecoveryWithWitness,
} from "./workspace-recovery-deposit.ts";
import type {Store} from "../worker/src/types.ts";

const workspace = "lab", owner = "owner", source = "node";
const sha = (bytes:Uint8Array) => createHash("sha256").update(bytes).digest("hex");
const sourceBytes = new Uint8Array(1300).fill(1), custodyBytes = new Uint8Array(1300).fill(2);
const original:EnvelopeScope = {
  purpose:"snapshot",workspace,dataset:"all",sender:source,receiver:source,keyId:"original-key",
  keyEpoch:1,recoveryFingerprint:"a".repeat(64),envelopeSHA256:sha(sourceBytes),
};
const custody:EnvelopeScope = {
  ...original,purpose:"workspace-recovery",receiver:"workspace-recovery",
  recoveryFingerprint:"b".repeat(64),envelopeSHA256:sha(custodyBytes),
};
const proposal = {scope:custody,enabled:true as const,expectedRevision:0 as const};
function memory():Store{
  let values=new Map<string,unknown>();
  const store:Store={
    get<T>(key:string){return values.get(key) as T|undefined;},
    put(key,value){values.set(key,value);},
    remove(key){values.delete(key);},
    list(){return [];},
    atomic(fn){const old=new Map(values);try{return fn(store);}catch(e){values=old;throw e;}},
  };
  return store;
}
function fixture(){
  const records=memory(),witnesses=memory();
  let active=true, now=1_800_000_000_000;
  const live=async(w:string,n:string)=>active&&w===workspace&&n===source;
  const registry=createKeyEnvelopeRegistry({store:records,workspaceRecoveryFingerprint:custody.recoveryFingerprint,
    authenticate:async(w,n,intent,proof)=>await live(w,n)&&intent===proof,live});
  const replicas=new Map<string,Uint8Array>();
  const verifyReplica=async(scope:EnvelopeScope)=>validEnvelopeBytes(scope,replicas.get(JSON.stringify(scope)));
  const mirror=async(scope:EnvelopeScope,data:Uint8Array)=>{
    if(!await registry.committed(scope)||!await validEnvelopeBytes(scope,data))throw Error("denied");
    replicas.set(JSON.stringify(scope),Uint8Array.from(data));
  };
  const proof=(scope:EnvelopeScope)=>JSON.stringify({action:"store_key_envelope",workspace:scope.workspace,actor_node:scope.sender,purpose:scope.purpose,dataset:scope.dataset,sender:scope.sender,receiver:scope.receiver,keyId:scope.keyId,keyEpoch:scope.keyEpoch,recoveryFingerprint:scope.recoveryFingerprint,envelopeSHA256:scope.envelopeSHA256});
  const status=(p:typeof proposal,withMirror=true)=>workspaceRecoveryDepositState(p,{
    sourceState: scope=>verifyOriginalWorkspaceRecoverySource(scope,{live,resolveCommitted:registry.resolveCommitted,verifyReplica}),
    policyState:registry.workspaceDepositPolicyState,committed:registry.committed,
    verifyReplica:withMirror?verifyReplica:undefined,
  });
  async function witness(p=proposal){
    const w=await createWorkspaceRecoveryDepositWitness(p,workspace,owner,now+40_000,now);
    witnesses.atomic(tx=>retainWorkspaceRecoveryDepositWitness(tx,w,now));
    return w;
  }
  const consume=async(n:string,pd:string,o:string)=>consumeWorkspaceRecoveryDepositWitness(witnesses,n,pd,o,now);
  const approve=(p:unknown,o:unknown,nonce:unknown,withMirror=true)=>approveWorkspaceRecoveryWithWitness(p,o,nonce,workspace,owner,{
    status: p=>status(p,withMirror),consume,commit:p=>registry.setPolicy(p.scope,true,0),
  });
  return {registry,proof,mirror,replicas,verifyReplica,status,witness,approve,consume,live,advance(ms:number){now+=ms;},revoke(){active=false;}};
}
test("initial public proposal accepts exact workspace scope only and rejects extra, rotated, disabled and duplicate proposals",()=>{
  assert.deepEqual(canonicalWorkspaceRecoveryDeposit(proposal,workspace),proposal);
  for(const invalid of [
    {...proposal,enabled:false},{...proposal,expectedRevision:1},{...proposal,privateKey:"not allowed"},
    {...proposal,scope:{...custody,purpose:"snapshot"}},
    {...proposal,scope:{...custody,workspace:"other"}},
    {...proposal,scope:{...custody,receiver:"node"}},
  ])assert.throws(()=>canonicalWorkspaceRecoveryDeposit(invalid,workspace));
  assert.throws(()=>configuredWorkspaceRecoveryDeposits(JSON.stringify([proposal,proposal]),workspace));
  assert.deepEqual(configuredWorkspaceRecoveryDeposits(JSON.stringify([proposal]),workspace),[proposal]);
});
test("original exact replica backfill, private owner witness, and independent R2 workspace verification",async()=>{
  const f=fixture();
  assert.equal(await f.status(proposal),"blocked");
  f.registry.setPolicy(original,true,0);
  assert.equal(await f.status(proposal),"blocked");
  assert.equal((await f.registry.publish(original,sourceBytes,f.proof(original))).created,true);
  assert.equal(await f.status(proposal),"original-not-mirrored");
  const witness=await f.witness();
  assert.equal(await f.approve(proposal,owner,witness.nonce),null);
  // Already-authorized native publication is idempotent: existing exact
  // ciphertext is committed again without changing its policy or key.
  assert.equal((await f.registry.publish(original,sourceBytes,f.proof(original))).created,false);
  await f.mirror(original,sourceBytes);
  await f.mirror(original,sourceBytes);
  assert.equal(f.replicas.size,1);
  assert.equal(await f.status(proposal),"ready");
  assert.equal(await f.status(proposal,false),"blocked");
  assert.equal(await f.approve(proposal,owner,witness.nonce,false),null);
  assert.equal(await f.approve(proposal,"other",witness.nonce),null);
  assert.equal(await f.approve({...proposal,scope:{...custody,sender:"other"}},owner,witness.nonce),null);
  assert.equal(await f.approve({...proposal,scope:{...custody,keyEpoch:2}},owner,witness.nonce),null);
  assert.equal(await f.approve({...proposal,scope:{...custody,envelopeSHA256:"c".repeat(64)}},owner,witness.nonce),null);
  assert.deepEqual(await f.approve(proposal,owner,witness.nonce),{revision:1});
  assert.equal(await f.approve(proposal,owner,witness.nonce),null);
  assert.equal(await f.status(proposal),"approved");
  assert.equal((await f.registry.publish(custody,custodyBytes,f.proof(custody))).created,true);
  assert.equal(await f.status(proposal),"awaiting-replica");
  await f.mirror(custody,custodyBytes);
  assert.equal(await f.status(proposal),"verified");
  f.replicas.set(JSON.stringify(custody),new Uint8Array(custodyBytes.length));
  assert.equal(await f.status(proposal),"awaiting-replica");
  await f.mirror(custody,custodyBytes);
  f.registry.setPolicy(original,false,1);
  assert.equal(await f.status(proposal),"blocked");
});
test("expired witness and revoked or replaced original fail closed",async()=>{
  const f=fixture();
  f.registry.setPolicy(original,true,0);
  await f.registry.publish(original,sourceBytes,f.proof(original));
  await f.mirror(original,sourceBytes);
  const w=await f.witness();
  f.advance(15_001);
  assert.equal(await f.approve(proposal,owner,w.nonce),null);
  const second=await f.witness();
  f.revoke();
  assert.equal(await f.status(proposal),"blocked");
  assert.equal(await f.approve(proposal,owner,second.nonce),null);
});
