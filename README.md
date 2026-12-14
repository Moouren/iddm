# IDDM Download Manager

[![CI](https://github.com/Moouren/iddm/actions/workflows/ci.yml/badge.svg)](https://github.com/Moouren/iddm/actions/workflows/ci.yml)
[![CodeQL](https://github.com/Moouren/iddm/actions/workflows/codeql.yml/badge.svg)](https://github.com/Moouren/iddm/actions/workflows/codeql.yml)
[![Latest release](https://img.shields.io/github/v/release/Moouren/iddm)](https://github.com/Moouren/iddm/releases/latest)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A free, open-source download manager for Windows. It has its own program, its own window and its own download engine. The browser only hands downloads over; it does not download them.

**[⬇ Download the latest version](https://github.com/Moouren/iddm/releases/latest)** (`IDDM-windows.zip`: the program, the browser extension and this guide). No installer, no admin rights, no ads, no tracking.

- **Its own downloader**: up to 32 connections per file (8 by default), with dynamic splitting, so finished connections help with the parts still left.
- **Resume in any case**: after a connection drop, a network outage, closing IDDM, a crash, a power cut or an expired link, the download continues where it stopped (if the server supports resuming, which most do). See [Resuming after problems](#resuming-after-problems).
- **Queue**: set how many downloads run at once. Move items up or down, start all, stop all.
- **Speed limit** for all downloads together.
- **Catches browser downloads** from Chrome and Edge through the companion extension, including the site's login cookies, so protected downloads work too.
- **Video grabber**: hover a video and click **Download video** (the small **×** hides the button on that page until you reload it), or use the extension's popup. Saves MP4/WebM files and HLS (`.m3u8`) streams, including AES-128 encrypted ones.
- **YouTube and 1000+ other sites** through [yt-dlp](https://github.com/yt-dlp/yt-dlp), built in. IDDM downloads yt-dlp, ffmpeg and Deno (about 150 MB) itself the first time you use it, and keeps yt-dlp up to date.
- **IDM-style window**: categories (Video, Music, Compressed, Documents, Programs), progress, speed, time left, a bar showing each connection, right-click menu, and keyboard shortcuts (Del, Enter, Ctrl+A, Ctrl+N, Ctrl+V to paste a link).

## Install on Windows

Download `IDDM-windows.zip` from the [latest release](https://github.com/Moouren/iddm/releases/latest) and unzip it. You need two things from it: the program (`IDDM.exe`) and the browser extension (the `extension` folder).

**1. The program**

1. Put `IDDM.exe` somewhere it can stay, for example `C:\Users\<you>\Apps\IDDM\IDDM.exe`. If you move it later, run it once again from the new place.
2. Double-click it.
   - Windows SmartScreen may warn because the program is new and unsigned. Click **More info → Run anyway**.
3. The IDDM window opens. IDDM has now added itself to the Start menu and the desktop, and registered itself with Chrome, Edge and Brave. No admin rights are needed.

**2. The browser extension**

1. Open `chrome://extensions` in Chrome, or `edge://extensions` in Edge.
2. Turn on **Developer mode** (top-right in Chrome, left sidebar in Edge).
3. Click **Load unpacked** and select the `extension` folder. Leave the folder where it is; the browser loads it from there each time.
4. Pin the blue IDDM icon to the toolbar (puzzle-piece menu → pin).
5. Click the icon. It should say **Running**.

**Updating to a new version:** click **Exit** in the IDDM window, replace `IDDM.exe` and the `extension` folder with the new ones, run `IDDM.exe` once, then click the reload icon on the IDDM card in `chrome://extensions`. Your download list and settings are kept. See [CHANGELOG.md](CHANGELOG.md) for what changed.

### Verifying your download

Every release is built by GitHub Actions straight from the public source code. Nobody uploads the files by hand. Three ways to check a download:

- **Build attestation:** with the [GitHub CLI](https://cli.github.com/), run `gh attestation verify IDDM-windows.zip --repo Moouren/iddm` (or the same for `IDDM.exe`). `Verification succeeded` means the file is exactly what this repository's code builds to.
- **Checksums:** compare with `SHA256SUMS.txt` from the release (in PowerShell: `Get-FileHash IDDM-windows.zip`).
- **Antivirus scan:** the release notes link to a VirusTotal scan of the files.

The code is also scanned by [CodeQL](https://github.com/Moouren/iddm/security/code-scanning) on every change. To report a security problem privately, see [SECURITY.md](SECURITY.md).

## Using it

| To do this | Do this |
|---|---|
| Download from a website | Click the download link as usual. IDDM takes it over and its window opens. |
| Download a video on a page | Play the video, hover it and click **Download video**. Or click the IDDM toolbar icon. |
| Download from YouTube | On the video page, hover the video → **Download video** → pick a quality. Or the IDDM toolbar icon → **Download**. |
| Add a link by hand | In the IDDM window: **Add URL**, or just press **Ctrl+V**. Several links at once work too. |
| Open the window | Start menu or desktop → **IDDM**, or the toolbar icon → **Open IDDM**. |
| Change folder, connections, speed limit | IDDM window → **Settings**. |
| Start IDDM with Windows | IDDM window → **Settings → Start IDDM with Windows**. |

Files go to `Downloads\IDDM` unless you choose another folder.

Closing the window does not stop IDDM: downloads keep running in the background, and the browser can still hand over new ones. To quit completely, click **Exit** in the window. If IDDM is not running, the extension starts it when needed.

If IDDM is not installed or cannot start, the browser downloads the file itself as usual, so nothing gets lost.

## Resuming after problems

IDDM keeps what it has downloaded and continues where it stopped. You normally do not have to do anything.

| What happened | What IDDM does |
|---|---|
| The connection drops, Wi-Fi or VPN goes away, the server times out | The download never fails because of this. It shows **Reconnecting in N s** and keeps trying (every 2 to 20 seconds, for as long as it takes) until the network is back, then continues. Click **Resume** to try again right away. |
| A network login or firewall page appears instead of the file | Treated as a connection problem: the downloaded part is kept and IDDM tries again. |
| One connection breaks, the others are fine | Only that connection reconnects; the rest carry on. |
| The server allows fewer connections (busy / 503 / 429) | IDDM continues with fewer connections. |
| You quit IDDM, Windows restarts, IDDM crashes, or the power goes off | Unfinished downloads continue when IDDM starts again (setting: **Continue unfinished downloads when IDDM starts**). Data is flushed to disk every few seconds and only flushed data is counted, so a power cut never leaves a damaged file; at most the last few seconds are downloaded again. |
| The link has expired (403 / 410, common with "temporary" download links) | The download stops with **the link has expired**, keeping the downloaded part. IDDM remembers the **page** each download came from (where you clicked the link or **Download video**; shown in the details panel). Right-click → **Refresh download address… → Open the page**: IDDM opens that page, you click the download there again, and IDDM continues the old download with the new link instead of adding a new one. This works for videos (HLS streams) too. Or paste a new link in the same dialog. Either way IDDM first checks that the new link is the same file (same size, or for videos the same number of pieces); if not, it is refused and your part is kept. Clicking the download again without the dialog also works for files: IDDM recognises the same name and size. |
| The server does not support resuming | The details panel shows **Resume: No**. After a drop such a download has to start over; IDDM does that by itself. |
| YouTube / yt-dlp downloads | yt-dlp retries by itself; network errors also make IDDM wait and reconnect, and yt-dlp continues its partial files. |

**Pause** always keeps the downloaded part. **Restart from beginning** (right-click) is the only action that throws it away.

## Limits (please read)

- **Downloads that need a form submission** (a POST request, such as some "Generate report" buttons) cannot be repeated by IDDM, so they fail in IDDM. For those, turn off **Send browser downloads to IDDM** in the extension popup (Browser settings), download the file, and turn it back on.
- **Company networks**:
  - Proxy: IDDM uses the proxy set in Windows Internet Options, as the browser does. Automatic configuration scripts (PAC files) are not supported yet.
  - Some firewalls (FortiGate, for example) inspect YouTube traffic with their own certificate. If IT has installed that certificate on the PC, IDDM trusts it. If not, YouTube downloads fail with a certificate error. That is the network's policy; only IT can change it.
- **Age-restricted, private or members-only YouTube videos** need a logged-in session, which IDDM does not use, so they fail.
- **DRM-protected services** (Netflix, Disney+, Prime Video, Spotify, and others) cannot be downloaded. IDDM says so when a stream is protected.
- **Live streams** are not supported; only finished videos.
- **Some HLS streams keep audio separate.** IDDM then saves two files, the video and `... (audio).ts`. Join them with the ffmpeg IDDM installs for YouTube (in `%LOCALAPPDATA%\IDDM\bin`):
  `ffmpeg -i "video.ts" -i "video (audio).ts" -c copy "video.mp4"`
- **`.ts` files** play in VLC and most players.
- **No tray icon yet.** Reopen the window from the Start menu or the extension.

## If something goes wrong

IDDM keeps a log of what it does, so problems can be traced later.

- **Get a report:** IDDM window → **Settings → Troubleshooting → Save report…** (or **Copy report**). It contains the IDDM and Windows version, settings, unfinished downloads with their errors, the latest crash (if any) and the recent log. It never contains cookies or the secret parts of links (everything after `?` is left out).
- **Browser side:** extension popup → **Browser settings → Copy debug info**. It lists what the extension did recently: downloads it handed to IDDM, ones it left to the browser and why, and problems starting IDDM.
- **If IDDM crashed**, a yellow bar says so the next time it starts, with buttons to open the logs or save a report.
- **If IDDM won't start at all**, look in the log folder directly: `%LOCALAPPDATA%\IDDM\logs` (paste it into the Explorer address bar).

| File in `logs` | What it holds |
|---|---|
| `iddm.log` | Everything IDDM did: start-up (versions, Windows version, folder, settings), each download (added from where, size, resumable, connections, retries, finished with speed, or the error), YouTube tool installs and updates, yt-dlp's last output on failure, errors in the window, blocked requests from websites, and the browser starting IDDM (lines marked `[launcher]`). Rotated at 5 MB into `iddm.1.log` and `iddm.2.log`. |
| `crash.log` | Empty while all is well. If IDDM crashes, the technical crash report (stack traces) is written here. |
| `crash-<date>.log` | Earlier crashes; the last 5 are kept. |

Each download has a short code in the log, like `[a55707]`, so you can follow one download from start to end.

If one download hits a bug in IDDM, only that download fails ("internal error in IDDM…") and the details go to the log; the rest of IDDM keeps running.

## Uninstall

1. Run `IDDM.exe --uninstall` (from the Run box, Win+R). It removes the browser registration and the startup entry.
2. Delete `IDDM.exe`, the Start menu and desktop shortcuts, and the folder `%LOCALAPPDATA%\IDDM` (tools, settings, download list).
3. Remove the extension in `chrome://extensions`.

## Privacy

IDDM has no accounts and no telemetry. It only connects to the sites you download from, and to GitHub to fetch yt-dlp, ffmpeg and Deno the first time you use YouTube support (after that, yt-dlp updates itself from GitHub every few days). Logs stay on your PC, and they and the diagnostic report never contain cookies or the parts of links after `?`. The local API on `127.0.0.1:47213` only accepts the IDDM window and the IDDM extension; other websites are refused.

## Development

The program is Go with no dependencies outside the standard library; the window is HTML/JS served by the program and shown in an Edge/Chrome app window. It builds on Windows, macOS or Linux (the Windows build is cross-compiled); the macOS/Linux build is only for development.

Needs Go 1.23+ and Node.js 20+.

```
npm install           # Puppeteer + Chrome for Testing (only for the end-to-end test)
npm test              # HLS parser unit tests (JS) + engine tests (Go)
npm run test:e2e      # builds the app, loads the extension in a real browser, checks the whole flow
npm run build:win     # builds dist/IDDM.exe
npm run zip           # packs dist/IDDM.exe, README.md and extension/ into IDDM-windows.zip
```

The end-to-end test uses `IDDM_HOME`, `IDDM_NO_WINDOW` and `IDDM_MANIFEST_DIR` so it never touches your real settings or browsers. Port 47213 must be free (quit a running IDDM first).

GitHub Actions runs the unit tests on Linux and Windows for every push and pull request.

**Releasing:** set the same version in `app/main.go` (`Version`), `extension/manifest.json` and `package.json`, add a section to `CHANGELOG.md`, then push a tag such as `v2.0.5`. The release workflow checks the versions match, runs the tests, builds `IDDM.exe`, packs `IDDM-windows.zip`, records a build attestation and publishes the GitHub release with the changelog section as notes. It then uploads the files to VirusTotal and adds the scan links to the notes; that step needs a free VirusTotal API key saved as the repository secret `VT_API_KEY` (`gh secret set VT_API_KEY`) and is skipped without it.


| Path | What it does |
|---|---|
| `app/main.go` | Start-up, single instance, self-registration with the browsers |
| `app/diag.go` | Logs, crash capture, the diagnostic report |
| `app/engine.go` | The download list, queue, settings, saving state |
| `app/httpdl.go` | Multi-connection HTTP downloads, resume, speed limit, proxy |
| `app/resume.go` | Reconnecting after errors, crash-safe progress, continuing expired links, Refresh address |
| `app/hls.go` | HLS streams: playlists, parallel parts, AES-128 decryption, joining |
| `app/ytdlp.go`, `app/tools.go` | yt-dlp runs, installing and updating yt-dlp, ffmpeg and Deno |
| `app/server.go` | The local API (127.0.0.1:47213) used by the window and the extension; blocks other websites |
| `app/native.go` | What the browser starts: launches IDDM if it is not running |
| `app/platform_*.go` | Windows specifics (registry, shortcuts, window, dialogs); the macOS/Linux file exists for development |
| `app/ui/` | The IDDM window |
| `app/rsrc_windows_amd64.syso` | The program icon for Windows |
| `extension/` | The companion extension: catching downloads, finding videos, the popup and the **Download video** button |
| `tests/` | JS unit tests and the end-to-end test; Go tests are in `app/engine_test.go` and `app/resume_test.go` |

## Contributing

Bug reports and pull requests are welcome; see [CONTRIBUTING.md](CONTRIBUTING.md). When reporting a problem, please attach the diagnostic report (Settings → Troubleshooting → Save report).

## License

[MIT](LICENSE). yt-dlp, ffmpeg and Deno are separate projects with their own licenses; IDDM downloads them on first use and does not ship them.
