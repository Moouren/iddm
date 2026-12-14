// IDDM companion: the browser side of the IDDM app. It does not download
// anything itself. It catches browser downloads and media on pages and hands
// them to the IDDM app (IDDM.exe), which downloads them with its own engine.
import { parsePlaylist } from './lib/hls.js';

export const APP = 'http://127.0.0.1:47213';
const HOST = 'com.iddm.helper'; // native-messaging name: only used to start the app

const DEFAULT_SETTINGS = {
  captureDownloads: true,
  overlay: true,
  minMediaKB: 300,
};

let settings = { ...DEFAULT_SETTINGS };
let detected = {}; // tabId -> [media entries]

// ---------------------------------------------------------------- debug log
// The last 300 events, kept in extension storage. The popup's "Copy debug info"
// puts them on the clipboard. Links are logged without their query strings.

const LOG_MAX = 300;
let logChain = Promise.resolve();
export function elog(msg) {
  const line = `${new Date().toISOString()} ${msg}`;
  console.log('IDDM:', msg);
  logChain = logChain
    .then(async () => {
      const { debugLog = [] } = await chrome.storage.local.get('debugLog');
      debugLog.push(line);
      await chrome.storage.local.set({ debugLog: debugLog.slice(-LOG_MAX) });
    })
    .catch(() => {});
}

export function safeUrl(u) {
  try {
    const x = new URL(u);
    return x.origin + x.pathname.slice(0, 120) + (x.search ? '?…' : '');
  } catch {
    return String(u).slice(0, 60);
  }
}

const ready = init();

async function init() {
  const s = await chrome.storage.local.get('settings');
  settings = { ...DEFAULT_SETTINGS, ...(s.settings || {}) };
  const sess = await chrome.storage.session.get('detected');
  detected = sess.detected || {};
}

chrome.storage.onChanged.addListener((c, area) => {
  if (area === 'local' && c.settings) settings = { ...DEFAULT_SETTINGS, ...(c.settings.newValue || {}) };
});

// ---------------------------------------------------------------- talking to the app

// app.state: running | stopped (installed, not running) | missing (not installed) | unknown
let app = { state: 'unknown', version: '' };

async function ping() {
  try {
    const r = await fetch(APP + '/api/ping', { signal: AbortSignal.timeout(1500), cache: 'no-store' });
    if (!r.ok) return false;
    const j = await r.json();
    if (j.app !== 'iddm') return false;
    app = { state: 'running', version: j.version };
    return true;
  } catch {
    return false;
  }
}

// launch asks the browser to start IDDM.exe through native messaging; the
// app registered itself for this the first time it ran.
async function launch() {
  try {
    const res = await chrome.runtime.sendNativeMessage(HOST, { type: 'launch' });
    return !!res?.ok;
  } catch (e) {
    elog('starting IDDM failed: ' + e.message);
    if (/not found|not allowed|forbidden/i.test(e.message || '')) app = { state: 'missing', version: '' };
    return false;
  }
}

let starting = null;
export async function ensureApp() {
  if (await ping()) return true;
  starting ||= (async () => {
    const launched = await launch();
    elog('asked the browser to start IDDM: ' + (launched ? 'started' : 'not started'));
    if (launched) {
      for (let i = 0; i < 20; i++) {
        if (await ping()) return true;
        await new Promise((r) => setTimeout(r, 250));
      }
    }
    if (app.state !== 'missing') app = { state: 'stopped', version: '' };
    return false;
  })().finally(() => {
    starting = null;
  });
  return starting;
}

async function appPost(path, body) {
  const r = await fetch(APP + path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body || {}),
    signal: AbortSignal.timeout(10000),
  });
  const j = await r.json().catch(() => ({}));
  if (!r.ok || j.ok === false) throw new Error(j.error || `IDDM answered ${r.status}`);
  return j;
}

function notInstalledError() {
  return new Error(
    app.state === 'missing'
      ? 'The IDDM app is not installed. Download IDDM.exe and run it once.'
      : 'Could not start the IDDM app. Start IDDM from the Start menu and try again.',
  );
}

async function cookieHeader(url) {
  try {
    const list = await chrome.cookies.getAll({ url });
    return list.map((c) => `${c.name}=${c.value}`).join('; ');
  } catch {
    return '';
  }
}

const isYouTube = (url) => /^https?:\/\/([^/]+\.)?(youtube\.com|youtu\.be|youtube-nocookie\.com)\//i.test(url);

// sendToApp hands one download to IDDM, with what the site needs to allow it
// (cookies, referrer, the browser's user agent) and the page it was clicked
// on, so IDDM can reopen that page for a new link if this one expires.
export async function sendToApp({ url, kind, variant, quality, title, referrer, name, page }) {
  if (!/^https?:\/\//i.test(url || '')) throw new Error('Only http(s) links can be downloaded.');
  if (!(await ensureApp())) throw notInstalledError();
  const req = { url, kind: kind || '', variant: variant || '', quality: quality || '', title: title || '', name: name || '' };
  if (/^https?:\/\//i.test(page || '')) req.page = page;
  if (req.kind !== 'ytdlp' && !isYouTube(url)) {
    req.referer = referrer || '';
    req.cookie = await cookieHeader(url);
    req.userAgent = navigator.userAgent;
  }
  try {
    const res = await appPost('/api/add', req);
    elog(`sent to IDDM (${req.kind || 'auto'}): ${safeUrl(url)}${req.cookie ? ' +cookies' : ''}`);
    return res;
  } catch (e) {
    elog(`IDDM refused ${safeUrl(url)}: ${e.message}`);
    throw e;
  }
}

export async function showApp() {
  if (!(await ensureApp())) throw notInstalledError();
  return appPost('/api/show');
}

// ---------------------------------------------------------------- catching browser downloads

// Downloads to leave alone: ones the user let through after IDDM failed.
const passThrough = new Set();

chrome.downloads.onCreated.addListener(async (dl) => {
  await ready;
  if (!settings.captureDownloads || dl.state !== 'in_progress' || dl.byExtensionId === chrome.runtime.id) return;
  const url = dl.finalUrl || dl.url;
  if (!/^https?:/i.test(url) || passThrough.has(url)) return; // blob:/data: links are made by the page itself

  // Hold the browser's copy while IDDM takes over.
  await chrome.downloads.pause(dl.id).catch(() => {});
  try {
    const page = await downloadPage(dl.referrer);
    await sendToApp({ url, referrer: dl.referrer, name: baseName(dl.filename), page });
    await chrome.downloads.cancel(dl.id).catch(() => {});
    await chrome.downloads.erase({ id: dl.id }).catch(() => {});
    elog(`caught browser download: ${safeUrl(url)}`);
  } catch (e) {
    elog(`browser keeps the download (${e.message}): ${safeUrl(url)}`);
    // IDDM is not available: let the browser download it as usual.
    passThrough.add(url);
    setTimeout(() => passThrough.delete(url), 60000);
    await chrome.downloads.resume(dl.id).catch(() => {});
    console.warn('IDDM: browser keeps this download:', e.message);
  }
});

// The page a browser download was clicked on. The browser only tells the
// referrer, which for links to another site is often just "https://site/".
// The active tab has the full address, but is only trusted when it is on the
// same site as the referrer (a download can also start from a background tab).
async function downloadPage(referrer) {
  let tabUrl = '';
  try {
    const [tab] = await chrome.tabs.query({ active: true, lastFocusedWindow: true });
    if (/^https?:/i.test(tab?.url || '')) tabUrl = tab.url;
  } catch {
    /* no tab */
  }
  const origin = (u) => { try { return new URL(u).origin; } catch { return ''; } };
  if (tabUrl && (!referrer || origin(tabUrl) === origin(referrer))) return tabUrl;
  return referrer || '';
}

function baseName(p) {
  return (p || '').split(/[\\/]/).pop();
}

// ---------------------------------------------------------------- media detection on pages

const MEDIA_EXT = /\.(mp4|m4v|webm|mkv|mov|flv|avi|wmv|3gp|mp3|m4a|ogg|oga|opus|wav|flac)$/i;
const SEGMENT_EXT = /\.(ts|m4s|aac|m4f|cmfv|cmfa|vtt|webvtt)$/i;
const SKIP_HOSTS = /(^|\.)googlevideo\.com$/i; // YouTube streams in small chunks; IDDM uses yt-dlp there

function extOf(url) {
  try {
    const m = /\.([a-z0-9]{2,5})$/i.exec(new URL(url).pathname);
    return m ? m[1].toLowerCase() : '';
  } catch {
    return '';
  }
}

let detectedTimer = null;
function saveDetected() {
  if (detectedTimer) return;
  detectedTimer = setTimeout(() => {
    detectedTimer = null;
    chrome.storage.session.set({ detected });
  }, 500);
}

function onMediaHeaders(d) {
  if (d.tabId < 0 || d.statusCode >= 400 || !/^https?:/i.test(d.url)) return;
  let u;
  try {
    u = new URL(d.url);
  } catch {
    return;
  }
  if (SKIP_HOSTS.test(u.hostname) || u.origin === APP) return;
  const h = {};
  for (const x of d.responseHeaders || []) h[x.name.toLowerCase()] = x.value || '';
  const ct = (h['content-type'] || '').split(';')[0].trim().toLowerCase();

  let kind = null;
  if (/mpegurl/.test(ct) || /\.m3u8$/i.test(u.pathname)) kind = 'hls';
  else if (ct === 'video/mp2t' || SEGMENT_EXT.test(u.pathname)) return;
  else if (/^(video|audio)\//.test(ct) || MEDIA_EXT.test(u.pathname)) kind = 'file';
  else return;
  if (kind === 'file' && /^(text\/|application\/(json|javascript|xml))/.test(ct)) return;

  let size = 0;
  const cr = /\/(\d+)\s*$/.exec(h['content-range'] || '');
  if (cr) size = +cr[1];
  else if (h['content-length']) size = +h['content-length'];
  if (kind === 'file' && size && size < settings.minMediaKB * 1024) return;

  for (const p of ['range', 'rn', 'rbuf', 'bytes']) u.searchParams.delete(p);
  const url = u.href;
  const list = (detected[d.tabId] ||= []);
  const existing = list.find((e) => e.url === url);
  if (existing) {
    if (size > (existing.size || 0)) {
      existing.size = size;
      saveDetected();
    }
    return;
  }
  const ext = kind === 'hls' ? 'm3u8' : extOf(url) || (ct.split('/')[1] || 'mp4').replace(/^x-/, '');
  const entry = {
    url,
    kind,
    mime: ct,
    size,
    ext,
    referrer: d.initiator && d.initiator !== 'null' ? d.initiator + '/' : null,
    time: Date.now(),
  };
  list.push(entry);
  if (list.length > 60) list.shift();
  if (kind === 'hls') analyzeHls(d.tabId, entry);
  updateBadge(d.tabId);
  saveDetected();
}

async function analyzeHls(tabId, entry) {
  try {
    const r = await fetch(entry.url, { credentials: 'include', cache: 'no-store' });
    if (!r.ok) throw new Error(`HTTP ${r.status}`);
    const pl = parsePlaylist(await r.text(), entry.url);
    entry.info =
      pl.type === 'master'
        ? {
            type: 'master',
            variants: pl.variants.map((v) => ({ url: v.url, bandwidth: v.bandwidth, resolution: v.resolution, audioUrl: v.audioUrl })),
          }
        : { type: 'media', duration: pl.duration, segments: pl.segments.length, live: !pl.endList, drm: pl.drm };
  } catch (e) {
    entry.info = { type: 'unknown', error: e.message };
  }
  markChildren(tabId);
  updateBadge(tabId);
  saveDetected();
}

// Hide variant/audio playlists that already appear inside a master playlist.
function markChildren(tabId) {
  const list = detected[tabId] || [];
  const children = new Set();
  for (const e of list) {
    if (e.info?.type !== 'master') continue;
    for (const v of e.info.variants) {
      children.add(v.url);
      if (v.audioUrl) children.add(v.audioUrl);
    }
  }
  for (const e of list) e.hidden = children.has(e.url);
}

function visibleMedia(tabId) {
  return (detected[tabId] || []).filter((e) => !e.hidden);
}

function updateBadge(tabId) {
  const n = visibleMedia(tabId).length;
  chrome.action.setBadgeText({ tabId, text: n ? String(n) : '' }).catch(() => {});
}

chrome.webRequest.onHeadersReceived.addListener(
  (d) => {
    ready.then(() => onMediaHeaders(d));
  },
  { urls: ['<all_urls>'], types: ['media', 'xmlhttprequest', 'other', 'object'] },
  ['responseHeaders'],
);

chrome.webNavigation.onCommitted.addListener(async (d) => {
  if (d.frameId !== 0) return;
  await ready;
  if (detected[d.tabId]) {
    delete detected[d.tabId];
    saveDetected();
  }
  updateBadge(d.tabId);
});

chrome.tabs.onRemoved.addListener(async (tabId) => {
  await ready;
  delete detected[tabId];
  saveDetected();
});

// ---------------------------------------------------------------- messages from the popup and pages

async function handle(msg, sender) {
  await ready;
  switch (msg.type) {
    case 'get-media': {
      const tabId = msg.tabId ?? sender.tab?.id;
      if (app.state === 'unknown') await ping();
      return { media: visibleMedia(tabId), app };
    }
    case 'app-status':
      if (!(await ping()) && msg.start) await ensureApp();
      return { app };
    case 'add': {
      // From the video button: the page is the tab the button was clicked in
      // (not an embedded player frame).
      const res = await sendToApp({ ...msg, page: msg.page || sender.tab?.url });
      return { ok: true, ids: res.ids };
    }
    case 'get-log': {
      const { debugLog = [] } = await chrome.storage.local.get('debugLog');
      await ping();
      return { log: debugLog, app, settings, version: chrome.runtime.getManifest().version };
    }
    case 'show-app':
      await showApp();
      return { ok: true };
    default:
      throw new Error('unknown message');
  }
}

chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
  if (msg?.target !== 'bg') return false;
  handle(msg, sender).then(sendResponse, (e) => sendResponse({ error: e.message }));
  return true;
});

// ---------------------------------------------------------------- context menus

chrome.runtime.onInstalled.addListener((d) => {
  elog(`extension ${d.reason} (version ${chrome.runtime.getManifest().version})`);
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({ id: 'iddm-link', title: 'Download with IDDM', contexts: ['link'] });
    chrome.contextMenus.create({ id: 'iddm-media', title: 'Download this media with IDDM', contexts: ['video', 'audio', 'image'] });
    chrome.contextMenus.create({
      id: 'iddm-ytdlp',
      title: 'Download video from this page with IDDM (YouTube and more)',
      contexts: ['page', 'video', 'frame'],
    });
  });
  chrome.action.setBadgeBackgroundColor({ color: '#1a73e8' });
});

function notify(message) {
  chrome.notifications.create({ type: 'basic', iconUrl: 'icons/icon128.png', title: 'IDDM', message });
}

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  try {
    if (info.menuItemId === 'iddm-ytdlp') {
      const url = info.frameUrl || info.pageUrl;
      await sendToApp({ url, kind: 'ytdlp', title: tab?.title, page: tab?.url || info.pageUrl });
      return;
    }
    const url = info.linkUrl || info.srcUrl;
    if (!url || url.startsWith('blob:')) {
      throw new Error('This video is streamed. Use the IDDM button on the video, or the IDDM toolbar icon.');
    }
    const media = info.mediaType === 'video' || info.mediaType === 'audio';
    await sendToApp({ url, referrer: info.frameUrl || info.pageUrl, title: media ? tab?.title : '', page: tab?.url || info.pageUrl });
  } catch (e) {
    elog('right-click menu: ' + e.message);
    notify(e.message);
  }
});

// Handy for debugging from the service worker console.
globalThis.iddm = { get detected() { return detected; }, get app() { return app; }, ensureApp, sendToApp };
