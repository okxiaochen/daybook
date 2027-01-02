<p align="center"><img src="docs/icon.png" width="128" alt=""></p>
<h1 align="center">Daybook</h1>
<p align="center"><b>You and your AI agents do the work. Daybook remembers it.</b></p>
<p align="center"><b>English</b> · <a href="README.zh-CN.md">简体中文</a></p>

<p align="center"><img src="docs/en-demo.gif" width="800" alt="A 19-second tour of Daybook: the home page, a day's report, a trip brief being ticked off, a board of numbers, and a theme with a moving background"></p>

You told three agents what to do on two machines today. Git shows four commits. Daybook knows the rest, and writes it up for you.

<table>
<tr>
<td width="46%" valign="middle">

### Your day, already written

It reads what you asked Claude Code, Codex and Cursor to do, your commits and your calendar, on every machine, and turns them into one short report: what got done, how long it took, what is still open.

You fill in nothing. What you correct stays corrected.

</td>
<td width="54%"><img src="docs/en-day.png" alt="A day's report, by project, with the time spent"></td>
</tr>
<tr>
<td width="54%"><img src="docs/en-brief.png" alt="A brief for a weekend trip, with a checklist and a timeline"></td>
<td width="46%" valign="middle">

### Good answers don't get lost in the chat ᵝ

Your AI planned the trip. Now it's ten messages up, on the wrong device. Have it file a **brief** instead, and open it on your phone: tick things off, see what is left to pay, hold the booking up at the counter.

</td>
</tr>
<tr>
<td width="46%" valign="middle">

### Ask for a chart once ᵝ

"Put the last 30 days of orders on my home page." Your AI sets it up, and from then on it updates by itself, without the AI.

</td>
<td width="54%"><img src="docs/en-board.png" alt="A board of numbers and charts"></td>
</tr>
<tr>
<td width="54%"><img src="docs/en-theme.png" alt="A theme made by a user, with plankton moving behind the page"></td>
<td width="46%" valign="middle">

### Make it look like yours

Ask your AI for a theme. It can even bring a moving background ᵝ.

</td>
</tr>
</table>

**One memory for all your agents ᵝ.** What Claude filed yesterday, Codex can pick up today. They also see who is using staging before they break it. 71 MCP tools, and you decide what each agent may touch.

**No API key, no account, no lock-in.** It writes with the AI you already pay for. It is one program, and your data is plain files on your Mac, or on a small server of your own ᵝ.

**Also:** monthly and yearly reviews, project roadmaps, a private journal with photos ᵝ, share links ᵝ, and a command for almost everything.

<sub>ᵝ In the beta of 0.1.26, not yet in the finished version. Pictures use made-up data. The deep-sea theme is an example and does not come with Daybook. Plankton photos: NOAA, public domain.</sub>

## Install

On macOS 13 or later:

```sh
# finished version
curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh

# beta, with everything above
curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh -s -- --beta
```

Then open <http://daybook.localhost:7788>. Reports are written every day at 18:30 by [Claude Code](https://claude.com/claude-code), or [another AI command line](docs/usage.md#what-is-sent-to-a-model) you choose.

- **Let your agent do it:** "Install Daybook from https://github.com/okxiaochen/daybook and set it up." Its steps are in [docs/usage.md](docs/usage.md#installing-with-an-ai-agent).
- **Without Terminal:** download the [latest release](https://github.com/okxiaochen/daybook/releases/latest). It isn't notarized by Apple, so allow it under **System Settings → Privacy & Security**.
- **On a server:** see [docs/self-hosting.md](docs/self-hosting.md).

## MCP

Connect an agent, in the beta:

```sh
daybook token add claude --scope all    # everything but the journal and the settings
claude mcp add --transport http daybook http://localhost:7788/mcp \
  --header "Authorization: Bearer dbk_…"
```

Then ask it things like "file this packing list in Daybook", "what did I finish last week?" or "is anybody using staging?"

Claude on the web and ChatGPT sign in by themselves at `https://<your hub>/mcp`, once Daybook is on a server. Every change an agent makes is logged, and no tool can run a command on your computer.

## Command line

```sh
daybook show yesterday                     # read a report
daybook note "Agreed to drop the v1 API"   # add what no tool recorded
daybook remote add user@host               # collect from another machine
daybook doctor                             # find out what is wrong, and how to fix it

daybook brief add --title "Return the jacket" --check "Print the label"    # beta
daybook state claim test-env/staging --by storefront --for 2h              # beta
```

Commands never stop to ask a question, and all take `--json`. `daybook schema` describes every one of them to an agent. More in [docs/usage.md](docs/usage.md) and [docs/hub.md](docs/hub.md).

## Privacy

- To write a report, Daybook sends your own prompts, commit subjects, calendar events, finished tasks and notes to the AI you chose. It never sends the AI's replies or the contents of your files. [The full list](docs/usage.md#what-is-sent-to-a-model)
- Your data is kept as plain files in `~/.daybook`. There are no analytics.
- Only your own computer can open the page, until you let in another device.

## Limits

- It is for one person, with no team accounts or hosted version.
- On a phone it is a web page, without push notifications.
- There is no Windows version.

## Build from source

With Go and Xcode: `make install`. See [docs/releasing.md](docs/releasing.md) for publishing.

## License

[MIT](LICENSE)
