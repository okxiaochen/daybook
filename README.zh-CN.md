<p align="center"><img src="docs/icon.png" width="128" alt=""></p>
<h1 align="center">Daybook</h1>
<p align="center">自动写好的工作日报，也存放 AI 替你准备的资料。</p>
<p align="center"><a href="README.md">English</a> · <b>简体中文</b></p>

<p align="center"><img src="docs/zh-demo.gif" width="800" alt="Daybook 19 秒演示：首页、一天的日报、勾选旅行资料里的清单、数字面板，以及背景会动的皮肤"></p>

Daybook 从你用的每台电脑上读取 Claude Code、Codex 和 Cursor 的对话、git 提交和日历，每天写成一份简短的日报。你的 AI 也能通过 MCP 或命令行使用它。

## 功能

- **日报**：每个项目做了什么、花了多久、还剩什么没做完。你改过的内容不会被覆盖。
- **总结和路线图**：需要时生成月、季度或年度总结。
- **资料** ᵝ：AI 替你存好清单、行程和计划，在手机上打开、逐项打勾。
- **面板** ᵝ：每天要看的数字。让 AI 画一张图，之后它会自己更新。
- **占用状态** ᵝ：动测试环境或端口之前，AI 能先看到现在是谁在用。
- **日记** ᵝ：可以放照片的私人日记，和工作分开。
- **MCP 和命令行**：71 个 MCP 工具 ᵝ，每个 AI 单独设权限；几乎所有功能都有对应的命令。
- **数据是你自己的**：只有一个程序，数据是普通文件，不用注册，也不需要 API key。可以装在 Mac 上，也可以放到自己的小服务器上 ᵝ。

<sub>ᵝ 目前在 0.1.26 测试版里，正式版还没有。</sub>

| | |
|---|---|
| <img src="docs/zh-day.png" alt="按项目写好的日报，附上花的时间"> | <img src="docs/zh-brief.png" alt="一份周末旅行资料，有清单和时间线"> |
| <img src="docs/zh-board.png" alt="数字和图表面板"> | <img src="docs/zh-theme.png" alt="用户自己做的皮肤，浮游生物在页面后面动"> |

<sub>图里是虚构的数据。深海皮肤只是示例，Daybook 不自带。浮游生物照片来自 NOAA，属于公有领域。</sub>

## 安装

需要 macOS 13 或更高版本：

```sh
# 正式版
curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh

# 测试版，包含上面的全部功能
curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh -s -- --beta
```

装好后打开 <http://daybook.localhost:7788>。每天 18:30 由 [Claude Code](https://claude.com/claude-code) 写日报，也可以[换成别的 AI 命令行](docs/usage.md#what-is-sent-to-a-model)。

- **让 AI 帮你装**：对它说“从 https://github.com/okxiaochen/daybook 安装 Daybook 并设置好”。步骤写在 [docs/usage.md](docs/usage.md#installing-with-an-ai-agent) 里。
- **不用终端**：下载[最新版本](https://github.com/okxiaochen/daybook/releases/latest)。它没有经过 Apple 公证，需要在 **系统设置 → 隐私与安全性** 里允许打开。
- **放到服务器上**：见 [docs/self-hosting.md](docs/self-hosting.md)。

## MCP

在测试版里连接一个 AI：

```sh
daybook token add claude --scope all    # 除了日记和设置，都可以用
claude mcp add --transport http daybook http://localhost:7788/mcp \
  --header "Authorization: Bearer dbk_…"
```

然后就可以对它说：“把这份行李清单存到 Daybook”“我上周做完了什么？”“有人在用 staging 吗？”

把 Daybook 放到服务器上之后，网页版 Claude 和 ChatGPT 填上 `https://<你的地址>/mcp` 就能自己登录。AI 的每次改动都有记录，也没有任何工具能在你的电脑上运行命令。

## 命令行

```sh
daybook show yesterday                     # 看日报
daybook note "开会决定下线 v1 API"           # 补一条没有记录的事
daybook remote add user@host               # 添加另一台电脑
daybook doctor                             # 检查哪里有问题、怎么修

daybook brief add --title "退外套" --check "打印标签"                # 测试版
daybook state claim test-env/staging --by storefront --for 2h      # 测试版
```

命令不会停下来等你回答，都支持 `--json`。AI 运行 `daybook schema` 就能了解全部命令。更多内容见 [docs/usage.md](docs/usage.md) 和 [docs/hub.md](docs/hub.md)（英文）。

## 隐私

- 写日报时，会把你输入的提示词、提交标题、日历、完成的任务和你记的内容发给你选的 AI。AI 的回复和文件内容不会发送。[完整说明](docs/usage.md#what-is-sent-to-a-model)
- 数据以普通文件的形式存在 `~/.daybook`，没有任何统计。
- 默认只有这台电脑能打开页面，其他设备要你允许才能进来。

## 目前的限制

- 只给一个人用，没有团队账号，也没有托管版。
- 手机上是网页，没有推送通知。
- 没有 Windows 版。

## 从源码编译

装好 Go 和 Xcode 后运行 `make install`。发版方法见 [docs/releasing.md](docs/releasing.md)。

## 许可证

[MIT](LICENSE)
