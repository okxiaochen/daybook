# A Daybook hub in a container: one static binary, its data on a volume.
#   docker build -f deploy/Dockerfile --build-arg VERSION=0.1.26 -t daybook .
#   docker build -f deploy/Dockerfile --build-arg AI=claude -t daybook .     # with an AI command line in it
#   docker build -f deploy/Dockerfile --build-arg AI=claude --build-arg CLAUDE_VERSION=latest -t daybook .
# docs/self-hosting.md says how to run it.
FROM golang:1.24 AS build
ARG VERSION=0.0.0-container
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -ldflags "-s -w -X main.Version=${VERSION}" -o /daybook .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata su-exec \
 && adduser -D -H -h /data/home daybook && mkdir -p /data
# --build-arg AI=claude adds Anthropic's Claude Code command line, from its
# signed package repository, so that a hub on a server can write the reports
# itself. It signs in with what the container is given: see entrypoint.sh.
#
# CLAUDE_VERSION is the version Daybook's own commands were written against.
# It is fixed here, and not whatever is newest on the day of a build, because
# how `claude -p` behaves is not Daybook's to decide: Claude Code's
# documentation says its bare mode, which reads no plan token, will become
# the default for -p in some release. A hub must not stop writing because it
# was deployed again. The number moves with a Daybook release that was tried
# against it; CLAUDE_VERSION=latest takes the newest, at your own risk.
ARG AI=none
ARG CLAUDE_VERSION=2.1.352-r1
RUN case "$AI" in \
      none) ;; \
      claude) wget -q -O /etc/apk/keys/claude-code.rsa.pub https://downloads.claude.ai/keys/claude-code.rsa.pub \
        && case "$CLAUDE_VERSION" in latest) pkg=claude-code ;; *) pkg="claude-code=$CLAUDE_VERSION" ;; esac \
        && apk add --no-cache --repository https://downloads.claude.ai/claude-code/apk/stable bash "$pkg" \
        && claude --version ;; \
      *) echo "AI is none or claude, not \"$AI\"" >&2; exit 1 ;; \
    esac
COPY --from=build /daybook /usr/local/libexec/daybook
COPY deploy/daybook.sh /usr/local/bin/daybook
COPY deploy/entrypoint.sh /usr/local/bin/daybook-entrypoint
ENV DAYBOOK_HOME=/data/daybook HOME=/data/home
VOLUME /data
EXPOSE 7788
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s \
  CMD wget -q -O /dev/null "http://127.0.0.1:${PORT:-7788}/healthz" || exit 1
ENTRYPOINT ["daybook-entrypoint"]
