(() => {
  const root = document.querySelector('#tunnel-dashboard');
  if (!root || root.dataset.initialized) return;
  root.dataset.initialized = 'true';
  const $ = selector => root.querySelector(selector);
  const base = '/tools/tunnel';
  const cards = new Map([...root.querySelectorAll('[data-card]')].map(card => [card.dataset.card, card]));
  const pending = new Map();
  const actionMessages = {
    start: ['Starting client…', 'Client process started.'],
    stop: ['Stopping client…', 'Client process stopped.'],
    restart: ['Restarting client…', 'Client process restarted.'],
    install: ['Downloading client…', 'Client binary is ready.'],
  };
  let refreshing, statusUnavailable = false, catalogLoaded = false;
  let checkedAt = $('#refresh-state').dataset.checkedAt;
  async function request(path, options = {}) {
    const response = await fetch(path, {credentials: 'same-origin', ...options});
    if (!response.ok) {
      let detail = '';
      try { detail = (await response.json()).error || ''; } catch {}
      throw new Error(detail || 'Request failed (HTTP ' + response.status + ')');
    }
    return response.json();
  }
  function render(data) {
    $('#runtime').textContent = 'Host ' + data.host + ' · Wick managed clients';
    for (const p of data.providers || []) {
      const card = cards.get(p.provider);
      if (!card) continue;
      card.querySelector('[data-enabled]').textContent = p.enabled ? 'Enabled' : 'Disabled';
      const badge = card.querySelector('[data-state]');
      badge.textContent = p.label;
      badge.classList.toggle('text-green-600', p.state === 'connected');
      badge.classList.toggle('text-red-600', p.state === 'attention');
      const detail = card.querySelector('[data-detail]');
      detail.textContent = p.detail || '';
      detail.hidden = !p.detail;
      const next = card.querySelector('[data-next]');
      next.textContent = p.next_action || '';
      next.hidden = !p.next_action;
      card.querySelector('[data-evidence]').replaceChildren(...p.evidence.map(evidenceRow));
      card.querySelector('[data-source]').textContent = p.binary_source || 'unavailable';
      renderControls(card, p.controls);
    }
    for (const field of root.querySelectorAll('[data-config]')) {
      const value = data.config?.[field.dataset.config];
      field.textContent = value || 'Not configured';
    }
    const events = data.events || [];
    $('#events').replaceChildren(...events.map(eventRow));
    $('#events-empty').hidden = events.length > 0;
    checkedAt = data.checked_at;
    $('#refresh-state').textContent = 'Last checked ' + checkedAt;
  }
  function renderControls(card, controls) {
    card.dataset.serverProgress = controls.pending || '';
    for (const button of card.querySelectorAll('[data-action]')) {
      const action = button.dataset.action;
      button.hidden = action === 'install' ? !controls.install_label : !controls[action];
      if (action === 'install') button.textContent = controls.install_label || '';
    }
    updateControls(card);
  }
  function setNote(node, text) {
    if (node.textContent !== text) node.textContent = text;
    node.hidden = !text;
  }
  function updateControls(card) {
    const progress = pending.get(card) || card.dataset.serverProgress || '';
    setNote(card.querySelector('[data-progress]'), progress);
    for (const button of card.querySelectorAll('[data-action]')) {
      button.disabled = button.hidden || !!progress || statusUnavailable;
    }
  }
  function evidenceRow(item) {
    const row = document.createElement('div');
    const label = document.createElement('dt');
    const value = document.createElement('dd');
    label.className = 'text-xs opacity-60';
    label.textContent = item.label;
    value.textContent = item.value;
    row.append(label, value);
    return row;
  }
  function eventRow(event) {
    const row = document.createElement('li');
    const time = document.createElement('time');
    time.className = 'text-xs opacity-60';
    time.dateTime = event.time;
    time.textContent = event.time;
    const parts = [event.label];
    if (event.http_status) parts.push('HTTP ' + event.http_status);
    if (event.retry_ms) parts.push('Retry delay ' + event.retry_ms + ' ms');
    row.append(time, ' · ' + parts.join(' · '));
    return row;
  }
  async function refreshStatus() {
    try {
      const data = await request(base + '/api/status', {cache: 'no-store'});
      statusUnavailable = false;
      render(data);
    }
    catch {
      statusUnavailable = true;
      for (const card of cards.values()) updateControls(card);
      for (const badge of root.querySelectorAll('[data-state]')) badge.classList.remove('text-green-600');
      $('#refresh-state').textContent = 'Refresh failed · Last checked ' + checkedAt;
    }
  }
  function refresh() {
    if (!root.isConnected) return;
    refreshing ??= refreshStatus().finally(() => { refreshing = undefined; });
    return refreshing;
  }
  root.addEventListener('click', async event => {
    const button = event.target.closest('[data-action]');
    if (!button || button.disabled || button.hidden) return;
    const card = button.closest('[data-card]');
    const action = button.dataset.action;
    if (!card || pending.has(card) || !actionMessages[action]) return;
    const [progress, success] = actionMessages[action];
    const feedback = card.querySelector('[data-feedback]');
    pending.set(card, progress);
    setNote(feedback, '');
    updateControls(card);
    try {
      await request(base + '/api/action/' + encodeURIComponent(card.dataset.card) + '/' + encodeURIComponent(action), {
        method: 'POST', headers: {'X-Requested-With': 'fetch'}
      });
      setNote(feedback, success);
    } catch (error) {
      setNote(feedback, error.message);
    } finally {
      // A status request that began during the operation may still show its
      // previous state. Wait for a fresh snapshot before unlocking this card.
      await refreshing;
      await refresh();
      pending.delete(card);
      updateControls(card);
    }
  });
  $('#catalog-panel').addEventListener('toggle', async event => {
    if (!event.target.open || catalogLoaded) return;
    $('#catalog').textContent = 'Loading connectors…';
    try {
      const data = await request('/manager/api/connectors');
      const rows = Array.isArray(data) ? data : (data.connectors || data.items || []);
      $('#catalog').replaceChildren();
      for (const row of rows) {
        const div = document.createElement('div');
        div.className = 'border-b py-2';
        div.textContent = (row.name || row.key || 'Connector') + ' · ' + Number(row.active_count || 0) + ' active · ' + Number(row.needs_setup_count || 0) + ' need setup';
        $('#catalog').append(div);
      }
      if (!rows.length) $('#catalog').textContent = 'No connector definitions returned.';
      catalogLoaded = true;
    } catch (error) { $('#catalog').textContent = error.message + ' · close and reopen to retry'; }
  });
  async function poll() {
    if (!root.isConnected) return;
    if (!document.hidden) await refresh();
    setTimeout(poll, 6000);
  }
  poll();
})();
