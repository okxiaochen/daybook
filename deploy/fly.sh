#!/bin/sh
# Puts a Daybook hub on Fly.io, in your own account: one small machine that
# stays on, and a volume that holds everything, 1 GB to begin with. Fly gives
# it an HTTPS address, so nothing else is needed in front.
#
#   deploy/fly.sh <name> [region]
#
# <name> becomes the address, https://<name>.fly.dev, so it has to be free on
# all of Fly. [region] is one of `fly platform regions`; sjc when left out.
# Run it from a copy of this repository, after `fly auth login`. Run it again
# from a newer copy to move the hub to that version: the data stays.
#
#   DAYBOOK_TZ       the time zone the days are cut in; this computer's when unset
#   FLY_ORG          the Fly organization to put it in; personal when unset
#   DAYBOOK_AI       claude: put the Claude Code command line in the image, so
#                    the hub writes the reports itself, signed in with your
#                    own Claude plan. none: leave it out. Unset: claude when
#                    the hub was given a token to sign in with, else none.
#   DAYBOOK_CLAUDE_VERSION   the version of Claude Code to put in; unset, the
#                    one this Daybook was tried against (see the Dockerfile).
#                    latest: the newest. A hub that stopped writing after
#                    this is set goes back by deploying without it.
#   DAYBOOK_MEMORY   the machine's memory in MB: 256 without an AI command
#                    line, 512 with one (and 1 GB of swap for its peaks).
#                    Memory is most of what the machine costs; raise it when
#                    writing fails for want of it.
#   DAYBOOK_DISK_GB  the size of the volume in GB, 1 to 500; 1 for a new hub
#                    when unset. Name a larger number at any later run to
#                    make the volume that large, for more photos and videos:
#                    the data stays, and the hub's own limit on files is
#                    raised to match. A volume only grows; it cannot be made
#                    smaller again. Fly charges for its size, used or not.
#   DAYBOOK_DOMAIN   a name of your own for it, e.g. daybook.example.com: Fly
#                    is asked for its certificate, the hub hands out its
#                    links at that name, and the DNS records to make at your
#                    provider are printed. Give it before you sign in with a
#                    passkey: a passkey belongs to the name it was made at.
#                    Unset, the hub keeps the name it has.
#
# With DAYBOOK_AI=claude the hub needs something to sign in with, once:
#   claude setup-token                                   # on a computer where you are logged in
#   fly secrets set CLAUDE_CODE_OAUTH_TOKEN=... --app <name>
#
# Taking it down again, data included:  fly apps destroy <name>
set -eu

say() { printf '%s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

case "${1:-}" in
  "" | -h | --help) sed -n '2,38p' "$0" | sed 's/^# \{0,1\}//'; [ -n "${1:-}" ] && exit 0 || exit 2 ;;
esac
name=$1
region=${2:-}
say "$name" | grep -Eq '^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$' || die "\"$name\" cannot be an address: lower-case letters, digits and hyphens only"

cd "$(dirname "$0")/.."
[ -f deploy/Dockerfile ] && [ -f go.mod ] || die "run this from a copy of the Daybook repository"

fly=$(command -v fly || command -v flyctl || true)
[ -n "$fly" ] || die "the Fly command line is not installed: https://fly.io/docs/flyctl/install/"
"$fly" auth whoami > /dev/null 2>&1 || die "not signed in to Fly: run \`fly auth login\` first"

tz=${DAYBOOK_TZ:-}
[ -n "$tz" ] || tz=$(readlink /etc/localtime 2> /dev/null | sed -n 's|.*/zoneinfo/||p')
[ -n "$tz" ] || tz=$(cat /etc/timezone 2> /dev/null || true)
[ -n "$tz" ] || tz=UTC

domain=${DAYBOOK_DOMAIN:-}
if [ -n "$domain" ]; then
  say "$domain" | grep -Eq '^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$' ||
    die "DAYBOOK_DOMAIN is a name like daybook.example.com, without https:// or a path, not \"$domain\""
fi

disk=${DAYBOOK_DISK_GB:-}
if [ -n "$disk" ]; then
  say "$disk" | grep -Eq '^[1-9][0-9]{0,2}$' && [ "$disk" -le 500 ] ||
    die "DAYBOOK_DISK_GB is a whole number of gigabytes from 1 to 500, not \"$disk\""
fi

version=$(git describe --tags --always --dirty 2> /dev/null | sed 's/^v//' || true)
[ -n "$version" ] || version=0.0.0-fly

ai=${DAYBOOK_AI:-}
case "$ai" in "" | none | claude) ;; *) die "DAYBOOK_AI is claude or none, not \"$ai\"" ;; esac
signed_in=
existing=
if "$fly" status --app "$name" > /dev/null 2>&1; then
  existing=yes
  # It is there already: this is a move to a new version. It stays where its
  # volume is, whatever region was or was not named this time.
  volumes=$("$fly" volumes list --app "$name" --json 2> /dev/null | tr -d ' \n')
  there=$(say "$volumes" | sed -n 's/.*"region":"\([a-z0-9]*\)".*/\1/p')
  [ -z "$there" ] || region=$there
  if [ -n "$disk" ]; then
    volume=$(say "$volumes" | sed -n 's/.*"id":"\(vol_[a-z0-9]*\)".*/\1/p')
    has=$(say "$volumes" | sed -n 's/.*"size_gb":\([0-9][0-9]*\).*/\1/p')
    [ -n "$volume" ] && [ -n "$has" ] || die "could not read how large $name's volume is: see \`fly volumes list --app $name\`"
    if [ "$disk" -gt "$has" ]; then
      say "Making the volume $disk GB; it is $has GB. A volume only grows: it cannot be made smaller again."
      "$fly" volumes extend "$volume" --size "$disk" --app "$name" --yes || die "Fly did not make the volume larger."
    elif [ "$disk" -lt "$has" ]; then
      say "The volume is $has GB already, and a volume cannot be made smaller: it stays $has GB."
      disk=$has
    fi
  fi
  # Only the names of its secrets are read, never what they hold. A hub that
  # was given something to sign an AI command line in with keeps having one.
  if "$fly" secrets list --app "$name" 2> /dev/null | grep -Eq '(^|[^A-Z_])(CLAUDE_CODE_OAUTH_TOKEN|ANTHROPIC_API_KEY)([^A-Z_]|$)'; then
    signed_in=yes
    [ -n "$ai" ] || ai=claude
  fi
  say "Moving https://$name.fly.dev to Daybook $version."
else
  say "Making $name in your Fly account."
  "$fly" apps create "$name" --org "${FLY_ORG:-personal}" ||
    die "Fly did not make \"$name\". The name has to be free on all of Fly: try another."
fi
region=${region:-sjc}
ai=${ai:-none}

# Where it is reached: a name of your own when one is given, Fly's address
# for a new hub, and for a hub that is there already whatever it has, which
# is in its settings on the volume and is left alone.
address=
if [ -n "$domain" ] && [ "$domain" != "$name.fly.dev" ]; then
  address=https://$domain
elif [ -n "$domain" ] || [ -z "$existing" ]; then
  address=https://$name.fly.dev
  domain=
fi

# An AI command line is a far larger program than Daybook: it gets a machine
# with room for it, and swap for the moments it wants more.
memory=${DAYBOOK_MEMORY:-256}
config=deploy/fly.toml
if [ "$ai" = claude ]; then
  memory=${DAYBOOK_MEMORY:-512}
fi
say "$memory" | grep -Eq '^[0-9]+$' || die "DAYBOOK_MEMORY is a number of megabytes, not \"$memory\""
if [ "$ai" = claude ] || [ "$memory" != 256 ] || [ -n "$disk" ]; then
  config=deploy/.fly.generated.toml
  trap 'rm -f deploy/.fly.generated.toml' EXIT
  {
    # Swap has to come before the first table, or Fly reads it as part of one.
    [ "$ai" != claude ] || say "swap_size_mb = 1024"
    # The size named here is used only when the volume is first made.
    sed -e "s/^  memory = \"256mb\"/  memory = \"${memory}mb\"/" -e "s/^  initial_size = \"1gb\"/  initial_size = \"${disk:-1}gb\"/" deploy/fly.toml
  } > "$config"
  if [ "$ai" = claude ] || [ "$memory" != 256 ]; then
    say "The machine gets $memory MB of memory$([ "$ai" != claude ] || printf ', and Claude Code is put in the image').  Prices: https://fly.io/docs/about/pricing/"
  fi
  if [ -n "$disk" ]; then
    say "The volume is $disk GB: \$$(printf '%d.%02d' $((disk * 15 / 100)) $((disk * 15 % 100))) a month at Fly's \$0.15 a GB, used or not.  Prices: https://fly.io/docs/about/pricing/"
  fi
fi

"$fly" deploy . --app "$name" --config "$config" --dockerfile deploy/Dockerfile \
  --primary-region "$region" --ha=false --yes \
  --build-arg "VERSION=$version" --build-arg "AI=$ai" ${DAYBOOK_CLAUDE_VERSION:+--build-arg "CLAUDE_VERSION=$DAYBOOK_CLAUDE_VERSION"} \
  ${address:+--env "DAYBOOK_PUBLIC_URL=$address"} --env "TZ=$tz"

if [ -n "$disk" ]; then
  # Daybook keeps its own count of what files may take, 1024 MB unless told
  # otherwise: it follows the volume, or the room just bought stays unused.
  if "$fly" ssh console --app "$name" -C "daybook config set attachments_max_mb $((disk * 1024))" > /dev/null 2>&1 < /dev/null; then
    say "The files of briefs and the journal may take up to $((disk * 1024)) MB now; the hub keeps 100 MB of the volume free for its own writing."
  else
    say "(The hub's own limit on files was not raised. Once it is up:"
    say "   fly ssh console --app $name -C \"daybook config set attachments_max_mb $((disk * 1024))\")"
  fi
fi

if [ -n "$domain" ]; then
  say
  say "Asking Fly for the certificate of $domain. The records it names below are"
  say "to be made where the DNS of $domain is kept. On Cloudflare leave them"
  say "\"DNS only\" (the grey cloud): Fly then proves the name is yours and serves"
  say "its certificate by itself."
  say
  "$fly" certs add "$domain" --app "$name" || "$fly" certs setup "$domain" --app "$name" ||
    say "(Fly did not take the name. See: fly certs list --app $name)"
  say
  say "Once the records are there, to see the certificate issued:"
  say "  fly certs check $domain --app $name"
fi

say
if [ -n "$address" ]; then
  say "Daybook $version is at $address, with its days cut in $tz."
else
  say "Daybook $version is at the address it had, with its days cut in $tz."
fi
say "The link below signs a browser in. Open it once on each device of yours,"
say "and keep it to yourself: whoever has it is let in."
say
"$fly" ssh console --app "$name" -C "daybook access" ||
  say "(That did not connect. Ask again with: fly ssh console --app $name -C \"daybook access\")"

# A hub that writes for itself is asked one word after every deploy, so that
# a model that no longer answers is found now and not by tomorrow's report.
if [ "$ai" = claude ] && [ -n "$signed_in" ]; then
  say
  say "Asking the hub's model one word, to see that it still answers:"
  out=$("$fly" ssh console --app "$name" -C "daybook doctor --model" < /dev/null 2>&1 || true)
  line=$(say "$out" | grep -E '^(ok|off|PROBLEM) +summarizer' | head -1)
  case "$line" in
    ok*) say "  $line" ;;
    "") say "(That did not connect. Ask with: fly ssh console --app $name -C \"daybook doctor --model\")" ;;
    *)
      say "$out" | grep -A 1 -E '^(ok|off|PROBLEM) +summarizer' | sed 's/^/  /'
      say "It did not answer. Until it does, reports are plain outlines; the status page shows the same."
      say "docs/self-hosting.md, \"Letting the hub write for itself\", says what to try."
      ;;
  esac
fi

if [ "$ai" = claude ] && [ -z "$signed_in" ]; then
  say
  say "The image has Claude Code, and nothing to sign it in with yet. Once:"
  say "  claude setup-token        # on a computer where you are logged in to Claude; it prints a token"
  say "  fly secrets set CLAUDE_CODE_OAUTH_TOKEN=<the token> --app $name"
  say "The hub restarts with it and writes the reports itself from then on."
  say "Check it with: fly ssh console --app $name -C \"daybook doctor --model\""
fi
