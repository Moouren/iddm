// Minimal HLS (m3u8) playlist parser. Pure functions: used by the service worker,
// the popup and the Node tests.

export function parseAttributes(str) {
  const out = {};
  const re = /([A-Z0-9-]+)=("[^"]*"|[^,]*)/g;
  let m;
  while ((m = re.exec(str))) {
    let v = m[2];
    if (v.startsWith('"')) v = v.slice(1, -1);
    out[m[1]] = v;
  }
  return out;
}

function resolve(uri, base) {
  return new URL(uri, base).href;
}

function parseByteRange(str, lastEnd) {
  if (!str) return null;
  const [len, off] = str.split('@');
  const length = parseInt(len, 10);
  const offset = off !== undefined ? parseInt(off, 10) : lastEnd || 0;
  return { length, offset };
}

export function parsePlaylist(text, baseUrl) {
  const lines = text.split(/\r?\n/).map((l) => l.trim()).filter(Boolean);
  if (!lines.length || !lines[0].startsWith('#EXTM3U')) {
    throw new Error('Not an HLS playlist');
  }

  if (lines.some((l) => l.startsWith('#EXT-X-STREAM-INF'))) {
    const variants = [];
    const media = [];
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i];
      if (line.startsWith('#EXT-X-STREAM-INF:')) {
        const a = parseAttributes(line.slice(18));
        let j = i + 1;
        while (j < lines.length && lines[j].startsWith('#')) j++;
        if (j >= lines.length) break;
        variants.push({
          url: resolve(lines[j], baseUrl),
          bandwidth: parseInt(a['AVERAGE-BANDWIDTH'] || a.BANDWIDTH || '0', 10),
          resolution: a.RESOLUTION || '',
          codecs: a.CODECS || '',
          audio: a.AUDIO || '',
        });
        i = j;
      } else if (line.startsWith('#EXT-X-MEDIA:')) {
        const a = parseAttributes(line.slice(13));
        media.push({
          type: a.TYPE,
          groupId: a['GROUP-ID'],
          name: a.NAME || '',
          language: a.LANGUAGE || '',
          isDefault: a.DEFAULT === 'YES',
          url: a.URI ? resolve(a.URI, baseUrl) : null,
        });
      }
    }
    // De-duplicate identical variant URLs, best quality first.
    const seen = new Set();
    const unique = variants
      .sort((x, y) => y.bandwidth - x.bandwidth)
      .filter((v) => (seen.has(v.url) ? false : seen.add(v.url)));
    for (const v of unique) {
      v.audioUrl = pickAudio(media, v.audio);
    }
    return { type: 'master', variants: unique, media };
  }

  const segments = [];
  let mediaSequence = 0;
  let key = null;
  let map = null;
  let duration = 0;
  let byterange = null;
  let endList = false;
  const lastEnd = new Map();
  const keys = [];

  for (const line of lines) {
    if (line.startsWith('#EXT-X-MEDIA-SEQUENCE:')) {
      mediaSequence = parseInt(line.slice(22), 10) || 0;
    } else if (line.startsWith('#EXT-X-KEY:')) {
      const a = parseAttributes(line.slice(11));
      if (!a.METHOD || a.METHOD === 'NONE') {
        key = null;
      } else {
        key = {
          method: a.METHOD,
          url: a.URI ? resolve(a.URI, baseUrl) : null,
          iv: a.IV || null,
          keyformat: a.KEYFORMAT || 'identity',
        };
        keys.push(key);
      }
    } else if (line.startsWith('#EXT-X-MAP:')) {
      const a = parseAttributes(line.slice(11));
      map = { url: resolve(a.URI, baseUrl), byterange: parseByteRange(a.BYTERANGE, 0) };
    } else if (line.startsWith('#EXTINF:')) {
      duration = parseFloat(line.slice(8)) || 0;
    } else if (line.startsWith('#EXT-X-BYTERANGE:')) {
      byterange = line.slice(17);
    } else if (line === '#EXT-X-ENDLIST') {
      endList = true;
    } else if (!line.startsWith('#')) {
      const url = resolve(line, baseUrl);
      let br = null;
      if (byterange) {
        br = parseByteRange(byterange, lastEnd.get(url));
        lastEnd.set(url, br.offset + br.length);
      }
      segments.push({
        url,
        duration,
        seq: mediaSequence + segments.length,
        key,
        map,
        byterange: br,
      });
      duration = 0;
      byterange = null;
    }
  }

  const drm = keys.some((k) => k.method !== 'AES-128' || k.keyformat !== 'identity' || !k.url);
  return {
    type: 'media',
    segments,
    endList,
    drm,
    encrypted: keys.length > 0,
    fmp4: segments.some((s) => s.map),
    duration: segments.reduce((t, s) => t + s.duration, 0),
  };
}

function pickAudio(media, groupId) {
  if (!groupId) return null;
  const group = media.filter((m) => m.type === 'AUDIO' && m.groupId === groupId && m.url);
  if (!group.length) return null; // audio is muxed into the video stream
  return (group.find((m) => m.isDefault) || group[0]).url;
}

export function ivFromSequence(seq) {
  const iv = new Uint8Array(16);
  let n = BigInt(seq);
  for (let i = 15; i >= 0 && n > 0n; i--) {
    iv[i] = Number(n & 0xffn);
    n >>= 8n;
  }
  return iv;
}

export function parseHexIV(hex) {
  let h = hex.replace(/^0x/i, '');
  if (h.length % 2) h = '0' + h;
  h = h.padStart(32, '0').slice(-32);
  const iv = new Uint8Array(16);
  for (let i = 0; i < 16; i++) iv[i] = parseInt(h.substr(i * 2, 2), 16);
  return iv;
}

export function variantLabel(v) {
  const parts = [];
  if (v.resolution) {
    const h = v.resolution.split('x')[1];
    parts.push(h ? `${h}p` : v.resolution);
  }
  if (v.bandwidth) parts.push(`${(v.bandwidth / 1e6).toFixed(1)} Mbps`);
  if (v.audioUrl) parts.push('separate audio');
  return parts.join(' · ') || 'stream';
}
