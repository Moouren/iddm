// Run with: node --test tests/
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { parsePlaylist, parseAttributes, ivFromSequence, parseHexIV, variantLabel } from '../extension/lib/hls.js';

test('parseAttributes handles quoted commas', () => {
  const a = parseAttributes('BANDWIDTH=1280000,CODECS="avc1.4d401f,mp4a.40.2",RESOLUTION=1280x720');
  assert.equal(a.BANDWIDTH, '1280000');
  assert.equal(a.CODECS, 'avc1.4d401f,mp4a.40.2');
  assert.equal(a.RESOLUTION, '1280x720');
});

test('master playlist: variants sorted best first, URLs resolved, separate audio found', () => {
  const text = `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="aud",NAME="English",DEFAULT=YES,URI="audio/en.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=640x360
low/index.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080,AUDIO="aud"
https://cdn.example.com/hi/index.m3u8
`;
  const pl = parsePlaylist(text, 'https://site.example.com/v/master.m3u8');
  assert.equal(pl.type, 'master');
  assert.equal(pl.variants.length, 2);
  assert.equal(pl.variants[0].resolution, '1920x1080');
  assert.equal(pl.variants[0].audioUrl, 'https://site.example.com/v/audio/en.m3u8');
  assert.equal(pl.variants[1].url, 'https://site.example.com/v/low/index.m3u8');
  assert.equal(pl.variants[1].audioUrl, null);
  assert.equal(variantLabel(pl.variants[0]), '1080p · 5.0 Mbps · separate audio');
});

test('media playlist with AES-128 key, sequence numbers and end list', () => {
  const text = `#EXTM3U
#EXT-X-TARGETDURATION:10
#EXT-X-MEDIA-SEQUENCE:7
#EXT-X-KEY:METHOD=AES-128,URI="key.bin"
#EXTINF:9.5,
seg0.ts
#EXTINF:10.0,
seg1.ts
#EXT-X-KEY:METHOD=NONE
#EXTINF:4,
seg2.ts
#EXT-X-ENDLIST`;
  const pl = parsePlaylist(text, 'https://x.test/a/b.m3u8');
  assert.equal(pl.type, 'media');
  assert.equal(pl.segments.length, 3);
  assert.equal(pl.segments[0].seq, 7);
  assert.equal(pl.segments[2].seq, 9);
  assert.equal(pl.segments[0].key.url, 'https://x.test/a/key.bin');
  assert.equal(pl.segments[2].key, null);
  assert.equal(pl.endList, true);
  assert.equal(pl.drm, false);
  assert.equal(pl.encrypted, true);
  assert.equal(pl.duration, 23.5);
});

test('SAMPLE-AES / FairPlay streams are flagged as DRM', () => {
  const text = `#EXTM3U
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://abc",KEYFORMAT="com.apple.streamingkeydelivery"
#EXTINF:6,
s.ts
#EXT-X-ENDLIST`;
  assert.equal(parsePlaylist(text, 'https://x.test/p.m3u8').drm, true);
});

test('live playlist has no end list', () => {
  const text = `#EXTM3U
#EXTINF:6,
s1.ts`;
  assert.equal(parsePlaylist(text, 'https://x.test/p.m3u8').endList, false);
});

test('fMP4 with EXT-X-MAP and byte ranges', () => {
  const text = `#EXTM3U
#EXT-X-MAP:URI="main.mp4",BYTERANGE="720@0"
#EXTINF:6,
#EXT-X-BYTERANGE:1000@720
main.mp4
#EXTINF:6,
#EXT-X-BYTERANGE:2000
main.mp4
#EXT-X-ENDLIST`;
  const pl = parsePlaylist(text, 'https://x.test/v/p.m3u8');
  assert.equal(pl.fmp4, true);
  assert.deepEqual(pl.segments[0].map.byterange, { length: 720, offset: 0 });
  assert.deepEqual(pl.segments[0].byterange, { length: 1000, offset: 720 });
  assert.deepEqual(pl.segments[1].byterange, { length: 2000, offset: 1720 });
});

test('rejects non-playlists', () => {
  assert.throws(() => parsePlaylist('<html></html>', 'https://x.test/'), /Not an HLS playlist/);
});

test('IV helpers', () => {
  assert.deepEqual([...ivFromSequence(258)].slice(-2), [1, 2]);
  assert.equal(ivFromSequence(258).length, 16);
  const iv = parseHexIV('0x000102030405060708090A0B0C0D0E0F');
  assert.deepEqual([...iv], [...Array(16).keys()]);
  assert.deepEqual([...parseHexIV('0x1')].slice(-1), [1]);
});
