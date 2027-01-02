// Logical sync was removed (Join = R2 restore + mirror follower). These
// tombstones keep the exported class names so a content-only upload still
// matches the Workers' Durable Object namespaces and service bindings.
// Every fetch answers 410 logical_sync_removed; RPC methods no longer exist
// (Gate already answers 410 before calling them). Retire them with the
// deleted_classes migration in ARCHITECTURE.md, then delete this file.
import {DurableObject,WorkerEntrypoint} from 'cloudflare:workers';

export const logicalSyncRemoved='logical_sync_removed';
const gone=()=>Response.json({error:logicalSyncRemoved},{status:410});
class TombstoneObject extends DurableObject{
  override fetch(){return gone();}
  override async alarm(){await this.ctx.storage.deleteAlarm();} // drop alarms left by the old registry
}
class TombstoneEntrypoint extends WorkerEntrypoint{override fetch(){return gone();}}

// Durable Object classes (need the deleted_classes migration).
export class LogicalMappingRegistry extends TombstoneObject{}
export class LogicalPolicyRegistry extends TombstoneObject{}
export class LogicalSyncRegistry extends TombstoneObject{}
// Service entrypoints (removed with their bindings).
export class LogicalMappingManager extends TombstoneEntrypoint{}
export class LogicalMappingVerifier extends TombstoneEntrypoint{}
export class LogicalMappingRevoker extends TombstoneEntrypoint{}
export class LogicalMappingSetupDelivery extends TombstoneEntrypoint{}
export class LogicalMappingCandidateReader extends TombstoneEntrypoint{}
export class LogicalMappingJoinPlan extends TombstoneEntrypoint{}
export class LogicalPolicyManager extends TombstoneEntrypoint{}
export class LogicalPolicyVerifier extends TombstoneEntrypoint{}
export class LogicalPolicyRevoker extends TombstoneEntrypoint{}
export class LogicalDelivery extends TombstoneEntrypoint{}
export class LogicalLeaseVerifier extends TombstoneEntrypoint{}
export class LogicalRevoker extends TombstoneEntrypoint{}
export class LogicalApplyEvidence extends TombstoneEntrypoint{}
export class LogicalMatchHeads extends TombstoneEntrypoint{}
export class PrivateLogicalStorage extends TombstoneEntrypoint{}
export class LogicalMappingAuthorization extends TombstoneEntrypoint{}
