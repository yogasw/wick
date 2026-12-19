<script>
  import { onMount } from 'svelte';
  import { loadOwnerPreview } from './owner-preview-client.js';

  const modes = [
    ['exclude', 'Semua kecuali…'], ['connector', 'Connector saja'],
    ['all', 'Semua'], ['custom', 'Pilih sendiri'],
  ];
  const reason = {
    selected: 'Dipilih', dependency: 'Dependensi', full_snapshot: 'Snapshot penuh',
    not_selected: 'Tidak dipilih', default_exclusion: 'Dikecualikan bawaan',
    explicit_exclusion: 'Dikecualikan manual', requires_classification: 'Perlu klasifikasi',
  };
  const failures = {
    access_required: 'Akses pemilik diperlukan. Tidak ada data yang ditampilkan.',
    invalid_response: 'Respons server tidak sesuai kontrak. Tidak ada data yang ditampilkan.',
    invalid_selection: 'Pilihan tidak valid. Pilih sampai 24 tabel.',
    unavailable: 'Pratinjau server tidak tersedia atau pilihan tidak dapat diproses. Tidak ada data yang ditampilkan.',
  };
  const credential = {
    possible: 'Berpotensi ikut; nilai tidak diperiksa',
    unknown: 'Belum diketahui; ada tabel yang perlu diklasifikasi',
    'none-classified': 'Tidak ada tabel credential connector yang terklasifikasi dalam pilihan',
  };
  let mode = $state('exclude');
  let picked = $state([]);
  let excluded = $state([]);
  let catalog = $state([]);
  let result = $state(null);
  let state = $state('loading');
  let controller;
  let total = $derived(picked.length + excluded.length);
  let valid = $derived(total <= 24 && (mode !== 'custom' || picked.length > 0));

  function invalidate() {
    controller?.abort();
    controller = undefined;
    result = null;
    state = 'changed';
  }

  function changeMode(event) {
    invalidate();
    mode = event.currentTarget.value;
    picked = [];
    excluded = [];
  }

  function changeSelection(event, key) {
    invalidate();
    const values = Array.from(event.currentTarget.selectedOptions, (option) => option.value);
    if (key === 'include') {
      picked = values;
      excluded = excluded.filter((name) => !values.includes(name));
    } else {
      excluded = values;
      picked = picked.filter((name) => !values.includes(name));
    }
  }

  async function refresh() {
    invalidate();
    const active = new AbortController();
    controller = active;
    state = 'loading';
    try {
      const next = await loadOwnerPreview({mode, include: picked, exclude: excluded}, {signal: active.signal});
      if (controller !== active) return;
      result = next;
      catalog = next.tables.map((t) => t.name);
      state = 'ready';
    } catch (err) {
      if (controller !== active) return;
      catalog = [];
      picked = [];
      excluded = [];
      mode = 'exclude';
      state = Object.hasOwn(failures, err?.code) ? err.code : 'unavailable';
    } finally {
      if (controller === active) controller = undefined;
    }
  }

  onMount(() => {
    void refresh();
    return () => controller?.abort();
  });
</script>

<div class="app owner-app">
  <a href="#main-preview" class="skip">Lewati ke konten</a>
  <main id="main-preview" tabindex="-1">
    <h1>Pratinjau sinkronisasi Wick</h1>
    <p>Baca saja. Hasil berasal dari SQLite server yang dikonfigurasi untuk akses pemilik. Nilai credential tidak dibaca.</p>
    <form class="card section" onsubmit={(event) => { event.preventDefault(); if (valid) void refresh(); }}>
      <label>Isi database
        <select value={mode} onchange={changeMode}>
          {#each modes as [value, label] (value)}<option {value}>{label}</option>{/each}
        </select>
      </label>
      {#if mode === 'custom'}
        <label>Pilih tabel
          <select multiple value={picked} onchange={(event) => changeSelection(event, 'include')}>
            {#each catalog as name (name)}<option value={name}>{name}</option>{/each}
          </select>
        </label>
      {/if}
      {#if mode === 'exclude' || mode === 'custom'}
        <label>Kecualikan tabel
          <select multiple value={excluded} onchange={(event) => changeSelection(event, 'exclude')}>
            {#each catalog as name (name)}<option value={name}>{name}</option>{/each}
          </select>
        </label>
      {/if}
      <p>Pilih maksimal 24 tabel. Pilihan tidak menyimpan perubahan.</p>
      <button class="primary" disabled={!valid || state === 'loading'}>Muat pratinjau</button>
    </form>

    <section class="card section" aria-busy={state === 'loading'} id="preview-results">
      <h2>Hasil dari server</h2>
      {#if state === 'loading'}<p role="status">Memuat pratinjau…</p>
      {:else if state === 'changed'}<p role="status">Pilihan berubah. Muat pratinjau untuk melihat hasil.</p>
      {:else if state !== 'ready'}<p role="alert">{failures[state]}</p>
      {:else if result}
        <p role="status">{result.selectedCount} dari {result.tables.length} tabel dipilih.</p>
        <p>Credential connector: {credential[result.credentialRisk]}.</p>
        {#if result.classification}<p class="warning callout">Ada tabel yang perlu diklasifikasi.</p>{/if}
        {#if result.ownerMapping}<p class="warning callout">Pemetaan pemilik akun masih diperlukan.</p>{/if}
        {#if result.accessMapping}<p class="warning callout">Pemetaan izin akses masih diperlukan.</p>{/if}
        {#if result.configProjection}<p class="warning callout">Konfigurasi perlu dibatasi ke akun dan scope yang disetujui.</p>{/if}
        {#if result.sensitiveConfig}<p class="warning callout">Pilihan mencakup tabel konfigurasi yang mungkin sensitif.</p>{/if}
        <ul aria-label="Hasil per tabel">
          {#each result.tables as table (table.name)}
            <li><code>{table.name}</code>: {reason[table.reason]}</li>
          {/each}
        </ul>
      {/if}
    </section>
    <p>Mode ini tidak bisa membuat backup, memberi akses, memulihkan data, atau mengaktifkan connector.</p>
  </main>
</div>
