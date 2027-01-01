// Private control/security Worker composition. The Gate retains all public
// ingress; storage is a distinct ciphertext-only Worker. Exporting a named
// RPC does not make it public: deploy without routes, workers.dev or preview.
export * from './signed-control-entrypoint.ts';
export {OwnerPolicyStepUpState,OwnerPolicyStepUp,BaselinePolicyAuthorization,BaselinePolicyDelivery,JoinInvitationApproval,JoinInvitationAuthorization} from './owner-policy-stepup-entrypoint.ts';
export {BaselinePolicySigner,BaselineJoinTrustSigner} from './baseline-policy-signer-entrypoint.ts';
export {KeyEnvelopeRegistry,KeyEnvelopePolicyManager,KeyEnvelopePublisher,KeyEnvelopeRecipient,KeyEnvelopeReadiness,KeyEnvelopeReplicaAuthority} from './key-envelope-entrypoint.ts';
export {WorkspaceRecoveryRewrapper} from "../kms/workspace-recovery-rewrap.ts";
export {ApprovalState,ManagementNodeRevoker,OwnerApprovalRPC,NodeApprovalRPC} from '../kms/worker.ts';
export {PrivateCommandSigner} from '../worker/src/private-command-signer.ts';
export {LegacyGatePasskeyPolicyVerifier} from './legacy-gate-passkey-policy-entrypoint.ts';
// The deployment overlay must re-export the original, audited GatePasskeys
// implementation; never substitute a new passkey DO or reset its namespace.
export {LogicalMappingAuthorization} from './logical-tombstones.ts'; // tombstone, see ARCHITECTURE.md
