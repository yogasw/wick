import assert from "node:assert/strict";
import test from "node:test";
import {createHash} from "node:crypto";
import {privateKeyEnvelopeHTTP} from "./key-envelope-private-http.ts";
const b64=(s:string)=>Buffer.from(s).toString("base64url");
test("workspace-delta read is authenticated as the mirror and routed to readMirror only",async()=>{
  const bytes=new Uint8Array(1300).fill(7),sha=createHash("sha256").update(bytes).digest("hex");
  const scope={purpose:"workspace-delta",workspace:"lab",dataset:"db",sender:"src",receiver:"workspace-recovery",keyId:"dk",keyEpoch:1,recoveryFingerprint:"9".repeat(64),envelopeSHA256:sha};
  const calls:string[]=[];
  const recipient={read:async()=>{calls.push("read");return bytes;},readMirror:async(_s:unknown,actor:string)=>{calls.push("mirror:"+actor);return bytes;}};
  const h=privateKeyEnvelopeHTTP("https://gate.example/v1/key",{publish:async()=>null},recipient);
  const req=(actor:string)=>{
    const intent={action:"read_key_envelope",workspace:"lab",actor_node:actor,purpose:scope.purpose,dataset:"db",sender:"src",receiver:"workspace-recovery",keyId:"dk",keyEpoch:1,recoveryFingerprint:scope.recoveryFingerprint,envelopeSHA256:sha};
    const credential={nodeId:actor,token:"t",sequence:1,proof:"p".repeat(86)};
    return new Request("https://gate.example/v1/key/read_key_envelope",{method:"POST",headers:{"Wick-Key-Intent":b64(JSON.stringify(intent)),"Wick-Key-Credential":b64(JSON.stringify(credential))}});
  };
  assert.equal((await h(req("mirror"))).status,200);
  assert.deepEqual(calls,["mirror:mirror"]);
  assert.equal((await h(req("src"))).status,403);
  assert.equal((await h(req("workspace-recovery"))).status,403);
  const noMirror=privateKeyEnvelopeHTTP("https://gate.example/v1/key",{publish:async()=>null},{read:recipient.read});
  assert.equal((await noMirror(req("mirror"))).status,403);
  assert.deepEqual(calls,["mirror:mirror"]);
});
