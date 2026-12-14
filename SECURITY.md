# Security policy

## Reporting a vulnerability

Please **do not open a public issue** for security problems. Report them privately instead: on GitHub, go to the repository's **Security** tab and choose **Report a vulnerability**. Include what you found, how to reproduce it, and which IDDM version you used. You'll get a reply as soon as possible, and the fix will be credited to you unless you prefer otherwise.

## Supported versions

Only the [latest release](https://github.com/Moouren/iddm/releases/latest) gets security fixes. Please update before reporting.

## What counts

Examples of problems worth reporting:

- A website being able to reach IDDM's local API (`127.0.0.1:47213`), add downloads, read the download list or change settings.
- Cookies, passwords or the secret parts of links (everything after `?`) ending up in the logs, the diagnostic report or the extension's debug log.
- Cookies being sent to a different site than the one they belong to.
- Files written outside the chosen download folder, or a download name that can overwrite or run something.
- Anything that lets a page, a download or a server run code through IDDM, the extension or the tools IDDM installs (yt-dlp, ffmpeg, Deno).

## How IDDM protects you

- **The local API** only accepts requests addressed to `127.0.0.1:47213` from the IDDM window itself or from the IDDM extension's fixed ID. Requests from other websites are refused, and changes must be JSON (which a plain web form cannot send).
- **Cookies** from the browser are only sent to the site they came from (and its subdomains).
- **Logs and reports** never contain cookies or link query strings; a test checks this.
- **No telemetry.** IDDM only connects to the sites you download from and to GitHub for the YouTube tools.
- **Open source and built in public.** Every release is built by GitHub Actions from the tagged source code, with a build attestation (see below).

## Verifying a download

Each release includes `SHA256SUMS.txt` and a **build attestation**: GitHub's signed record that the files were built by this repository's release workflow from that release's source code. To check it, install the [GitHub CLI](https://cli.github.com/) and run:

```
gh attestation verify IDDM-windows.zip --repo Moouren/iddm
gh attestation verify IDDM.exe --repo Moouren/iddm
```

If it says `Verification succeeded`, the file is exactly what the public code builds to. The release notes also link to a VirusTotal scan of the files.
