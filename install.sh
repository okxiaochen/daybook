#!/bin/sh
# Installs Daybook on this Mac and sets it up. Asks nothing.
#
# From the network (downloads the newest release):
#
#   curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh
#
# From an unpacked release archive:
#
#   tar xzf daybook-macos-arm64.tar.gz && sh daybook-macos-arm64/install.sh
#
# Options (after `sh -s --` when piping):
#   --cli       command-line tool only, no menu bar app
#   --beta      the newest version including betas, and keep receiving betas
#   --no-init   copy the files without running `daybook init`
#
# Linux machines are not installed this way: run `daybook remote add user@host`
# on the Mac, which copies the collector over ssh and sets it up.
set -eu

repo=${DAYBOOK_REPO:-okxiaochen/daybook}
bin="$HOME/.local/bin"
lib="$HOME/.local/libexec/daybook"
cli=0
beta=0
init=1
for a in "$@"; do
  case "$a" in
    --cli) cli=1 ;;
    --beta) beta=1 ;;
    --no-init) init=0 ;;
    *) echo "install.sh: unknown option $a" >&2; exit 2 ;;
  esac
done

if [ "$(uname -s)" != "Darwin" ]; then
  echo "Daybook is installed on a Mac. To add this machine, run on the Mac:" >&2
  echo "  daybook remote add $(id -un)@$(hostname)" >&2
  exit 1
fi

here=$(cd "$(dirname "$0")" 2>/dev/null && pwd || pwd)
tmp=""
cleanup() { [ -n "$tmp" ] && rm -r "$tmp"; return 0; }
trap cleanup EXIT

on_path() {
  case ":$PATH:" in
    *":$bin:"*) ;;
    *)
      rc="$HOME/.zshrc"
      [ "$(basename "${SHELL:-zsh}")" = "bash" ] && rc="$HOME/.bash_profile"
      if ! grep -qs '\.local/bin' "$rc"; then
        printf '\n# Added by Daybook\nexport PATH="$HOME/.local/bin:$PATH"\n' >> "$rc"
        echo "Added $bin to PATH in $rc (open a new terminal to pick it up)."
      fi
      PATH="$bin:$PATH"
      export PATH
      ;;
  esac
}

# Copies the tool out of an unpacked archive.
install_cli() {
  mkdir -p "$bin" "$lib"
  # Replace a link left by the app rather than writing through it.
  [ -L "$bin/daybook" ] && rm "$bin/daybook"
  cp "$1/daybook" "$bin/daybook"
  chmod +x "$bin/daybook"
  # The Linux collectors: `daybook remote add` copies the right one to a remote.
  for f in "$1"/daybook-linux-*; do
    [ -f "$f" ] && cp "$f" "$lib/"
  done
  # A browser download or AirDrop marks files as quarantined, and macOS then
  # refuses to run an unsigned command-line tool.
  xattr -d com.apple.quarantine "$bin/daybook" 2>/dev/null || true
}

if [ -f "$here/daybook" ] && [ -f "$here/daybook-linux-amd64" ]; then
  # Run from inside an unpacked archive.
  install_cli "$here"
else
  # "latest" leaves betas out; the list has them, newest first.
  feed="releases/latest"
  [ "$beta" = 1 ] && feed="releases?per_page=1"
  tag=$(curl -fsSL "https://api.github.com/repos/$repo/$feed" |
    sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1)
  [ -n "$tag" ] || { echo "Could not find the newest release of $repo." >&2; exit 1; }
  version=${tag#v}
  base="https://github.com/$repo/releases/download/$tag"
  tmp=$(mktemp -d)

  if [ "$cli" = 1 ]; then
    arch=$(uname -m | sed 's/x86_64/amd64/')
    echo "Downloading Daybook ${version} (command-line tool)..."
    curl -fsSL -o "$tmp/daybook.tar.gz" "$base/daybook-$version-macos-$arch.tar.gz"
    tar -xzf "$tmp/daybook.tar.gz" -C "$tmp"
    install_cli "$tmp/daybook-macos-$arch"
  else
    app="/Applications/Daybook.app"
    echo "Downloading Daybook ${version}..."
    curl -fsSL -o "$tmp/Daybook.zip" "$base/Daybook-$version-macOS.zip"
    ditto -x -k "$tmp/Daybook.zip" "$tmp"
    [ -x "$tmp/Daybook.app/Contents/Resources/daybook" ] || { echo "The download is not a Daybook app." >&2; exit 1; }
    if [ -d "$app" ]; then
      osascript -e 'quit app id "com.daybook.menubar"' 2>/dev/null || true
      mv "$app" "$tmp/Daybook-old.app"
    fi
    mv "$tmp/Daybook.app" "$app"
    # Make Finder and Spotlight show the new icon rather than a cached one.
    touch "$app"
    /System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -f "$app" 2>/dev/null || true
    mkdir -p "$bin"
    ln -sf "$app/Contents/Resources/daybook" "$bin/daybook"
  fi
fi

on_path
echo "Installed Daybook $("$bin/daybook" --version)"
if [ "$init" = 1 ]; then
  "$bin/daybook" init
  [ "$beta" = 1 ] && "$bin/daybook" config set update_channel beta
  [ "$cli" = 0 ] && [ -d /Applications/Daybook.app ] && [ -n "$tmp" ] && open /Applications/Daybook.app
  echo "Next: daybook doctor   (lists anything that still needs attention, with the fix)"
fi
