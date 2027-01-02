# Daybook as a hub

Daybook started as a report writer on one Mac. It is now also a place every
machine of yours feeds and any AI can work with: one **hub** keeps everything,
**collectors** send it what they gather, **agents** reach it over MCP, and you
open it in a browser on whatever is at hand.

This document is the contract for that: who gets in and how, the MCP tools,
the REST routes behind them, what a collector and a hub say to each other, and
what is on disk. What it says is checked by `hub_test.go`, `hub2_test.go`,
`oauth_test.go` and `backup_test.go`; a change to one is a change to the
other. Putting a hub on a server of your own is in
[self-hosting.md](self-hosting.md).

- [The parts](#the-parts)
- [Who gets in](#who-gets-in)
- [Tokens and scopes](#tokens-and-scopes)
- [Apps that sign in by themselves](#apps-that-sign-in-by-themselves)
- [MCP](#mcp)
- [Briefs](#briefs)
- [Days and notes](#days-and-notes)
- [State](#state)
- [Metrics and sources](#metrics-and-sources)
- [Boards and widgets](#boards-and-widgets)
- [Devices and jobs](#devices-and-jobs)
- [REST](#rest)
- [Backup and moving](#backup-and-moving)
- [Without a connection](#without-a-connection)
- [On disk](#on-disk)
- [Rules every write follows](#rules-every-write-follows)
- [What is not there](#what-is-not-there)

## The parts

```
 collectors                        the hub                          who uses it
 ──────────                        ───────                          ───────────
 Mac, Linux box, dev host   ──►    daybook serve              ◄──   a browser (phone, tablet, any computer)
 sessions, commits,         push   one folder of files        ◄──   agents over MCP (/mcp)
 calendar, numbers read     ◄──    reports, briefs, state,    ◄──   scripts over REST, or the commands
 inside their own network   jobs   numbers, boards, audit
```

- **The hub** is `daybook serve` and its data folder. It is the same binary
  as everything else, and one hub belongs to one person. It runs on a Mac
  (the default: `daybook init`) or on a Linux server (`daybook init --role
  hub`), where it keeps working with every other machine switched off.
- **A collector** is any other machine. It gathers what happened there and
  sends it out (`daybook join`), never the other way round: it opens no port.
  The hub can ask it for a short list of things; the ones that read or
  change something on that machine wait until the person there allows them.
- **Agents** use the tools at `/mcp`, with a token you made or after you
  approved them on the page.
- **The page** is the same on every device. Added to a phone's home screen
  it opens full screen.

The commands, the REST routes and the MCP tools are three ways into the same
functions. They check the same permissions and write the same audit log.

## Who gets in

`listen` decides who may ask at all:

| `listen` | Who is answered |
|---|---|
| `local` (default) | This computer only. |
| `lan` | Also devices on your network that opened the access link. Plain HTTP: for networks you trust. |
| `public` | Anyone may ask, and nothing is let in for coming from this computer. For a server behind HTTPS. |

Then, for each request:

- **This computer** (`local` and `lan` only): a browser on the machine the
  hub runs on needs nothing. A request that arrives with `Forwarded`,
  `X-Forwarded-For` or a similar header came through a proxy and is never
  taken for this computer, whatever address it seems to come from. With
  `public` the one thing still let in from this machine is a program that
  can read the data folder, the menu bar app: it shows the server the key in
  `local.key` (see On disk).
- **The access link**: `daybook access` prints it. A browser that opens it
  once gets a cookie and is let in from then on. `daybook access renew` makes
  a new code and signs out every browser that came in with the old one.
- **A passkey**: once signed in, add one under Settings → Sign-in. The next
  device signs in with it and needs no link. Passkeys need HTTPS (or
  localhost) and are tied to the address they were made for.
- **An invitation**: `daybook access invite --name "work laptop"` makes a
  link that works once and signs a browser in to *read* briefs, boards,
  numbers and state, and nothing else: no reports, no notes, no settings, no
  writing. For a computer that is not yours alone.
- **A token**: for agents and scripts; see below. A token never gets the
  page or the settings.

Every change made from a page carries the header `X-Daybook: 1`, which
another site cannot make a browser send. `daybook access` lists the browsers
signed in; `daybook access revoke <id>` signs one out.

## Tokens and scopes

```sh
daybook token add muse --scope briefs:write
daybook token add reader --scope briefs:read,days:read --days 90
daybook token list
daybook token rm muse
```

or Settings → Agents on the page. The secret (`dbk_` and 48 hex digits) is
shown once; only its SHA-256 is kept. It is sent as
`Authorization: Bearer <token>`.

| Scope | `:read` | `:write` (includes read) |
|---|---|---|
| `briefs` | list, read and search briefs; fetch their files | file briefs, change them, tick items, finish or archive them, upload files |
| `days` | a day's report and notes; the projects and the reviews of a month, quarter or year made from them; who changed each and its earlier versions; search the reports | add a note to a day, with photos; change a report, a roadmap or a review (what was there is kept in its history) |
| `state` | look values up, list who holds what, read the history | set values, claim, release, transfer |
| `metrics` | list and query numbers; read sources and their readings | report numbers and snapshots; propose a source |
| `boards` | read boards and what their widgets show | make, change and remove widgets; arrange boards |
| `all` | | every `:write` above |

Three more are not part of `all` and have to be named:

| Scope | What it is for |
|---|---|
| `journal:read` | the private journal: its entries, what was dropped into a day, and its photos and clips |
| `journal:write` | add to a day, upload a photo or a clip for it, write a day's entry. Includes read. See [The journal](#the-journal). |
| `admin:read` | list devices, jobs and settings |
| `admin:write` | ask a collector for one of its listed jobs, change a setting that runs no command and opens no door, have a report written again |
| `device:write` | a collector's own: send what the machine gathered, take the jobs meant for it. Made by `daybook device add`, not by hand. A device's token also carries `all` and `journal:write` unless you narrow it, so that the command line on that machine works on what is here: see [The command line and the tools](#the-command-line-and-the-tools). |

One name, one token: the name is what the audit log and `source_agent` show.
A token reaches `/mcp` and the routes listed under [REST](#rest), nothing
else. An unknown or expired token gets `401`; a route or tool outside its
scopes gets `403`.

Every write made with a token, and every token made or removed, is in the
audit log: `daybook audit`, or the bottom of Settings → Agents.

## Apps that sign in by themselves

Connectors that cannot be handed a token (the ones in claude.ai, ChatGPT and
similar) sign in with OAuth 2.1, as the MCP specification describes it. The
hub is its own authorization server; there is no account anywhere else.

What the app does, given only `https://<hub>/mcp`:

1. Asks `/mcp` without a token and gets `401` with
   `WWW-Authenticate: Bearer realm="daybook", resource_metadata="https://<hub>/.well-known/oauth-protected-resource"`.
2. Reads that document, then `/.well-known/oauth-authorization-server`.
3. Introduces itself: either its `client_id` is an HTTPS address of a
   client metadata document, or it registers at `POST /oauth/register`
   (public clients only, no secret).
4. Sends your browser to `GET /oauth/authorize` with a PKCE challenge
   (`S256`, required). You have to be signed in to the hub in full; the page
   names the app, where it will send you back to, and what it asks for.
5. You choose what it may do and press Allow. It gets a code, and exchanges
   it at `POST /oauth/token` for an access token (one hour) and a refresh
   token.

| Address | |
|---|---|
| `GET /.well-known/oauth-protected-resource` (also with `/mcp` appended) | what protects `/mcp`, and the scopes there are |
| `GET /.well-known/oauth-authorization-server` | the endpoints below |
| `POST /oauth/register` | dynamic client registration; at most 60 an hour and 200 in all |
| `GET /oauth/authorize` | the page where you approve; never shown inside a frame |
| `POST /oauth/token` | `authorization_code` and `refresh_token` grants |
| `POST /oauth/revoke` | the app gives its tokens back |

What holds:

- You decide the scopes, on the approval page: only briefs; only the
  journal; briefs, boards, numbers and state (the default); everything but
  the hub's own settings; or also `admin`. An app never gets `device`.
- The journal is a box of its own on that page, never ticked for you. An app
  that asks for `journal:write` together with other scopes is offered the
  others, and gets the journal only if you tick the box. It is not listed in
  `scopes_supported`, so an app that asks for all there is does not ask for
  it.
- A redirect address is HTTPS, or `http://localhost` / `127.0.0.1` on any
  port, or an app's own scheme. A request with an unknown client or a
  redirect address that was not registered is shown an error and is never
  sent anywhere.
- `resource` has to be this hub's `/mcp`; a token asked for somewhere else is
  refused (`invalid_target`).
- A refresh token is replaced each time it is used. The one before it works
  for two more minutes (a lost answer); used later than that, the whole
  connection is cut, because somebody else has a copy.
- A connection that is not used for 90 days ends. A client that was
  registered and never approved is forgotten after 30.
- A client metadata document is fetched by the hub over HTTPS, from public
  addresses only, without following redirects, at most 64 KB, and has to name
  the address it was fetched from as its `client_id`.

Connected apps are listed in Settings → Agents and by `daybook token list`;
Disconnect there, or `daybook token rm app_…`, ends one at once. What an app
writes is logged under its name like any token.

OAuth needs the hub to be reachable at an HTTPS address (`public_url`).

## MCP

`POST /mcp` — Streamable HTTP, one JSON object per answer, no sessions and no
streams (`GET` and `DELETE` answer `405`). It always asks for a token, even
from this computer, so that what an agent does has a name.

```sh
claude mcp add --transport http daybook https://daybook.example.com/mcp \
  --header "Authorization: Bearer dbk_…"
```

Both ways of speaking the protocol are answered on the one address:

- **2024-11-05 to 2025-11-25**: `initialize` (answered with the version asked
  for when it is one of these, otherwise the newest of them),
  `notifications/initialized` (`202`), `ping`, `tools/list`, `tools/call`. A
  JSON array of messages is answered as one array.
- **2026-07-28**: no opening. Each request names the version in
  `params._meta["io.modelcontextprotocol/protocolVersion"]`; `server/discover`
  lists what is spoken; results carry `resultType: "complete"`; `tools/list`
  and `server/discover` carry `ttlMs` and `cacheScope: "private"` (what a
  token sees depends on its scopes). The `MCP-Protocol-Version`, `Mcp-Method`
  and `Mcp-Name` headers must agree with the body, or the answer is `400` with
  `-32020`. A version not spoken is `400` with `-32022`.

A request with an `Origin` other than the address it was sent to is refused
(`403`).

How every tool behaves:

- Only the tools a token's scopes allow are listed to it. A token that may
  use more than 30 of them is listed the everyday ones and handed the others
  when it asks: see [The short list](#the-short-list).
- The server's `instructions` tell a model that has never heard of Daybook
  what each part is and when to use it.
- A result is given twice: as `structuredContent`, and as the same JSON in a
  text block. What refers to something on the page carries its `url`.
- A mistake in the arguments (no title, an unknown id, a stale `if_version`,
  a claim that is taken) is a normal result with `isError: true` and a
  sentence the model can act on. A tool that does not exist, or that the
  token may not use, is the JSON-RPC error `-32602`.
- `update_brief` takes the fields `create_brief` takes and does not describe
  them a second time: a field there says only what is particular to changing
  it (an empty string removes it, a list replaces the one there).
- An argument the tool does not have is refused, with the list of the ones
  it takes. A misspelt argument is never dropped in silence.
- A tool that makes something takes `idempotency_key`; one that changes
  something takes `if_version`; one that takes something away is marked
  `destructiveHint` and takes `dry_run`.
- **No tool runs a command, reads a file from a computer, or fetches an
  address on the spot.** The nearest things are a job for a collector (a
  fixed list, allowed at that machine) and a proposed source (which waits
  for your click).

### Tools

| Tool | Scope | What it is for |
|---|---|---|
| `create_brief` | `briefs:write` | File a brief. Returns `{created, brief}` with the brief's `url`. `kind` sorts it into one of the user's kinds; `standing: true` keeps a brief without a kind for the long run; `area` marks it work or life; `cover` puts a picture on top. Its text is free Markdown with files placed in it. |
| `update_brief` | `briefs:write` | Change one: `brief_id`, any fields, `add_*`, `if_version`. `mark_steps` moves steps of its timelines along and resends no text. |
| `complete_checklist_item` | `briefs:write` | Tick (`done: false` unticks) `item_id` of `brief_id`. |
| `archive_brief` | `briefs:write` | Take it out of the inbox: `outcome` `done` or `archived` (default). |
| `list_briefs`, `get_brief` | `briefs:read` | Summaries by `status`, and by `kind` or `project` when one is named, with `kinds` (the user's list, and how many briefs each has) and `unsorted`; one brief in full, with `links_to` and `linked_from`. |
| `get_brief_photo` | `briefs:read` | One picture among a brief's files, as a picture the model can look at (up to 5 MB): `brief_id`, `attachment_id`. |
| `upload_attachment` | `briefs:write` or `journal:write` | Store a file: `text`, or `content_base64` (small files), or neither, which returns an `upload_url`. `journal: true` files it with the journal (a token that has only the journal always does). |
| `search_entries` | `briefs:read`, `days:read` or `journal:read` | Briefs, reports and journal days that contain every word of `query`; each kind only with its scope. |
| `get_day` | `days:read` | A day's report, notes and (with `briefs:read`) briefs. |
| `list_days` | `days:read` | The days that have a report or material, the latest first, each with its title. |
| `add_note` | `days:write` | Add a line to a day; `attachment_ids` for photos. |
| `update_report` | `days:write` | Change a day's report: `find` and `replace` (the text has to occur once), `append_md`, `title`, or the whole of it as `report_md`. Exactly one. |
| `list_projects`, `get_project` | `days:read` | The projects; one with its roadmap and what each day's report says about it. |
| `write_roadmap` | `days:write` | Put a project's roadmap in place (`roadmap_md`), or `clear: true`. |
| `list_summaries`, `get_summary` | `days:read` | The months, quarters and years and which have a review; one review. |
| `write_summary` | `days:write` | Put the review of a period in place (`summary_md`). |
| `generate_summary` | `days:write` | Have the hub's own model write the review of a `period`. One model call; `force: true` replaces the one there is. |
| `draft_roadmap` | `days:write` | Have the hub's own model draft a project's roadmap from its history. Returned and not saved, unless `save: true`. |
| `get_letter` | `days:read` | The letter about a `year`, with the moments it was written around. |
| `generate_letter` | `days:write` | Have the hub's own model write the letter about a `year`; `note` is what you want in it that no record has. |
| `rename_project` | `days:write` | Give a project another name, or merge it into the one that has `new_name`. |
| `hide_project` | `days:write` | Stop counting a project that is not work; `undo: true` counts it again. Its records are kept. |
| `get_effort` | `days:read` | Minutes per project and per day between `from` and `to`, estimated from when prompts and commits happened. |
| `get_document_history` | `days:read` or `journal:read` | Who changed a report (`doc`: a date), a roadmap (`project:<name>`) or a review (`review:<period>`) and when; with `version`, that version's text. Also `letter:<year>`; `journal:<date>` needs the journal's scope. |
| `add_journal_material` | `journal:write` | Drop a line, photos or a clip into a day of the journal, to be written up later. `place` says where; alone, it is given to the day. |
| `list_journal` | `journal:read` | The days of the journal: which have an entry, and how much is pending. |
| `get_journal_day` | `journal:read` | A day: the entry and its `version`, the material, the user's `style`, and the `work_report` when they allow it and the token has `days:read`. With `briefs:read`, also the `briefs` that cover the day (a trip's plan, say), by id and title. |
| `get_journal_photo` | `journal:read` | One of the day's photos, as a picture the model can look at (up to 5 MB). Not a video. |
| `write_journal` | `journal:write` | Save the day's entry. With an entry there: `if_version`. `used_material_ids` says which pieces it took in (default all). `tags` sets its topics; left out, they stay. |
| `set_journal_tags` | `journal:write` | Give an entry its topics, replacing the ones it has, without touching its text. An empty list takes them off. |
| `list_tags` | `briefs:read` or `journal:read` | The topics that entries and briefs carry, the most used first. The journal's are counted only with `journal:read`. |
| `get_tag` | `briefs:read` or `journal:read` | The entries and the briefs that carry one topic. |
| `update_journal_style` | `journal:write` | Set how the journal is written: `instructions`, `use_report`, `add_samples`, `remove_sample_ids`. Only what is sent changes. |
| `list_states`, `get_state`, `state_history` | `state:read` | What there is, one state, and who held or changed it. |
| `claim_state` | `state:write` | Take something only one can hold. Taken: `claimed: false` and who holds it. |
| `release_state` | `state:write` | Let the holder's own claim go. |
| `transfer_state` | `state:write` | Hand a claim from `by` to `to` in one step. |
| `set_state` | `state:write` | Write a value; takes or releases no claim. |
| `list_metrics`, `query_series` | `metrics:read` | The metrics there are; one over a period, by day, week or month. |
| `report_metric` | `metrics:write` | File a value, or several as `points`. |
| `list_sources`, `describe_source`, `query_snapshots` | `metrics:read` | Where numbers come from, how fresh each is, and its readings by day. |
| `report_snapshot` | `metrics:write` | File the numbers read off a dashboard as today's reading of a source. |
| `propose_source` | `metrics:write` | Describe a place to read numbers from on a schedule. It waits for the user. |
| `enable_source` | `metrics:write` | Whether the user enabled it yet, and where they do it. It never enables. |
| `backfill_metric` | `metrics:write` | Read another number out of the kept answers of old days. |
| `list_boards`, `get_board` | `boards:read` | Boards, and one with its widgets and what they show, as numbers. |
| `preview_widget` | `boards:write` | Check a widget and see what it would show; saves nothing. |
| `create_widget`, `update_widget` | `boards:write` | Make one (and place it with `board_id`); change one. |
| `delete_widget` | `boards:write` | Put one away. It can be brought back for a month. |
| `restore_widget` | `boards:write` | Bring one back. It comes back on no board. |
| `update_board` | `boards:write` | Make a board, or arrange one. |
| `delete_board` | `boards:write` | Remove a board; its widgets are kept. |
| `list_devices`, `device_status` | `admin:read` | The machines that send here and what each can be asked. |
| `create_collector_job` | `admin:write` | Ask a machine for one of the listed jobs. |
| `get_job`, `list_jobs` | `admin:read` | Where a job stands and what it brought back. |
| `get_config` | `admin:read` | The settings, each with its meaning. |
| `update_config` | `admin:write` | Change a setting that runs nothing and opens nothing. |
| `generate_report` | `admin:write` | Collect a day again and have its report written. |
| `save_theme` | `admin:write` | Make a colour theme from seven colours for light and for dark mode, and switch to it. |

The state tools name a state as `name` (`shared-sequence/Q`); `namespace`
and `key` are taken too.

### The short list

A client is sent the definition of every tool it may use at the start of
each conversation, whether it goes on to file one brief or does nothing with
Daybook at all. For a token that holds every scope that is 71 definitions,
about 18,000 tokens, and another 2,000 of instructions. So a token that may
use **more than 30 tools** is listed the ones of everyday use, and two more
that reach the rest:

| Listed | |
|---|---|
| Briefs | `create_brief`, `update_brief`, `complete_checklist_item`, `archive_brief`, `list_briefs`, `get_brief`, `get_brief_photo`, `upload_attachment` |
| The journal | `add_journal_material`, `list_journal`, `get_journal_day`, `get_journal_photo`, `write_journal`, `set_journal_tags` |
| Finding and reading | `search_entries`, `list_tags`, `get_tag`, `get_day`, `list_days`, `add_note` |
| The rest | `more_tools`, `use_tool` |

(Each only when the token's scopes allow it, as ever.) That is about 6,400
tokens of tools and 1,600 of instructions: two fifths of the full list.

- **`more_tools`** returns what is not listed. With `area`: every tool of
  that area with its description and arguments, as `tools/list` would give
  them, and how the area is meant to be used. With `tool`: that one tool.
  Without arguments: the areas, each with the names of its tools. It reads
  and changes nothing.
- **`use_tool`** runs one: `{"tool": "claim_state", "arguments": {"name":
  "shared/port-8080", "by": "project-x"}}`. It is that tool in every respect:
  the same scope is needed, an argument the tool does not have is refused,
  `dry_run` works, the answer is the tool's own, and the change is in the
  audit log under the client's name. What is wrong with the call (no such
  tool, a scope the token lacks) comes back as a result with `isError: true`.

| Area | Its tools |
|---|---|
| `days` | `update_report`, `generate_report`, `get_effort`, `get_document_history` |
| `projects` | `list_projects`, `get_project`, `write_roadmap`, `draft_roadmap`, `rename_project`, `hide_project` |
| `reviews` | `list_summaries`, `get_summary`, `write_summary`, `generate_summary`, `get_letter`, `generate_letter` |
| `state` | `list_states`, `get_state`, `claim_state`, `release_state`, `set_state`, `state_history`, `transfer_state` |
| `metrics` | `list_metrics`, `query_series`, `report_metric`, `list_sources`, `describe_source`, `query_snapshots`, `report_snapshot`, `propose_source`, `enable_source`, `backfill_metric` |
| `boards` | `list_boards`, `get_board`, `preview_widget`, `create_widget`, `update_widget`, `delete_widget`, `restore_widget`, `update_board`, `delete_board` |
| `settings` | `list_devices`, `device_status`, `create_collector_job`, `get_job`, `list_jobs`, `get_config`, `update_config`, `save_theme`, `update_journal_style` |

What this changes and what it does not:

- **Nothing about what a token may do.** The short list is a matter of what
  is said up front. `more_tools` names only tools the token may use, and
  `use_tool` refuses the others exactly as a direct call does. A tool that is
  not listed can still be called by its name.
- A token with 30 tools or fewer is listed all of them, as before, and is
  offered neither `more_tools` nor `use_tool`. So is one whose tools are all
  everyday ones, or none of them.
- A client that asks the user before each tool asks once for `use_tool`,
  whatever it runs: it is marked as able to change and to take away, since
  some of what it runs does.
- The guides to state, metrics and boards are told on connecting to a client
  that is listed everything; with the short list they come with their tools.

To choose otherwise: `daybook config set mcp_tools all` lists every tool to
every client again, and `short` keeps the list short for any client that has
tools beyond it (`auto` is the default). One client can be given its own by
the address it connects to: `https://daybook.example.com/mcp?tools=all`, or
`?tools=short`. The `daybook` command asks for the whole list, so `daybook
tool list` and `daybook tool call` name every tool directly.

`update_config` refuses the settings that decide what the hub executes or who
reaches it: the AI command lines, source and metric commands, `listen`,
`bind`, `public_url`, the update source, which machine writes the reports,
and the ones that describe one machine (`role`, `host`, `port`).

`save_theme` takes colours and nothing else: each a plain `#rrggbb`, with
text checked to be readable on its background. The stylesheet is written by
Daybook from those colours. An agent cannot hand in CSS, which could hide or
disguise what the page asks you to decide; a theme with CSS of your own is
`daybook theme add`, on the hub. So is a scene (`--scene`), the background a
theme may draw behind the page; it is shown in a frame without scripts, network
or any way to the page, on shared pages too.

**Files.** A model cannot pass a 2 MB PDF through its own output. Call
`upload_attachment` with only a `name`: the answer has an `upload_url`. Send
the bytes there with one `PUT` (`curl -T label.pdf '<upload_url>'`). The
address works once, for 15 minutes, and needs no token. Its answer is
`{"attachment": {"id": …}}`.

```sh
curl -s https://daybook.example.com/mcp \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -H "MCP-Protocol-Version: 2025-06-18" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_brief","arguments":{
        "title":"Return the jacket to REI",
        "sections":[{"heading":"At the counter","body_md":"One **prepaid return**.","display_mode":"show_to_staff"}],
        "checklist":["Print the label","Drop it off"],
        "deadline":"2027-01-03",
        "idempotency_key":"returns-2026-12-24"}}}'
```

## The command line and the tools

Besides the page there is one way in: a token, and what its scopes allow. An
agent holds one over MCP. The `daybook` command on a machine that joined the
hub holds that machine's own. So a command and a tool are two spellings of
the same thing, and whatever one does the other does, from the hub or from
any of your machines:

| Command | Tool |
|---|---|
| `daybook brief add`, `list`, `show`, `check`, `status`, `attach`, `tag`, `kind`, `wait`, `zip` | `create_brief`, `list_briefs`, `get_brief`, `complete_checklist_item`, `archive_brief`, `upload_attachment`, `update_brief` (`tag`, `kind` and `wait`), `get_brief` (`zip`: the files it lists) |
| `daybook kind list` | `list_briefs` (its `kinds`) |
| `daybook note`, `show`, `days`, `search` | `add_note`, `get_day`, `list_days`, `search_entries` |
| `daybook edit` | `update_report` |
| `daybook project list`, `show`, `roadmap`, `roadmap --draft` | `list_projects`, `get_project`, `write_roadmap`, `draft_roadmap` |
| `daybook project rename`, `hide` | `rename_project`, `hide_project` |
| `daybook summary list`, `show`, `edit`, `build` | `list_summaries`, `get_summary`, `write_summary`, `generate_summary` |
| `daybook summary letter`, `letter --write` | `get_letter`, `generate_letter` |
| `daybook stats` | `get_effort` |
| `daybook history` | `get_document_history` (and the write tools, to restore) |
| `daybook journal add`, `list`, `show`, `write` | `add_journal_material`, `list_journal`, `get_journal_day`, `write_journal` |
| `daybook journal tag`, `daybook tag list`, `tag show` | `set_journal_tags`, `list_tags`, `get_tag` |
| `daybook journal style`, `sample add`, `sample rm` | `update_journal_style` |
| `daybook state list`, `get`, `set`, `claim`, `release`, `transfer`, `history` | `list_states`, `get_state`, `set_state`, `claim_state`, `release_state`, `transfer_state`, `state_history` |
| `daybook metric list`, `report`, `series`, `snapshot` | `list_metrics`, `report_metric`, `query_series`, `report_snapshot` |
| `daybook metric source list`, `show`, `add`, `set` | `list_sources`, `describe_source`, `propose_source` |
| `daybook board list`, `show`, `put`, `rm` | `list_boards`, `get_board`, `update_board`, `delete_board` |
| `daybook widget list`, `show`, `preview`, `add`, `set`, `rm`, `restore` | `list_boards`, `get_board`, `preview_widget`, `create_widget`, `update_widget`, `delete_widget`, `restore_widget` |
| `daybook device list`, `job add`, `job show` | `list_devices`, `create_collector_job`, `get_job` (these need `admin`) |

And every tool can be called by name from a shell, which is how an agent that
has a command line and no MCP client uses all of them, the ones without a
command of their own (`update_brief`, `backfill_metric`, `query_snapshots`)
included:

```sh
daybook tool list                      # the tools this machine's token reaches
daybook tool show create_widget        # what it is for and the arguments it takes
daybook tool call claim_state '{"name": "shared-sequence/Q", "by": "project-x"}'
daybook tool call create_brief --file brief.json
```

On the hub the command runs in place, as you. On a collector it is sent to
the hub with the machine's token, and what it changes is credited to
`agent:<the device's name>` in the audit log and in each document's history.

**What a machine may do.** A device joins with `all` and `journal:write`:
your own computers are where you write the journal from. For a machine that
is not yours alone, say less when adding it, or later:

```sh
daybook device add devbox --scope briefs,state,metrics    # no reports, no journal
daybook device scope devbox all                           # everything but the journal
daybook device scope devbox none                          # it only sends
```

or Settings → Devices. It holds from the machine's next request. A device is
never given `admin`: the hub's settings and the other machines are not a
collector's to change.

**What stays with you, at the hub.** For these there is neither a tool nor a
way from a collector; they are done on the page or on the hub's own command
line:

- handing access out: tokens, devices and what they may do, sign-in links and
  invitations;
- publishing: share links;
- how your briefs are sorted: the list of kinds (`daybook kind add`, `rename`,
  `keep`, `move`, `rm`). An agent puts a brief in a kind; the kinds are yours;
- what cannot be brought back: deleting a brief for good and emptying the
  trash, removing a state, removing an entry or a piece of material of the
  journal, removing a metric source;
- what then runs by itself: enabling, disabling and running a metric source.

**Who writes.** Two kinds of tool put text in place. With `update_report`,
`write_summary`, `write_roadmap` and `write_journal` the caller writes: an
agent hands in the text. With `generate_report`, `generate_summary`,
`generate_letter` and `draft_roadmap` the hub's own model writes, the one
set up on the hub (`daybook doctor --model`, or "Try it" on the status page,
says whether it answers). Those take one model call each, which can take
minutes, and fail plainly when the hub has no model.

## Briefs

A brief is something an AI prepared for you to act on away from the
conversation: in a shop, at a counter, on a trip, at the printer. You open it
on the page (a phone is the usual place), tick its items, and put it away; it
stays searchable. It can as well be something to read, keep and hand on: a
travelogue with your photos, a plan, a guide. Nothing about its shape is
fixed but the title; see [Written freely](#written-freely).

```json
{
  "id": "brief_7ee65eea0b52",
  "title": "Return the jacket to REI",
  "status": "active",
  "kind": "Errands",
  "sections": [
    {"heading": "Steps", "body_md": "1. Print the label\n2. Pack the box\n3. Drop it at UPS"},
    {"heading": "At the counter", "body_md": "One **prepaid return** to REI.", "display_mode": "show_to_staff"}
  ],
  "checklist": [
    {"id": "c1", "text": "Print the label", "done": true, "done_at": "2026-12-24T18:40:11-08:00"},
    {"id": "c2", "text": "Drop it off", "done": false}
  ],
  "attachments": [
    {"id": "att_a0344ed00d14", "name": "return-label.pdf", "mime": "application/pdf", "size": 48213,
     "url": "https://daybook.example.com/api/attachments/att_a0344ed00d14"}
  ],
  "deadline": "2027-01-03T23:59:59-08:00",
  "date_range": ["2026-12-24", "2027-01-03"],
  "tags": ["returns"],
  "project": "",
  "source_agent": "muse",
  "linked_task": {"app": "reminders", "ref": "…"},
  "created_at": "…", "updated_at": "…", "closed_at": "…",
  "version": 3,
  "url": "https://daybook.example.com/brief/brief_7ee65eea0b52"
}
```

| Field | Notes |
|---|---|
| `title` | Required. At most 200 characters. |
| `sections` | Up to 60. `heading` may be left out. `body_md` is Markdown, with files placed in it: see [Written freely](#written-freely). |
| `cover` | The id of one of its pictures: shown large under the title, and small in lists. A cover that the text already places is not repeated under the title; it is then only the small picture in lists. |
| `display_mode` | `show_to_staff` marks a section to hold up to another person. The page offers it full screen in large type and keeps the screen on. |
| `checklist` | Up to 200 one-line items. An item may be sent as a plain string. Ids (`c1`, `c2`, …) are given when left out and never reused. |
| `attachments` | Files uploaded beforehand, named by id (a plain string will do). 25 MB each. A file a section places in its text is one of them by that alone. |
| `deadline` | A date (the end of that day, local time) or an RFC 3339 time. |
| `date_range` | Two dates, for a trip or anything that spans days; one date twice for a single day. The brief is named at the top of each of those days, and its own page links to the ones among them that have a journal or a report. An empty list takes it off. |
| `tags` | Up to 20. They are the journal's topics too: see [Topics](#the-journal). A list shows them on the brief's row. |
| `project` | The project it belongs to, by the name the project has on the Projects list. The brief's page links to the project, and the project's page lists its briefs. |
| `kind` | The kind it is sorted into: one of the names on your own list, see [Kinds](#kinds). A name that is not on the list is refused; an empty string takes the brief out of its kind. |
| `status` | `active` (in the inbox), `done` (you did what it was for) or `archived` (put away without that). |
| `pinned` | Keeps a long-lived brief on the home page. False by default; it changes nothing for a brief that is there anyway. See [What the home page lists](#what-the-home-page-lists). |
| `attachments`, `loose_attachments` | In a list: how many files the brief has, and how many of them stand on their own, neither placed in the text nor the cover. The page shows the second. |
| `open_lines`, `open_amounts` | In a list: how many lines of its [ledgers](#written-freely) are still open, and what they come to. Worked out when read. |
| `waiting` | Who the brief is held up by, and since when: see [Waiting on someone](#waiting-on-someone). |
| `source_agent` | Who wrote it. The token's name, unless the writer says otherwise. |
| `linked_task` | A task elsewhere that this belongs to. Kept and shown; nothing is written back to that app. |
| `version` | Goes up by one with every change. |

A new brief needs a title and at least one of sections, checklist and
attachments.

**Life cycle.** A new brief is `active`, and on the home page unless it is
one that is kept for the long run. Finished or archived, it leaves the inbox and is named at the top of the page of the day
that happened. It can be reopened. Search finds briefs of any
status, by title, tags, section text, checklist items and file names.

**Changing one.** Fields left out stay as they are. `sections`, `checklist`,
`attachments` and `tags` replace what is there; `add_sections`,
`add_checklist` and `add_attachments` add to it. A checklist item you ticked
stays ticked when an agent rewrites the list, unless the agent sends `done`
for it. The text as it was before each change is kept
(`briefs/<id>/versions/`), and every change is in the brief's log with who
made it.

**Yours to edit and to remove.** On the page a brief has Edit (title,
deadline, tags, sections, checklist, files) and Delete, and the inbox has
New, for one you write yourself. A deleted brief is kept under Recently
deleted for 30 days, where it can be put back or removed for good; after
that the hub removes it, with the files only it used. On the hub's command
line: `daybook brief rm <id>`, `daybook brief restore <id>` and `daybook
brief list --status deleted`.

No token can delete. An agent archives; one that reads or changes a brief
you deleted is told so (`410`), and repeating the `idempotency_key` that
made it does not bring it back.

**Room for files.** The files of briefs and notes together may take
`attachments_max_mb` megabytes (1024 unless you set it; 0 for no limit but
the disk). An upload that would go over is refused (`507`), and so is any
upload while the disk has less than 100 MB free. Settings shows how much is
used. A file that nothing shows any more (uploaded and never attached, or
taken off a brief) is removed 7 days later.

The 1024 is a starting figure, not what Daybook can hold: with photos and
videos, raise it to what the disk has room for (`daybook config set
attachments_max_mb 20000`, or `0` to let the disk decide). On Fly the disk
itself is the smaller thing: `DAYBOOK_DISK_GB=10 deploy/fly.sh <name>` makes
the volume larger and raises this setting with it
([self-hosting](self-hosting.md#the-short-way-flyio)). Files are kept on the
hub only; a collector holds none of them.

**From a collector.** `daybook brief add`, `list`, `show`, `check`, `status`,
`attach`, `tag`, `kind`, `wait` and `zip`, and `daybook kind list`, run on a
machine that joined a hub, act on the hub's briefs with that machine's
device token. Deleting and restoring are done on the hub, and so is changing
the list of kinds.

**All the files at once.** A brief with more than one file has "Download
all" above them: one archive (`.zip`) of every file, under the names they
have on the brief, for the person who has to send fourteen receipts on. A
share link has the same button, and `daybook brief zip <id>` saves the
archive from the command line. The files are put in as they are, not
compressed again.

A file is shown in the browser only if it is a PNG, JPEG, GIF, WebP or PDF,
or a video or recording the browser plays (MP4, MOV, WebM, MP3, M4A, WAV, OGG);
anything else is always downloaded, and every answer says `nosniff`. A file
that came from outside never runs as a page on Daybook's address.

### Written freely

A brief for an errand is a few short headed parts and a checklist. One that
is read is written the way it reads best, and the page does not press it
into a form:

- **A section needs no heading.** A piece that reads straight through is one
  section whose text carries its own `##` and `###`. Chapters are sections
  with headings. A brief with four headings or more lists them, to jump by:
  beside the text on a wide window (chapters, with the parts under each, and
  a mark on the one being read), in a row under the title on a narrow one. A
  section's heading is a chapter and the headings in its text are its parts;
  in a piece written as one section, the `##` are the chapters and the `###`
  their parts. A share link shows the same.
- **Markdown** in `body_md`: headings, lists and numbered lists, tables,
  `> quotes`, `---` rules, `**bold**`, `*emphasis*`, `~~struck~~`, `` `code` ``
  and links.
- **Files in the text.** A line of its own, `![caption](att_…)`, places one
  of the brief's files there: a picture, a video, a recording; any other
  file becomes a link. Lines of that kind that follow each other are laid
  out side by side, two or three across. A placed file is shown where it is
  placed and not again in the list of files, which keeps what is to be
  opened or printed. The file need not be listed under `attachments` as
  well; an id that names no file is refused, with the line that used it. A
  link in a sentence to one of the brief's files, written with the file's
  address on the hub, opens the file on a shared page as well.
- **Something to copy.** Anything in backticks, `` `1234-5678` ``, is copied
  when it is clicked or tapped, on the brief and on its shared page: an order
  number, an address, a phone number, a Wi-Fi password. Write such things in
  backticks and nobody has to select them with a thumb.
- **A QR code.** A block that opens with ```qr is drawn as a QR code of
  the text inside it, with that text under it; words after `qr` are its
  label. A click shows it large, and in a section marked `show_to_staff` it
  is on the page that is held up. Up to 666 bytes (some 220 Chinese
  characters); longer text is shown as text. It is drawn on the page itself, and nothing is sent anywhere.
  Barcodes are not drawn: a shop's barcode has to be the one the shop
  issued, so attach the picture of it.

  ```
  ```qr Scan for the Wi-Fi
  WIFI:T:WPA;S:Home;P:correct horse;;
  ```
  ```
- **A ledger.** A block that opens with ```ledger holds amounts, one to a
  line: `label | amount | note`. The page adds them up, so the totals are
  never typed and never wrong. A line may begin with `[x]` (settled), `[ ]`
  (still open) or `[-]` (shown, not counted); with such marks the ledger
  says what is settled and what is still open beside the total. Words after
  `ledger` are its title. Amounts take a currency sign or a unit (`$41.51`,
  `-$1,200`, `3,000元`, `12.5 kg`); each unit is added up by itself. A line
  the page cannot read as an amount is refused when the brief is written,
  with the number of the line. `get_brief` and `GET /api/briefs/{id}` give
  the sums as `ledgers`, and `daybook brief show` prints them, so an agent
  quotes them and does not add.

  ```
  ```ledger December
  [x] Internet | $41.51 | paid 12/03
  [ ] Electricity, the difference | $10 | asked 12/28
  [-] Utilities before move-in | $148.81 | not ours
  ```
  ```
- **A timeline.** A block that opens with ```timeline holds steps in the
  order they come, one to a line: `what | when | note`. The page draws them
  along a rail, a dot for each: a line that begins with `[x]` is done, one
  that begins with `[>]` is under way and is marked so, and any other
  (`[ ]`, or no mark) is still to come. `when` is shown beside the step as
  it was written (`2027 H1`, `12/03`, `next week`); it is not read as a
  date, and it and the note may be left out. The note takes what a sentence
  takes: a link, something in backticks, a link to one of the brief's files.
  Words after `timeline` are its title. Nothing in it is checked or counted.

  A step is moved along without touching the rest of the text. On the
  brief's own page each dot is a button: a click takes the step from still
  to come to under way, then to done, then back. An agent sends
  `update_brief` with `mark_steps: [{"step": "Wait for the refund", "state":
  "done"}]`, and the command is `daybook brief step <id> <step> done`. The
  state is `done`, `now` or `next`; the step is named by its title, by a
  part of the title no other step has, or by its number over the whole
  brief (1 is the first step of the first timeline). Only the mark in front
  of that line is rewritten, and like a tick on the checklist it keeps no
  version. A shared page and the page held up show the timeline and change
  nothing.

  ```
  ```timeline
  [x] Send the return | 12/03 | label in the files
  [>] Wait for the refund | since 12/05 | 5 to 7 working days
  [ ] Check the card statement
  ```
  ```
- **A link to another brief.** `[[brief_…]]` is shown as a link with the
  title that brief has now, `[[brief_…|words]]` with your words, and a
  Markdown link to this hub's `/brief/<id>` counts as well, whole or as a
  path. The brief that is mentioned lists the ones that mention it, under
  "Linked from": nothing is written there. Links count in the text, in
  ledgers and timelines and in the checklist; not in code, and not in a
  `show_to_staff` section. Only ids are read, never titles. A link to a brief
  that is not there is saved, shown as gone, and named in the `warning` of
  `create_brief` and `update_brief`. The links are worked out from the
  current text each time, so an earlier text put back brings its links back.
- **A cover**: `"cover": "att_…"`, a picture among its files.
- A picture on another site is not shown, only linked: the page loads
  nothing from elsewhere.

On the page, Edit has "Place in text" beside each picture, video and
recording, which puts the line where the cursor is, and "Use as cover"
beside each picture.

For an AI to write a travelogue from your photos it has to see them. Put the
photos into a brief (New, then "Add files", from a phone or a computer; or
`daybook brief attach <id> photo.jpg`) and ask it to write the brief up: it
reads the brief (`get_brief`), looks at each picture (`get_brief_photo`,
which hands a model the picture itself, up to 5 MB) and writes the sections
with each one placed and captioned (`update_brief`). An agent that has the
files itself uploads them with `upload_attachment`.

```json
{
  "title": "Three days in Kyoto",
  "cover": "att_1c0ffee00001",
  "date_range": ["2026-12-05", "2026-12-07"],
  "sections": [
    {"body_md": "Early December, after the crowds.\n\n> One thing a day, and the rest on foot."},
    {"heading": "Day one: Fushimi Inari",
     "body_md": "At the gate by seven.\n\n![The torii at half past seven](att_1c0ffee00001)\n\nGion in the evening:\n\n![A lane](att_1c0ffee00002)\n![The Kamo at night](att_1c0ffee00003)"}
  ]
}
```

A share link shows a brief exactly as you see it, pictures and all, and
hands out its files and no others (see [Share links](#share-links)).

A file of the journal cannot go into a brief, by an id under `attachments`,
by a line in the text or as the cover: a brief can be handed to an agent or
shared, and the journal is neither.

### Kinds

Briefs pile up, and they are not all the same thing: errands that end,
records that never do, plans, trips. Kinds are how you sort them: a short
list of names that is yours to make ("Records", "Plans", "Trips",
"Errands"), with each brief in one of them or in none. Daybook comes with no
kinds; until you add one, everything here is as it was.

**The list is yours.** "Kinds" on the briefs page adds, renames, reorders
and removes them; on the hub's command line, `daybook kind add`, `rename`,
`keep`, `move` and `rm` do the same (`PUT /api/brief-kinds`, yours alone).
Up to 24 kinds, a name up to 24 characters. No token changes the list: an
agent sorts a brief into a kind you have and cannot add one. Renaming a kind
renames it on every brief of it. Removing one removes nothing else: its
briefs are unsorted again.

**What becomes of the finished ones.** Each kind says one of two things:

| | While in progress | Once finished |
|---|---|---|
| Finished ones step aside (the default) | on the home page | folded under the kind's "Finished" line |
| Kept (`keep`) | not on the home page, unless something about it wants you | stay listed with the others, marked "Done" |

The first is for errands: a return, a claim, a form. The second is for what
is never really done: records, plans, travelogues. A brief of a kept kind is
long-lived by that alone (`standing` reads `true` for it), as described
under [Kept for the long run](#kept-for-the-long-run).

**Sorting a brief.** The picker on its page, or the one beside it under
"Unsorted" on the briefs page; `daybook brief kind <id> <name>` (`--clear`
takes it out); `--kind` of `daybook brief add`; `kind` of `create_brief` and
`update_brief`. The name is matched without regard to case and kept the way
your list spells it. One that is not on the list is refused, and the refusal
names the kinds there are.

**Reading by kind.** The briefs page and the sidebar are grouped by kind, in
the order of your list, with the unsorted ones first. `list_briefs`,
`daybook brief list --kind <name>` and `GET /api/briefs?kind=<name>` give
the briefs of one kind, and every list answers with `kinds` (each with
`name`, `keep` and how many briefs are `active` and `done`) and `unsorted`,
so an agent sees the list before it files anything. `daybook kind list`
prints the same.

Kinds do not replace the other two ways of marking a brief: tags are for a
topic that runs across kinds (and across the journal), and work or life is
still its own mark.

### What the home page lists

Not every brief: the ones that want something from you.

- every brief in progress that is not kept for the long run;
- a long-lived one while it [waits on someone](#waiting-on-someone), while a
  [ledger](#written-freely) in it has lines still open, or when you pinned
  it ("Show on home" on its page, `pinned: true`, `daybook brief add --pin`).

They come in this order: time to ask again, deadline passed, deadline within
three days, amounts still open, the rest, and last the ones that wait and
are not yet due. A line above them adds it up ("1 to ask after · 1 due
within 3 days · 2 amounts open").

Before 0.1.26 every new brief was pinned, which made the mark mean nothing.
Pins from then are not counted; pin again the long-lived ones you want
there.

### Kept for the long run

Most briefs are for one errand and end up done. Some are not: goals for a
year, a bucket list, a reference you come back to. A brief of a [kind that
is kept](#kinds) is one of these by that alone. A brief without a kind can
be marked by itself: `standing: true` (`create_brief`, `update_brief`,
`daybook brief add --standing`, or "Keep for the long run" on its page while
you have no kinds). For a brief that has a kind, the kind decides and
`standing` sent for it changes nothing.

A long-lived brief is listed with its kind (or under "Kept" when you
have no kinds), is not counted as in progress (`counts.standing`), is on the
home page only as [said above](#what-the-home-page-lists), and its deadline,
if it has one, is shown without being chased. Its items are ticked like any
other's, and it can still be finished or archived.

### Waiting on someone

Much of what a brief is for stops at somebody else: a refund, an answer from
a landlord, a form that has to come back. Such a brief says so, and Daybook
counts the days.

```json
{"waiting": {"on": "the shop, for the refund", "follow_up_days": 5}}
```

| Field | |
|---|---|
| `on` | Who or what it waits on, in a few words. |
| `since` | The day the wait began. Today when left out. |
| `follow_up_days` | After this many days without a word it is time to ask again. 7 when left out; 1 to 365. |
| `followed_up` | The day you last asked again. The days are counted from it. |
| `waited_days`, `follow_up_due` | Worked out when the brief is read: how long it has waited, and whether it is time to ask. Not stored, and ignored when sent. |

Every list shows it as a coloured mark at the start of the brief's line
("Waiting on the shop · day 6"). When it is time to ask again the mark turns
to the warning colour and says so, and the brief comes first on the home
page, pinned or not.
On its page, "Waiting" in the bar sets it, and the strip under the title has
"I asked again" (the days count from today), "Got an answer" (the wait is
over) and "Change". On the command line: `daybook brief wait <id> "the shop"
--days 5`, `--asked`, `--clear`. An agent sends `waiting` with `update_brief`
or `create_brief`: the same name keeps the wait going, another name starts a
new one from today, and `{}` ends it. Finishing or archiving a brief ends
its wait. The home page is where it shows; nothing is pushed to a phone. A
shared page does not show it: whom you are waiting on is yours.

## Work and life

A brief and a board can be marked `area: "work"` or `"life"` (or left
unmarked): by an agent when it files one (`create_brief`, `update_brief`,
`update_board`), with `daybook brief add --area work`, or with the picker on
the brief's or the board's page. The mark does two things.

**A filter.** Once anything is marked, the home page, the briefs and the
boards offer All / Work / Life. The choice is remembered by the browser.

**Access held to one side.** A token and a guest link can be held to a side:

```sh
daybook token add work-agent --scope briefs:write,boards:read --area work
daybook access invite --name "work laptop" --area work
```

or the pickers beside "Make a token" and "Make an invitation" in Settings.
Whoever is held to a side reaches the briefs and boards marked with it, and
nothing else of the hub, whatever its scopes say:

- A brief or board of the other side, or with no mark, does not exist for
  them: it is in no list and no search, and asking for it by id answers
  "there is no brief". A brief's file likewise.
- A text of their side can mention a brief they may not see. They get the
  words the writer gave the link, or "another brief", and no link. In the
  answers its id reads `other-…`, the same whether that brief is of the other
  side or never was; sent back in a change, it becomes the link it was.
- What they file is of their side, and the mark is not theirs to change.
- Everything that carries no mark is out of reach: the days and their
  reports, the journal, state, numbers and their sources, widgets by
  themselves, devices and settings. The tools for those are not listed to
  such a token, and the routes answer `403`. A widget is seen as part of a
  board of their side.

The journal is always life and the work reports are always work; neither is
marked, and neither is reached by anyone held to a side. If an agent needs
state or numbers, give it a token with those scopes and no side.

## Share links

A link that shows one thing to whoever has it, without a sign-in: a brief, a
day's journal entry, or a day's work report. "Share" on that page, or:

```sh
daybook share add brief_0a1b2c3d4e5f --days 30 --label "family chat"
daybook share add journal:2026-12-28          # 7 days unless told otherwise
daybook share add report:2026-12-29 --days 1
daybook share list
daybook share label shr_… "sent to Mom"       # or "" to remove it
daybook share rm shr_…
```

- It only reads, and shows that one thing as it is when opened: a plan you
  keep changing stays current.
- It shows that thing and its files, and nothing else. A brief: title,
  dates, checklist, sections, attachments; not who filed it, its project or
  its history. A journal entry: the text and the photos and clips it was
  written from; not the lines you jotted down, and not what is still waiting.
  A report: its text; not the day's notes, journal or briefs.
- A shared brief does not say which briefs link to it. Where its text links
  to another one, only the words are shown.
- It lasts 1 to 365 days, or until taken back (`--days 0`). Taken back or run
  out, the page, its data and its files all answer `404` at once. A brief you
  deleted answers `410`.
- Only you make one: on the page, or at the hub's own command line. No token
  reaches `/api/shares` and no tool makes a link. Making and taking back are
  in the audit log; Settings lists every link with how often it was opened.
- A link can carry a label, a note of your own about where it went ("family
  chat", "in the trip doc"), given when it is made or later. It is in your
  lists and nowhere else: nothing served under the link has it.
- The link is `…/s/<32 hex digits>`, shown once; only its hash is kept. Pages
  under it are marked `noindex` and send no referrer.
- A chat app that previews the link is given the title, and the day of an
  entry or a report; none of the text and no picture. A preview does not
  count as an opening. One that was already sent keeps what it showed.
- It works for others only if they can reach this Daybook: a hub on your own
  computer (`listen local` or `lan`) makes links that open nowhere else, and
  the dialog says so.

| Address | |
|---|---|
| `GET /s/{secret}` | the page |
| `GET /s/{secret}/data` | what it is drawn from |
| `GET /s/{secret}/files/{id}` | a file the page shows |
| `GET /s/{secret}/files.zip` | every file of a shared brief, in one archive |
| `GET /api/shares`, `POST /api/shares`, `PATCH /api/shares/{id}`, `DELETE /api/shares/{id}` | yours alone: list, make (`{"kind": "brief", "ref": "brief_…", "days": 7, "label": "…"}`), relabel (`{"label": "…"}`), take back |

## Days and notes

A day has a report (written from what the machines gathered), the notes
added to it, and the briefs that belong to it. A note is a line of your own,
optionally with photos: on the page the composer takes pictures from the
camera or the library and makes them smaller before sending
(`POST /api/notes/files`, then the note with `attachment_ids`). A photo is
kept with the day: it is readable with `days:read`, not `briefs:read`.

Notes are material for the day's report. A report you edited is never
rewritten; material that arrives later is appended to it.

### A day's title

A day has a title, a few words that say what it was about, shown wherever
days are listed. It is the first line of the report, after the date:

```md
# 2026-12-30 Wednesday · Checkout page out to 10%
```

- Whoever writes the report is asked for it. A report from before titles, or
  from a model that gave none, is told by the first clause of its summary.
- You can change it: "Change title" on the day's page, or
  `daybook edit <date> --title "…"` (`PUT /api/day/{date}/title`, yours
  alone). Unlike any other edit this does not freeze the report: it goes on
  being rewritten as material comes in, and your title is kept. `--title ""`
  hands it back.
- `get_day` returns it as `title`. The list of days on the page also carries
  the title of each day's journal entry and shows that one first; with the
  page turned to "work" it shows the report's. A journal title is never in
  anything a token without `journal:read` can read.
- Above the list of days, on a hub, a row filters it: **All**, **Journal**
  (days with an entry or material waiting), **Report** (days with work), and
  a topic. A filter also picks the title a day shows, and opening a day from
  the journal list or a topic lands on its journal. The choice is kept in the
  browser. There is no separate journal page in the sidebar any more;
  `/journal` opens today with the list turned to the journal.
- The sidebar is in two groups. **By day**: Days and Reviews. **By subject**:
  Briefs, Topics and Projects. Each puts its list underneath, so a brief or
  a topic is one click away like a day is. An invited browser has Briefs and
  Boards, with its briefs listed.
- The sidebar can be put away with the button at its top right (or the key
  `[`), and brought back with the one left in the corner of the page; the
  browser remembers. On a window under 900px it is a drawer: ☰ or a swipe to
  the right opens it. A swipe from the very edge of an iPad's screen goes
  back a page instead: that gesture is the system's, and a page cannot turn
  it off.
- A bar runs above every page. It says which part the page belongs to and
  goes there; once the heading has scrolled away it holds the title, and on
  a brief Edit and Share. A shared page has no such bar.
- The parts point at each other. A day names, under its date, the briefs
  that cover it (`date_range`) or were closed on it. A brief links to its
  days and to its project; a project's page lists its briefs; a topic's page
  lists the entries and briefs that carry it.

## The journal

A private diary beside the work reports. On the page a day is one page that
holds both: with an entry and a report, the entry is the page and the report
a card beside it, or under it where the window is narrow; while the journal
has only material, the report is the page and the journal the card. With one
of them, that one has the page and the other is a small way in underneath. The
sidebar's list of days can be held to the days that have a journal, or to
those that have a report. Each side has its own Share: a link to the journal
never carries the report, nor the other way round.
The two are kept apart on purpose:
a report is a record of work, written again from what the machines gathered,
and may be read by an agent you gave the days to; the journal is what you
say about your own day, with your photos, and nobody reads it unless you
name it.

**What reads what.** One direction only. An entry of the journal may be
written with that day's work report as context, while you allow it
(Settings → Journal; on by default). A work report is never written from
the journal: no line, title or photo of it is among the report's material.

**Who gets in.** The `journal` scope is not part of `all`. A token made with
`all`, even with `admin`, lists no journal tool and gets `403` on every
journal route; a guest link likewise. A machine of yours that joined is the
exception you make by joining it: its token carries `journal:write`, so that
`daybook journal` works there, until you narrow it (`daybook device scope
<name> all`, or Settings → Devices). Search with
`days:read` or `briefs:read` never returns the journal. The audit log says
that an agent added to or wrote a day, never what.

**Material and entry.** A day of the journal has two things:

- *Material*: what was dropped into the day. A piece is a few lines (up to
  4000 characters), up to 20 files, or both, with the time it was added. On
  the page: the box under the journal on a day's page, the "To the journal"
  button on the home page, or `daybook journal add`.
- *The entry*: the day written up, in Markdown, at most 60 000 characters. A
  first line `# Title` is its title. A line of its own,
  `![a caption](att_…)`, places one of the day's photos, clips or
  recordings there; files the entry does not place are shown after it.
  Besides what a brief's text takes, `==words==` are highlighted.

A piece of material is *pending* until an entry was written from it. Material
added after the entry exists is pending again, and the page offers to work it
in. A day that has not begun has no journal.

**Where, and the weather.** A piece of material can carry the place it was
written at ("Place" in its box), and a day can be given places of its own
(the line under the date). Nothing is located unless you press "Use where I
am now", which a browser allows only on an HTTPS address or on the computer
itself; a name can be typed, a town looked up, and a place used before is
offered again and recognised when you are within about 1.5 km of it.

A place with a position brings the day's weather. The hub reads it from
[Open-Meteo](https://open-meteo.com/), which needs no key: when the day is
opened on the page, read by an agent, shown with `journal show` or written
up, never while something is being added. The weather of a day that is not
over is a forecast and is read again, at most every 3 hours, until the day
has ended there. Up to 4 places a day are asked for.

- A position is kept to 0.01 degree (about 1 km) and sent to Open-Meteo as
  0.1 degree (about 10 km), with the day. Looking up a town sends the name
  you typed. "Read the weather for days that have a place" under Settings →
  Journal, or `daybook journal style --weather off`, stops all of it.
- Both belong to the journal and its scope: they are in no work report and
  on no shared page (words of the entry itself are shared as written).
- Whoever writes the entry gets them as background, to be named only where
  they belong.
- An agent can file a place you told it, and cannot move one you have or
  take one away.
- Open-Meteo's free service is for non-commercial use, and its data is
  CC BY 4.0.

**Who writes the entry.**

| | Sees photos | How |
|---|---|---|
| You | yes | "Write it myself" / "Edit" on the day (the editor below), or `daybook journal write` |
| An AI of yours over MCP, given `journal:write` | yes, with `get_journal_photo` | "write up today's journal" in that AI |
| The hub's own model | no: it is given your words, and each file's kind, id and name | "Have AI write it up" on the day, or `daybook journal draft` |

The hub's own model is the device named by `summarizer_device` when there is
one (the day's words are sent to it, and it writes with its own
`review_cmd`), else the hub's `review_cmd`, else its `summarizer_cmd`. A hub
with none of them says so and writes nothing. No model is shown a video or a
recording: it goes by what you wrote next to it.

**The editor.** Writing or editing an entry on the page shows it as it will
read: a title (the entry's first line, `# Title`), a row of tools (heading,
bold, highlight, strikethrough, lists, quote, divider, photo or video,
link), the text with its photos in place and a caption under each, and the
entry's topics. What it saves is the same Markdown everyone else writes. A
photo put in there joins the day's material; one taken out of the text again
is not deleted, it waits as material. Before it opens an entry the editor
draws the text both ways, and an entry it could not hand back unchanged (one
with an HTML comment, say) is edited as Markdown instead; "Markdown" in the
tool row switches by hand. What is being written is kept for that browser
tab until it is saved or given up, so a phone that drops the page gives the
text back.

**Topics.** An entry can carry up to 20 tags, and they are the same topics a
brief's `tags` are: lower-case, without the `#`, one spelling however they
were typed. `GET /api/tags` lists the topics in use with how many entries and
briefs carry each (the page `/tags`, Topics in the sidebar, shows that
list); `GET /api/tags/{tag}` and the page `/tag/{tag}` list what carries
one. They are set with the entry (`tags` of `write_journal`, of
`PUT /api/journal/{date}` and `--tag` of `daybook journal write`) or by
themselves (`set_journal_tags`, `PUT /api/journal/{date}/tags`,
`daybook journal tag`); removing the entry removes them. A brief's are its
`tags` (`create_brief`, `update_brief`, `--tag` of `daybook brief add`,
`daybook brief tag <id>`, the Tags field of its form). Nothing else has to
be kept: a topic that nothing carries any more is gone. What a caller is
shown follows its scopes: the journal's topics and entries only with
`journal:read`, the briefs' with `briefs:read`, and a caller held to one side
gets the briefs of that side and nothing of the journal.

**Whose text it is.** Every text an entry ever had is in its history, with
who wrote it (`/api/history?doc=journal:<date>`, "History" on the day), and
can be brought back. An agent that replaces an entry has to have read it:
`write_journal` on a day that has one needs `if_version` and is refused with
`409` when the entry moved on, so an edit of yours made meanwhile is not
written over. Only you remove an entry or a piece of material.

**Your voice.** Settings → Journal holds, and `get_journal_day` hands to an
agent as `style`:

- `instructions`: how you want entries written, in your words (up to 4000
  characters). Empty means a few plain paragraphs in the first person,
  without headings, lists or a summing up.
- `examples`: up to 8 entries you wrote before and pasted in (8000 characters
  each), and the newest 3 entries marked as an example. The page no longer
  offers the mark on each entry; the ones marked before are listed under
  Settings → Journal, where the mark can be taken off
  (`PUT /api/journal/{date}/sample`).
  They are for tone, length and form; the instructions tell the model to take
  none of their content.

```sh
daybook journal add "带孩子去了海边" --attach beach.jpg
daybook journal add --date 2026-12-28 "补一句：那天下雪了"
daybook journal add "在外滩走了走" --place 上海 --at 31.22,121.46   # --at once per place
daybook journal add --place 上海 --date yesterday                  # the day itself
daybook journal show                 # today: the entry, and what is pending
daybook journal draft                # the hub's model writes it up; --rewrite starts over
daybook journal write --file entry.md --tag travel --tag family
daybook journal tag                  # today's topics; with words, sets them; --clear takes them off
daybook brief tag brief_1a2b3c travel   # a brief's topics, the same way
daybook tag list                     # every topic, with how much carries it
daybook tag show travel              # the entries and briefs under one
daybook journal style "短一点，口语，不要小标题" --report off
daybook journal sample add --file old-entry.md --title "去年冬天"
```

They work on the hub and on any machine that joined it and was left the
journal (`journal:write`, which a device has unless you narrowed it): there
the line, the files and the entry are sent to the hub. `journal draft` asks
the hub's own model; an agent on that machine reads the day with `journal
show` and saves what it wrote with `journal write`.

**Files.** A photo is made smaller by the page before it is sent. A video or
a recording may be up to 100 MB (anything else 25 MB); it is stored as it
is, not transcoded, so what plays is what your browser can play: a phone's
own recordings play in Safari, and not always elsewhere. Journal files count
toward the same room as other files (`attachments_max_mb`). They are served
from `/api/journal/files/{id}`, in ranges, so a clip can be scrubbed; the
page keeps no offline copy of them.

A file is the journal's when it was uploaded for it. Naming the id of a
brief's file, a note's photo or a file somebody else uploaded in
`add_journal_material` is refused: it would move that file behind the
journal's scope, or hand it to whoever reads the journal.

## State

Values you define, visible from every machine and to every agent, with one
thing a note cannot do: **only one holder has a claim at a time**.

```json
{
  "namespace": "shared-sequence", "key": "Q",
  "value": {"branch": "load-test"},
  "claimed_by": "project-x", "claimed_at": "2026-12-24T20:11:02-08:00", "expires_at": "…",
  "note": "load test until Friday", "project": "project-x",
  "updated_at": "…", "updated_by": "agent:muse", "updated_by_device": "devbox",
  "version": 3
}
```

A state is named `<namespace>/<key>`, each a short plain name (letters,
digits, dots, dashes, underscores). The value is any JSON; Daybook gives it
no meaning.

```sh
daybook state claim shared-sequence/Q --by project-x --note "load test until Friday"
daybook state get shared-sequence/Q
daybook state release shared-sequence/Q --by project-x
daybook state set env/staging '{"branch": "main"}'
daybook state history shared-sequence/Q
```

| Operation | What happens |
|---|---|
| claim | Free: the holder gets it. Held by the same holder: kept (`already_held`). Held by someone else: refused, `409` over REST and exit code 1 from the command, with who holds it and since when. Many claims at the same moment: exactly one wins. |
| release | Only the holder's own claim is released: the caller names the holder (`by`). Releasing somebody else's is `--force`, which is yours alone; a token cannot. |
| transfer | The holder hands it to another holder. |
| set | Writes the value, with `if_version` if given. The claim is left as it is. |
| ttl | `--for 2h` or `ttl_minutes`: the claim lets go by itself, and the history says so. |
| history | Every claim, release, transfer, set and expiry, with who and from which machine. Kept when the state is removed. |

A claim's note belongs to that claim: it goes when the claim is released and
does not pass to the next holder.

On a collector the same commands work and are passed on to the hub, so a
claim made on a dev host is seen at once on the phone and on every other
machine. Removing a state (`daybook state rm`) is done on the hub, by you.

## Metrics and sources

A **metric** is a number over time, under a project: `dau` of `project-a`.
A **source** is where numbers come from. A **snapshot** is one reading of a
source: its numbers on one day. However they arrive, the numbers of a
snapshot become points of metrics, so a history builds up even where the
original dashboard shows only the present.

Three ways in:

```sh
daybook metric report build_seconds 412 --project web --unit s          # one number
daybook metric snapshot "Project A" "DAU=12345, Conversion=4.8%"         # numbers you read yourself
daybook metric source add '{…}'                                          # Daybook reads them by itself
```

A source that is read by itself:

```json
{"name": "Project A dashboard",
 "project": "project-a",
 "kind": "url_json",
 "runner": "hub",
 "schedule": "daily 08:00",
 "source_url": "https://stats.example.com/dash/a",
 "recipe": {
   "endpoint": "https://stats.example.com/api/summary?site=a",
   "headers": {"Authorization": "Bearer {env:DAYBOOK_STATS_TOKEN}"},
   "extract": [
     {"label": "DAU", "path": "$.data.dau"},
     {"label": "Conversion", "path": "$.data.cvr", "unit": "%"}]},
 "privacy": {"upload": "stats_only"}}
```

| Field | |
|---|---|
| `kind` | `url_json` (an address that answers JSON, read with paths), `url_text` (a page, read with regexes), `command` (the *name* of a command listed in `metric_cmds` on the machine that runs it), `push` (nothing is read; numbers are reported). |
| `runner` | `hub`, or the name of a device that reads it from inside its own network. |
| `schedule` | `daily HH:MM`, `hourly` or `manual`. |
| `source_url` | Where a person opens the detail; the card links there. |
| `path` | `$.data.dau` · `$.rows[0].n` · `$.rows[-1].n` · `$["odd key"]` · `$.rows[name=dau].value` · `$.rows[*].n \| sum` (also `count avg min max first last`). |
| `privacy.upload` | `stats_only` keeps the numbers. `raw` also keeps what was answered, so that another number can be read out of old days later (`backfill_metric`). |

What a recipe is: a fixed description that is carried out the same way every
time. No model takes part in reading a source.

**Who may start one.** A source you add in a terminal on the hub starts at
once. One proposed by an agent or from a collector is saved switched off
and shown under Boards → Sources with everything it would do; it starts
when you press Enable there (or `daybook metric source enable`). A recipe
that is changed later waits for you again. No token and no tool can enable
a source.

**Where it may reach.** Read by the hub, a source's address has to be a
public one: loopback, private and link-local addresses are refused, and the
check is made when each connection is opened, so a name that resolves
somewhere else the second time, or a redirect, does not get through. A
request that carries a credential is never followed to another host. A
source inside a private network names a device as its `runner`; that machine
asks the person there once before it starts reading, and sends the hub the
numbers, not the page.

**Credentials.** A recipe never holds one. It names it as `{env:NAME}`; the
value is set on the machine that reads the source with `daybook secret set
NAME`, kept there in a file only you can read, sent only to that source's
address, and never to the hub.

**A command.** `kind: command` names an entry of `metric_cmds` on the runner
(`signups=psql -Atc 'select count(*) from users'`); the recipe can pass plain
words as arguments and never supplies a command line. `metric_cmds` is
changed only by you, on that machine.

**Freshness.** Every source says how fresh it is: `proposed` (waits for
you), `off`, `waiting` (never read yet), `ok`, `stale` (not read when it was
due) or `error` (the last reading failed, with why). A card whose reading
failed says so and shows which day its numbers are from; old numbers are
never shown as today's.

A snapshot holds `stats` (label, value, unit), optionally `summary`,
`series` and, with `raw`, what the source answered. The card shows each
number with its change since the reading before.

## Boards and widgets

A board is an arrangement of widgets. `board_home` is shown at the top of the
home page; a board with a `project` is shown on that project's page; the rest
are under Boards. A phone shows one column, a wide screen four.

A widget is a query and a way to draw it. It holds no data: it is read anew
each time it is shown, so yesterday's widget shows today's numbers without
anyone touching it.

```json
{"title": "Project A: DAU, last 30 days",
 "data_query": {"project": "project-a", "metric": "dau", "range": "30d"},
 "renderer": "chart",
 "spec": {"type": "calendar"}}
```

`data_query`, one of:

```
{"metric": "dau", "project": "project-a", "range": "30d", "bucket": "day", "agg": "last", "weekdays": [1,2,3,4,5]}
{"series": [{"metric": "dau", "name": "DAU"}, {"metric": "signups"}], "range": "12w", "bucket": "week", "agg": "sum"}
{"source_id": "src_…"}        a source: its latest reading, or for a chart every number it reads
{"state": "shared-sequence"}  shared state: a namespace, or namespace/key
```

| Renderer | What it shows |
|---|---|
| `stat` | One number with its change and a small trend. |
| `chart` | Line, area, bar, scatter, heatmap, calendar or pie. |
| `table` | Rows: one per day from a metric query, or literal rows. |
| `markdown` | Text. |
| `snapshot` | The latest numbers of a source, each with its change, how fresh it is, and a link to where they come from. |
| `state` | Shared state as a table: what, who holds it, since when. |
| `embed` | Another site's page in a frame. Shown once you allowed that site. |
| `html` | Your own HTML, CSS and script, in a frame that can reach nothing. |

**Charts.** A chart is described as an ECharts option in plain JSON, or in
short as `{"type": "line"}`. Daybook reads the part of the option it
understands (the axes, the series with their types, names and data, where
`"$0"` stands for the first queried set) and draws it itself, on the hub, as
SVG: no chart library is loaded and nothing in a spec is ever executed. A
spec is checked before it is saved:

- anything that would hold code is refused, wherever it sits in the option:
  a `formatter`, a `renderItem`, a callback or handler, a string that is a
  function or an arrow function, `javascript:`, `<script`;
- a second value axis is refused (two measures of different scale are two
  charts);
- colours and fonts are the theme's: a spec does not choose them, so charts
  made on different days by different models look like one set, in light
  and in dark.

Every chart has the table of the numbers behind it, on the page and in what
`preview_widget` and `get_board` answer, so a model checks what it drew
against what was asked.

**`html`** runs in a frame with `sandbox="allow-scripts"` and no origin of
its own, under a policy that allows no network at all: it cannot reach
Daybook's routes, its cookies, the page around it, or any other site. The
queried data is handed in as `window.DAYBOOK.data`, and the theme's colours
as CSS variables. **`embed`** takes an HTTPS address and shows nothing until
you allowed that site, on the widget itself.

Removing a widget takes it off every board and keeps it for 30 days
(`daybook widget restore`). Removing a board keeps its widgets.

## Devices and jobs

```sh
daybook device add devbox          # on the hub: prints the command for that machine
daybook join https://daybook.example.com --token dbk_…     # on the machine
```

From then on the machine sends every quarter of an hour and when asked,
with `daybook push --watch` kept running by launchd or systemd. Its token
is its own: it can send what the machine gathered, take the jobs meant for
it, and do on the hub what the `daybook` commands run there ask for, as far
as you let it ([The command line and the tools](#the-command-line-and-the-tools)).
`daybook device rm` on the hub, or `daybook leave` on the machine, ends it;
what was sent is kept.

**What is sent.** One record per machine per day, in the format `daybook
export` prints: the prompts you typed (cut to `prompt_chars`, with keys and
tokens in well-known shapes masked), the project, folder and branch each was
typed in, the names of the files a session changed, commit subjects and
version tags, calendar titles, finished tasks, notes, and what your own
`source_cmds` print. Code, diffs and the assistant's answers are not in it,
except for what you pasted into a prompt. Sending a day again replaces that
machine's record of it, so a repeated or late push does no harm; a day is
sent again only when its record changed. With the hub out of reach nothing
is lost: the records stay on the machine and go with the next push.

There are no levels of detail: a record goes as it is. What is to stay on a
machine is kept out of the record there, before joining, because joining
sends the last days at once: `daybook config add exclude <folder>` leaves out
the sessions and commits of a folder, and `daybook config add
disabled_sources <source>` a whole source, such as `lark` for the calendar.
`daybook export --from <time>` prints what this machine would send. A
machine that one of the 0.1.26 betas had set to send less (`push_detail`)
sends nothing after the update until you run `daybook config reset
push_detail` on it; `daybook doctor` says so there.

**Reports.** They are written on the hub, from every machine's records, at
the report times, whether or not any collector is on. A day that is over is
brought up to date once more, twenty minutes after midnight in the hub's
time zone: a collector sends every quarter of an hour, so by then the
evening is on the hub. That run starts from the hub's page server
(`daybook run --close` is the same by hand), calls no model for a day with
nothing new, and, like every run, looks `catchup_days` back. A hub that was
off at that hour does it when it is next on, and a hub that has a device
write for it waits until that device is online. The AI command line
is the hub's own (`summarizer_cmd`), or, for a server where nobody is logged
in to one, a device's: `daybook join … --lend-model` on that machine and
`daybook config set summarizer_device <name>` on the hub, or "Let it write"
on that device's row under Settings → Devices. The hub then sends that
machine the text to write from, never a command, and waits for it to be
online. This holds for a hub whose own `summarizer_cmd` is `none`, as in the
container image. That device writes the rest too: month, quarter and year
reviews, roadmap drafts, the journal and the year's letter. The hub says
which kind of writing it is and the device picks among its own commands:
`summarizer_cmd` for a report, `review_cmd` for a review, a roadmap or the
journal, and for the letter the strongest model that answers. A device on a
version from before 0.1.26-beta.5 writes them all with `summarizer_cmd`.
These are asked for when you ask, so they need that machine online then. Where nobody writes, the buttons that need a model stay on
the page and say what is missing and the ways to get it.

**Whose settings are whose.** Every setting is one machine's own, kept in
that machine's `config.json` and changed there: `daybook config set`, or
Settings on that machine's own page (`http://localhost:7788`). The hub's
settings say how reports are written, who gets in and which devices are
joined. A collector's say what it gathers, which is also what it sends
(`disabled_sources`, `scan_roots`, `repos`, `exclude`, `authors`). `daybook config list --json` gives each setting a `group`
(`collect`, `send`, `write`, `serve`, `machine`) and, where it does
something on one kind of machine only, `for` (`hub` or `collector`); the
Settings page lists a machine's own under those headings.

The hub's Sources page shows three things: what the hub's own machine
gathers (one line on a server, which has nothing to gather), what each
device gathers, and how the hub runs. For each device it lists the sources
of its last push with their state, and the sources switched off there. A
collector reports these with every hello:

```json
{"version": "0.1.26", "platform": "darwin/arm64", "capabilities": ["model"],
 "collect": {"disabled_sources": ["lark"],
             "scan_roots": 2, "repos": 0, "exclude": 1, "authors": 0}}
```

The lists that hold paths and addresses are counted, not sent: the name of
an excluded path is the very thing that was to stay on the machine. From
that page a source can be switched off or back on and one more path
excluded. Each of these is a `collector.config` job, so it
changes nothing until the person at that machine allows it. A device on a
version from before this reports no `collect`, and the page says so.

**Jobs.** The hub can ask a machine for one of these, and nothing else:

| Job | What the machine does | Asks there first |
|---|---|---|
| `collect.now` | gathers and sends now | no |
| `source.discover` | lists the git repositories under a folder of the home directory: their paths, nothing in them | yes |
| `source.enable` | starts reading commits from repositories or folders, or switches a built-in source back on | yes |
| `collector.config` | changes one of its own collection settings (`exclude`, `authors`, `disabled_sources`) | yes |
| `collector.update` | installs the newest Daybook release and starts its sender again | no |
| `metric.fetch` | reads an enabled source from inside its network | once per source |
| `model.run` | writes a text with its AI command line, when `lend_model` is on. `use` (`review`, `letter`) names the kind of writing and picks among that machine's own commands | no |

The first five can be asked by you, the page or an agent with `admin:write`;
the last two are the hub's own. **There is no job that runs a command.**

**Updating a machine from the hub.** Settings → Devices lists each device's
version and offers Update where it differs from the hub's; `daybook job add
devbox collector.update` asks the same. The hub chooses the moment and
nothing else: the machine asks the release feed it is set to
(`update_repo`, `update_channel`), installs only a download signed with the
release key that is in its own copy, never an older version, keeps the
version it replaced under `backup/`, tells the hub how it went, and then
starts its sender again. That is why nobody has to be at the machine. A
machine with `update_check off` refuses, and one in a container is updated
with a new image instead.

How a job travels: the collector asks the hub (`POST /api/device/poll`, held
open for up to 25 seconds), so the machine needs no open port. Each job is
signed with a key only that device and the hub have, and carries when it
expires (a week unless said otherwise); a job that is not signed for this
machine, or is past its time, is not run. One that asks first waits as
`awaiting_approval`: on a Mac a dialog names what is asked; on any machine
`daybook job list` shows it and `daybook job allow <id>` or `daybook job
deny <id>` answers. With the machine off the job waits as `pending` and says
which machine it waits for.

Statuses: `pending`, `awaiting_approval`, `running`, `done`, `failed`,
`refused`, `expired`, `cancelled`. Who asked for a job is in the audit log;
how it ended and what it brought back is in the job (`daybook job show`).

## REST

The same operations for a script. Bodies and answers are JSON
(`snake_case`); an error is `{"ok": false, "error": "…", "hint": "…"}` with
`400` for a mistake in the request, `401`, `403`, `404`, `409` for a stale
`if_version` or a claim that is taken, `410` for a brief you deleted, `413`
for a file over 25 MB, `507` when the room for files is used up.

| Route | Scope | |
|---|---|---|
| `GET /api/briefs?status=active\|done\|archived\|all\|shown` | `briefs:read` | `{briefs, counts, kinds, unsorted}`. `shown` is what a list shows by default: the ones in progress, and the finished ones of kinds that are kept. `&kind=<name>` and `&project=<name>` keep the briefs of one kind or project; the counts stay those of all. |
| `PUT /api/brief-kinds` | yours alone | `{"kinds": [{"name": "Records", "keep": true, "was": "Archive"}, …]}`: the whole list, in order. `was` names the kind a line used to be, which is how one is renamed; a kind no line claims is removed. `{ok, kinds, unsorted}`. |
| `POST /api/briefs` | `briefs:write` | Body: a brief. `{ok, created, brief}`. An `Idempotency-Key` header works like the field. |
| `GET /api/briefs/{id}` | `briefs:read` | `{brief, log}`, and `ledgers` when its text holds any: each one's totals. `links_to` and `linked_from` when there are any: `{id, title, kind, status, url}` of the briefs it links to and of those that link to it, as far as the caller may see them. |
| `GET /api/briefs/{id}/files.zip` | `briefs:read` | Every file of the brief, in one archive. `404` when it has none. |
| `PATCH /api/briefs/{id}` | `briefs:write` | The fields to change. `mark_steps: [{step, state}]` moves steps of a timeline along. |
| `POST /api/briefs/{id}/check` | `briefs:write` | `{"item": "c1", "done": true}` |
| `POST /api/attachments?name=…` | `briefs:write` | The body is the file. `{ok, attachment}` |
| `POST /api/briefs/{id}/attachments?name=…` | `briefs:write` | The same, added to the brief. |
| `POST /api/notes/files?name=…` | `days:write` | A photo for a note. |
| `GET /api/journal?from=…&to=…&limit=60` | `journal:read` | `{days, today}`: the days that have an entry or material, newest first. |
| `GET /api/journal/{date}` | `journal:read` | `{day, writer, has_report}`; `day` is `{entry, material, pending, places, weather, weather_due}`. |
| `POST /api/journal/{date}/places` | `journal:write` | `{"name": …, "lat": …, "lon": …}`: gives the day a place. A known name needs no position. |
| `POST /api/journal/{date}/weather` | `journal:write` | Reads the weather the day is missing (`weather_due`), and answers the day. |
| `GET /api/journal-places` | `journal:read` | `{places, weather}`: the places used before, and whether the weather is read. |
| `GET /api/journal-places/search?q=…&lang=zh` | `journal:write` | Towns by that name, from Open-Meteo. |
| `POST /api/journal/{date}/material` | `journal:write` | `{"text": …, "attachment_ids": […], "place": {"name": …, "lat": …, "lon": …}, "idempotency_key": …}`; `place` is optional. |
| `PUT /api/journal/{date}` | `journal:write` | `{"text_md": …, "if_version": n, "used_material_ids": […], "unused_material_ids": […], "tags": […]}`. Stale: `409`. `unused_material_ids` makes pieces pending again; `tags` left out keeps the topics. |
| `PUT /api/journal/{date}/tags` | `journal:write` | `{"tags": […]}`: the entry's topics, replacing the ones it has. |
| `GET /api/tags` | any token | `{tags: [{tag, count, journal, briefs}]}`, of what the caller's scopes read. |
| `GET /api/tags/{tag}` | any token | `{tag, journal, briefs, tags}`: the entries and briefs that carry it. |
| `POST /api/journal/files?name=…` | `journal:write` | A photo, a clip (up to 100 MB) or a recording for the journal. |
| `POST /api/journal/{date}/draft` | `journal:write` | Has the hub's own model write the day up. `{"rewrite": true}` starts over. |
| `GET /api/journal-style`, `PUT /api/journal-style` | `journal:read`, `journal:write` | How the journal is written: `instructions`, `use_report`, the examples; and `use_weather`. |
| `PUT /api/journal/{date}/sample` | `journal:write` | Marks a day's entry as an example of your voice, or unmarks it. |
| `GET /api/journal/files/{id}` | `journal:read` | The file, in ranges when asked. |
| `GET /api/attachments/{id}` | by what it belongs to | The file. `?download=1` saves it instead of showing it. |
| `PUT /api/upload/{ticket}` | none | The one-time address `upload_attachment` hands out. |
| `GET /api/state?namespace=…` | `state:read` | `{states, namespaces}` |
| `GET /api/state/{ns}/{key}` | `state:read` | `{state, history}` |
| `PUT /api/state/{ns}/{key}` | `state:write` | `{"value": …, "note": …, "if_version": n}` |
| `POST /api/state/{ns}/{key}/claim` | `state:write` | `{"by": "project-x", "note": …, "value": …, "ttl_minutes": n}`. Taken: `409` with the `state`. |
| `POST /api/state/{ns}/{key}/release` | `state:write` | `{"by": "project-x"}` |
| `POST /api/state/{ns}/{key}/transfer` | `state:write` | `{"by": "project-x", "to": "project-y"}` |
| `GET /api/metrics?project=…` | `metrics:read` | `{metrics}` |
| `GET /api/metrics/series?metric=…&project=…&range=30d&bucket=day&agg=last` | `metrics:read` | The values, the latest, the one before and the change. |
| `POST /api/metrics/points` | `metrics:write` | `{"metric": "dau", "project": "project-a", "value": 12345, "unit": "", "ts": "…"}`, or `{"points": […]}` |
| `GET /api/sources`, `GET /api/sources/{id}` | `metrics:read` | Sources with their freshness and latest numbers. |
| `GET /api/sources/{id}/snapshots?from=…&to=…&limit=30&raw=1` | `metrics:read` | Readings by day. |
| `POST /api/sources`, `PUT /api/sources/{id}` | `metrics:write` | A source. With a token it is saved switched off. |
| `POST /api/sources/{id}/snapshots` | `metrics:write` | A reading: `{"stats": [{"label": "DAU", "value": 12345}], "summary": …}` |
| `GET /api/boards`, `GET /api/boards/{id}` | `boards:read` | |
| `PUT /api/boards/{id}` | `boards:write` | `title`, `project`, and `widgets`, `add` or `remove`. |
| `GET /api/widgets`, `GET /api/widgets/{id}/view` | `boards:read` | The widgets; one as it is shown now. |
| `POST /api/widgets`, `PUT /api/widgets/{id}` | `boards:write` | A widget. |
| `POST /api/widgets/preview` | `boards:write` | Checks and draws; saves nothing. |
| `DELETE /api/widgets/{id}` | `boards:write` | Puts it away for 30 days. |
| `POST /api/widgets/{id}/restore` | `boards:write` | Brings it back, on no board. |
| `DELETE /api/boards/{id}` | `boards:write` | Removes the board and keeps its widgets. |
| `GET /api/glance` | `days:read` | Today at a glance, as a menu bar shows it: activity by project and machine, and what the last report left open. A device is also told its own name (`you`). |
| `POST /api/carryover/{date}/{id}` | `days:write` | `{"action": "dismiss"}`: stop showing an item the report of that day left open. |
| `POST /api/device/hello`, `/api/ingest`, `/api/device/poll`, `/api/device/jobs/{id}` | `device:write` | A collector's own. |
| `POST /mcp` | any token | |
| `GET /healthz` | none | `ok`, to anybody, and nothing else: for whatever keeps the hub up to ask whether it answers. |

The page uses the same routes, without a token. What only the page reaches,
signed in in full, and no token ever does: the reports and notes as the page
edits them, the settings, tokens and connected apps, devices and jobs (an
agent uses the `admin` tools instead), the sign-in settings, enabling,
running and removing a source, removing a state, removing an
entry or a piece of material of the journal
(`DELETE /api/journal/{date}`, `DELETE /api/journal/{date}/material/{id}`),
what a device may do (`PUT /api/devices/{name}`), deleting a brief
and the trash (`DELETE /api/briefs/{id}`, `GET /api/trash/briefs`, `POST
/api/trash/briefs/{id}/restore`, `DELETE /api/trash/briefs/{id}`), how much
room the files take (`GET /api/storage`), asking the model one question to
see whether it answers (`POST /api/status/model`), allowing a site to be
embedded, the backup, and updates.

## Backup and moving

```sh
daybook backup                         # daybook-<host>-<date>.tar.gz in this folder
daybook restore daybook-mac-….tar.gz   # on the machine it moves to
daybook init                           # there: puts the schedule and the page back
```

The file is a `.tar.gz` of the data folder as it is: reports and notes as
Markdown and JSON, briefs with their files, state, numbers, boards, tokens
(as hashes) and the audit log, with a small manifest. It opens with any
archive tool, which is what makes it the export as well. Settings →
Backup and moving on the page downloads the same file.

Left out: logs, downloads, and what belongs to one machine alone (its place
on a hub, what it already sent). The credentials of metric sources and the
access code go in only with `--with-secrets`; such a file lets whoever
holds it in.

`restore` unpacks beside the data folder, takes only plain files that stay
inside it, and moves what was there before to a folder next to it; it never
deletes. Tokens and devices from the backup keep working when the hub is
reached at the same address. Passkeys are tied to the address they were
made for; under a new address, sign in with the access link and add one
again. A collector follows the hub to a new address with
`daybook join <new address> --token "$(cat ~/.daybook/hub-token)"`.

## Without a connection

Over HTTPS, or on the computer itself, the page keeps a copy of itself, of
the home page's data, and of every brief in progress with its attachments
(up to 15 MB each). With no connection those open as they were, under a line
that says so; ticking and archiving wait for the connection. Copies of briefs
that left the inbox are dropped, and all of them are dropped from a device
whose access was taken back.

Browsers do not allow this over plain HTTP to another device, so a phone on
the same network that opens `http://192.168.…` has no offline copy.

## On disk

In `~/.daybook` (or `DAYBOOK_HOME`), beside the days:

```
days/<date>/                   the report, and each machine's record of that day
briefs/<id>/brief.json         a brief; log.jsonl and versions/ beside it
brief-kinds.json               the kinds of briefs, in your order
trash/briefs/<id>/             a brief you deleted, for 30 days
attachments/<id>/              meta.json (name, type, size, sha256, who, whose) and data
journal/<date>/                entry.md (history/ beside it), material.jsonl, meta.json,
                               around.json (the day's places and weather)
journal/places.json            the places used before
journal/style.json             how the journal is to be written, and the pasted examples
states/<ns>/<key>.json         a state; <key>.log.jsonl is its history
metrics/<project>/<metric>.jsonl   the points of a metric
snapshots/<source>/            a source's readings, one per day
metric-sources.json            the sources and their recipes
boards.json                    boards, widgets, and the sites you allowed to be embedded
devices.json, jobs.json        the collectors, and what was asked of them
shares.json                    share links: what each shows, until when, its hash; never the link
tokens.json                    tokens: name, scopes, side if held to one, hash; never the secret
oauth.json                     apps that signed in: clients and connections, as hashes
access.json                    browsers signed in (as hashes), passkeys (public keys)
audit.jsonl                    what was done with tokens, and who was let in
idempotency.json               keys seen in the last three months
secrets.env                    credentials of metric sources read here; only you can read it
local.key                      what this machine's own programs show the server; only you can read it
veil.key                       what ids are hidden with from callers held to a side; only you can read it
```

`local.key` is how the menu bar app is let in when the hub listens to the
internet (`listen public`), where a request from this machine counts for no
more than one from anywhere. The app reads the file and sends it as
`X-Daybook-Local`; the server takes it only from this machine itself. It is
made on first start, is not in a backup, and deleting it makes a new one.

On a collector: `hub-token` (its device token), `pushed.json` (what was
sent), `push-status.json` (how the last try went), `device-jobs.json` (what
the hub asked and what was answered).

Everything is a file you can read. Copying the folder copies everything;
`daybook backup` does it leaving out what should not travel.

## Rules every write follows

- **Idempotent.** A write that makes something takes an `idempotency_key`.
  Repeating it with the same key returns what the first one made
  (`created: false`). A key belongs to its writer and is remembered for three
  months.
- **Versioned.** What can be edited has a `version`. A write may carry
  `if_version`; if the thing has moved on, the write is refused (`409`, or
  `isError` for a tool) and the writer reads again.
- **Attributed.** Every change records who made it: `you` (the page), `cli`,
  `agent:<token or app name>`, and for state the machine it came from.
  (`assistant` on an old change is the chat box the page had before 0.1.26.)
- **Kept.** Nothing is overwritten without the earlier text being kept. An
  agent can archive a brief and put a widget away for a month; it can remove
  nothing for good. You can: a brief you delete on the page is gone 30 days
  later, or at once if you say so there.
- **Scoped.** Each part has its own area, `<area>:read` and `<area>:write`,
  and is closed to tokens that do not name it.
- **The user's click.** What makes the hub or a machine do something on its
  own from then on (a source that is fetched, a job that reads or changes
  what is on a machine, an app that connects, a site that is embedded) starts
  only when you said yes to exactly that, on the page or at that machine.
- **No shell.** Nothing that arrives over the network is ever run as a
  command. A command a source may run is one you listed yourself, by name,
  on the machine it runs on.
- **Markdown, never HTML.** Text a person reads is Markdown, and a field that
  holds it ends in `_md` (`body_md`, `text_md`, `report_md`): headings,
  lists, tables, links, bold, code. HTML in it is shown as text, not
  run. A note, a piece of journal material, a checklist item and a state
  value's `note` are plain text. Structure is JSON, not markup: a brief is
  sections, a checklist and attachments; a widget is a spec. A file is
  uploaded and referred to by its id (`att_…`); in a journal entry a line
  of its own, `![caption](att_…)`, places one. Each tool's description and
  schema say which of these it takes, so an AI does not have to be told.
- **Named plainly.** JSON fields are `snake_case`; times are RFC 3339; dates
  are `YYYY-MM-DD` in the hub's time zone; ids say what they are (`brief_`,
  `att_`, `tok_`, `app_`, `src_`, `w_`, `board_`, `job_`). A project is
  referred to by its name.

## What is not there

- **One hub, one person.** There is no hosted service with accounts and
  billing; a hub of your own is the only kind there is. Using Daybook
  without a computer of your own means putting a hub on a server
  ([self-hosting.md](self-hosting.md)).
- **No end-to-end encrypted vault.** What is on the hub is readable by
  whoever runs the machine it is on, which is you. Keeping something off the
  hub is done at the collector: `exclude`, `disabled_sources`, and sources read
  inside your network that send numbers only.
- **No hosted AI.** The model that writes the reports is one you are logged
  in to: on the hub (on a server, an image built with `AI=claude` and your
  plan's token: [self-hosting.md](self-hosting.md#letting-the-hub-write-for-itself)),
  or on a device that lends it.
- **No assistant on the page.** The chat box it had is gone: the AI that
  works with Daybook is the one you connect over MCP, or one that runs the
  command line. Both reach the same things.
- **AnyMCP is not built in.** Its chat bar is a script loaded from
  anymcp.chat into the page, with tokens handed to it as signed JWTs and one
  MCP address per site. Daybook's page loads nothing from other sites, by
  policy, and what such a bar would talk to already exists: an MCP client
  that takes an address and a token, or signs in with OAuth, works today.
- **No native phone app and no push notifications.** The page, added to the
  home screen, is the phone app.
- **No to-do list.** A reminder belongs in your task manager, and Daybook
  files none. A brief can name a task there as its `linked_task`; nothing is
  written to it. Tasks you finished are still read into the day's report
  where a source for them is on.
- **A collector does not update by itself.** You say when: on that machine
  (`daybook update install`) or from the hub (the `collector.update` job).
