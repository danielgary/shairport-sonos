(() => {
  'use strict';
  const $ = id => document.getElementById(id);
  const ui = Object.fromEntries(['network', 'discover', 'rooms', 'empty', 'empty-title', 'empty-text', 'notice', 'apply', 'save-state', 'selected-count', 'scan-state', 'bridge-state', 'last-update'].map(id => [id, $(id)]));
  let rooms = new Map();
  let interfaces = [];
  let currentNetwork = { interface: '', lan_address: '' };
  let savedSignature = '';
  let loaded = false;
  let busy = false;
  let polling = false;
  let status = null;
  let hasScanned = false;
  const cardNodes = new Map();

  class APIError extends Error {
    constructor(message, code) { super(message); this.code = code; }
  }
  async function api(path, options = {}) {
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), options.method === 'PUT' ? 60000 : options.method === 'POST' ? 30000 : 12000);
    const headers = { Accept: 'application/json', 'X-Bridge-Request': '1' };
    if (options.body !== undefined) headers['Content-Type'] = 'application/json';
    try {
      const response = await fetch(path, { ...options, headers, credentials: 'same-origin', cache: 'no-store', signal: controller.signal, body: options.body === undefined ? undefined : JSON.stringify(options.body) });
      const text = await response.text();
      let data = null;
      try { data = text ? JSON.parse(text) : null; } catch { /* HTTP failures can have plain-text bodies. */ }
      if (!response.ok) {
        const detail = data && typeof data.error === 'string' ? data.error : data && typeof data.message === 'string' ? data.message : '';
        throw new APIError(detail || `The bridge could not complete this request (${response.status}). Try again.`, response.status);
      }
      if (text && data === null) throw new APIError('The bridge returned an unexpected response. Try connecting again.', response.status);
      return data;
    } catch (error) {
      if (error.name === 'AbortError') throw new Error('The bridge took too long to respond. Check the connection and try again.');
      if (error instanceof TypeError) throw new Error('Cannot reach the bridge. Check that it is running, then try again.');
      throw error;
    } finally { clearTimeout(timeout); }
  }
  function notify(message, kind = '') {
    ui.notice.textContent = message;
    ui.notice.className = `notice ${kind}`;
    ui.notice.hidden = !message;
    ui.notice.setAttribute('role', kind === 'error' ? 'alert' : 'status');
  }
  function showError(error) {
    notify(error.message || 'Something went wrong. Please try again.', 'error');
  }
  function setBridgeState(label, kind) {
    ui['bridge-state'].className = `pill ${kind}`;
    ui['bridge-state'].lastElementChild.textContent = label;
  }
  function selectedPayload() {
    return { ...currentNetwork, endpoints: [...rooms.values()].filter(room => room.saved || room.enabled).map(room => ({ uuid: room.uuid, name: room.name.trim(), bootstrap_ip: room.bootstrap_ip || '', enabled: Boolean(room.enabled) })).sort((a, b) => a.uuid.localeCompare(b.uuid)) };
  }
  function signature() { return JSON.stringify(selectedPayload()); }
  function dirty() { return loaded && signature() !== savedSignature; }
  function validNetwork() { return interfaces.some(item => item.interface === currentNetwork.interface && item.address === currentNetwork.lan_address); }
  function validationErrors() {
    const errors = new Map();
    const names = new Map();
    for (const room of rooms.values()) {
      if (!room.enabled) continue;
      const name = room.name.trim();
      if (!name || name.length > 50 || !/^[\x20-\x7e]+$/.test(name)) errors.set(room.uuid, 'Use 1 to 50 plain English letters, numbers or punctuation.');
      const key = name.toLowerCase();
      if (name && names.has(key)) {
        errors.set(room.uuid, 'Choose a different name for each AirPlay destination.');
        errors.set(names.get(key), 'Choose a different name for each AirPlay destination.');
      }
      names.set(key, room.uuid);
    }
    return errors;
  }
  function updateControls() {
    const errors = validationErrors();
    const changed = dirty();
    const selected = [...rooms.values()].filter(room => room.enabled).length;
    ui['selected-count'].textContent = String(selected);
    ui.network.disabled = busy || !loaded || interfaces.length === 0;
    ui.discover.disabled = busy || !loaded || !validNetwork();
    ui.apply.disabled = busy || !loaded || !changed || !validNetwork() || errors.size > 0;
    ui['save-state'].textContent = busy ? 'Working…' : errors.size ? 'Check the destination names below' : changed ? 'Changes ready to apply' : loaded ? 'Your selection is saved' : 'Loading your settings';
    for (const [uuid, node] of cardNodes) {
      const room = rooms.get(uuid);
      node.checkbox.disabled = busy;
      node.name.disabled = busy || !room.enabled;
      node.name.readOnly = room.saved;
      node.card.classList.toggle('selected', room.enabled);
      node.card.classList.toggle('invalid', errors.has(uuid));
      node.error.textContent = errors.get(uuid) || '';
      node.error.hidden = !errors.has(uuid);
      node.name.setAttribute('aria-invalid', String(errors.has(uuid)));
    }
  }
  function element(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  }
  function renderRooms() {
    ui.rooms.replaceChildren();
    cardNodes.clear();
    const entries = [...rooms.values()].sort((a, b) => a.roomName.localeCompare(b.roomName));
    entries.forEach((room, index) => {
      const card = element('article', 'room-card');
      const top = element('div', 'room-top');
      const checkbox = element('input');
      checkbox.type = 'checkbox'; checkbox.id = `room-${index}`; checkbox.checked = room.enabled;
      const title = element('div', 'room-title');
      const label = element('label', '', room.roomName); label.htmlFor = checkbox.id;
      title.append(label, element('div', 'room-found', room.found ? 'Found on your network' : hasScanned ? 'Not found in the latest scan' : 'Saved room'));
      const pill = element('span', 'pill neutral room-status');
      top.append(checkbox, title, pill);
      const nameLabel = element('label', 'field-label', 'AIRPLAY NAME');
      const name = element('input');
      name.type = 'text'; name.id = `name-${index}`; name.maxLength = 50; name.value = room.name; name.autocomplete = 'off'; name.spellcheck = false;
      nameLabel.htmlFor = name.id;
      const error = element('p', 'field-error'); error.id = `error-${index}`; error.hidden = true; name.setAttribute('aria-describedby', error.id);
      const nameHelp = element('p', 'hint', room.saved ? 'Saved AirPlay names stay fixed to preserve the destination identity.' : 'This is the name you will see in AirPlay.');
      const runtimeError = element('p', 'room-error'); runtimeError.hidden = true;
      checkbox.addEventListener('change', () => { room.enabled = checkbox.checked; updateControls(); updateRoomStatus(); });
      name.addEventListener('input', () => { room.name = name.value; updateControls(); });
      card.append(top, nameLabel, name, nameHelp, error, runtimeError);
      cardNodes.set(room.uuid, { card, checkbox, name, error, pill, runtimeError });
      ui.rooms.append(card);
    });
    ui.empty.hidden = entries.length > 0;
    if (!entries.length) {
      ui['empty-title'].textContent = hasScanned ? 'No rooms found yet' : 'Find your Sonos rooms';
      ui['empty-text'].textContent = hasScanned ? 'Check that your speakers are on the selected network, then try Find rooms again.' : 'Choose your network above and select Find rooms. Saved rooms will appear here too.';
    }
    ui.rooms.setAttribute('aria-busy', String(busy));
    updateRoomStatus(); updateControls();
  }
  function renderInterfaces() {
    ui.network.replaceChildren();
    if (!interfaces.length) {
      const option = element('option', '', 'No available LAN interfaces'); option.value = ''; ui.network.append(option);
    } else {
      if (!validNetwork() && currentNetwork.interface) {
        const option = element('option', '', `${currentNetwork.interface} · ${currentNetwork.lan_address} (unavailable)`);
        option.value = 'unavailable'; option.disabled = true; option.selected = true; ui.network.append(option);
      } else if (!currentNetwork.interface) {
        const option = element('option', '', 'Choose a network'); option.value = ''; option.disabled = true; option.selected = true; ui.network.append(option);
      }
      interfaces.forEach((item, index) => {
        const option = element('option', '', `${item.interface} · ${item.address}`); option.value = String(index);
        option.selected = item.interface === currentNetwork.interface && item.address === currentNetwork.lan_address;
        ui.network.append(option);
      });
    }
  }
  function acceptConfig(config) {
    currentNetwork = { interface: config.interface || '', lan_address: config.lan_address || '' };
    for (const room of rooms.values()) room.saved = false;
    for (const endpoint of config.endpoints || []) {
      const previous = rooms.get(endpoint.uuid);
      rooms.set(endpoint.uuid, { ...endpoint, roomName: previous?.roomName || endpoint.name, found: previous?.found || false, saved: true, savedEnabled: Boolean(endpoint.enabled), enabled: Boolean(endpoint.enabled) });
    }
    loaded = true;
    savedSignature = signature();
    renderInterfaces(); renderRooms();
  }
  function updateRoomStatus() {
    const running = new Map((status?.endpoints || []).map(endpoint => [endpoint.uuid, endpoint]));
    for (const [uuid, node] of cardNodes) {
      const room = rooms.get(uuid);
      const live = running.get(uuid);
      let label = 'Not selected', kind = 'neutral';
      let detail = '';
      if (room.enabled) {
        label = room.savedEnabled ? 'Starting' : 'Not applied';
        kind = room.savedEnabled ? 'working' : 'neutral';
        if (live && room.savedEnabled) {
          const labels = { idle: 'Ready', prebuffering: 'Buffering', starting: 'Starting', playing: 'Playing', paused: 'Paused', recovering: 'Recovering', stopping: 'Stopping' };
          label = labels[live.state] || (live.ready ? 'Ready' : 'Starting');
          kind = live.ready ? 'good' : 'working';
          if (!live.ready && live.state === 'idle') label = 'Starting';
          if (live.ready && live.target_available === false) {
            label = 'Speaker unavailable'; kind = 'warning';
            detail = 'AirPlay is ready. Check that the speaker is online and review its group in the Sonos app.';
          }
          if (live.last_error) {
            detail = String(live.last_error);
            if (!(live.ready && live.target_available === false)) { label = 'Needs attention'; kind = 'error'; }
          }
        }
      } else if (live && room.savedEnabled && dirty()) { label = 'Will turn off'; kind = 'warning'; }
      node.pill.textContent = label;
      node.pill.className = `pill ${kind} room-status`;
      node.runtimeError.textContent = detail;
      node.runtimeError.classList.toggle('availability-note', live?.ready === true && live.target_available === false);
      node.runtimeError.hidden = !node.runtimeError.textContent;
    }
  }
  async function refreshStatus() {
    if (polling) return;
    polling = true;
    try {
      const nextStatus = await api('/api/status');
      status = nextStatus;
      setBridgeState(status.ready ? 'Bridge ready' : status.configured ? 'Starting rooms' : 'Choose your rooms', status.ready ? 'good' : 'neutral');
      ui['last-update'].textContent = `Updated ${new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}`;
      updateRoomStatus();
    } catch (error) {
      setBridgeState('Connection interrupted', 'warning');
    } finally { polling = false; updateControls(); }
  }
  async function load() {
    busy = true; notify(''); updateControls();
    try {
      const results = await Promise.allSettled([api('/api/interfaces'), api('/api/config')]);
      const errors = results.filter(result => result.status === 'rejected');
      if (errors.length) throw errors[0].reason;
      interfaces = (results[0].value || []).filter(item => item.interface && item.address);
      rooms = new Map(); hasScanned = false; ui['scan-state'].textContent = 'Not scanned yet';
      acceptConfig(results[1].value || {});
      if (!interfaces.length) notify('No LAN interface is available. Check the bridge network connection before selecting rooms.', 'error');
      await refreshStatus();
    } catch (error) {
      showError(error);
      if (!loaded) {
        ui['empty-title'].textContent = 'Connect to your bridge';
        ui['empty-text'].textContent = 'Check that the bridge is running, then reload this page.';
      }
    } finally { busy = false; ui.rooms.setAttribute('aria-busy', 'false'); updateControls(); }
  }
  function defaultName(value) {
    return String(value || '').normalize('NFKD').replace(/[^\x20-\x7e]/g, '').trim().slice(0, 50) || 'Sonos room';
  }
  ui.network.addEventListener('change', () => {
    const selected = interfaces[Number(ui.network.value)];
    if (!selected) return;
    currentNetwork = { interface: selected.interface, lan_address: selected.address };
    for (const room of rooms.values()) room.found = false;
    hasScanned = false; ui['scan-state'].textContent = 'Network changed';
    renderRooms();
  });
  ui.discover.addEventListener('click', async () => {
    busy = true; ui.discover.textContent = 'Finding…'; ui['scan-state'].textContent = 'Looking for speakers…'; notify(''); updateControls();
    try {
      const discovered = await api('/api/discover', { method: 'POST', body: currentNetwork });
      for (const room of rooms.values()) room.found = false;
      let found = 0;
      for (const entry of discovered || []) {
        if (!entry.uuid || !entry.name) continue;
        const previous = rooms.get(entry.uuid);
        let bootstrap = previous?.bootstrap_ip || '';
        try { bootstrap = new URL(entry.location).hostname; } catch { /* Keep the saved bootstrap hint. */ }
        rooms.set(entry.uuid, { uuid: entry.uuid, roomName: String(entry.name), name: previous?.name || defaultName(entry.name), enabled: previous?.enabled || false, saved: previous?.saved || false, savedEnabled: previous?.savedEnabled || false, bootstrap_ip: bootstrap, found: true });
        found++;
      }
      hasScanned = true;
      ui['scan-state'].textContent = `${found} ${found === 1 ? 'room' : 'rooms'} found`;
      renderRooms();
      if (!found && rooms.size) notify('No rooms replied to this scan. Your saved rooms are still listed; check the selected network and try again.');
    } catch (error) { ui['scan-state'].textContent = 'Scan incomplete'; showError(error); }
    finally { busy = false; ui.discover.textContent = 'Find rooms'; updateControls(); }
  });
  ui.apply.addEventListener('click', async () => {
    if (!validNetwork() || validationErrors().size || !dirty()) return;
    busy = true; ui.apply.textContent = 'Applying…'; notify('Applying changes. Any affected playback will finish stopping first.'); updateControls();
    try {
      const config = await api('/api/config', { method: 'PUT', body: selectedPayload() });
      acceptConfig(config);
      notify('Changes saved. Choose one of your selected destinations in AirPlay when you want to play music.', 'success');
      await refreshStatus();
    } catch (error) { showError(error); }
    finally { busy = false; ui.apply.textContent = 'Apply changes ↗'; updateControls(); }
  });
  window.addEventListener('beforeunload', event => { if (dirty()) { event.preventDefault(); event.returnValue = ''; } });
  document.addEventListener('visibilitychange', () => { if (!document.hidden) refreshStatus(); });
  setInterval(() => { if (!document.hidden) refreshStatus(); }, 3000);
  load();
})();
