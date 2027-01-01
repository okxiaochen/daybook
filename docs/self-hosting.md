# A hub on a server of your own

A hub on a Mac is as reachable as that Mac: with the lid closed, nothing
answers. Put the hub on a small Linux machine that stays on, and the briefs
open on your phone, agents can write, state is shared and the reports get
written whether or not any computer of yours is awake. The Mac becomes one
of the machines that send to it.

It is the same program and the same data folder. Nothing here is a
different edition. What each part does is in [hub.md](hub.md).

There are two ways there. The short one puts it on Fly.io, in an account of
your own, with one command. The other is any Linux machine, and is the
numbered steps below.

- [The short way: Fly.io](#the-short-way-flyio)
- [What you need](#what-you-need)
- [1. Install](#1-install)
- [2. HTTPS in front](#2-https-in-front)
- [3. Tell Daybook where it is](#3-tell-daybook-where-it-is)
- [4. Sign in](#4-sign-in)
- [5. Who writes the reports](#5-who-writes-the-reports)
- [6. Join your machines](#6-join-your-machines)
- [7. Connect agents](#7-connect-agents)
- [Moving a Daybook you already have](#moving-a-daybook-you-already-have)
- [Backups](#backups)
- [Updating](#updating)
- [In a container](#in-a-container)
- [When something is off](#when-something-is-off)

## The short way: Fly.io

[Fly.io](https://fly.io) runs a container and gives it an HTTPS address. The
hub is in your account there, on a machine and a disk that are yours alone;
no server of anybody else stands in between.

You need a Fly account, its command line with `fly auth login` done, and a
copy of this repository. Then:

```sh
deploy/fly.sh my-daybook-7f3a     # the name is the address: https://my-daybook-7f3a.fly.dev
```

That makes the app, builds the image on Fly, gives it a 1 GB volume and one
small machine that stays on, and ends with the link that signs a browser in.
Open the link on your phone and go on at [step 4](#4-sign-in): steps 1 to 3
are done.

- **The name** has to be free on all of Fly, and anybody can try the
  address. The hub lets nobody in without the link or a passkey; a name
  that is not a guess keeps it from being found at all.
- **The region** is the second argument, one of `fly platform regions`;
  `sjc` when left out. Take the one nearest to you.
- **The time zone** the days are cut in is this computer's, or the one in
  `DAYBOOK_TZ`.
- **Commands on the hub** go through `fly ssh console`:
  `fly ssh console --app <name> -C "daybook device add laptop"`, or without
  `-C` for a shell.
- **Reports** are plain outlines until somebody writes them: a machine of
  yours that lends its model ([step 5](#5-who-writes-the-reports)), or the
  hub itself ([below](#letting-the-hub-write-for-itself)).
- **A new version**: the same line again, from a newer copy of the
  repository. The data stays on the volume.
- **A copy of the data**: Settings → Backup and moving on the page. Fly
  also keeps a snapshot of the volume for five days.
- **A name of your own**: `DAYBOOK_DOMAIN=daybook.example.com deploy/fly.sh
  <name>` asks Fly for that name's certificate, has the hub hand out its
  links there, and prints the DNS records Fly wants at your provider: an A
  and an AAAA record with the app's addresses. On Cloudflare leave them
  "DNS only" (the grey cloud), which is the way Fly calls simplest; the
  first ten such certificates of an account are free at Fly. Then `fly
  certs check <the name> --app <name>` says when the certificate is issued.
  Do this before you make a passkey: a passkey belongs to the
  name it was made at, and one made at the `fly.dev` address does not work
  at yours. A later run without the variable keeps the name.
- **More room**: the volume is 1 GB to begin with, which is a starting
  size and not a limit. `DAYBOOK_DISK_GB=10 deploy/fly.sh <name>` makes it
  10 GB, at the first run or any later one: the data stays where it is, and
  the hub's own limit on files (`attachments_max_mb`) is raised to match.
  Anything from 1 to 500. A volume only grows, it cannot be made smaller
  again, and Fly charges for its size whether it is used or not. The status
  page says how much the files take and how much of the disk is free, and
  turns into a problem before uploads are refused. What takes the room is
  photos and videos: the page makes a photo smaller before it sends it
  (2200 pixels on the long side), a video or a recording in the journal
  goes as it is, up to 100 MB each, and any other file up to 25 MB.
- **Taking it down**, data included: `fly apps destroy <name>`.

What it costs is Fly's to say, and [their prices](https://fly.io/pricing)
change. In December 2026: a machine of this size that stays on is between
$2.19 and $2.87 a month depending on the region, and the volume $0.15 for
each GB (so $0.15 as it comes, $1.50 at 10 GB, $7.50 at 50 GB). The
Free plan pays for $5 of use a month once a card is on the account, which
covers it. Without a card a machine is stopped every five minutes, which a
hub cannot live with.

### Letting the hub write for itself

As it comes, the hub on Fly has no model. A machine of yours can lend its
own, and then a report waits until that machine is on. To have the hub write
whether or not anything of yours is on, put an AI command line in the image
and sign it in with your own Claude plan:

```sh
claude setup-token        # on a computer where you are logged in to Claude: it prints a token
fly secrets set CLAUDE_CODE_OAUTH_TOKEN=<the token> --app my-daybook-7f3a
DAYBOOK_AI=claude deploy/fly.sh my-daybook-7f3a
```

- **What that does.** The image is built with Claude Code in it, from
  Anthropic's own package repository for Alpine, and the machine gets 512
  MB of memory and 1 GB of swap instead of 256 MB. The first time the command
  line and the token are both there, the hub sets `summarizer_cmd` and
  `review_cmd` to their defaults (a small model for the daily reports, a
  larger one for reviews and roadmaps); after that those settings are yours.
- **The token** is what `claude setup-token` prints. It signs Claude Code in
  with your Pro, Max, Ultra, Team or Enterprise plan and lasts a year. What
  the hub writes is use of that plan, like anything else you run with it. It
  is kept as a Fly secret, in your account; Daybook never stores it or shows
  it. It is your plan for your hub, not a way to give other people a model.
- **An API key instead**: `fly secrets set ANTHROPIC_API_KEY=…`. That is
  billed to the API account, apart from any plan. With both set, Claude Code
  uses the key.
- **Later versions**: the plain `deploy/fly.sh <name>` keeps the AI in,
  because the hub has a secret to sign in with (the script reads the names
  of the secrets, never what they hold). `DAYBOOK_AI=none` takes it out, and
  the hub goes back to outlines or to a device that lends its model.
- **Checking it**: `deploy/fly.sh` asks the model one word after every
  deploy and prints what came back. "Try it" beside the model on the page's
  status page does the same at any time. From a shell:
  `fly ssh console --app <name> -C "daybook doctor --model"`.
- **The version of Claude Code** in the image is fixed (`CLAUDE_VERSION` in
  `deploy/Dockerfile`), and is not whatever is newest on the day you deploy.
  The reason is one sentence in Claude Code's documentation: its bare mode
  "will become the default for `-p` in a future release", and bare mode does
  not read the plan token. No date is given, and no way to switch it back is
  documented yet. With the version fixed, a hub cannot stop writing because
  it was deployed again; the number moves with a Daybook release that was
  tried against the new one. `DAYBOOK_CLAUDE_VERSION=latest` in front of the
  deploy line takes the newest anyway; if the check after it fails, deploy
  again without it. Should a fixed version one day be refused by Anthropic,
  the check says so, and the way out that always works is an API key.
- **What it costs** is the memory. In December 2026 Fly asks $3.69 a month
  for this machine with 512 MB in its cheapest regions against $2.19 with
  256 MB, and about a fifth more in `sjc` ($4.40); each further GB is $6.
- **How much memory it needs** is not settled. Claude Code's own
  requirement is 4 GB, which is for an agent at work in a large repository.
  Daybook hands it one text at a time and no tools: starting it and being
  told it is not signed in took 145 MB here, and its processes at work on a
  Mac hold 150 to 340 MB each. On Fly with 512 MB and a real token, a daily
  report took 22 seconds, and a one-word answer left about 350 MB free and
  the swap untouched. `DAYBOOK_MEMORY=256` in front of the same line tries
  it on the smallest machine at no extra cost, with the swap to lean on;
  should writing fail or crawl on 512, `DAYBOOK_MEMORY=1024` gives it more.

## What you need

- A Linux machine (x86-64 or arm64) with systemd that stays on: the
  smallest VPS, a home server, a Raspberry Pi. Daybook is one static binary
  and a folder of files; it needs no database and almost no memory.
- A way to reach it over HTTPS: a domain name pointing at it, or Tailscale.
  HTTPS is not optional for a hub others reach: passkeys, the offline copy
  on a phone and apps that sign in by themselves all require it, and the
  access link should not travel in the clear.

## 1. Install

On the server, as the user that will own the data (not root):

```sh
curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh -s -- --hub
```

That puts `daybook` in `~/.local/bin`, sets the machine up as a hub and
registers `daybook serve` as a systemd user service (`daybook.service`),
with lingering switched on so that it runs while you are logged out. The
data is in `~/.daybook`. Without `--hub` the same command sets a Linux
machine up as a collector.

From a Mac that already has Daybook you can also copy the binary over, since
the Mac carries the Linux builds (inside the app at
`/Applications/Daybook.app/Contents/Resources/`, or in
`~/.local/libexec/daybook/` when only the command-line tool is installed):

```sh
scp /Applications/Daybook.app/Contents/Resources/daybook-linux-amd64 me@server:.local/bin/daybook
ssh me@server '.local/bin/daybook init --role hub'
```

At this point the hub answers only the server itself, on port 7788.

## 2. HTTPS in front

Daybook speaks plain HTTP and leaves certificates to something made for
them. Pick one.

**A domain, with Caddy.** Point a name at the server, install Caddy, and
give it [`deploy/Caddyfile`](../deploy/Caddyfile) with your name in it:

```
daybook.example.com {
	reverse_proxy 127.0.0.1:7788 {
		flush_interval -1
	}
}
```

Caddy gets and renews the certificate by itself. The hub is then reachable
by anything on the internet that has a way to sign in, which is what cloud
agents (a connector in claude.ai, say) need.

**Tailscale, for your own devices only.** With Tailscale on the server and
on your phone and computers:

```sh
tailscale serve --bg 7788
```

The hub is at `https://<machine>.<tailnet>.ts.net`, with a real certificate,
reachable from your devices and from nowhere else. Agents that run on your
own machines reach it; agents that run in somebody's cloud do not, unless
you open it with `tailscale funnel --bg 7788`.

**A tunnel** (Cloudflare Tunnel and the like) pointed at
`http://127.0.0.1:7788` works the same way.

Whatever you choose passes requests on with a `Forwarded` or
`X-Forwarded-For` header, and Daybook never takes such a request for the
server itself.

## 3. Tell Daybook where it is

```sh
daybook config set public_url https://daybook.example.com
daybook config set bind 127.0.0.1     # the proxy on this machine is the only way in
daybook config set listen public
```

`public_url` is the address in every link Daybook hands out: to a brief, to
the MCP endpoint, to an upload, in the sign-in of an app. `listen public`
means anyone may ask and nobody is let in for where they come from, the
server's own localhost included. `bind 127.0.0.1` keeps port 7788 itself off
the network; leave it out only when the proxy is on another machine.

The page is started again by itself when `listen` or `bind` changes.

## 4. Sign in

```sh
daybook access
```

prints a link. Open it once on your phone: the browser is let in from then
on. Then, on the page, Settings → Sign-in → add a passkey; every further
device signs in with the passkey and needs no link. On the phone, add the
page to the home screen and it opens like an app.

- `daybook access renew` makes a new link and signs out every browser that
  came in with the old one.
- `daybook access invite --name "work laptop"` makes a one-time link for a
  browser that should only read briefs and boards: no journal, no settings,
  no writing.
- `daybook access` lists who is signed in; `daybook access revoke <id>`
  signs one out.

## 5. Who writes the reports

The reports are written on the hub at the report times, and a day that is
over is brought up to date once more shortly after midnight. A model writes
them, and it has to be one you are logged in to. Three ways:

- **An AI command line on the server.** Install the one you use, log in,
  then `daybook config set summarizer_cmd "<command>"` (it reads the prompt
  on stdin and prints the answer) and `daybook doctor --model` to prove it.
  In a container that is an image built with `AI=claude` and a token in its
  environment: [on Fly](#letting-the-hub-write-for-itself), or [with
  Docker](#in-a-container).
- **A machine of yours lends its own.** Nothing to install on the server.
  On the machine that is logged in to one: `daybook join … --lend-model`
  (step 6). On the hub: `daybook config set summarizer_device <its name>`,
  or press "Let it write" on its row under Settings → Devices.
  The hub sends that machine the text to write from, never a command, and
  the report is written when that machine is next online. Reviews, roadmap
  drafts, the journal and the year's letter are written by it too, with the
  stronger command it keeps for them (`review_cmd`), when you ask and it is
  online.
- **None.** `summarizer_cmd none`: a report is a plain outline of what was
  gathered.

A server's clock is usually not in your time zone. Set the zone the days are
cut in: `daybook config set timezone Asia/Shanghai`. Left empty, the hub
takes the zone of the first machine that joins.

## 6. Join your machines

On the hub, once per machine:

```sh
daybook device add my-mac
```

It prints the command to run on that machine:

```sh
daybook join https://daybook.example.com --token dbk_…
```

From then on the machine sends what it gathers every quarter of an hour.
It opens no port: it asks the hub. A Mac that wrote its own reports until
now keeps them, and stops writing new ones; see
[Moving](#moving-a-daybook-you-already-have) to take the old ones along.

Each day's record goes whole: the prompts you typed, project, folder and file
names, commit subjects, calendar titles, finished tasks and notes ([what is
sent](hub.md#devices-and-jobs)). Keep something back before you join, because
joining sends the last days at once: `daybook config add exclude <folder>`,
or `daybook config add disabled_sources lark` for a whole source.

On a work computer, ask first whether your employer allows this on a server of
your own. If not, do not join it to that hub: give work a hub of its own on a
machine inside the company, or leave the computer out.

## 7. Connect agents

- **With a token**: Settings → Agents, or `daybook token add muse --scope
  briefs:write`. The agent is given `https://daybook.example.com/mcp` and the
  token as a bearer header.
- **By signing in**: a connector that only takes an address is given
  `https://daybook.example.com/mcp`. It sends you to the hub's approval page,
  where you choose what it may do. Connected apps are listed in Settings →
  Agents and can be disconnected there.

## On a private network

A hub that only machines on one network use (a development server at work,
and the computer you work on) needs neither a domain nor a proxy. On the
server:

```sh
daybook config set listen lan     # answer the network, not only this machine
daybook device add work-pc        # prints the command for the other machine
daybook access                    # the links that open the page from a browser there
```

On the other machine, with the server's name or address:

```sh
daybook join http://devbox:7788 --token dbk_…
```

Nothing leaves that network: the machine sends to the server, the server
asks nobody. The one exception is the AI command line that writes the
reports, which talks to whoever runs its model; `summarizer_cmd none` writes
a plain outline and calls nothing.

This is plain HTTP: the token and what is sent can be read by whoever can
listen on that network, and passkeys and the offline copy are not offered.
Where that matters, leave the hub on `listen local` and go through ssh,
which the machine already has to the server:

```sh
ssh -N -L 7790:127.0.0.1:7788 me@devbox     # keep it running
daybook join http://127.0.0.1:7790 --token dbk_…
```

The page is then at `http://127.0.0.1:7790` on that machine, and what comes
through the tunnel counts as the server itself: whoever can use that
machine's port is in.

A server with no way out to GitHub cannot run the install command; copy the
program over instead, as under [Install](#1-install).

## Moving a Daybook you already have

To take the reports, briefs and everything else from a Mac to the server:

```sh
# on the Mac
daybook backup                                   # writes daybook-<host>-<date>.tar.gz
scp daybook-*.tar.gz me@server:

# on the server
daybook restore daybook-*.tar.gz --replace       # what was there is moved aside, not deleted
daybook init --role hub
```

Then steps 3 to 6. The AI command line named in the Mac's settings is
probably not on the server: see step 5. Last, make the Mac a collector of
the new hub (`daybook device add` there, `daybook join` on the Mac).

Moving a hub from one server to another is the same, and its collectors
follow it with one command each, keeping their place:

```sh
daybook join https://new.example.com --token "$(cat ~/.daybook/hub-token)"
```

Tokens and connected apps keep working when the address stays the same.
Passkeys are tied to the address they were made for: under a new one, sign
in with the access link and add them again.

## Backups

The hub is a folder. Either snapshot the disk, or let cron write the file
`daybook restore` reads:

```
15 4 * * *  $HOME/.local/bin/daybook backup $HOME/backups/daybook-$(date +\%a).tar.gz
```

That keeps one file per weekday. Copy them off the machine. A backup made
without `--with-secrets` holds no credential of a metric source and no
access code; tokens are in it as hashes.

## Updating

```sh
daybook update check
daybook update install
```

The download has to carry the signature of the Daybook release key, the
version it replaces is kept in `~/.daybook/backup`, and the service is
started again with the new one. The same two commands update a collector.

A collector can also be updated from the hub, without anybody at that
machine: Settings → Devices shows each device's version and an Update button
where it differs, and `daybook job add devbox collector.update` asks the
same. The machine fetches and verifies the release itself, as above; the hub
only says when.

## In a container

[`deploy/Dockerfile`](../deploy/Dockerfile) builds an image of about 20 MB
that runs the hub and keeps everything on a volume at `/data`. It is what
`deploy/fly.sh` puts on Fly. On a machine of your own with Docker:

```sh
docker build -f deploy/Dockerfile --build-arg VERSION=0.1.26 -t daybook .
docker run -d --name daybook --restart unless-stopped \
  -p 127.0.0.1:7788:7788 -v daybook:/data \
  -e DAYBOOK_PUBLIC_URL=https://daybook.example.com -e TZ=Asia/Shanghai daybook
docker exec daybook daybook access
```

- Something that speaks HTTPS still stands in front ([step 2](#2-https-in-front))
  and passes to port 7788.
- The container always runs with `listen public`: nobody is let in for
  coming from the same machine.
- The hub runs as an unprivileged user, and `docker exec daybook daybook …`
  can be typed as it is: the command steps down from root by itself.
- `GET /healthz` answers `ok` to anybody and says nothing else. The image's
  own health check asks it, and so can whatever watches the container.
- No AI command line is in the image, so reports are plain outlines until a
  device lends its model ([step 5](#5-who-writes-the-reports)). Built with
  `--build-arg AI=claude` it has Claude Code, which signs in with what the
  container is given: `-e CLAUDE_CODE_OAUTH_TOKEN=…` (what `claude
  setup-token` prints: your plan) or `-e ANTHROPIC_API_KEY=…` (the API
  account). The image is then about 160 MB; give the container 512 MB
  of memory or more.
- A new version is a new image, started on the same volume. `daybook
  update` is not for containers.

Daybook needs a disk that keeps files and a process that stays up, which is
why it does not run on platforms that offer neither (Cloudflare Workers and
the like).

## When something is off

```sh
daybook doctor
```

lists every part with its state and, for each problem, the command that
fixes it: whether the address is HTTPS, whether a passkey exists, which
devices have gone quiet, which metric sources fail, which jobs wait for a
yes at their machine. On a collector it says whether the hub is reachable
and whether sending is kept running.

```sh
systemctl --user status daybook        # the service
journalctl --user -u daybook -e        # what it printed
daybook audit                          # what agents did, who was let in
```

Run `daybook` as the account the hub runs as, never with `sudo`. A file
that root wrote into the data folder is one the hub can read but no longer
add to, and the audit log is the first to stop. Daybook refuses to run as
root in somebody's folder for that reason, and `daybook doctor` names any
file that belongs to another account, with the `chown` that hands it back.
