# Daybook

A work journal that writes itself. It collects what you did on every machine —
Claude Code, Codex and Cursor sessions, git commits, Lark calendar, tasks finished in Cadence —
and writes one Markdown report per day. To-dos you dictate go to Cadence.

One Go binary, no dependencies. A Mac is the **hub**: it collects, writes the
reports and serves a local web page. Any other machine is a **collector** the
hub reaches over ssh; nothing is configured there by hand.

![A day's report on the local page](docs/day-light.png)

| Each project's roadmap and timeline | Dark mode follows the system |
|---|---|
| ![Project page](docs/project.png) | ![Dark mode](docs/day-dark.png) |

<sub>Screenshots use made-up demo data.</sub>

## Install

On the Mac that will be the hub:

```sh
curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh
```

That puts `Daybook.app` in `/Applications`, links `daybook` into
`~/.local/bin`, registers the daily run and the web page with launchd, and
installs a Claude Code skill so agents know the tool. Reports are then at
<http://daybook.localhost:7788>, and the menu bar has a place to jot notes and to-dos.
Add `-s -- --cli` after `sh` for the command-line tool without the app.

Or download `Daybook-<version>-macOS.zip` from the releases page, move the app
to `/Applications` and open it once (right-click → Open the first time: it is
not notarised).

### Install with an AI agent

Tell your agent: *"Install Daybook from https://github.com/okxiaochen/daybook
and set it up."* Everything below is for the agent.

1. Run the install command above. It asks nothing.
2. Run `daybook doctor --json`. Each entry with `"state": "problem"` has a
   `fix`: run it, then run doctor again until none are left. `off` is fine —
   it is a source this machine does not have.
3. Run `daybook doctor --model` once. It sends a one-line prompt through the
   configured AI command line and proves reports can be written. If `claude`
   is not what the user runs, set theirs with
   `daybook config set summarizer_cmd "<command>"` (and `review_cmd`,
   `chat_cmd`); it must read the prompt on stdin and print only the answer.
4. Ask the user only what cannot be found out: whether they work on other
   machines (`daybook remote add user@host` for each; ssh must already work
   without a password), and whether to log in to Lark (`lark-cli auth login`)
   for calendar events.
5. Leave every other setting at its default. `daybook config list --json`
   shows each default and why; `daybook schema` lists every command.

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

Add a remote machine (Linux or Mac) from the hub:

```sh
daybook remote add me@devbox
```

`ssh me@devbox` must work without a password prompt. The collector is copied
over, set up, and replaced automatically whenever the hub is upgraded.

## Daily use

Nothing is required: the report is written every day at 18:30, and each run
also fills in days that were missed and material that arrived late.

```sh
daybook config set report_times 18:30,22:30  # a first draft, and a late update
daybook config set run_on_login on           # catch up at login if a time was missed
```

```sh
daybook todo "Review the migration PR tomorrow 10am"   # into Cadence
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
A year can also have a letter: a short, personal one about what changed in you
and what to take along, with the moments behind it (`daybook summary letter 2026 --write`).
What matters most may be on no record; `--note` adds it in your own words.

## Chat on the page

The page has an assistant you can tell what you want — "add Wednesday's design
review to that day's report", "write the reports for the last three days",
"add a to-do for tomorrow". It is your own AI command line (`chat_cmd`), run
with a shell in which only `daybook` and `cadence` are allowed. It cannot
change which commands Daybook executes.

## For agents

Every command is non-interactive and takes `--json`; errors are JSON on stderr
with a `hint` naming the fix. `daybook schema` prints the whole command surface.
`daybook doctor --json` lists each problem with the command that fixes it, and
`daybook config list --json` lists every setting.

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
- Change how the page looks: pick a theme in settings, or ask the assistant
  on the page for a new one ("make a mint green theme"). From a terminal:
  `daybook theme`, `daybook theme use ocean`, `daybook theme add <name> --css
  '<css>'`, and `daybook config set appearance dark` (or `light`, `auto`).
- Leave a folder out entirely: `daybook config add exclude ~/personal`
- Add material from other tools (merge requests, tickets, documents) with a
  script of your own that prints one JSON object per line:
  `{"id": "...", "t": "...", "kind": "...", "project": "...", "text": "..."}`.
  `daybook source add --help` has the whole format, `daybook source test
  <script>` shows what a report would get from it, `daybook source add
  <script>` turns it on, and `daybook source list` shows every source. What it
  prints is sent to the model as part of the day's material. The page's
  assistant cannot add one; it proposes it for your click.
- Use another AI command line or a wrapper — anything that reads the prompt on
  stdin and prints only the answer: `daybook config set summarizer_cmd "<cmd>"`,
  then `daybook doctor --model` to prove it works. It runs under `sh -c`, so it
  must be an executable on PATH or an absolute path, not a shell alias.
- Use no model at all: `daybook config set summarizer_cmd none`

## Where things are

Everything lives in `~/.daybook`: `config.json`, and `days/<date>/report.md`
beside the per-machine records it was built from. Sources are detected at run
time and skipped when absent — `daybook doctor` shows which are in use.

## Build from source

```sh
make test     # vet and unit tests
make dist     # archives in dist/
make app      # dist/Daybook.app
make install  # install on this machine
```

To publish: `scripts/release.sh 0.2.0` builds and signs the app and the
archives into `build/release/0.2.0`; add `--publish` to tag and create the
GitHub release. Publishing needs a section for the version in `CHANGELOG.md`,
in Chinese and English, which opens the release notes. `0.2.0-beta.1` publishes
a beta from the section for `0.2.0`; only machines on the beta channel see it.
The signing key is `~/.config/daybook/release-key`, made once
with `swift scripts/sign-release.swift keygen`; its public half is pinned in
`update.go`. Losing it means installed copies can no longer be updated in
place, so keep a copy somewhere safe.

`DAYBOOK_HOME` moves the data folder, which is how to try things without
touching a real installation.

## License

[MIT](LICENSE)
