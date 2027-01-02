// Reuse the existing physical authority Worker; append four logical SQLite
// DO classes through an additive migration, never rename/reset the existing
// ChunkProgressRegistry. Owner-policy capabilities remain private named RPCs.
// No R2 bucket, content/receipt signing key, or default public fetch.
export {ChunkProgressRegistry,ChunkCoordinator,ChunkRecipientCoordinator,ChunkPolicyManager,ChunkLeaseVerifier,ChunkReadLeaseVerifier,ChunkAuthorityStatus,BaselinePolicyEligibility,JoinBaselineEvidence,JoinR2ChunkReader,JoinR2ChunkEvidence,PhysicalDeltaCoordinator,PhysicalDeltaLeaseVerifier} from './chunk-progress-entrypoint.ts';
export {ChunkOwnerPolicyManager} from './chunk-owner-policy-entrypoint.ts';
export {KeyEnvelopeOwnerPolicy} from './key-envelope-owner-entrypoint.ts';
export {JoinOwnerPolicy,JoinSourceCustody,JoinAuthorityRegistry,PrivateJoinAuthority,PrivateJoinChallenge,PrivateJoinPossession,PrivateJoinRevoker,PrivateJoinCohortEvidence,PrivateJoinR2RestoreOwner,PrivateJoinR2RestoreAccess,PrivateJoinR2Envelope,JoinMirrorAuthority,LogicalMappingRegistry,LogicalMappingManager,LogicalMappingVerifier,LogicalMappingRevoker,LogicalMappingSetupDelivery,LogicalMappingCandidateReader,LogicalMappingJoinPlan,LogicalPolicyRegistry,LogicalPolicyManager,LogicalPolicyVerifier,LogicalPolicyRevoker,LogicalSyncRegistry,LogicalDelivery,LogicalLeaseVerifier,LogicalRevoker,LogicalApplyEvidence,LogicalMatchHeads} from './compact-join-authority-entrypoint.ts';
