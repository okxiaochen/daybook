#!/bin/sh
# The `daybook` command inside the image. The data belongs to the user
# `daybook`, and `docker exec` and `fly ssh console` arrive as root: a command
# run as root would leave files the server can read but no longer add to. So
# root steps down first, and every command writes as the same user.
export DAYBOOK_HOME="${DAYBOOK_HOME:-/data/daybook}" DAYBOOK_WRAPPER=/usr/local/bin/daybook
if [ "$(id -u)" = 0 ]; then
  exec su-exec daybook /usr/local/libexec/daybook "$@"
fi
exec /usr/local/libexec/daybook "$@"
