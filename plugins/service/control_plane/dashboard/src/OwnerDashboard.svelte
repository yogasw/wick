<script lang="ts">
  import { onMount, tick } from 'svelte';
  import {canAutoPoll,startActiveStatusPolling} from './status-polling.ts';
  import {canonicalPhysicalOwnerProposal} from '../../sync/physical-owner-contract.ts';
  import type { OwnerNode, OwnerEvent, OwnerInfrastructure, RegistrationView, PairingSetup, StorageUsage, StorageResult } from './owner-client.ts';
  import BackupOwnerSetup from './BackupOwnerSetup.svelte';
  import BackupProgress from './BackupProgress.svelte';
  import BackupV2Card from './BackupV2Card.svelte';
  import { backupV2RequestLine, formatBytes, legacySyncCollapsed, type BackupV2StatusView } from './backup-v2-view.ts';
  import LogicalMappingSetup from './LogicalMappingSetup.svelte';
  import WorkspaceKMSSetup from './WorkspaceKMSSetup.svelte';
  import RebaselineStatus from './RebaselineStatus.svelte';
  import DeltaProgress from './DeltaProgress.svelte';
  import StatusDetail from './StatusDetail.svelte';
  import {rebaselineBlockedLabel,rebaselineObservedLabel,rebaselineRef,rebaselineRefKey} from './rebaseline-status.ts';
  import PhysicalDeltaSetup from './PhysicalDeltaSetup.svelte';
  import WorkspaceRecoveryDeposit from './WorkspaceRecoveryDeposit.svelte';
  import {
    loadOwnerOverview, loadOwnerAudit, readOwnerKMSRegistration, readOwnerWorkspaceRecoveryDeposit, readOwnerPhysicalSetup, revokeOwnerNode, readOwnerRevocation, requestOwnerDeltaSync, requestOwnerMatchRecheck, syncRequestable,
    createOwnerInvitation, readOwnerPairingStatus, readOwnerStorageStatus, readOwnerBackupV2Status, requestOwnerBackupV2, pairingLabel, LOGOUT_PATH,
  } from './owner-client.ts';
  import { authorizeJoinPasskey, resumeOwnerJoin, approveSuccessorJoin, approveJoinR2Restore, approveOwnerPolicy } from './owner-policy-stepup.ts';
  import { routeFromHash } from './owner-navigation.ts';
  import { sourceRepository, sourceRoot, workerRoles as setupRoles, roleConfigured, deploymentBrief } from './worker-setup.ts';
  import { storageSources, storageSetupBrief } from './storage-setup.ts';
  import {
    relativeTime,
    summarizeNodes,
    nodeHealth,
    STALE_AFTER_MS,
    pairingIntent,
    joinNextAction,
    joinRecipientTarget,
    deviceConnectivity,
    connectivityLabels,
    platformLabels,
    deviceSyncLabel,
    devicePhysicalDeltaLabel,
    deviceRestoreObservation,
    deviceMatchLabel,
    deviceMatchBlocker,
    deviceJoinLabel,
    devicePendingApprovals,
    deviceRuntimeSetupRequired,
    deviceJoinStatusRetry,
    restoreEvidenceExplanation,
    deviceJoinEvidenceObservation,
    rebaselineApprovalRequired,
    rebaselinePeer,
    deviceDeltaStageLabel,
  } from './owner-view.ts';

  let pairingSetup = $state<PairingSetup|null>(null);
  let infrastructure = $state<OwnerInfrastructure|null>(null);
  let storageUsage = $state<StorageUsage|null>(null);
  let temporaryStorage = $state<StorageResult["temporary"]|null>(null);
  let temporaryConnected = $derived(temporaryStorage?.status === 'configured');
  let storageState = $state('unconfigured');
  let storageController: AbortController|undefined;
  let storageLastChecked=0;
  let enrollmentAvailable = $derived(Boolean(pairingSetup));
  let revokeTarget = $state<OwnerNode|null>(null);
  let confirmId = $state('');
  let revokePending = $state(false);
  let syncPending = $state(false);
  let resumePending = $state(null),resumeNotice = $state(null),quietRefreshing = $state(false);
  let restoreReview=$state(null);
  let expandedKmsNode = $state<string | null>(null);
  let expandedDevice = $state<string | null>(null);
  let expandedInfo = $state<string | null>(null);
  type KmsSummary = { label: string; pending: number; checkedAt: number };
  let kmsSummaries = $state<Record<string, KmsSummary>>({});
  type ApprovalSummary = {status:string|null;checkedAt:number};
  let recoverySummaries = $state<Record<string, ApprovalSummary>>({});
  let physicalSummaries = $state<Record<string, ApprovalSummary>>({});
  const approvalLabels = {recovery:'R2 recovery',physical:'DB delta',join:'Join',rkms:'RKMS',rebaseline:'Rebaseline'};
  const summaryRefreshMs = 300_000;
  let summaryWorkspace: string|undefined;
  let summaryRefreshEpoch=$state(0);
  let lastSummaryRefreshEpoch=-1;
  let summaryOffset=0;
  function storeRecoverySummary(id:string,status:string|null){recoverySummaries[id]={status,checkedAt:Date.now()};}
  function storePhysicalSummary(id:string,status:string|null){physicalSummaries[id]={status,checkedAt:Date.now()};}
  let matchPending=$state(null),matchNotice=$state(null);
  let rebaselinePending=$state<string|null>(null);
  type RebaselineAttempt={state:'acknowledged'|'uncertain';notice:string};
  let rebaselineAttempts=$state<Record<string,RebaselineAttempt>>({});
  let rebaselineNotices=$state<Record<string,string>>({});
  function rebaselineAttempt(node:OwnerNode){return node.rebaseline?rebaselineAttempts[rebaselineRefKey(node.rebaseline)]:undefined;}
  let actionResult = $state(null);
  let dialog = $state();
  let cancelButton = $state();
  let nodeHeading = $state();
  let mutationController: AbortController|undefined;

  const sections = [
    { id: 'overview', label: 'Home', eyebrow: 'Workspace overview', icon: 'M3 10l9-7 9 7v11H3zM9 21v-7h6v7', title: 'Wick Gate', description: 'Devices are where Wick runs. R2 is where snapshots are stored. Manage them separately here.' },
    { id: 'devices', label: 'Devices', eyebrow: 'Device registry', icon: 'M3 5h18v12H3zM8 21h8m-4-4v4', title: 'Devices', description: 'Manage Wick devices, keys and sync.' },
    { id: 'storage', label: 'R2', eyebrow: 'Object storage', icon: 'M7 18H6a4 4 0 1 1 .8-7.9A6 6 0 0 1 18 9a4.5 4.5 0 0 1 .5 9H17m-5-7v10m-3-7 3-3 3 3', title: 'R2 Storage', description: 'See the R2 destination for Wick snapshots. Pair devices separately in Devices.' },
    { id: 'security', label: 'Security', eyebrow: 'Protection', icon: 'M12 22s7-3.5 7-10V5l-7-3-7 3v7c0 6.5 7 10 7 10Zm-3-10 2 2 4-4', title: 'Security', description: 'See what Gate verifies, what Wick handles locally, and which remote security features are unavailable.' },
    { id: 'audit', label: 'Audit', eyebrow: 'Evidence', icon: 'M6 3h12v18H6zM9 8h6m-6 4h6m-6 4h4', title: 'Audit log', description: 'Confirmed registry events, separate from R2 usage and encryption status.' },
  ];
  let route = $state(typeof window === 'undefined' ? 'overview' : routeFromHash(window.location.hash));
  const workerSection = { id: 'workers', eyebrow: 'Deployment guide', title: 'Cloudflare Workers', description: 'See the configured roles, what is still missing, and how to prepare a deployment.' };
  let section = $derived(route === 'workers' ? workerSection : sections.find(item => item.id === route.split('/')[0]) ?? sections[0]);
  let pageHeading = $state();
  const themes = [
    ['neutral', 'Neutral'], ['midnight', 'Midnight'], ['paper', 'Warm Paper'],
    ['violet', 'Violet'], ['ocean', 'Ocean'], ['system', 'System'],
  ];
  const hashFor = id => id === 'overview' ? '#home' : '#' + id;
  let profile = $state();
  let profileToggle = $state();
  let keyboardOpen = $state(false);

  function updateKeyboard() {
    const viewport = window.visualViewport;
    const fieldFocused = document.activeElement instanceof HTMLInputElement;
    keyboardOpen = Boolean(viewport && viewport.scale === 1 && fieldFocused && window.innerWidth <= 640
      && window.innerHeight - viewport.height > 120);
  }
  let theme = $state('neutral');
  function setTheme(value) {
    theme = value;
    try { localStorage.setItem('wick-gate-theme', value); } catch { /* storage is optional */ }
  }
  async function changeRoute() {
    if (window.location.hash === '#main-owner') return;
    const next = routeFromHash(window.location.hash);
    if (route === 'devices/pair' && next !== route && !pairPending) resetPairing();
    closeProfile();
    if (next === route) return;
    expandedKmsNode = expandedDevice = expandedInfo = null;
    route = next;
    if(next==='audit'&&!quietRefreshing&&state==='ready')void refreshAudit();
    else if(['devices','devices/pair','overview'].includes(next)&&(!approvalRegistryVerified||updatedAt===null||Date.now()-updatedAt>120_000))void reload(true);
    await tick();
    pageHeading?.focus({preventScroll:true});
    window.scrollTo({top:0, behavior:'instant'});
  }
  function closeProfile(restoreFocus = false) {
    if (!profile?.open) return;
    profile.open = false;
    if (restoreFocus) profileToggle?.focus();
  }
  let state = $state('loading');
  let nodes = $state<OwnerNode[]>([]);
  // Backup v2 per device (same Gate read as the Storage card). Failure keeps
  // the last view; the Storage card shows the raw error.
  let backupV2 = $state<BackupV2StatusView|null>(null);
  async function refreshBackupV2(){ try { backupV2 = await readOwnerBackupV2Status(); } catch { /* shown on the Storage card */ } }
  const backupV2For = (id:string) => backupV2?.devices.find(d => d.device === id) ?? null;
  let backupV2Pending = $state<string|null>(null);
  let backupV2Errors = $state<Record<string,string>>({});
  async function requestBackupV2(nodeId:string, kind:'run'|'status'){
    backupV2Pending = nodeId; backupV2Errors = {...backupV2Errors, [nodeId]: ''};
    try { await requestOwnerBackupV2(nodeId, kind); await refreshBackupV2();
      // The node reports after its wake; re-read a few times.
      for (const ms of [5_000, 20_000, 60_000]) setTimeout(() => void refreshBackupV2(), ms);
    } catch (e) { backupV2Errors = {...backupV2Errors, [nodeId]: e instanceof Error ? e.message : 'request_failed'}; }
    finally { backupV2Pending = null; }
  }
  let pendingRevocations = $state(0);
  let events = $state<OwnerEvent[]>([]);
  let controller: AbortController|undefined;
  let updatedAt = $state<number|null>(null);
  let approvalRegistryVerified = $state(false);
  // Mirrors the Worker's DASHBOARD_MODE; the Worker refuses writes itself.
  let mode = $state<'readonly'|'manage'>('readonly');
  let canWrite = $derived(mode === 'manage' && online && approvalRegistryVerified);
  let now = $state(Date.now());
  let online = $state(typeof navigator === 'undefined' ? true : navigator.onLine !== false);
  let visible = $state(typeof document === 'undefined' || !document.hidden);
  let refreshError = $state('');
  let manualCooldown=$state(false);
  let manualTimer:ReturnType<typeof setTimeout>|undefined;
  function manualRefresh(){
    if(manualCooldown||quietRefreshing)return;
    manualCooldown=true;
    manualTimer=setTimeout(()=>manualCooldown=false,2000);
    if(route==='overview'||route==='storage')void refreshStorage();
    // An ambiguous rebaseline commit is never replayed automatically.
    // Only an explicit fresh status read can confirm it still needs review.
    void reload().then(ok=>{
      if(!ok)return;
      for(const node of nodes){
        const r=node.rebaseline,attempt=rebaselineAttempt(node);
        if(r?.role==='source'&&attempt?.state==='uncertain'&&rebaselineApprovalRequired(node,nodes,infrastructure,canWrite,Date.now(),updatedAt)){
          delete rebaselineAttempts[rebaselineRefKey(r)];
          delete rebaselineNotices[rebaselineRefKey(r)];
        }
      }
    });
  }
  let summary = $derived(summarizeNodes(nodes, now));
  let connectivityCounts = $derived.by(() => {
    const counts = { online: 0, stale: 0, offline: 0, unknown: 0, revoked: 0 };
    for (const node of nodes) counts[deviceConnectivity(node, now, online && approvalRegistryVerified ? updatedAt : null)]++;
    return counts;
  });

  function storeKmsSummary(id: string, view: RegistrationView | null) {
    const pending = (view?.candidate ? 1 : 0) + (view?.registration?.pending.length ?? 0);
    const label = !view ? 'Unavailable' : pending ? 'Approval pending'
      : view.registration ? 'Registered' : 'Not registered';
    kmsSummaries[id] = { label, pending, checkedAt: Date.now() };
  }

  // At most eight rows and three independent owner reads at once. Throttle
  // collapsed summaries across workspace tabs, abort on registry replacement, and let
  // open panels own their status polling and report back immediately.
  $effect(() => {
    const workspace = infrastructure?.workspaceId;
    const kms = infrastructure?.kmsRegistration === true;
    const recovery = infrastructure?.workspaceRecoveryDeposit === true;
    const physical = infrastructure?.physicalOwnerSetup === true && canWrite;
    if (state !== 'ready' || !workspace || !approvalRegistryVerified) {
      kmsSummaries={}; recoverySummaries={}; physicalSummaries={}; summaryWorkspace=undefined; summaryOffset=0;
      return;
    }
    // A stale route transition may already be refreshing the registry.
    // Wait for that single response before starting per-device checks; otherwise
    // the summary effect aborts and repeats its first request on new node data.
    if(quietRefreshing||!online||!visible||route==='devices/pair'||(!canWrite&&route!=='devices'))return;
    if(route!=='devices'&&summaryWorkspace===workspace&&lastSummaryRefreshEpoch===summaryRefreshEpoch)return;
    lastSummaryRefreshEpoch=summaryRefreshEpoch;
    if(summaryWorkspace!==workspace){kmsSummaries={};recoverySummaries={};physicalSummaries={};summaryWorkspace=workspace;summaryOffset=0;}
    const eligible = nodes.filter(node => node.revokedAt === null && node.heartbeatStatus !== 'revoked').map(node => node.id);
    // Advance the bounded window on each registry refresh, including larger
    // workspaces. Unvisited or expired rows explicitly report unknown status.
    const offset=summaryOffset%Math.max(1,eligible.length);
    const ids=eligible.length<=8?eligible:[...eligible.slice(offset),...eligible.slice(0,offset)].slice(0,8);
    summaryOffset=(offset+ids.length)%Math.max(1,eligible.length);
    const controller = new AbortController();
    const fresh=(record:{checkedAt:number}|undefined)=>record&&Date.now()-record.checkedAt<summaryRefreshMs;
    async function readSummaries() {
      for (const id of ids) {
        if (controller.signal.aborted) return;
        const tasks:Promise<void>[]=[];
        if(kms && expandedKmsNode!==id && !fresh(kmsSummaries[id]))tasks.push(
          readOwnerKMSRegistration(id,workspace!,{signal:controller.signal})
            .then(view=>{if(!controller.signal.aborted&&expandedKmsNode!==id)storeKmsSummary(id,view);})
            .catch(()=>{if(!controller.signal.aborted&&expandedKmsNode!==id)storeKmsSummary(id,null);}));
        if(recovery && expandedDevice!==id && !fresh(recoverySummaries[id]))tasks.push(
          readOwnerWorkspaceRecoveryDeposit(id,workspace!,{signal:controller.signal})
            .then(view=>{if(!controller.signal.aborted&&expandedDevice!==id)storeRecoverySummary(id,view.status);})
            .catch(()=>{if(!controller.signal.aborted&&expandedDevice!==id)storeRecoverySummary(id,null);}));
        if(physical && expandedDevice!==id && !fresh(physicalSummaries[id]))tasks.push(
          readOwnerPhysicalSetup(id,workspace!,canonicalPhysicalOwnerProposal,{signal:controller.signal})
            .then(view=>{if(!controller.signal.aborted&&expandedDevice!==id)storePhysicalSummary(id,view.status);})
            .catch(()=>{if(!controller.signal.aborted&&expandedDevice!==id)storePhysicalSummary(id,null);}));
        await Promise.all(tasks);
      }
    }
    queueMicrotask(() => void readSummaries());
    return () => controller.abort();
  });
  function approvalsFor(node:OwnerNode){
    return devicePendingApprovals(node,infrastructure,canWrite,now,online&&approvalRegistryVerified?updatedAt:null,
      recoverySummaries[node.id],physicalSummaries[node.id],kmsSummaries[node.id],nodes)
      .filter(kind=>(kind!=='physical'||!runtimeSetupFor(node))&&(kind!=='rebaseline'||!rebaselineAttempt(node)&&!rebaselinePending));
  }

  function runtimeSetupFor(node:OwnerNode) {
    return canWrite&&approvalRegistryVerified&&deviceRuntimeSetupRequired(node,infrastructure?.physicalOwnerSetup,now,online);
  }
  function joinRetryFor(node:OwnerNode) {
    return canWrite&&approvalRegistryVerified&&online&&deviceJoinStatusRetry(node,now,updatedAt);
  }
  let pendingApprovalDevices = $derived(nodes.filter(node=>approvalsFor(node).length>0||runtimeSetupFor(node)).length);
  function approvalCheckUnknown(node:OwnerNode){
    if(!canWrite||!infrastructure||node.revokedAt!==null||node.heartbeatStatus==='revoked')return false;
    const current=(view:{checkedAt:number}|undefined)=>Boolean(online&&approvalRegistryVerified&&view&&now-view.checkedAt<=STALE_AFTER_MS);
    return Boolean(infrastructure.workspaceRecoveryDeposit&&(!current(recoverySummaries[node.id])||!recoverySummaries[node.id]?.status)
      ||infrastructure.physicalOwnerSetup&&(!current(physicalSummaries[node.id])||!physicalSummaries[node.id]?.status||physicalSummaries[node.id]?.status==='unavailable')
      ||infrastructure.kmsRegistration&&(!current(kmsSummaries[node.id])||kmsSummaries[node.id]?.label==='Unavailable'));
  }

  function toggleDevice(id: string) {
    expandedDevice = expandedDevice === id ? null : id;
    if (expandedKmsNode !== expandedDevice) expandedKmsNode = null;
  }

  function toggleKms(id: string) {
    const next = expandedKmsNode === id ? null : id;
    expandedDevice = id;
    expandedKmsNode = next;
  }

  async function openRecipient(id: string, targetId: string) {
    expandedDevice = id;
    expandedKmsNode = null;
    await tick();
    const target = document.getElementById(targetId);
    target?.focus({ preventScroll: true });
    target?.scrollIntoView({ block: 'start' });
  }

  function kmsSummaryLabel(id: string) {
    const record = kmsSummaries[id];
    return record && now - record.checkedAt <= STALE_AFTER_MS ? record.label : 'Not checked';
  }
  let workerRoles = $derived(infrastructure ? 1 + Number(infrastructure.commandSigner) + Number(infrastructure.kmsRevoker) : null);
  let workerBrief = $derived(deploymentBrief(infrastructure));
  let storageBrief = $derived(storageSetupBrief(infrastructure, summary.active));
  let storageConnected = $derived(storageState === 'configured' && storageUsage !== null);
  let authorityStatus = $derived(infrastructure?.authorityIntegration ?? (storageConnected ? 'not_verified' : 'not_linked'));
  let authorityLabel = $derived(({not_linked:'Not linked',not_verified:'Not verified',linked:'Linked',verified:'Verified'})[authorityStatus]);
  let nativeSyncLabel = $derived(!infrastructure ? 'Unknown' : !infrastructure.syncRequests ? (infrastructure.physicalOwnerSetup ? 'Off · DB delta syncs on its own schedule' : 'Disabled (Gate sync requests not enabled)') : infrastructure.syncReadyDevices > 0 ? `Enabled · ${infrastructure.syncReadyDevices} ready` : 'Enabled; no verified native readiness');
  let storageLabel = $derived(storageConnected && temporaryConnected ? '2 buckets connected' : storageConnected ? 'Metadata connected' : storageState === 'loading' ? 'Checking…' : storageState === 'unavailable' ? 'Metadata unavailable' : 'Not connected');
  function storageBytes(value:number) {
    const units = ['B','KiB','MiB','GiB','TiB'];
    let size = value, u = 0;
    while (size >= 1024 && u < units.length - 1) { size /= 1024; u++; }
    return new Intl.NumberFormat('en',{maximumFractionDigits:u ? 2 : 0}).format(size) + ' ' + units[u];
  }
  function observedBytes(usage:StorageUsage) { return (usage.complete ? '' : '≥ ') + storageBytes(usage.bytes); }
  async function refreshStorage() {
    if(storageState==='loading'||!online||!visible||!approvalRegistryVerified)return;
    const active = new AbortController();
    storageController = active;
    storageState = 'loading';
    storageUsage = null;
    temporaryStorage = null;
    try {
      const result = await readOwnerStorageStatus({signal:active.signal});
      if (active !== storageController || active.signal.aborted) return;
      storageLastChecked=Date.now();
      storageState = result.status;
      storageUsage = result.status === 'configured' ? result : null;
      temporaryStorage = result.temporary ?? null;
    } catch {
      if (active === storageController && !active.signal.aborted) {storageLastChecked=Date.now();storageState = 'unavailable';}
    }
  }
  $effect(() => {
    if (state !== 'ready' || !approvalRegistryVerified || !infrastructure?.storageMetadata) {
      storageController?.abort();
      storageUsage = null;
      temporaryStorage = null;
      storageState = 'unconfigured';storageLastChecked=0;
      return;
    }
    if(online&&visible&&['overview','storage'].includes(route)&&Date.now()-storageLastChecked>=300_000)queueMicrotask(()=>{if(online&&visible&&['overview','storage'].includes(route))void refreshStorage();});
  });
  let storageHelpOpen = $state(false);
  let storageCopied = $state(false);
  let storageCopyError = $state(false);
  async function copyStorageBrief() {
    storageCopyError = false;
    try { await navigator.clipboard.writeText(storageBrief); storageCopied = true; }
    catch { storageCopied = false; storageCopyError = true; }
  }
  let briefCopied = $state(false);
  let briefCopyError = $state(false);
  async function copyWorkerBrief() {
    briefCopyError = false;
    try { await navigator.clipboard.writeText(workerBrief); briefCopied = true; }
    catch { briefCopied = false; briefCopyError = true; }
  }
  let heartbeatRecent = $derived(summary.active - summary.never - summary.quiet);
  let stale = $derived(state === 'ready' && updatedAt !== null && now - updatedAt > STALE_AFTER_MS);

  // A Gate-first invitation contains the endpoint, workspace, and one-time ticket.
  let pairLabel = $state('');
  let pairDatabase = $state('new');
  let pairSource = $state('');
  // Owner-chosen auto-approve window for this Join (sync/join-policy.ts).
  let pairAutoApprove = $state('24h');
  let pairInstallation = $state('existing');
  let pairPending = $state(false);
  let pairResult = $state(null);
  let pairError = $state('');
  let pairCopied = $state(false);
  let pairStatus = $state(null);
  let pairPollError = $state('');
  let pairController;
  let pairClock = $state(performance.now());
  let pairRemaining = $derived(pairResult ? Math.min(300, Math.max(0, Math.ceil((pairResult.monotonicDeadline - pairClock) / 1000))) : 0);
  // Join = owner-approved R2 restore + read-only mirror. Merge is deferred.
  let pairIntent = $derived(pairingIntent(pairDatabase, pairSource, infrastructure, nodes));
  let pairUsesSource = $derived(pairIntent.usesSource);
  let pairValid = $derived(pairingLabel(pairLabel) && enrollmentAvailable && pairIntent.available);
  const pairMessages = {
    access_required: 'Pairing was denied. Check your Cloudflare Access session and the dashboard origin.',
    owner_reauth_required: 'Join requires fresh owner authentication. Sign out of Gate only, sign in again, and generate within 60 seconds.',
    database_join_mirror_required: 'Join needs the physical mirror path (GATE_PHYSICAL_MIRROR_ENABLED) on Gate; merge-style Join was removed.',
    database_join_unavailable: 'The source device or private Join authority could not authorize this invitation. Check the source has a verified backup and heartbeat, then try again.',
    conflict: 'Pairing could not be confirmed because the registry state changed. Reload and try again.',
    join_passkey_required: 'Confirm the exact Join invitation with your passkey before generating a token.',
    join_passkey_unavailable: 'The private Join approval service did not respond. No token was generated.',
    join_passkey_configuration: 'Join passkey configuration is not ready. Contact the Gate administrator.',
    join_passkey_intent: 'Join invitation scope could not be validated. Refresh and try again.',
    join_passkey_access: 'The existing Gate session could not be verified for Join. No token was generated.',
    join_passkey_state: 'The private approval registry did not respond. No token was generated.',
    join_passkey_busy: 'A passkey challenge is already being prepared. Wait a moment and try again.',
    join_passkey_not_enrolled: 'No passkey was found for the verified Gate owner. Contact the Gate administrator before enrolling or resetting a passkey.',
    join_passkey_legacy_unavailable: 'The existing Gate passkey verifier could not prepare a challenge. No token was generated.',
    join_passkey_options: 'The existing passkey verifier returned invalid challenge options. No token was generated.',
    owner_stepup_cancelled: 'Passkey approval cancelled. No pairing token was generated.',
    invalid_challenge: 'Gate returned an invalid passkey challenge. No pairing token was generated.',
    read_only: 'The dashboard is read-only. Pairing is disabled.',
    registry_limit: 'Too many active pairing codes. Wait for an existing code to expire, then try again.',
    invalid_request: 'The registry rejected the request. Check the device label.',
    invalid_pairing: 'Enter a label of up to 80 characters.',
    invalid_response: 'The registry returned an unexpected pairing response. The code is hidden.',
    unavailable: 'The registry is unreachable. No pairing code was confirmed. Try again.',
  };
  const dates = new Intl.DateTimeFormat('en-GB', {
    year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false, timeZoneName: 'shortOffset',
  });
  const labels = {
    'pairing.created': 'Pairing code created',
    'node.enrolled': 'Node paired',
    'node.revoked': 'Node access revoked',
    'node.revocation_complete': 'Revocation confirmed by all services',
    'command.queued': 'Command queued',
    'command.applied': 'Command applied',
    'command.rejected': 'Command rejected',
    'command.failed': 'Command failed',
    'sync.requested': 'Delta sync requested',
    'sync.published': 'Device reported changes published',
    'sync.up_to_date': 'Device reported no pending changes',
    'sync.failed': 'Device reported sync failure',
  };
  const messages = {
    access_required: 'Owner access required. Reopen the dashboard through its Cloudflare Access hostname and try again.',
    unavailable: 'Could not reach the management API. Check your connection and the /v1 route on this origin.',
    invalid_response: 'The management API returned an unexpected response. Check the /v1 route and API version.',
    rate_limited: 'Management API rate limit reached. Try refreshing later.',
  };

  function localTime(time) {
    return time === null ? '—' : dates.format(time);
  }

  function countdown(seconds) {
    const m = Math.floor(seconds / 60);
    const s = String(seconds % 60).padStart(2, '0');
    return m + ':' + s;
  }

  async function submitPairing(event) {
    event.preventDefault();
    if (!canWrite || !enrollmentAvailable || pairPending || !online || !pairValid) return;
    const label = pairLabel.trim();
    pairError = '';
    pairResult = null;
    pairStatus = null;
    pairPollError = '';
    pairCopied = false;
    pairPending = true;
    const active = new AbortController();
    pairController = active;
    try {
      const sourceNode=pairIntent.sourceNode, setup=pairingSetup;
      const passkey=sourceNode&&infrastructure?.logicalJoinPasskey===true?await authorizeJoinPasskey(label,sourceNode,{signal:active.signal}):null;
      if(active!==pairController)return;
      const result = await createOwnerInvitation({ label, setup,sourceNode,passkey,autoApprove:passkey?pairAutoApprove:null }, { signal: active.signal });
      if (active !== pairController) return;
      pairClock = performance.now();
      pairResult = { ...result, label, monotonicDeadline: pairClock + (result.expiresAt - result.serverTime) };
      pairStatus = {status:'waiting', node:null};
      now = Date.now();
    } catch (error) {
      if (active !== pairController) return;
      pairError = error?.name==='NotAllowedError'?pairMessages.owner_stepup_cancelled:pairMessages[error?.code??error?.message] ?? pairMessages.unavailable;
    } finally {
      if (active === pairController) {
        pairPending = false;
        pairController = undefined;
      }
    }

  }

  function resetPairing() {
    pairResult = null;
    pairStatus = null;
    pairPollError = '';
    pairError = '';
    pairCopied = false;
    pairLabel = '';
    pairDatabase = 'new';pairSource='';
    pairInstallation = 'existing';
  }

  function logout() {
    // A full navigation, so Access clears its cookie and the page state goes
    // with it. Not offered while a write is in flight: its result would be lost.
    if (revokePending || pairPending || syncPending) return;
    controller?.abort();
    pairController?.abort();
    resetPairing();
    window.location.assign(LOGOUT_PATH);
  }

  async function copyTicket() {
    if (!pairResult?.ticket || pairRemaining <= 0 || pairStatus?.status !== 'waiting') return;
    try {
      await navigator.clipboard.writeText(pairResult.ticket);
      pairCopied = true;
    } catch {
      pairCopied = false;
      pairError = 'Clipboard access is unavailable. Select and copy the code manually.';
    }
  }

  async function refreshAudit(){
    if(quietRefreshing||!online||!visible)return;
    quietRefreshing=true;
    const active=new AbortController();
    controller=active;
    try{
      const value=await loadOwnerAudit({signal:active.signal});
      if(active!==controller||!online)return;
      events=value;refreshError='';
    }catch(error){
      approvalRegistryVerified=false;
      events=[];
      refreshError=Object.hasOwn(messages,error?.code)?error.code:'unavailable';
      if(refreshError==='access_required'){state=refreshError;nodes=[];infrastructure=null;pairingSetup=null;updatedAt=null;}
    }finally{if(active===controller)quietRefreshing=false;}
  }

  async function reload(quiet=false, automatic=false) {
    const mutationRefresh=!quiet&&(syncPending||revokePending);
    if((quietRefreshing&&!mutationRefresh)||!online||!visible||
       (automatic&&!canAutoPoll())||(!mutationRefresh&&(resumePending||syncPending||revokePending||pairPending||matchPending||rebaselinePending)))return;
    if(mutationRefresh)approvalRegistryVerified=false;
    quietRefreshing=true;
    controller?.abort();
    const active = new AbortController();
    controller = active;
    const includeAudit=route==='audit';
    if(state!=='ready'){state='loading';approvalRegistryVerified=false;}
    try {
      const result = await loadOwnerOverview({ signal: active.signal, includeAudit });
      if (active !== controller || !online) return;
      if(!quiet){kmsSummaries={}; recoverySummaries={}; physicalSummaries={};summaryRefreshEpoch++;}
      nodes = result.nodes;
      void refreshBackupV2();
      pendingRevocations = result.pendingRevocations ?? 0;
      if(includeAudit)events = result.events;
      mode = result.mode;
      pairingSetup = result.pairingSetup ?? null;
      infrastructure = result.infrastructure ?? null;
      updatedAt = Date.now();
      approvalRegistryVerified = true;
      refreshError='';
      state = 'ready';
      return true;
    } catch (error) {
      if(active===controller){
        approvalRegistryVerified=false;
        refreshError=Object.hasOwn(messages,error?.code)?error.code:'unavailable';
        if(state!=='ready'||refreshError==='access_required')state=refreshError;
        if(refreshError==='access_required'){nodes=[];events=[];infrastructure=null;pairingSetup=null;updatedAt=null;}
      }
      return false;
    }finally{
      if(active===controller)quietRefreshing=false;
      // A route switch during a single in-flight read must still load Audit.
      if(active===controller&&!includeAudit&&route==='audit'&&refreshError==='')void refreshAudit();
    }
  }

  const joinStatusText={
    'awaiting-recovery-key':'Waiting for recipient recovery key',
    'awaiting-authority':'Waiting for Join authority',
    'awaiting-recovery-proof':'Verifying recovery possession',
    'awaiting-artifact':'Recovery verified',
    'resume-required':'Recovery authorization expired',
    expired:'Recovery authorization expired',
    'status-unavailable':'Join status unavailable'
  };
  // Gate names why a Join status could not be confirmed (fixed codes only).
  const joinStateReasonText:Record<string,string>={
    'authority-status-invalid':'Join authority timed out or returned no valid status; Retry status refreshes it.',
    'authority-status-missing':'Join authority cannot report recipient status (Security Worker lacks resumeStatus).',
    'recipient-status-missing':'Recipient recovery record not found for this Join.',
    'claim-changed':'The Join claim or device enrollment changed during the check; refresh.',
    'source-not-live':'The source device enrollment is not current.',
    'recipient-not-live':'The recipient device enrollment is not current.'
  };
  const mappingStatusText={'waiting-catalog':'Preparing catalog','awaiting-owner':'Waiting for owner approval',approved:'Approved'};
  function rebaselineFresh(){
    return online&&approvalRegistryVerified&&updatedAt!==null&&now-updatedAt<=STALE_AFTER_MS;
  }
  async function submitContinuation(node:OwnerNode){
    const current=nodes.find(n=>n.id===node.id),c=current?.rebaselineContinuation;
    if(!current||!c||c.status!=='authorization-required'||!canWrite||!rebaselineFresh()||
      rebaselinePending||resumePending||syncPending||revokePending||pairPending||matchPending||mutationController)return;
    const key='continuation:'+c.ref.operationId,active=new AbortController();mutationController=active;rebaselinePending=key;
    delete rebaselineNotices[key];
    let commitStarted=false;
    try{
      await approveOwnerPolicy('rebaseline-continuation',c.ref,{signal:active.signal,onCommitStarted:()=>{commitStarted=true;}});
      rebaselineNotices[key]='One final continuation authorized. Configure the exact protected source grant shown after refresh. No snapshot capture is approved.';
    }catch{
      rebaselineNotices[key]=commitStarted?'Authorization response uncertain. Refresh the status; do not repeat automatically.':'Passkey cancelled or authorization denied. Existing backup is unchanged.';
    }finally{rebaselinePending=null;mutationController=undefined;await reload(true);}
  }
  async function submitRebaseline(node:OwnerNode){
    const current=nodes.find(n=>n.id===node.id),r=current?.rebaseline;
    if(!current||!r||rebaselinePending||resumePending||syncPending||revokePending||pairPending||matchPending||mutationController||
      rebaselineAttempt(current)||!rebaselineApprovalRequired(current,nodes,infrastructure,canWrite,Date.now(),updatedAt))return;
    const key=rebaselineRefKey(r),active=new AbortController();mutationController=active;rebaselinePending=key;delete rebaselineNotices[key];
    let commitStarted=false;
    try{
      await approveOwnerPolicy('rebaseline',rebaselineRef(r),{signal:active.signal,onCommitStarted:()=>{commitStarted=true;}});
      rebaselineAttempts[key]={state:'acknowledged',notice:'Approval recorded. Wick will stage and validate the new snapshot automatically.'};
    }catch(e){
      if(commitStarted)rebaselineAttempts[key]={state:'uncertain',notice:'Approval response could not be confirmed. Refresh status before any retry.'};
      else rebaselineNotices[key]=e?.name==='NotAllowedError'||e?.message==='owner_stepup_cancelled'?'Passkey cancelled. Existing backup is unchanged.':'Approval unavailable. Refresh status and retry.';
    }finally{
      rebaselinePending=null;mutationController=undefined;await reload(true);
    }
  }
  async function submitSuccessor(node: OwnerNode) {
    const current = nodes.find((n) => n.id === node.id),
      next = current?.joinSuccessor
    if (
      !current ||
      !next ||
      resumePending ||
      syncPending ||
      revokePending ||
      !approvalsFor(current).includes('successor')
    )
      return
    resumePending = node.id
    resumeNotice = null
    const active = new AbortController()
    mutationController = active
    let committed = false
    try {
      await approveSuccessorJoin(node.id, next, {
        signal: active.signal,
        onCommitStarted: () => {
          committed = true
        },
      })
      resumeNotice = {
        nodeId: node.id,
        text: 'Current backup restore approved. Wick will verify the same enrolled recipient and encrypted snapshot. Live install and Data match remain separate.',
      }
    } catch (e) {
      resumeNotice = {
        nodeId: node.id,
        text: committed
          ? 'Approval response could not be confirmed. Refresh status before any retry.'
          : e?.message === 'owner_stepup_cancelled' || e?.name === 'NotAllowedError'
            ? 'Passkey cancelled. Existing pairing and backup are unchanged.'
            : 'Current backup review unavailable. Refresh status.',
      }
    } finally {
      resumePending = null
      mutationController = undefined
      await reload(true)
    }
  }
  async function submitResume(node){
    if(!canWrite||resumePending||syncPending||revokePending||node.revokedAt!==null||!node.logicalJoins?.some(j=>j.resumeAvailable))return;
    resumePending=node.id;resumeNotice=null;
    const active=new AbortController();mutationController=active;
    try{await resumeOwnerJoin(node.id,{signal:active.signal});resumeNotice={nodeId:node.id,text:'Resume approved. Both devices will retry recovery proof automatically.'};}
    catch(e){resumeNotice={nodeId:node.id,text:e?.message==='owner_stepup_cancelled'||e?.name==='NotAllowedError'?'Passkey cancelled. Existing pairing is unchanged.':'Resume unavailable. Check both devices and refresh before retrying.'};}
    finally{resumePending=null;mutationController=undefined;await reload(true);}
  }
  async function continueR2Join(node,join){
    if(!canWrite||resumePending||syncPending||revokePending||!infrastructure?.r2JoinRestore||join.role!=='recipient'||join.state!=='awaiting-artifact'||!['not-started','resume-required'].includes(join.r2Restore))return;
    resumePending=node.id;resumeNotice=null;restoreReview=null;
    const active=new AbortController();mutationController=active;
    try{await approveJoinR2Restore(node.id,join.peerId,{signal:active.signal});resumeNotice={nodeId:node.id,text:'R2 restore approved. Wick will prepare the encrypted recovery envelope and verify the original backup. Data match is not yet verified.'};}
    catch(e){resumeNotice={nodeId:node.id,text:e?.message==='owner_stepup_cancelled'||e?.name==='NotAllowedError'?'Passkey cancelled. Existing pairing is unchanged.':'R2 continuation unavailable. Refresh and retry.'};}
    finally{resumePending=null;mutationController=undefined;await reload(true);}
  }
  async function recheckMatch(node,join){
    if(!canWrite||matchPending||!infrastructure?.logicalMatchEnabled||join.mapping?.source!=='approved'||join.mapping.recipient!=='approved')return;
    const recipient=join.role==='recipient'?node.id:join.peerId,source=join.role==='source'?node.id:join.peerId;
    matchPending=recipient;matchNotice=null;
    try{await requestOwnerMatchRecheck(recipient,source);matchNotice={recipient,text:'Waiting for fresh signed evidence from both devices.'};}
    catch{matchNotice={recipient,text:'Recheck unavailable. Confirm both devices and the approved mapping, then try again.'};}
    finally{matchPending=null;await reload(true);}
  }
  const syncStatusText = {
    unavailable: 'Sync is unavailable in this deployment. Complete the R2 and native sync setup first.',
    not_ready: 'Waiting for the device to report sync readiness in a verified heartbeat.',
    ready: 'Ready to sync changes',
    pending: 'Sync requested',
    published: 'Device reported changes published',
    up_to_date: 'Device reported no pending changes',
    failed: 'Device reported sync failure',
  };

  async function submitSync(node) {
    if (!canWrite || state !== 'ready' || revokePending || syncPending ||
        node.revokedAt !== null || !syncRequestable.has(node.syncNow?.status)) return;
    const active = new AbortController();
    mutationController = active;
    syncPending = true;
    try {
      await requestOwnerDeltaSync(node.id, { signal: active.signal });
      if (active !== mutationController) return;
      actionResult = { error: false, text: 'Delta sync requested for ' + node.label +
        '. Wick will upload pending changes, if any.' };
    } catch (error) {
      if (active !== mutationController) return;
      actionResult = { error: true, text: error?.code === 'registry_limit'
        ? 'A sync was requested recently. Check the current request before trying again.'
        : error?.code === 'conflict'
          ? node.label + ' is not ready for Sync now. It must report readiness in a recent heartbeat; try again after the next one.'
          : error?.code === 'node_unavailable'
            ? 'Device not found. Check the latest list.'
            : 'Delta sync request not confirmed. Check the device status before trying again.' };
    }
    // No automatic mutation retries; a lost response may have committed.
    if (active === mutationController) {
      await reload();
      if (active === mutationController) {
        mutationController = undefined;
        syncPending = false;
        nodeHeading?.focus();
      }
    }
  }

  async function openRevoke(node, retry = false) {
    if (!canWrite || revokePending || syncPending || state !== 'ready' || (!retry && node.revokedAt !== null)) return;
    revokeTarget = node;
    confirmId = '';
    actionResult = null;
    await tick();
    dialog?.showModal();
    cancelButton?.focus();
  }

  function closeRevoke() {
    if (revokePending) return;
    dialog?.close();
  }

  function revocationResult(node) {
    if (node.propagation === 'pending') return {
      error: true, retryNode: node,
      text: 'The local registry revoked access for ' + node.label + '. Revocation is still pending in other services.',
    };
    if (node.propagation === 'complete') return {
      text: 'The registry, snapshot storage, and KMS confirmed revocation for ' + node.label + '.',
    };
    if (node.propagation === 'local_only') return {
      text: 'The registry confirmed revocation for ' + node.label + '. Other services have not confirmed it yet.',
    };
    return {error:true,text:'The registry still shows the node as active. Revocation is not confirmed.'};
  }

  async function submitRevoke(event) {
    event.preventDefault();
    const target = revokeTarget;
    if (!canWrite || revokePending || !target || confirmId !== target.id) return;
    revokePending = true;
    const active = new AbortController();
    mutationController = active;
    try {
      const node = await revokeOwnerNode(target.id, { signal: active.signal });
      if (active !== mutationController) return;
      actionResult = revocationResult(node);
    } catch (error) {
      if (active !== mutationController) return;
      actionResult = {
        error: true,
        text: error?.code === 'read_only'
          ? 'The dashboard is read-only. Revocation is disabled.'
          : error?.code === 'access_required'
          ? 'Revocation was denied. Check your Cloudflare Access session and the dashboard origin.'
          : error?.code === 'node_unavailable'
            ? 'Node not found. Refresh the registry and check the list.'
            : 'Revocation is not confirmed. Check the registry before trying again.',
      };
      if (error?.code === 'unavailable' || error?.code === 'invalid_response') {
        try {
          const readback = await readOwnerRevocation(target.id, { signal: active.signal });
          if (active !== mutationController) return;
          actionResult = revocationResult(readback);
        } catch {
          // A lost response is not permission to retry a mutation silently.
        }
      }
    }
    // Refresh even if the response was lost; it is unsafe to auto-retry or
    // assume the mutation did not commit. Never retain stale node status.
    await reload();
    if (active !== mutationController) return;
    mutationController = undefined;
    revokePending = false;
    dialog?.close();
    nodeHeading?.focus();
  }

  // The owner-authenticated status endpoint correlates exactly this invitation
  // with its enrolled node. Never infer a match from a friendly device label.
  $effect(() => {
    const id = pairResult?.pairingId;
    const monotonicDeadline = pairResult?.monotonicDeadline;
    if (!id || route !== 'devices/pair') return;
    const active = new AbortController();
    let timer;
    const poll = async () => {
      let terminal = false;
      if(!canAutoPoll()&&performance.now()<monotonicDeadline){timer=setTimeout(poll,5000);return;}
      if(performance.now()>=monotonicDeadline){pairResult.ticket='';if(pairStatus?.status==='waiting')pairStatus={status:'unconfirmed',node:null};return;}
      try {
        const result = await readOwnerPairingStatus(id, {signal:active.signal});
        if (active.signal.aborted || pairResult?.pairingId !== id) return;
        pairStatus = result;
        pairPollError = '';
        if (result.status !== 'waiting') pairResult.ticket = '';
        terminal = ['connected','expired','revoked'].includes(result.status);
      } catch (error) {
        if (active.signal.aborted || pairResult?.pairingId !== id) return;
        pairPollError = 'Could not check the registry. Retrying…';
      }
      if (performance.now() >= monotonicDeadline) {
        pairResult.ticket = '';
        if (!terminal && pairStatus?.status === 'waiting') pairStatus = {status:'unconfirmed',node:null};
        if (pairPollError) pairPollError = 'Registry status could not be confirmed before the timeout. Check Devices.';
        return;
      }
      if (!terminal && !active.signal.aborted) timer = setTimeout(poll, pairPollError ? 15000 : 5000);
    };
    void poll();
    return () => {active.abort();clearTimeout(timer);};
  });

  // Count the ticket down once per second, only while one is on screen.
  $effect(() => {
    if (!pairResult) return;
    const timer = setInterval(() => { now = Date.now(); pairClock = performance.now(); }, 1000);
    return () => clearInterval(timer);
  });

  onMount(() => {
    try {
      const stored = localStorage.getItem('wick-gate-theme');
      const migrated = stored === 'light' ? 'neutral' : stored === 'dark' ? 'midnight' : stored;
      if (themes.some(([value]) => value === migrated)) theme = migrated;
    } catch { /* storage is optional */ }
    window.addEventListener('hashchange', changeRoute);
    window.visualViewport?.addEventListener('resize', updateKeyboard);
    window.addEventListener('focusin', updateKeyboard);
    window.addEventListener('focusout', updateKeyboard);
    const goOnline = () => { online = true; };
    const visibility = () => { visible = !document.hidden; };
    document.addEventListener('visibilitychange',visibility);
    const goOffline = () => { online = false; approvalRegistryVerified=false; };
    window.addEventListener('online', goOnline);
    window.addEventListener('offline', goOffline);
    // Local age display is independent of network polling. Hidden tabs and
    // offline clients do not issue automatic reads.
    const timer = setInterval(() => { now = Date.now(); }, 1000);
    const stopPolling=startActiveStatusPolling(()=>reload(true,true),()=>state==='ready'&&route==='devices'&&nodes.some(node=>node.revokedAt===null&&(
      node.syncNow?.status==='pending'||node.logicalJoins?.some(join=>join.role==='recipient'&&
        (['awaiting-envelope','envelope-ready'].includes(join.r2Restore??'')||join.matchRecheck?.status==='pending'))||
      (node.nativeRuntime&&now-node.nativeRuntime.observedAt<=STALE_AFTER_MS&&
        (['installing','verifying-recovery','syncing'].includes(node.nativeRuntime.physicalDelta)||
         ['downloading','validating','awaiting-ack'].includes(node.nativeRuntime.r2Restore))))));
    return () => {
      clearInterval(timer);clearTimeout(manualTimer);stopPolling();storageController?.abort();document.removeEventListener('visibilitychange',visibility);
      window.removeEventListener('hashchange', changeRoute);
      window.visualViewport?.removeEventListener('resize', updateKeyboard);
      window.removeEventListener('focusin', updateKeyboard);
      window.removeEventListener('focusout', updateKeyboard);
      window.removeEventListener('online', goOnline);
      window.removeEventListener('offline', goOffline);
      pairController?.abort();
      pairController = undefined;
      const active = controller;
      controller = undefined;
      active?.abort();
      const mutation = mutationController;
      mutationController = undefined;
      mutation?.abort();
    };
  });
</script>

<svelte:window
  onkeydown={(event) => { if (event.key === 'Escape' && !dialog?.open) closeProfile(true); }}
  onclick={(event) => { if (profile?.open && !profile.contains(event.target)) closeProfile(); }}
/>

{#snippet sectionIcon(path)}
  <svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d={path}/></svg>
{/snippet}

<div class="app owner-app gate-shell" class:keyboard-open={keyboardOpen} data-theme={theme}>
  <a href="#main-owner" class="skip">Skip to content</a>
  <main id="main-owner" tabindex="-1">
    {#if ['devices/pair','devices/mapping'].includes(route)}
      <a href="#devices" class="back-link">← All devices</a>
    {:else if route === 'workers'}
      <a href="#home" class="back-link">← Home</a>
    {:else if route !== 'overview'}
      <a href="#home" class="back-link mobile-home-link">← Home</a>
    {/if}
    <header class="gate-heading">
      <div>
        <p class="eyebrow">{section.eyebrow}</p>
        <h1 bind:this={pageHeading} tabindex="-1" class:home-title={route === 'overview'}>
          {#if route === 'overview'}<span class="mark" aria-hidden="true">W</span>{/if}
          {route === 'devices/pair' ? (enrollmentAvailable ? 'Pair a device' : 'Device setup') : route === 'devices/mapping' ? 'Review sync scope' : section.title}
        </h1>
        <p>{route === 'devices/pair' ? 'Pair a Wick installation before using features that manage it remotely.' : route === 'devices/mapping' ? 'Review prepared record scopes for existing paired devices. No new pairing is needed.' : section.description}</p>
      </div>
      {#if route === 'overview'}
        <span class="connection"><span class="signal" class:off={!online || state !== 'ready' || !approvalRegistryVerified} aria-hidden="true"></span>{!online ? 'Offline' : state === 'ready' && approvalRegistryVerified ? 'Registry connected' : state === 'loading' ? 'Connecting' : 'Registry unavailable'}</span>
      {:else if route === 'devices' && canWrite && state === 'ready'}
        <a class="gate-button" href="#devices/pair">{enrollmentAvailable ? 'Pair device' : 'Pairing guide'}</a>
      {:else if route === 'storage' && state === 'ready'}
        <span class="badge" class:positive={storageConnected} class:caution={!storageConnected}>{storageLabel}</span>
      {/if}
    </header>
    {#if ['devices','audit','overview','workers','storage','security'].includes(route)}
      <div class="status-bar gate-meta"><p role="status">
        {#if state === 'loading'}{route === 'devices' ? 'Loading device list…' : 'Loading registry…'}
        {:else if state === 'ready'}{route === 'devices' ? 'Device list checked' : 'Registry checked'}: {localTime(updatedAt)}{#if stale} · <span class="stale">Snapshot from {relativeTime(updatedAt, now)}.</span>{/if} · Manual refresh when idle
        {/if}
      </p><button class="link-button" disabled={quietRefreshing || state === 'loading' || revokePending || !online || manualCooldown} onclick={manualRefresh}>{route === 'devices' ? 'Refresh devices' : 'Refresh'}</button></div>
    {/if}
    {#if !online}
      <p class="callout warning" role="alert">You are offline. This data may be out of date. Refresh after reconnecting.</p>
    {/if}
    {#if state === 'ready' && refreshError}
      <p class="callout warning" role="status">{messages[refreshError]} Previous status is not verified.</p>
    {/if}
    {#if state !== 'ready' && state !== 'loading'}
      <p class="callout warning" role="alert">{messages[state]}</p>
      {#if state === 'access_required'}
        <!-- A full navigation lets Cloudflare Access show its sign-in page. -->
        <button type="button" class="primary" onclick={() => window.location.assign('/')}>Sign in again</button>
      {/if}
    {/if}
    {#if route === 'devices' && state === 'ready' && nodes.length === 0}
      <section class="next-step" aria-labelledby="device-step">
        <div><h2 id="device-step">{enrollmentAvailable ? (summary.active ? 'Manage paired Wick devices' : 'Pair Wick, then check its heartbeat') : (summary.active ? 'Manage paired Wick devices' : 'Pairing is not available here yet')}</h2><p>{enrollmentAvailable ? (summary.active ? 'Check each device’s last verified heartbeat or pair another installation. Storage and remote key management are configured separately.' : 'Pairing registers Wick with Gate. It does not turn on R2 sync or remote key management.') : 'This Gate can show registered devices, but device enrollment is not enabled here.'}</p></div>
      </section>
    {/if}
    {#if route === 'devices' && actionResult}
      <p class="callout" class:warning={actionResult.error} role={actionResult.error ? 'alert' : 'status'}>{actionResult.text}</p>
      {#if canWrite && actionResult.retryNode}
        <button type="button" onclick={() => openRevoke(actionResult.retryNode, true)}>Continue revocation</button>
      {/if}
    {/if}
    {#if state === 'loading'}
      <div class="cards skeleton-cards" aria-hidden="true"><div class="card skeleton"></div><div class="card skeleton"></div><div class="card skeleton"></div></div>
    {/if}
    {#if route === 'devices' && state === 'ready' && nodes.length}
      <div class="device-overview" aria-label="Device connectivity summary">
        {#each ['online', 'stale', 'offline', 'unknown', 'revoked'] as health}
          <div><span class="device-status-dot" data-health={health}></span>
            <strong>{connectivityCounts[health]}</strong> {health === 'revoked' ? 'Revoked' : connectivityLabels[health]}
          </div>
        {/each}
      </div>
      <small class="heartbeat-help">Heartbeat estimate: online ≤5 min, stale >5 min, offline estimate >24 h. Not a live ping.</small>
    {/if}
    {#if route === 'overview' && state === 'ready'}
      {#if summary.active === 0}
        <section class="next-step" aria-labelledby="gate-next-title">
          <div><p class="eyebrow">{enrollmentAvailable ? 'Next step' : 'Device setup'}</p><h2 id="gate-next-title">{enrollmentAvailable ? 'Pair your first device' : 'Device enrollment is unavailable'}</h2><p>{enrollmentAvailable ? 'Pair Wick, then check its heartbeat. Pairing does not start R2 sync.' : 'This workspace cannot register a Wick installation yet. There is nothing to pair from this dashboard.'}</p></div>
          <a class="gate-button" href="#devices">Open Devices</a>
        </section>
      {/if}
      <div class="home-summary" aria-label="Workspace summary">
        <a class="card home-metric" href="#devices"><span>Wick devices</span><strong>{summary.active} paired</strong><small>{heartbeatRecent} seen in the last day · {summary.never} awaiting heartbeat</small><span class="home-chevron" aria-hidden="true">›</span></a>
        <a class="card home-metric" href="#workers"><span>Cloudflare Workers</span><strong>{workerRoles === null ? 'Unknown' : workerRoles + ' of 3 configured'}</strong><small>View roles &amp; installation guide</small><span class="home-chevron" aria-hidden="true">›</span></a>
        <a class="card home-metric" href="#storage"><span>R2 Storage</span><strong>{storageLabel}</strong><small>{storageConnected ? observedBytes(storageUsage) + " · " + storageUsage.bucketName : "No verified destination metadata"}{temporaryConnected ? " · " + temporaryStorage.bucketName : ""}</small><span class="home-chevron" aria-hidden="true">›</span></a>
        <a class="card home-metric" href="#security"><span>Security</span><strong>Access verified</strong><small>{infrastructure ? (infrastructure.kmsRevoker ? 'KMS binding configured' : 'Remote KMS not linked') : 'Remote KMS status unavailable'}</small><span class="home-chevron" aria-hidden="true">›</span></a>
        <a class="card home-metric" href="#audit"><span>Audit log</span><strong>View log</strong><small>Recent registry activity</small><span class="home-chevron" aria-hidden="true">›</span></a>
      </div>
      <section class="section gate-infrastructure" aria-labelledby="gate-infrastructure-heading">
        <h2 id="gate-infrastructure-heading">Gate connection</h2>
        {#if infrastructure}
          <div class="card infrastructure-card">
            <div class="infrastructure-heading">
              <div><h3>{infrastructure.workerName ?? 'Gate Worker'}</h3><p>One Gate Worker serves the dashboard and device API. Full management deploys three separate Workers: Gate, private command signer and KMS.</p></div>
              <span class="badge positive">Registry online</span>
            </div>
            <dl class="infrastructure-details">
              <div><dt>Owner dashboard</dt><dd>{infrastructure.dashboardOrigin}</dd></div>
              <div><dt>Device API</dt><dd>{infrastructure.deviceOrigin ?? 'Not configured'}</dd></div>
              <div><dt>Workspace</dt><dd>{infrastructure.workspaceId}</dd></div>
              <div><dt>Registry</dt><dd>Durable Object · responding</dd></div>
            </dl>
            <p class="hint">The remaining private Workers are optional for pairing and necessary for their respective management features.</p>
            <a class="link-button" href="#workers">View Worker roles and installation guide</a>
          </div>
        {:else if pairingSetup}
          <div class="card connection-summary"><p><strong>Device API:</strong> {pairingSetup.deviceOrigin}</p><p><strong>Workspace:</strong> {pairingSetup.workspaceId}</p><p class="hint">Worker topology is not advertised by this Gate version.</p></div>
        {:else}
          <p class="callout">Connection metadata is not available in this deployment.</p>
        {/if}
      </section>
    {/if}

    {#if route === 'workers' && state === 'ready'}
      <section class="card worker-overview" aria-labelledby="worker-summary-heading">
        <div><p class="eyebrow">Full management deployment</p><h2 id="worker-summary-heading">{workerRoles === null ? 'Configuration unknown' : workerRoles + ' of 3 roles configured'}</h2><p>Pairing needs Gate only. The private signer and KMS are separate Workers for their own features. R2 sync requires additional reviewed storage and authority services.</p></div>
        <span class="badge" class:positive={workerRoles === 3} class:caution={workerRoles !== 3}>{workerRoles === null ? 'Configuration unknown' : workerRoles === 3 ? 'All core roles linked' : 'Additional roles not linked'}</span>
      </section>
      <section class="section worker-role-list" aria-label="Worker role details">
        {#each setupRoles as role (role.id)}
          {@const configured = roleConfigured(role.id, infrastructure)}
          <article class="card worker-role">
            <div class="infrastructure-heading"><h2>{role.label}</h2><span class="badge" class:positive={configured === true} class:caution={configured === false}>{configured === true ? (role.id === 'gate' ? 'Registry responding' : 'Binding configured') : configured === false ? 'Not linked' : 'Unknown'}</span></div>
            <p>{role.purpose}</p>
            <dl class="infrastructure-details">
              <div><dt>{role.id === 'gate' && infrastructure?.workerName ? 'Deployed name' : 'Default Worker name'}</dt><dd><code>{role.id === 'gate' ? infrastructure?.workerName ?? role.defaultName : role.defaultName}</code></dd></div>
              <div><dt>Config</dt><dd><code>{sourceRoot}/{role.config}</code></dd></div>
              <div><dt>Source</dt><dd><code>{sourceRoot}/{role.source}</code></dd></div>
              <div><dt>Guide</dt><dd><code>{sourceRoot}/{role.docs}</code></dd></div>
            </dl>
            <p class="hint"><strong>Install:</strong> {role.install}</p>
          </article>
        {/each}
      </section>
      <section class="section card worker-guide" aria-labelledby="install-guide">
        <h2 id="install-guide">Deployment guide</h2>
        <p>Repository: <a href={sourceRepository} target="_blank" rel="noopener noreferrer">yogasw/wick</a></p>
        <p>Read the repository setup and rollout docs first. For a <strong>new isolated deployment</strong>, prepare <code>deploy.env</code> from <code>deploy.env.example</code>, configure Access and the private signer secret, then validate:</p>
        <pre class="install-code">cd {sourceRoot}{'\n'}./deploy.sh --dry-run</pre>
        <p>The full <code>./deploy.sh</code> deploys KMS, signer, then Gate and its dashboard. If Gate already exists, do not run it blindly: inspect the deployed script names, existing registry and bindings, and prepare only missing roles. Review changes before applying them.</p>
        <p class="hint">No automatic deployment, secret generation, remote commands, key unlock or R2 sync is performed from this page.</p>
      </section>
      <section class="section card worker-guide" aria-labelledby="agent-brief-heading">
        <div class="infrastructure-heading"><h2 id="agent-brief-heading">Hand off to an agent</h2><button type="button" class="primary" onclick={copyWorkerBrief}>{briefCopied ? 'Copied' : 'Copy agent brief'}</button></div>
        <p>A ready-to-share installation checklist with the repository paths and current binding status. It includes no keys or tokens.</p>
        <details><summary>Preview agent instructions</summary><pre class="install-code agent-brief">{workerBrief}</pre></details>
        {#if briefCopyError}<p class="callout warning" role="status">Clipboard unavailable. Open the preview and copy the text manually.</p>{/if}
      </section>
    {/if}

    {#if route === 'storage' && state === 'ready'}
      <BackupV2Card/>
      <BackupProgress {nodes}/>
      <section class="card worker-overview" aria-labelledby="storage-live-status">
        <div><p class="eyebrow">Destination</p><h2 id="storage-live-status">{storageConnected ? storageUsage.bucketName : storageState === 'unavailable' ? 'R2 metadata unavailable' : 'No R2 destination connected'}</h2><p>{storageConnected ? 'Read-only bucket metadata is verified. This is not evidence that native sync or restore is enabled.' : 'Storage usage is unavailable until a private destination and its authorized metadata service are connected. Device pairing and R2 configuration are separate steps.'}</p></div>
        <span class="badge" class:positive={storageConnected} class:caution={!storageConnected}>{storageConnected ? 'Metadata only' : storageState === 'loading' ? 'Checking…' : 'Setup required'}</span>
      </section>
      {#if storageConnected}
        <section class="section card worker-guide" aria-label="Observed R2 usage">
          <div class="infrastructure-heading"><h2>Backup destination</h2><button type="button" onclick={refreshStorage}>Refresh usage</button></div>
          <dl class="infrastructure-details"><div><dt>Bucket</dt><dd>{storageUsage.bucketName}</dd></div><div><dt>Object bytes</dt><dd>{observedBytes(storageUsage)}</dd></div><div><dt>Objects</dt><dd>{storageUsage.complete ? '' : '≥ '}{storageUsage.objects}</dd></div><div><dt>Checked</dt><dd>{localTime(storageUsage.checkedAt)}</dd></div></dl>
          <p class="hint">{storageUsage.complete ? 'Observed object-list total; not a billing figure.' : 'Bounded scan reached its page limit; actual usage may be higher.'} No object names or contents are returned.</p>
        </section>
      {:else if infrastructure?.storageMetadata && storageState === 'unavailable'}
        <button type="button" onclick={refreshStorage}>Retry usage check</button>
      {/if}
      <section class="section card worker-guide" aria-label="Temporary upload storage">
        <div class="infrastructure-heading"><h2>Temporary upload storage</h2><span class="badge" class:positive={temporaryConnected} class:caution={!temporaryConnected}>{temporaryConnected ? 'Metadata verified' : temporaryStorage?.status === 'unavailable' ? 'Unavailable' : storageState === 'loading' ? 'Checking…' : 'Not configured'}</span></div>
        <p>Private encrypted chunks wait here for validation and promotion to the backup destination. This is not a development environment.</p>
        {#if temporaryConnected}
          <dl class="infrastructure-details"><div><dt>Bucket</dt><dd>{temporaryStorage.bucketName}</dd></div><div><dt>Object bytes</dt><dd>{observedBytes(temporaryStorage)}</dd></div><div><dt>Objects</dt><dd>{temporaryStorage.complete ? '' : '≥ '}{temporaryStorage.objects}</dd></div><div><dt>Checked</dt><dd>{localTime(temporaryStorage.checkedAt)}</dd></div></dl>
          <p class="hint">{temporaryStorage.complete ? 'Observed object-list total; not a billing figure.' : 'Bounded scan reached its page limit; actual usage may be higher.'} No object names or contents are returned.</p>
        {/if}
      </section>
      <section class="section card worker-guide" aria-labelledby="storage-readiness">
        <div class="infrastructure-heading setup-status-heading"><h2 id="storage-readiness">Setup status</h2><button class="help-icon" type="button" aria-label="R2 setup help" title="R2 setup guide" aria-expanded={storageHelpOpen} aria-controls="storage-help" onclick={() => storageHelpOpen = !storageHelpOpen}>?</button></div>
        <div class="linked-services">
          <div><span>Wick devices</span><span class="badge" class:positive={summary.active > 0}>{summary.active} paired</span></div>
          <div><span>Recent heartbeat</span><span class="badge" class:positive={heartbeatRecent > 0}>{heartbeatRecent} seen in last day</span></div>
          <div><span>Private R2 destination</span><span class="badge" class:positive={storageConnected} class:caution={!storageConnected}>{storageLabel}</span></div>
          <div><span>Temporary upload storage</span><span class="badge" class:positive={temporaryConnected} class:caution={!temporaryConnected}>{temporaryConnected ? 'Metadata connected' : 'Not verified'}</span></div>
          <div><span>Storage / authority integration</span><span class="badge" class:positive={authorityStatus === 'verified'} class:caution={authorityStatus !== 'verified'}>{authorityLabel}</span></div>
          <div><span>Sync requests</span><span class="badge" class:positive={infrastructure?.syncRequests === true && infrastructure?.syncReadyDevices > 0} class:caution={infrastructure?.syncRequests !== true || !(infrastructure?.syncReadyDevices > 0)}>{nativeSyncLabel}</span></div>
          <div><span>Storage usage</span><span class="badge">{storageConnected ? observedBytes(storageUsage) : "Unavailable"}</span></div>
        </div>
        <StatusDetail stage={authorityStatus ?? 'unknown'} reason={storageState==='configured'?null:storageState}
          updatedAt={storageUsage?.checkedAt ?? updatedAt}
          raw={{storageState,storage:storageUsage?{bytes:storageUsage.bytes,itemCount:storageUsage.objects,complete:storageUsage.complete,checkedAt:storageUsage.checkedAt}:null,
            temporary:temporaryStorage?.status??null,authorityIntegration:infrastructure?.authorityIntegration??null,
            syncRequests:infrastructure?.syncRequests??null,syncReadyDevices:infrastructure?.syncReadyDevices??null,
            devicesPaired:summary.active,devicesSeenLastDay:heartbeatRecent}}/>
        {#if summary.active === 0}<p>Pair at least one Wick installation before enabling device sync. <a href="#devices">Set up a device</a>.</p>{/if}
        <p class="hint">{authorityStatus === 'verified' ? "A current authorized baseline was committed with verified encrypted chunks and a matching recovery envelope. This does not attest current object availability, restore, or incremental sync." : authorityStatus === 'linked' ? "The private authority is linked; no current authorized baseline evidence has been verified." : storageConnected ? "Metadata is connected; backup and restore are not verified." : "A bucket must be connected separately even when every Wick device is paired."}</p>
      </section>
      <BackupOwnerSetup {nodes} workspaceId={infrastructure?.workspaceId} deviceOrigin={infrastructure?.deviceOrigin} available={canWrite && infrastructure?.ownerPolicyStepUp===true && (authorityStatus==='linked'||authorityStatus==='verified') && storageConnected && temporaryConnected}/>
      <div id="storage-help" hidden={!storageHelpOpen}>
      <section class="section card worker-guide" aria-labelledby="storage-setup-guide">
        <h2 id="storage-setup-guide">{storageConnected ? 'Complete native sync setup' : 'Connect R2 — setup guide'}</h2>
        <p class="callout warning" role="status">{#if storageConnected}<strong>Storage metadata connected.</strong> Database backup requires separate native sync and authorization setup.{:else}<strong>Not ready for manual activation.</strong> This Gate has no connected storage integration. Creating a bucket or pairing Wick does not activate database backup.{/if}</p>
        <ol class="steps">
          <li><strong>{storageConnected ? "Owner — private backup bucket verified." : "Owner — choose a private backup bucket."}</strong> In <a href="https://dash.cloudflare.com/" target="_blank" rel="noopener noreferrer">Cloudflare Dashboard</a>, open R2 Object Storage, then choose Create bucket or select an existing dedicated bucket. Leave public access disabled. If you already have a dedicated private bucket, your part of this step is complete. R2 does not have a staging or production setting.</li>
          <li><strong>Operator — install and connect the private Wick services.</strong> Give your agent the bucket name and the setup brief below. The operator must deploy the reviewed storage metadata, storage, authority and policy integration before adding the bindings. These services cannot be created through this Gate yet; do not add a bucket directly to Gate.</li>
          <li><strong>Operator — verify backup and restore.</strong> Test encrypted upload, incremental changes, deletes, retry and detached restore with synthetic data in separate development buckets. If the streaming transport needs temporary upload storage, the operator configures it; this is not a Cloudflare staging environment.</li>
          <li><strong>Owner — approve database backup.</strong> Once the tested private connection is ready, the operator can enable sync for your paired Wick installation. Verify the first backup and restore before scheduling change-only sync.</li>
        </ol>
        <details><summary>Manual binding reference (after the services are installed)</summary>
          <p>Open Workers &amp; Pages → select the deployed private Worker → Bindings → Add binding. Names below are interface names, not pre-existing Worker names.</p>
          <dl class="infrastructure-details">
            <div><dt>Storage Worker</dt><dd><code>SNAPSHOT_BUCKET</code> → approved private backup bucket (bounded legacy adapter); <code>SYNC_AUTHORITY</code> → authority Worker, entrypoint <code>SnapshotGrantVerifier</code>.</dd></div>
            <div><dt>Authority Worker</dt><dd><code>GRANT_REGISTRY</code> → <code>SyncGrantRegistry</code> Durable Object; <code>SYNC_POLICY</code> → trusted private policy resolver.</dd></div>
            <div><dt>Storage metadata</dt><dd><code>METADATA_BUCKET</code> → approved bucket; <code>METADATA_BUCKET_NAME</code> → its name; <code>TEMPORARY_METADATA_BUCKET</code> and <code>TEMPORARY_METADATA_BUCKET_NAME</code> → distinct private temporary upload bucket. Gate binds only <code>STORAGE_METADATA</code> to the private <code>StorageMetadata</code> entrypoint.</dd></div>
          </dl>
          <p class="hint">Do not use the legacy 33 MiB adapter for a larger database. The streaming transport requires separate reviewed bindings. Never enable sync just by changing a flag.</p>
        </details>
        <p>Repository: <a href={sourceRepository} target="_blank" rel="noopener noreferrer">yogasw/wick</a></p>
        <dl class="infrastructure-details">
          {#each storageSources as item (item.path)}
            <div><dt>{item.label}</dt><dd><code>{sourceRoot}/{item.path}</code></dd></div>
          {/each}
        </dl>
      </section>
      <section class="section card worker-guide" aria-labelledby="storage-agent-brief">
        <div class="infrastructure-heading"><h2 id="storage-agent-brief">Hand off to an agent</h2><button type="button" class="primary" onclick={copyStorageBrief}>{storageCopied ? 'Copied' : 'Copy R2 setup brief'}</button></div>
        <p>Includes current setup status, source paths and a safe implementation checklist. It does not include secrets or perform any deployment.</p>
        <details><summary>Preview agent instructions</summary><pre class="install-code agent-brief">{storageBrief}</pre></details>
        {#if storageCopyError}<p class="callout warning" role="status">Clipboard unavailable. Open the preview and copy the text manually.</p>{/if}
      </section>
      </div>
    {/if}
    {#if route === 'devices'}
    <section id="owner-nodes" class="section" aria-busy={state === 'loading'}>
      <h2 class="sr-only" tabindex="-1" bind:this={nodeHeading}>Registered devices</h2>
      {#if state === 'ready' && pendingRevocations}
        <p class="callout warning" role="status">{pendingRevocations}{pendingRevocations === 1000 ? '+' : ''} revocations awaiting confirmation from other services.</p>
      {/if}
      {#if state === 'ready' && nodes.length}
        <div class="device-list">
          {#each nodes as node (node.id)}
            {@const health = deviceConnectivity(node, now, online ? updatedAt : null)}
            {@const kmsLabel = kmsSummaryLabel(node.id)}
            {@const pendingApprovals = approvalsFor(node)}
            {@const needsJoinApproval = pendingApprovals.includes('join')}
            {@const bv2 = backupV2For(node.id)}
            {@const line = backupV2RequestLine(backupV2, node.id, localTime)}
            {@const legacyOff = legacySyncCollapsed(node.nativeRuntime, bv2)}
            {@const needsRuntimeSetup = runtimeSetupFor(node) && !legacyOff}
            {@const needsJoinRetry = joinRetryFor(node)}
            {@const adminLink = node.wickAdminOrigin ? node.wickAdminOrigin+'/manager/services/control_plane' : null}
            {@const recipientLinks=(node.logicalJoins??[]).filter(j=>j.role==='source' && j.match!=='match').flatMap(j=>{
              const target=joinRecipientTarget(node.id,j.peerId,nodes);
              return target?[{id:j.peerId,target,label:nodes.find(n=>n.id===j.peerId)?.label??'Recipient'}]:[];
            })}
            <article class="card device-row" aria-label={'Device ' + node.label}>
              <header class="device-main">
                <div class="device-identity">
                  <span class="device-icon" aria-hidden="true">
                    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                      {#if node.platform === 'android'}
                        <rect x="7" y="3" width="10" height="18" rx="2"/><path d="M11 17h2"/>
                      {:else if node.platform === 'linux'}
                        <rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01M12 7.5h5M12 16.5h5"/>
                      {:else}
                        <rect x="3" y="4" width="18" height="13" rx="2"/><path d="M8 21h8m-4-4v4"/>
                      {/if}
                    </svg>
                  </span>
                  <div class="device-name">
                    <h3>{node.label}</h3>
                    <small>{platformLabels[node.platform]}{node.version ? ' · ' + node.version : ''}</small>
                  </div>
                </div>
                <div class="device-head-actions">
                  <span class="device-connectivity" data-health={health} title="Estimated from the most recent verified Gate heartbeat; no live ping.">
                    <i class="device-status-dot" data-health={health} aria-hidden="true"></i>
                    {connectivityLabels[health]}
                  </span>
                  <button type="button" class="device-info" aria-label={'Technical info for ' + node.label}
                    title="Technical information" aria-expanded={expandedInfo === node.id}
                    aria-controls={'info:' + node.id}
                    onclick={() => expandedInfo = expandedInfo === node.id ? null : node.id}>
                    <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="9"/><path d="M12 11v6m0-10h.01" stroke-linecap="round"/></svg>
                  </button>
                </div>
              </header>
              {#if pendingApprovals.length||needsRuntimeSetup}
                <div class="device-approval-badge">
                  <i class="approval-dot" aria-hidden="true"></i><strong>Action required</strong>
                  <small>{[...pendingApprovals.map(kind=>approvalLabels[kind]),...(needsRuntimeSetup?['Enable DB delta on Wick']:[])].join(' · ')}</small>
                </div>
              {:else if !needsJoinRetry&&approvalCheckUnknown(node)}
                <small class="device-approval-unknown">Approval status not fully checked</small>
              {/if}
              {#if needsJoinRetry}
                <small class="device-approval-unknown">Join status unavailable. Retry status only refreshes evidence; it does not approve or restart recovery.</small>
              {/if}
              {#if needsRuntimeSetup}
                <p class="device-next-step">Enable <strong>Physical delta runtime</strong> on {node.label} before approving its exact backup scope in Gate. {#if !adminLink}Open Wick Manager → Control Plane.{/if}</p>
              {/if}
              <dl class="device-metrics">
                <div class="device-backup-v2"><dt>Backup v2</dt><dd>{#if bv2}<strong>{bv2.verified ? '✓ Verified' : 'Not verified'}</strong> · {formatBytes(bv2.size)}<small>{localTime(bv2.verifiedAt)}</small>{:else}No verified backup yet{/if}
                  {#if line}<small class:warning={line.failed}>{line.text}</small>{#if line.detail}<details><summary>Raw error</summary><pre>{line.detail}</pre></details>{/if}{/if}
                  {#if backupV2Errors[node.id]}<small class="warning">Request failed: <code>{backupV2Errors[node.id]}</code></small>{/if}
                  {#if canWrite && node.revokedAt === null}<span class="device-row-actions">
                    <button type="button" disabled={backupV2Pending !== null || line?.pending} onclick={() => void requestBackupV2(node.id, 'run')}>{line?.failed ? 'Retry' : 'Backup now'}</button>
                    <button type="button" disabled={backupV2Pending !== null || line?.pending} onclick={() => void requestBackupV2(node.id, 'status')}>Check status</button>
                  </span>{/if}</dd></div>
                <div><dt>Last ping</dt>
                  {#if node.lastSeen === null}<dd>Never</dd>
                  {:else}<dd><time datetime={new Date(node.lastSeen).toISOString()} title={localTime(node.lastSeen)}>{node.lastSeen > now + 60_000 ? 'Clock differs' : relativeTime(node.lastSeen, now)}</time><small>{localTime(node.lastSeen)}</small></dd>{/if}
                </div>
                {#if legacyOff}
                  <div class="legacy-sync-off"><dt>Legacy sync</dt><dd>off (replaced by Backup v2)
                    <details><summary>Old status</summary><pre>{JSON.stringify({nativeRuntime:node.nativeRuntime??null,physicalSetup:physicalSummaries[node.id]??null,
                      rebaseline:node.rebaseline??null,rebaselineBlockedStage:node.rebaselineBlockedStage??null,rebaselineAuto:node.rebaselineAuto??null,
                      logicalJoins:node.logicalJoins??[]},null,2)}</pre></details></dd></div>
                {:else if infrastructure?.physicalOwnerSetup || !infrastructure?.syncRequests}
                  <div><dt>DB delta</dt><dd>{deviceDeltaStageLabel(devicePhysicalDeltaLabel(node,infrastructure?.physicalOwnerSetup,physicalSummaries[node.id],now,online),node,rebaselineFresh()&&!!rebaselinePeer(node,nodes),now)}
                    <StatusDetail stage={node.nativeRuntime?.physicalDelta??'not-reported'} reason={physicalSummaries[node.id]?.status??null}
                      updatedAt={node.nativeRuntime?.observedAt??physicalSummaries[node.id]?.checkedAt??null}
                      raw={{nativeRuntime:node.nativeRuntime??null,physicalSetup:physicalSummaries[node.id]??null,rebaselineStatus:node.rebaseline?.status??null}}/></dd></div>
                {:else}
                  <div><dt>Sync now</dt><dd>{deviceSyncLabel(node)}</dd></div>
                {/if}
                {#if !legacyOff}
                <div><dt>Data match</dt><dd>{deviceMatchLabel(node)}{#if deviceMatchLabel(node)==='Not verified'}<small>{deviceMatchBlocker(node) ?? 'Waiting for verified evidence'}</small>{/if}
                  <StatusDetail stage={(node.logicalJoins??[]).map(j=>j.match).join(',')||'no-join'}
                    reason={(node.logicalJoins??[]).find(j=>j.matchRecheck)?.matchRecheck?.status??null} {updatedAt}
                    raw={(node.logicalJoins??[]).map(j=>({peerId:j.peerId,match:j.match,dataMatch:j.dataMatch??null,matchRecheck:j.matchRecheck??null}))}/></dd></div>
                {/if}
                {#if expandedDevice===node.id&&node.joinSuccessor&&pendingApprovals.includes('successor')}
                <section class="callout" id={'successor:'+node.id} tabindex="-1" aria-label="Current backup restore review">
                  <strong>Current backup restore</strong><p>The previous authorization expired. Keep this existing paired device and recovery key.</p>
                  <p>{nodes.find(n=>n.id===node.joinSuccessor?.sourceNode)?.label??'Source'} → {node.label} · key epoch {node.joinSuccessor.keyEpoch} · policy epoch {node.joinSuccessor.policyEpoch}</p>
                  <small>Manifest <code title={node.joinSuccessor.manifestDigest}>{node.joinSuccessor.manifestDigest.slice(0,16)}…</code> · receipt <code title={node.joinSuccessor.receiptDigest}>{node.joinSuccessor.receiptDigest.slice(0,16)}…</code></small>
                  <p>One passkey approves the exact current encrypted backup restore and new recovery proof. No new pairing or automatic live install.</p>
                  <button type="button" class="primary" disabled={resumePending!==null} onclick={()=>void submitSuccessor(node)}>{resumePending===node.id?'Waiting for passkey…':'Approve current backup restore'}</button>
                </section>
              {/if}
              {#if node.logicalJoins?.length && !legacyOff}<div><dt>Join</dt><dd>{deviceJoinLabel(node)}{#if deviceJoinEvidenceObservation(node) ?? deviceRestoreObservation(node,now,online)}<small>{deviceJoinEvidenceObservation(node) ?? deviceRestoreObservation(node,now,online)}</small>{/if}
                <StatusDetail stage={node.logicalJoins.map(j=>j.r2Restore??j.state).join(',')}
                  reason={node.logicalJoins.find(j=>j.stateReason||j.r2RestoreReason)?.stateReason??node.logicalJoins.find(j=>j.r2RestoreReason)?.r2RestoreReason??null}
                  {updatedAt} raw={node.logicalJoins.map(j=>({peerId:j.peerId,role:j.role,state:j.state,stateReason:j.stateReason??null,
                    r2Restore:j.r2Restore??null,r2RestoreReason:j.r2RestoreReason??null,r2RestoreRowObservation:j.r2RestoreRowObservation??null,
                    mapping:j.mapping,resumeAvailable:j.resumeAvailable,runtimeRestore:node.nativeRuntime?.r2Restore??null}))}/></dd></div>{/if}
                {#if legacyOff}
                {:else if infrastructure?.rebaselineOwnerSetup && node.rebaseline}
                  <div><dt>{node.rebaseline.role==='source'?'Rebaseline':'Detached validation'}</dt><dd>{rebaselineFresh()&&rebaselinePeer(node,nodes)?rebaselineObservedLabel(node.rebaseline,now):'Status unavailable · refresh'}
                    <StatusDetail stage={node.rebaseline.status} reason={node.rebaselineAuto?.reason??null}
                      updatedAt={(node.rebaseline.progress?.checkedAt??node.rebaseline.committed?.activatedAt??node.rebaseline.committed?.validatedAt??node.rebaseline.issuedAt)*1000}
                      raw={{rebaseline:node.rebaseline,rebaselineAuto:node.rebaselineAuto??null}}/></dd></div>
                {:else if node.rebaselineBlockedStage}
                  <div><dt>Rebaseline</dt><dd>{rebaselineFresh()?'Blocked':'Status unavailable · refresh'}
                    {#if rebaselineFresh()}
                      <small>{rebaselineBlockedLabel(node.rebaselineBlockedStage)}</small>
                      {#if node.rebaselineLastSourceStage}
                        <small>Last authenticated source check: {rebaselineBlockedLabel(node.rebaselineLastSourceStage)}</small>
                      {/if}
                    {/if}
                    <StatusDetail stage="blocked" reason={node.rebaselineAuto?.reason??node.rebaselineBlockedStage} {updatedAt}
                      raw={{rebaselineBlockedStage:node.rebaselineBlockedStage,rebaselineLastSourceStage:node.rebaselineLastSourceStage??null,rebaselineAuto:node.rebaselineAuto??null}}/></dd></div>
                {/if}
                <div><dt>RKMS</dt><dd>{health === 'revoked' ? 'Revoked' : infrastructure?.kmsRegistration ? kmsLabel : 'Unavailable'}</dd></div>
              </dl>
              {#if infrastructure?.rebaselineOwnerSetup && node.rebaseline?.role==='source' && !legacyOff}
                <DeltaProgress {node} current={rebaselineFresh()&&!!rebaselinePeer(node,nodes)} {now}/>
              {/if}
              {#if node.rebaselineContinuation&&rebaselineFresh()}
                {@const c=node.rebaselineContinuation}
                <section class="callout">
                  <strong>Final rebaseline continuation</strong>
                  <p>The automatic retry limit has been reached. The existing backup, pairing and keys remain unchanged.</p>
                  {#if c.status==='authorization-required'}
                    <p>One passkey authorizes only one exact expired unsigned attempt to be retired, subject to fresh source proof. A later separate owner approval is still required before capture.</p>
                    <button type="button" disabled={!canWrite||rebaselinePending!==null} onclick={()=>void submitContinuation(node)}>Authorize one final continuation</button>
                  {:else}
                    <p>{c.expiresAt*1000>now?'Operator action required: configure the exact protected source grant before expiry.':'Continuation authorization expired. No further automatic retry is authorized.'}</p>
                    <pre>{JSON.stringify({retryContinuationApproval:{operationId:c.ref.operationId,preparationSHA256:c.preparationSHA256,continuationGrantSHA256:c.continuationGrantSHA256,continuationGrantExpiresAt:c.expiresAt,targetSchemaSHA256:c.targetSchemaSHA256}},null,2)}</pre>
                  {/if}
                  {#if rebaselineNotices['continuation:'+c.ref.operationId]}<small>{rebaselineNotices['continuation:'+c.ref.operationId]}</small>{/if}
                </section>
              {/if}
              <div id={'info:' + node.id} class="device-raw" hidden={expandedInfo !== node.id}>
                <dl class="facts">
                  <div><dt>Device ID</dt><dd><code>{node.id}</code></dd></div>
                  <div><dt>Registered fingerprint</dt><dd><code>{node.fingerprint}</code></dd></div>
                  <div><dt>Enrolled</dt><dd>{localTime(node.createdAt)}</dd></div>
                  <div><dt>Last heartbeat</dt><dd>{localTime(node.lastSeen)}</dd></div>
                  {#if node.revokedAt !== null}<div><dt>Revoked</dt><dd>{localTime(node.revokedAt)}</dd></div>{/if}
                </dl>
                <small>Heartbeat-derived status only. No round-trip latency was measured.</small>
              </div>
              {#if health !== 'revoked'}
                <div class="device-row-actions">
                  {#if adminLink}
                    <a class="gate-button" href={adminLink} target="_blank" rel="noopener noreferrer" aria-label={'Open Wick Control Plane for '+node.label}>Open Wick</a>
                  {/if}
                  {#if needsJoinRetry}
                    <button type="button" onclick={manualRefresh} disabled={quietRefreshing||manualCooldown}>Retry status</button>
                  {/if}
                  {#each recipientLinks as peer (peer.id)}
                    <button type="button" onclick={()=>void openRecipient(peer.id,peer.target)}>Go to recipient: {peer.label}</button>
                  {/each}
                  <button type="button" class:device-approval-action={needsJoinApproval} aria-label={'Manage device ' + node.label}
                    aria-expanded={expandedDevice === node.id} aria-controls={'device:' + node.id}
                    onclick={() => toggleDevice(node.id)}>
                    {#if needsJoinApproval && expandedDevice !== node.id}<i class="approval-dot" aria-hidden="true"></i>{/if}{expandedDevice === node.id ? 'Hide details' : node.logicalJoins?.length ? (needsJoinApproval ? 'Review Join' : 'View Join') : 'Manage device'}
                  </button>
                  {#if pendingApprovals.includes('successor')}
                    <button type="button" class="device-approval-action" onclick={()=>void openRecipient(node.id,'successor:'+node.id)} aria-label={'Review current backup restore for '+node.label}><i class="approval-dot" aria-hidden="true"></i>Review current backup restore</button>
                  {/if}
                  {#if pendingApprovals.includes('recovery')}
                    <button type="button" class="device-approval-action" onclick={()=>void openRecipient(node.id,'recovery:'+node.id)} aria-label={'Review R2 recovery for '+node.label}><i class="approval-dot" aria-hidden="true"></i>Review R2</button>
                  {/if}
                  {#if pendingApprovals.includes('rebaseline')}
                    <button type="button" class="device-approval-action" onclick={()=>void openRecipient(node.id,'rebaseline:'+node.id)} aria-label={'Review rebaseline for '+node.label}><i class="approval-dot" aria-hidden="true"></i>Review rebaseline</button>
                  {/if}
                  {#if pendingApprovals.includes('physical')}
                    <button type="button" class="device-approval-action" onclick={()=>void openRecipient(node.id,'physical:'+node.id)} aria-label={'Review incremental backup for '+node.label}><i class="approval-dot" aria-hidden="true"></i>Review DB delta</button>
                  {/if}
                  {#if infrastructure?.kmsRegistration}
                    <button type="button" class:device-approval-action={pendingApprovals.includes('rkms')} aria-label={(expandedKmsNode === node.id ? 'Hide' : 'Manage') + ' RKMS approvals for ' + node.label}
                      aria-expanded={expandedKmsNode === node.id} aria-controls={'kms:' + node.id}
                      onclick={() => toggleKms(node.id)}>
                      {#if pendingApprovals.includes('rkms') && expandedKmsNode !== node.id}<i class="approval-dot" aria-hidden="true"></i>{/if}{expandedKmsNode === node.id ? 'Hide RKMS' : pendingApprovals.includes('rkms') ? 'Review RKMS · ' + kmsSummaries[node.id].pending : 'RKMS'}
                    </button>
                  {/if}
                </div>
              {/if}
              <div id={'device:' + node.id} class="device-detail" hidden={expandedDevice !== node.id || health === 'revoked'}>
              {#if health !== 'revoked' && infrastructure?.kmsRegistration}
                <div id={'kms:' + node.id} hidden={expandedKmsNode !== node.id}>
                  {#if expandedKmsNode === node.id}
                    {#key infrastructure.workspaceId}
                      <WorkspaceKMSSetup {node} workspace={infrastructure.workspaceId} {canWrite}
                        remoteRelease={infrastructure.kmsRemoteRelease === true}
                        onStatus={(view) => storeKmsSummary(node.id, view)}/>
                    {/key}
                  {/if}
                </div>
              {/if}
              {#if expandedDevice === node.id && health !== 'revoked' && infrastructure?.workspaceRecoveryDeposit}
                {#key infrastructure.workspaceId}
                  <WorkspaceRecoveryDeposit {node} workspace={infrastructure.workspaceId} {canWrite} onStatus={status=>storeRecoverySummary(node.id,status)}/>
                {/key}
              {/if}
              {#if expandedDevice === node.id && health !== 'revoked' && infrastructure?.physicalOwnerSetup && canWrite}
                {#key node.id}
                  <PhysicalDeltaSetup {node} workspace={infrastructure.workspaceId} onStatus={status=>storePhysicalSummary(node.id,status)}/>
                {/key}
              {/if}
              {#if expandedDevice === node.id && health !== 'revoked' && infrastructure?.rebaselineOwnerSetup && node.rebaseline}
                <RebaselineStatus status={node.rebaseline} sourceLabel={nodes.find(n=>n.id===node.rebaseline?.sourceNode)?.label??'Source device'}
                  validatorLabel={nodes.find(n=>n.id===node.rebaseline?.validatorNode)?.label??'Validator device'}
                  fresh={rebaselineFresh()} peerVerified={!!rebaselinePeer(node,nodes)} {now}
                  canApprove={approvalsFor(node).includes('rebaseline')||rebaselinePending===rebaselineRefKey(node.rebaseline)}
                  pending={rebaselinePending===rebaselineRefKey(node.rebaseline)}
                  notice={node.rebaseline.status==='awaiting-owner'?(rebaselineAttempt(node)?.notice??rebaselineNotices[rebaselineRefKey(node.rebaseline)]??''):''}
                  onApprove={()=>void submitRebaseline(node)} onRefresh={manualRefresh}/>
              {/if}
              {#if node.logicalJoins?.length}
                {#each node.logicalJoins as join (join.peerId)}
                  {@const action=node.joinSuccessor&&join.role==='recipient'?'wait':joinNextAction(join,infrastructure?.r2JoinRestore===true,infrastructure?.logicalMatchEnabled===true)}
                  {@const peerLabel=nodes.find(n=>n.id===join.peerId)?.label ?? 'Peer device'}
                  {@const recipientTarget=join.role==='source'?joinRecipientTarget(node.id,join.peerId,nodes):null}
                  <div class="callout" id={'join:'+node.id+':'+join.peerId} tabindex="-1">
                    <strong>Join: {join.role==='recipient'?peerLabel+' → '+node.label:node.label+' → '+peerLabel}</strong>
                    <p>{join.role==='source'?'Source · data remains here':'Recipient · reads verified backup from private R2'}</p>
                    {#if join.role==='source'}
                      <p>Continue on the recipient's Join card for the next required approval or check.</p>
                      {#if recipientTarget && !recipientLinks.some(peer=>peer.id===join.peerId)}
                        <button type="button" onclick={() => void openRecipient(join.peerId, recipientTarget)}>Go to recipient: {peerLabel}</button>
                      {:else if !recipientTarget}<small>Recipient Join card not available. Refresh the device list.</small>{/if}
                    {/if}
                    <p><span class="pill" class:warning={['resume-required','expired','status-unavailable'].includes(join.state)}>{joinStatusText[join.state] ?? 'Status unavailable'}</span>{#if join.state==='status-unavailable'&&join.stateReason}<small> {joinStateReasonText[join.stateReason] ?? join.stateReason}</small>{/if}</p>
                    {#if join.recoveryIdentity}
                      <p><strong>Backup recovery keys</strong> · epoch {join.recoveryIdentity.keyEpoch}</p>
                      {#if join.recoveryIdentity.workspaceRecoveryFingerprint}<p><strong>Workspace KMS ID:</strong> <code>sha256:{join.recoveryIdentity.workspaceRecoveryFingerprint.slice(0,12)}…{join.recoveryIdentity.workspaceRecoveryFingerprint.slice(-8)}</code></p><small>Encrypted workspace recovery envelope verified in R2. Remote unlock is not yet verified.</small>{/if}
                      <dl class="facts" aria-label="Approved backup recovery key identities">
                        <div><dt>Source</dt><dd><code>{join.recoveryIdentity.sourceRecoveryFingerprint.slice(0,12)}…{join.recoveryIdentity.sourceRecoveryFingerprint.slice(-8)}</code></dd></div>
                        <div><dt>Recipient</dt><dd><code>{join.recoveryIdentity.recipientRecoveryFingerprint.slice(0,12)}…{join.recoveryIdentity.recipientRecoveryFingerprint.slice(-8)}</code></dd></div>
                      </dl>
                      <details class="node-identifiers"><summary>Full SHA-256 recovery fingerprints</summary>
                        <dl><dt>Source recovery key</dt><dd><code>{join.recoveryIdentity.sourceRecoveryFingerprint}</code></dd>
                          <dt>Recipient recovery key</dt><dd><code>{join.recoveryIdentity.recipientRecoveryFingerprint}</code></dd>{#if join.recoveryIdentity.workspaceRecoveryFingerprint}<dt>Workspace KMS SHA-256</dt><dd><code>{join.recoveryIdentity.workspaceRecoveryFingerprint}</code></dd>{/if}</dl>
                      </details>
                      <small>Device-specific backup recovery · Workspace RKMS use is not established by this restore.</small>
                    {/if}
                    {#if join.mapping}
                      <p>Mapping: Source {mappingStatusText[join.mapping.source]} · Recipient {mappingStatusText[join.mapping.recipient]}</p>
                      {#if join.mapping.matchedRecords!==null}<p>Catalog discovery (not data match): {join.mapping.matchedRecords} common · {join.mapping.sourceRecords} source / {join.mapping.recipientRecords} recipient records</p>{/if}
                    {:else}<p>Mapping: waiting for verified recovery</p>{/if}
                    <p><strong>Data match:</strong> {join.match==='match'?'Match (approved scope)':join.match==='different'?'Different / conflict':join.match==='matching'?'Sync verification pending':'Not verified'}</p>
                    {#if join.match==='different'}
                      <p role="status">Verified evidence differs within the approved scope. Review the affected components on Wick; conflicting records are not automatically overwritten. Request fresh signed evidence after reviewing the differences.</p>
                    {/if}
                    {#if join.dataMatch}
                      <small>Checked {localTime(join.dataMatch.checkedAt)}</small>
                      <dl class="facts" aria-label="Verified component matches">
                        {#each join.dataMatch.components as component (component.dataset)}
                          <div><dt>{component.dataset}</dt><dd>{component.matched}/{component.expected} verified{#if component.pending}{' · '}{component.pending} pending{/if}{#if component.different}{' · '}{component.different} different{/if}{#if component.conflicts}{' · '}{component.conflicts} conflicts{/if}</dd></div>
                        {/each}
                      </dl>
                    {/if}
                    {#if action==='verify' || action==='retry-match' || action==='request-match'}
                      {#if join.mapping?.source==='approved' && join.mapping.recipient==='approved'}
                        <p role="status">Devices configured for match verification report current signed evidence after sync.</p>
                        {#if action==='retry-match' && canWrite}
                          <button type="button" onclick={()=>void recheckMatch(node,join)} disabled={matchPending!==null}>Retry match check</button>
                        {:else if action==='request-match' && canWrite}
                          <button type="button" onclick={()=>void recheckMatch(node,join)} disabled={matchPending!==null}>Request fresh match check</button>
                          <small>If evidence does not arrive, verify match reporting is enabled on both devices.</small>
                        {/if}
                        {#if join.matchRecheck?.status==='pending'}<p role="status">Waiting for fresh signed evidence from both devices. Enabled device runtimes check after the next successful sync cycle.</p>
                        {:else if join.matchRecheck?.status==='timeout'}<p role="status">Fresh proof did not arrive. Check device connectivity and retry.</p>
                        {:else if matchNotice?.recipient===(join.role==='recipient'?node.id:join.peerId) && join.matchRecheck?.status!=='complete'}<p role="status">{matchNotice.text}</p>{/if}
                      {:else}<p>Match recheck becomes available after the mapping is approved.</p>{/if}
                    {/if}
                    <details class="compact-details">
                      <summary>Excluded &amp; local-only data</summary>
                      <dl class="facts" aria-label="Join scope exclusions">
                        <div><dt>OAuth connector accounts</dt><dd>Local only — sign in on this device</dd></div>
                        <div><dt>Passkeys, tokens, device identity and master keys</dt><dd>Local only — not copied between devices</dd></div>
                        <div><dt>Notes, workflows and data tables</dt><dd>Outside this Join's verified connector scope</dd></div>
                      </dl>
                      <small>Match covers only owner-approved portable connector records. Excluded data is not counted as matched.</small>
                    </details>
                    {#if join.role==='recipient' && join.state==='awaiting-artifact' && infrastructure?.r2JoinRestore}
                      {#if action==='restore' && canWrite}
                        {#if restoreReview===node.id}
                          <div class="callout" role="group" aria-label="Authorize R2 restore">
                            <strong>Restore from {nodes.find(n=>n.id===join.peerId)?.label??'source'}</strong>
                            <p>Authorize this paired device to decrypt the selected verified full backup from private R2. Existing device identity stays local. Portable import and data match require their own verified results.</p>
                            <button class="primary" type="button" onclick={()=>void continueR2Join(node,join)} disabled={resumePending!==null}>Approve with passkey</button>
                            <button type="button" onclick={()=>restoreReview=null}>Cancel</button>
                          </div>
                        {:else}<button class="primary" type="button" onclick={()=>restoreReview=node.id} disabled={resumePending!==null}>{join.r2Restore==='resume-required'?'Resume R2 restore':'Continue Join from R2'}</button>{/if}
                      {:else if action==='restore'}<p>R2 restore requires owner approval.</p>
                      {:else if action==='workspace-deposit'}
                        <p role="status">Waiting for the exact backup's verified workspace recovery deposit. R2 restore will become available automatically when the deposit is committed.</p>
                        {#if canWrite && infrastructure?.workspaceRecoveryDeposit}
                          <button type="button" onclick={()=>void openRecipient(join.peerId,'recovery:'+join.peerId)}>View source recovery: {peerLabel}</button>
                        {/if}
                      {:else if join.r2Restore==='restore-evidence-unavailable'}<p role="status">{#if !join.r2RestoreReason || deviceJoinEvidenceObservation(node)!==restoreEvidenceExplanation(join.r2RestoreReason,join.r2RestoreRowObservation)}{restoreEvidenceExplanation(join.r2RestoreReason,join.r2RestoreRowObservation)} {/if}Existing pairing is preserved; no pairing retry is needed. Use Refresh devices to recheck.</p>
                      {:else if join.r2Restore==='awaiting-envelope'}<p role="status">Restore approved · preparing encrypted recovery envelope</p>
                      {:else if join.r2Restore==='successor-approved'}<p role="status">Current backup restore approved · waiting for exact recipient recovery envelope. No additional approval required.</p>
                      {:else if join.r2Restore==='envelope-ready'}<p role="status">Recovery envelope ready · waiting for R2 snapshot validation</p>
                      {:else if join.r2Restore==='snapshot-validated' && join.r2Preview}<p role="status">R2 snapshot validation reported · {join.r2Preview.connectorCount} connectors · {join.r2Preview.customDefinitionCount} custom definitions. Live import and Data match are separate.</p>
                      {:else if join.r2Restore==='expired-or-revoked'}<p>Restore authorization expired or revoked. Existing pairing is unchanged.</p>{/if}
                    {/if}
                    {#if action==='resume' && canWrite}
                      <button type="button" class="primary" disabled={resumePending!==null||syncPending||revokePending} onclick={()=>void submitResume(node)}>{resumePending===node.id?'Waiting for passkey…':'Resume Join'}</button>
                      <small>Keep the existing pairing and recovery keys.</small>
                    {/if}
                    {#if join.state==='awaiting-artifact' && join.mapping}
                      {#if action==='mapping' && canWrite}
                        <a class="primary gate-button" href="#devices/mapping">Review required mapping approvals</a>
                      {:else if action==='wait-mapping'}
                        <p role="status">Waiting for device catalogs. Status refreshes automatically.</p>
                      {:else if action==='sync'}
                        <p role="status">Scope approved. Data match verification is unavailable in this deployment.</p>
                      {:else if action==='verify' || action==='request-match'}
                        {#if join.match==='different'}<p role="status">Scope approved. Differences require review.</p>
                        {:else if join.match==='match'}<p role="status">Scope approved. Current evidence matches.</p>
                        {:else}<p role="status">Scope approved. Waiting for verified sync.</p>{/if}
                      {/if}
                    {/if}
                  </div>
                {/each}
                {#if resumeNotice?.nodeId===node.id}<p role="status">{resumeNotice.text}</p>{/if}
              {:else if canWrite && node.revokedAt === null && node.syncNow}
                <p>{syncStatusText[node.syncNow.status]}</p>
                {#if node.syncNow.status === 'unavailable'}
                  <a class="gate-button" href="#storage" onclick={() => storageHelpOpen = true}>R2 setup guide</a>
                {:else}
                  <button type="button" class="gate-button"
                    disabled={syncPending || revokePending || !syncRequestable.has(node.syncNow.status)}
                    onclick={() => submitSync(node)}>Sync now <span class="sr-only">{node.label}</span></button>
                {/if}
              {/if}
              {#if canWrite && node.revokedAt === null}
                <button class="revoke-button" disabled={revokePending || syncPending || resumePending!==null} onclick={() => openRevoke(node)}>Revoke access <span class="sr-only">{node.label}</span></button>
              {/if}
              </div>
            </article>
          {/each}
        </div>
      {:else if state === 'ready'}<div class="card empty"><h2>No devices paired</h2><p>Paired Wick installations appear here with their version and last heartbeat.</p></div>
      {/if}
    </section>
    {/if}
    
    {#if route === 'devices/pair' && state === 'ready' && !enrollmentAvailable}
      <section class="next-step" aria-labelledby="pairing-guide-title">
        <div><h2 id="pairing-guide-title">Pairing is not available here yet</h2><p>Once enrollment is enabled, generate a token here, paste it in Wick, then check its heartbeat in Devices. There is no code to create in this deployment.</p></div>
        <a class="link-button" href="#devices">Back to Devices</a>
      </section>
    {/if}
    {#if route === 'devices/pair' && state === 'ready' && enrollmentAvailable && mode==='manage'}
      <section id="owner-pairing" class="section" aria-labelledby="pairing-title">
        <h2 id="pairing-title">Device setup</h2>
        <div class="card pairing">
          {#if pairResult}
            <div class="ticket" role="status" aria-live="polite">
              {#if pairStatus?.status === 'connected' || pairStatus?.status === 'paired'}
                <h3>{pairStatus.status === 'connected' ? 'Device connected' : 'Device paired'}</h3>
                <span class="badge" class:positive={pairStatus.status === 'connected'}>{pairStatus.status === 'connected' ? 'Heartbeat verified' : 'Waiting for heartbeat'}</span>
                {#if pairStatus.node}
                  <dl class="node-detail">
                    <dt>Device</dt><dd>{pairStatus.node.label}</dd>
                    <dt>Platform</dt><dd>{pairStatus.node.platform}</dd>
                    <dt>Version</dt><dd>{pairStatus.node.version ?? 'Not reported yet'}</dd>
                    <dt>Heartbeat</dt><dd>{pairStatus.node.lastSeen === null ? 'Not verified yet' : dates.format(pairStatus.node.lastSeen)}</dd>
                  </dl>
                {/if}
                {#if pairStatus.status === 'paired'}
                  <p>{pairRemaining > 0 ? 'Checking for the first heartbeat…' : 'Enrollment succeeded, but no heartbeat was verified before timeout. Check Wick to verify connectivity.'}</p>
                {/if}
              {:else if pairStatus?.status === 'revoked'}
                <h3>Device access revoked</h3><p>Pairing was completed, but this device no longer has access.</p>
              {:else if pairStatus?.status === 'expired' || pairStatus?.status === 'unconfirmed' || pairRemaining <= 0}
                <h3>{pairStatus?.status === 'expired' ? 'Pairing token expired' : 'Pairing not confirmed'}</h3>
                <p>Check Devices before generating another token.</p>
              {:else}
                <h3 class="pair-wait"><span class="pair-spinner" aria-hidden="true"></span> Waiting for device <strong class="countdown">{countdown(pairRemaining)}</strong></h3>
                <p>Paste this token in <strong>Admin → Advanced → Wick Control Plane</strong> on {pairResult.label}. Gate checks automatically until it connects or the token expires.</p>
                <code class="ticket-code" aria-label="Pairing token">{pairResult.ticket}</code>
                <p class="hint">Use only on the intended Wick device. The token can be used once.</p>
              {/if}
              {#if pairPollError}<p class="hint" role="status">{pairPollError}</p>{/if}
            </div>
            <div class="actions">
              {#if pairStatus?.status === 'waiting' && pairRemaining > 0}<button type="button" class="primary" onclick={copyTicket}>{pairCopied ? 'Copied' : 'Copy token'}</button>{/if}
              <a class="gate-button" href="#devices">Back to Devices</a>
              {#if !['connected','paired'].includes(pairStatus?.status)}<button type="button" onclick={resetPairing}>Generate a new token</button>{/if}
            </div>
          {:else}
            <form onsubmit={submitPairing}>
              <ol class="steps">
                <li><strong>Here in Gate:</strong> Enter a device label and generate a pairing token. The URL and workspace are included automatically.</li>
                <li><strong>In Wick:</strong> Open Admin → Advanced → Wick Control Plane. Paste the token, confirm storage exclusions if prompted, and select Pair device.</li>
                <li><strong>Check Devices:</strong> Gate automatically detects enrollment and waits for the first heartbeat.</li>
              </ol>
              <label for="pair-label">Device label</label>
              <input id="pair-label" class="entry" type="text" bind:value={pairLabel} maxlength="80"
                autocomplete="off" placeholder="e.g. Work laptop" disabled={pairPending} required>
              <label for="pair-database">Database</label>
              <select class="entry" id="pair-database" bind:value={pairDatabase} disabled={pairPending}>
                <option value="new">New independent database</option>
                <option value="join">Join existing workspace (new device)</option>
                <option value="merge" disabled>Merge existing databases (unavailable: deferred until snapshot import)</option>
              </select>
              {#if pairUsesSource}
                {#if infrastructure?.logicalJoinToken===true}
                  <label for="join-source">Existing Wick source</label>
                  <select id="join-source" class="entry" bind:value={pairSource} disabled={pairPending}>
                    <option value="">Choose source</option>
                    {#each nodes.filter(n=>n.revokedAt===null&&n.lastSeen!==null) as n}<option value={n.id}>{n.label}</option>{/each}
                  </select>
                  <p class="hint">{pairDatabase === 'join' ? 'Join the source workspace by syncing supported datasets into this Wick installation.' : 'Reconcile supported datasets while preserving records on both installations.'} Gate verifies device possession and owner-approved record mappings before any data sync.</p>
                  <p class="hint">This is logical sync, not a full database restore. Device identity and protected recovery keys are not copied.</p>
                  {#if infrastructure?.logicalJoinPasskey===true}
                    <label for="join-auto-approve">Auto-approve later steps</label>
                    <select id="join-auto-approve" class="entry" bind:value={pairAutoApprove} disabled={pairPending}>
                      <option value="1h">For 1 hour</option>
                      <option value="24h">For 24 hours</option>
                      <option value="until-join-done">Until the join is done</option>
                    </select>
                    <p class="hint">Confirm this invitation with your Gate passkey once. Within this window the device resumes by itself; revoking the device ends it.</p>
                  {/if}
                {:else}
                  <p class="callout warning" role="status">{pairDatabase === 'join' ? 'Joining' : 'Merging'} is not available yet. The logical sync authority and owner approval must be ready.</p>
                {/if}
              {:else}
                <p class="hint">Pairs the device without restoring another device's database.</p>
              {/if}
              <label for="pair-installation">Wick installation</label>
              <select class="entry" id="pair-installation" bind:value={pairInstallation} disabled={pairPending}>
                <option value="existing">Existing installation</option>
                <option value="new">New installation</option>
              </select>
              {#if pairInstallation === 'new'}
                <p>Install first, then generate a fresh token (it expires in five minutes). Enter it only in Wick’s Control Plane or its hidden terminal prompt. Never add the token to a shell command.</p>
                <h3>Install prebuilt release (Linux)</h3>
                <code class="ticket-code">curl -fsSL https://yogasw.github.io/wick/install.sh | sh -s -- --with-service control_plane</code>
                <h3>Build from source (Linux)</h3>
                <code class="ticket-code">curl -fsSL https://yogasw.github.io/wick/deploy-from-source.sh | bash -s -- --with-service control_plane</code>
                <p class="hint">Use a release or source ref that includes this handoff. Native pairing on Termux/Android and macOS is not yet verified. Installation alone does not enroll or join the device.</p>
              {:else}
                <p class="hint">Already installed? Skip installation; run wick-agent plugin setup-status control_plane to check support, or open Admin → Advanced → Wick Control Plane.</p>
              {/if}
              <p><a href="https://yogasw.github.io/wick/plugins/control-plane.html">Control Plane setup guide</a></p>
              <div class="actions">
                <button class="primary" disabled={!canWrite || !enrollmentAvailable || !pairValid || pairPending || !online}>{pairPending ? 'Generating token…' : 'Generate pairing token'}</button>
              </div>
            </form>
          {/if}
          {#if pairError}<p class="callout warning" role="alert">{pairError}</p>{/if}
        </div>
      </section>
    {/if}
    
    {#if route === 'devices/mapping' && state === 'ready' && canWrite && infrastructure?.logicalMappingSetup===true}
      <LogicalMappingSetup {nodes} workspaceId={infrastructure.workspaceId}/>
    {:else if route === 'devices/mapping' && state === 'ready'}
      <p role="status" class="callout">Mapping review is unavailable in this session or deployment. Existing pairing is unchanged.</p>
    {/if}
    {#if route === 'devices/pair' && state === 'ready' && enrollmentAvailable && mode==='readonly'}
      <p class="callout warning">Pairing is disabled in read-only mode.</p>
    {/if}

    {#if route === 'security' && state === 'ready'}
      <section class="data-section" aria-label="Security features">
        <div class="data-row"><div><h2>Cloudflare Access</h2><span class="badge positive">Verified</span></div>
          <p>Gate and its registry API require Cloudflare Access. Your current session has {canWrite ? 'owner access' : 'read-only access'}.</p></div>
        <div class="data-row"><div><h2>Hybrid post-quantum encryption</h2><span class="badge">Check on Wick</span></div>
          <p>Wick handles local encryption. Gate cannot tell whether it is enabled on a device and never reads private keys.</p></div>
        <div class="data-row"><div><h2>Remote key management (KMS)</h2><span class="badge caution">{infrastructure?.kmsRemoteRelease?'Release route configured · boot not verified':'Remote unlock not enabled'}</span></div>
          <p>{infrastructure?.kmsRevoker ? 'A KMS revocation binding is configured. Join recovery is separate and uses a recipient-specific approved recovery envelope.' : 'KMS is not linked to this Gate. Device pairing does not configure remote key management.'} <a href="#workers">View Worker setup guide</a>.</p>
          {#if infrastructure?.kmsRegistration}
            <p>Workspace registration is available. <a href="#devices">Manage device approvals and key fingerprints</a>.</p>
          {/if}</div>
        <div class="data-row"><div><h2>Device access</h2><span class="badge">Registry-managed</span></div>
          <p>Owners can revoke device access from the registry. <a href="#devices">Manage devices</a></p></div>
      </section>
    {/if}

    {#if route === 'audit'}
    <section id="owner-audit" class="section" aria-busy={state === 'loading'}>
      <h2>Registry events</h2>
      {#if state === 'ready' && events.length}
        <ol class="audit card">
          {#each events as event}
            <li><strong>{labels[event.operation]}</strong>
              <small><time datetime={new Date(event.at).toISOString()} title={localTime(event.at)}>{relativeTime(event.at, now)}</time> · {localTime(event.at)}{event.target ? ' · Node ' + event.target : ''}</small>
              {#if event.reference}<small>Reference <code>{event.reference}</code></small>{/if}
            </li>
          {/each}
        </ol>
      {:else if state === 'ready'}
        <div class="card empty"><h3>No registry events yet</h3><p>Pairing and revocation appear after the registry confirms them.</p><a href="#devices">View devices</a></div>
      {/if}
    </section>
    {/if}
  </main>

  <div class="dock-wrap">
    <div class="dock-bar">
      <nav class="gate-dock" aria-label="Workspace">
        {#each sections as item (item.id)}
          {@const showApprovalDot = item.id === 'devices' && pendingApprovalDevices > 0}
          <a href={hashFor(item.id)} aria-label={item.label} aria-current={section.id === item.id || route === 'workers' && item.id === 'overview' ? 'page' : undefined}
            aria-describedby={showApprovalDot ? 'dock-device-approval-description' : undefined}>
            <span class="dock-icon">
              {@render sectionIcon(item.icon)}
              {#if showApprovalDot}<i class="approval-dot dock-approval-dot" aria-hidden="true"></i>{/if}
            </span><span>{item.label}</span>
            {#if showApprovalDot}<span id="dock-device-approval-description" class="sr-only">Action required on {pendingApprovalDevices} {pendingApprovalDevices===1?'device':'devices'}</span>{/if}
          </a>
        {/each}
      </nav>
      {#if state === 'ready'}
        <details class="profile dock-profile" bind:this={profile}>
          <summary bind:this={profileToggle}>
            {@render sectionIcon('M16 8a4 4 0 1 1-8 0 4 4 0 0 1 8 0zM4 21v-2a5 5 0 0 1 5-5h6a5 5 0 0 1 5 5v2')}
            <span>Account</span>
          </summary>
          <div class="profile-menu">
            <strong>{canWrite ? 'Owner profile' : 'Viewer profile'}</strong>
            <small>Cloudflare Access · {canWrite ? 'Owner access' : 'Read-only access'}</small>
            <label>Theme <select value={theme} onchange={(event) => setTheme(event.currentTarget.value)}>
              {#each themes as [value, label] (value)}<option {value}>{label}</option>{/each}
            </select></label>
            <button type="button" class="link-button" disabled={revokePending || pairPending || syncPending} onclick={logout}>Sign out</button>
          </div>
        </details>
      {/if}
    </div>
  </div>

    <dialog bind:this={dialog} class="card revoke-dialog" aria-labelledby="revoke-title"
      oncancel={(event) => { if (revokePending) event.preventDefault(); }}
      onclose={() => { revokeTarget = null; confirmId = ''; }}>
      {#if revokeTarget}
        <form onsubmit={submitRevoke}>
          <h2 id="revoke-title">Revoke access {revokeTarget.label}?</h2>
          <p>The node cannot use this credential again. Queued commands will be removed; already accepted commands may still run.</p>
          <p>To reconnect the device, pair it again.</p>
          <label>Type ID <code>{revokeTarget.id}</code> to confirm
            <input class="entry" type="text" bind:value={confirmId} disabled={revokePending}
              autocomplete="off" autocapitalize="off" spellcheck="false" maxlength="64" required>
          </label>
          <div class="actions">
            <button type="button" bind:this={cancelButton} disabled={revokePending} onclick={closeRevoke}>Cancel</button>
            <button class="revoke-button" disabled={revokePending || confirmId !== revokeTarget.id}>Revoke access now</button>
          </div>
          {#if revokePending}<p class="pending-revoke" role="status">Revoking access and refreshing the registry…</p>{/if}
        </form>
      {/if}
    </dialog>
  
</div>
