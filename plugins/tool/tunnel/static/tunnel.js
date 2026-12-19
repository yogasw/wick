(() => {
  const root = document.querySelector('#tunnel-dashboard');
  if (!root || root.dataset.initialized) return;
  root.dataset.initialized = 'true';
  const $ = selector => root.querySelector(selector);
  const base = '/tools/tunnel';
  const rows = new Map();
  const pending = new Map();
  const feedback = new Map();
  const actionMessages = {
    start: ['Starting client…', 'Client process started.'],
    stop: ['Stopping client…', 'Client process stopped.'],
    restart: ['Restarting client…', 'Client process restarted.'],
    install: ['Downloading client…', 'Client binary is ready.'],
  };
  let refreshing, statusUnavailable = false, last;
  let checkedAt = $('#refresh-state').dataset.checkedAt;

  function el(tag, attrs = {}, ...children) {
    const node = document.createElement(tag);
    for (const [key, value] of Object.entries(attrs)) {
      if (key === 'class') node.className = value;
      else if (key === 'text') node.textContent = value;
      else node.setAttribute(key, value);
    }
    node.append(...children.filter(child => child !== null && child !== undefined));
    return node;
  }
  function stateTone(state) {
    if (state === 'connected') return 'ok';
    if (state === 'attention') return 'bad';
    if (state === 'stopped' || state === 'supervised') return 'idle';
    return 'warn';
  }
  // A check row gets a dot from its value: green when it passed, red when it
  // failed, grey while unknown. The label text stays the source of truth.
  function checkTone(value) {
    const v = String(value || '');
    if (/^(Passed|Running|OpenAI accepted|Between polls|Poll in progress)/.test(v)) return 'ok';
    if (/rejected|denied|Unavailable|error|HTTP [45]\d\d|failed|timed out/i.test(v)) return 'bad';
    if (/^(Not checked|Not observed|Unknown|Unverified|Stopped)/.test(v)) return 'idle';
    return 'warn';
  }
  function grid(items, mono) {
    return el('dl', {class: 'tn-grid'}, ...items.flatMap(item => [
      el('dt', {text: item.label}),
      el('dd', {class: mono && /key|token|PAT|ID|endpoint/i.test(item.label) ? 'tn-mono' : ''},
        mono ? null : el('span', {class: 'tn-dot', 'data-tone': checkTone(item.value)}),
        el('span', {text: item.value})),
    ]));
  }
  function eventList(events) {
    return el('details', {},
      el('summary', {class: 'tn-h cursor-pointer', text: 'Recent events (' + events.length + ')'}),
      el('ul', {class: 'mt-2 space-y-1 text-sm'}, ...events.slice().reverse().map(event => {
        const parts = [event.label];
        if (event.http_status) parts.push('HTTP ' + event.http_status);
        if (event.retry_ms) parts.push('retry in ' + Math.round(event.retry_ms / 1000) + ' s');
        return el('li', {}, el('time', {class: 'tn-mono opacity-60', datetime: event.time, text: shortTime(event.time)}), ' · ' + parts.join(' · '));
      })));
  }
  function shortTime(value) {
    const date = new Date(value);
    return isNaN(date) ? value : date.toLocaleString([], {month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit'});
  }
  function buttons(p) {
    const wrap = el('span', {class: 'tn-actions'});
    for (const action of ['start', 'stop', 'restart']) {
      if (p.controls[action]) wrap.append(el('button', {type: 'button', class: 'tn-btn', 'data-action': action, 'data-provider': p.provider, text: action[0].toUpperCase() + action.slice(1)}));
    }
    return wrap;
  }
  function buildRow(p) {
    const row = el('details', {class: 'tn-row', 'data-card': p.provider});
    row.append(el('summary', {class: 'tn-head'},
      el('span', {class: 'tn-chev', text: '▸'}),
      el('span', {class: 'tn-dot', 'data-state-dot': ''}),
      el('span', {class: 'tn-title'},
        el('b', {'data-name': ''}),
        el('small', {'data-label': ''})),
      el('span', {'data-head-actions': ''})),
      el('div', {class: 'tn-body', 'data-body': ''}));
    // Buttons in the header act without opening the row.
    row.querySelector('[data-head-actions]').addEventListener('click', event => {
      if (event.target.closest('[data-action]')) event.preventDefault();
    });
    return row;
  }
  function renderRow(row, p) {
    row.querySelector('[data-state-dot]').dataset.tone = stateTone(p.state);
    row.querySelector('[data-name]').textContent = p.name;
    const progress = pending.get(p.provider) || p.controls.pending || '';
    row.querySelector('[data-label]').textContent = progress || p.label;
    row.querySelector('[data-head-actions]').replaceChildren(buttons(p));
    const body = [];
    if (p.next_action) body.push(el('p', {class: 'tn-note', text: p.next_action}));
    if (p.detail) body.push(el('p', {class: 'text-sm opacity-80', text: p.detail}));
    const note = feedback.get(p.provider);
    if (note) body.push(el('p', {class: 'text-sm', role: 'status', text: note}));
    body.push(el('div', {}, el('div', {class: 'tn-h', text: 'Checks'}), grid(p.evidence || [], false)));
    body.push(el('div', {}, el('div', {class: 'tn-h', text: 'Configuration'}), grid(p.settings || [], true)));
    const client = el('div', {class: 'tn-split'},
      el('span', {class: 'opacity-70', text: 'Client binary: ' + (p.binary_source || 'unavailable')}));
    if (p.controls.install_label) client.append(el('button', {type: 'button', class: 'tn-btn', 'data-action': 'install', 'data-provider': p.provider, text: p.controls.install_label}));
    body.push(client);
    if (p.events && p.events.length) body.push(eventList(p.events));
    row.querySelector('[data-body]').replaceChildren(...body);
    const busy = !!progress || statusUnavailable;
    for (const button of row.querySelectorAll('[data-action]')) button.disabled = busy;
  }
  function render(data) {
    last = data;
    $('#runtime').textContent = 'Host ' + data.host;
    const providers = data.providers || [];
    const used = providers.filter(p => p.enabled || p.active || p.external);
    const unused = providers.filter(p => !used.includes(p));
    const list = $('#providers');
    const query = $('#filter').value.trim().toLowerCase();
    $('#filter').hidden = used.length < 6;
    for (const p of used) {
      let row = rows.get(p.provider);
      if (!row) {
        row = buildRow(p);
        // Open the row on first load when it needs attention.
        if (p.state === 'attention' && used.length < 6) row.open = true;
        rows.set(p.provider, row);
      }
      renderRow(row, p);
      row.hidden = !!query && !p.name.toLowerCase().includes(query);
      list.append(row);
    }
    for (const [key, row] of rows) {
      if (!used.some(p => p.provider === key)) { row.remove(); rows.delete(key); }
    }
    if (!used.length) list.replaceChildren(el('p', {class: 'tn-note', text: 'No tunnel is in use. Turn one on in Settings.'}));
    const unusedNote = $('#unused');
    unusedNote.hidden = !unused.length;
    unusedNote.replaceChildren('Not in use: ' + unused.map(p => p.name).join(', ') + ' · ', el('a', {href: '/manager/tools/tunnel', class: 'underline', text: 'turn on in Settings'}));
    const counts = used.reduce((acc, p) => { acc[stateTone(p.state)]++; return acc; }, {ok: 0, warn: 0, bad: 0, idle: 0});
    const parts = [used.length + ' in use'];
    if (counts.ok) parts.push(counts.ok + ' healthy');
    if (counts.bad) parts.push(counts.bad + ' need attention');
    if (counts.warn) parts.push(counts.warn + ' checking');
    if (counts.idle) parts.push(counts.idle + ' stopped');
    $('#summary').textContent = parts.join(' · ');
    checkedAt = data.checked_at;
    $('#refresh-state').textContent = 'Last checked ' + shortTime(checkedAt);
  }
  async function request(path, options = {}) {
    const response = await fetch(path, {credentials: 'same-origin', ...options});
    if (!response.ok) {
      let detail = '';
      try { detail = (await response.json()).error || ''; } catch {}
      throw new Error(detail || 'Request failed (HTTP ' + response.status + ')');
    }
    return response.json();
  }
  async function refreshStatus() {
    try {
      const data = await request(base + '/api/status', {cache: 'no-store'});
      statusUnavailable = false;
      render(data);
    } catch {
      statusUnavailable = true;
      if (last) render(last);
      $('#refresh-state').textContent = 'Refresh failed · Last checked ' + shortTime(checkedAt);
    }
  }
  function refresh() {
    if (!root.isConnected) return;
    refreshing ??= refreshStatus().finally(() => { refreshing = undefined; });
    return refreshing;
  }
  root.addEventListener('click', async event => {
    const button = event.target.closest('[data-action]');
    if (!button || button.disabled) return;
    const provider = button.dataset.provider;
    const action = button.dataset.action;
    if (!provider || pending.has(provider) || !actionMessages[action]) return;
    const [progress, success] = actionMessages[action];
    pending.set(provider, progress);
    feedback.delete(provider);
    if (last) render(last);
    try {
      await request(base + '/api/action/' + encodeURIComponent(provider) + '/' + encodeURIComponent(action), {
        method: 'POST', headers: {'X-Requested-With': 'fetch'},
      });
      feedback.set(provider, success);
    } catch (error) {
      feedback.set(provider, error.message);
      const row = rows.get(provider);
      if (row) row.open = true;
    } finally {
      // A status request that began during the operation may still show the
      // previous state. Wait for a fresh snapshot before unlocking the row.
      await refreshing;
      pending.delete(provider);
      await refresh();
    }
  });
  $('#filter').addEventListener('input', () => { if (last) render(last); });
  try { render(JSON.parse($('#tunnel-data').textContent)); } catch {}
  async function poll() {
    if (!root.isConnected) return;
    if (!document.hidden) await refresh();
    setTimeout(poll, 6000);
  }
  setTimeout(poll, 6000);
})();
