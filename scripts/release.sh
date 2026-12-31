#!/bin/sh
# Builds, signs and publishes a release.
#
#   scripts/release.sh 0.2.0            build and sign into build/release/0.2.0
#   scripts/release.sh 0.2.0 --publish  also tag v0.2.0, push it, and create
#                                       the GitHub release with the files
#   scripts/release.sh 0.2.0-beta.1 --publish
#                                       the same as a beta: a GitHub prerelease,
#                                       offered only to update_channel beta
#
# The version needs a section in CHANGELOG.md, which opens the release notes.
# A beta uses the section of the version it leads to, headed "unreleased"
# until the final release puts the date there.
#
# Needs the signing key made by `swift scripts/sign-release.swift keygen`
# (~/.config/daybook/release-key), and for --publish a clean, pushed tree and
# a logged-in `gh`. Installed copies find the release through GitHub's
# "latest release", so publishing is what makes them offer the update.
set -eu

version=${1:-}
publish=${2:-}
# Strict, because a beta mistaken for a release would reach everyone.
if ! printf '%s\n' "$version" | grep -Eqx '[0-9]+\.[0-9]+\.[0-9]+(-beta\.[1-9][0-9]*)?'; then
  echo "usage: scripts/release.sh <major.minor.patch>[-beta.<n>] [--publish]" >&2; exit 2
fi
final=${version%%-*}

cd "$(dirname "$0")/.."
out="build/release/$version"

# The changelog section of this version, without its heading.
changes=$(awk -v v="$final" '/^## /{on=($2==v); next} /^Earlier versions are/{on=0} on' CHANGELOG.md)

if [ "$publish" = "--publish" ]; then
  [ -n "$(printf %s "$changes" | tr -d '[:space:]')" ] || { echo "CHANGELOG.md has no section for $final; write it first." >&2; exit 1; }
  if [ "$version" = "$final" ] && grep -Eq "^## $final .*unreleased" CHANGELOG.md; then
    echo "CHANGELOG.md still calls $final unreleased; put the date there." >&2; exit 1
  fi
  [ -z "$(git status --porcelain)" ] || { echo "Commit or stash your changes first." >&2; exit 1; }
  if git rev-parse -q --verify "refs/tags/v$version" >/dev/null; then
    echo "Tag v$version already exists." >&2; exit 1
  fi
fi

mkdir -p "$out"
make release VERSION="$version" OUT="$out"

got=$("$out/daybook-darwin-$(uname -m | sed 's/x86_64/amd64/')" --version)
[ "$got" = "$version" ] || { echo "Built binary says $got, expected $version." >&2; exit 1; }

files=""
for f in "$out/Daybook-$version-macOS.zip" "$out/daybook-$version-macos-arm64.tar.gz" "$out/daybook-$version-macos-amd64.tar.gz" \
  "$out/daybook-$version-linux-arm64.tar.gz" "$out/daybook-$version-linux-amd64.tar.gz"; do
  swift scripts/sign-release.swift sign "$f"
  files="$files $f $f.sig"
done
echo "Signed:"; ls -lh $files

if [ "$publish" != "--publish" ]; then
  echo "Not published. Run again with --publish to tag and upload."
  exit 0
fi

# Pull requests are listed since the last stable version, betas or not.
since=$(git tag -l 'v*' --sort=-v:refname | grep -v '[-]' | head -1)
if [ "$version" = "$final" ]; then kind="--latest"; else kind="--prerelease --latest=false"; fi
git tag -a "v$version" -m "Daybook $version"
git push origin "v$version"
# shellcheck disable=SC2086
gh release create "v$version" $files install.sh --title "Daybook $version" --notes "$changes" --generate-notes --notes-start-tag "$since" $kind
echo "Published v$version ($kind)."
