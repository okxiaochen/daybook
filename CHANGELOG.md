# Changelog

What changed for the people who use Daybook, newest first. Each version has a
section in Chinese and in English; `scripts/release.sh` puts it at the top of
the release notes and does not publish a version without one.

## 0.1.26 — unreleased

### 中文
- “写给这一年”可以分享了：点“分享”，整封信会变成一张图片并复制好，可以直接粘贴，也可以保存。图片上带有 Daybook 的名字、图标和仓库地址。
- 这封信换了写法：把一年的记录交给 AI，请它以“屏幕另一头那个”的身份写给你，不再规定该看什么、怎么写。默认用最强的模型（Claude Fable，没有就用 Opus），并让它想清楚再写，所以要等几分钟。
- 平板和手机上，向右滑可以拉出侧边栏，向左滑收起。
- 修复：一直开着的页面（比如添加到主屏幕的 Daybook）在更新后还停在旧版本，看不到新功能。现在会自己刷新。
- 你输入的内容里如果有访问令牌或密钥（比如 GitHub token），收集时会换成 `[secret]`，不再存下来，也不会发给 AI。

### English
- The letter about a year can be shared: Share turns the whole letter into a picture and copies it, ready to paste or save. It carries Daybook's name, icon and repository address.
- The letter is written differently: the model gets the year's records and writes to you as the one on the other end of your prompts, without being told what to notice or how to say it. It uses the strongest model there is (Claude Fable, or Opus where that is not available) and thinks before it writes, so it takes a few minutes.
- On tablets and phones, a swipe to the right brings the sidebar out, and one to the left puts it away.
- Fixed: a page left open, such as Daybook on a home screen, stayed on the old version after an update and did not show new features. It reloads itself now.
- Access tokens and keys in what you typed (a GitHub token, say) are replaced by `[secret]` when collected: they are no longer stored or sent to a model.

## 0.1.25 — 2026-12-24

### 中文
- “写给这一年”重写了：不再罗列做过的事，而是说出这一年你身上变了什么、擅长什么、有什么老毛病，以及明年可以试的一件事。每个判断都有你自己的话或记录作证。
- 这封信默认改用 Claude Opus 来写；用不了时会退回写总结的模型。你自己设置过 `review_cmd` 的话，仍用你的。

### English
- The letter about a year is rethought: instead of listing what you did, it says what changed in you, what you are good at, what keeps getting in your way, and one thing to try next year, each with your own words or records as proof.
- It is written by Claude Opus by default, and by the model for reviews where that is not available. A `review_cmd` of your own is still used.

## 0.1.24 — 2026-12-24

### 中文
- 修复：在 iPad 或 iPhone 上把 Daybook 添加到主屏幕后打不开。请删掉旧图标，重新添加一次。
- 没有访问权限时看到的页面，现在可以直接粘贴访问链接。
- 新来源：Cursor 里你输入的内容也会写进日报。更新后，最近 7 天里用过 Cursor 的日报会重写一次，你改过的只在末尾追加。不想要的话，在“来源”页里忽略它。
- Claude Code 会清掉旧会话；现在 Daybook 会改读它的输入历史，旧日子也能补上。用 `daybook build --from … --to …` 重新生成。
- 合并 PR 现在算一次提交。
- 修复：重新收集旧日子时，已经存下、但原始会话已被删掉的内容会丢失。现在会保留。
- “写给这一年”会写完整的一年：花时间最多的工作排在前面，不再只挑零碎的趣事，还会引用一两句你自己说过的话。写之前还可以补一两句记录里没有的事，信会围绕它来写。命令行：`--note`。

### English
- Fixed: Daybook did not open from the home screen of an iPad or iPhone. Remove the old icon and add it again.
- The page shown to a device without access now takes a pasted access link.
- New source: what you type in Cursor goes into the reports. After the update, reports of the last 7 days with Cursor chats are written once more; ones you edited are only added to. Ignore it on the Sources page if you do not want it.
- Claude Code deletes old sessions; Daybook now falls back to its input history, so past days can be filled in with `daybook build --from … --to …`.
- Merging a pull request counts as a commit.
- Fixed: collecting a past day again lost what had been recorded from sessions deleted since. It is kept now.
- The letter about a year covers the whole of it: the work that took the most days comes first, instead of only curiosities, and it gives you a sentence or two of your own back. Before it is written you can add a sentence or two that no record has, and the letter is built around that. On the command line: `--note`.

## 0.1.23 — 2026-12-24

### 中文
- 可以选择接收开发版：在设置页的“版本”里选“开发版”，就能更早试用新功能。默认仍是正式版，不选就不会收到。
- 日报会读取你打的 git 版本标签，发布过的版本不会再漏掉，也不会再写成“未发版”。
- 日报各部分的标题固定下来，不再每天换说法。
- 新命令 `daybook source list / add / test / rm`：查看和管理日报的来源，可以先试跑自己的脚本再启用。输出格式写在 `daybook source add --help` 里，AI 不用翻代码就会用。每条内容可以加 `project`，会跟随项目改名和隐藏。
- 修复：带必填参数的命令加 `--help` 会报错。现在能看到用法，只输入 `daybook source` 这样的组名也会列出组里的命令。
- 新功能“写给这一年”：在年度总结页，可以让 AI 写一封关于这一年的短信，只写真实发生过的事，并列出背后的那些时刻，比如每个项目的第一次提交、最忙的一天。信只存在你的电脑上。命令行：`daybook summary letter 2026 --write`。
- 月、季、年总结更有重点：只有主要项目单独成段，其余合并成一组；遗留事项只留真正要带到下一阶段的；数据按用时排序，没有记录的数字不再写成 0。
- 语言设为自动时，按你平时写作的语言来写。以前只有英文提交的日子和季度，会突然变成英文。
- 更新时只保留最近两个旧版本，不再一直占用磁盘。
- 发布说明会写清楚每一版改了什么，中英双语。
- Daybook 现在使用 MIT 许可证。
- 更新后，最近几天打过版本标签的日报会重写一次；手动改过的只在末尾追加。

### English
- Beta versions: pick Beta under Settings → Version to try new features earlier. The default stays Stable, and betas are never offered there.
- Reports read the git version tags you make, so a release is no longer missed or reported as "not released".
- The sections of a report have the same headings every day.
- New commands `daybook source list / add / test / rm` show and manage where a report's material comes from, and try a script of yours before it is used. The format is in `daybook source add --help`, so an agent can write one without reading the code. An item can carry a `project`, and then follows its renaming and hiding.
- Fixed: `--help` failed on every command with a required argument. A group name alone, such as `daybook source`, now lists its commands.
- New: a letter about your year. On the page of a year's review, have the AI write a short letter made only of things that happened, listed with the moments behind it, such as the first commit of each project and the busiest day. It stays on your computer. From a terminal: `daybook summary letter 2026 --write`.
- Month, quarter and year reviews are more focused: only the main projects get a section and the rest share one, only what matters next is carried over, the figures are ranked by time, and a figure that was not recorded is no longer shown as 0.
- With the language on auto, reports and reviews follow the language you usually write in, also for days and quarters that hold nothing but English commits.
- An update keeps the last two replaced versions instead of all of them.
- Release notes say what changed in each version, in Chinese and English.
- Daybook is now under the MIT license.
- After the update, reports of the last few days that have version tags are rewritten once; reports you edited are only appended to.

## 0.1.22 — 2026-12-22

### 中文
- 助手回答时点卡片上的“应用”不会再没反应；应用设置后，助手会马上接着处理。
- 模型列表很长时可以滚动，不会再被聊天框截断。
- AI 命令超时会直接说明是超时。时限从 5 分钟放宽到 30 分钟。
- 换了 `summarizer_cmd` 之后，来源状态页不再显示旧命令的报错。

### English
- Clicking Apply on a card while the assistant is answering no longer does nothing, and the assistant carries on as soon as a setting is applied.
- A long model list scrolls instead of being cut off by the chat box.
- An AI command that takes too long is reported as a timeout. The limit is 30 minutes instead of 5.
- After changing `summarizer_cmd`, the status page no longer shows the old command's error.

## 0.1.21 — 2026-12-22

### 中文
- 日报会读取 Codex 会话，计入项目和时间；交给 `codex exec` 的任务也会列出来。不需要的话：`daybook config add disabled_sources codex`。（@elijahqi）
- 新设置 `source_cmds`：用自己的命令把合并请求、工单、文档、会议等加进日报。（@elijahqi）
- 不同日期的日报可以同时生成，补写很多天时快得多。（@elijahqi）
- 助手回答时，在聊天框按回车不会再中断回答。（@elijahqi）
- 首页和菜单栏会实时统计当天的 Codex 会话。
- 更新后，最近几天有 Codex 记录的日报会重写一次；手动改过的只在末尾追加。

### English
- Reports read Codex sessions and count them toward projects and time; tasks handed to `codex exec` are listed too. To leave them out: `daybook config add disabled_sources codex`. (@elijahqi)
- New setting `source_cmds`: add merge requests, tickets, documents or meetings to the report with commands of your own. (@elijahqi)
- Different days can be written at the same time, which makes filling in a long range much faster. (@elijahqi)
- Enter in the chat box no longer stops a running answer. (@elijahqi)
- The home page and the menu bar count today's Codex sessions live.
- After the update, reports of the last few days that have Codex activity are rewritten once; reports you edited are only appended to.

## 0.1.20 — 2026-12-21

### 中文
- 新首页：需要处理的问题、待跟进事项、今天的投入、本周和上周同期的对比，以及最近几篇日报。可以直接记笔记或加 to-do。
- “分析”移到了“总结”下面，网址不变。

### English
- New home page: what needs attention, open items to follow up, today so far, this week against the same days last week, and the latest reports. Notes and to-dos can be added right there.
- Analysis moved under Reviews; its address is unchanged.

## 0.1.19 — 2026-12-21

### 中文
- 每天可以在多个时间生成日报：`daybook config set report_times 18:30,22:30`。原来的 `report_time` 会自动迁移。
- 新设置 `run_on_login`：如果错过了生成时间，登录后自动补上。
- “总结”侧栏里，月份列在各自的季度下面。
- 分析页里不属于任何仓库的时间改叫“无仓库”，不再链接到不存在的页面。
- 在终端里补写多天日报时会显示进度。

### English
- Reports can be written at several times a day: `daybook config set report_times 18:30,22:30`. An existing `report_time` moves over by itself.
- New setting `run_on_login`: catch up at login when a report time was missed.
- In the Reviews list, months are under their own quarter.
- In Analysis, time outside any repository is called "No repository" and no longer links to a page that does not exist.
- Writing several days in a terminal shows progress.

Earlier versions are described by their commits.
