# Changelog

All notable changes to IDDM. Versions follow [semantic versioning](https://semver.org/).

## [2.0.5] - 2026-12-14

### Added
- Release files come with a **build attestation**: GitHub's signed proof that they were built by this repository's release workflow from the release's public source code. Check it with `gh attestation verify IDDM-windows.zip --repo Moouren/iddm`.
- Each release is scanned with VirusTotal, with links in the release notes.
- The code is checked by CodeQL security scanning on every change.
- `SECURITY.md`: how to report a security problem privately, and how IDDM protects you.

### Security
- Download folders must be full paths; the browser extension can no longer choose a folder (its downloads always go to the folder from Settings).
- Line breaks inside file names, links or server messages can no longer fake extra entries in IDDM's log.
- Tool archives (yt-dlp, ffmpeg, Deno) are refused entries that point outside their folder.

## [2.0.4] - 2026-12-14

### Added
- A small **×** on the **Download video** button over videos. It hides the button on that page until the page is reloaded.

## [2.0.3] - 2026-12-08

### Added
- IDDM remembers the **page** each download came from (where the link or **Download video** was clicked) and shows it in the details panel.
- **Refresh download address → Open the page**: IDDM reopens that page; click the download there again and the old download continues with the new link instead of a new entry appearing. Works for HLS video streams too.
- **Open download page** in the right-click menu.

### Changed
- Refresh download address is now a dialog instead of a plain prompt. A new link is checked before it is used: same size for files, same number of pieces for streams.
- HLS: a new link with a fresh token keeps the chosen quality.

### Fixed
- An HLS stream whose link now leads to another video is refused instead of mixing pieces of two videos.

## [2.0.2] - 2026-12-07

### Added
- **Resume in any case.** Connection drops, network outages and server time-outs never fail a download: IDDM waits and reconnects by itself (every 2 to 20 seconds, for as long as it takes) and continues where it stopped. **Resume** during the wait reconnects immediately.
- One broken connection no longer stops the others; if the server refuses extra connections (429/503), IDDM continues with fewer.
- Crash-safe progress: data is flushed to disk every few seconds and only flushed data counts as done, so a crash or power cut never leaves a damaged file.
- Unfinished downloads continue when IDDM starts again (setting, on by default).
- Expired links (401/403/410): clicking the download on the website again continues the old download (same name and size). **Refresh download address** gives a download a new link after checking it is the same file.
- yt-dlp downloads retry network errors and wait out connection problems.

### Fixed
- A network login or firewall page answering instead of the server no longer makes a download start over from zero.

## [2.0.1]

### Added
- Logs in `%LOCALAPPDATA%\IDDM\logs` (rotated at 5 MB), crash capture, and a notice in the window after a crash.
- Diagnostic report (Settings → Troubleshooting): versions, settings, unfinished downloads, latest crash and the recent log. It never contains cookies or link query strings.
- Extension debug log (popup → Browser settings → Copy debug info).
- A bug in one download only fails that download.

## [2.0.0]

### Added
- IDDM is a standalone Windows program (`IDDM.exe`) with its own download engine and window. The browser extension only hands downloads over.
- Multi-connection downloads with dynamic splitting, queue, speed limit, categories, and an IDM-style window.
- HLS stream downloads (including AES-128), MP4/WebM grabbing, and YouTube and 1000+ sites through yt-dlp (installed on first use).
- No installer: IDDM registers itself with Chrome, Edge and Brave, and adds Start menu and desktop shortcuts on first run.
