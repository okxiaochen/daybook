<p align="center"><img src="docs/icon.png" width="128" alt=""></p>
<h1 align="center">Daybook</h1>
<p align="center">A work journal that writes itself, and a place for what your AI prepares for you.</p>
<p align="center"><b>English</b> · <a href="README.zh-CN.md">简体中文</a></p>

<p align="center"><img src="docs/en-demo.gif" width="800" alt="A 19-second tour of Daybook: the home page, a day's report, a trip brief being ticked off, a board of numbers, and a theme with a moving background"></p>

By the end of the day, what you did is spread over coding sessions, commits and a calendar. Daybook collects it from every machine you work on and writes one short report a day. It also keeps what your AI makes for you to use later, such as a packing list, a plan or a chart, and opens it on your phone.

It is one program with no dependencies, and your data is plain files on a computer of yours.

## Features

- **A report every day.** Daybook reads your Claude Code, Codex and Cursor sessions, git commits, Lark calendar and the tasks you finished in Cadence, and writes them up by project, with the time spent and what is left open.
- **All your machines in one report.** Your Mac collects from other Macs and Linux machines over ssh.
- **Your edits stay.** Change a report and Daybook never rewrites it. What arrives later is added at the end.
- **Projects and reviews.** Each project has a roadmap and a timeline. A month, a quarter or a year is written up when you ask.
- **Themes.** Light and dark follow your system. Pick another color, or have your AI make a theme.
- **English and Chinese.** The page, the menu bar app and the reports come in both.

### New in the beta

These are in the beta of 0.1.26, and not yet in the finished version. See [Install](#install) for how to get it.

- **Briefs.** Your AI files a list, a trip or the steps of an installation, and you open it on your phone. Tick items off, see what is still to pay, copy an order number with a tap, or hold a page up in large type at a counter.
- **Briefs that know each other.** Link one to another and both show it. Sort them into kinds of your own and give them topics.
- **Boards.** The few numbers you look at every day, with their history. Ask your AI for a chart, and it keeps itself up to date.
- **Who is using what.** A project claims a test environment or a port, and every machine and agent sees who has it.
- **A private journal.** Drop in a line, photos or a recording during the day, and write it up later, or have your AI do it in your voice. It is kept apart from the work reports.
- **Share links.** Give somebody one brief, journal entry or report. They need no account, see nothing else, and you can take the link back.
- **Open to your AI.** Claude and other agents connect over MCP. You choose what each may read and change, and every change is logged.
- **Always on, if you like.** Put Daybook on a small server of your own, and it answers your phone with every computer switched off.
- **Backgrounds that move.** A theme can draw its own scene behind the page.

<p align="center"><img src="docs/en-day.png" width="800" alt="A day's report: a summary, what was done in each project with the time spent, and what is left open"></p>

<p align="center"><img src="docs/en-brief.png" width="800" alt="A brief for a weekend trip, with a checklist and a timeline"></p>

<p align="center"><img src="docs/en-phone.png" width="560" alt="The same brief on a phone, and its reservation held up in large type"></p>

<p align="center"><img src="docs/en-board.png" width="800" alt="A board with four numbers, a calendar of visitors, a bar chart of orders, and who holds the test environment"></p>

<p align="center"><img src="docs/en-project.png" width="800" alt="A project's page with its roadmap and timeline"></p>

<p align="center"><img src="docs/en-dark.png" width="800" alt="The home page in dark mode"></p>

<p align="center"><img src="docs/en-theme.png" width="800" alt="A theme made by a user, with plankton and sea plants moving behind the page"></p>

<p align="center"><sub>All pictures use made-up data. The deep-sea theme is an example and does not come with Daybook; its plankton photos are by NOAA, in the public domain.</sub></p>

## Install

You need macOS 13 or later. Run this in Terminal:

```sh
curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh
```

For the beta, with everything above:

```sh
curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh -s -- --beta
```

This installs Daybook.app and the `daybook` command, and sets up the daily report. Open <http://daybook.localhost:7788> to see it. If you already have Daybook, switch to the beta under **Settings → Version**.

The reports are written by an AI command line you are signed in to, [Claude Code](https://claude.com/claude-code) unless you choose another. Without one, a report is a plain outline of what was collected.

**Without Terminal.** Download the zip from the [latest release](https://github.com/okxiaochen/daybook/releases/latest), move Daybook to your Applications folder and open it. macOS blocks it the first time because it isn't notarized by Apple. Go to **System Settings → Privacy & Security**, scroll down, and click **Open Anyway**.

**On a server.** [docs/self-hosting.md](docs/self-hosting.md) puts Daybook on Fly.io with one command, or on any Linux machine. This needs the beta.

### Install with an AI agent

Tell your agent: *"Install Daybook from https://github.com/okxiaochen/daybook and set it up."* The steps below are for the agent.

1. Run the install command above, the beta one if the user wants briefs, boards or MCP. It asks nothing.
2. Run `daybook doctor --json`. Each entry with `"state": "problem"` has a `fix`: run it, then run doctor again until none are left. `off` is fine. It is a source this machine does not have.
3. Run `daybook doctor --model` once. It sends a one-line prompt through the configured AI command line and proves reports can be written. If `claude` is not what the user runs, set theirs with `daybook config set summarizer_cmd "<command>"` (and `review_cmd`). It must read the prompt on stdin and print only the answer.
4. Ask the user only what cannot be found out: whether they work on other machines (`daybook remote add user@host` for each; ssh must already work without a password), and whether to log in to Lark (`lark-cli auth login`) for calendar events.
5. Leave every other setting at its default. `daybook config list --json` shows each default and why, and `daybook schema` lists every command.

## Use

Nothing is required: the report is written every day at 18:30, and days that were missed are filled in.

| To | Do this |
|---|---|
| Read a report | Open <http://daybook.localhost:7788>, or run `daybook show yesterday` |
| Add something that isn't on the computer | Write a line on the home page or in the menu bar app, or run `daybook note "…"` |
| Correct a report | Click **Edit** on its page |
| Change when reports are written | `daybook config set report_times 18:30,22:30` |
| Say how reports should read | Write it in **Settings**, or run `daybook instructions --set "…"` |
| Add another machine | `daybook remote add user@host` |
| Leave a folder out | `daybook config add exclude ~/personal` |
| Add material from another tool | `daybook source add` with a script of yours |
| Change the look | **Settings → Appearance**, or ask your AI for a theme |
| Find out what is wrong | `daybook doctor` |

In the beta:

| To | Do this |
|---|---|
| Have your AI file a brief | Ask it: "make this a brief in Daybook" |
| Connect an AI on another machine or in the cloud | **Settings → Agents** |
| Open Daybook on your phone | On your own network, run `daybook config set listen lan`, then `daybook access`. From anywhere, [put it on a server](docs/self-hosting.md). |
| Show somebody one page | Click **Share** on it |
| Put a chart on the home page | Ask your AI, e.g. "show last month's visitors as a heatmap" |
| Take a shared environment | `daybook state claim test-env/staging --by my-project` |
| Save or move everything | `daybook backup`, and `daybook restore` on the other machine |

[docs/usage.md](docs/usage.md) has the commands and details, and [docs/hub.md](docs/hub.md) is the reference for agents and scripts.

## Privacy

**What is sent to an AI.** Collecting uses no AI. To write a report, Daybook sends one prompt through your own AI command line. It holds the prompts you typed and the first prompt of automatic agent runs (each cut to 300 characters), commit subjects, calendar titles and times, finished tasks, your notes, and whatever your own source scripts print. It never holds the assistant's replies, tool output or what is in your files. To use no AI at all, run `daybook config set summarizer_cmd none`.

**Where your data is.** Everything is in `~/.daybook`, as plain files. There is no account and no analytics. If you put Daybook on a server, the data is on that server, in your own account.

**Who can open it.** Only your own computer, unless you let in other devices. Those need a link or a passkey from you. An agent reaches only what you allowed, and can't read the journal unless you said so.

**Network.** Daybook checks GitHub for updates, which you can turn off. In the beta, it asks [Open-Meteo](https://open-meteo.com/) when you add a place or the weather to your journal, and reads the sources of numbers you enabled. The page itself loads nothing from other sites.

## Limits

- It is for one person. There are no accounts for a team and no hosted version.
- On a phone it is a web page you add to the home screen, without push notifications.
- The app needs a Mac. Linux can be a machine that is collected from or, in the beta, the server. There is no Windows version.
- Time spent is an estimate from when you typed and committed.
- It keeps no to-do list. That belongs in your task manager.
- What is on a server of yours is not end-to-end encrypted.

## Build from source

You need Go, and Xcode or its Command Line Tools for the app.

```sh
git clone https://github.com/okxiaochen/daybook.git
cd daybook
make test     # vet and unit tests
make install  # install on this machine
make app      # dist/Daybook.app
make dist     # archives for macOS and Linux
```

Set `DAYBOOK_HOME` to another folder to try things without touching your real data. Publishing is described in [docs/releasing.md](docs/releasing.md).

## License

[MIT](LICENSE)
