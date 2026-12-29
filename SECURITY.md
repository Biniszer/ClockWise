# Security policy

## Reporting a vulnerability

Please do not report security vulnerabilities through public issues.

Use GitHub private vulnerability reporting instead:

1. Open the repository `Biniszer/ClockWise` on GitHub.
2. Go to the Security tab.
3. Click "Report a vulnerability".

Include in your report:

- a description of the vulnerability,
- steps to reproduce it,
- the affected version (`X.Y.Z` or commit hash).

We aim to respond within 7 days.

## Supported versions

Only the newest `X.Y` release is supported. Security fixes ship as `X.Y.Z`. Until the first release, only `main` is supported.

## Verifying a release

`deploy:install` refuses a release without a valid signature of our release workflow. To check one by hand:

```sh
deploy/release-verify.sh X.Y.Z
```
