# Changelog

What changed for the people who use Daybook, newest first. Each version has a
section in Chinese and in English; `scripts/release.sh` puts it at the top of
the release notes and does not publish a version without one.

## 0.1.26 — unreleased

### 中文
- 新功能“资料”：让 AI 把购物清单、安装步骤、退货标签这类要带出门用的东西整理成一份资料，存进 Daybook。你在手机上打开它，逐项勾选，下载或打印附件；要给店员看的那一段可以点“展示”，全屏大字显示。办完后点“完成”或“归档”，它会记在当天的页面里，以后也搜得到。首页和侧边栏会出现“资料”，没有资料时不显示。
- 别处的 AI 现在可以通过 MCP 操作 Daybook：在“设置 → Agent 接入”里给它生成一个令牌，选好它能碰哪几块（资料、日报、状态、数字、面板，各分只读和可写）。令牌只显示一次，随时可以收回；它做过的每件事都有记录（`daybook audit`）。令牌打不开设置页，也没有任何一个工具能在你的电脑上执行命令。
- 只认网址、不能填令牌的连接器（比如 claude.ai 里的）可以自己登录：它会把你带到 Daybook 的授权页，由你选它能做什么，点“允许”才算数。连上的应用列在“设置 → Agent 接入”，随时可以断开。这需要 Daybook 有 HTTPS 地址。
- 同一台电脑上的 agent 可以直接用命令：`daybook brief add`、`brief list`、`brief check`、`brief status`、`brief attach`。
- 资料现在可以自己管：在页面上点“编辑”改标题、截止日期、标签、各节内容、清单和附件，点“新建”自己写一份，点“删除”去掉不要的。删掉的资料在“最近删除”里保留 30 天，期间可以恢复，也可以彻底删除。AI 仍然只能归档，删不了；它再去读或改一份被你删掉的资料，会被告知“用户已删除”。
- 附件有了上限：资料和笔记的文件合计默认最多 1 GB（设置项 `attachments_max_mb`），用了多少在“设置”里看得到。满了或磁盘快满时，新的上传会被拒绝并说明原因。没有任何资料或笔记在用的文件，7 天后自动清理。
- 在已经接入 Daybook 的另一台机器上运行 `daybook brief add`（以及 `list`、`show`、`check`、`status`、`attach`），操作的是 Daybook 那边的资料，不再只留在这台机器上。
- 搜索现在同时搜日报和资料。
- 在本机或通过 HTTPS 打开时，页面会留一份副本：断网时仍能打开进行中的资料和它们的附件，页面顶部会提示这是上次联网时的内容。
- 新设置 `public_url`：通过反向代理或隧道访问 Daybook 时，填上对外的地址，资料链接和 MCP 地址就会用它。
- 新功能“状态”：一个序列、一个端口、一套测试环境，同一时间只能一个项目用的东西，用 `daybook state claim shared-sequence/Q --by project-x` 占上。在任何一台机器、任何一个 AI 那里都能查到是谁占的、从什么时候开始；别人再占会被拒绝，并被告知占用者。释放后可以重新占，每次变更都留有历史。页面上在“面板 → 状态”。
- 新功能“面板”：把你每天要看的几个数字放在一起。告诉 Daybook 去哪里读（一个返回 JSON 的地址、一个网页，或你自己的一条命令），或者自己报上来（`daybook metric snapshot`）。每次读到的数都会留下，所以原来的 dashboard 只显示当前值也没关系：卡片上有和上次相比的涨跌，点一下回到原 dashboard；读取失败时卡片会明说，并标出数字是哪天的，不会拿旧数冒充新数。
- 数据来源由 AI 提议、由你点头：AI 可以替你写好“去哪读、读哪几个数”，但要等你在“面板 → 数据来源”里看过并点“启用”才会开始。公司内网里的来源交给一台能访问它的机器去读，只把数字发回来；访问凭证留在那台机器上（`daybook secret set`），不会上传。
- 图表不用自己配：对 AI 说“把项目 A 最近 30 天的 DAU 做成热力图放首页”，它会写一段图表描述、先预览、再保存，之后每天自动用新数据重画。折线、柱状、面积、散点、热力、日历、饼图都可以；颜色和字体统一跟随主题。描述里不允许出现任何代码。
- 有管理权限的 AI 可以替你配一套主题颜色（亮色、暗色各七个颜色）。它只能给颜色，文字看不清的配色会被拒绝；它给不了样式表。
- Daybook 可以放到你自己的服务器上了：在一台一直开着的 Linux 机器上运行安装命令并加上 `--hub`，前面配上 HTTPS，手机在任何地方都能打开，Mac 关着的时候日报也照常生成。步骤见 `docs/self-hosting.md`。
- 不想自己管服务器，可以一条命令放到 Fly.io 上：`deploy/fly.sh <名字>`。它建在你自己的 Fly 账号里，自带 HTTPS 地址，数据在你自己的磁盘上；再运行一次就是升级，数据保留。同一个镜像也可以用 Docker 在自己的机器上运行。
- 新的登录方式：在服务器上运行 `daybook access` 拿到访问链接，手机打开一次即可；之后在“设置 → 登录”里添加通行密钥，其他设备就不再需要链接。还可以生成邀请链接，让另一个浏览器（比如公司电脑）只能看资料和面板，看不到日报，也改不了任何东西。
- 其他机器现在可以主动把内容发到 Daybook，不必再由 Mac 通过 ssh 去取：在 Daybook 所在的机器上运行 `daybook device add <名字>`，把它打印出来的那条命令拿到另一台机器上执行。发过去的是每天的完整记录；不想发的，在那台机器上排除文件夹（`exclude`）或关掉某个来源（`disabled_sources`）。之前测试版里的 `push_detail`（完整、简短、只发数量）已经去掉：设成过“简短”或“只发数量”的机器，更新后会先停止发送，在它上面运行 `daybook config reset push_detail` 才会继续。这样接入的 Mac，菜单栏里打开的就是那边的页面，看到的还是今天的概览：这台电脑今天在各个项目上做了什么（现查的）、其他机器发来的活动，以及上一份日报留下的未完成事项，都从那边取。最下面一行是发送状态（发到哪里、上次什么时候成功），有等你点头的请求时排在最上面，可以直接允许或拒绝。记一句话照旧。
- 服务器上没有登录 AI 也没关系：可以让一台登录了 AI 的机器代写（那台机器 `daybook join … --lend-model`，服务器上 `daybook config set summarizer_device <名字>`）。日报、月/季/年总结、路线图草稿、日记和年度信都由它写：日报用它的 `summarizer_cmd`，总结和日记用它的 `review_cmd`。服务器发过去的只有要写的文字和"这是哪一类"，从来不是命令。
- 在手机上就能让某台电脑添加数据来源：让 AI 列出那台电脑某个文件夹下的 git 仓库，再把选中的加进来。每一步都要在那台电脑上点“允许”（或运行 `daybook job allow`）；电脑关着时请求会排队，并显示在等哪台机器。能请求的只有固定的几件事，其中没有“执行命令”。
- 可以远程让另一台机器更新 Daybook：“设置 → 设备”里，版本不一样的机器旁边有“更新”按钮（命令行是 `daybook job add <名字> collector.update`）。那台机器自己下载、自己验证签名，装好后重启采集，不需要有人在机器前。这边只决定什么时候更新，决定不了装什么；那台机器关掉了 `update_check` 的话会拒绝。
- 笔记可以带照片了：在手机上记一条笔记时可以拍照或从相册选，照片会先缩小再上传。
- 备份与迁移：`daybook backup` 把所有内容打成一个文件（也就是导出，任何解压工具都能打开），`daybook restore` 在另一台机器上还原；原有的数据会被挪到一旁，不会删除。页面上在“设置 → 备份与迁移”。
- `daybook doctor` 现在也检查这些：对外地址是不是 HTTPS、有没有通行密钥、哪台机器很久没消息、哪个数据来源读取失败、哪些请求在等人点头。
- 用 `sudo` 运行 `daybook` 会在数据目录里留下 root 的文件，之后 Daybook 就写不进去了，最先停掉的是审计日志。现在以 root 身份在别人的数据目录里运行会被拒绝，并提示该用哪个账号；`daybook doctor` 会指出已经属于别的账号的文件，并给出改回来的命令。
- 安装命令和 `daybook update install` 现在支持 Linux。
- 安全：经过反向代理或隧道转发来的请求不再被当作“这台电脑自己”。以前如果代理把 Host 改写成 localhost，能访问到代理的人不需要访问链接就能进来；现在一律需要访问链接或令牌。
- “写给这一年”可以分享了：点“分享”，整封信会变成一张图片并复制好，可以直接粘贴，也可以保存。图片上带有 Daybook 的名字、图标和仓库地址。
- 这封信换了写法：把一年的记录交给 AI，请它以“屏幕另一头那个”的身份写给你，不再规定该看什么、怎么写。默认用最强的模型（Claude Fable，没有就用 Opus），并让它想清楚再写，所以要等几分钟。
- 平板和手机上，向右滑可以拉出侧边栏，向左滑收起。
- 修复：一直开着的页面（比如添加到主屏幕的 Daybook）在更新后还停在旧版本，看不到新功能。现在会自己刷新。
- 你输入的内容里如果有访问令牌或密钥（比如 GitHub token），收集时会换成 `[secret]`，不再存下来，也不会发给 AI。
- 新功能“日记”：和工作日报分开的私人日记。白天随手记素材（一句话、几张照片、一段视频或录音），晚上或者过几天再整理成那一天的日记。它就在每一天的页面上，和那天的工作日报放在一起；首页的输入框多了“记到日记”，记下的内容只进日记，不进工作日报。
- 日记可以让 AI 来写：你自己的 AI（接了“日记”权限的 Claude、Muse 等）会读素材、看照片，把日记写回来；装了模型的 Daybook 也可以在那一天的页面上点“让 AI 整理成日记”，它看不到照片，只按你写的字来写。之后补的素材会标成“还没整理进去”，可以让 AI 并进现有的日记。写好的日记归你改，每一版都留在修改记录里；AI 要改一篇已有的日记，必须先读过它的当前版本。
- 日记的写法可以自己定：在“设置 → 日记”里用自己的话写要求，贴几篇以前写的日记作为文风参考（最多 8 篇）。
- 日记是单独的一块权限：“全部”权限不包含它，访客链接和没有“日记”权限的令牌都读不到，搜索也搜不出来；你自己接入的电脑默认可以读写日记，可以在“设置 → 设备”里逐台关掉；自己登录的应用要在授权页上单独勾选才拿得到。日记可以参考当天的工作日报（可在设置里关掉），工作日报从不读日记。
- 日记可以记地点和天气：写素材时点“地点”，或者点日期下面的“加上地点”，可以用现在的位置、查城市，或者直接写名字；用过的地点下次会自动认出来。有了地点，当天的天气会自己查好，显示在日期下面（比如“上海 · 小雨 6–11°”），以前的日子也能查。不点就不会定位。位置只保留到约 1 公里；天气来自 Open-Meteo，发给它的只有约 10 公里精度的位置和日期（查城市时是你输入的名字），可以在“设置 → 日记”里关掉。地点和天气不进工作日报，也不会出现在分享链接里。命令行是 `daybook journal add … --place 上海`。
- 日记里的视频和录音单个最多 100 MB，原样保存、不转码：iPhone 拍的视频在 Safari 里能播，在别的浏览器里不一定。
- 每天页面里那一节已经写进日报的笔记，标题从“手记”改成了“笔记”，以免和日记混淆。
- 分享链接：资料、某一天的日记、某一天的日报，都可以点“分享”生成一个链接发给别人。对方不用登录，只能看这一页和它的附件，看不到 Daybook 里的其他内容；看到的是打开时的最新版本。有效期可选 1 天、7 天、30 天或一直有效，随时可以收回，收回后立刻失效。“设置 → 分享链接”里能看到所有链接和各自被打开的次数。只有你自己能生成链接，AI 不能。如果 Daybook 只装在自己电脑上、外面访问不到，别人也打不开链接，生成时会提示。
- 长期资料：年度目标、遗愿清单这类不会“办完”的资料，可以在页面上点“设为长期”（AI 写入时也可以直接标）。它们单独列在“长期”一组，不算进行中，平时不占首页（在等回复、有未结的款项，或者你点了“在首页显示”时才上去），有截止日期也不会催；清单照样可以勾。设了分类之后，一份资料是不是长期的由它的分类决定，见下面“资料可以分类了”。
- 工作和生活：资料和面板可以标成“工作”或“生活”，由 AI 写入时标，或你在页面上选。标过之后，首页、资料和面板上会出现“全部 / 工作 / 生活”筛选。
- 邀请链接和令牌可以只限一边：比如给公司电脑的邀请链接选“只看标为工作的”，那个浏览器就只看得到标了“工作”的资料和面板；没标的、标为生活的、状态、数字、日报和日记都看不到。令牌同理（`daybook token add … --area work`）。
- 首页的输入框移到了最上面，两个按钮各写明去向：“记到工作日报”（今天做了什么，写进今天的日报）和“记到日记”（先存为素材，之后整理成日记，不进日报）。两种都可以配照片。
- 每一天有了标题：几个词说这一天干了什么，显示在侧边栏的日期下面、首页的“最近几天”和当天页面上。日报由 AI 写的时候会顺手起一个；以前的日报没有标题，就用摘要的第一句。标题可以自己改（当天页面上的“改标题”，或 `daybook edit <日期> --title "…"`），改过的标题在日报重新生成时会保留。那一天如果写了日记，列表里优先显示日记的标题；把页面筛到“工作”时只显示日报的。
- 每一天是一页，日记和工作日报都在上面，不用切换。两样都有时，日记是正文，日报是右边一张小一号的卡片，窗口窄或在手机上就排到日记下面；日记只有素材、还没成文时反过来，日报是正文。只有一样时那一样占满，另一样在下面留一个小入口（记一句日记，或者生成、手写日报）。日期缩成标题上面的一行小字，作者和时间在标题下面。常用的“编辑”“分享”放在外面，重写、修改记录、删除这些收进“⋯”；有新素材要写进去时，“更新”会单独亮出来。日报的原始素材收在日报下面，点开才展开。两边各有自己的“分享”，分享日记的链接里没有日报，反过来也一样。
- 没有接 AI 的 Daybook 上，“让 AI 整理成日记”照常显示，点了会说明缺什么、有哪几种接法；日报页也会提示生成的只是素材提纲。借一台电脑的 AI 更方便了：“设置 → 设备”里，愿意借出 AI 的设备旁边有“让它来写”。
- 修复：装在服务器上、自己没有 AI 命令行的 hub，即使指定了借出 AI 的设备，日报仍然只生成提纲。现在会交给那台设备来写。
- 修复：分享链接发到 iMessage 之类的聊天里，预览只显示“Daybook”。现在显示那份资料、那篇日记或日报的标题，日记和日报还带上日期；正文不会出现在预览里。没有标题的显示日期。
- 分享链接可以加备注：生成时或之后写一句“发给谁、用在哪”，只有你自己在列表里看得到，拿到链接的人看不到。命令行是 `daybook share add … --label "…"` 和 `daybook share label <id> "…"`。分享出去的日报会带上那一天的标题。
- Daybook 不再记 to-do。`daybook todo`、首页和菜单栏的“加到 to-do”、每条待跟进旁边的“加到 to-do”都去掉了，Daybook 也不再往 Cadence 里写任何东西：要做的事请直接记在任务管理器里，发生过的事用“记到工作日报”。以前记下的 to-do 还在 Cadence 里，不受影响；旧版本的采集端发来的 to-do 会作为当天的一条笔记留下。首页的“待跟进”保留，它每次从最新一篇日报重新算，不会越积越多。Cadence 里完成的任务仍然会作为素材写进日报。
- 接入了 hub 的电脑上，`daybook` 命令现在能操作 hub 上的所有内容，和 MCP 工具能做的是同一套：日记（`daybook journal add`、`show`、`write`、`draft`、`style`）、面板和组件（`daybook board`、`daybook widget`）、日报（`daybook show`、`days`、`search`、`edit`）、项目和路线图（`daybook project`）、阶段回顾和年度的信（`daybook summary list`、`show`、`edit`、`build`、`letter`）、各项目用时（`daybook stats`）、修改记录（`daybook history`）。其中要 AI 写的（`summary build`、`summary letter --write`、`project roadmap --draft`）由 hub 上接的 AI 来写。以前这些只能在 hub 那台机器上用。在接入了 hub 的电脑上 `daybook note` 记下的话也会立刻发到 hub，不用等下一次同步。
- 新命令 `daybook tool list`、`tool show <名字>`、`tool call <名字> '<JSON>'`：在命令行里按名字调用任何一个 MCP 工具。没有 MCP 客户端、只有命令行的 agent 也能用到全部功能。
- 每台设备的命令行能碰什么可以单独定。“设置 → 设备”里每台设备下面可以选“全部内容和日记”（默认）、“全部内容，不含日记”或“只发送，不读不写”；命令行是 `daybook device add <名字> --scope …` 和 `daybook device scope <名字> …`。设备永远改不了 hub 的设置。发令牌和邀请、生成分享链接、彻底删除资料、删除状态和日记、启用数据来源，这些仍然只能由你自己在 hub 的页面或命令行上做。
- 新的 MCP 工具：列出有内容的日期、修改某天的日报（原文留在修改记录里）、读项目和写路线图、读写月度季度年度回顾、查看一篇文档的修改记录和旧版本、把占用转交给别人、恢复删掉的组件、删除面板、设置日记的写法；还有让 hub 自己的 AI 写阶段回顾、写年度的信、起草路线图，给项目改名或合并、把不算工作的项目隐藏，以及查看各项目用了多少时间。
- 放在 Fly 上的 hub 可以自己写日报了，用的是你自己的 Claude 订阅：先在登录了 Claude 的电脑上运行 `claude setup-token`，把得到的令牌存成 Fly 的 secret（`fly secrets set CLAUDE_CODE_OAUTH_TOKEN=…`），再运行 `DAYBOOK_AI=claude deploy/fly.sh <名字>`。镜像里会装上 Claude Code，机器内存从 256 MB 升到 512 MB（另有 1 GB 交换空间），Fly 的费用会相应增加一些；想先在最小的机器上试，前面加 `DAYBOOK_MEMORY=256`。也可以改用 API key，那样按 API 另行计费。自己用 Docker 跑的话，对应的是 `--build-arg AI=claude`。详见 docs/self-hosting.md。
- “状态”页里写日报的 AI 旁边多了“试一下”：让它回一个字，当场知道它有没有装好、有没有登录，出了错会显示原话。
- 编辑资料时可以直接选“工作还是生活”，也可以勾上或取消“长期保留”，不用再回到详情页去点。设了分类之后，这里改为选分类。
- 修复：hub 设成对外网开放（`listen public`）的那台 Mac 上，菜单栏应用的请求会被拒绝。现在它能正常显示和记录了。
- 资料可以自由地写了，不再只是“几节文字 + 清单 + 附件”。正文里单独写一行 `![说明](文件编号)`，图片、视频或录音就出现在那个位置，连着的几行会并排显示；可以选一张图作封面，显示在标题下面和列表里（正文里已经放了这张图的话，标题下面不再重复显示）；一节可以不写小标题，整篇用自己的 `##` 分段也行；标题多的资料会列出目录，点一下跳过去：窗口够宽时目录在正文左边，带小节，跟着滚动标出正在读的那一段；窄窗口在标题下面排成一行，手机上是可以横向滑动的一行。放进正文的文件不会在“附件”里再列一遍。分享链接看到的是同样的版面。
- 编辑资料时，每个图片、视频旁边有“放进正文”（在光标处插入）和“设为封面”。
- Markdown 多认了几样：`> 引用`、`---` 分隔线、`*强调*`、`~~删除线~~`。日报、日记、资料都一样。
- 让 AI 用你的照片写游记：先把照片加进一份资料，再让 AI 把它写出来。新的 MCP 工具 `get_brief_photo` 让 AI 真的看到每张照片，再决定放在哪、配什么说明。
- 资料的版面有了层次：标题和每一章用主题色，章名下面有一道短线；章里的小节是深色粗体；表头用主题色，行距更松；引用变成浅色底的提示块。换主题时这些颜色跟着走。
- 带 AI 的镜像里，Claude Code 的版本固定为 Daybook 试过的那一个，不再是部署当天的最新版，免得它哪天改了默认行为、重新部署一次 hub 就写不出日报。`deploy/fly.sh` 每次部署完会让 AI 回一个字并把结果打印出来；登录失败时，检查结果会说明是令牌过期还是版本的问题。想用最新版，在部署命令前加 `DAYBOOK_CLAUDE_VERSION=latest`。
- 日记里的照片和视频不能放进资料：资料可以交给 AI 或分享出去，日记不行。
- “来源状态”页现在按机器分开：这台机器自己采集的、各台设备采集的、这台机器的运行状态。hub 跑在服务器上、自己没有东西可采集时，它那一栏收成一行。每台设备列出它最近发来了什么、哪些来源关掉了、发来的详细程度。
- 在 hub 上改一台设备的采集设置：在“来源状态”里它那一栏，可以关掉或恢复一个来源、改发来的详细程度、多排除一个路径。这是请它改：那台机器上的人点了允许才生效（Mac 上是弹窗，别的机器上是 `daybook job allow`），等待中的请求列在下面，可以取消。在那台机器上直接 `daybook config set` 也一样。
- 设备只把采集设置里的开关和数量告诉 hub（哪些来源关了、发多少、搜索几个文件夹、排除了几个路径）。文件夹和路径的名字不离开那台机器。旧版本的设备要更新后才会报告。
- “设置”页开头写明这是哪台机器、是 hub 还是采集端。“配置项”按用途分了组：这台机器采集什么、发给 hub 什么、日报怎么写、页面和访问、这台机器；只列出对这台机器起作用的那些。采集端的设置页不再显示“Agent 接入”和“日报要求”，这两样在 hub 上。
- Fly 上的 hub 可以加大磁盘：`DAYBOOK_DISK_GB=10 deploy/fly.sh <名字>`，第一次部署或以后任何一次都行。数据原地不动，Daybook 自己的文件上限（`attachments_max_mb`）跟着调到同样大小。范围 1 到 500 GB；只能加大，不能再缩小；Fly 按容量收费，不管用没用。脚本会打印每月多少钱。
- Fly 上的 hub 可以用自己的域名：`DAYBOOK_DOMAIN=daybook.example.com deploy/fly.sh <名字>`。脚本向 Fly 申请这个域名的证书，让 hub 用它发链接，并打印要在域名服务商那里加的 DNS 记录。要在创建通行密钥之前做：通行密钥是跟着域名走的。以后再部署不用重复写，hub 会保持原来的地址。
- 修复：已经加入 hub 的电脑再运行一次 `daybook join`（比如换成新的地址）时，后台的发送进程可能没能重新启动，launchd 报 `Bootstrap failed: 5: Input/output error`，之后这台电脑就不再往 hub 发东西。现在会等旧的进程退出再启动新的，被拒绝了会再试。安装和更新时重启页面服务也是同样的做法。`daybook doctor` 和菜单栏现在能看出“发送进程装了但没在运行”，并告诉你怎么恢复。
- 修复：更新之后，Daybook 在“聚焦搜索”等应用列表里可能变成一个白底蓝格子的空白图标。更新是在原位置换掉应用的，macOS 还按它记得的旧样子显示。现在更新完会重新登记应用，图标不会丢。
- 修复：加入了 hub 的电脑更新之后，本机页面的服务还停在旧版本，要到下次登录才换。现在和发送进程一起重启。
- 英文界面里带年份的日期改成月在前：`12/20/2026, 02:05`，短的写成 `Dec 20`。中文界面不变（`2026/12/20 02:05`）。某一天的名字仍然是 `2026-12-20`。
- 一天过完后会自动补写一次日报：过了零点 20 分钟左右，Daybook 把前一天在最后一次生成之后才出现的内容写进那天的日报，傍晚生成之后做的事不会再漏掉。当时电脑关着或睡着就先记着，下次开机时补上；日报由另一台电脑代写的，等那台电脑上线再补。没改过的日报会重写，改过的只在末尾追加；没有新内容就不调用 AI。
- 日报页面会告诉你它是不是最新的：生成时间后面出现“之后又有 N 条新素材”时，说明这些内容还没写进日报，“更新”按钮会高亮，点一下马上写进去。
- 合上盖子的电脑再打开后，一分钟内就会把内容发给 hub，不再等到下一个 15 分钟。
- 日记正文更好读：段落之间留出明显的空白，照片和它下面的说明都居中。
- 日记、资料和笔记里的照片，点一下就在当前页面上放大，不再新开标签页：再点一下或按 Esc 关闭，按左右方向键或左右滑动看同一篇里的其他照片。
- 页面右下角的“AI 助手”对话框下掉了，连同它的设置（`chat_cmd`、`chat_model` 等）和 `daybook propose` 命令。要让 AI 补日报、写日记、整理资料，用你自己的 AI：通过 MCP 接进来（设置 → Agent 接入），或者让它直接运行 `daybook` 命令，两条路能做的事一样。助手以前改过的内容还在，历史记录里仍标为“助手”。设置页的“反馈问题或建议”现在直接打开 GitHub 上填好的反馈页。
- hub 的侧栏里“资料”和“面板”一直都在，不用等到有了第一份资料或第一块面板才出现。
- 侧边栏不再有单独的“日记”入口，改成在日期列表上筛选：全部、只看有日记的日子、只看有日报的日子；只写了日记、没有工作记录的日子也会列出来。日记有了话题之后，还可以按话题筛。
- 自己写日记有了一个像样的编辑器：上面是标题，中间一排工具（小标题、加粗、高亮、删除线、有序和无序列表、引用、分割线、插入照片或视频、链接），下面直接是排好版的正文，照片就显示在你放的位置，可以给每张写说明；照片也可以粘贴或拖进来。行首打 `## `、`- `、`1. `、`> ` 会直接变成对应的格式。写到一半页面被系统关掉或刷新，再打开会接着上次的内容。想直接改 Markdown 原文，点工具栏右边的“Markdown”。
- 话题：日记可以加几个话题（编辑器最下面的“# 添加话题”），资料的标签也算同一套。点任何一个 `#话题`，会打开这个话题的页面，把带它的日记和资料列在一起；侧栏的“话题”列出全部话题和各有多少日记、资料，首页也有。AI 写日记时也可以带话题（`write_journal` 的 `tags`，或 `set_journal_tags`），命令行是 `daybook journal write --tag …`、`daybook journal tag …`、`daybook brief tag <id> …`（改已有资料的话题）、`daybook tag list`、`daybook tag show <话题>`。AI 给资料加标签时也会先看你已有的话题，不另造近义词。没有日记权限的令牌和访客看不到日记的话题。
- 侧边栏分成两组：“按天”（日期、总结）和“按主题”（资料、话题、项目）。点“资料”或“话题”，下面的列表就换成资料或话题，和日期、项目一样点一下就打开；受邀只读的浏览器也能在这里看到它能看的资料。
- 日子、资料和项目互相连起来了。资料可以写明是哪几天的事（编辑页的“是哪几天的事”，或者 AI 写的 `date_range`），那几天的页面在日期下面列出这份资料，资料页上也列出其中有日记或日报的日子，点一下就过去。资料还可以归到一个项目（编辑页的“属于哪个项目”，或 `project`）：资料页有到项目的链接，项目页最上面列出它的资料。
- AI 和命令行可以按项目找资料：`list_briefs` 的 `project`，`daybook brief list --project <名字>`。AI 读某一天的日记（`get_journal_day`）时，会一并知道覆盖这一天的资料（需要资料的读权限）。
- 正文栏加宽了：文字从大约 720 像素宽加到大约 900 像素，带目录的长资料和日记、日报并排的那一页在大窗口上也跟着变宽。窗口不够宽时和以前一样。
- 侧边栏可以收起来：点侧边栏右上角的按钮收起，页面左上角会留一个小按钮把它叫回来，浏览器会记住你的选择；没在打字的时候按 `[` 也行。收起之后，带目录的长资料和并排的日记、日报在窄一些的窗口上也排得下。平板和手机上侧边栏本来就是抽屉，这个按钮用来关上它；在 iPad 上，贴着屏幕左边缘向右滑是系统的“后退”手势，页面关不掉它，要拉出侧边栏请从屏幕中间起手，或者点左上角的 ☰。
- 每个页面上方有了一条顶部栏，内容不再顶着窗口上沿。平时它写着这一页属于哪里（比如“Daybook / 资料”），点一下就过去；往下滚、标题看不见以后，它显示这一页的标题（点一下回到顶部），看资料时右边还有“编辑”和“分享”。侧边栏收起后，叫回它的按钮也在这条栏上。手机和平板上原来只写着“Daybook”的那条也换成了它。
- 修复：在一页很靠下的地方点开另一页，新页面会从同样靠下的位置开始。现在新打开的页面从顶部开始，按“后退”会回到离开时的位置。
- 日报里每个项目的标题旁边又能看到投入时间了：hub 上的日报不写机器名，之前因此对不上，时间全挤在开头一行里，每项还重复同一个机器名。
- 资料的状态、日期和作者移到了标题下面一行，不再跟在标题后面；分享出去的资料、项目页和总结页也一样。分享出去的日记和日报也是标题在前，日期在标题下面。
- 修复：分享出去的资料，正文里指向自己附件的链接（比如“账单原件”）对方点不开，会被要求登录。现在能直接打开。收回分享链接后，对方浏览器里也不再留着附件的旧副本。
- 每篇日记上的“作为文风参考”按钮去掉了。文风参考在“设置 → 日记”里贴；以前标记过的日记也列在那里，可以移除。
- 正文里可以用 `==高亮==`。
- 修复：接进来的 AI 会以为只能写今天和昨天的日记（日报和笔记也一样）。其实任何一天都能写，是工具说明里“YYYY-MM-DD, today or yesterday”这句被读成了限制。现在说明里写清楚：哪一天都可以，today 和 yesterday 只是两个可以直接用的词。
- 修复：AI 有时把项目标题写成“个人主页（my-site）”这样带说明的样子，这个标题就不再链接到项目页，旁边的投入时间不显示，项目页里也少了这一天。现在名字旁边带括号说明的标题照样认得出是哪个项目，同时要求 AI 只写项目名。
- 修复：有的日报在“未完成事项”上面多出一行 `<!-- open-items -->` 标题。那是 Daybook 用来找到这一节的隐藏标记，AI 偶尔把它写成了标题。现在保存前会改回来，已经存下的日报显示时也不再露出它。
- 资料里用反引号括起来的内容（订单号、地址、电话、Wi-Fi 密码）点一下就复制，手机上不用再长按选字；分享出去的页面也一样。
- 资料里可以放二维码：写一个 ```qr 块，里面的文字就画成二维码，点一下放大；放在“展示”的那一节里，全屏给对方扫。新建分享链接时也会给出这个链接的二维码，对方扫一下就能打开。二维码在页面上直接画出来，内容不会发到任何地方。条码不生成：店家的条码必须是他们发的那一个，把它的图片放进资料即可。
- 资料里可以放金额表：写一个 ```ledger 块，每行“名目 | 金额 | 备注”，页面自动合计，不用再手算。行首写 `[x]` 表示已结、`[ ]` 表示未结、`[-]` 表示列出来但不计入，表格下面分别给出合计、已结和未结。AI 读资料时拿到的是算好的合计，不用自己加。
- 资料可以标记“等回复”：这件事卡在别人那里时，记下在等谁，列表里用一个带颜色的标记显示在等谁、等到第几天；超过设定的天数（默认 7 天）没消息，标记变成橙色，它也会排到首页最前面提醒你跟进。点“跟进过了”天数重新数，点“有回复了”结束。命令行是 `daybook brief wait`，AI 用 `update_brief` 的 `waiting`。提醒只出现在首页，不会推送到手机。
- 附件多于一个的资料有“全部下载”，一次打包成一个 zip；分享页上也有。命令行是 `daybook brief zip <id>`。
- 资料可以分类了。分类由你自己定（比如档案、计划、旅行、办事）：在资料页点“分类”，添加、改名、排序、删除都在那里。每份资料属于一个分类，或者不分。资料页和侧边栏按分类分组；还没归类的排在最前面的“未分类”里，旁边有下拉框，选一下就归过去，资料自己的页面上也能改。每个分类选一种做法：“办完就收起”（办完的折叠到这一类的“已完成”里），或“一直留着”（档案、计划、游记这类不会办完的，平时不上首页，办完的也留在列表里，标着“已完成”，侧边栏里是一个勾）。给分类改名，这一类的资料跟着改；删掉分类不会删资料，它们回到“未分类”。AI 只能把资料归到你已有的分类里，不能自己新建。命令行是 `daybook kind list|add|rename|keep|move|rm` 和 `daybook brief kind <id> <分类>`。一个分类都没设时，页面和原来一样。
- 首页的“资料”现在只列需要你处理的：进行中的事，加上在等回复或有未结款项的长期资料。顺序是该跟进的、已过期的、3 天内到期的、有未结款项的，然后才是其他；上面有一行汇总，比如“该跟进 1 件 · 3 天内到期 1 件 · 未结 2 笔”。列表里每份资料也会标出未结的金额。
- “在首页显示”现在只对长期资料有用，默认关闭：点了它，这份长期资料就一直留在首页。以前每份新资料都自动带着这个标记，等于没有；升级后旧的标记不再算数，想一直放在首页的长期资料请重新点一次。进行中的资料本来就在首页，不能再单独从首页拿掉。
- 资料列表里，每份资料的标签现在直接显示在它那一行。
- 接进来的 AI 每次对话要读的工具说明少了大约六成。以前，一个你给了全部权限的 AI 每次对话一开始都要读完 71 个工具的说明，大约 2 万 token，不管这次用不用得上。现在，能用的工具超过 30 个的 AI 只会列出日常用的那些（资料、日记、标签、搜索、读某一天的内容），大约 8 千 token；其余的（共享状态、数字、面板、项目和回顾、hub 的设置）在它需要时用 `more_tools` 读说明、用 `use_tool` 调用。它能做的事一件没少，权限也没有变；权限本来就少的 AI 看到的和以前一样。想让所有工具照旧全部列出：`daybook config set mcp_tools all`；只想给某一个 AI 全部列出，让它连 `…/mcp?tools=all` 这个地址。会逐个工具问你“是否允许”的客户端，对没列出的工具现在问的都是 `use_tool`。
- 资料里可以有时间线了：里程碑、计划的几个阶段、一件事的经过，画成一条竖线上的一个个节点，已完成的打勾，进行中的高亮并标出“进行中”，还没到的是灰色；每一步旁边是时间，下面是说明。颜色跟着你的主题和深浅色走，手机上、分享页上、全屏“展示”里都一样。让 AI 把计划或进度“写成时间线”就行；自己写是一块 ```timeline，每行“事项 | 时间 | 说明”，行首 `[x]` 已完成、`[>]` 进行中。在资料自己的页面上，点一下某一步的圆点就能改它的状态：还没到 → 进行中 → 已完成，再点回到还没到；不用编辑正文，也不需要另外配一份清单。让 AI 改也只改那一步，不用重发全文；命令行是 `daybook brief step <id> <哪一步> done`。分享页和全屏展示只显示，不能改。
- 资料之间可以互相链接了：在正文里写 `[[brief_…]]`（显示对方当前的标题，改名后自动跟着变）或 `[[brief_…|想显示的文字]]`，以前写的普通链接也算。被提到的那篇底部会自动列出“被这些资料引用”，点一下过去；归档一份还有人引用的资料时会提醒你。只能看“工作”或“生活”一边的人看不到另一边资料的标题，也不会知道它存在；分享链接里不显示引用。
- 看某一天、一份资料、一个项目、一篇总结或一个话题时，顶部栏多了一个小箭头：点开就能搜索并直接切到另一个，不用先回列表。资料平时列出进行中和长期保留的，搜索时也包括已完成和已归档的；键盘上下键选、回车打开。
- 资料页上可以直接拖动分类的标题来调整顺序（手机上长按再拖），松手自动保存，侧边栏跟着变，不用再进“分类”里改。
- 电脑上侧边栏的字小了一号，行也更紧凑，一屏能看到更多；手机上不变。
- 资料页更宽敞：内容短的资料不再在旁边列目录，整页都留给正文；长资料的正文也更宽。表格占满整个宽度，文字会自动换行，列太多、太窄时才需要左右滑。顶部栏切换资料的列表按分类分组，正在看的那份整行高亮。
- 皮肤可以自带会动的背景：`daybook theme add <名字> --file <css> --scene <html>`，里面用 HTML、SVG 和 CSS 动画画什么都行，显示在内容后面，分享出去的页面也有。它关在一个单独的框里，不能运行脚本、不能联网，也碰不到页面上的内容。
- 列表里的资料如果清单还没勾完，会用醒目的标签写出还剩几项待办，不再只是一个灰色的“0/3”。
- 列表里资料下面的话题标签可以点了，点一下打开那个话题的页面。
- 修复：在资料页勾选清单后，侧边栏里的进度（比如“2/4”）不会马上变；连着快速勾几项时，页面可能把其中一项显示成没勾。
- 资料的附件数只算单独挂着的文件，正文里的配图和封面不再算进去；文件都在正文里的资料，不再列“附件”一栏，只在正文后面留一个下载按钮。

### English
- New: briefs. Have an AI file what you will need away from the keyboard (a shopping list, installation steps, return labels) as a brief in Daybook. Open it on your phone, tick its items, download or print its files; Show puts the part meant for a shop assistant on the whole screen in large type. Mark it done or archive it and it is filed under that day, where search still finds it. Briefs appear on the home page and in the sidebar once there is one.
- An AI elsewhere can work with Daybook over MCP: Settings → Agents makes a token for it and says which parts it may touch (briefs, reports, state, numbers, boards; each to read or to write). The token is shown once and can be revoked at any time; everything done with it is logged (`daybook audit`). A token cannot open the settings, and no tool runs a command on your computer.
- A connector that only takes an address and cannot be given a token (the ones in claude.ai, for instance) signs in by itself: it sends you to an approval page on your Daybook, where you choose what it may do and press Allow. Connected apps are listed in Settings → Agents and can be disconnected there. This needs Daybook at an HTTPS address.
- An agent on the same computer can use commands instead: `daybook brief add`, `brief list`, `brief check`, `brief status`, `brief attach`.
- Briefs are yours to manage: on the page, Edit changes the title, deadline, tags, sections, checklist and files, New writes one yourself, and Delete removes one you no longer want. A deleted brief stays under Recently deleted for 30 days, where it can be put back or removed for good. An AI can still only archive; one that reads or changes a brief you deleted is told so.
- Files have a limit: the files of briefs and notes together take at most 1 GB unless you change it (`attachments_max_mb`), and Settings shows how much is used. When that is full, or the disk nearly is, an upload is refused and says why. A file that no brief or note uses any more is removed after 7 days.
- `daybook brief add` (and `list`, `show`, `check`, `status`, `attach`) run on a machine that joined Daybook act on the briefs over there instead of staying on that machine.
- Search covers reports and briefs.
- Opened on the computer itself or over HTTPS, the page keeps a copy: without a connection, the briefs in progress and their files still open, under a line saying it is the last copy.
- New setting `public_url`: when Daybook is reached through a reverse proxy or a tunnel, set the outside address and links to briefs and to the MCP endpoint use it.
- New: state. What only one project can use at a time (a sequence, a port, a test environment) is claimed with `daybook state claim shared-sequence/Q --by project-x`. Every machine and every AI sees who holds it and since when; a second claim is refused and told who the holder is. Released, it can be claimed again, and every change is kept as history. On the page it is under Boards → State.
- New: boards. The few numbers you look at every day, in one place. Tell Daybook where to read them (an address that answers JSON, a web page, a command of yours) or report them yourself (`daybook metric snapshot`). Every reading is kept, so a dashboard that shows only the present still gets a history: the card shows the change since last time and links back to the original. When a reading fails the card says so and names the day its numbers are from, rather than showing old numbers as new.
- An AI proposes a source, you approve it: it can write down where to read and which numbers to take, but nothing is read until you looked at it under Boards → Sources and pressed Enable. A source inside a company network is read by a machine that can reach it, which sends back only the numbers; the credential stays on that machine (`daybook secret set`) and is never uploaded.
- Charts without configuration: tell an AI "put project A's DAU of the last 30 days on my home page as a heatmap" and it writes a description of the chart, previews it and saves it; from then on it redraws itself from new data. Line, bar, area, scatter, heatmap, calendar and pie; colours and fonts follow the theme. A description may hold no code.
- An AI with the admin scope can make a colour theme for you (seven colours each for light and dark). It gives colours only, a combination that leaves text unreadable is refused, and it cannot hand in a stylesheet.
- Daybook can live on a server of your own: run the install command with `--hub` on a Linux machine that stays on, put HTTPS in front, and your phone opens it anywhere and the reports are written with the Mac asleep. `docs/self-hosting.md` has the steps.
- No server to look after: `deploy/fly.sh <name>` puts it on Fly.io with one command. It is made in your own Fly account, comes with an HTTPS address, and keeps its data on a disk of yours; running it again is the update, and the data stays. The same image runs with Docker on a machine of your own.
- New ways to sign in: `daybook access` on the server prints an access link; open it once on your phone. Then add a passkey under Settings → Sign-in and further devices need no link. An invitation link lets another browser (a work computer, say) read briefs and boards only: no reports, and nothing can be changed.
- Other machines can send to Daybook themselves instead of being fetched from over ssh: run `daybook device add <name>` where Daybook lives, and the command it prints on the other machine. What goes over is each day's whole record; keep something back on that machine by excluding a folder (`exclude`) or switching a source off (`disabled_sources`). `push_detail` (full, short, counts only) from the earlier betas is gone: a machine that was set to short or counts stops sending after the update until you run `daybook config reset push_detail` on it. On a Mac that joined this way, the menu bar opens the page over there and still shows the day at a glance: what this Mac did today by project (looked up as you open it), what the other machines sent, and what the last report left open, all asked of the hub. Its last line says how sending goes (where to, when it last worked); a request waiting for your answer comes first, and can be allowed or denied right there. Adding a note works as before.
- A server with no AI login is fine: a machine that has one can write for it (`daybook join … --lend-model` there, `daybook config set summarizer_device <name>` on the server). Reports, month, quarter and year reviews, roadmap drafts, the journal and the year's letter are all written by it: reports with its `summarizer_cmd`, reviews and the journal with its `review_cmd`. The server sends it the text to write from and which kind of writing it is, never a command.
- Add a source on a computer from your phone: have an AI list the git repositories under a folder of that computer, then add the ones you pick. Each step has to be allowed at that computer (a dialog, or `daybook job allow`); while it is off the request waits and says which machine it waits for. Only a fixed handful of things can be asked, and running a command is not among them.
- Update Daybook on another machine from here: Settings → Devices has an Update button beside a machine whose version differs (`daybook job add <name> collector.update` on the command line). That machine downloads the release and checks its signature itself, then restarts its collector, with nobody at it. Daybook here chooses the moment, not what gets installed; a machine with `update_check` off refuses.
- Notes take photos: on a phone, a note can carry pictures from the camera or the library; they are made smaller before upload.
- Backup and moving: `daybook backup` writes everything into one file (which is the export, and opens with any archive tool), and `daybook restore` puts it in place on another machine; what was there is moved aside, not deleted. On the page it is under Settings → Backup and moving.
- `daybook doctor` also checks whether the outside address is HTTPS, whether a passkey exists, which machine has gone quiet, which source fails to read, and which requests wait for someone's yes.
- Running `daybook` with `sudo` left root's files in the data folder, which Daybook could then no longer write to; the audit log was the first to stop. Running as root in somebody's data folder is now refused, with the account to use instead, and `daybook doctor` names files that already belong to another account and the command that hands them back.
- The install command and `daybook update install` work on Linux.
- Security: a request passed on by a reverse proxy or a tunnel is no longer taken for this computer itself. A proxy that rewrote the Host to localhost used to let in anyone who could reach it, without the access link; such a request now needs the access link or a token.
- The letter about a year can be shared: Share turns the whole letter into a picture and copies it, ready to paste or save. It carries Daybook's name, icon and repository address.
- The letter is written differently: the model gets the year's records and writes to you as the one on the other end of your prompts, without being told what to notice or how to say it. It uses the strongest model there is (Claude Fable, or Opus where that is not available) and thinks before it writes, so it takes a few minutes.
- On tablets and phones, a swipe to the right brings the sidebar out, and one to the left puts it away.
- Fixed: a page left open, such as Daybook on a home screen, stayed on the old version after an update and did not show new features. It reloads itself now.
- Access tokens and keys in what you typed (a GitHub token, say) are replaced by `[secret]` when collected: they are no longer stored or sent to a model.
- New: a journal. A private diary kept apart from the work reports. Drop things into a day as it goes (a line, a few photos, a clip or a recording) and write them up as that day's entry tonight, or days later. It is on each day's page, beside that day's work report; the box on the home page has a new "To the journal" button, and what goes there stays out of the work report.
- An AI can write the entry: one of your own that was given the journal (Claude, Muse…) reads the material, looks at the photos and saves the entry; a Daybook that has a model can do it from the day's page ("Have AI write it up"), going by your words only, since it cannot see photos. Material added afterwards is marked as not in the entry yet and can be worked in. The entry is yours to edit, every version is kept in its history, and an AI that changes an existing entry must have read the version that is there.
- You decide how the journal is written: Settings → Journal takes your instructions in your own words and up to 8 entries you wrote before as examples of your voice.
- The journal is a permission of its own: "All" does not include it, and a guest link and a token without it cannot read it or find it by searching; a computer of yours that joined can read and write it unless you turn that off for it under Settings → Devices; an app that signs in by itself gets it only if you tick its box on the approval page. An entry may use that day's work report as context (a switch in Settings); a work report never reads the journal.
- The journal can keep the place and the weather: press "Place" while writing something down, or "Add a place" under the date, and use where you are now, look up a town or type a name; a place used before is recognised next time. With a place, the day's weather is looked up by itself and shown under the date ("Shanghai · light rain 6–11°"), for past days too. Nothing is located unless you press it. A position is kept to about 1 km; the weather comes from Open-Meteo, which is told only a position about 10 km coarse and the day (or the town you typed), and can be switched off under Settings → Journal. Places and weather are in no work report and on no shared page. On the command line: `daybook journal add … --place Shanghai`.
- A video or a recording in the journal can be up to 100 MB and is stored as it is: an iPhone's recordings play in Safari, and not always in other browsers.
- Share links: a brief, a day's journal entry or a day's report can be shared with a link (Share on its page). Whoever has it reads that one page and its files without signing in, and sees nothing else of your Daybook; it shows the page as it is when opened. A link lasts 1, 7 or 30 days or until you take it back, and stops working the moment you do. Settings → Shared links lists them all, with how often each was opened. Only you make a link; an AI cannot. A Daybook that runs only on your own computer makes links nobody else can open, and the dialog says so.
- Briefs kept for the long run: goals for the year, a bucket list and whatever is never "finished" can be marked "Keep for the long run" on the page (an AI can mark it when filing). They are listed apart under Kept, are not counted as in progress, stay off the home page (unless one is waiting on someone, holds an amount still open, or you chose "Show on home" for it), and a deadline on them is shown without being chased. Their items are ticked as usual. Once you have kinds, a brief's kind decides whether it is long-lived: see "Briefs can be sorted into kinds" below.
- Work and life: a brief and a board can be marked Work or Life, by the AI that files it or by you on the page. Once something is marked, the home page, the briefs and the boards offer an All / Work / Life filter.
- A guest link and a token can be held to one side: an invitation for the office computer set to "Only what is marked Work" shows that browser the briefs and boards marked Work and nothing else: not what is unmarked or marked Life, and no state, numbers, reports or journal. The same for a token (`daybook token add … --area work`).
- The box on the home page moved to the top, and its two buttons say where a line goes: "Work report" (what you did; it goes into today's report) and "Journal" (kept as material for an entry later, never in a report). Photos go with either.
- Every day has a title: a few words on what the day was about, shown under the date in the sidebar, in the home page's recent days and on the day's page. The AI that writes the report gives it one; an older report is told by the first clause of its summary. You can change it ("Change title" on the day's page, or `daybook edit <date> --title "…"`), and your title is kept when the report is rewritten. Where the day has a journal entry, lists show that entry's title first; with the page turned to Work they show the report's.
- A day is one page with its journal and its work report both on it, and nothing to switch. With both, the journal is the page and the report a card in smaller type beside it, or under it in a narrow window and on a phone; while the journal has only material and no entry yet, it is the other way round. With one of them, that one has the page and the other is a small way in underneath (a line for the journal, or a report to generate or write). The date is a small line over the title, and who wrote it and when is under it. Edit and Share are at hand; writing again, history and removing are behind "⋯", and Update shows by itself when there is something new to write in. The report's raw material is folded under it. Each side has its own Share: a link to the journal never carries the report, nor the other way round.
- Where no AI is connected, "Have AI write it up" stays on the page and says what is missing and the ways to connect one; the day's page says that a generated report is only an outline. Borrowing a computer's AI got easier: under Settings → Devices, a device that lends its AI has a "Let it write" button.
- Fixed: a hub on a server with no AI command line of its own went on writing plain outlines even after a device that lends its AI was chosen. That device is asked to write now.
- Fixed: a shared link sent in Messages or another chat was previewed as just "Daybook". The preview now has the title of the brief, the entry or the report, and the day of an entry or a report; none of the text. Without a title it shows the day.
- A share link can carry a label: a note of your own on who it is for or where it went, given when the link is made or later. Only you see it, in your lists; nothing under the link has it. On the command line: `daybook share add … --label "…"` and `daybook share label <id> "…"`. A shared report shows its day's title.
- Daybook no longer files to-dos. `daybook todo`, "To-do" on the home page and in the menu bar, and "Add to to-dos" next to an open item are gone, and Daybook writes nothing into Cadence any more: something to do belongs in your task manager, something that happened goes to the work report. To-dos filed earlier are in Cadence as before; one sent by a collector on an older version is kept as a note of its day. The home page's open items stay: they are worked out afresh from the latest report each time, so they cannot pile up. Tasks finished in Cadence are still read into the report.
- On a computer that joined a hub, the `daybook` command now works on everything the hub holds, the same ground the MCP tools cover: the journal (`daybook journal add`, `show`, `write`, `draft`, `style`), boards and widgets (`daybook board`, `daybook widget`), the reports (`daybook show`, `days`, `search`, `edit`), projects and roadmaps (`daybook project`), the reviews of a period and the letter about a year (`daybook summary list`, `show`, `edit`, `build`, `letter`), time per project (`daybook stats`) and each document's history (`daybook history`). Where a model writes (`summary build`, `summary letter --write`, `project roadmap --draft`) it is the one connected on the hub. Before, these ran only on the hub itself. A `daybook note` on such a computer now reaches the hub at once instead of with the next sync.
- New commands `daybook tool list`, `tool show <name>` and `tool call <name> '<JSON>'` call any MCP tool by name from a shell, so an agent with a command line and no MCP client reaches all of them.
- What each device's command line may touch is yours to set. Under Settings → Devices every device has a choice of "Everything, and the journal" (the default), "Everything but the journal" and "Sends only, reads and writes nothing"; on the command line it is `daybook device add <name> --scope …` and `daybook device scope <name> …`. A device can never change the hub's settings. Handing out tokens and invitations, making share links, deleting a brief for good, removing a state or a journal entry and enabling a metric source stay yours alone, on the hub's page or its own command line.
- New MCP tools: list the days that have something, change a day's report (what was there stays in its history), read a project and write its roadmap, read and write the review of a month, quarter or year, read a document's history and earlier versions, hand a claim to somebody else, bring a removed widget back, remove a board, and set how the journal is written; and have the hub's own AI write the review of a period, write the letter about a year or draft a roadmap, rename or merge a project, hide one that is not work, and read how much time each project took.
- A hub on Fly can write the reports itself, with your own Claude plan: run `claude setup-token` on a computer where you are logged in to Claude, store the token as a Fly secret (`fly secrets set CLAUDE_CODE_OAUTH_TOKEN=…`), then run `DAYBOOK_AI=claude deploy/fly.sh <name>`. The image gets Claude Code and the machine 512 MB of memory instead of 256 MB (and 1 GB of swap), which raises what Fly charges a little; `DAYBOOK_MEMORY=256` in front tries it on the smallest machine first. An API key works too and is billed to the API account. With Docker of your own it is `--build-arg AI=claude`. See docs/self-hosting.md.
- The status page has "Try it" beside the AI that writes the reports: it is asked for one word, so you know on the spot whether it is installed and signed in, and what it said if not.
- The form that edits a brief sets "Work or life" and "Keep for the long run" too, without going back to the brief's page. Once you have kinds, it offers the kind in place of the second.
- Fixed: on a Mac whose hub is open to the internet (`listen public`), the menu bar app's requests were refused. It shows and records again.
- A brief can be written freely; it is no longer "a few sections, a checklist and files". A line of its own in the text, `![caption](file id)`, puts a picture, a video or a recording right there, and such lines in a row are shown side by side. One picture can be the cover, shown under the title and in lists (a picture the text already places is not repeated under the title). A section needs no heading, so a whole piece can carry its own `##` headings instead. A brief with many headings lists them, to jump by: beside the text on a wide window, with the parts of each chapter and a mark on the one being read; in a row under the title on a narrow one, which scrolls sideways on a phone. A file placed in the text is not listed again under Files. A share link shows the same layout.
- When editing a brief, each picture and video has "Place in text" (at the cursor) and "Use as cover".
- Markdown reads a little more: `> quotes`, `---` rules, `*emphasis*` and `~~struck~~`, in reports, the journal and briefs alike.
- Having an AI write a travelogue from your photos: put the photos into a brief, then ask it to write the brief up. The new MCP tool `get_brief_photo` lets it actually look at each picture before deciding where it goes and what to say under it.
- A brief reads with a shape: its title and each chapter carry the theme's colour, a chapter with a short rule under it; the parts under a chapter are dark and bold; a table's head is in the colour and its rows have more room; a quote is a tinted note. The colours follow the theme.
- In the image with an AI, the version of Claude Code is the one Daybook was tried against, not the newest on the day you deploy, so that a change in its defaults cannot stop a hub from writing just because it was deployed again. `deploy/fly.sh` asks the AI for one word after every deploy and prints the answer; when signing in fails, the check says whether the token ran out or the version is the cause. `DAYBOOK_CLAUDE_VERSION=latest` in front of the deploy line takes the newest.
- A photo or a video of the journal cannot be put into a brief: a brief can be handed to an AI or shared, and the journal is neither.
- The Sources page is laid out by machine now: what this machine gathers, what each device gathers, and how this machine runs. A hub on a server, with nothing of its own to gather, takes one line there. Each device lists what it last sent, which sources are switched off, and how much it sends.
- Changing a device's collection settings from the hub: under that device on the Sources page you can switch a source off or back on, change how much it sends, or exclude one more path. That is a request: it takes effect when the person at that machine allows it (a dialog on a Mac, `daybook job allow` elsewhere), and the requests still waiting are listed below it and can be cancelled. `daybook config set` on that machine does the same.
- A device tells its hub the switches and the counts of its collection settings only (which sources are off, how much it sends, how many folders it searches, how many paths it leaves out). The names of folders and paths do not leave the machine. A device on an older version reports them once it is updated.
- Settings says at the top which machine this is and whether it is a hub or a collector. The list of settings is grouped by what each is about: what this machine gathers, what it sends to the hub, how reports are written, the page and who reaches it, this machine; only those that do something on this machine are listed. A collector's Settings no longer shows Agent access and the report requirements, which are the hub's.
- A hub on Fly can be given a larger disk: `DAYBOOK_DISK_GB=10 deploy/fly.sh <name>`, at the first deploy or any later one. The data stays where it is, and Daybook's own limit on files (`attachments_max_mb`) is raised to the same size. From 1 to 500 GB; a volume only grows and cannot be made smaller again; Fly charges for the size, used or not. The script prints what it comes to a month.
- A hub on Fly can have a name of your own: `DAYBOOK_DOMAIN=daybook.example.com deploy/fly.sh <name>`. The script asks Fly for the name's certificate, has the hub hand out its links there, and prints the records to make at your DNS provider. Do it before making a passkey: a passkey belongs to the name it was made at. Later deploys need not repeat it; the hub keeps the address it has.
- Fixed: on a machine that had already joined a hub, running `daybook join` again (to move to a new address, say) could leave the background sender not running, with launchd saying `Bootstrap failed: 5: Input/output error`; the machine then sent nothing more. It now waits for the old one to stop before starting the new one, and asks again if refused. Restarting the page's server on install and update works the same way. `daybook doctor` and the menu bar now notice a sender that is set up but not running, and say how to bring it back.
- Fixed: after an update, Daybook could show as a blank white icon with a blue grid in Spotlight and other lists of apps. An update replaces the app where it is, and macOS went on showing what it remembered of the old one. The app is now registered again after an update, so the icon stays.
- Fixed: on a machine that had joined a hub, the page's server stayed on the old version after an update, until the next login. It is now started again together with the sender.
- In English, a date with its year is written month first: `12/20/2026, 02:05`, and a short one `Dec 20`. Chinese is unchanged (`2026/12/20 02:05`). A day is still named `2026-12-20`.
- A day's report is brought up to date once the day is over: about twenty minutes after midnight, Daybook writes into yesterday's report what turned up after it was last written, so the evening's work after the 18:30 report is no longer left out. With the computer off or asleep at that hour it is done when the computer is next on; where another computer writes the reports, when that one is next online. A report you did not edit is rewritten, one you did gets the additions at its end, and no model is called when nothing is new.
- A report's page says whether it is current: "N new since" after the time it was written means that much has been gathered and is not in the report yet. "Update" is highlighted then, and writes it in at once.
- A laptop that was closed sends to its hub within a minute of being opened, instead of at its next quarter of an hour.
- A journal entry reads more easily: paragraphs stand well apart, and a photo and the caption under it are centred.
- A photo in a journal entry, a brief or a note opens over the page you are on instead of in a new tab: click again or press Esc to close it, and use the arrow keys or swipe to see the other photos of the same piece.
- The assistant in the corner of the page is gone, with its settings (`chat_cmd`, `chat_model` and the rest) and the `daybook propose` commands. To have an AI bring reports up to date, write the journal or file briefs, use your own: connect it over MCP (Settings → Agents), or let it run the `daybook` command line; both can do the same things. What the assistant changed earlier is kept, and a document's history still names it. "Report a bug or suggest a feature" in Settings now opens the project's issue form on GitHub, filled in.
- On a hub, Briefs and Boards are always in the sidebar, instead of appearing with the first brief or the first board.
- The sidebar has no separate Journal entry any more; the list of days is filtered instead: all days, the days with a journal, or the days with a report. A day with a journal and no work is listed like any other. Once entries carry topics, the list can be held to one topic too.
- Writing an entry yourself has a proper editor: a title, a row of tools (heading, bold, highlight, strikethrough, numbered and bulleted lists, quote, divider, photo or video, link), and the text laid out as it will read, with each photo where you put it and a caption under it. Photos can be pasted or dropped in. `## `, `- `, `1. ` and `> ` at the start of a line turn into what they stand for. If the page is closed or reloaded halfway, it picks up where you were. "Markdown" at the end of the tool row edits the source instead.
- Topics: a journal entry can carry a few ("# Add a topic" under the text), and a brief's tags are the same topics. Any `#topic` opens that topic's page, which lists the entries and the briefs that carry it; Topics in the sidebar lists every topic with how many entries and briefs carry it, and the home page shows them too. An AI can set them when it writes (`tags` of `write_journal`, or `set_journal_tags`); on the command line: `daybook journal write --tag …`, `daybook journal tag …`, `daybook brief tag <id> …` (for a brief that is already filed), `daybook tag list`, `daybook tag show <topic>`. An AI that tags a brief is told to look at the topics you already have before making a new one. A token or a guest without the journal sees none of the journal's topics.
- The sidebar is in two groups: By day (Days, Reviews) and By subject (Briefs, Topics, Projects). Briefs and Topics put their list underneath, so one opens with a click the way a day or a project does; an invited read-only browser sees the briefs it may read there too.
- Days, briefs and projects point at each other. A brief can say which days it is about ("The days it is about" in its form, or `date_range` from an AI): those days name the brief under their date, and the brief lists the ones among them that have a journal or a report, one click away. A brief can also belong to a project ("Its project", or `project`): its page links to the project, and the project's page lists its briefs first.
- An AI and the command line can find briefs by project: `project` of `list_briefs`, `daybook brief list --project <name>`. An AI that reads a day's journal (`get_journal_day`) is also told which briefs cover that day, when it may read briefs.
- The reading column is wider: the text goes from about 720 to about 900 pixels across, and a long brief with its contents, and a day with journal and report side by side, take more of a large window as well. A window without the room looks as it did.
- The sidebar can be put away: the button at its top right hides it, a small one left in the corner of the page brings it back, and the browser remembers; so does the key `[` while nothing is being typed. With it away, a long brief with its contents and a day with journal and report side by side fit a narrower window. On a tablet or a phone, where the sidebar is a drawer, the button closes it; on an iPad a swipe from the very left edge of the screen is the system's own gesture for going back, which a page cannot turn off, so swipe from further in or use ☰ at the top left.
- Every page has a bar above it, so the content no longer starts at the window's very edge. At rest it says where the page belongs ("Daybook / Briefs"), and a click goes there; once the heading has scrolled away it holds the page's title (a click goes back up) and, on a brief, Edit and Share. With the sidebar put away, the button that brings it back is on this bar too. On a phone or a tablet it takes the place of the bar that only said "Daybook".
- Fixed: a page opened from far down another one started just as far down. A page now opens at its top, and going back returns to where you left.
- A report shows the time spent beside each project's heading again. On a hub the headings do not name the machine, so none matched, and every time was in one line at the top with the same machine's name on each.
- A brief's status, days and author are on a line under its title instead of trailing it; so are the details on a shared brief, a project and a review. A shared journal entry or report starts with its title too, with the date under it.
- Fixed: on a shared brief, a link in the text to one of its own files asked the visitor to sign in. It opens now. Once a share link is taken back, a visitor's browser no longer shows a file from its own copy either.
- The "Use as an example of my voice" button on each entry is gone. Examples are pasted under Settings → Journal; entries marked before are listed there and can be taken off.
- `==highlight==` is understood in text.
- Fixed: a connected AI took it that only today's and yesterday's journal could be written (the same for reports and notes). Any day can: the tools described a date as "YYYY-MM-DD, today or yesterday", which read as a limit. They now say that any day will do and that today and yesterday are two words that are understood.
- Fixed: the model sometimes wrote a project's heading with an explanation, as in "Personal site (my-site)". That heading then did not link to the project's page, showed no time beside it, and the project's page missed the day. A heading with words in brackets beside the name is now read as that project, and the model is told to write the name alone.
- Fixed: some reports showed a heading `<!-- open-items -->` above the open items. It is the hidden mark Daybook finds that section by, and the model sometimes wrote it as a heading. It is now put right before a report is saved, and reports saved with it no longer show it.
- Anything in backticks in a brief (an order number, an address, a phone number, a Wi-Fi password) is copied with one click or tap, on a shared page too: no more selecting text with a thumb.
- A brief can hold a QR code: the text inside a ```qr block is drawn as one, and a click shows it large; in a section that is held up, it is on the full-screen page for the other person to scan. A new share link comes with its QR code, so the person beside you scans it and has the page. The code is drawn on the page itself and its text is sent nowhere. Barcodes are not drawn: a shop's barcode has to be the one it issued, so attach its picture.
- A brief can hold a ledger: in a ```ledger block, each line is "label | amount | note" and the page adds them up. Begin a line with `[x]` for settled, `[ ]` for still open and `[-]` for shown but not counted, and the total, what is settled and what is open are given under the table. An AI that reads the brief gets the sums worked out and does not add.
- A brief can say it is waiting: when it is held up by someone else, write down whom, and every list shows it as a coloured mark: whom, and which day of waiting it is. After the days you set (7 unless you say) without a word the mark turns to the warning colour and the brief comes first on the home page, to ask again. "I asked again" starts the count anew and "Got an answer" ends it. On the command line `daybook brief wait`; for an AI, `waiting` of `update_brief`. The reminder is on the home page only; nothing is pushed to a phone.
- A brief with more than one file has "Download all", one zip of them; a shared page has it too. On the command line: `daybook brief zip <id>`.
- Briefs can be sorted into kinds. The kinds are yours to make (Records, Plans, Trips, Errands, say): "Kinds" on the briefs page adds, renames, reorders and removes them. A brief is of one kind or of none. The briefs page and the sidebar are grouped by kind; what is not sorted yet comes first under "Unsorted", each with a picker beside it, and a brief's own page has the picker too. Each kind does one of two things with its briefs: "finished ones step aside" (they fold under the kind's "Finished" line), or "kept" (records, plans, travelogues, which are never done: off the home page, and the finished ones stay listed, marked "Done", with a tick in the sidebar). Renaming a kind renames it on its briefs; removing one removes no brief, they are unsorted again. An AI can put a brief into a kind you have and cannot add one. On the command line: `daybook kind list|add|rename|keep|move|rm` and `daybook brief kind <id> <kind>`. With no kinds the page is as it was.
- "Briefs" on the home page now lists only what wants something from you: what is in progress, and the long-lived ones that wait on someone or hold an amount still open. The order is: time to ask again, deadline passed, due within three days, amounts open, then the rest; a line above adds it up ("1 to ask after · 1 due within 3 days · 2 amounts open"). Lists also show a brief's open amounts.
- "Show on home" now matters only for a long-lived brief and is off by default: chosen, the brief stays on the home page. Every new brief used to carry the mark, which made it mean nothing; marks from before are not counted, so choose it again for the long-lived briefs you want there. A brief in progress is on the home page anyway and can no longer be taken off it by itself.
- In lists of briefs, a brief's tags are now shown on its row.
- An AI that connects to Daybook now reads about three fifths less about its tools in every conversation. An AI you gave every permission used to be sent the descriptions of all 71 tools at the start of each conversation, about 20,000 tokens, whether or not it went on to use them. Now an AI that may use more than 30 tools is listed the everyday ones (briefs, the journal, topics, search, reading a day), about 8,000 tokens; the others (shared state, numbers, boards, projects and reviews, the hub's settings) it reads with `more_tools` when it needs them and runs with `use_tool`. Nothing it could do is gone and no permission has changed; an AI with few permissions sees what it saw before. To have every tool listed as before: `daybook config set mcp_tools all`; for one AI alone, connect it to `…/mcp?tools=all`. A client that asks you before each tool now asks about `use_tool` for the ones that are not listed.
- A brief can hold a timeline: milestones, the stages of a plan, how something went, drawn as dots along a rail. A step that is done has a tick, the one under way stands out and says so, one still to come is grey; its time is beside it and a note under it. The colours follow your theme in light and dark, and it looks the same on a phone, on a shared page and held up full screen. Ask your AI to write a plan or a progress "as a timeline"; by hand it is a block ```timeline, one line per step as "what | when | note", with `[x]` in front of a step that is done and `[>]` in front of the one under way. On the brief's own page a click on a step's dot moves it along: still to come, under way, done, and back to the start; no editing of the text, and no checklist beside it to keep in step. An AI changes one step without resending the text, and the command is `daybook brief step <id> <step> done`. A shared page and the page held up show it and change nothing.
- Briefs can link to each other: write `[[brief_…]]` in the text (shown with that brief's current title, also after it is renamed) or `[[brief_…|your words]]`; the plain links you wrote before count too. The brief that is mentioned lists the others at its foot, under “Linked from”, and archiving one that is still linked to says so. Somebody held to work or to life is never told of a brief of the other side, and a share link shows none of this.
- The bar above a day, a brief, a project, a review or a topic has a small arrow: it opens a list to search and go straight to another one, without the list page in between. For briefs it shows the ones in progress and the kept ones, and a search takes in finished and archived ones as well. Up, Down and Enter work.
- On the page of briefs a kind is moved by dragging its heading (on a phone, hold it a moment first). The order is saved when you let go and the sidebar follows; there is no need to open Kinds for it.
- On a computer the sidebar is set in smaller type with tighter rows, so more of it fits; on a phone it stays as it was.
- A brief has more room: a short one no longer lists its contents beside it and keeps the whole page for its text, and a long one is wider. Tables take the full width and wrap, and scroll sideways only when the columns would get too narrow. The list for switching briefs in the bar is grouped by kind, with the one being read highlighted.
- A theme can bring a moving background: `daybook theme add <name> --file <css> --scene <html>`, drawn with HTML, SVG and CSS animations behind the page, on shared pages too. It is shut in a frame of its own: no script, no network, no way to what is on the page.
- A brief in a list whose checklist is not finished says how many items are left in a mark that stands out, where it used to be a grey “0/3”.
- The topics under a brief in a list can be clicked: each opens its page.
- Fixed: ticking an item of a brief left its count in the sidebar (“2/4”, say) as it was until the page was opened again, and of several ticked quickly one could be shown as not ticked.
- The number of files a brief shows counts only the ones on their own, no longer the pictures in its text or its cover. A brief whose files are all in its text has no Files section any more, only a button under the text to download them.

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
