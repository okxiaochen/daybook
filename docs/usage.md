# Using Daybook

The commands and the details behind the [README](../README.md). `daybook schema`
prints every command, and `daybook <command> --help` explains one. What agents,
machines and scripts can rely on is in [hub.md](hub.md).

## Installing with an AI agent

These steps are for the agent.

1. Run the install command from the [README](../README.md#install), the beta one if the user wants briefs, boards or MCP. It asks nothing.
2. Run `daybook doctor --json`. Each entry with `"state": "problem"` has a `fix`: run it, then run doctor again until none are left. `off` is fine. It is a source this machine does not have.
3. Run `daybook doctor --model` once. It sends a one-line prompt through the configured AI command line and proves reports can be written. If `claude` is not what the user runs, set theirs with `daybook config set summarizer_cmd "<command>"` (and `review_cmd`). It must read the prompt on stdin and print only the answer.
4. Ask the user only what cannot be found out: whether they work on other machines (`daybook remote add user@host` for each; ssh must already work without a password), and whether to log in to Lark (`lark-cli auth login`) for calendar events.
5. Leave every other setting at its default. `daybook config list --json` shows each default and why, and `daybook schema` lists every command.

## Daily use

Nothing is required: the report is written every day at 18:30, and each run
also fills in days that were missed and material that arrived late. Once a
day is over, shortly after midnight or when the computer is next on, its
report is brought up to date with what was done after it was written. Until
then the report's page says how much is not in it yet, and "Update" writes
it in.

```sh
daybook config set report_times 18:30,22:30  # a first draft, and a late update
daybook config set run_on_login on           # catch up at login if a time was missed
```

```sh
daybook note "Design review, agreed to drop the v1 API" # material for the report
daybook show yesterday
daybook edit --find "fixed the bug" --replace "found the cause; fix not merged"
daybook build --from 2026-12-14 --to 2026-12-16        # any past days
```

A report you edited — on the page or with `daybook edit` — is never rewritten.
Material that arrives later is appended to it.

The page opens on a home view: anything that needs attention (a failed or
missed run, a machine that stopped syncing, a finished month without a review),
what the last report left open, today so far, this week against the same days
last week, and the latest reports. It calls no model.

Under Reviews, a month, a quarter or a year is written up when you ask for it.
A year can also have a letter, written freely from everything on record, which
can be shared as a picture (`daybook summary letter 2026 --write`).
What matters most may be on no record; `--note` adds it in your own words.

## Another machine

Add a remote machine (Linux or Mac) from the hub:

```sh
daybook remote add me@devbox
```

`ssh me@devbox` must work without a password prompt. The collector is copied
over, set up, and replaced automatically whenever the hub is upgraded.

## Briefs

A brief is something an AI prepared for you to use somewhere else: a shopping
list with a page to show the shop assistant, a return with its labels and
deadline, the steps of an installation. The AI files it; you open it on the
page (a phone is the usual place), tick its items, download or print its
files, hold a section up full screen in large type, and put it away when you
are done. It then belongs to that day, and search still finds it — "which
cabin filter did I buy last time".

When there are many, sort them into kinds of your own making (records,
plans, trips, errands): the page groups them, finished errands fold away,
and the home page lists only the ones that want something from you. An AI
puts a brief into a kind you have and cannot add one.

An agent on the same computer files one with `daybook brief add`. An agent
anywhere else does it over MCP, with a token you make for it in Settings →
Agents; see [For agents](#for-agents).

## State

Something only one project can use at a time — a shared sequence, a port, a
staging environment — is claimed, and every machine and agent sees who has
it:

```sh
daybook state claim shared-sequence/Q --by project-x --note "load test until Friday"
daybook state get shared-sequence/Q        # on any machine: who holds it, since when
daybook state release shared-sequence/Q --by project-x
```

A second claim is refused and names the holder. Values without a holder are
`daybook state set env/staging '{"branch": "main"}'`. Every change is kept as
history.

## Numbers and boards

A board shows the numbers you care about, from wherever they live. Tell
Daybook where to read them (an address that answers JSON, a page, a command
of yours), or report them yourself:

```sh
daybook metric snapshot "Project A" "DAU=12345, Conversion=4.8%"
daybook metric source add '{"name": "Project A", "kind": "url_json", "schedule": "daily 08:00",
  "source_url": "https://stats.example.com/dash/a",
  "recipe": {"endpoint": "https://stats.example.com/api/summary",
             "extract": [{"label": "DAU", "path": "$.data.dau"}]}}'
```

Each reading is kept, so a dashboard that only shows the present still gets
a history here: the card shows the change since last time, links to the
original, and says so when a reading failed instead of showing old numbers
as new. A source inside your company network is read by a machine that can
reach it, which sends only the numbers.

Charts are made by asking: "put project A's DAU of the last 30 days on my
home page as a heatmap". The agent writes a small description of the chart,
previews it, and saves it; from then on it draws itself from new data.
`daybook widget add --help` has the format.

## Other devices

`daybook config set listen lan` lets devices on your network in, with the
link `daybook access` prints. For a phone anywhere, an agent in the cloud,
and reports that are written while the Mac sleeps, put the hub on a server:
[docs/self-hosting.md](self-hosting.md). `deploy/fly.sh <name>` does it
in one command on Fly.io, in your own account. Machines then send to it
(`daybook device add` there, `daybook join` here) instead of being pulled
over ssh, and `daybook backup` / `daybook restore` move what you already
have.

## For agents

Every command is non-interactive and takes `--json`; errors are JSON on stderr
with a `hint` naming the fix. `daybook schema` prints the whole command surface.
`daybook doctor --json` lists each problem with the command that fixes it, and
`daybook config list --json` lists every setting.

An agent that is not on this computer talks to Daybook over MCP, at `/mcp`,
with a token:

```sh
daybook token add muse --scope briefs:write    # prints the token once
claude mcp add --transport http daybook http://localhost:7788/mcp \
  --header "Authorization: Bearer dbk_…"
```

A connector that only takes an address (claude.ai and the like) signs in by
itself: it sends you to an approval page on your hub, where you choose what
it may do. That needs the hub at an HTTPS address.

A token reaches only what its scopes name (`briefs`, `days`, `state`,
`metrics`, `boards`; read or write), never the settings page, and what it
changes is logged under its name (`daybook audit`).
The tools file and update briefs, claim and release state, report and query
numbers, propose sources, build boards, and, with the `admin` scope you
have to name on purpose, ask one of your machines for a short list of jobs
that the person there allows first. None runs a command. What makes
Daybook fetch something on a schedule or touch a machine starts only with
your own click. [docs/hub.md](hub.md) is the contract: tools, REST
routes, scopes, what collectors send, and what is on disk.

## What is sent to a model

Collection calls no model. On each scheduled run, for a day that has new
material, one prompt goes to `claude -p --model haiku` (your existing Claude Code login; no
API key). It contains only: the prompts *you* typed, cut to 300 characters;
the first prompt of each non-interactive agent run, cut the same way; commit
subjects; calendar titles and times; finished task titles; your notes. Never
assistant replies, tool output or file contents.

- Say how reports should be written (template, grouping, what to leave out):
  `daybook instructions --set "..."`, or the settings page. It is added to the
  built-in rules and wins where they disagree.
- Change how the page looks: pick a theme in settings, or have your AI make
  a new one ("make a mint green theme"). From a terminal:
  `daybook theme`, `daybook theme use ocean`, `daybook theme add <name> --css
  '<css>'`, and `daybook config set appearance dark` (or `light`, `auto`).
  A theme can also draw a moving background of its own behind the page, with
  `--scene <file>`: HTML and CSS, shut in a frame that runs no script.
- Leave a folder out entirely: `daybook config add exclude ~/personal`
- Add material from other tools (merge requests, tickets, documents) with a
  script of your own that prints one JSON object per line:
  `{"id": "...", "t": "...", "kind": "...", "project": "...", "text": "..."}`.
  `daybook source add --help` has the whole format, `daybook source test
  <script>` shows what a report would get from it, `daybook source add
  <script>` turns it on, and `daybook source list` shows every source. What it
  prints is sent to the model as part of the day's material.
- Use another AI command line or a wrapper — anything that reads the prompt on
  stdin and prints only the answer: `daybook config set summarizer_cmd "<cmd>"`,
  then `daybook doctor --model` to prove it works. It runs under `sh -c`, so it
  must be an executable on PATH or an absolute path, not a shell alias.
- Use no model at all: `daybook config set summarizer_cmd none`

## Where things are

Everything lives in `~/.daybook`: `config.json`, `days/<date>/report.md`
beside the per-machine records it was built from, `briefs/` with their
`attachments/`, `states/`, `metrics/`, `snapshots/` and `boards.json`. They
are plain files; `daybook backup` puts them in one archive, which is also
the export. Sources are detected at run
time and skipped when absent — `daybook doctor` shows which are in use.

## Updates

Daybook checks GitHub for a newer release once a day and says so on the page
and in the menu bar; installing is one click, or `daybook update install`.
The download must carry a signature from the Daybook release key, the version
being replaced is kept in `~/.daybook/backup` (the last two are), and reports and settings are
not touched. Remote collectors are upgraded on the next pull.
`daybook config set update_check off` stops the checking.

New features are tried in beta versions first. To receive them, pick Beta
under Settings → Version, or run `daybook config set update_channel beta`.
Betas use the same reports and settings, and the finished version is offered
when it comes out. Going back to stable does not downgrade by itself: the next
stable version is offered, or run the install command again to get the current
one now.
