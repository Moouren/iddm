// End-to-end test: the IDDM app (real binary) + the companion extension in
// Chrome for Testing (via Puppeteer).
// Usage: npm install && npm run test:e2e   (needs Go to build the app)
import http from 'node:http';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync, spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import puppeteer from 'puppeteer';

const here = path.dirname(fileURLToPath(import.meta.url));
const root = path.join(here, '..');
const extDir = path.join(root, 'extension');
const workDir = process.argv[2] || fs.mkdtempSync(path.join(os.tmpdir(), 'iddm-e2e-'));
console.log('work dir:', workDir);
for (const d of ['downloads', 'browser-downloads', 'home', 'profile']) fs.rmSync(path.join(workDir, d), { recursive: true, force: true });
const dlDir = path.join(workDir, 'downloads'); // where IDDM saves
const browserDl = path.join(workDir, 'browser-downloads'); // where Chrome itself would save
const home = path.join(workDir, 'home');
const profile = path.join(workDir, 'profile');
const hostsDir = path.join(profile, 'NativeMessagingHosts');
for (const d of [dlDir, browserDl, home, path.join(profile, 'Default'), hostsDir]) fs.mkdirSync(d, { recursive: true });

const APP = 'http://127.0.0.1:47213';
const PORT = 8765;
const ORIGIN = `http://localhost:${PORT}`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// ---- build the app and point it at the test folders
const bin = path.join(workDir, 'iddm');
execFileSync('go', ['build', '-o', bin, '.'], { cwd: path.join(root, 'app'), stdio: 'inherit' });
Object.assign(process.env, { IDDM_HOME: home, IDDM_NO_WINDOW: '1', IDDM_MANIFEST_DIR: hostsDir });
fs.writeFileSync(
  path.join(home, 'settings.json'),
  JSON.stringify({ dir: dlDir, maxConcurrent: 2, connections: 4, speedLimitKB: 0, openOnAdd: true, ytdlpQuality: 'best' }),
);

async function appState() {
  const r = await fetch(APP + '/api/state');
  return r.json();
}
async function appUp() {
  try {
    return (await fetch(APP + '/api/ping', { signal: AbortSignal.timeout(500) })).ok;
  } catch {
    return false;
  }
}
async function appPost(p, body) {
  return fetch(APP + p, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body || {}) });
}
async function stopApp() {
  await appPost('/api/exit').catch(() => {});
  for (let i = 0; i < 40 && (await appUp()); i++) await sleep(100);
}
async function waitItem(pred, what, ms = 20000) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    const it = await appState().then((s) => s.items.find(pred), () => null); // app may still be starting
    if (it && (it.status === 'completed' || it.status === 'failed')) return it;
    await sleep(200);
  }
  throw new Error('timed out waiting for ' + what);
}

if (await appUp()) throw new Error('Something already runs on port 47213 (a real IDDM?). Quit it first.');

// ---- synthetic test site
const mp4 = crypto.randomBytes(1024 * 1024);
const key = crypto.randomBytes(16);
const SEQ0 = 3;
const plainSegs = Array.from({ length: 5 }, () => crypto.randomBytes(188 * 500));
const encSegs = plainSegs.map((buf, i) => {
  const iv = Buffer.alloc(16);
  iv.writeUInt32BE(SEQ0 + i, 12);
  const c = crypto.createCipheriv('aes-128-cbc', key, iv);
  return Buffer.concat([c.update(buf), c.final()]);
});
const bigFile = crypto.randomBytes(6 * 1024 * 1024);

const master = `#EXTM3U
#EXT-X-STREAM-INF:BANDWIDTH=400000,RESOLUTION=640x360
v360.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720
v720.m3u8
`;
const media = `#EXTM3U
#EXT-X-TARGETDURATION:4
#EXT-X-MEDIA-SEQUENCE:${SEQ0}
#EXT-X-KEY:METHOD=AES-128,URI="key.bin"
${encSegs.map((_, i) => `#EXTINF:4.0,\nseg${i}.ts`).join('\n')}
#EXT-X-ENDLIST
`;

const page = `<!doctype html><title>Test Page</title>
<h1>IDDM test</h1>
<video id="v" src="/media/clip.mp4" width="640" height="360" muted></video>
<p><a id="dl" href="/files/capture.bin" download>download me</a> <a id="dl3" href="/files/slow.bin" download>slow</a>
  <a id="dl4" href="/files/expiring.bin?token=old" download>expiring</a></p>
<script>
  document.cookie = 'session=s3cret; path=/';
  fetch('/hls/master.m3u8').then(r => r.text()).then(() => fetch('/hls/v720.m3u8'));
</script>`;

let oldLinkExpired = false; // like a site whose download links stop working after a while
const expiringRanges = [];
let segRequestsWithoutReferer = 0;
let filesWithoutCookie = 0;
const ranges = [];
const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, ORIGIN);
  const p = url.pathname;
  const send = (type, body, extra = {}) => {
    res.writeHead(200, { 'content-type': type, 'content-length': body.length, ...extra });
    res.end(body);
  };
  if (p === '/page.html') return send('text/html', Buffer.from(page));
  if (p === '/media/clip.mp4') return send('video/mp4', mp4);
  if (p === '/hls/master.m3u8') return send('application/vnd.apple.mpegurl', Buffer.from(master));
  if (p === '/hls/v720.m3u8' || p === '/hls/v360.m3u8') return send('application/vnd.apple.mpegurl', Buffer.from(media));
  if (p.startsWith('/hls/')) {
    // Protected like many CDNs: segments and key need the site's Referer.
    if (!(req.headers.referer || '').startsWith(ORIGIN)) {
      segRequestsWithoutReferer++;
      res.writeHead(403);
      return res.end('forbidden');
    }
    if (p === '/hls/key.bin') return send('application/octet-stream', key);
    const m = /seg(\d+)\.ts$/.exec(p);
    if (m) return send('video/mp2t', encSegs[+m[1]]);
  }
  if (p === '/files/expiring.bin') {
    if (url.searchParams.get('token') !== 'new' && oldLinkExpired) {
      res.writeHead(403);
      return res.end('link expired');
    }
    if (url.searchParams.get('token') === 'new') expiringRanges.push(req.headers.range || '');
  }
  if (p.startsWith('/files/')) {
    // Like a site that needs you to be logged in: the session cookie is required.
    if (!/session=s3cret/.test(req.headers.cookie || '')) {
      filesWithoutCookie++;
      res.writeHead(403);
      return res.end('login required');
    }
    ranges.push(req.headers.range || '');
    const total = bigFile.length;
    let start = 0;
    let end = total - 1;
    const m = /bytes=(\d+)-(\d*)/.exec(req.headers.range || '');
    const headers = {
      'content-type': 'application/octet-stream',
      'accept-ranges': 'bytes',
      'content-disposition': `attachment; filename="${path.basename(p)}"`,
    };
    if (m) {
      start = +m[1];
      if (m[2]) end = Math.min(+m[2], total - 1);
      res.writeHead(206, { ...headers, 'content-range': `bytes ${start}-${end}/${total}`, 'content-length': end - start + 1 });
    } else {
      res.writeHead(200, { ...headers, 'content-length': total });
    }
    // a little slow, so downloads are visible in the window
    for (let pos = start; pos <= end && !res.destroyed; pos += 512 * 1024) {
      if (oldLinkExpired && url.searchParams.get('token') === 'old') return res.destroy();
      res.write(bigFile.subarray(pos, Math.min(pos + 512 * 1024, end + 1)));
      await sleep(url.searchParams.get('token') === 'old' ? 400 : 40); // the old link is slow, so it can expire mid-way
    }
    return res.end();
  }
  res.writeHead(404);
  res.end();
});
await new Promise((r) => server.listen(PORT, r));

// ---- first run of the app: it registers itself for the browser, like on Windows
const first = spawn(bin, [], { stdio: 'ignore' });
for (let i = 0; i < 50 && !(await appUp()); i++) await sleep(100);
for (let i = 0; i < 50 && !fs.existsSync(path.join(hostsDir, 'com.iddm.helper.json')); i++) await sleep(100);
await stopApp();
first.kill();
// Pretend the last run crashed: the next start must keep the report and show a notice.
fs.writeFileSync(path.join(home, 'logs', 'crash.log'), 'panic: pretend crash\n\ngoroutine 1 [running]:\nmain.main()\n');

fs.writeFileSync(
  path.join(profile, 'Default', 'Preferences'),
  JSON.stringify({ download: { default_directory: browserDl, prompt_for_download: false, directory_upgrade: true } }),
);

const browser = await puppeteer.launch({
  headless: true,
  pipe: true,
  userDataDir: profile,
  enableExtensions: [path.resolve(extDir)],
  args: ['--no-first-run'],
});

let failures = 0;
const check = (cond, msg) => {
  console.log(`${cond ? 'PASS' : 'FAIL'}  ${msg}`);
  if (!cond) failures++;
};

try {
  const manifest = JSON.parse(fs.readFileSync(path.join(hostsDir, 'com.iddm.helper.json'), 'utf8'));
  check(manifest.path === fs.realpathSync(bin), 'App registered itself as the browser launcher on first run');
  check(!(await appUp()), 'App is stopped before the browser test starts');

  const swTarget = await browser.waitForTarget((t) => t.type() === 'service_worker' && t.url().endsWith('background.js'));
  const sw = await swTarget.worker();
  const extId = new URL(swTarget.url()).host;
  check(extId === 'mheldoeeanfklcjmihloojdmakhoeifm', 'Extension has its fixed ID (the app only trusts that one)');

  const tab = await browser.newPage();
  tab.on('pageerror', (e) => console.log('  [page error]', e.message));
  await tab.goto(`${ORIGIN}/page.html`);
  await sleep(1500);

  // --- detection on the page
  const detected = await sw.evaluate(() =>
    Object.values(globalThis.iddm.detected).flat().map((e) => ({ url: e.url, kind: e.kind, hidden: !!e.hidden, info: e.info })),
  );
  const visible = detected.filter((d) => !d.hidden);
  check(visible.some((d) => d.url.endsWith('/media/clip.mp4') && d.kind === 'file'), 'MP4 detected on page');
  const masterEntry = visible.find((d) => d.url.endsWith('master.m3u8'));
  check(masterEntry?.info?.type === 'master' && masterEntry.info.variants.length === 2, 'HLS master detected with 2 qualities');

  await tab.mouse.move(300, 200);
  await sleep(400);
  await tab.mouse.move(310, 210);
  await sleep(400);
  const overlayShown = await tab.evaluate(() => {
    const el = document.querySelector('iddm-overlay');
    return !!el && getComputedStyle(el).display !== 'none';
  });
  check(overlayShown, 'Download button shown over the video on hover');

  // the small × hides the button on this page; a reload brings it back
  const overlayVisible = () =>
    tab.evaluate(() => {
      const el = document.querySelector('iddm-overlay');
      return !!el && getComputedStyle(el).display !== 'none';
    });
  const hoverVideo = async () => {
    await tab.mouse.move(300, 200);
    await sleep(300);
    await tab.mouse.move(320, 220);
    await sleep(400);
  };
  const box = await (await tab.$('iddm-overlay')).boundingBox();
  await tab.screenshot({ path: path.join(workDir, 'overlay.png'), clip: { x: box.x - 20, y: box.y - 10, width: box.width + 40, height: box.height + 20 } });
  await tab.mouse.click(box.x + box.width - 8, box.y + box.height / 2); // the × at the right end
  await sleep(300);
  const goneNow = !(await overlayVisible());
  await hoverVideo();
  check(goneNow && !(await overlayVisible()), 'The × hides the Download button, and hovering does not bring it back');
  await tab.reload();
  await sleep(1500);
  await hoverVideo();
  check(await overlayVisible(), 'After reloading the page the Download button is back');

  // --- a browser download is taken over by the app, which the browser starts
  await tab.click('#dl');
  const cap = await waitItem((i) => i.url.endsWith('/files/capture.bin'), 'caught download', 30000).catch((e) => ({ status: e.message }));
  check(await appUp(), 'Clicking a download started the IDDM app through the browser');
  check(cap.status === 'completed', `Caught download finished in IDDM (${cap.status}${cap.error ? ': ' + cap.error : ''})`);
  const capOut = path.join(dlDir, 'capture.bin');
  check(fs.existsSync(capOut) && fs.readFileSync(capOut).equals(bigFile), 'Caught file saved by IDDM byte-for-byte');
  check(filesWithoutCookie === 0, `Site cookies passed on (${filesWithoutCookie} refused)`);
  check(ranges.filter((r) => r && r !== 'bytes=0-').length >= 3, `Downloaded with several connections (${ranges.length} requests)`);
  await sleep(500);
  const browserFiles = fs.readdirSync(browserDl).filter((f) => !f.startsWith('.'));
  check(browserFiles.length === 0, `Browser did not download it itself (${browserFiles.join(', ') || 'nothing'})`);
  const inChrome = await sw.evaluate(async () => (await chrome.downloads.search({})).map((d) => d.url));
  check(!inChrome.some((u) => u.includes('capture.bin')), 'Browser download list stays clean');

  // --- the popup and the overlay send things through the same message
  const ui = await browser.newPage();
  await ui.goto(`chrome-extension://${extId}/popup.html`);
  const bg = (msg) => ui.evaluate((m) => chrome.runtime.sendMessage({ target: 'bg', ...m }), msg);
  const st = await bg({ type: 'app-status' });
  check(st.app?.state === 'running', `Popup sees the app running (${st.app?.state} ${st.app?.version || ''})`);
  await bg({ type: 'add', url: `${ORIGIN}/hls/master.m3u8`, kind: 'hls', variant: `${ORIGIN}/hls/v720.m3u8`, title: 'Test Page', referrer: `${ORIGIN}/page.html` });
  await bg({ type: 'add', url: `${ORIGIN}/media/clip.mp4`, kind: 'file', title: 'Test Page', referrer: `${ORIGIN}/page.html` });
  const hls = await waitItem((i) => i.kind === 'hls', 'HLS item');
  check(hls.status === 'completed', `HLS stream downloaded by the app (${hls.status}${hls.error ? ': ' + hls.error : ''})`);
  const ts = path.join(dlDir, 'Test Page.ts');
  check(fs.existsSync(ts) && fs.readFileSync(ts).equals(Buffer.concat(plainSegs)), 'HLS stream decrypted and joined byte-for-byte');
  check(segRequestsWithoutReferer === 0, `Referer sent on protected segments (${segRequestsWithoutReferer} refused)`);
  const clip = await waitItem((i) => i.url.endsWith('/media/clip.mp4'), 'mp4 item');
  check(clip.status === 'completed' && fs.readFileSync(clip.path).equals(mp4), `MP4 saved intact (${path.basename(clip.path || '')})`);

  // --- other websites must not be able to use the app
  const before = (await appState()).items.length;
  const evil = await tab.evaluate(async (app) => {
    try {
      const r = await fetch(app + '/api/add', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{"url":"http://localhost:8765/x"}' });
      return 'status ' + r.status;
    } catch {
      return 'blocked';
    }
  }, APP);
  check((await appState()).items.length === before && evil !== 'status 200', `A website cannot add downloads to IDDM (${evil})`);

  // --- the IDDM window itself
  const win = await browser.newPage();
  win.on('pageerror', (e) => {
    if (e.message.includes('pretend window bug')) return; // thrown on purpose below
    console.log('  [window error]', e.message);
    failures++;
  });
  await win.setViewport({ width: 1180, height: 640 });
  await win.goto(APP + '/');
  await win.waitForSelector('#rows tr');
  // --- crash notice, report and logs
  check(await win.$eval('#crashBar', (b) => !b.hidden), 'Window tells about the crash of the previous run');
  const reportText = await win.evaluate(() => fetch('/api/diagnostics').then((r) => r.text()));
  check(/Crash reports: 1/.test(reportText) && reportText.includes('pretend crash'), 'Report includes the crash');
  check(!reportText.includes('s3cret'), 'Report never contains cookies');
  check(reportText.includes('IDDM 2.0.5') && reportText.includes('---- log'), 'Report has version, settings and recent log');
  await win.click('#crashDismiss');
  await win.waitForFunction(() => document.querySelector('#crashBar').hidden, { timeout: 3000 });
  check(true, 'Crash notice can be dismissed');
  const logText = fs.readFileSync(path.join(home, 'logs', 'iddm.log'), 'utf8');
  check(/\[launcher\] .*browser asked to start IDDM/.test(logText), 'Log shows the browser starting IDDM');
  check(/added file from browser extension: http:\/\/localhost:8765\/files\/capture\.bin/.test(logText), 'Log shows the caught download');
  check(/completed "capture\.bin"/.test(logText), 'Log shows the finished download with its speed');
  const extLog = (await bg({ type: 'get-log' })).log.join('\n');
  check(/caught browser download: http:\/\/localhost:8765\/files\/capture\.bin/.test(extLog), 'Extension keeps its own debug log');
  await win.evaluate(() => {
    const sc = document.createElement('script'); // same-origin script, like the window's own code
    sc.textContent = "setTimeout(() => { throw new Error('pretend window bug'); });";
    document.body.append(sc);
  });
  await sleep(500);
  check(/\[window\] .*pretend window bug/.test(fs.readFileSync(path.join(home, 'logs', 'iddm.log'), 'utf8')), 'Errors in the window are written to the log');

  const rowsN = await win.$$eval('#rows tr', (r) => r.length);
  check(rowsN === (await appState()).items.length, `Window lists every download (${rowsN})`);
  const statuses = await win.$$eval('#rows tr .status span', (s) => s.map((x) => x.textContent));
  check(statuses.every((s) => s === 'Complete'), 'Window shows them as complete');

  // add through the window's Add URL dialog, then pause and resume it with the toolbar
  await win.click('#tbAdd');
  await win.type('#addUrls', `${ORIGIN}/files/other.bin`);
  await win.click('#addOk');
  const other = await waitItem((i) => i.url.endsWith('/files/other.bin'), 'other.bin');
  check(other.status === 'failed' && /403/.test(other.error), `Login-protected link added by hand fails clearly (${other.error})`);
  await win.waitForFunction(() => document.querySelector('#rows tr.st-failed .status span')?.textContent.startsWith('Error'));
  await win.click('#rows tr.st-failed');
  await win.waitForSelector('#details:not([hidden])');
  check(!(await win.$eval('#tbResume', (b) => b.disabled)), 'Selecting the failed download enables Resume');
  await win.screenshot({ path: path.join(workDir, 'window.png') });

  // pause/resume with toolbar on a slow, cookie-carrying download from the browser
  await tab.bringToFront();
  await appPost('/api/settings', { ...(await appState()).settings, speedLimitKB: 1024 });
  await tab.click('#dl3');
  await win.bringToFront();
  let slow;
  for (let i = 0; i < 100; i++) {
    slow = (await appState()).items.find((x) => x.url.endsWith('/files/slow.bin'));
    if (slow?.status === 'downloading' && slow.done > 0) break;
    await sleep(100);
  }
  await win.waitForSelector(`#rows tr[data-id="${slow.id}"]`, { timeout: 5000 });
  await win.evaluate((id) => {
    document.querySelector(`#rows tr[data-id="${id}"]`).dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
  }, slow.id);
  await sleep(100);
  await win.click('#tbPause');
  await sleep(700);
  const paused = (await appState()).items.find((x) => x.id === slow.id);
  check(paused.status === 'paused' && paused.done > 0 && paused.done < bigFile.length, `Toolbar Pause pauses (${paused.status}, ${paused.done} bytes)`);
  await appPost('/api/settings', { ...(await appState()).settings, speedLimitKB: 0 });
  const nBefore = ranges.length;
  await win.click('#tbResume');
  const done = await waitItem((x) => x.id === slow.id, 'slow.bin');
  const slowOut = path.join(dlDir, 'slow.bin');
  check(done.status === 'completed' && fs.readFileSync(slowOut).equals(bigFile), 'Toolbar Resume continues and the file is correct');
  check(!ranges.slice(nBefore).includes('bytes=0-'), 'Resume continued where it stopped (no restart)');
  await win.screenshot({ path: path.join(workDir, 'window-done.png') });

  // --- the link expires mid-download; a new link from the same page continues it
  check(cap.page === `${ORIGIN}/page.html`, `A caught download remembers the page it was clicked on (${cap.page})`);
  await appPost('/api/settings', { ...(await appState()).settings, speedLimitKB: 1024 });
  await tab.bringToFront();
  await tab.click('#dl4');
  await win.bringToFront();
  let exp;
  for (let i = 0; i < 100; i++) {
    exp = (await appState()).items.find((x) => x.url.includes('/files/expiring.bin'));
    if (exp?.status === 'downloading' && exp.done > 0) break;
    await sleep(100);
  }
  oldLinkExpired = true;
  exp = await waitItem((x) => x.id === exp.id && x.status === 'failed', 'expired link', 30000);
  check(/expired/.test(exp.error) && exp.done > 0, `Expired link stops the download but keeps its part (${exp.done} bytes)`);
  await win.waitForSelector(`#rows tr[data-id="${exp.id}"]`);
  await win.click(`#rows tr[data-id="${exp.id}"]`);
  const shownPage = await win
    .waitForFunction((want) => document.querySelector('#dPage')?.textContent === want, { timeout: 3000 }, `${ORIGIN}/page.html`)
    .then(() => 'shown', () => win.$eval('#dPage', (a) => a.textContent));
  check(shownPage === 'shown', `Details show the page the download came from (${shownPage})`);
  await win.click(`#rows tr[data-id="${exp.id}"]`, { button: 'right' });
  await win.click('#ctx li[data-act="refresh"]');
  await win.waitForSelector('#refDlg[open]');
  check(!(await win.$eval('#refPageBox', (b) => b.hidden)), 'Refresh dialog offers to open the download page');
  await win.screenshot({ path: path.join(workDir, 'refresh-dialog.png') });
  await win.click('#refOpen');
  await win.waitForFunction(() => !document.querySelector('#refDlg').open);
  const waiting = await waitItem((x) => x.id === exp.id && x.awaitingLink, 'waiting for a new link', 5000).catch(() => null);
  check(!!waiting, 'IDDM waits for the new link from the page');
  await appPost('/api/settings', { ...(await appState()).settings, speedLimitKB: 0 });
  await tab.bringToFront();
  await tab.evaluate(() => { document.querySelector('#dl4').href = '/files/expiring.bin?token=new'; }); // the site's fresh link
  await tab.click('#dl4');
  const cont = await waitItem((x) => x.id === exp.id && x.status === 'completed', 'continued download', 30000).catch((e) => ({ status: e.message }));
  const expOut = path.join(dlDir, 'expiring.bin');
  check(cont.status === 'completed' && fs.readFileSync(expOut).equals(bigFile), 'Clicking the download again continues the same download, file correct');
  check((await appState()).items.filter((x) => x.url.includes('/files/expiring.bin')).length === 1, 'No second entry for the same file');
  check(!expiringRanges.includes('bytes=0-'), `It continued where it stopped (${expiringRanges.join(' ')})`);
  await win.bringToFront();

  // --- when the app is not available, the browser downloads as usual
  await stopApp();
  fs.renameSync(path.join(hostsDir, 'com.iddm.helper.json'), path.join(workDir, 'host.json.off'));
  await tab.bringToFront();
  await tab.click('#dl');
  let fallback = false;
  for (let i = 0; i < 60 && !fallback; i++) {
    fallback = fs.existsSync(path.join(browserDl, 'capture.bin')) && fs.statSync(path.join(browserDl, 'capture.bin')).size === bigFile.length;
    await sleep(250);
  }
  check(fallback, 'Without IDDM, the browser downloads the file itself');
  const status = await bg({ type: 'app-status' });
  check(status.app?.state === 'missing', `Popup reports the app as not installed (${status.app?.state})`);
  await ui.setViewport({ width: 420, height: 400 });
  await ui.reload();
  await sleep(600);
  await ui.screenshot({ path: path.join(workDir, 'popup-missing.png') });
} catch (e) {
  console.error(e);
  failures++;
} finally {
  await browser.close();
  await stopApp();
  server.close();
}
console.log(failures ? `\n${failures} check(s) failed` : '\nAll checks passed');
process.exit(failures ? 1 : 0);
