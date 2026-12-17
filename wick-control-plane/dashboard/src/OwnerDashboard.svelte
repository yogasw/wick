<script>
  import { onMount } from 'svelte';
  import { loadOwnerOverview } from './owner-client.js';

  let theme = $state('system');
  let state = $state('loading');
  let nodes = $state([]);
  let events = $state([]);
  let controller;
  let updatedAt = $state(null);
  const dates = new Intl.DateTimeFormat('id-ID', {
    dateStyle: 'medium', timeStyle: 'short', timeZone: 'Asia/Jakarta',
  });
  const labels = {
    'pairing.created': 'Kode pairing dibuat',
    'node.enrolled': 'Node dipasangkan',
    'node.revoked': 'Akses node dicabut',
    'command.queued': 'Perintah masuk antrean',
    'command.applied': 'Perintah diterapkan',
    'command.rejected': 'Perintah ditolak',
    'command.failed': 'Perintah gagal',
  };
  const messages = {
    access_required: 'Akses pemilik diperlukan. Buka kembali dashboard melalui hostname Cloudflare Access yang benar, lalu coba lagi.',
    unavailable: 'API pengelolaan tidak dapat dijangkau. Periksa koneksi dan rute /v1 pada origin ini.',
    invalid_response: 'API pengelolaan mengembalikan respons yang tidak cocok. Periksa rute /v1 dan versi kontraknya.',
  };

  function localTime(time) {
    return time === null ? '—' : dates.format(time) + ' WIB';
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
      events = result.events;
      updatedAt = Date.now();
      state = 'ready';
    } catch (error) {
      if (active === controller) state = Object.hasOwn(messages, error?.code) ? error.code : 'unavailable';
    }
  }

  onMount(() => {
    void reload();
    return () => {
      const active = controller;
      controller = undefined;
      active?.abort();
    };
  });
</script>

<div class="app owner-app" data-theme={theme}>
  <a href="#main-owner" class="skip">Lewati ke konten</a>
  <aside class="sidebar">
    <a class="brand" href="#main-owner"><span class="mark" aria-hidden="true">W</span><span>Wick <small>Control Plane</small></span></a>
    <nav aria-label="Navigasi registry">
      <a href="#owner-nodes">Node</a><a href="#owner-audit">Audit &amp; keamanan</a>
    </nav>
    <footer>Baca saja · akses pemilik</footer>
  </aside>

  <main id="main-owner" tabindex="-1">
    <div class="toolbar">
      <strong>Registry pengelolaan</strong>
      <label class="inline">Tema
        <select bind:value={theme}><option value="system">Sistem</option><option value="light">Terang</option><option value="dark">Gelap</option></select>
      </label>
    </div>
    <div class="banner">
      <strong>Baca saja</strong>
      <span>Data dari API pengelolaan. Dashboard ini tidak menerbitkan pairing, persetujuan, perintah, atau backup.</span>
    </div>
    <div class="heading">
      <p class="eyebrow">CONTROL PLANE</p>
      <h1>Node dan audit</h1>
      <p>Status dikelola melalui Cloudflare Access pada origin yang sama. Tidak ada token yang perlu ditempel.</p>
    </div>
    <div class="status-bar"><p role="status">
      {#if state === 'loading'}Memuat registry…
      {:else if state === 'ready'}Terakhir diambil: {localTime(updatedAt)}
      {/if}
    </p><button disabled={state === 'loading'} onclick={reload}>Muat ulang</button></div>
    {#if state !== 'ready' && state !== 'loading'}
      <p class="callout warning" role="alert">{messages[state]}</p>
    {/if}
    <section id="owner-nodes" class="section" aria-busy={state === 'loading'}>
      <h2>Node</h2>
      {#if state === 'ready' && nodes.length}
        <div class="cards">
          {#each nodes as node (node.id)}
            <article class="card">
              <h3>{node.label}</h3>
              <p><span class="pill" class:warning={node.revokedAt !== null}>{node.revokedAt !== null ? 'Akses dicabut' : node.lastSeen === null ? 'Belum ada heartbeat' : 'Heartbeat tercatat'}</span></p>
              <dl class="facts">
                <div><dt>Platform</dt><dd>{node.platform}</dd></div>
                <div><dt>Versi</dt><dd>{node.version ?? '—'}</dd></div>
                <div><dt>Terdaftar</dt><dd>{localTime(node.createdAt)}</dd></div>
                <div><dt>Heartbeat terakhir</dt><dd>{localTime(node.lastSeen)}</dd></div>
                {#if node.revokedAt !== null}<div><dt>Dicabut</dt><dd>{localTime(node.revokedAt)}</dd></div>{/if}
              </dl>
              <details class="node-identifiers"><summary>Identitas node</summary>
                <dl><dt>ID</dt><dd><code>{node.id}</code></dd><dt>Sidik jari terdaftar</dt><dd><code>{node.fingerprint}</code></dd></dl>
              </details>
            </article>
          {/each}
        </div>
      {:else if state === 'ready'}<p class="card">Belum ada node terdaftar.</p>
      {/if}
    </section>
    <section id="owner-audit" class="section" aria-busy={state === 'loading'}>
      <h2>Audit &amp; keamanan</h2>
      {#if state === 'ready' && events.length}
        <ol class="audit card">
          {#each events as event}
            <li><strong>{labels[event.operation]}</strong>
              <small>{localTime(event.at)}{event.target ? ' · Node ' + event.target : ''}</small>
              {#if event.reference}<small>Referensi <code>{event.reference}</code></small>{/if}
            </li>
          {/each}
        </ol>
      {:else if state === 'ready'}<p class="card">Belum ada peristiwa audit.</p>
      {/if}
    </section>
  </main>
</div>
