# Work Studio 项目规则

适用于整个仓库。修改前先看相邻实现和测试，沿用现有模块边界。修复缺陷时补能复现问题的回归用例，避免顺带重写无关功能。

## 架构与接口

- 桌面端使用 Go、Wails 3 和 Vue 3。入口为 `main.go`，`internal/desktop` 处理窗口、原生对话框和服务接口，`internal/studio` 负责业务、存储、调度和控制端连接。
- 独立 Agent 入口为 `cmd/workstudio-agent`，运行逻辑在 `internal/agentruntime`。保持 `CGO_ENABLED=0` 可构建，不能直接或间接依赖 Wails、`internal/desktop`、`internal/studio` 或前端产物。共享逻辑放在两端都能引用的包中。
- 修改桌面服务方法或前端可见模型后，在根目录运行 `wails3 task common:generate:bindings`，核对 `frontend/bindings/` 的生成结果，提交时包含相关变更。不要手改生成文件。前端优先复用 `frontend/src/studio.ts` 导出的 API 和类型。
- Agent 消息定义在 `pkg/agentprotocol`，传输实现在 `internal/agentwire`。扩展协议优先增加可选字段，缺少能力时保留原有功能并禁用依赖该能力的操作。涉及协议的改动验证新旧控制端和 Agent 双向混用。

## 前端组件与交互

- 按钮、输入框、选择器等简单控件，在 Element Plus 能满足需求时优先使用其现成组件。
- Element Plus 控件统一使用默认尺寸，不设置 `size="small"`。空间不足时优先调整容器布局，避免单独压缩控件高度。
- 复杂组件可根据交互和性能需求自行实现或选用其他方案，无需强制使用 Element Plus。
- Element Plus 按需引入。共用组件在 `frontend/src/main.ts` 注册，单页专用组件可局部导入。检查 `frontend/src/element-plus.scss` 是否已加载对应样式，沿用 `ep` 命名空间、现有主题和中文界面。
- 使用 Vue 3、TypeScript 和 Pinia。新增导航入口时同步检查 `frontend/src/router.ts` 与 `frontend/src/navigation.ts`。非首屏页面、编辑器和大型工具面板按需加载。
- 终端和数据库页面使用 `KeepAlive`。切换页面时保留会话、标签和未保存内容，暂停不需要的轮询。断开或销毁时释放订阅、定时器和连接，防止旧请求的响应覆盖当前会话。

## 数据、权限与兼容性

- 工作区通过 GoFrame ORM 写入 SQLite。表结构变更沿用 `internal/studio/store.go` 的事务迁移，兼容旧记录和缺失字段。用临时工作区验证新建、旧库升级和再次打开，保留历史版本、执行快照和凭证引用。
- 凭证沿用现有加密存储，流水线配置和预览只保存凭证引用。日志、错误、测试样本和提交内容不得泄露真实口令、令牌、私钥或带凭证的连接串。
- Agent 沿用 HTTPS/WSS、TLS 1.3 双向认证、节点身份和口令校验。SSH 保留主机指纹或 `known_hosts` 校验。执行端必须复核命令白名单、授权目录、目标主机和只读策略，不能只依赖前端按钮状态。
- 文件操作区分桌面端和 Agent 所在主机。写入、覆盖、清理前核对授权范围与文件身份，取消或失败只清理本次操作创建的临时文件。删除制品不得影响项目源码与历史记录。

## 流水线与数据库

- 流水线组件沿用 `internal/studio/component.go` 的 `normalize`、`plan`、`execute` 三阶段。保存时校验，预览时解析，执行时使用已确认的计划。组件可并发调用，单次执行状态随参数传递。
- 耗时操作传递 `context.Context`，响应取消与超时。普通失败后，已开始的步骤按主步骤顺序执行 Post。整次执行取消或超时后不再启动新步骤。
- 数据库改动分别考虑本机直连和远程 Agent。引擎与方言配置共用 `internal/dbdrivers/templates.json`，内置 JDBC 依赖锁定在 `internal/dbdrivers/artifacts.json`。Java 工作进程保持 `--release 17` 兼容，修改管道格式时同步更新 Go 和 Java 两端。
- 生产写入保留风险确认，执行端强制落实只读限制。重连、恢复草稿或翻页不得自动重放写操作。事务失效或提交结果未知时明确提示，不自动重试。截断数据不得用于直接回写。
- SQL 辅助仅在用户主动请求时发送选定内容。生成的 SQL 交给用户审核，不自动执行。
- 大结果集和文件采用有界分页、分批或流式处理。编辑器查询翻页复用游标，提前关闭时释放。监控采样不得干扰用户事务、取消操作和空闲回收。性能改动使用相同环境和数据对比前后耗时与内存。

## 开发与验证

在仓库根目录按改动范围选择验证项。开发环境使用 Go 1.26、Node.js 22.12+、Wails CLI v3.1.0，CI 使用 Node.js 24。

| 场景 | 操作 |
| --- | --- |
| 本地开发 | `wails3 task dev` 使用独立的 `.workstudio-dev`。自动化测试使用临时目录，避免读写用户正式工作区。 |
| 前端 | 首次安装用 `npm --prefix frontend ci`。运行 `npm --prefix frontend test` 和 `npm --prefix frontend run build`，后者包含 Vue 类型检查。 |
| Go | 用 `gofmt` 格式化改动文件，运行 `go test ./...` 和 `go vet ./...`。全新检出时先构建前端，满足 `main.go` 对 `frontend/dist` 的嵌入要求。并发相关改动补跑对应包的 `go test -race`。 |
| Agent 和桌面打包 | `wails3 task build:agent` 验证独立构建。修改 Agent 后，直接用 Go 或 GoLand 构建桌面端前运行 `wails3 task common:bundle:linux-agents`。Wails 桌面构建会自动打包。 |
| 数据库和中间件 | `WORK_STUDIO_DATABASE_E2E=1` 启用本机和 Agent JDBC 测试。新增引擎使用 [Kiri 隔离实例](docs/database/kiri.md)做实库验证，写入、迁移和恢复仅使用可丢弃的测试库。只清理本次创建的资源。区分驱动探针、模拟测试和实库测试，注明跳过项。 |

提交前检查变更范围和 `git diff --check`。不要提交开发工作区、日志、驱动缓存、`frontend/dist/`、`bin/` 或 `internal/desktop/agentbin/` 下的构建产物。

用户可见行为、配置或协议变化时同步更新对应文档。参阅[开发与构建](README.md#开发与构建)、[文档索引](docs/README.md)、[Agent 协议](docs/agent/api.md)、[JDBC 工作进程](docs/database/jdbc-worker.md)和[数据库验证记录](docs/database/verification.md)。
