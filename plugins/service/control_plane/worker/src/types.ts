import type { DeviceBuild } from './device-repair.ts'
import type { BackupV2Env } from './backup-v2.ts'
import type {NativeRuntimeState} from "../../sync/native-runtime-observation.ts";
import type {PhysicalDeltaRPC} from "../../sync/physical-delta-http.ts";
import type {MatchResult} from '../../sync/logical-data-match.ts';
import type {JoinRestoreIntent,JoinRecoveryIdentity,JoinRestoreRenewalScope} from '../../sync/join-r2-restore-policy.ts';
import type {JoinSourceEvidence} from '../../sync/logical-policy.ts';
import type {JoinRecipient,JoinOwnerProof} from './database-join.ts';
import type {JoinR2EnvelopeRPC,JoinR2ChunkRPC} from '../../sync/join-r2-private-http.ts';
import type {MappingSetupRPC} from '../../sync/logical-mapping-setup-http.ts'
import type {JoinChallengeRPC} from "../../sync/join-challenge-http.ts"
import type {LogicalDeliveryRPC} from "../../sync/logical-private-http.ts"
import type {DatabaseJoinAuthority,DatabaseJoinDecision} from "./database-join.ts"
import type {KeyEnvelopePublisherRPC,KeyEnvelopeRecipientRPC} from "../../sync/key-envelope-private-http.ts"
import type {ChunkCoordinatorRPC,ChunkRecipientRPC} from "../../sync/chunk-private-http.ts"
// Shared types for the management Worker. Request bodies stay `unknown`
// until the handler validates them; these describe trusted stored state.

export type Platform = 'linux' | 'android' | 'darwin' | 'windows'

export interface DeviceKey {
  kty: 'EC'
  crv: 'P-256'
  x: string
  y: string
}

export interface NodeRecord {
  id: string
  label: string
  platform: Platform
  fingerprint: string
  tokenHash: string | null
  sequence: number
  createdAt: number
  deviceKey?: DeviceKey
  requiresDeviceProof?: boolean
  legacyDeviceAuthExplicit?: boolean
  lastSeen: number | null
  revokedAt: number | null
  version: string | null
  deltaSyncReadyAt?: number
  nativeRuntime?: NativeRuntimeState
  build?: DeviceBuild
}

export type PublicNode = Omit<NodeRecord,
  'tokenHash' | 'sequence' | 'deviceKey' | 'requiresDeviceProof' | 'legacyDeviceAuthExplicit' | 'deltaSyncReadyAt'>

export interface PairingRecord {
  label: string
  // null is an explicit proof-v1, first-claim invitation.
  fingerprint: string | null
  expiresAt: number
  statusId?: string
  databaseJoin?: DatabaseJoinDecision
}

export interface PairingStatusRecord {
  expiresAt: number
  retainUntil: number
  nodeId: string | null
}

export type CommandKind = 'connector.add' | 'connector.pause' | 'connector.configure' | 'connector.remove'

export interface CommandProposal {
  id: string
  workspace: string
  nodeId: string
  kind: CommandKind
  connectorId: string
  revision: string | null
  issuedAt: number
  expiresAt: number
  order: number
  signature?: string
}

export interface ReceiptRecord {
  result: string
  expiresAt: number
}

export interface SyncJob {
  id: string
  issuedAt: number
  expiresAt: number
  deliveredAt: number | null
  completedAt: number | null
  result: string | null
}

export interface AuditEvent {
  operation: string
  target: string | null
  reference: string | null
  at: number
}

// Synchronous transactional key/value view over the Durable Object SQLite
// storage. No await is allowed inside atomic().
export interface Store {
  atomic<T>(work: (tx: Store) => T): T
  get<T = unknown>(key: string): T | undefined
  put(key: string, value: unknown): void
  remove(key: string): void
  list<T = unknown>(prefix: string, limit?: number): [string, T][]
}

export interface CommandSignerBinding {
  sign(proposal: CommandProposal, proof: { jwt: string, origin: string }): Promise<unknown>
}

export interface RevokerResult {
  workspace?: unknown
  node?: unknown
  revoked?: unknown
}

export interface SnapshotRevoker {
  revokeNode(workspace: string, node: string): Promise<RevokerResult | null | undefined>
}

export interface KmsRevoker {
  apply(operation: 'revoke', actor: { workspace: string, subject: string },
    input: { node: string, permanent: true }): Promise<{ result?: RevokerResult } | null | undefined>
}

export interface RateLimiter {
  limit(options: { key: string }): Promise<{ success: boolean }>
}

export interface WorkerEnv extends BackupV2Env {
  WORKSPACE_ID?: string
  DASHBOARD_ORIGIN?: string
  DASHBOARD_MODE?: string
  ACCESS_TEAM_URL?: string
  ACCESS_AUDIENCE?: string
  ACCESS_OWNER_SUB?: string
  COMMAND_SIGNING_MODE?: string | null
  COMMAND_SIGNING_JWK?: string
  COMMAND_SIGNER?: CommandSignerBinding | null
  COMMAND_SIGNER_ENABLED?: string
  NODE_REQUEST_AUTH?: string
  ENROLLED_SYNC_DEVICE_PROOF?: string
  ENROLLED_SYNC_STAGING?: string
  ENROLLED_SYNC_CHUNK_IDENTITY?: string
  GATE_DELTA_SYNC_REQUESTS?: string
  GATE_MACHINE_INGRESS_ENABLED?: string
  GATE_DEVICE_WAKE_ENABLED?: string
  GATE_WORKER_NAME?: string
  GATE_MACHINE_ORIGIN?: string
  GATE_DATABASE_JOIN_ENABLED?: string
  GATE_JOIN_PASSKEY_REQUIRED?:string
  JOIN_INVITATION_APPROVAL?:{begin(intent:unknown,label:unknown,proof:unknown):Promise<unknown>;
    joinAutoUpdate?(ticketHash:string,change:'progress'|'complete'|'revoke'):Promise<boolean>;
    joinAutoStatus?(ticketHash:string):Promise<{window:string|null;until:number|null;active?:boolean;reason?:string;lastProgressAt?:number;lastDenied?:{reason:string;at:number}}|null>}
  GATE_JOIN_AUTO_RESUME_ENABLED?:string
  GATE_LOGICAL_JOIN_TOKEN_ENABLED?:string
  GATE_LOGICAL_JOIN_AUTO_SOURCE_ENABLED?:string
  GATE_JOIN_BOOTSTRAP_PINS?:string
  DATABASE_JOIN_AUTHORITY?: DatabaseJoinAuthority
  GATE_JOIN_CHALLENGE_INGRESS_ENABLED?: string
  DATABASE_JOIN_CHALLENGE?: JoinChallengeRPC
  GATE_JOIN_R2_RESTORE_ENABLED?:string
  GATE_WORKSPACE_RECOVERY_RELEASE_ENABLED?:string
  GATE_KMS_CORE_RELEASE_ENABLED?:string
  GATE_KMS_REGISTRATION_ENABLED?:string
  GATE_WORKSPACE_RECOVERY_DEPOSIT_ENABLED?:string
  GATE_WORKSPACE_RECOVERY_DEPOSIT_PROPOSALS?:string
  GATE_KMS_UNLOCK_POLICY_ENABLED?:string
  KMS_NODE_APPROVAL?:{stageRegistration?(intent:unknown,credential:unknown,encryptedBundles:unknown):Promise<unknown>;requestRoutine(intent:unknown,credential:unknown):Promise<unknown>;releaseRoutine(intent:unknown,credential:unknown,sessionPublic:string,sessionSignature:string):Promise<unknown>}
  JOIN_R2_ENVELOPE?:JoinR2EnvelopeRPC&{rebaselineValidation?(operation:string,intent:string,credential:string,
      body?:Uint8Array):Promise<string|Uint8Array>;rebaselineValidationBulk?(request:string):Promise<Uint8Array>}
  JOIN_R2_CHUNK_READER?:JoinR2ChunkRPC
  JOIN_R2_RESTORE_OWNER?:{approve(intent:JoinRestoreIntent,decision:DatabaseJoinDecision,recipient:JoinRecipient,proof:JoinOwnerProof):Promise<unknown>;status?(decision:DatabaseJoinDecision,recipient:JoinRecipient):Promise<{state:string;renewalScope?:JoinRestoreRenewalScope;recoveryIdentity?:JoinRecoveryIdentity;preview?:{connectorCount:number;customDefinitionCount:number;verifiedAt:number}}>}
  JOIN_R2_SOURCE_EVIDENCE?:{evidence(workspace:string,source:string,dataset:string,graph:string):Promise<JoinSourceEvidence|null>}
  GATE_WICK_ADMIN_ORIGINS?: string
  GATE_MACHINE_RATE_LIMITER?: RateLimiter
  GATE_PHYSICAL_DELTA_INGRESS_ENABLED?:string
  PHYSICAL_DELTA_COORDINATOR?:PhysicalDeltaRPC
  GATE_CHUNK_INGRESS_ENABLED?: string
  CHUNK_COORDINATOR?: ChunkCoordinatorRPC
  CHUNK_RECIPIENT_COORDINATOR?: ChunkRecipientRPC
  GATE_LOGICAL_SYNC_INGRESS_ENABLED?: string
  GATE_PHYSICAL_MIRROR_ENABLED?: string
  LOGICAL_DELIVERY?: LogicalDeliveryRPC
  GATE_LOGICAL_MAPPING_SETUP_ENABLED?: string
  GATE_LOGICAL_MATCH_ENABLED?: string
  LOGICAL_MAPPING_SETUP?: MappingSetupRPC
  LOGICAL_MAPPING_CANDIDATES?: {candidates(workspace:string):Promise<unknown>;summary?(workspace:string,source:string,recipient:string):Promise<{source:string;recipient:string;catalogMatch:string;sourceRecords:number|null;recipientRecords:number|null;matchedRecords:number|null}>;matchSummary?(workspace:string,source:string,recipient:string,freshAfter?:number):Promise<MatchResult>}
  GATE_KEY_ENVELOPE_INGRESS_ENABLED?: string
  KEY_ENVELOPE_PUBLISHER?: KeyEnvelopePublisherRPC
  KEY_ENVELOPE_RECIPIENT?: KeyEnvelopeRecipientRPC
  REVOCATION_FANOUT_ENABLED?: string
  // Fix / Update targets (plain vars): a version tag or commit; repo = https URL.
  TARGET_CORE_REF?: string
  TARGET_PLUGIN_REF?: string
  TARGET_REPO?: string
  SYNC_AUTHORITY_STATUS_MODE?:string
  SYNC_AUTHORITY_GRAPH_ID?:string
  SYNC_AUTHORITY_STATUS?:{readiness():Promise<unknown>;backupProgress?():Promise<unknown>}
  GATE_OWNER_POLICY_STEPUP_ENABLED?:string
  GATE_BACKUP_SETUP_PROPOSALS?:string
  GATE_PHYSICAL_DELTA_OWNER_ENABLED?:string
  GATE_REBASELINE_OWNER_SETUP_ENABLED?:string
  REBASELINE_SOURCE_NODE_ID?:string
  REBASELINE_VALIDATOR_NODE_ID?:string
  REBASELINE_AUTO_APPROVE?:string
  REBASELINE_SAME_NODE_VALIDATION?:string
  REBASELINE_SAME_NODE_RECOVERY_PUBLIC?:string
  BASELINE_POLICY_DELIVERY?:{rebaselineSource?(intent:string,credential:string,body?:Uint8Array):
      Promise<string>;
      read(intent:unknown,credential:unknown):Promise<unknown>;
      proposePhysical?(intent:unknown,credential:unknown,proposal:unknown):Promise<unknown>}
  OWNER_POLICY_STEPUP?:{rebaselineOverview?(proof:unknown):Promise<unknown>;
      continuationBegin?(ref:unknown,proof:unknown):Promise<unknown>;
      continuationFinish?(ref:unknown,proof:unknown,assertion:unknown):Promise<unknown>;
      rebaselineBegin?(ref:unknown,proof:unknown):Promise<unknown>;
      rebaselineFinish?(ref:unknown,proof:unknown,assertion:unknown):Promise<unknown>;
      rebaselineStatus?(ref:unknown,proof:unknown):Promise<unknown>;
      physicalCandidate?(node:unknown,proof:unknown):Promise<unknown>;
      registrationCandidate?(node:unknown,proof:unknown):Promise<unknown>;
      workspaceRecoveryDepositStatus?(proposal:unknown,proof:unknown):Promise<unknown>;
      begin(kind:unknown,proposal:unknown,proof:unknown):Promise<unknown>;
      finish(kind:unknown,proposal:unknown,proof:unknown,assertion:unknown):Promise<unknown>;
      status?(kind:unknown,proposal:unknown,proof:unknown):Promise<unknown>;
      resume?(kind:unknown,proposal:unknown,proof:unknown):Promise<unknown>}
  STORAGE_METADATA?: {usage(): Promise<unknown>; temporaryUsage?(): Promise<unknown>}
  JOIN_REVOKER?: {revokeNode(workspace:string,node:string):Promise<{workspace:string,node:string,revoked:boolean}>}
  LOGICAL_REVOKER?: {revokeNode(workspace:string,node:string):Promise<{workspace:string,node:string,revoked:boolean}>}
  SNAPSHOT_REVOKER?: SnapshotRevoker
  KMS_REVOKER?: KmsRevoker
  REGISTRY?: DurableObjectNamespace
}

export type JsonObject = Record<string, unknown>

