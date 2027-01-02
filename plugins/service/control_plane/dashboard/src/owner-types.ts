import type {RebaselineStatus} from './rebaseline-status.ts';
import type {RebaselineBlockedStage,RebaselineSourceStage,ContinuationOwnerView} from '../../sync/rebaseline-owner-view.ts';
import type { JoinRestoreRowObservation } from '../../sync/join-restore-observation.ts';
// Public dashboard contracts. The Worker response remains untrusted until
// the owner client allowlist validators have checked and copied it.
export type JoinState = 'awaiting-recovery-key' | 'awaiting-authority' | 'awaiting-recovery-proof' | 'awaiting-artifact' | 'expired' | 'resume-required' | 'status-unavailable';
export type MatchState = 'not-verified' | 'matching' | 'different' | 'match';
export type SyncStatus = 'unavailable' | 'not_ready' | 'ready' | 'pending' | 'published' | 'up_to_date' | 'failed';
export type MappingStage = 'waiting-catalog' | 'awaiting-owner' | 'approved';
export type RestoreStage =
  'successor-approved' | 'not-started' | 'awaiting-envelope' | 'envelope-ready' | 'expired-or-revoked' | 'snapshot-validated' | 'resume-required' | 'workspace-recovery-pending' | 'restore-evidence-unavailable';
// Safe diagnostics from the authenticated owner inventory.
export const restoreEvidenceReasons = ['restore-status-timeout','restore-status-unavailable',
  'source-evidence-timeout','source-evidence-unavailable','source-evidence-mismatch',
  'restore-intent-invalid'] as const;
export type RestoreEvidenceReason = typeof restoreEvidenceReasons[number];
export interface RecoveryIdentity {
    sourceRecoveryFingerprint: string;
    recipientRecoveryFingerprint: string;
    keyEpoch: number;
    workspaceRecoveryFingerprint?: string;
}
export interface MatchComponent {
    dataset: string;
    expected: number;
    matched: number;
    pending: number;
    conflicts: number;
    different: number;
}
export const joinStateReasons = ['authority-status-invalid','authority-status-missing','recipient-status-missing','claim-changed','source-not-live','recipient-not-live'] as const;
export type JoinStateReason = (typeof joinStateReasons)[number];
export interface LogicalJoin {
    peerId: string;
    role: 'source' | 'recipient';
    state: JoinState;
    /** Fixed Gate code naming why state is status-unavailable. */
    stateReason?: JoinStateReason;
    sourceTrustExpiresAt: number | null;
    resumeAvailable: boolean;
    mapping: {
        source: MappingStage;
        recipient: MappingStage;
        catalogMatch: 'waiting' | 'matched' | 'different';
        sourceRecords: number | null;
        recipientRecords: number | null;
        matchedRecords: number | null;
    } | null;
    match: MatchState;
    dataMatch?: {
        state: MatchState;
        checkedAt: number;
        components: MatchComponent[];
    };
    matchRecheck?: {
        requestedAt: number;
        status: 'pending' | 'timeout' | 'complete';
    };
    recoveryIdentity?: RecoveryIdentity;
    r2Restore?: RestoreStage;
    r2RestoreReason?: RestoreEvidenceReason;
    r2RestoreRowObservation?: JoinRestoreRowObservation;
    r2Preview?: {
        connectorCount: number;
        customDefinitionCount: number;
        verifiedAt: number;
    };
}
export interface OwnerNode {
    id: string;
    label: string;
    platform: 'linux' | 'android' | 'darwin' | 'windows';
    fingerprint: string;
    createdAt: number;
    lastSeen: number | null;
    revokedAt: number | null;
    version: string | null;
    syncNow?: {
        status: SyncStatus;
    };
    heartbeatStatus?: 'revoked' | 'never' | 'stale' | 'current';
    heartbeatStaleAfterMs?: number;
    wickAdminOrigin?: string;
    nativeRuntime?: import('../../sync/native-runtime-observation.ts').NativeRuntimeState;
    logicalJoins?: LogicalJoin[];
    rebaseline?: RebaselineStatus;
    rebaselineContinuation?:ContinuationOwnerView;
    rebaselineBlockedStage?:RebaselineBlockedStage;
    rebaselineLastSourceStage?:RebaselineSourceStage;
    /** Automatic-policy outcome reason code for this node's rebaseline (no secrets). */
    rebaselineAuto?:{operationId:string;reason:string;at:number};
    joinSuccessor?: {sourceNode:string;
        manifestDigest:string;
        receiptDigest:string;
        keyEpoch:number;
        policyEpoch:number};
}
export interface OwnerEvent {
    operation: string;
    target: string | null;
    reference: string | null;
    at: number;
}
export interface PairingSetup {
    deviceOrigin: string;
    workspaceId: string;
}
export interface OwnerInfrastructure {
    workerName: string | null;
    dashboardOrigin: string;
    deviceOrigin: string | null;
    workspaceId: string;
    registry: 'responding';
    commandSigner: boolean;
    kmsRevoker: boolean;
    snapshotRevoker: boolean;
    syncRequests: boolean;
    storageMetadata?: boolean;
    authorityIntegration?: 'not_linked' | 'not_verified' | 'linked' | 'verified';
    syncReadyDevices?: number;
    ownerPolicyStepUp?: boolean;
    kmsRegistration?: boolean;
    workspaceRecoveryDeposit?: boolean;
    kmsRemoteRelease?: boolean;
    logicalMappingSetup?: boolean;
    logicalJoinToken?: boolean;
    logicalJoinPasskey?: boolean;
    r2JoinRestore?: boolean;
    logicalMatchEnabled?: boolean;
    physicalOwnerSetup?: boolean;
    rebaselineOwnerSetup?: boolean;
}
export interface PendingRevocation {
    node: string;
    targets: string[];
    attempt: number;
    due: number;
    lastAttemptAt: number | null;
    lastErrors: { target: string; code: string }[];
}
export interface OwnerOverview {
    nodes: OwnerNode[];
    events: OwnerEvent[];
    mode: 'manage' | 'readonly';
    pendingRevocations?: number;
    pendingRevocationDetails?: PendingRevocation[];
    pairingSetup?: PairingSetup;
    infrastructure?: OwnerInfrastructure;
}
export interface JoinPasskey {
    ticket: string;
    expiresAt: number;
    nonce: string;
    assertion: Record<string, unknown>;
}
export interface OwnerRequestOptions {
    signal?: AbortSignal;
    request?: typeof fetch;
}
export interface StorageUsage {
    status: 'configured';
    bucketName: string;
    bytes: number;
    objects: number;
    complete: boolean;
    checkedAt: number;
}
export type StorageResult = (StorageUsage | {
    status: 'unavailable' | 'unconfigured';
}) & {
    temporary?: StorageUsage | {
        status: 'unavailable' | 'unconfigured';
    };
};
export type PairingStatus = 'waiting' | 'paired' | 'connected' | 'expired' | 'revoked';
export interface PairingProgress {
    pairingId: string;
    expiresAt: number;
    status: PairingStatus;
    node: OwnerNode | null;
}
export type RevocationResult = OwnerNode & {
    propagation: 'active' | 'local_only' | 'pending' | 'complete';
    pending: ('snapshot' | 'kms' | 'join' | 'logical')[];
};
