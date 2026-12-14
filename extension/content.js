// Floating "Download video" button shown over video players (IDM-style).
(() => {
  if (window.__iddmOverlay) return;
  window.__iddmOverlay = true;

  let enabled = true;
  // Closed with the × on the button: hidden on this page until it is reloaded
  // (on purpose not saved anywhere).
  let dismissed = false;
  chrome.storage.local.get('settings').then((s) => {
    enabled = s.settings?.overlay !== false;
  });
  chrome.storage.onChanged.addListener((c, area) => {
    if (area === 'local' && c.settings) {
      enabled = c.settings.newValue?.overlay !== false;
      if (!enabled) hide(true);
    }
  });

  const host = document.createElement('iddm-overlay');
  host.style.cssText =
    'all:initial;position:fixed;z-index:2147483647;top:0;left:0;display:none;';
  const root = host.attachShadow({ mode: 'closed' });
  root.innerHTML = `
    <style>
      * { box-sizing: border-box; font: 13px/1.3 system-ui, -apple-system, "Segoe UI", sans-serif; }
      .btn { display: flex; align-items: center; gap: 6px; padding: 6px 10px; border: 0; border-radius: 8px;
        background: #2563eb; color: #fff; cursor: pointer; box-shadow: 0 2px 10px rgba(0,0,0,.35); font-weight: 600; }
      .btn:hover { background: #1d4ed8; }
      .bar { display: flex; align-items: stretch; border-radius: 8px; box-shadow: 0 2px 10px rgba(0,0,0,.35); }
      .bar .btn { box-shadow: none; border-radius: 8px 0 0 8px; }
      .close { display: flex; align-items: center; justify-content: center; width: 24px; padding: 0; border: 0;
        border-left: 1px solid rgba(255,255,255,.25); border-radius: 0 8px 8px 0; background: #2563eb;
        color: rgba(255,255,255,.85); cursor: pointer; }
      .close:hover { background: #1e40af; color: #fff; }
      .menu { position: absolute; right: 0; top: calc(100% + 6px); min-width: 260px; max-width: 380px; max-height: 320px;
        overflow: auto; background: #111827; color: #e5e7eb; border-radius: 10px; padding: 6px;
        box-shadow: 0 8px 28px rgba(0,0,0,.45); }
      .menu[hidden] { display: none; }
      .opt { display: block; width: 100%; text-align: left; border: 0; background: transparent; color: inherit;
        padding: 8px 10px; border-radius: 6px; cursor: pointer; }
      .opt:hover { background: #1f2937; }
      .opt small { display: block; color: #9ca3af; font-size: 11px; margin-top: 2px; word-break: break-all; }
      .msg { padding: 8px 10px; color: #d1d5db; }
      .ok { color: #86efac; }
      .err { color: #fca5a5; }
    </style>
    <div class="bar">
      <button class="btn" title="Download with IDDM">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"
          stroke-linecap="round" stroke-linejoin="round"><path d="M12 3v13M6 11l6 6 6-6M4 21h16"/></svg>
        Download video
      </button>
      <button class="close" title="Hide on this page (comes back when you reload the page)" aria-label="Hide">
        <svg width="10" height="10" viewBox="0 0 10 10" stroke="currentColor" stroke-width="1.8"
          stroke-linecap="round"><path d="M1.5 1.5l7 7M8.5 1.5l-7 7"/></svg>
      </button>
    </div>
    <div class="menu" hidden></div>`;
  const btn = root.querySelector('.btn');
  const menu = root.querySelector('.menu');
  root.querySelector('.close').addEventListener('click', (e) => {
    e.preventDefault();
    e.stopPropagation();
    dismissed = true;
    overUi = false;
    hide(true);
  });

  let current = null;
  let hideTimer = null;
  let overUi = false;
  let options = [];

  host.addEventListener('mouseenter', () => {
    overUi = true;
    clearTimeout(hideTimer);
  });
  host.addEventListener('mouseleave', () => {
    overUi = false;
    scheduleHide();
  });

  function container() {
    const fs = document.fullscreenElement;
    return fs && fs.tagName !== 'VIDEO' ? fs : document.documentElement;
  }

  function place() {
    if (!current || !current.isConnected) return hide(true);
    const r = current.getBoundingClientRect();
    const parent = container();
    if (host.parentNode !== parent) parent.appendChild(host);
    host.style.display = 'block';
    const w = host.offsetWidth || 150;
    host.style.top = `${Math.max(r.top + 10, 6)}px`;
    host.style.left = `${Math.max(Math.min(r.right - w - 10, window.innerWidth - w - 6), 6)}px`;
  }

  function hide(now) {
    clearTimeout(hideTimer);
    const go = () => {
      if (overUi && !now) return;
      host.style.display = 'none';
      menu.hidden = true;
      current = null;
    };
    if (now) go();
    else hideTimer = setTimeout(go, 1200);
  }

  function scheduleHide() {
    if (!menu.hidden) return; // keep the menu open until the user leaves it
    hide(false);
  }

  let lastMove = 0;
  document.addEventListener(
    'mousemove',
    (e) => {
      if (!enabled || dismissed) return;
      const now = Date.now();
      if (now - lastMove < 120) return;
      lastMove = now;
      const video = videoAt(e.clientX, e.clientY);
      if (video) {
        clearTimeout(hideTimer);
        if (video !== current) {
          menu.hidden = true;
          current = video;
        }
        place();
      } else if (current && !overUi) {
        scheduleHide();
      }
    },
    { passive: true, capture: true },
  );
  window.addEventListener('scroll', () => current && !dismissed && place(), { passive: true, capture: true });
  document.addEventListener('fullscreenchange', () => current && !dismissed && place());

  function videoAt(x, y) {
    let best = null;
    let bestArea = 0;
    for (const v of document.querySelectorAll('video')) {
      const r = v.getBoundingClientRect();
      if (r.width < 160 || r.height < 90) continue;
      if (x < r.left || x > r.right || y < r.top || y > r.bottom) continue;
      const area = r.width * r.height;
      if (area > bestArea) {
        best = v;
        bestArea = area;
      }
    }
    return best;
  }

  const fmtSize = (b) => {
    if (!b) return '';
    const u = ['B', 'KB', 'MB', 'GB'];
    let i = 0;
    while (b >= 1024 && i < u.length - 1) {
      b /= 1024;
      i++;
    }
    return `${b.toFixed(i ? 1 : 0)} ${u[i]}`;
  };

  const fmtDur = (s) => {
    s = Math.round(s || 0);
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const sec = String(s % 60).padStart(2, '0');
    return h ? `${h}:${String(m).padStart(2, '0')}:${sec}` : `${m}:${sec}`;
  };

  const esc = (s) =>
    String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);

  function buildOptions(media, app) {
    const opts = [];
    for (const m of media.slice().reverse()) {
      if (m.kind === 'hls') {
        if (m.info?.type === 'master') {
          for (const v of m.info.variants.slice(0, 8)) {
            const h = v.resolution ? `${v.resolution.split('x')[1]}p` : 'Stream';
            const bw = v.bandwidth ? ` · ${(v.bandwidth / 1e6).toFixed(1)} Mbps` : '';
            opts.push({
              label: `${h} (HLS)${bw}`,
              sub: v.audioUrl ? 'Audio downloads as a separate file' : 'Joined into one file',
              data: { url: m.url, kind: 'hls', variant: v.url, referrer: m.referrer },
            });
          }
        } else if (m.info?.drm) {
          opts.push({ label: 'Protected stream (DRM)', sub: 'Cannot be downloaded', disabled: true });
        } else if (m.info?.live) {
          opts.push({ label: 'Live stream', sub: 'Only finished streams can be downloaded', disabled: true });
        } else {
          const dur = m.info?.duration ? ` · ${fmtDur(m.info.duration)}` : '';
          opts.push({
            label: `HLS stream${dur}`,
            sub: m.url,
            data: { url: m.url, kind: 'hls', referrer: m.referrer },
          });
        }
      } else {
        opts.push({
          label: `${(m.ext || 'video').toUpperCase()}${m.size ? ' · ' + fmtSize(m.size) : ''}`,
          sub: m.url,
          data: { url: m.url, kind: 'file', ext: m.ext, referrer: m.referrer },
        });
      }
    }
    const src = current?.currentSrc;
    if (src && /^https?:/i.test(src) && !opts.some((o) => o.data?.url === src)) {
      opts.unshift({ label: 'This video file', sub: src, data: { url: src, kind: /\.m3u8/i.test(src) ? 'hls' : 'file' } });
    }

    // YouTube (and sites whose stream IDDM cannot see) are saved by the app with yt-dlp.
    const onYouTube = /(^|\.)(youtube\.com|youtube-nocookie\.com)$/i.test(location.hostname);
    if (onYouTube) {
      for (const [q, label] of YT_QUALITIES) {
        opts.push({ label, sub: 'YouTube · saved by the IDDM app', data: { url: location.href, kind: 'ytdlp', quality: q } });
      }
    } else {
      opts.push({
        label: 'Use yt-dlp (best quality)',
        sub: 'For sites where IDDM cannot see the stream',
        data: { url: location.href, kind: 'ytdlp', quality: 'best' },
      });
    }
    return opts;
  }

  const YT_QUALITIES = [
    ['best', 'Best quality'],
    ['1080', '1080p'],
    ['720', '720p'],
    ['480', '480p'],
    ['audio', 'Audio only (MP3)'],
  ];

  function showMessage(html) {
    menu.innerHTML = `<div class="msg">${html}</div>`;
    menu.hidden = false;
  }

  btn.addEventListener('click', async (e) => {
    e.preventDefault();
    e.stopPropagation();
    if (!menu.hidden) {
      menu.hidden = true;
      return;
    }
    let res;
    try {
      res = await chrome.runtime.sendMessage({ target: 'bg', type: 'get-media' });
    } catch {
      return showMessage('<span class="err">IDDM was updated. Reload this page.</span>');
    }
    options = buildOptions(res?.media || [], res?.app);
    if (!options.length) {
      return showMessage('No video stream found yet.<br>Start playing the video, then click again.');
    }
    menu.innerHTML = options
      .map(
        (o, i) =>
          `<button class="opt" data-i="${i}" ${o.disabled ? 'disabled style="opacity:.5;cursor:default"' : ''}>
            ${esc(o.label)}<small>${esc(o.sub || '')}</small></button>`,
      )
      .join('');
    menu.hidden = false;
  });

  menu.addEventListener('click', async (e) => {
    e.stopPropagation();
    const el = e.target.closest('.opt');
    if (!el) return;
    const opt = options[+el.dataset.i];
    if (!opt?.data) return;
    try {
      const r = await chrome.runtime.sendMessage({
        target: 'bg',
        type: 'add',
        // Inside an embedded player iframe, the tab title is the better name.
        title: window === window.top ? document.title : undefined,
        ...opt.data,
        referrer: opt.data.referrer || location.href,
      });
      if (r?.error) throw new Error(r.error);
      showMessage('<span class="ok">Sent to IDDM</span>');
    } catch (err) {
      showMessage(`<span class="err">${esc(err.message)}</span>`);
    }
    setTimeout(() => hide(true), 1800);
  });
})();
