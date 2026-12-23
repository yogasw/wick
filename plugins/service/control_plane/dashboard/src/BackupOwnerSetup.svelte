<script>
 import {onDestroy} from 'svelte';
 import {approveOwnerPolicy} from './owner-policy-stepup.js';
 import {prepareInitialBaselineProposal} from './baseline-setup.js';
 let {nodes=[],workspaceId,deviceOrigin,available=false}=$props();
 let active=$derived(nodes.filter(n=>n.revokedAt===null||n.revokedAt===undefined));
 let selected=$state(''), prepared=$state(null), step=$state(0), reviewed=$state(false), signed=$state(null), busy=$state(false), notice=$state('');
 let controller, importSeq=0;
 $effect(()=>{if(!selected&&active.length===1)selected=active[0].id;});
 onDestroy(()=>controller?.abort());
 function reset(){importSeq++;prepared=null;signed=null;step=0;reviewed=false;notice='';}
 async function load(e){const file=e.currentTarget.files?.[0];e.currentTarget.value='';reset();const run=importSeq;if(!file||file.size>8192||!active.some(n=>n.id===selected))return notice='Choose a small public proposal for an active paired device.';try{const p=prepareInitialBaselineProposal(await file.text(),{workspaceId,nodeId:selected,deviceOrigin});if(run!==importSeq)return;prepared=p;notice='Review the exact proposal before approval.';}catch{if(run===importSeq)notice='Invalid public proposal. Do not upload credentials or recovery private keys.';}}
 async function approve(){if(!available||busy||!prepared||!reviewed||step>2||!active.some(n=>n.id===selected))return;busy=true;notice='Waiting for owner passkey…';reviewed=false;const at=step,ac=new AbortController();controller=ac;try{const kind=['envelope','chunk','baseline'][at],proposal=prepared[kind];const result=await approveOwnerPolicy(kind,proposal,{signal:ac.signal});if(controller!==ac||ac.signal.aborted)return;if(at===2){signed=result;step=3;notice='Signed policy documents are ready. Recovery verification and local import remain required.';}else{step=at+1;notice=at===0?'Recovery envelope policy approved; ciphertext is not yet published.':'Backup scope approved. On the selected device publish the exact retained envelope, then return to sign the local policy.';}}catch{if(controller===ac)notice=ac.signal.aborted?'Request cancelled. No automatic retry; an accepted policy may already exist.':'Approval not confirmed. Check owner session, passkey, scope or existing policy before retrying.';}finally{if(controller===ac){controller=undefined;busy=false;}}}
 function downloadBundle(){if(!signed)return;download('signed-owner-proposal.json',JSON.stringify({trust:signed.trust,policy:signed.policy,owner_public_der:signed.owner_public_der}));}
 function download(name,value,der=false){if(!signed||typeof value!=='string')return;const body=der?Uint8Array.from(atob(value),c=>c.charCodeAt(0)):value;const uri=URL.createObjectURL(new Blob([body],{type:der?'application/octet-stream':'application/json'}));const a=document.createElement('a');a.href=uri;a.download=name;a.click();setTimeout(()=>URL.revokeObjectURL(uri),1000);}
</script>
<section class="section card worker-guide" aria-labelledby="backup-owner-setup">
 <div class="infrastructure-heading"><h2 id="backup-owner-setup">Backup setup</h2><span class="badge" class:positive={available}>{available?'Owner setup available':'Setup required'}</span></div>
 <p>Choose a paired device and approve its exact backup scope. Recovery keys must remain protected. Nothing here starts an upload.</p>
 {#if !available}
  <p class="callout warning">The owner setup service or private backup graph is not ready. The device does not upload live data yet.</p>
 {:else}
  <label>Device <select bind:value={selected} disabled={busy} onchange={reset}><option value="">Choose paired device</option>{#each active as n}<option value={n.id}>{n.label} · {n.platform}</option>{/each}</select></label>
  <p class="hint">Import the public proposal from the selected device. Keep database contents, enrollment credentials and recovery private keys out of Gate.</p>
  <label>Public baseline proposal <input type="file" accept="application/json,.json" disabled={!selected||busy} onchange={load}/></label>
  {#if prepared}
   <dl class="infrastructure-details"><div><dt>Dataset</dt><dd>Entire database (all)</dd></div><div><dt>Source</dt><dd>{prepared.baseline.policy.capture.Source}</dd></div><div><dt>Source identity</dt><dd>{prepared.baseline.policy.source_device}:{prepared.baseline.policy.source_inode}</dd></div><div><dt>Generation / key epoch</dt><dd>{prepared.baseline.policy.capture.Generation} / {prepared.baseline.policy.capture.KeyEpoch}</dd></div><div><dt>Recovery public fingerprint</dt><dd>{prepared.baseline.policy.recovery_fingerprint}</dd></div><div><dt>Opaque envelope digest</dt><dd>{prepared.baseline.policy.envelope_sha256}</dd></div><div><dt>Receipt authority fingerprint</dt><dd>{prepared.baseline.policy.receipt_fingerprint}</dd></div></dl>
   {#if prepared.baseline.trust.custody_mode==='same-node-local'}<p class="callout warning"><strong>Same-device recovery only.</strong> If this device and its private keys are lost, the R2 backup cannot be recovered. No off-device recovery is configured.</p>{/if}
   <details><summary>Review full public proposal</summary><pre class="install-code">{JSON.stringify(prepared.baseline,null,2)}</pre></details>
   <ol><li>{step>0?'✓ ':''}Approve recovery envelope policy</li><li>{step>1?'✓ ':''}Approve backup scope</li><li>{step>2?'✓ ':''}Publish retained envelope on device, then sign native policy</li><li>Verify recovery custody and import on device</li></ol>
   {#if step<3}<label><input type="checkbox" bind:checked={reviewed} disabled={busy}/> {step===2?'I published the exact approved opaque envelope and reviewed the local policy.':'I reviewed this exact scope and recovery metadata.'}</label>
   <button type="button" class="primary" disabled={!reviewed||busy} onclick={approve}>{busy?'Waiting for passkey…':['Approve recovery envelope','Approve backup scope','Sign native policy'][step]}</button>{#if busy}<button type="button" onclick={()=>controller?.abort()}>Cancel</button>{/if}{/if}
   {#if signed}<p class="hint">Signed documents only. Recovery proof and local import remain required before backup.</p><button type="button" class="primary" onclick={downloadBundle}>Download signed policy bundle</button>{/if}
  {/if}
 {/if}
 {#if notice}<p class="callout" role="status">{notice}</p>{/if}
</section>
