# Contributing to IDDM

Thanks for helping. Bug reports, ideas and pull requests are all welcome.

Security problems: please report them privately as described in [SECURITY.md](SECURITY.md), not in a public issue.

## Reporting a bug

Open an issue and attach the diagnostic report: IDDM window → **Settings → Troubleshooting → Save report**. If the problem involves the browser, add the extension's log too (extension popup → **Browser settings → Copy debug info**). Neither contains cookies or the secret parts of links, but have a quick look before posting.

## Setting up

You need Go 1.23+ and Node.js 20+. Development works on Windows, macOS and Linux; the Windows program is cross-compiled.

```
npm install           # only needed for the end-to-end test (downloads Chrome for Testing)
npm test              # JS unit tests + Go engine tests
npm run test:e2e      # full flow in a real browser with the extension loaded
npm run build:win     # dist/IDDM.exe
```

To try the extension, load the `extension` folder in `chrome://extensions` with Developer mode on. Its ID is fixed by the `key` in `manifest.json`, and the program only trusts that ID.

## Ground rules

- **Standard library only** for the Go program. No new dependencies without a very good reason.
- **Never log or report cookies or link query strings.** Use `safeURL()` for links in logs. `TestReportHasNoSecrets` checks this.
- **Never throw away downloaded data by accident.** Anything that would make a download start over needs a clear reason and a test.
- Run `gofmt` and `go vet`, and keep `npm test` passing. Add a test for every bug fix and new behaviour (`app/*_test.go`, or `tests/e2e.mjs` for browser flows).
- Keep the window and the extension usable without explanations: short labels, and plain-language error messages that say what to do next.

## Pull requests

Keep them focused on one change, describe what it does and how you tested it, and add a line under a new version heading in `CHANGELOG.md`.
