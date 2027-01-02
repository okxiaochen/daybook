<p align="center"><img src="docs/icon.png" width="128" alt=""></p>
<h1 align="center">Daybook</h1>
<p align="center">自动写好的工作日报，也存放 AI 替你准备的资料。</p>
<p align="center"><a href="README.md">English</a> · <b>简体中文</b></p>

<p align="center"><img src="docs/zh-demo.gif" width="800" alt="Daybook 19 秒演示：首页、一天的日报、勾选旅行资料里的清单、数字面板，以及背景会动的皮肤"></p>

忙了一天，做过的事散落在 AI 编程对话、代码提交和日历里。Daybook 从你用的每台电脑上把它们收集起来，每天写成一份简短的日报。AI 替你整理的东西也可以存在这里，比如行李清单、计划和图表，出门时用手机打开。

它只有一个程序，不依赖别的软件，数据以普通文件的形式存在你自己的电脑上。

## 功能

- **每天一份日报**：读取 Claude Code、Codex 和 Cursor 的对话、git 提交、飞书日历，以及 Cadence 里完成的任务，按项目写好，附上花的时间和还没做完的事。
- **多台电脑合成一份**：你的 Mac 通过 ssh 从其他 Mac 和 Linux 机器上收集。
- **改过的内容不会丢**：你改过的日报不会被重写，之后才到的内容只会加在末尾。
- **项目和总结**：每个项目都有路线图和时间线。月、季度、年度总结在你需要时生成。
- **皮肤**：浅色和深色跟随系统。可以换颜色，也可以让 AI 做一个皮肤。
- **中文和英文**：网页、菜单栏 App 和日报都支持。

### 测试版里的新功能

下面这些在 0.1.26 测试版里，正式版还没有。安装方法见[安装](#安装)。

- **资料**：AI 把清单、行程或安装步骤存成一份资料，你在手机上打开。可以逐项打勾，看还有多少钱没付，点一下复制订单号，或者在柜台前全屏大字给对方看。
- **资料互相关联**：在一份里链接另一份，两边都能看到。可以按自己的分类整理，也可以加话题。
- **面板**：每天要看的几个数字，带历史记录。让 AI 画一张图，之后它会自己更新。
- **谁在用什么**：项目可以占用测试环境或端口，每台电脑和每个 AI 都能看到现在是谁在用。
- **私人日记**：白天随手记一句话、几张照片或一段录音，之后自己写，或让 AI 用你的口吻写成日记。日记和工作日报分开存放。
- **分享链接**：把一份资料、一篇日记或一份日报发给别人。对方不用登录，也看不到别的内容，链接随时可以收回。
- **AI 可以直接使用**：Claude 等 AI 通过 MCP 连接。每个 AI 能看什么、改什么由你决定，改动都有记录。
- **可以一直在线**：把 Daybook 放到自己的小服务器上，电脑全关了，手机也能打开。
- **会动的背景**：皮肤可以在页面后面画自己的场景。

<p align="center"><img src="docs/zh-day.png" width="800" alt="一天的日报：概要、每个项目做了什么和花的时间，以及待跟进的事"></p>

<p align="center"><img src="docs/zh-brief.png" width="800" alt="一份周末旅行资料，有清单和时间线"></p>

<p align="center"><img src="docs/zh-phone.png" width="560" alt="手机上的同一份资料，以及用大字展示的预订号"></p>

<p align="center"><img src="docs/zh-board.png" width="800" alt="面板：四个数字、访客日历图、订单柱状图，以及测试环境现在由谁占用"></p>

<p align="center"><img src="docs/zh-project.png" width="800" alt="项目页面，有路线图和时间线"></p>

<p align="center"><img src="docs/zh-dark.png" width="800" alt="深色模式下的首页"></p>

<p align="center"><img src="docs/zh-theme.png" width="800" alt="用户自己做的皮肤，浮游生物和海底植物在页面后面动"></p>

<p align="center"><sub>图里都是虚构的数据。深海皮肤只是示例，Daybook 不自带；浮游生物照片来自 NOAA，属于公有领域。</sub></p>

## 安装

需要 macOS 13 或更高版本。在终端里运行：

```sh
curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh
```

想用上面的全部功能，安装测试版：

```sh
curl -fsSL https://raw.githubusercontent.com/okxiaochen/daybook/main/install.sh | sh -s -- --beta
```

它会装好 Daybook.app 和 `daybook` 命令，并设置好每天的日报。打开 <http://daybook.localhost:7788> 就能看到。已经装了 Daybook 的话，在 **设置 → 版本** 里可以换成测试版。

日报由你已经登录的 AI 命令行来写，默认是 [Claude Code](https://claude.com/claude-code)，也可以换成别的。没有的话，日报就只是一份素材提纲。

**不用终端**：从[最新版本](https://github.com/okxiaochen/daybook/releases/latest)下载 zip，把 Daybook 移到“应用程序”文件夹再打开。它没有经过 Apple 公证，所以第一次会被 macOS 拦下。到 **系统设置 → 隐私与安全性**，往下滚动，点 **仍要打开**。

**放到服务器上**：[docs/self-hosting.md](docs/self-hosting.md)（英文）介绍怎么用一条命令部署到 Fly.io，或装到任意一台 Linux 机器上。需要测试版。

### 让 AI 帮你安装

对你的 AI 说：“从 https://github.com/okxiaochen/daybook 安装 Daybook 并设置好。”具体步骤写在[英文 README](README.md#install-with-an-ai-agent) 里，AI 会自己看。

## 使用

平时什么都不用做：每天 18:30 自动写日报，漏掉的日子会补上。

| 想做什么 | 怎么做 |
|---|---|
| 看日报 | 打开 <http://daybook.localhost:7788>，或运行 `daybook show yesterday` |
| 补充电脑上没有的事 | 在首页或菜单栏 App 里写一句，或运行 `daybook note "…"` |
| 修改日报 | 在日报页面点 **编辑** |
| 改写日报的时间 | `daybook config set report_times 18:30,22:30` |
| 规定日报怎么写 | 在 **设置** 里写明要求，或运行 `daybook instructions --set "…"` |
| 添加另一台电脑 | `daybook remote add user@host` |
| 排除某个文件夹 | `daybook config add exclude ~/personal` |
| 加入其他工具的内容 | 用 `daybook source add` 接上自己的脚本 |
| 换外观 | **设置 → 外观**，或让 AI 做一个皮肤 |
| 检查哪里有问题 | `daybook doctor` |

测试版里还可以：

| 想做什么 | 怎么做 |
|---|---|
| 让 AI 存一份资料 | 对它说“整理成一份资料，存到 Daybook” |
| 连接其他电脑或云端的 AI | **设置 → Agent 接入** |
| 在手机上打开 | 在自家网络里：先运行 `daybook config set listen lan`，再运行 `daybook access`。在外面也要用：[放到服务器上](docs/self-hosting.md) |
| 给别人看某一页 | 在那一页点 **分享** |
| 在首页放一张图表 | 对 AI 说，比如“把上个月的访客画成热力图” |
| 占用共享环境 | `daybook state claim test-env/staging --by my-project` |
| 备份或搬家 | `daybook backup`，在另一台机器上运行 `daybook restore` |

更多命令和细节见 [docs/usage.md](docs/usage.md)，给 AI 和脚本看的完整说明在 [docs/hub.md](docs/hub.md)，两份都是英文。

## 隐私

**发给 AI 的内容**：收集时不用 AI。写日报时，Daybook 通过你自己的 AI 命令行发送一次请求，包括你输入的提示词和自动运行的 AI 任务的第一条提示词（每条最多 300 字）、提交标题、日历标题和时间、完成的任务、你记的内容，以及你自己接的脚本输出的内容。AI 的回复、工具输出和文件内容都不会发送。完全不想用 AI，就运行 `daybook config set summarizer_cmd none`。

**数据在哪里**：全部在 `~/.daybook`，都是普通文件。不用注册账号，也没有任何统计。如果放到服务器上，数据就在你自己账号下的那台服务器里。

**谁能打开**：默认只有这台电脑。其他设备要用你给的链接或通行密钥才能进来。AI 只能碰你允许的部分，没有你的许可读不到日记。

**联网**：Daybook 会向 GitHub 检查更新，可以关掉。在测试版里，给日记加地点或天气时会查询 [Open-Meteo](https://open-meteo.com/)，也会读取你启用的数字来源。网页本身不从其他网站加载任何东西。

## 目前的限制

- 只给一个人用，没有团队账号，也没有托管版。
- 手机上是添加到主屏幕的网页，没有推送通知。
- App 只有 Mac 版。Linux 可以作为被收集的机器，在测试版里也可以当服务器。没有 Windows 版。
- 花的时间是根据你输入和提交的时刻估算的。
- 不管待办事项，那是任务管理 App 的事。
- 放在服务器上的数据没有端到端加密。

## 从源码编译

需要 Go；编译 App 还需要 Xcode 或 Command Line Tools。

```sh
git clone https://github.com/okxiaochen/daybook.git
cd daybook
make test     # 检查和单元测试
make install  # 安装到这台电脑
make app      # dist/Daybook.app
make dist     # macOS 和 Linux 的安装包
```

把 `DAYBOOK_HOME` 设成别的文件夹，可以试用而不影响真实数据。发版方法见 [docs/releasing.md](docs/releasing.md)（英文）。

## 许可证

[MIT](LICENSE)
