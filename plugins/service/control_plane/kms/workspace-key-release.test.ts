import test from "node:test";
import assert from "node:assert/strict";
import {createHash,randomBytes} from "node:crypto";
import {XWing} from "@hpke/hybridkem-x-wing";
import {sealWorkspaceKey,openWorkspaceKey,workspaceKeyInfo} from "./workspace-key-release.ts";

const kem=new XWing(),fp=(b:Uint8Array)=>createHash("sha256").update(b).digest("hex");
async function pair(){const seed=new Uint8Array(randomBytes(32));const p=await kem.generateKeyPairDerand(seed);
  return {seed,pub:new Uint8Array(await kem.serializePublicKey(p.publicKey))};}
test("shared workspace key is released sealed to one recipient and bound to its scope and epoch",async()=>{
  const ws=await pair(),dev=await pair(),other=await pair();
  const b={workspace:"lab",recipientNode:"device-b",recipientRecoveryFingerprint:fp(dev.pub),workspaceRecoveryFingerprint:fp(ws.pub),epoch:1};
  const sealed=await sealWorkspaceKey(ws.seed,ws.pub,dev.pub,b);
  assert.deepEqual(await openWorkspaceKey(sealed,dev.seed,b),ws.seed);
  await assert.rejects(openWorkspaceKey(sealed,other.seed,b));
  await assert.rejects(openWorkspaceKey(sealed,dev.seed,{...b,epoch:2}));
  await assert.rejects(openWorkspaceKey(sealed,dev.seed,{...b,recipientNode:"device-c"}));
  // The seed must derive the pinned workspace public key; recipient pin must match.
  await assert.rejects(sealWorkspaceKey(other.seed,ws.pub,dev.pub,b),/workspace_key_pin_mismatch/);
  await assert.rejects(sealWorkspaceKey(ws.seed,ws.pub,other.pub,b),/workspace_key_pin_mismatch/);
  assert.throws(()=>workspaceKeyInfo({...b,epoch:0}),/workspace_key_binding_invalid/);
  assert.throws(()=>workspaceKeyInfo({...b,recipientRecoveryFingerprint:b.workspaceRecoveryFingerprint}),/workspace_key_binding_invalid/);
});
