#!/bin/sh
# Installs Daybook on this machine and sets it up. Asks nothing.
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
#   --cli       on a Mac: command-line tool only, no menu bar app
#   --hub       on Linux: set this machine up as the hub, a server that keeps
#               everything and serves the page (docs/self-hosting.md)
#   --beta      the newest version including betas, and keep receiving betas
#   --no-init   copy the files without running `daybook init`
#
# On a Mac this sets up a hub. On Linux it sets up a collector unless --hub
# is given; a collector sends to a hub once `daybook join` was run on it. A
# Mac hub can also install a Linux collector over ssh by itself:
# `daybook remote add user@host`.
set -eu

repo=${DAYBOOK_REPO:-okxiaochen/daybook}
bin="$HOME/.local/bin"
lib="$HOME/.local/libexec/daybook"
cli=0
hub=0
beta=0
init=1
for a in "$@"; do
  case "$a" in
    --cli) cli=1 ;;
    --hub) hub=1 ;;
    --beta) beta=1 ;;
    --no-init) init=0 ;;
    *) echo "install.sh: unknown option $a" >&2; exit 2 ;;
  esac
done

os=$(uname -s)
case "$os" in
  Darwin | Linux) ;;
  *)
    echo "Daybook runs on macOS and Linux, not on $os." >&2
    exit 1
    ;;
esac
if [ "$hub" = 1 ] && [ "$os" = Darwin ]; then
  echo "install.sh: a Mac is set up as a hub already; --hub is for Linux." >&2
  exit 2
fi

here=$(cd "$(dirname "$0")" 2>/dev/null && pwd || pwd)
tmp=""
cleanup() { [ -n "$tmp" ] && rm -r "$tmp"; return 0; }
trap cleanup EXIT

# newest_tag prints the tag of the newest release; "latest" leaves betas out,
# the list has them, newest first.
newest_tag() {
  feed="releases/latest"
  [ "$beta" = 1 ] && feed="releases?per_page=1"
  curl -fsSL "https://api.github.com/repos/$repo/$feed" |
    sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1
}

# ---- Linux: one binary, kept running by systemd ----
if [ "$os" = Linux ]; then
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *)
      echo "There is no Daybook for $(uname -m); it is built for x86_64 and arm64." >&2
      exit 1
      ;;
  esac
  mkdir -p "$bin"
  if [ "$(basename "$0")" = install.sh ] && [ -f "$here/daybook" ]; then
    # Run from inside an unpacked archive.
    src="$here/daybook"
  else
    tag=$(newest_tag)
    [ -n "$tag" ] || { echo "Could not find the newest release of $repo." >&2; exit 1; }
    version=${tag#v}
    tmp=$(mktemp -d)
    echo "Downloading Daybook ${version}..."
    curl -fsSL -o "$tmp/daybook.tar.gz" "https://github.com/$repo/releases/download/$tag/daybook-$version-linux-$arch.tar.gz" || {
      echo "Release $version has no archive for Linux ($arch)." >&2
      exit 1
    }
    tar -xzf "$tmp/daybook.tar.gz" -C "$tmp"
    src="$tmp/daybook-linux-$arch/daybook"
  fi
  # Written beside and moved into place, so that a running copy is replaced
  # in one step rather than overwritten while it runs.
  cp "$src" "$bin/daybook.new"
  chmod +x "$bin/daybook.new"
  mv -f "$bin/daybook.new" "$bin/daybook"
  case ":$PATH:" in
    *":$bin:"*) ;;
    *)
      case "$(basename "${SHELL:-sh}")" in
        bash) rc="$HOME/.bashrc" ;;
        zsh) rc="$HOME/.zshrc" ;;
        *) rc="$HOME/.profile" ;;
      esac
      if ! grep -qs '\.local/bin' "$rc"; then
        printf '\n# Added by Daybook\nexport PATH="$HOME/.local/bin:$PATH"\n' >> "$rc"
        echo "Added $bin to PATH in $rc (open a new terminal to pick it up)."
      fi
      PATH="$bin:$PATH"
      export PATH
      ;;
  esac
  echo "Installed Daybook $("$bin/daybook" --version)"
  if [ "$init" = 1 ]; then
    if [ "$hub" = 1 ]; then
      "$bin/daybook" init --role hub
    else
      "$bin/daybook" init
      echo "Next: on the hub, \`daybook device add <name>\` prints the command that joins this machine."
    fi
    [ "$beta" = 1 ] && "$bin/daybook" config set update_channel beta
  fi
  exit 0
fi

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
  tag=$(newest_tag)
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
