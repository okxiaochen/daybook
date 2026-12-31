#!/bin/sh
# Starts Daybook as a hub in a container. Everything it keeps, settings
# included, is under $DAYBOOK_HOME, which should be a volume.
#
#   DAYBOOK_PUBLIC_URL   the https address it is reached at (required to be useful)
#   TZ                   the time zone its days are cut in, e.g. Asia/Shanghai
#   PORT                 the port to listen on inside the container; default 7788
#   DAYBOOK_NAME         what the hub calls itself; default: the app's name on Fly, or "hub"
#
# In an image built with AI=claude, one of these signs the AI command line in:
#   CLAUDE_CODE_OAUTH_TOKEN   what `claude setup-token` prints: your Claude plan
#   ANTHROPIC_API_KEY         an API key: billed to the API account, not to a plan.
#                             When both are set, Claude Code uses the key.
set -eu

# A volume arrives owned by root, and a file copied in later may be root's
# too. Hand over whatever is not ours yet, then go on as the unprivileged user
# the image made.
if [ "$(id -u)" = 0 ] && command -v su-exec > /dev/null; then
  find /data ! -user daybook -exec chown daybook {} +
  exec su-exec daybook "$0" "$@"
fi

mkdir -p "$DAYBOOK_HOME" "$HOME"
if [ ! -f "$DAYBOOK_HOME/config.json" ]; then
  # Reports are plain outlines until somebody writes them: a device that
  # lends its model (summarizer_device), or the AI command line of an image
  # built with AI=claude, which is switched on further down.
  # A container's own hostname is a row of digits, new with every machine.
  daybook init --role hub --host "${DAYBOOK_NAME:-${FLY_APP_NAME:-hub}}" \
    --no-schedule --no-skill --summarizer none > /dev/null
  # The binary is part of the image; a new version is a new image.
  daybook config set update_check off > /dev/null
fi
# Whatever is in front of a container is not this computer: nothing is let in
# for coming from localhost.
daybook config set listen public > /dev/null
if [ -n "${DAYBOOK_PUBLIC_URL:-}" ]; then
  daybook config set public_url "$DAYBOOK_PUBLIC_URL" > /dev/null
fi
if [ -n "${TZ:-}" ]; then
  daybook config set timezone "$TZ" > /dev/null
fi
# The AI command line of the image. The first time it is here together with
# something to sign in with, the hub starts writing for itself; from then on
# the setting is yours, and a start does not touch it again. When the image
# no longer has it, the hub goes back to plain outlines instead of failing on
# a command that is not there.
mark="$DAYBOOK_HOME/.ai-in-image"
if command -v claude > /dev/null 2>&1; then
  with=""
  if [ -n "${ANTHROPIC_API_KEY:-}" ]; then
    with="an API key (billed to the API account, not to a plan)"
  elif [ -n "${CLAUDE_CODE_OAUTH_TOKEN:-}" ]; then
    with="the token of your Claude plan"
  fi
  if [ -n "$with" ] && [ ! -f "$mark" ]; then
    if [ "$(daybook config get summarizer_cmd)" = none ]; then
      daybook config reset summarizer_cmd > /dev/null
      daybook config reset review_cmd > /dev/null
    fi
    : > "$mark"
  fi
  if [ -n "$with" ]; then
    echo "AI: $(claude --version 2> /dev/null || echo claude), signed in with $with. Try it: daybook doctor --model"
  else
    echo "AI: the image has claude and nothing to sign in with. On a computer where you are logged in, run \`claude setup-token\`, then give this container CLAUDE_CODE_OAUTH_TOKEN (on Fly: fly secrets set CLAUDE_CODE_OAUTH_TOKEN=...)."
  fi
elif [ -f "$mark" ]; then
  case "$(daybook config get summarizer_cmd)" in
    claude\ *) daybook config set summarizer_cmd none > /dev/null ;;
  esac
  case "$(daybook config get review_cmd)" in
    claude\ *) daybook config set review_cmd "" > /dev/null ;;
  esac
  rm -f "$mark"
fi
echo "Daybook $(daybook --version). The link that signs a browser in: run \`daybook access\` in this container."
exec daybook serve --port "${PORT:-7788}"
