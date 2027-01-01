# Work Studio

Work Studio 是基于 Wails 3 的本地桌面构建工作台。当前版本提供从项目导入到流水线执行、日志查询和本地制品归档的流程。

## 项目文档

项目文档统一归档在 [`docs/`](docs/) 目录。完整清单见[文档索引](docs/README.md)。

| 目录 | 常用文档 |
| --- | --- |
| [`docs/agent/`](docs/agent/) | [部署与使用](docs/agent/usage.md) · [接口与通信协议](docs/agent/api.md) · [通信架构图](docs/agent/通信架构.png) |
| [`docs/database/`](docs/database/) | [数据库工作台](docs/database/workbench.md) · [驱动与离线安装](docs/database/drivers.md) · [实测记录](docs/database/verification.md) |
| [`docs/product/`](docs/product/) | [Work Studio 产品需求 v1.0（Word）](docs/product/WorkStudio_PRD_v1.0.docx) |

## 开发与构建

安装 Go 1.26、Node.js 22.12+ 和 Wails CLI v3.1.0。Windows 需要 WebView2，Linux 需要 GTK 和 WebKitGTK。各系统依赖可通过 `wails3 doctor` 检查。

```sh
go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
wails3 task dev
wails3 build VERSION=0.1.0
```

Windows 构建产物位于 `bin/workstudio.exe`。在各自的系统上构建运行，可验证 macOS 原生窗口按钮和 Windows/Linux 自绘窗口按钮。

在仓库根目录运行 `go test ./...` 和 `npm --prefix frontend test`，分别执行 Go 和前端回归测试。前端测试使用 Node.js 自带的测试运行器。

### 从改名前的版本迁移

1. 首次启动 Work Studio 前，先退出旧版桌面端，备份整个数据目录。新版默认使用系统用户配置目录下的 `WorkStudio`，Windows 上为 `%APPDATA%\WorkStudio`。可用 `WORK_STUDIO_HOME` 指定其他位置。
2. 将备份复制到空的新目录，把 `data` 中的主数据库改名为 `work-studio.db`。如有同名的 `-wal` 和 `-shm` 文件，也要一并改名并保留后缀。启动后检查项目、工具链和制品的绝对路径。旧版环境备份 ZIP 需先用原版恢复，再迁移数据目录。
3. 控制端和 Agent 使用新的协议标识 `workstudio.agent.v1`，需同步升级。保留原有 `agent.json`、证书和数据目录，更新服务配置中的程序路径、`WORK_STUDIO_AGENT_HOME` 和 `WORK_STUDIO_AGENT_PASSWORD`。详见 [Agent 部署与使用](docs/agent/usage.md)。

在已有源码目录中开发时，也请将原开发数据迁到 `.workstudio-dev`，按上述规则改名数据库，并在重新构建前移走 `internal/desktop/agentbin/` 下的旧版构建产物，保留 `README.md`。

### Agent 与控制端

Agent 的默认端口 18765 和自定义端口均要求 HTTPS/WSS、TLS 1.3 双向证书认证以及节点 ID 和口令。SSH 一键部署和一键更新会自动登记本机客户端证书。多个控制端共用旧节点时，由一台更新程序并重启，其他待登记控制端可[在线登记证书](docs/agent/usage.md#旧节点迁移到双向-tls)，无需再次上传程序或重启。

Work Studio 自签名服务端和客户端证书默认在到期前 30 天内[自动续期](docs/agent/usage.md#证书自动续期)。各控制端自动同步自身绑定，续期无需重启 Agent。

- 控制端入口是根目录的 `main.go`。`internal/desktop` 负责桌面服务，`internal/studio` 负责数据、调度和 Agent 控制连接，`frontend` 是桌面界面。
- Agent 入口是 `cmd/workstudio-agent`。`internal/agentruntime` 负责节点监听、执行和恢复。Agent 使用 Go 独立构建，无需 Wails 和前端产物。
- 两端共用 `pkg/agentprotocol` 的消息定义、`internal/agentwire` 的通信和传输实现，以及 `internal/process`、`internal/workflow`、`internal/toolpreset` 的通用逻辑。

使用 `task build:agent` 构建本机版本。指定目标的例子如下。

```sh
task build:agent GOOS=linux ARCH=arm64 VERSION=0.1.0
```

Wails 构建桌面端时会自动编译并压缩内置的 Linux amd64 和 arm64 Agent，供 SSH 一键部署和更新使用。构建时会逐字节校验解压结果，部署时只解压目标架构的程序。直接从 GoLand 或用 `go build` 构建桌面端时，先在仓库根目录执行 `wails3 task common:bundle:linux-agents`。修改 Agent 代码后请重新执行该命令。

`wails3 dev` 和 `wails3 task dev` 都会使用仓库下的 `.workstudio-dev` 保存开发数据库和日志。开发版有独立的单实例标识，可以和发布版同时运行。直接从 GoLand 启动时，可以在运行配置里把 `WORK_STUDIO_HOME` 设为同一个绝对路径，并设定 `WORK_STUDIO_DEV=1`。

### 发布与更新

GitHub Actions 分开构建控制端与 Agent。控制端提供 Windows amd64、Linux amd64 和 macOS Universal。Agent 提供 Windows、Linux 和 macOS 各自的 amd64 与 arm64 版本，文件以 `workstudio-agent-` 开头。Windows Agent 是 `.exe`，Linux 和 macOS Agent 是 `.tar.gz`。

推送 `vX.Y.Z` 标签后，工作流先创建一个 GitHub 预发布版本。三个控制端包和六个 Agent 包各自构建成功后立即上传，可在预发布页单独下载。九个包全部上传并通过 SHA-256 校验后，工作流会附上 `SHA256SUMS` 并将该版本转为正式版。如果该版本号最高，还会将它设为 Latest，供客户端检查更新。旧版本补跑不会覆盖更高的正式版本。若部分构建失败，已上传的包仍可下载，重新运行失败的任务即可补齐。手动运行工作流时可以填写版本号，产物仅供从 Actions 下载。

发布版默认只检查[最新正式版](https://github.com/lbk-ones/work-studio/releases/latest)，直接从重定向读取版本号，无需 GitHub API 或令牌。正式版始终使用同一标签下的 `SHA256SUMS` 校验更新包。

在「设置 → 应用版本」勾选「包含预发布版」，再点击「检查更新」，即可查找当前平台已上传的新版。应用会记住选择，下次启动自动检查时也会包含预发布版。预发布版还没有 `SHA256SUMS` 时，客户端使用 GitHub 为该文件提供的 SHA-256。更新包按检查时的版本号下载，校验值缺失、无效、重复或与下载内容不符时会停止更新。

点击「下载并重启」后，客户端会下载更新包并在校验通过后自动重启安装。点击「取消」可以继续使用当前版本，之后可在设置中查看更新。若仍有构建或工具安装在运行，可在任务完成后重试安装。开发模式关闭更新功能。

「下载 Agent 程序」默认下载最新正式版。该窗口的「包含预发布版」仅对本次选择生效。勾选后，「最新版」会显示所选系统和架构已有安装包的最高版本及发布类型。也可选择近期版本或输入历史版本号。SSH 一键部署和更新仍使用随桌面端打包的 Linux Agent。

预发布检查和 Agent 版本列表使用 GitHub 的公开发布信息。若 API 限流，客户端会通过发布订阅和文件列表检查最新正式版及版本号更高的近期包。列表读取失败时，仍可直接下载最新正式版 Agent 或手动输入已发布的版本号。

安装目录需要当前用户可写。新版沿用现有工作区数据。macOS 发布包使用 ad-hoc 签名。

Windows 发布版可在「设置 → 开机自启」为当前用户启用登录自启。自启后可以双击系统托盘图标打开主窗口。移动便携版程序后，关闭并重新打开此设置即可更新自启路径。

Windows 版由独立的 PowerShell 脚本等待应用退出，再替换当前正在运行的 `.exe` 并从原路径启动，已有快捷方式可以继续使用。若替换失败或 Windows 无法创建新版进程，脚本会尝试恢复并重新打开旧版。新版进程一旦启动，数据库可能已迁移，脚本会保留已安装的新版，并在启动失败时显示错误。其他目录里的旧版副本应手动更新。

## 构建项目

1. 从工作台添加一个本地目录或 Git HTTPS/SSH 仓库。HTTPS 克隆可选「凭证管理」中的 Git 凭证，SSH 克隆使用本机认证和 `known_hosts`。
2. 在项目中选择「构建」，确认工具路径、参数和步骤。Go 模板默认构建当前目录的入口，可以通过 `entry=./cmd/app` 指定入口。
3. 到执行中心查看状态与日志。包含归档步骤的构建可以在制品管理中查看文件并复制 SHA-256。

项目、流水线版本、执行快照和制品索引通过 GoFrame ORM 写入 SQLite。升级时沿用原有数据文件。设置页显示当前路径，也可以用 `WORK_STUDIO_HOME` 指定独立数据目录。制品管理支持单项或全部删除归档文件，项目源码和历史执行记录会保留。

项目构建和独立流水线也可以选择远程 Agent。参阅 [远程 Agent 部署与使用](docs/agent/usage.md) 和 [改造进度](docs/agent/progress.md)。

### 查找执行和制品

- 在「执行中心」输入项目名、流水线、执行节点或环境标签，可跨页搜索并叠加状态筛选。输入 `#17` 可精确查找第 17 次执行。编号按项目分配，同一编号可能出现在多个项目。
- 在「制品管理」也可以按上述名称或编号查找，还支持文件名、相对路径、SHA-256 片段和 Git 提交哈希。匹配文件时只汇总命中的文件和大小。展开执行记录后，点击相对路径即可复制，右侧按钮可复制绝对路径和 SHA-256。仅在未筛选的全部制品视图中显示「删除全部」。
- 勾选「按项目分组」后，侧栏的「全部」可跨项目查找。「其他执行」和「其他制品」包含独立流水线及已移除项目的记录。侧栏数字为各组总数，工具栏显示筛选结果。按 Esc 可清空当前搜索框。
- 在执行详情中搜索日志可查看匹配行数。「跳到末尾」可快速查看最新输出。长日志只在当前显示的部分中搜索，导出 TXT 可查看完整内容。

### 窗口与导航

主应用所有页面都能按 **F11** 或点击右上角的全屏按钮，隐藏侧栏和底部状态栏。切换页面时保留全屏状态。拖动顶部空白处可移动窗口，双击可切换窗口最大化与还原，右上角也可置顶、最小化或关闭窗口。数据库页面把这些控件放在连接标签栏里。

再次按 **F11**、按 **Esc** 或点击右上角的退出全屏按钮即可恢复布局。弹窗、搜索和补全菜单优先响应 Esc。在交互式终端内，Esc 仍发给远端，请用 F11 退出全屏。终端自身的放大快捷键 Ctrl + Shift + Enter 仍可独立使用。

侧栏默认折叠，图标下方每行显示两个字，悬停可查看全称。鼠标移入侧栏时，右边框中间会显示箭头，点击可展开或折叠侧栏。也可用 Tab 聚焦箭头并按回车切换。无论侧栏宽窄，都可点击「CI/CD」「数据库」和「远程运维」的分组标题单独收起或展开。点击「凭证管理」直接打开凭证列表。应用会记住侧栏和分组的折叠状态。

### 远程运维

- **远程 Agent** 用于登记节点、测试连接、管理工具链及查看运行记录。点击「新建并接入节点」并选择已有 SSH 凭证，即可[一键部署 Linux Agent](docs/agent/usage.md#通过-ssh-一键部署-linux-agent)，配置开机自启并测试连接。勾选「覆盖已有服务」并确认后会移除旧 systemd 服务，清空原 Agent 安装目录并以新身份部署。也可手动部署或单独[为节点生成证书](docs/agent/usage.md#为节点生成证书)。
  节点列表显示 Agent 上报的版本和桌面端内置版本。勾选多台节点后点击「批量更新」，或在节点详情中点击「一键更新 Agent」，可[原地更新程序或仅登记证书](docs/agent/usage.md#更新已有-linux-agent)，保留其他配置并测试连接。
  修改远端 `agent.json` 后，可在一键部署的 Linux 节点详情中点击[「重启 Agent」](docs/agent/usage.md#修改配置与重启-agent)，按原启动方式重新加载配置并测试连接。仅修改桌面端节点设置时无需重启。
- **[主机监控](docs/agent/usage.md#主机监控)** 默认展示全部主机，可按状态、名称和资源占用筛选或排序。点击一台主机查看趋势、设备明细与故障排查，点击曲线回看历史快照。刷新会立即请求在线 Agent 采样。
- **后台监控** 桌面程序运行期间，已启用的 Agent 每 15 秒上报节点与主机指标，已保存的 [Redis 连接](docs/database/workbench.md#redis-连接和监控)默认每 5 秒采集一次。无需打开监控页，隐藏到托盘也会继续采集。两类指标共用本地 SQLite 历史库，保留最近 48 小时，重启后可继续查看。
- **[数据库工作台](docs/database/workbench.md)** 从「数据库 → 本地数据库」直接连接本机可访问的数据库，或从「数据库 → Agent 数据库」经已认证的 Agent 中转。两种方式均支持按连接保存和离线查看 SQL 脚本、对象与 DDL 浏览、结构设计、方言模板、SQL 补全、事务、[数据网格编辑、写入保护](docs/database/phase-1.md)和 CSV / JSON / Excel 导入导出。DuckDB、Trino 等 JDBC 连接需在本机或 Agent 上准备 JDK 17+，Hive JDBC 4.2.1 需要 JDK 21+。MongoDB、Redis、Valkey、Elasticsearch、OpenSearch 和 InfluxDB 使用内置客户端，无需 JDK。使用 Agent 时需开启 `database.enabled`。详见[驱动清单](docs/database/drivers.md)和[实测范围](docs/database/verification.md)。
- **[数据库面板扩展](DATABASE_ROADMAP.md)** 工具中提供[结构对比](docs/database/schema-compare.md)、[数据比对](docs/database/data-compare.md)、[备份恢复](docs/database/backup.md)、[迁移](docs/database/migration.md)和[文件查询](docs/database/file-query.md)。可点击 SQL 编辑器工具栏的「AI」打开 [SQLAI助手](docs/database/assistant.md)，从表结构追踪[字段血缘](docs/database/lineage.md)。另有 Qdrant、Milvus 的[向量检索](docs/database/vector.md)，Neo4j 的[图查询](docs/database/graph.md)以及[瀚高、崖山](docs/database/phase-5.md)厂商 JDBC 连接。
- **[中间件和数据库发布](docs/database/phase-4.md)** 从「数据库 → 中间件」只读查看 Kafka、Nacos、RabbitMQ 和 RocketMQ。将 MySQL 或 PostgreSQL 连接关联到项目环境，可在发布前对比结构和数据、记录监控快照，并为[流水线校验](docs/database/pipeline.md)限定环境及授权版本。
- **Agent Shell** 一键部署时默认开启，可取消勾选。手动部署模板默认关闭。设置 `shell.enabled=true` 后，通过现有 WSS 连接使用原生终端、远程文件管理和上传下载，无需 SSH。设置 `shell.allowlistEnabled=true` 后只允许运行预设别名，空名单拒绝全部命令。**升级前请核对权限**。升级两端后，在原生模式下，已授权控制端可按 Agent 账户权限访问初始目录外的文件。详见 [Agent Shell 配置](docs/agent/usage.md#agent-shell)。
- **SSH 终端** 读取「凭证管理」中的 SSH / SFTP 凭证，支持密码或私钥登录。优先校验凭证中的主机指纹，未指定时读取本机 `known_hosts`。首次连接未知主机时，先通过独立可信渠道核对指纹。确认仅对当前连接有效，已知指纹不匹配时拒绝连接。

在「凭证管理」中新增或编辑 SSH / SFTP 凭证时，填写主机或 `主机:端口`（默认 22），点击「获取主机指纹」。获取时不发送登录凭据。通过服务器控制台或管理员核对显示的密钥类型和 SHA256 指纹，确认一致后点击「确认并填入」，再保存凭证。不同主机密钥的指纹不同，切勿仅凭网络返回的结果替换已信任的指纹。

「常用命令」提供连接、核对指纹、生成密钥和传输文件的示例。连接命令会随主机、端口、用户名和认证方式更新，不含凭证密文。

在 Agent Shell 和 SSH 终端中，点击终端右上角的放大图标，或在终端内按 `Ctrl+Shift+Enter`，可在应用窗口内放大或还原终端。放大时保留标题栏和少量边距，切换时保留当前会话。白名单模式下可点击右上角的「白名单命令」选择命令。

在普通模式下，Agent Shell 顶部会话栏可切换已打开的 Agent 会话。切换页面再返回时会恢复原来的标签和终端输出。点击「批量发送」可选择已连接的原生终端并预览多行命令，确认后逐行发送回车，执行结果在各终端查看。

放大后，顶部会话栏列出已打开的 SSH、远程文件和 Agent Shell 会话。点击标签即可切换，也可按 `Ctrl+Shift+PageUp` 或 `Ctrl+Shift+PageDown` 切换到上一个或下一个会话。点击「新建终端」选择凭证或节点，旁边的下拉菜单可切换终端类型。还原按钮位于会话栏最右侧。

SSH 终端支持多标签、断线重连、窗口自适应和字号调整。使用 Ctrl+Shift+F 查找，Ctrl+Shift+C / V 复制和粘贴。多行粘贴前会显示预览。返回列表或切换菜单后，点击会话标签可以继续操作，最多同时连接 16 个会话。

点击终端上方的「文件」可同时管理远程文件。Agent Shell 复用 WSS，独立 SSH 终端使用 SFTP。支持输入目录、显示隐藏文件、筛选排序、复制路径、新建目录、重命名和删除文件或空目录。上传下载通过系统文件对话框选择本机路径，每个会话同时传输一个文件，支持查看进度和取消，不覆盖已有文件。

终端与远程文件并排时，拖动中间的分隔线调整宽度，双击恢复默认比例。也可用 Tab 聚焦分隔线，按左右方向键调整，按住 Shift 可加大步长，按 Enter 还原。每个会话单独保留分屏比例。

应用自身的日志保存在数据目录下的 `logs/app.log`，包括数据库打开失败、更新器初始化失败和桌面框架日志。可以从「设置 → 本地数据 → 打开目录」找到它。

项目管理和流水线默认按环境标签分组。项目标签来自默认流水线。关闭项目的标签分组后，列表按项目的「分组」字段展示。项目管理保存的顺序也供执行中心和制品管理使用。复制项目会复用源码目录和构建配置，保存前需要重选默认流水线，执行工作流可按需重新关联。

「设置 → 环境配置备份」可导出密码加密的 ZIP，并用同一密码在另一台机器导入。备份包含应用设置、流水线及历史版本、标签、全局变量、凭证和自定义工具定义。凭证在导入机器上以本机密钥重新加密。本机工具路径需要在目标机器配置。导入按配置标识合并，遇到内容不同的同编号流水线版本会回滚本次导入。

## 工具链版本

在「远程 Agent → 节点详情 → 安装工具链 → 常用版本」可分发 Git。系统未安装 Git 时，新版 Agent 可用托管 Git 拉取源码和构建。详见[分发工具与开始构建](docs/agent/usage.md#分发工具与开始构建)。

在「工具链 → 管理版本」中，可以为 Go、Node.js、Python、JDK、Groovy、Maven、Gradle、Task、Wails 3 和 Wails v2 批量安装当前平台的常用版本，也可以登记本机已有的工具版本。每个自动安装的版本都有独立目录。首次配置时会选用一个可用版本作为默认值，之后可以随时切换或恢复自动检测。

「一键检测所有版本」会检查当前使用的工具以及已登记且路径可用的版本。检测结果显示在工具列表和版本管理中。PowerShell 自动检测优先使用 `pwsh`，也支持配置 Windows PowerShell。

Flutter 可在 Windows x64、Linux x64 和 macOS 的「管理版本」中安装常用稳定版。安装需要 Git，会校验官方发布提交并由 Flutter 初始化该版本的 Dart SDK。Android、iOS 等目标平台的构建环境仍需按需配置。

编辑流水线的「本地命令」步骤时，可从「工具链」选择 Task、Wails 等工具，在「工具版本」中为该步骤锁定已安装或登记的版本。也可以选择「自定义命令」并填写命令名称、绝对路径或变量。步骤锁定的版本优先于项目工具配置；选择「跟随项目或全局默认」时，将沿用项目设置或自动解析。构建预览会显示实际解析到的工具版本和可执行文件路径。

在「项目配置 → 项目工具版本」中可为不同项目锁定版本。启动流水线时，Work Studio 会把所选版本的目录加入本次构建进程和子进程的 `PATH`。安装 Wails 需要可用的 Go 工具链。

「工具链 → 新增工具」可以登记本机的绝对可执行路径和版本检测参数。新增工具可用于流水线步骤和版本锁定。

## 脚本步骤

在流水线的「组件」下拉框中可输入名称筛选 JavaScript、Python、Shell、Groovy 脚本或 Taskfile。可直接填写脚本内容，也可填写相对于项目工作目录的文件路径。步骤可以锁定工具链版本。Windows 会尝试检测 Git Bash，也可在工具链中指定 Bash 路径。Groovy 通过 `groovy xxx.groovy` 运行，需要兼容的 JDK。

预览时会展开内联正文中的 `${params.name}`、`${vars.name}`、`${global.uuid}` 等引用。引用值按原文插入，写在字符串或 YAML 值里时按对应语言规则处理引号和转义。选择项目文件时，可以在文件路径和参数中引用变量。每行填写一个参数。脚本输出写入构建日志。

Taskfile 组件接收 Taskfile YAML，在项目工作目录运行。参数里可以填写任务名，留空时运行 `default`。

`${runtime.workspacePath}` 在项目构建和独立流水线中都表示本次运行的工作目录。步骤可指定相对于该目录的子目录，留空沿用上一步，选择「当前项目的工作目录」可返回根目录。流水线会在启动步骤前检查目录，目录可以由前一步创建。每个步骤可配置一个 Post 组件。主流程结束后，按主步骤顺序执行已经开始过的步骤的 Post，包括失败步骤，整次执行取消或超时后停止启动新步骤。

## Git 与 Act

「Git · VCS」步骤支持 Clone、Checkout、New Branch、Pull、Fetch、Tag、Push、Commit 和 Status。Clone 的目标留空时直接使用当前步骤工作目录，该目录须为空。也可以指定相对的克隆目录，并用后续步骤的工作目录进入仓库。HTTP/HTTPS 可选已登记的 Git 凭证，SSH 沿用本机 SSH 认证与主机校验。Pull 使用快进模式。Commit 留空暂存路径时提交已暂存的内容。

「工具链 → Act · GitHub Actions → 管理版本」可直接安装官方发行包。Act 组件支持 Host 本机、Docker Linux 容器和 SSH Remote。Remote 模式把项目传到目标机器的独立临时目录，目标机器需要 Act、SFTP 和工作流用到的工具。启用制品上传后，Act 收到的文件会进入本次执行的制品记录，Remote 会先将文件下载到本机。

组件优先读取项目根目录的 `Act.yml`。它可以是包含 `jobs` 的标准 GitHub Actions 工作流，也可以是运行配置，例如下方的 YAML。编辑器中的设置优先于文件中的同名项。未指定工作流时使用 `.github/workflows`。本机 Act 的缓存位于数据目录的 `cache/act`，远程缓存位于远程数据目录的 `cache/act`。

```yaml
workflow: .github/workflows/build.yml
event: workflow_dispatch
job: build
inputs:
  profile: test
matrix:
  os: ubuntu-latest
artifacts: true
```

Act 无法覆盖 GitHub Actions 的全部行为，OIDC、托管服务、专用 runner 镜像和部分制品流程可能需要单独定制。Docker 模式需要可用的 Linux Docker 引擎。默认镜像的预装工具有限，可按 runner 标签映射所需镜像。容器上传制品时必须能访问制品服务。darwin-universal 构建需使用 macOS 本机或 macOS SSH 主机。

## 制品归档

在同一个「制品归档」步骤里，每行填写一个相对于项目工作目录的文件、目录或 Glob，可引用流水线参数。以下示例同时收集构建目录、启动脚本和配置文件。

```text
dist
deploy.sh
config/*.{yaml,yml}
```

目录会递归归档。所有命中的文件合并到该步骤的 `files` 目录，保留原相对路径，同一路径只收录一次。没有命中的规则会写入执行日志，所有规则都没有找到可归档文件时步骤失败。

## 部署与凭证

- 「流水线 → 内置模板」可复制「文件部署」或「镜像部署」，也可在编辑器底栏把同一套步骤插入现有流水线。两套模板先用 Bash 将 `deploymentSourceDir` 的内容打包为 `${params.compressionFileName}.tar`。`compressionFileName` 默认是 `.workstudio/deploy/${global.uuid}`。
- 文件部署通过 SFTP 将部署包上传到 `remoteDir`，默认是 `/root/.workstudio/${runtime.artifactId}`。SSH 进入同一目录解包，成功后执行 `deployCommand`，默认运行 `bash ./deploy.sh`。
- 镜像部署需要填写 `image`，构建并推送镜像后将部署包上传到 `/root/build-stuido`，解包成功后默认运行 `docker compose up -d --pull always`。两套模板都保留包的相对路径，上传和 SSH 步骤需要选择目标主机的凭证。
- `deploymentSourceDir` 默认引用 `${runtime.artifactDir}`。普通运行使用本次执行的制品根目录，关联工作流使用来源构建的制品根目录。直接运行模板时可将 `deploymentSourceDir` 设为已有的输出目录，例如 `dist`。如果只需某个归档步骤的文件，可指向制品根目录下对应的文件目录，例如 `${runtime.artifactDir}/002/files/dist`。
- 上传支持 FTP、显式 FTPS 和 SFTP。SSH 支持密码或私钥，并通过所填的 SHA256 主机指纹或本机 `known_hosts` 验证服务器。邮件支持 TLS 或 STARTTLS 的 SMTP 服务器。Docker 组件需要本机 Docker CLI 能连接守护进程。
- 「凭证管理」可保存 SSH、Git HTTPS、Harbor / 镜像仓库、FTP、SMTP 和通用密文。Windows 使用当前用户的 DPAPI 保护密文，其他平台使用数据目录内的本地 AES 密钥。流水线和预览保存凭证引用，Git HTTPS 导入和支持凭证的组件会在执行时加载它。

### 预置部署脚本

「参数和变量 → 变量」提供以下 Linux/systemd 部署脚本。默认变量的名称以 `_` 结尾，脚本与高亮类型可编辑。旧版部署引用仍可解析。脚本在部署包解压后准备运行环境，将应用目录下的 `current` 符号链接切换到新发布目录，再重启指定服务。服务启动失败时会恢复原链接并尝试重启旧版本。

| 变量引用 | 默认入口 | 服务启动命令示例（工作目录为 `current`） |
| --- | --- | --- |
| `${vars.deploy.java_}` | `app.jar` | `/usr/bin/java -jar app.jar` |
| `${vars.deploy.go_}` | `app` | `/srv/my-app/current/app` |
| `${vars.deploy.python_}` | `app.py` | `/srv/my-app/current/.venv/bin/python app.py` |
| `${vars.deploy.nodejs_}` | `server.js` | `/usr/bin/node server.js` |

以 Java 为例，目标服务器需预先配置 `my-app.service`，将 `WorkingDirectory` 设为 `/srv/my-app/current`，并授予 SSH 用户写入应用目录及重启该服务的权限。使用「文件部署」模板时，让部署包内的默认入口位于解包目录中，并填写以下参数。

```text
remoteDir=/srv/my-app/releases/${global.uuid}
deployCommand=DEPLOY_ROOT='/srv/my-app'; DEPLOY_SERVICE='my-app.service'; ${vars.deploy.java_}
```

入口名称或路径可通过在引用前加上 `DEPLOY_ENTRY='实际入口';` 指定。Go 制品需要保留执行权限。Python 脚本为每次发布创建虚拟环境，存在 `requirements.txt` 时安装依赖。Node.js 脚本在存在 `package-lock.json` 时安装生产依赖。
