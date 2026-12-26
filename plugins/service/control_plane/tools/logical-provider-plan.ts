// Offline configuration generator: never calls Cloudflare, creates an account
// resource, reads credentials, or runs deploy. Every service name is limited
// to an independent development graph.
import {mkdirSync,writeFileSync} from 'node:fs';
import {resolve,relative} from 'node:path';
import {fileURLToPath,URL} from 'node:url';
const root=fileURLToPath(new URL('../',import.meta.url));
const prefix='wick-cp-logical-lab-',bucket='wick-controlplane-immutable-staging';
type Service={binding:string,service:string,entrypoint:string};
type Role={name:string,main:string,workers_dev:false,preview_urls:false,compatibility_date:string,vars:Record<string,string>,services:Service[],durable_objects?:{bindings:{name:string,class_name:string}[]},migrations?:{tag:string,new_sqlite_classes:string[]}[],r2_buckets?:{binding:string,bucket_name:string}[]};
const svc=(binding:string,role:string,entrypoint:string):Service=>({binding,service:prefix+role,entrypoint});
export function logicalProviderPlan(graph:string){
 if(!/^[0-9a-f]{64}$/u.test(graph)||new Set(graph).size<8)throw Error('Require an independent random 32-byte test graph ID');
 const workspace='logical-lab';
 const common={WORKSPACE_ID:workspace,LOGICAL_SYNC_MODE:'reviewed',LOGICAL_SYNC_GRAPH_ID:graph};
 const identity=svc('SYNC_NODE_IDENTITY','gate','RegistryChunkIdentity'),evidence=svc('JOIN_BASELINE_EVIDENCE','baseline-authority','JoinBaselineEvidence');
 const roles:Role[]=[];const secrets:Record<string,string[]>={},requiredVars:Record<string,string[]>={};
 function role(id:string,main:string,vars:Record<string,string>,services:Service[],secret:string[]=[],additionalVars:string[]=[],durable?:[string,string],r2=false){
  const name=prefix+id;
  roles.push({name,main:'sync/'+main+'.ts',workers_dev:false,preview_urls:false,compatibility_date:'2026-12-17',vars,services,...(durable?{durable_objects:{bindings:[{name:durable[0],class_name:durable[1]}]},migrations:[{tag:'v1',new_sqlite_classes:[durable[1]]}]}:{}),...(r2?{r2_buckets:[{binding:'LOGICAL_IMMUTABLE',bucket_name:bucket}]}:{})});
  if(secret.length)secrets[name]=secret;if(additionalVars.length)requiredVars[name]=additionalVars;
 }
 const accessVars=['ACCESS_TEAM_URL','ACCESS_AUDIENCE','ACCESS_OWNER_SUB','DASHBOARD_ORIGIN'];
 role('source-policy','join-source-policy-entrypoint',{WORKSPACE_ID:workspace,JOIN_GRAPH_ID:graph,JOIN_SOURCE_POLICY_ENABLED:'true'},[identity,svc('JOIN_SOURCE_BASELINE_EVIDENCE','baseline-authority','JoinBaselineEvidence')],[],accessVars);
 role('join','database-join-entrypoint',{WORKSPACE_ID:workspace,JOIN_GRAPH_ID:graph,JOIN_MODE:'reviewed'},[identity,svc('JOIN_SOURCE_TRUST_SIGNER','baseline-owner','BaselineJoinTrustSigner'),svc('JOIN_OWNER_POLICY','source-policy','JoinOwnerPolicy'),svc('JOIN_SOURCE_CUSTODY','source-policy','JoinSourceCustody'),svc('JOIN_RECIPIENT_IDENTITY','gate','RegistryJoinIdentity')],['JOIN_SIGNING_JWK'],[],['JOIN_REGISTRY','JoinAuthorityRegistry']);
 role('mapping','logical-mapping-entrypoint',common,[identity,svc('LOGICAL_JOIN_EVIDENCE','join','PrivateJoinCohortEvidence'),svc('LOGICAL_COHORT_ISSUER','cohort','LogicalCohortIssuer')],[],['LOGICAL_OWNER_POLICY_PUBLIC_JWK','LOGICAL_RECEIPT_PUBLIC_JWK','LOGICAL_REMOTE_APPLY_PUBLIC_JWK'],['LOGICAL_MAPPING_REGISTRY','LogicalMappingRegistry']);
 role('mapping-owner','logical-mapping-owner-entrypoint',{...common,LOGICAL_MAPPING_OWNER_SIGNER_ENABLED:'true'},[identity,svc('LOGICAL_MAPPING_MANAGER','mapping','LogicalMappingManager'),svc('LOGICAL_MAPPING_AUTHORIZATION','owner-stepup','LogicalMappingAuthorization')],['LOGICAL_OWNER_POLICY_SIGNING_JWK'],[...accessVars,'LOGICAL_RECEIPT_PUBLIC_JWK','LOGICAL_REMOTE_APPLY_PUBLIC_JWK']);
 role('policy','logical-policy-entrypoint',common,[identity,evidence,svc('JOIN_POSSESSION','join','PrivateJoinPossession'),svc('LOGICAL_MAPPING_AUTHORITY','mapping','LogicalMappingVerifier')],[],[],['LOGICAL_POLICY_REGISTRY','LogicalPolicyRegistry']);
 role('delivery','logical-sync-entrypoint',{...common,LOGICAL_REMOTE_APPLY_MODE:'reviewed'},[identity,svc('LOGICAL_POLICY','policy','LogicalPolicyVerifier'),svc('LOGICAL_POLICY_REVOKER','policy','LogicalPolicyRevoker'),svc('LOGICAL_STORAGE','storage','PrivateLogicalStorage'),svc('LOGICAL_SIGNER','receipt','LogicalReceiptSigner'),svc('LOGICAL_MAPPING_REVOKER','mapping','LogicalMappingRevoker'),svc('LOGICAL_REMOTE_APPLY_ISSUER','permit','LogicalRemoteApplyPermitIssuer')],[],[],['LOGICAL_SYNC','LogicalSyncRegistry']);
 role('storage','logical-storage-entrypoint',{LOGICAL_SYNC_GRAPH_ID:graph},[svc('LOGICAL_LEASE_VERIFIER','delivery','LogicalLeaseVerifier')],[],[],undefined,true);
 role('receipt','logical-receipt-entrypoint',{},[],['LOGICAL_RECEIPT_SIGNING_JWK']);
 role('permit','logical-apply-permit-entrypoint',common,[svc('LOGICAL_APPLY_EVIDENCE','delivery','LogicalApplyEvidence'),svc('LOGICAL_LOCAL_MAPPING','mapping','LogicalMappingVerifier')],['LOGICAL_REMOTE_APPLY_SIGNING_JWK'],['LOGICAL_RECEIPT_PUBLIC_JWK']);
 // Cohort and current-head signatures are distinct domains with the same
 // existing pinned remote authority key; neither reuses the receipt key.
 role('cohort','logical-cohort-entrypoint',common,[svc('LOGICAL_JOIN_EVIDENCE','join','PrivateJoinCohortEvidence'),svc('LOGICAL_MAPPING_PLAN','mapping','LogicalMappingJoinPlan'),svc('LOGICAL_POLICY_MANAGER','policy','LogicalPolicyManager')],['LOGICAL_COHORT_SIGNING_JWK']);
 const gateBindings=[svc('DATABASE_JOIN_AUTHORITY','join','PrivateJoinAuthority'),svc('DATABASE_JOIN_CHALLENGE','join','PrivateJoinChallenge'),svc('JOIN_REVOKER','join','PrivateJoinRevoker'),svc('LOGICAL_DELIVERY','delivery','LogicalDelivery'),svc('LOGICAL_REVOKER','delivery','LogicalRevoker'),svc('LOGICAL_MAPPING_SETUP','mapping','LogicalMappingSetupDelivery'),svc('LOGICAL_MAPPING_CANDIDATES','mapping','LogicalMappingCandidateReader')];
 const stepupBindings=[svc('LOGICAL_MAPPING_OWNER_SIGNER','mapping-owner','LogicalMappingOwnerSigner')];
 const prerequisites=[
 {name:prefix+'gate',entrypoints:['RegistryChunkIdentity','RegistryJoinIdentity'],requirement:'New isolated Gate, new proof-v1 Registry and owner Access app. No existing live domain or Registry.'},
 {name:prefix+'baseline-authority',entrypoints:['JoinBaselineEvidence'],requirement:'Independent synthetic same-node signed baseline and recovery envelope on this exact graph; no production data.'},
 {name:prefix+'baseline-owner',entrypoints:['BaselineJoinTrustSigner'],requirement:'Independent baseline-owner key and exact source device pin, four public Join pins, same isolated baseline evidence. Do not copy production signer key.'},
 {name:prefix+'owner-stepup',entrypoints:['LogicalMappingAuthorization'],requirement:'Independent test legacy-gate passkey verifier, owner ceremony and one-use challenge namespace; never bind production passkey state.'},
 ];
 return {status:'not-deployable-until-prerequisites-reviewed',workspace,graph,objectPrefix:'logical/v1/'+graph+'/',bucket,roles,secrets,requiredVars,prerequisites,gateBindings,stepupBindings};
}
if(process.argv[1]&&resolve(process.argv[1])===fileURLToPath(import.meta.url)){
 const [graph,out]=process.argv.slice(2);if(!out)throw Error('Usage: node tools/logical-provider-plan.ts <random test graph hex> <output dir>');
 const dir=resolve(out),plan=logicalProviderPlan(graph);mkdirSync(dir,{recursive:true,mode:0o700});
 // No secret values; user must supply independent reviewed test pins and
 // meet all prerequisites before any upload. No deploy command is emitted.
 for(const r of plan.roles)writeFileSync(resolve(dir,r.name+'.json'),JSON.stringify({...r,main:relative(dir,resolve(root,r.main))},null,2)+'\n',{mode:0o600,flag:'wx'});
 writeFileSync(resolve(dir,'REVIEW.json'),JSON.stringify(plan,null,2)+'\n',{mode:0o600,flag:'wx'});
}
