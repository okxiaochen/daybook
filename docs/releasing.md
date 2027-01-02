# Publishing a release

To publish: `scripts/release.sh 0.2.0` builds and signs the app and the
archives into `build/release/0.2.0`; add `--publish` to tag and create the
GitHub release. Publishing needs a section for the version in `CHANGELOG.md`,
in Chinese and English, which opens the release notes. `0.2.0-beta.1` publishes
a beta from the section for `0.2.0`; only machines on the beta channel see it.
The signing key is `~/.config/daybook/release-key`, made once
with `swift scripts/sign-release.swift keygen`; its public half is pinned in
`update.go`. Losing it means installed copies can no longer be updated in
place, so keep a copy somewhere safe.
