# Work Studio 数据库工作台开发计划

基线为 `40d8eab`，从 2026-12-31 开始。面向本机直连、远程 Agent 和 CI/CD 使用者。保留现有 24 个 JDBC 产品、4 个内置客户端和通用 JDBC 的连接、只读、事务、游标、凭据及离线流程。各阶段可独立验证，先完成当前阶段的集成验证，再进入下一阶段。下列勾选表示已实现并有验证记录，未勾选项仍需开发或验证。

## 第一阶段 · 高频操作与生产保护

- [x] 数据网格支持单元格编辑、TSV 多行粘贴、批量变更、撤销、差异与提交预览。无可靠行标识、截断、只读及不支持事务的操作明确禁用。
- [x] 按连接选择加密历史和草稿恢复，保留搜索、过期与清理入口。默认不持久化临时 SQL，不恢复事务、不自动执行。
- [x] 生产连接醒目标记，覆盖 SQL、网格、导入和对象写入。按风险确认，简单 UPDATE / DELETE 可只读预览。无法可靠识别时标明边界。
- [x] 增加 Excel 工作簿导入导出，复用映射、进度、取消与精度保护，保留 CSV / JSON 行为。
- [x] 新增 Valkey 和 OpenSearch。复用 Redis 和 Elasticsearch 公共能力，分别识别产品、核验权限与兼容范围。

## 第二阶段 · 结构、数据与查询分析

- [x] 允许本机和 Agent 连接之间比较结构。优先支持同引擎 MySQL、PostgreSQL 的字段、类型、默认值、主键、索引、外键与可审核 DDL。
- [x] 按主键或指定唯一键比较数据，支持筛选、分批读取、取消、预览与同步 SQL。重复键、空键、截断与不完整比较不能被当作可直接同步。
- [x] 按需展开外键关系图和反向引用，支持定位、布局及导出。保留直接查看 DDL 的路径。
- [x] 可视化执行计划，显示节点、访问方式、估算与成本，支持对比和原始计划。默认不执行实际分析语句。
- [x] 新增 SelectDB、CockroachDB，对协议复用和产品验证分别记录。

## 第三阶段 · 监控与数据管理

- [x] 提供实例监控和诊断，优先 MySQL、PostgreSQL，扩展 Doris、StarRocks、ClickHouse。覆盖会话、慢查询、锁等待和趋势，按权限降级。可控制后台采样频率和开关。
- [x] 扩展 MySQL / PostgreSQL 逻辑备份及恢复，支持任务记录、定时执行、取消、保留和恢复校验。明确区分数据导出与可恢复备份。
- [x] 跨连接传输支持列映射、批次、事务策略、进度、取消和校验。支持大 SQL 文件分批执行和本机文件快速查询。
- [x] 新增 TDengine 与 Apache IoTDB。按版本支持时序对象、时间范围和趋势展示。

## 第四阶段 · 中间件与发布

- [x] 新增中间件工作区，提供 Kafka、Nacos、RabbitMQ、RocketMQ 的专用浏览、查询和诊断。保留本机与 Agent 的权限边界。
- [x] 为项目配置开发、测试、预发布、生产等环境，支持关联连接、比对、发布前校验。
- [x] 数据库流水线组件先提供只读校验和可审查变更，限定独立授权、凭证和执行目标。保留执行状态、校验结果、发布与监控时间线。

## 第五阶段 · SQLAI助手与专用数据模型

- [x] 在右侧栏切换模型，按需引用表和 SQL，连续追问和恢复历史会话。支持业务分析、生成建表语句、解释、优化和审查等场景。只在用户请求时发送，生成的 SQL 不自动运行。
- [x] 展示字段上下游依赖及证据，区分显式约束、已解析定义、脚本推断和未解析对象。
- [x] 新增 Qdrant、Milvus、Neo4j、崖山 YashanDB、瀚高 HighGo，按对应数据模型支持集合、向量检索、图查询或厂商 JDBC。

## 验收方法

1. 每阶段执行局部测试及前端测试、类型检查和生产构建、Go 回归。变更协议补本地、Agent 和旧端处理，必要时重新生成 Wails 绑定。记录未覆盖的运行环境和已有失败。
2. 所有新增数据库和中间件通过 Kiri 启动独立容器，只绑定回环测试端口。使用本次创建的临时实例和数据，测试后仅清理对应资源。供应商未公开介质或授权受限时记录实际阻塞，兼容库、样例和模拟服务单独列示。
3. 核验真实产品及版本、连接和重连、权限、只读、对象、查询、分页、写入与清理。具备事务能力时额外检查提交、回滚和冲突。按支持能力分别记录，不能将仅成功建立连接标为全面支持。
4. 大表、大文件和远程访问需要有界内存、超时、取消及可见的截断提示。按需加载新面板，避免每次击键同步扫描大型结果、空闲轮询和无界历史。敏感参数不写入日志或仓库。
5. 性能比较采用同一设备、数据和场景，区分模拟、实库、端到端数据。保留构建体积、关键耗时及限制，发现回归先定位再交付。

## 进度与证据

五个阶段完成后，按 `40d8eab` 做了一轮兼容性、性能与数据完整性复核。修复内容、旧端混用、性能对照及仍需留意的限制见[提交前复核记录](docs/database/review.md)。

| 阶段 | 状态 | 验证记录 |
| --- | --- | --- |
| 一 | 已完成 | [生产确认与集成记录](docs/database/phase-1.md) · [网格](docs/database/grid-edit.md) · [历史和草稿](docs/database/draft-history.md) · [Excel](docs/database/excel.md) |
| 二 | 已完成 | [执行计划与实库验证](docs/database/phase-2.md) · [结构对比](docs/database/schema-compare.md) · [数据对比](docs/database/data-compare.md) · [关系图](docs/database/relations.md) |
| 三 | 已完成 | [实测记录](docs/database/phase-3.md) · [监控](docs/database/instance-monitor.md) · [备份](docs/database/backup.md) · [迁移](docs/database/migration.md) · [大脚本](docs/database/sql-files.md) · [文件快查](docs/database/file-query.md) · [时序库](docs/database/timeseries.md) |
| 四 | 已完成 | [项目环境与实测](docs/database/phase-4.md) · [Kafka 和 RocketMQ](docs/database/middleware-mq.md) · [Nacos 和 RabbitMQ](docs/database/middleware-http.md) · [流水线校验](docs/database/pipeline.md) |
| 五 | 已完成 | [实测与厂商驱动](docs/database/phase-5.md) · [SQLAI助手](docs/database/assistant.md) · [字段血缘](docs/database/lineage.md) · [向量检索](docs/database/vector.md) · [图查询](docs/database/graph.md) |

本轮新增 11 种数据库和 4 种中间件。目前数据库选择器提供 30 种 JDBC 产品（63 个版本选项）、9 种内置客户端和通用 JDBC。中间件有单独入口。实测环境及复测条件见 [Kiri 复验](docs/database/kiri.md)。

相关资料见 [工作台操作说明](docs/database/workbench.md)、[驱动和离线安装](docs/database/drivers.md)、[基线验证记录](docs/database/verification.md) 及 [DBX 驱动能力清单](https://github.com/t8y2/dbx/blob/main/crates/dbx-core/assets/database-drivers.manifest.json)。
