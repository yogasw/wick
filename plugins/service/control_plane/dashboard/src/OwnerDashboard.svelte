<script>
  import { onMount, tick } from 'svelte';
  import {
    loadOwnerOverview, revokeOwnerNode, readOwnerRevocation,
    createOwnerPairing, pairingLabel, pairingFingerprint, LOGOUT_PATH,
  } from './owner-client.js';
  import { r2BucketLinks, readR2Usage, formatR2Bytes } from './r2-links.js';
  import { routeFromHash } from './owner-navigation.js';
  import { relativeTime, summarizeNodes, nodeHealth, STALE_AFTER_MS } from './owner-view.js';

  const verifiedTestSnapshot = import.meta.env.VITE_R2_TEST_SNAPSHOT_VERIFIED === 'true';
  const r2Links = r2BucketLinks(
    import.meta.env.VITE_R2_ACCOUNT_ID,
    import.meta.env.VITE_R2_STAGING_BUCKET,
    import.meta.env.VITE_R2_IMMUTABLE_BUCKET,
  ).map(bucket => ({
    ...bucket, usage: readR2Usage(import.meta.env.VITE_R2_BUCKET_USAGE, bucket.name),
  }));

  let revokeTarget = $state(null);
  let confirmId = $state('');
  let revokePending = $state(false);
  let actionResult = $state(null);
  let dialog = $state();
  let cancelButton = $state();
  let nodeHeading = $state();
  let mutationController;

  const sections = [
    { id: 'overview', label: 'Home', eyebrow: 'Workspace overview', icon: 'M3 10l9-7 9 7v11H3zM9 21v-7h6v7', title: 'Wick Gate', description: 'Check what is connected and choose where to go next.' },
    { id: 'devices', label: 'Devices', eyebrow: 'Registry', icon: 'M3 5h18v12H3zM8 21h8m-4-4v4', title: 'Devices', description: 'Pair and manage the Wick installations that can reach this workspace.' },
    { id: 'storage', label: 'R2 Sync', eyebrow: 'Object storage', icon: 'M7 18H6a4 4 0 1 1 .8-7.9A6 6 0 0 1 18 9a4.5 4.5 0 0 1 .5 9H17m-5-7v10m-3-7 3-3 3 3', title: 'R2 Sync', description: 'View test data and measured usage. Live Wick data is not connected.' },
    { id: 'security', label: 'Security', eyebrow: 'Protection', icon: 'M12 22s7-3.5 7-10V5l-7-3-7 3v7c0 6.5 7 10 7 10Zm-3-10 2 2 4-4', title: 'Security', description: 'See what Gate verifies, what stays on Wick, and what is not connected.' },
    { id: 'audit', label: 'Audit', eyebrow: 'Evidence', icon: 'M6 3h12v18H6zM9 8h6m-6 4h6m-6 4h4', title: 'Audit log', description: 'Confirmed registry events, separate from R2 usage and encryption status.' },
  ];
  let route = $state(typeof window === 'undefined' ? 'overview' : routeFromHash(window.location.hash));
  let section = $derived(sections.find(item => item.id === route.split('/')[0]) ?? sections[0]);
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
    route = next;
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
  let nodes = $state([]);
  let pendingRevocations = $state(0);
  let events = $state([]);
  let controller;
  let updatedAt = $state(null);
  // Mirrors the Worker's DASHBOARD_MODE; the Worker refuses writes itself.
  let mode = $state('readonly');
  let canWrite = $derived(mode === 'manage');
  let now = $state(Date.now());
  let online = $state(typeof navigator === 'undefined' ? true : navigator.onLine !== false);
  let summary = $derived(summarizeNodes(nodes, now));
  const measuredBuckets = r2Links.flatMap(bucket => bucket.usage ? [bucket.usage] : []);
  const storedBytes = measuredBuckets.reduce((total, value) => total + value.bytes, 0);
  const storedObjects = measuredBuckets.reduce((total, value) => total + value.count, 0);
  const measurementAt = measuredBuckets.length ? Math.min(...measuredBuckets.map(value => value.at)) : null;
  const multipleSampleTimes = measuredBuckets.some(value => value.at !== measurementAt);
  const shortTime = new Intl.DateTimeFormat('en-GB', { timeStyle: 'short', timeZone: 'Asia/Jakarta' });
  const shortDate = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'Asia/Jakarta' });
  const tasks = [
    ['devices', 'Devices', 'Every Wick installation appears here after enrollment.'],
    ['storage', 'R2 Sync', 'See transfer scope and measured storage.'],
    ['security', 'Security', 'Review sign-in, local encryption, and remote services.'],
    ['audit', 'Audit log', 'See confirmed device registry activity.'],
  ];
  const taskStatus = (id, activeCount, eventCount) => ({
    devices: activeCount + ' paired',
    storage: 'Live sync off',
    security: 'Access verified',
    audit: eventCount + (eventCount === 1 ? ' recent event' : ' recent events'),
  })[id];
  let stale = $derived(state === 'ready' && updatedAt !== null && now - updatedAt > STALE_AFTER_MS);

  // Pairing: the owner copies the fingerprint the new device shows, gets a
  // one-time ticket back and types it on that device within five minutes.
  let pairLabel = $state('');
  let pairFingerprint = $state('');
  let pairPending = $state(false);
  let pairResult = $state(null);
  let pairError = $state('');
  let pairCopied = $state(false);
  let pairController;
  let pairRemaining = $derived(pairResult ? Math.max(0, Math.ceil((pairResult.expiresAt - now) / 1000)) : 0);
  let pairValid = $derived(pairingLabel(pairLabel) && pairingFingerprint(pairFingerprint.trim()));
  const pairMessages = {
    access_required: 'Pairing was denied. Check your Cloudflare Access session and the dashboard origin.',
    read_only: 'The dashboard is read-only. Pairing is disabled.',
    registry_limit: 'Too many active pairing codes. Wait for an existing code to expire, then try again.',
    invalid_request: 'The registry rejected the label or fingerprint. Check the values from the device.',
    invalid_pairing: 'Enter a label of up to 80 characters and the 43-character device fingerprint.',
    invalid_response: 'The registry returned an unexpected pairing response. The code is hidden.',
    unavailable: 'The registry is unreachable. No pairing code was confirmed. Try again.',
  };
  const dates = new Intl.DateTimeFormat('en-GB', {
    dateStyle: 'medium', timeStyle: 'short', timeZone: 'Asia/Jakarta',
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
  };
  const messages = {
    access_required: 'Owner access required. Reopen the dashboard through its Cloudflare Access hostname and try again.',
    unavailable: 'Could not reach the management API. Check your connection and the /v1 route on this origin.',
    invalid_response: 'The management API returned an unexpected response. Check the /v1 route and API version.',
  };

  function localTime(time) {
    return time === null ? '—' : dates.format(time) + ' (UTC+7)';
  }

  function countdown(seconds) {
    const m = Math.floor(seconds / 60);
    const s = String(seconds % 60).padStart(2, '0');
    return m + ':' + s;
  }

  async function submitPairing(event) {
    event.preventDefault();
    if (!canWrite || pairPending || !online) return;
    const label = pairLabel.trim();
    const fingerprint = pairFingerprint.trim();
    pairError = '';
    pairResult = null;
    pairCopied = false;
    pairPending = true;
    const active = new AbortController();
    pairController = active;
    try {
      const result = await createOwnerPairing({ label, fingerprint }, { signal: active.signal });
      if (active !== pairController) return;
      pairResult = { ...result, label };
      now = Date.now();
    } catch (error) {
      if (active !== pairController) return;
      pairError = pairMessages[error?.code] ?? pairMessages.unavailable;
    } finally {
      if (active === pairController) {
        pairPending = false;
        pairController = undefined;
      }
    }
    // A new enrollment shows up in the audit list as soon as the device uses
    // the ticket; refresh now so the pairing.created entry is visible.
    if (pairResult) void reload();
  }

  function resetPairing() {
    pairResult = null;
    pairError = '';
    pairCopied = false;
    pairLabel = '';
    pairFingerprint = '';
  }

  function logout() {
    // A full navigation, so Access clears its cookie and the page state goes
    // with it. Not offered while a write is in flight: its result would be lost.
    if (revokePending || pairPending) return;
    controller?.abort();
    pairController?.abort();
    resetPairing();
    window.location.assign(LOGOUT_PATH);
  }

  async function copyTicket() {
    if (!pairResult) return;
    try {
      await navigator.clipboard.writeText(pairResult.ticket);
      pairCopied = true;
    } catch {
      pairCopied = false;
      pairError = 'Clipboard access is unavailable. Select and copy the code manually.';
    }
  }

  async function reload() {
    controller?.abort();
    const active = new AbortController();
    controller = active;
    state = 'loading';
    nodes = [];
    events = [];
    updatedAt = null;
    try {
      const result = await loadOwnerOverview({ signal: active.signal });
      if (active !== controller) return;
      nodes = result.nodes;
      pendingRevocations = result.pendingRevocations ?? 0;
      events = result.events;
      mode = result.mode;
      updatedAt = Date.now();
      state = 'ready';
    } catch (error) {
      if (active === controller) state = Object.hasOwn(messages, error?.code) ? error.code : 'unavailable';
    }
  }

  async function openRevoke(node, retry = false) {
    if (!canWrite || revokePending || state !== 'ready' || (!retry && node.revokedAt !== null)) return;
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

  // Count the ticket down once per second, only while one is on screen.
  $effect(() => {
    if (!pairResult) return;
    const timer = setInterval(() => { now = Date.now(); }, 1000);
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
    void reload();
    const goOnline = () => { online = true; void reload(); };
    const goOffline = () => { online = false; };
    window.addEventListener('online', goOnline);
    window.addEventListener('offline', goOffline);
    // Every 30 seconds is enough for relative times and the stale notice.
    const timer = setInterval(() => { now = Date.now(); }, 30_000);
    return () => {
      clearInterval(timer);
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
    {#if route === 'devices/pair'}
      <a href="#devices" class="back-link">← All devices</a>
    {:else if route !== 'overview'}
      <a href="#home" class="back-link mobile-home-link">← Home</a>
    {/if}
    <header class="gate-heading">
      <div>
        <p class="eyebrow">{section.eyebrow}</p>
        <h1 bind:this={pageHeading} tabindex="-1" class:home-title={route === 'overview'}>
          {#if route === 'overview'}<span class="mark" aria-hidden="true">W</span>{/if}
          {route === 'devices/pair' ? 'Pair a device' : section.title}
        </h1>
        <p>{route === 'devices/pair' ? 'A one-time code links a Wick installation to this workspace.' : section.description}</p>
      </div>
      {#if route === 'overview'}
        <span class="connection"><span class="signal" class:off={!online || state !== 'ready'} aria-hidden="true"></span>{!online ? 'Offline' : state === 'ready' ? 'Registry connected' : state === 'loading' ? 'Connecting' : 'Registry unavailable'}</span>
      {:else if route === 'devices' && canWrite && state === 'ready'}
        <a class="gate-button" href="#devices/pair">Pair device</a>
      {:else if route === 'storage' && state === 'ready'}
        <span class="badge caution">Live sync off</span>
      {/if}
    </header>
    {#if route === 'devices' || route === 'audit' || (route === 'overview' && stale)}
      <div class="status-bar gate-meta"><p role="status">
        {#if state === 'loading'}Loading registry…
        {:else if state === 'ready'}Last refreshed: {localTime(updatedAt)}{#if stale} · <span class="stale">Data was fetched {relativeTime(updatedAt, now)}. Refresh for the latest status.</span>{/if}
        {/if}
      </p><button class="link-button" disabled={state === 'loading' || revokePending} onclick={reload}>Refresh</button></div>
    {/if}
    {#if !online}
      <p class="callout warning" role="alert">You are offline. This data may be out of date. The dashboard will refresh when you reconnect.</p>
    {/if}
    {#if state !== 'ready' && state !== 'loading'}
      <p class="callout warning" role="alert">{messages[state]}</p>
      {#if state === 'access_required'}
        <!-- A full navigation lets Cloudflare Access show its sign-in page. -->
        <button type="button" class="primary" onclick={() => window.location.assign('/')}>Sign in again</button>
      {/if}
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
      <dl class="metrics owner-metrics">
        <div class="card metric"><dt>Active nodes</dt><dd>{summary.active}</dd></div>
        <div class="card metric"><dt>No heartbeat yet</dt><dd>{summary.never}</dd></div>
        <div class="card metric" class:warning={summary.quiet > 0}><dt>Quiet for over 1 day</dt><dd>{summary.quiet}</dd></div>
        <div class="card metric"><dt>Revoked nodes</dt><dd>{summary.revoked}</dd></div>
      </dl>
    {/if}
    {#if route === 'overview' && state === 'ready'}
      {#if canWrite && summary.active === 0}
        <section class="next-step" aria-labelledby="gate-next-title">
          <div><p class="eyebrow">Next step</p><h2 id="gate-next-title">Pair your first device</h2><p>Enroll a Wick installation. Pairing does not start data sync.</p></div>
          <a class="gate-button" href="#devices/pair">Pair device</a>
        </section>
      {/if}
      <ul class="task-list" aria-label="Workspace tasks">
        {#each tasks as [id, label, description] (id)}
          {@const item = sections.find(entry => entry.id === id)}
          <li><a href={hashFor(id)}>
            {@render sectionIcon(item.icon)}
            <span><strong>{label}</strong><small>{description}</small></span>
            <span class="badge" class:caution={id === 'storage'} class:positive={id === 'security'}>{taskStatus(id, summary.active, events.length)}</span>
            <span class="chevron" aria-hidden="true">›</span>
          </a></li>
        {/each}
      </ul>
    {/if}

    {#if route === 'storage' && state === 'ready'}
      <section aria-labelledby="owner-storage-title">
        <h2 id="owner-storage-title" class="sr-only">Cloudflare R2 storage</h2>
        {#if measurementAt !== null}
          <dl class="storage-stats" aria-label="Test storage measurement">
            <div><dt>Stored (test)</dt><dd title={storedBytes + ' bytes'}>{formatR2Bytes(storedBytes)}</dd></div>
            <div><dt>Objects</dt><dd>{storedObjects}</dd></div>
            <div><dt>{multipleSampleTimes ? 'Oldest sample' : 'Last measured'}</dt>
              <dd><time datetime={new Date(measurementAt).toISOString()} title={localTime(measurementAt)}>{shortTime.format(measurementAt)}</time></dd>
              <small>{shortDate.format(measurementAt)} · UTC+7</small></div>
          </dl>
        {/if}
        <section class="data-section" aria-labelledby="transfer-scope">
          <h2 id="transfer-scope">Transfer scope</h2>
          <div class="data-row"><div><h3>Test snapshot</h3><span class="badge">{verifiedTestSnapshot ? 'Test only' : 'No record'}</span></div>
            <p>{verifiedTestSnapshot ? 'Encrypted snapshots of synthetic SQLite data, used to verify upload and restore.' : 'No test transfer is recorded for this deployment.'}</p></div>
          <div class="data-row"><div><h3>Live Wick data</h3><span class="badge caution">Not sent</span></div>
            <p>No live database, notes, data tables, workflows, or connector credentials are sent or restored. Incremental sync and PostgreSQL are not available in this deployment.</p></div>
        </section>

        <section class="band buckets" aria-labelledby="bucket-heading">
          <h2 id="bucket-heading">Private bucket details</h2>
          {#each r2Links as bucket (bucket.key)}
            <details>
              <summary>
                <span>{bucket.label}</span>
                {#if bucket.usage}
                  <small>{formatR2Bytes(bucket.usage.bytes)} · {bucket.usage.count} {bucket.usage.count === 1 ? 'object' : 'objects'}</small>
                {/if}
              </summary>
              <div>
                <code>{bucket.name}</code>
                {#if bucket.usage}
                  <small><strong title={bucket.usage.bytes + ' bytes'}>{formatR2Bytes(bucket.usage.bytes)}</strong> stored · {bucket.usage.count} {bucket.usage.count === 1 ? 'object' : 'objects'}</small>
                  <small>Usage checked: <time datetime={new Date(bucket.usage.at).toISOString()}>{localTime(bucket.usage.at)}</time></small>
                {:else}<small>No storage measurement available.</small>{/if}
                <a class="link-button" href={bucket.href} target="_blank" rel="noopener noreferrer">Open bucket: {bucket.label.toLowerCase()} (new tab) <span aria-hidden="true">↗</span></a>
              </div>
            </details>
          {:else}
            <p>No R2 buckets are configured for this environment.</p>
          {/each}
          {#if measurementAt !== null}
            <small class="measurement-note">Includes only measured test buckets. Not live usage or a billing estimate.</small>
          {/if}
        </section>
      </section>
    {/if}
    {#if route === 'devices'}
    <section id="owner-nodes" class="section" aria-busy={state === 'loading'}>
      <h2 class="sr-only" tabindex="-1" bind:this={nodeHeading}>Registered devices</h2>
      {#if state === 'ready' && pendingRevocations}
        <p class="callout warning" role="status">{pendingRevocations}{pendingRevocations === 1000 ? '+' : ''} revocations awaiting confirmation from other services.</p>
      {/if}
      {#if state === 'ready' && nodes.length}
        <div class="cards">
          {#each nodes as node (node.id)}
            {@const health = nodeHealth(node, now)}
            <article class="card">
              <h3>{node.label}</h3>
              <p><span class="pill" class:warning={health === 'revoked' || health === 'quiet'} class:muted={health === 'never'}>{health === 'revoked' ? 'Access revoked' : health === 'never' ? 'No heartbeat yet' : health === 'quiet' ? 'No heartbeat for over 1 day' : 'Heartbeat recorded'}</span></p>
              <dl class="facts">
                <div><dt>Platform</dt><dd>{node.platform}</dd></div>
                <div><dt>Version</dt><dd>{node.version ?? '—'}</dd></div>
                <div><dt>Enrolled</dt><dd>{localTime(node.createdAt)}<small>{relativeTime(node.createdAt, now)}</small></dd></div>
                <div><dt>Last heartbeat</dt><dd>{localTime(node.lastSeen)}{#if node.lastSeen !== null}<small>{relativeTime(node.lastSeen, now)}</small>{/if}</dd></div>
                {#if node.revokedAt !== null}<div><dt>Revoked</dt><dd>{localTime(node.revokedAt)}<small>{relativeTime(node.revokedAt, now)}</small></dd></div>{/if}
              </dl>
              <details class="node-identifiers"><summary>Node identifiers</summary>
                <dl><dt>ID</dt><dd><code>{node.id}</code></dd><dt>Registered fingerprint</dt><dd><code>{node.fingerprint}</code></dd></dl>
              </details>
              {#if canWrite && node.revokedAt === null}
                <button class="revoke-button" disabled={revokePending} onclick={() => openRevoke(node)}>Revoke access <span class="sr-only">{node.label}</span></button>
              {/if}
            </article>
          {/each}
        </div>
      {:else if state === 'ready'}<div class="card empty"><h2>No devices paired</h2><p>Once paired, a device appears here with its version and last heartbeat.</p></div>
      {/if}
    </section>
    {/if}
    
    {#if route === 'devices/pair' && state === 'ready' && canWrite}
      <section id="owner-pairing" class="section" aria-labelledby="pairing-title">
        <h2 id="pairing-title">Device setup</h2>
        <div class="card pairing">
          {#if pairResult}
            <div class="ticket" role="status">
              {#if pairRemaining > 0}
                <p>Pairing code for <strong>{pairResult.label}</strong>. Enter it on the device within <strong class="countdown">{countdown(pairRemaining)}</strong>.</p>
                <code class="ticket-code" aria-label="Pairing code">{pairResult.ticket}</code>
                <p class="hint">This code is shown once and is not stored in this browser.</p>
              {:else}
                <p>Pairing code for <strong>{pairResult.label}</strong> has expired. Create a new code if the device is not paired.</p>
              {/if}
            </div>
            <div class="actions">
              {#if pairRemaining > 0}<button type="button" class="primary" onclick={copyTicket}>{pairCopied ? 'Copied' : 'Copy code'}</button>{/if}
              <button type="button" onclick={resetPairing}>Create a new code</button>
            </div>
          {:else}
            <form onsubmit={submitPairing}>
              <ol class="steps">
                <li>Start pairing on the new device to see its 43-character fingerprint.</li>
                <li>Enter a label and paste the fingerprint here.</li>
                <li>Enter the resulting code on the device within 5 minutes.</li>
              </ol>
              <label for="pair-label">Device label</label>
              <input id="pair-label" class="entry" type="text" bind:value={pairLabel} maxlength="80"
                autocomplete="off" placeholder="e.g. Work laptop" disabled={pairPending} required>
              <label for="pair-fingerprint">Device fingerprint</label>
              <input id="pair-fingerprint" class="entry mono" type="text" bind:value={pairFingerprint} maxlength="64"
                autocomplete="off" autocapitalize="off" spellcheck="false" disabled={pairPending} required
                aria-invalid={pairFingerprint.trim() !== '' && !pairingFingerprint(pairFingerprint.trim())}
                aria-describedby="pair-fingerprint-hint">
              <small id="pair-fingerprint-hint">{pairFingerprint.trim() === '' || pairingFingerprint(pairFingerprint.trim()) ? '43 characters: letters, digits, - or _.' : 'Length: ' + pairFingerprint.trim().length + ' characters; must be exactly 43.'}</small>
              <div class="actions">
                <button class="primary" disabled={!pairValid || pairPending || !online}>{pairPending ? 'Creating code…' : 'Create pairing code'}</button>
              </div>
            </form>
          {/if}
          {#if pairError}<p class="callout warning" role="alert">{pairError}</p>{/if}
        </div>
      </section>
    {/if}
    
    {#if route === 'devices/pair' && state === 'ready' && !canWrite}
      <p class="callout warning">Pairing is disabled in read-only mode.</p>
    {/if}

    {#if route === 'security' && state === 'ready'}
      <section class="data-section" aria-label="Security features">
        <div class="data-row"><div><h2>Cloudflare Access</h2><span class="badge positive">Verified</span></div>
          <p>Gate and its registry API require Cloudflare Access. Your current session has {canWrite ? 'owner access' : 'read-only access'}.</p></div>
        <div class="data-row"><div><h2>Hybrid post-quantum encryption</h2><span class="badge">Not reported</span></div>
          <p>Wick can protect data locally on each node. Gate does not read private keys or report a node's live encryption state.</p></div>
        <div class="data-row"><div><h2>Remote KMS</h2><span class="badge caution">Not connected</span></div>
          <p>Remote unlock and command approvals are not connected to this deployment.</p></div>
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
          <a href={hashFor(item.id)} aria-current={section.id === item.id ? 'page' : undefined}>
            {@render sectionIcon(item.icon)}<span>{item.label}</span>
          </a>
        {/each}
      </nav>
      {#if state === 'ready'}
        <details class="profile dock-profile" bind:this={profile}>
          <summary bind:this={profileToggle} title={canWrite ? 'Owner account' : 'Viewer account'}>
            <span class="avatar" aria-hidden="true">{canWrite ? 'O' : 'V'}</span>
            <span class="sr-only">{canWrite ? 'Owner account' : 'Viewer account'}</span>
          </summary>
          <div class="profile-menu">
            <strong>{canWrite ? 'Owner profile' : 'Viewer profile'}</strong>
            <small>Cloudflare Access · {canWrite ? 'Owner access' : 'Read-only access'}</small>
            <label>Theme <select value={theme} onchange={(event) => setTheme(event.currentTarget.value)}>
              {#each themes as [value, label] (value)}<option {value}>{label}</option>{/each}
            </select></label>
            <button type="button" class="link-button" disabled={revokePending || pairPending} onclick={logout}>Sign out</button>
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
