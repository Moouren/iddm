'use strict';
// IDDM main window. State arrives over /api/events (Server-Sent Events);
// every action is a JSON POST to /api/*.

const $ = (id) => document.getElementById(id);

// Errors in this window go to IDDM's log, so they can be found later.
function reportError(msg) {
  try {
    fetch('/api/client-log', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ message: String(msg).slice(0, 2000) }) });
  } catch { /* the app is gone */ }
}
window.addEventListener('error', (e) => reportError(`${e.message} at ${e.filename}:${e.lineno}:${e.colno}${e.error?.stack ? '\n' + e.error.stack : ''}`));
window.addEventListener('unhandledrejection', (e) => reportError('unhandled: ' + (e.reason?.stack || e.reason)));

const QUALITIES = [
  ['best', 'Best available'], ['2160', '4K (2160p)'], ['1440', '1440p'], ['1080', '1080p'],
  ['720', '720p'], ['480', '480p'], ['360', '360p'], ['audio', 'Audio only (MP3)'],
];
const TYPES = {
  video: 'mp4 mkv webm avi mov wmv flv m4v ts 3gp mpg mpeg m2ts',
  music: 'mp3 m4a aac wav flac ogg opus wma',
  compressed: 'zip rar 7z tar gz tgz bz2 xz iso cab zst',
  documents: 'pdf doc docx xls xlsx ppt pptx txt rtf odt ods csv epub md',
  programs: 'exe msi msix appx apk dmg pkg deb rpm appimage bat',
};
const EXT_TYPE = {};
for (const [type, list] of Object.entries(TYPES)) for (const ext of list.split(' ')) EXT_TYPE[ext] = type;

let state = { items: [], settings: {}, tools: {}, version: '' };
let cat = 'all';
let query = '';
const selected = new Set();
let anchor = null;
const rows = new Map(); // id -> { tr, cells, cache }
const lastStatus = new Map();
let firstState = true;

// ---------- helpers ----------

function ytLink(u) { return /(^|\.)(youtube\.com|youtu\.be|youtube-nocookie\.com)\//i.test(u.replace(/^https?:\/\//, '')); }

function fmtBytes(n) {
  if (!(n >= 0)) return '';
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i === 0 ? n : n.toFixed(n < 10 ? 2 : n < 100 ? 1 : 0)) + ' ' + u[i];
}
function fmtTime(s) {
  if (!isFinite(s) || s < 0) return '';
  s = Math.round(s);
  if (s < 60) return s + ' sec';
  if (s < 3600) return Math.floor(s / 60) + ' min ' + (s % 60) + ' sec';
  if (s < 86400) return Math.floor(s / 3600) + ' h ' + Math.floor((s % 3600) / 60) + ' min';
  return Math.floor(s / 86400) + ' days';
}
function fmtAdded(iso) {
  const d = new Date(iso);
  if (isNaN(d)) return '';
  const now = new Date();
  if (d.toDateString() === now.toDateString()) return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  return d.toLocaleDateString([], { day: 'numeric', month: 'short', year: d.getFullYear() === now.getFullYear() ? undefined : 'numeric' });
}
function displayName(it) {
  if (it.name) return it.name;
  if (it.title) return it.title;
  try {
    const p = new URL(it.url).pathname.split('/').filter(Boolean).pop();
    return decodeURIComponent(p || new URL(it.url).hostname);
  } catch { return it.url; }
}
function typeOf(it) {
  if (it.kind === 'ytdlp') return it.quality === 'audio' ? 'music' : 'video';
  if (it.kind === 'hls') return 'video';
  const m = /\.([a-z0-9]{1,8})$/i.exec(it.name || '');
  return (m && EXT_TYPE[m[1].toLowerCase()]) || 'other';
}
function progress(it) {
  if (it.status === 'completed') return 1;
  if (it.kind === 'hls' && it.parts > 0) return it.partsDone / it.parts;
  if (it.size > 0) return Math.min(1, it.done / it.size);
  return null;
}
function statusText(it) {
  const p = progress(it);
  const pct = p == null ? '' : (p * 100).toFixed(p < 0.1 ? 1 : 0) + '%';
  switch (it.status) {
    case 'completed': return 'Complete';
    case 'failed':
      if (it.awaitingLink) return 'Waiting for a new link: click the download on its page again';
      return 'Error: ' + (it.error || 'failed');
    case 'paused':
      if (it.awaitingLink) return 'Waiting for a new link: click the download on its page again';
      return pct ? 'Paused · ' + pct : 'Paused';
    case 'queued': return 'Waiting in queue';
    default:
      if (it.waiting) return (pct ? pct + ' · ' : '') + it.phase;
      if (it.phase) return pct && it.phase.startsWith('part') ? it.phase + ' · ' + pct : it.phase;
      return pct || (it.done > 0 ? fmtBytes(it.done) : 'Connecting…');
  }
}
function byId(id) { return state.items.find((it) => it.id === id); }
function selItems() { return [...selected].map(byId).filter(Boolean); }

let toastTimer;
function toast(msg) {
  const t = $('toast');
  t.textContent = msg;
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { t.hidden = true; }, 3500);
}

async function api(path, body) {
  const r = await fetch('/api/' + path, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body || {}),
  });
  const j = await r.json().catch(() => ({}));
  if (!r.ok || j.ok === false) throw new Error(j.error || r.statusText || 'request failed');
  return j;
}
async function act(action, items) {
  for (const it of items) {
    try { await api('action', { id: it.id, action }); } catch (e) { toast(e.message); }
  }
}

// ---------- rendering ----------

function matches(it) {
  if (query) {
    const q = query.toLowerCase();
    if (!displayName(it).toLowerCase().includes(q) && !it.url.toLowerCase().includes(q)) return false;
  }
  switch (cat) {
    case 'all': return true;
    case 'unfinished': return it.status !== 'completed';
    case 'finished': return it.status === 'completed';
    default: return typeOf(it) === cat;
  }
}

function makeRow(id) {
  const tr = document.createElement('tr');
  tr.dataset.id = id;
  const td = (cls) => { const c = document.createElement('td'); c.className = cls; tr.appendChild(c); return c; };
  const name = td('c-name');
  name.innerHTML = '<div class="name"><span class="ico"></span><span></span></div>';
  td('c-size');
  const status = td('c-status');
  status.innerHTML = '<div class="status"><i></i><span></span></div>';
  td('c-left'); td('c-speed'); td('c-added');
  const c = tr.children;
  return {
    tr, cache: {},
    cells: {
      ico: c[0].querySelector('.ico'), name: c[0].querySelector('.name span:last-child'), size: c[1],
      bar: c[2].querySelector('i'), status: c[2].querySelector('.status span'), left: c[3], speed: c[4], added: c[5],
    },
  };
}

function setCell(r, key, val, prop = 'textContent') {
  if (r.cache[key] === val) return;
  r.cache[key] = val;
  if (prop === 'width') r.cells[key].style.width = val;
  else r.cells[key][prop] = val;
}

function updateRow(r, it) {
  const type = typeOf(it);
  const name = displayName(it);
  const p = progress(it);
  const active = it.status === 'downloading';
  const ext = (/\.([a-z0-9]{1,4})$/i.exec(it.name || '') || [, type === 'video' ? 'vid' : ''])[1];
  if (r.cache.type !== type) { r.cache.type = type; r.cells.ico.className = 'ico ' + type; }
  setCell(r, 'ico', ext.toUpperCase().slice(0, 3));
  setCell(r, 'name', name);
  if (r.cache.title !== name + it.url) { r.cache.title = name + it.url; r.tr.title = name + '\n' + it.url; }
  setCell(r, 'size', it.size > 0 ? fmtBytes(it.size) : it.status === 'completed' ? fmtBytes(it.done) : '');
  setCell(r, 'bar', ((p ?? 0) * 100).toFixed(1) + '%', 'width');
  setCell(r, 'status', statusText(it));
  const left = active && it.speed > 0 && it.size > 0 ? fmtTime((it.size - it.done) / it.speed) : '';
  setCell(r, 'left', left);
  setCell(r, 'speed', active && it.speed > 0 ? fmtBytes(it.speed) + '/s' : '');
  setCell(r, 'added', fmtAdded(it.added));
  const cls = 'st-' + it.status + (it.waiting ? ' waiting' : '') + (selected.has(it.id) ? ' sel' : '');
  if (r.cache.cls !== cls) { r.cache.cls = cls; r.tr.className = cls; }
}

function render() {
  const items = state.items;
  // counts per category
  const counts = { all: items.length, unfinished: 0, finished: 0, video: 0, music: 0, compressed: 0, documents: 0, programs: 0, other: 0 };
  for (const it of items) {
    counts[it.status === 'completed' ? 'finished' : 'unfinished']++;
    counts[typeOf(it)]++;
  }
  for (const b of document.querySelectorAll('[data-count]')) {
    const n = counts[b.dataset.count];
    b.textContent = n ? n : '';
  }

  const list = items.filter(matches);
  const visibleIds = new Set(list.map((it) => it.id));
  for (const id of selected) if (!visibleIds.has(id)) selected.delete(id);

  const tbody = $('rows');
  list.forEach((it, i) => {
    let r = rows.get(it.id);
    if (!r) { r = makeRow(it.id); rows.set(it.id, r); }
    updateRow(r, it);
    if (tbody.children[i] !== r.tr) tbody.insertBefore(r.tr, tbody.children[i] || null);
  });
  for (const [id, r] of rows) {
    if (!visibleIds.has(id)) { r.tr.remove(); rows.delete(id); }
  }
  $('empty').hidden = list.length > 0;

  // finished notifications
  for (const it of items) {
    const before = lastStatus.get(it.id);
    if (!firstState && before && before !== 'completed' && it.status === 'completed') toast('Download complete: ' + displayName(it));
    if (!firstState && before && before !== 'failed' && it.status === 'failed') toast('Download failed: ' + displayName(it));
    lastStatus.set(it.id, it.status);
  }
  firstState = false;

  updateToolbar();
  renderDetails();
  renderStatus();
  $('crashBar').hidden = !state.lastCrash;
}

function updateToolbar() {
  const sel = selItems();
  const any = (fn) => state.items.some(fn);
  $('tbResume').disabled = !sel.some(canResume);
  $('tbResume').title = sel.some((it) => it.waiting) ? 'Reconnect now' : 'Resume selected';
  $('tbPause').disabled = !sel.some((it) => it.status === 'downloading' || it.status === 'queued');
  $('tbDelete').disabled = sel.length === 0;
  $('tbOpen').disabled = !(sel.length === 1 && sel[0].status === 'completed');
  $('tbFolder').disabled = sel.length !== 1;
  $('tbClear').disabled = !any((it) => it.status === 'completed');
  $('tbStartAll').disabled = !any((it) => it.status === 'paused');
  $('tbStopAll').disabled = !any((it) => it.status === 'downloading' || it.status === 'queued');
}

function renderDetails() {
  const sel = selItems();
  const box = $('details');
  if (sel.length !== 1) { box.hidden = true; return; }
  const it = sel[0];
  box.hidden = false;
  $('dName').textContent = displayName(it);
  $('dStatus').textContent = statusText(it);
  const url = $('dUrl');
  url.textContent = it.url;
  url.title = 'Click to copy';
  for (const el of document.querySelectorAll('.dPageRow')) el.hidden = !it.page;
  $('dPage').textContent = it.page || '';
  $('dPath').textContent = it.path || (it.dir ? it.dir + (it.name ? (it.dir.includes('\\') ? '\\' : '/') + it.name : '') : '');
  const size = it.size > 0 ? fmtBytes(it.size) : 'unknown size';
  let done = fmtBytes(it.done) + ' of ' + size;
  if (it.kind === 'hls' && it.parts) done += ` (${it.partsDone} of ${it.parts} pieces)`;
  $('dDone').textContent = done;
  const how = { file: 'direct download', hls: 'stream (HLS)', ytdlp: 'YouTube (yt-dlp)' }[it.kind] || it.kind;
  $('dConns').textContent = (it.status === 'downloading' ? it.conns + ' active · ' : '') + how;
  $('dResume').textContent = it.kind === 'file'
    ? (it.resumable
      ? 'Yes — continues after pause, lost connection, restart or crash'
      : (it.size >= 0 ? 'No — this server does not support it; after a pause or lost connection the file starts again' : 'Unknown yet'))
    : 'Yes — continues after pause, lost connection, restart or crash';
  drawBar(it);
}

function drawBar(it) {
  const cv = $('dBar');
  const dpr = window.devicePixelRatio || 1;
  const w = Math.max(1, Math.round(cv.clientWidth * dpr));
  const h = Math.round(14 * dpr);
  if (cv.width !== w) cv.width = w;
  if (cv.height !== h) cv.height = h;
  const ctx = cv.getContext('2d');
  const css = getComputedStyle(document.documentElement);
  ctx.clearRect(0, 0, w, h);
  const color = it.status === 'completed' ? css.getPropertyValue('--ok') : it.status === 'downloading' ? css.getPropertyValue('--bar') : '#9aa5b1';
  ctx.fillStyle = color.trim();
  if (it.status !== 'completed' && it.kind === 'file' && it.segments?.length && it.size > 0) {
    for (const s of it.segments) {
      const x0 = (s.start / it.size) * w;
      const x1 = (s.pos / it.size) * w;
      ctx.fillRect(x0, 0, Math.max(0, x1 - x0), h);
    }
    ctx.fillStyle = css.getPropertyValue('--panel').trim();
    for (const s of it.segments) if (s.start > 0) ctx.fillRect((s.start / it.size) * w, 0, Math.max(1, dpr), h);
  } else {
    ctx.fillRect(0, 0, (progress(it) ?? 0) * w, h);
  }
}

function renderStatus() {
  const items = state.items;
  const active = items.filter((it) => it.status === 'downloading');
  const queued = items.filter((it) => it.status === 'queued').length;
  const speed = active.reduce((a, it) => a + (it.speed || 0), 0);
  const parts = [items.length + (items.length === 1 ? ' download' : ' downloads')];
  if (active.length) parts.push(active.length + ' active');
  if (queued) parts.push(queued + ' waiting');
  $('sbSummary').textContent = parts.join(' · ');
  $('sbSpeed').textContent = speed > 0 ? '↓ ' + fmtBytes(speed) + '/s' : '';
  const lim = state.settings.speedLimitKB;
  if (lim > 0) $('sbSpeed').textContent += ' (limit ' + lim + ' KB/s)';
  const t = state.tools || {};
  $('sbTools').textContent = t.installing ? 'Installing YouTube support: ' + (t.message || '…') : '';

  // overall progress in the window title, like a taskbar hint
  let total = 0, done = 0;
  for (const it of active) if (it.size > 0) { total += it.size; done += it.done; }
  document.title = active.length && total ? Math.floor((done / total) * 100) + '% · IDDM' : 'IDDM Download Manager';
}

function setConn(on) {
  $('sbConn').classList.toggle('on', on);
  $('sbConn').title = on ? 'Connected to IDDM' : 'IDDM is not running';
}

// ---------- live updates ----------

function connect() {
  const es = new EventSource('/api/events');
  es.addEventListener('state', (e) => {
    state = JSON.parse(e.data);
    setConn(true);
    render();
    if (!$('setDlg').open) fillTools();
  });
  es.addEventListener('focus', () => { window.focus(); toast('IDDM is already running'); });
  es.onerror = () => setConn(false); // EventSource reconnects by itself
}

// ---------- selection & mouse ----------

function rowId(el) { return el.closest('tr')?.dataset.id; }
function visibleOrder() { return [...$('rows').children].map((tr) => tr.dataset.id); }

function selectClick(id, e) {
  if (e.shiftKey && anchor) {
    const order = visibleOrder();
    const [a, b] = [order.indexOf(anchor), order.indexOf(id)].sort((x, y) => x - y);
    if (!(e.ctrlKey || e.metaKey)) selected.clear();
    if (a >= 0) for (let i = a; i <= b; i++) selected.add(order[i]);
  } else if (e.ctrlKey || e.metaKey) {
    selected.has(id) ? selected.delete(id) : selected.add(id);
    anchor = id;
  } else {
    selected.clear();
    selected.add(id);
    anchor = id;
  }
  render();
}

$('rows').addEventListener('mousedown', (e) => {
  const id = rowId(e.target);
  if (!id) return;
  if (e.button === 2 && selected.has(id)) return; // keep multi-selection for the context menu
  selectClick(id, e);
});
$('rows').addEventListener('dblclick', (e) => {
  const it = byId(rowId(e.target));
  if (!it) return;
  if (it.status === 'completed') act('open', [it]);
  else if (it.status === 'paused' || it.status === 'failed') act('resume', [it]);
});
$('tablewrap').addEventListener('mousedown', (e) => {
  if (!e.target.closest('tr') && !e.target.closest('thead')) { selected.clear(); render(); }
});

const ctx = $('ctx');
$('tablewrap').addEventListener('contextmenu', (e) => {
  e.preventDefault();
  const sel = selItems();
  if (!sel.length) return;
  const one = sel.length === 1 ? sel[0] : null;
  const enable = {
    open: one?.status === 'completed',
    folder: !!one,
    resume: sel.some(canResume),
    refresh: !!one && one.status !== 'completed' && one.kind !== 'ytdlp',
    openpage: !!one?.page,
    pause: sel.some((it) => it.status === 'downloading' || it.status === 'queued'),
    restart: sel.some((it) => it.status !== 'completed'),
    up: !!one, down: !!one, copy: true, delete: true,
  };
  for (const li of ctx.querySelectorAll('li[data-act]')) li.classList.toggle('off', !enable[li.dataset.act]);
  ctx.hidden = false;
  const { innerWidth: W, innerHeight: H } = window;
  ctx.style.left = Math.min(e.clientX, W - ctx.offsetWidth - 4) + 'px';
  ctx.style.top = Math.min(e.clientY, H - ctx.offsetHeight - 4) + 'px';
});
document.addEventListener('mousedown', (e) => { if (!ctx.contains(e.target)) ctx.hidden = true; });
window.addEventListener('blur', () => { ctx.hidden = true; });
ctx.addEventListener('click', (e) => {
  const li = e.target.closest('li[data-act]');
  if (!li || li.classList.contains('off')) return;
  ctx.hidden = true;
  run(li.dataset.act);
});

async function run(action) {
  const sel = selItems();
  switch (action) {
    case 'copy':
      try { await navigator.clipboard.writeText(sel.map((it) => it.url).join('\n')); toast('Address copied'); } catch { toast('Could not copy'); }
      return;
    case 'delete': return deleteSelected();
    case 'restart':
      if (!confirm('Restart the selected download(s) from the beginning? Downloaded parts are thrown away.')) return;
      return act('restart', sel.filter((it) => it.status !== 'completed'));
    case 'resume': return act('resume', sel.filter(canResume));
    case 'refresh': return refreshAddress(sel[0]);
    case 'pause': return act('pause', sel.filter((it) => it.status === 'downloading' || it.status === 'queued'));
    default: return act(action, sel.slice(0, 1));
  }
}

function canResume(it) {
  return it.status === 'paused' || it.status === 'failed' || it.waiting;
}

// The link expired: give the download a new one and continue where it stopped,
// either from the page it came from (click the download there again) or by
// pasting a new address.
let refItem = null;
function refreshAddress(it) {
  if (!it) return;
  refItem = it;
  $('refFor').textContent = displayName(it);
  $('refPageBox').hidden = !it.page;
  $('refPage').textContent = it.page || '';
  $('refUrl').value = '';
  $('refErr').hidden = true;
  $('refDlg').showModal();
  if (!it.page) $('refUrl').focus();
}

$('refClose').onclick = () => $('refDlg').close();

$('refOpen').onclick = async () => {
  try {
    await api('action', { id: refItem.id, action: 'getlink' });
    $('refDlg').close();
    toast('Click the download on the page again; IDDM continues this download with the new link');
  } catch (e) {
    $('refErr').textContent = e.message;
    $('refErr').hidden = false;
  }
};

$('refForm').addEventListener('submit', async (e) => {
  if (e.submitter?.value !== 'ok') return;
  e.preventDefault();
  const url = $('refUrl').value.trim();
  if (!/^https?:\/\/\S+$/i.test(url)) {
    $('refErr').textContent = 'Paste a link starting with http:// or https://';
    $('refErr').hidden = false;
    return;
  }
  $('refOk').disabled = true;
  $('refErr').textContent = 'Checking the new link…';
  $('refErr').hidden = false;
  try {
    await api('action', { id: refItem.id, action: 'refresh', url });
    $('refDlg').close();
    toast('New address set; continuing the download');
  } catch (err) {
    $('refErr').textContent = err.message;
  } finally {
    $('refOk').disabled = false;
  }
});

async function deleteSelected() {
  const sel = selItems();
  if (!sel.length) return;
  const unfinished = sel.filter((it) => it.status !== 'completed').length;
  let msg = sel.length === 1 ? `Remove "${displayName(sel[0])}" from the list?` : `Remove ${sel.length} downloads from the list?`;
  if (unfinished) msg += '\n\nUnfinished downloads are stopped and their partial data is deleted.';
  if (sel.length > unfinished) msg += '\nFinished files stay on your disk.';
  if (!confirm(msg)) return;
  await act('delete', sel);
  selected.clear();
}

// ---------- toolbar ----------

$('tbAdd').onclick = () => openAdd('');
$('tbResume').onclick = () => run('resume');
$('tbPause').onclick = () => run('pause');
$('tbDelete').onclick = deleteSelected;
$('tbOpen').onclick = () => run('open');
$('tbFolder').onclick = () => run('folder');
$('tbClear').onclick = () => api('bulk', { action: 'clearCompleted' }).catch((e) => toast(e.message));
$('tbStartAll').onclick = () => api('bulk', { action: 'resumeAll' }).catch((e) => toast(e.message));
$('tbStopAll').onclick = () => api('bulk', { action: 'pauseAll' }).catch((e) => toast(e.message));
$('tbSettings').onclick = openSettings;
$('tbExit').onclick = async () => {
  const active = state.items.some((it) => it.status === 'downloading');
  if (!confirm(active
    ? (state.settings.resumeOnStart !== false
      ? 'Quit IDDM? Running downloads stop now and continue automatically next time IDDM starts.'
      : 'Quit IDDM? Running downloads stop now; resume them next time.')
    : 'Quit IDDM? Downloads from the browser will not be caught until it runs again.')) return;
  try { await api('exit'); } catch { /* already gone */ }
  setTimeout(() => window.close(), 300);
};

for (const b of document.querySelectorAll('.cat')) {
  b.onclick = () => {
    cat = b.dataset.cat;
    document.querySelectorAll('.cat').forEach((x) => x.classList.toggle('active', x === b));
    render();
  };
}
$('search').addEventListener('input', (e) => { query = e.target.value.trim(); render(); });

$('dPage').addEventListener('click', (e) => {
  e.preventDefault();
  const it = selItems()[0];
  if (it) act('openpage', [it]);
});

$('dUrl').addEventListener('click', async (e) => {
  e.preventDefault();
  try { await navigator.clipboard.writeText(e.target.textContent); toast('Address copied'); } catch { /* ignore */ }
});

// ---------- keyboard & paste ----------

function typing(e) { return e.target.closest('input, textarea, select, dialog'); }
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape') ctx.hidden = true;
  if (typing(e)) return;
  const mod = e.ctrlKey || e.metaKey;
  if (e.key === 'Delete') { e.preventDefault(); deleteSelected(); }
  else if (e.key === 'Enter') { const s = selItems(); if (s.length === 1 && s[0].status === 'completed') act('open', s); }
  else if (mod && e.key.toLowerCase() === 'a') { e.preventDefault(); visibleOrder().forEach((id) => selected.add(id)); render(); }
  else if (mod && e.key.toLowerCase() === 'n') { e.preventDefault(); openAdd(''); }
  else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    const order = visibleOrder();
    if (!order.length) return;
    let i = order.indexOf(anchor);
    i = i < 0 ? 0 : Math.max(0, Math.min(order.length - 1, i + (e.key === 'ArrowDown' ? 1 : -1)));
    selectClick(order[i], { shiftKey: e.shiftKey });
    rows.get(order[i])?.tr.scrollIntoView({ block: 'nearest' });
  }
});
document.addEventListener('paste', (e) => {
  if (typing(e)) return;
  const text = e.clipboardData.getData('text');
  if (/https?:\/\//i.test(text)) { e.preventDefault(); openAdd(text); }
});

// ---------- add dialog ----------

function fillQualities(sel, value) {
  if (!sel.options.length) for (const [v, label] of QUALITIES) sel.add(new Option(label, v));
  sel.value = value || 'best';
}
function addUrls() {
  return $('addUrls').value.split(/\s+/).map((s) => s.trim()).filter((s) => /^https?:\/\//i.test(s));
}
function updateAddForm() {
  $('addQualityRow').hidden = !addUrls().some(ytLink);
  const n = addUrls().length;
  $('addOk').textContent = n > 1 ? `Start ${n} downloads` : 'Start download';
}
async function openAdd(text) {
  const dlg = $('addDlg');
  if (dlg.open) { if (text) { $('addUrls').value += '\n' + text; updateAddForm(); } return; }
  $('addUrls').value = text;
  $('addDir').value = state.settings.dir || '';
  $('addPaused').checked = false;
  $('addErr').hidden = true;
  fillQualities($('addQuality'), state.settings.ytdlpQuality);
  updateAddForm();
  dlg.showModal();
  if (!text) {
    // offer a copied link, like IDM does (only if clipboard access is already allowed)
    try {
      const perm = await navigator.permissions.query({ name: 'clipboard-read' });
      if (perm.state === 'granted') {
        const clip = (await navigator.clipboard.readText()).trim();
        if (/^https?:\/\/\S+$/i.test(clip) && !$('addUrls').value) { $('addUrls').value = clip; updateAddForm(); $('addUrls').select(); }
      }
    } catch { /* not allowed: user pastes */ }
  }
  $('addUrls').focus();
}
$('addUrls').addEventListener('input', updateAddForm);
$('addForm').addEventListener('submit', async (e) => {
  if (e.submitter?.value !== 'ok') return; // Cancel closes
  e.preventDefault();
  const urls = addUrls();
  const err = $('addErr');
  if (!urls.length) { err.textContent = 'Enter a link starting with http:// or https://'; err.hidden = false; return; }
  const req = { urls, dir: $('addDir').value.trim(), paused: $('addPaused').checked };
  if (urls.some(ytLink)) req.quality = $('addQuality').value;
  $('addOk').disabled = true;
  try {
    const res = await api('add', req);
    $('addDlg').close();
    selected.clear();
    (res.ids || []).forEach((id) => selected.add(id));
    if (cat === 'finished') { cat = 'all'; document.querySelectorAll('.cat').forEach((x) => x.classList.toggle('active', x.dataset.cat === 'all')); }
    render();
  } catch (ex) {
    err.textContent = ex.message;
    err.hidden = false;
  } finally {
    $('addOk').disabled = false;
  }
});

async function browse(input) {
  try {
    const res = await api('pick-folder', { start: input.value });
    if (res.dir) input.value = res.dir;
  } catch (e) { toast('Type the folder path instead (' + e.message + ')'); }
}
$('addBrowse').onclick = () => browse($('addDir'));
$('sBrowse').onclick = () => browse($('sDir'));

// ---------- settings dialog ----------

function fillTools() {
  const t = state.tools || {};
  $('sTools').textContent = t.installing
    ? 'Installing: ' + (t.message || '…')
    : t.ytdlp
      ? 'Installed — yt-dlp ' + t.ytdlp + '. It updates itself every few days.'
      : (t.message ? 'Last install failed: ' + t.message + '. ' : '') + 'Not installed yet. It installs automatically (about 150 MB) the first time you download from YouTube.';
  $('sUpdate').disabled = !t.ytdlp || t.installing;
  $('sVersion').textContent = 'IDDM ' + (state.version || '');
}
function openSettings() {
  const s = state.settings;
  $('sDir').value = s.dir || '';
  $('sMax').value = s.maxConcurrent || 3;
  $('sConns').value = s.connections || 8;
  $('sLimit').value = s.speedLimitKB || 0;
  fillQualities($('sQuality'), s.ytdlpQuality);
  $('sOpenOnAdd').checked = !!s.openOnAdd;
  $('sAutostart').checked = !!s.startWithWindows;
  $('sResumeOnStart').checked = s.resumeOnStart !== false;
  $('sUpdateOut').hidden = true;
  $('setErr').hidden = true;
  fillTools();
  $('setDlg').showModal();
}
$('setForm').addEventListener('submit', async (e) => {
  if (e.submitter?.value !== 'ok') return;
  e.preventDefault();
  const s = {
    dir: $('sDir').value.trim(),
    maxConcurrent: +$('sMax').value || 3,
    connections: +$('sConns').value || 8,
    speedLimitKB: Math.max(0, +$('sLimit').value || 0),
    ytdlpQuality: $('sQuality').value,
    openOnAdd: $('sOpenOnAdd').checked,
    startWithWindows: $('sAutostart').checked,
    resumeOnStart: $('sResumeOnStart').checked,
  };
  try {
    await api('settings', s);
    $('setDlg').close();
    toast('Settings saved');
  } catch (ex) {
    $('setErr').textContent = ex.message;
    $('setErr').hidden = false;
  }
});
$('sUpdate').onclick = async () => {
  const out = $('sUpdateOut');
  $('sUpdate').disabled = true;
  out.hidden = false;
  out.textContent = 'Updating… (waits for running YouTube downloads)';
  try {
    const res = await api('update-ytdlp');
    out.textContent = res.output || 'Done.';
  } catch (e) {
    out.textContent = 'Update failed: ' + e.message;
  }
  fillTools();
};

// ---------- troubleshooting ----------

async function report() {
  const r = await fetch('/api/diagnostics');
  if (!r.ok) throw new Error('could not make the report');
  return r.text();
}
async function saveReport() {
  try {
    const text = await report();
    const a = document.createElement('a');
    a.href = URL.createObjectURL(new Blob([text], { type: 'text/plain' }));
    a.download = 'IDDM-report-' + new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-') + '.txt';
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 10000);
    toast('Report saved to your Downloads folder');
  } catch (e) { toast(e.message); }
}
async function copyReport() {
  try {
    await navigator.clipboard.writeText(await report());
    toast('Report copied — paste it where you report the problem');
  } catch (e) { toast('Could not copy: ' + e.message); }
}
const openLogs = () => api('open-logs').catch((e) => toast('Could not open the folder: ' + e.message));
$('tOpenLogs').onclick = openLogs;
$('tSaveReport').onclick = saveReport;
$('tCopyReport').onclick = copyReport;
$('crashLogs').onclick = openLogs;
$('crashReport').onclick = saveReport;
$('crashDismiss').onclick = () => api('crash-seen').catch(() => {});

window.addEventListener('resize', () => renderDetails());
connect();
