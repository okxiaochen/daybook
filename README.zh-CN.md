<p align="center"><img src="docs/icon.png" width="128" alt=""></p>
<h1 align="center">Daybook</h1>
<p align="center"><b>你和 AI 一起干的活，Daybook 替你记着。</b></p>
<p align="center"><a href="README.md">English</a> · <b>简体中文</b></p>

<p align="center"><img src="docs/zh-demo.gif" width="800" alt="Daybook 19 秒演示：首页、一天的日报、勾选旅行资料里的清单、数字面板，以及背景会动的皮肤"></p>

今天你在两台电脑上指挥三个 AI 干活，git 里却只有四个提交。剩下的 Daybook 都知道，还会替你写出来。

<table>
<tr>
<td width="46%" valign="middle">

### 日报已经写好了

它读取你在每台电脑上让 Claude Code、Codex 和 Cursor 做的事，加上提交和日历，写成一份简短的日报：做完了什么、花了多久、还剩什么。

你什么都不用填。改过的地方也不会被覆盖。

</td>
<td width="54%"><img src="docs/zh-day.png" alt="按项目写好的日报，附上花的时间"></td>
</tr>
<tr>
<td width="54%"><img src="docs/zh-brief.png" alt="一份周末旅行资料，有清单和时间线"></td>
<td width="46%" valign="middle">

### 好答案不再埋在聊天记录里 ᵝ

AI 帮你排好了行程，要用时却得在另一台设备的聊天记录里往上翻。让它存成一份**资料**，用手机打开：逐项打勾，看还有多少钱没付，到柜台前把预订号放大给对方看。

</td>
</tr>
<tr>
<td width="46%" valign="middle">

### 图表只要说一次 ᵝ

“把最近 30 天的订单放到首页。”AI 设置好以后，图会自己更新，不用再找 AI。

</td>
<td width="54%"><img src="docs/zh-board.png" alt="数字和图表面板"></td>
</tr>
<tr>
<td width="54%"><img src="docs/zh-theme.png" alt="用户自己做的皮肤，浮游生物在页面后面动"></td>
<td width="46%" valign="middle">

### 换成你喜欢的样子

让 AI 给你做一个皮肤，还可以带会动的背景 ᵝ。

</td>
</tr>
</table>

**所有 AI 共用一份记忆 ᵝ**：Claude 昨天存的资料，Codex 今天能接着用。动 staging 之前，它们也能先看到是谁在用。一共 71 个 MCP 工具，每个 AI 能碰什么由你决定。

**不用 API key，不用注册，随时能带走**：写日报用的是你已经在付费的 AI。Daybook 只有一个程序，数据是普通文件，放在你的 Mac 上，或者你自己的小服务器上 ᵝ。

**还有**：月度和年度总结、项目路线图、能放照片的私人日记 ᵝ、分享链接 ᵝ，几乎所有功能都有对应的命令。

<sub>ᵝ 目前在 0.1.26 测试版里，正式版还没有。图里是虚构的数据。深海皮肤只是示例，Daybook 不自带。浮游生物照片来自 NOAA，属于公有领域。</sub>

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
