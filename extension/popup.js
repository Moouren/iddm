import { variantLabel } from './lib/hls.js';

const $ = (s) => document.querySelector(s);
const send = (msg) => chrome.runtime.sendMessage({ target: 'bg', ...msg });

const esc = (s) =>
  String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);

const QUALITIES = [
  ['best', 'Best available'], ['2160', '2160p (4K)'], ['1440', '1440p'], ['1080', '1080p'],
  ['720', '720p'], ['480', '480p'], ['360', '360p'], ['audio', 'Audio only (MP3)'],
];

let tab = null;
let media = [];
let app = { state: 'unknown' };

function fmtBytes(b) {
  if (!b) return '';
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return `${b.toFixed(i ? 1 : 0)} ${u[i]}`;
}
function fmtDur(s) {
  s = Math.round(s || 0);
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), sec = String(s % 60).padStart(2, '0');
  return h ? `${h}:${String(m).padStart(2, '0')}:${sec}` : `${m}:${sec}`;
}
function nameFromUrl(url) {
  try { return decodeURIComponent(new URL(url).pathname.split('/').pop()) || new URL(url).hostname; } catch { return url; }
}
function isYouTube(url) {
  try { return /(^|\.)(youtube\.com|youtu\.be|youtube-nocookie\.com)$/i.test(new URL(url).hostname); } catch { return false; }
}

let msgTimer;
function message(text, ok) {
  const m = $('#msg');
  m.textContent = text;
  m.className = 'msg ' + (ok ? 'ok' : 'err');
  m.hidden = false;
  clearTimeout(msgTimer);
  msgTimer = setTimeout(() => { m.hidden = true; }, 5000);
}

// ------------------------------------------------------------ app status

function showApp(a) {
  app = a || { state: 'unknown' };
  const el = $('#appStatus');
  el.className = 'status ' + app.state;
  el.querySelector('span').textContent = {
    running: 'Running' + (app.version ? ' · ' + app.version : ''),
    stopped: 'Not running (starts when needed)',
    missing: 'Not installed',
    unknown: 'Checking…',
  }[app.state] || app.state;
  $('#missing').hidden = app.state !== 'missing';
}

async function refreshApp(start) {
  const r = await send({ type: 'app-status', start });
  showApp(r?.app);
}

$('#openApp').onclick = async () => {
  $('#openApp').disabled = true;
  const r = await send({ type: 'show-app' });
  $('#openApp').disabled = false;
  if (r?.error) { message(r.error); refreshApp(false); return; }
  window.close();
};
$('#recheck').onclick = () => refreshApp(true);

// ------------------------------------------------------------ sending downloads

async function add(req, btn) {
  if (btn) btn.disabled = true;
  const r = await send({ type: 'add', ...req });
  if (btn) btn.disabled = false;
  if (r?.error) { message(r.error); refreshApp(false); return false; }
  message('Sent to IDDM', true);
  refreshApp(false);
  return true;
}

$('#addForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const urls = $('#addUrl').value.split(/\s+/).filter((u) => /^https?:\/\//i.test(u));
  if (!urls.length) return message('Enter a link starting with http:// or https://');
  let ok = true;
  for (const url of urls) ok = (await add({ url, referrer: tab?.url })) && ok; // pasted: not from this page
  if (ok) $('#addUrl').value = '';
});

// ------------------------------------------------------------ media on this page

function ytCard() {
  if (!tab || !/^https?:/i.test(tab.url || '')) return '';
  const yt = isYouTube(tab.url);
  const title = yt ? 'YouTube video' : 'Try the page with yt-dlp';
  const sub = yt ? tab.title : 'Works on 1000+ sites: Vimeo, X, TikTok, Instagram, Twitch VODs…';
  const opts = QUALITIES.map(([v, l]) => `<option value="${v}">${l}</option>`).join('');
  return `<div class="card yt"><div class="row">
      <div class="grow"><div class="name">${esc(title)}</div><div class="sub" title="${esc(sub)}">${esc(sub)}</div></div>
      <select id="ytQuality">${opts}</select>
      <button class="primary" data-yt="1">Download</button></div></div>`;
}

function mediaCard(m, i) {
  let title, sub, control = '', disabled = false;
  if (m.kind === 'hls') {
    const info = m.info;
    if (info?.type === 'master') {
      title = 'HLS video stream';
      sub = `${info.variants.length} quality option${info.variants.length === 1 ? '' : 's'}`;
      control = `<select data-i="${i}">${info.variants.map((v) => `<option value="${esc(v.url)}">${esc(variantLabel(v))}</option>`).join('')}</select>`;
    } else if (info?.type === 'media') {
      title = `HLS stream · ${fmtDur(info.duration)}`;
      sub = `${info.segments} parts`;
      if (info.drm) { sub = 'DRM-protected, cannot be downloaded'; disabled = true; }
      else if (info.live) { sub = 'Live stream, cannot be downloaded'; disabled = true; }
    } else {
      title = 'HLS stream';
      sub = info?.error ? `Could not read the playlist (${info.error})` : 'Analyzing…';
    }
  } else {
    title = `${(m.ext || 'video').toUpperCase()}${m.size ? ' · ' + fmtBytes(m.size) : ''}`;
    sub = nameFromUrl(m.url);
  }
  return `<div class="card"><div class="row">
      <div class="grow"><div class="name">${esc(title)}</div><div class="sub" title="${esc(m.url)}">${esc(sub)}</div></div>
      ${control}<button class="primary" data-dl="${i}" ${disabled ? 'disabled' : ''}>Download</button></div></div>`;
}

function renderMedia() {
  const yt = tab && isYouTube(tab.url);
  $('#pageCount').textContent = media.length || '';
  const cards = media.map(mediaCard).join('');
  const empty = media.length || yt ? '' : `<div class="empty">No videos found on this page yet.<br>Play the video you want; IDDM picks up its stream.<br><span class="small">DRM services (Netflix etc.) are not supported.</span></div>`;
  $('#mediaList').innerHTML = yt ? ytCard() + cards : empty + cards + ytCard();
}

$('#mediaList').addEventListener('click', async (e) => {
  const ytBtn = e.target.closest('[data-yt]');
  if (ytBtn) {
    await add({ url: tab.url, kind: 'ytdlp', quality: $('#ytQuality').value, title: tab.title, page: tab.url }, ytBtn);
    return;
  }
  const btn = e.target.closest('[data-dl]');
  if (!btn) return;
  const i = +btn.dataset.dl;
  const m = media[i];
  if (!m) return;
  const variant = document.querySelector(`#mediaList select[data-i="${i}"]`)?.value || '';
  await add({ url: m.url, kind: m.kind, variant, referrer: m.referrer || tab?.url, title: tab?.title, page: tab?.url }, btn);
});

// ------------------------------------------------------------ settings

const DEFAULTS = { captureDownloads: true, overlay: true, minMediaKB: 300 };

async function fillSettings() {
  const { settings } = await chrome.storage.local.get('settings');
  const s = { ...DEFAULTS, ...(settings || {}) };
  const f = $('#settingsForm');
  f.captureDownloads.checked = s.captureDownloads;
  f.overlay.checked = s.overlay;
  f.minMediaKB.value = s.minMediaKB;
}

$('#settingsForm').addEventListener('change', async () => {
  const f = $('#settingsForm');
  const settings = {
    captureDownloads: f.captureDownloads.checked,
    overlay: f.overlay.checked,
    minMediaKB: Math.max(0, +f.minMediaKB.value || 0),
  };
  await chrome.storage.local.set({ settings });
});

// ------------------------------------------------------------ debug info

$('#copyDebug').onclick = async () => {
  const r = await send({ type: 'get-log' });
  const text = [
    `IDDM extension ${r?.version} — ${new Date().toString()}`,
    `Browser: ${navigator.userAgent}`,
    `App: ${JSON.stringify(r?.app)}`,
    `Settings: ${JSON.stringify(r?.settings)}`,
    '',
    '---- extension log ----',
    ...(r?.log || []),
  ].join('\n');
  try {
    await navigator.clipboard.writeText(text);
    message('Debug info copied', true);
  } catch (e) {
    message('Could not copy: ' + e.message);
  }
};

// ------------------------------------------------------------ start

(async () => {
  [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  fillSettings();
  const r = await send({ type: 'get-media', tabId: tab?.id });
  media = (r?.media || []).slice().reverse();
  showApp(r?.app);
  renderMedia();
  refreshApp(false);
})();
