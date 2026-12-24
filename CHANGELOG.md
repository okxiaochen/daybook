# Changelog

What changed for the people who use Daybook, newest first. Each version has a
section in Chinese and in English; `scripts/release.sh` puts it at the top of
the release notes and does not publish a version without one.

## 0.1.23 — unreleased

### 中文
- 可以选择接收开发版：在设置页的“版本”里选“开发版”，就能更早试用新功能。默认仍是正式版，不选就不会收到。
- 发布说明会写清楚每一版改了什么，中英双语。

### English
- Beta versions: pick Beta under Settings → Version to try new features earlier. The default stays Stable, and betas are never offered there.
- Release notes say what changed in each version, in Chinese and English.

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
