# 第五阶段 · SQLAI助手、字段血缘与专用数据库

## 入口

| 操作 | 说明 |
| --- | --- |
| SQL 编辑器 → **AI** | [SQLAI助手](assistant.md)在右侧栏支持多轮问答、历史对话、切换模型和业务场景。可用 `@` 引用表、`/` 查找模板，按 Enter 直接发送。符合条件的草稿可送到新 SQL 页审核。 |
| 表或视图 → 查看结构 → 血缘 | [字段血缘](lineage.md)区分已声明外键、解析到的视图、打开的脚本推断和未解析项。点击「继续追踪」按需读取相邻一跳。 |
| 本地数据库或 Agent 数据库 → 新建连接 | Qdrant 和 Milvus 打开[向量检索](vector.md)。Neo4j 打开[图查询](graph.md)。三者均为专用只读工作区。使用 Agent 时先核对其上报的支持范围。 |
| 新建连接 → HighGo / YashanDB | 选择[厂商 JDBC 版本](drivers.md#驱动清单)，按实际网络和权限条件连接。由运行 JDBC 的主机下载或离线安装驱动。 |

## 两款厂商 JDBC

**瀚高 HighGo** 使用 `jdbc:highgo://主机:5866/数据库`，默认库和账号均为 `highgo`。填写实际部署的库和账号。测试产品为 PostgreSQL 兼容模式，支持按模式浏览、复合主键分页、事务、类型参数、索引、视图、函数重载及 JSON 执行计划。普通表 DDL 按系统目录重建。驱动可能上报 PostgreSQL 兼容版本，工作台通过 `SELECT version()` 额外识别产品，并核对目录中的生成列和自增约束。勾选 TLS 使用 `verify-full`，可为该连接指定可信 PEM。参阅[厂商连接说明](https://www.highgo.com/document/zh-cn/way/connect_string.html)和 [HgdbJdbc 构件](https://central.sonatype.com/artifact/com.highgo/HgdbJdbc)。

**崖山 YashanDB** 使用 `jdbc:yasdb://主机:1688/`，本次测试为单机单库，数据库字段留空。模式可在连接后选择。表和视图可查字段、主键及双向外键。对象目录还列出函数、过程、触发器、序列、索引、用户和表空间。表、视图和适用对象可读 [DBMS_METADATA](https://doc.yashandb.com/yashandb/23.4/zh/SQL-Guide/Built-in-Packages/DBMS_METADATA.html) 定义。23.4.7 测试实例不提供序列 `GET_DDL`。驱动尚未接入可验证的 TLS 配置，使用受信的数据库网络。Agent 的 WSS 只覆盖桌面与 Agent 之间的链路。

崖山的值与写入规则如下。

- 在[JDBC 高级配置](https://doc.yashandb.com/yashandb/23.5/zh/All-Manuals/Development-Guide/JDBC-Driver/YashanDB-JDBC-Advanced-Configuration/Basic-Connection-Configuration.html)中，`mapDateToTimestamp=true` 可保留 `DATE` 的时分秒。工作台默认启用，两版驱动均已实测。`DATE` 输入精确到秒，需要小数秒时请用具有相应精度的 `TIMESTAMP`。
- 默认模式下空串按 `NULL` 处理。网格使用显式的 `NULL` 选项，筛选使用 `IS NULL`。不会用空串字面量导出空 LOB。`RAW` 使用 `0x` 十六进制显示和参数输入，生成 SQL 时使用 `HEXTORAW`。
- 测试实例拒绝直接对大对象使用等号。网格通过 `DBMS_LOB.COMPARE` 核对修改前的 CLOB 和 BLOB，检测到原值已改变时拒绝写入。需要相应函数权限。筛选大对象不支持直接 `IN`，可使用按选区筛选。
- 与其它数据库相同，避免在未完成的事务中执行可能隐式提交的 DDL。测试中使用有建表、视图和触发器权限的独立账号验证对象目录，`SYS` 的表不能创建触发器。

两款 JDBC 连接均保留自己的产品标识。兼容的浏览能力不会自动开放仅支持 MySQL 或 PostgreSQL 的逻辑备份、跨库同步、项目发布校验等工具。

## 2026-12-31 真实服务验证

使用 [Kiri 隔离实例](kiri.md)和临时工作区。新服务都经本机连接和回环 WSS Agent 连接验证。用例使用合成数据和临时凭据，不接触用户的业务库。远程主机的网络质量、多节点故障切换及所有厂商版本仍需按部署环境验收。

| 实例 | 实测内容 |
| --- | --- |
| Qdrant 1.21.0、Milvus 2.6.28 | 四维 COSINE 集合，读取索引、分两页浏览、按 `tag` 过滤、查看详情及只读拒写。输入第一维为 1 的单位向量，`alpha` 匹配 ID 1 和 3，分数分别为 1 和 0。Qdrant 使用 API Key，Milvus 为单节点、内嵌 etcd、未启用鉴权。 |
| Neo4j 5.26.35 Community | 三节点、三条有向关系，读取标签和关系类型，搜索、展开相邻节点、返回上一步、路径与表格切换。核对大整数 `9007199254740993`，拒绝写操作。仅支持文档列明的只读查询子集。 |
| HighGo Database 6 Release 6.0.4.2 | 通过 `HgdbJdbc 6.2.5` 及 `6.2.4` 建立带校验的 TLS 连接，另查 `pg_stat_ssl` 和错误证书拒绝。两版均通过复合外键、DDL、只读会话和事务可见性测试。默认版本另测 JSONB、UUID、数组、生成列、函数重载、视图、触发器、复合主键的连续分页和字节上限。使用[第三方测试镜像](https://hub.docker.com/r/qiuchenjun/hgdb-ee)。 |
| YashanDB Enterprise 23.4.7.100 | [厂商 JDBC](https://central.sonatype.com/artifact/com.yashandb/yashandb-jdbc) `1.10.19` 和 `1.9.27`。独立普通账号测试双向复合外键顺序与级联、索引归属、DDL、只读拒写、事务提交和回滚、身份列、DATE、RAW 及大对象编辑冲突。两版均测试默认空串行为和修正文件后的导入。 |
| MySQL 8.4.13、PostgreSQL 17.12 | 直接与嵌套视图依赖、结构和字段分析、环境只读范围、流水线校验、连接池与跨会话隔离。复测将生产环境绑定到普通可写连接，确认检查会话不能作为迁移源或目标，撤销授权后拒绝继续读取。 |

### 导入精度

- 在崖山两版驱动上，`getColumns` 把 `TIMESTAMP(3)` 的精度放在类型名中。结果集的 `getScale` 即使有毫秒也可能返回 0。写入使用表的声明精度。带时区值保持数值偏移，`WITH LOCAL TIME ZONE` 按当前数据库会话的本地时间解释。两次导入使用不同会话时区时请先核对。复制带时区 SQL 时显式生成 `TO_TIMESTAMP_TZ` 和格式串。
- 用 CSV、JSON 和 Excel 文件将错误放在第 9 条数据，预览仅包含前 8 条。设置每批 3 行、独立事务。观察前两批已发送后，空串、日期或时间精度、带时区时间及定点数超限会触发回滚。独立连接计数为 0，修正后的工作簿写入 9 条。复查尾零、科学计数、超过 JS 安全整数的编号、NULL、RAW、中文 CLOB 和 `+05:45` 偏移。
- `TestDatabaseImportPrecisionServer` 另测 MySQL、PostgreSQL 及瀚高的精度错误和完整回读。MySQL Connector/J 8.4.0、9.7.0、26.10.0 的列宽在 TIME、DATETIME、TIMESTAMP 声明 0 至 6 位时一致，按识别到的 Connector/J 表元数据恢复精度，无额外查询。PostgreSQL 和瀚高的无约束 `NUMERIC` 仍能导入长小数。旧 Agent 或未能识别精度的列沿用驱动处理。其他格式与边界见 [Excel](excel.md) 和[网格](grid-edit.md)。

### 桌面交互与开销

使用临时目录和 Windows 隐藏 WebView2 加载生产前端，验证了以下路径。隐藏窗口会受到定时器节流，仅用于功能核对。

- 新建连接面板共 40 个选项，核对 11 个新增数据库的默认端口、专用工作区只读标识及切换回原连接的行为。
- 两个向量数据库的过滤检索和详情。图查询的标签、选取关系类型、路径、表格、相邻节点和返回。瀚高的 JSON 计划、崖山的时间和 RAW，表数据与结构切换。
- 在 PostgreSQL 中跟踪 `ws_5child.parent_id` 时，工作台读取 4 次元数据，列出关联外键、同模式视图和打开的脚本，并能导航到 `ws_5parent.id`。最多 18 次元数据请求，按一跳逐步展开。分析范围和未识别语句见[字段血缘](lineage.md)。
- SQLAI助手使用本机模拟接口。打开面板、选表和切换历史均未联系模型。单次发送只产生一个请求，追问携带先前问答和当前所选结构。检查连接信息、结果行和未选中的私有文本均未包含在请求中。生成结果打开新编辑页，没有运行生成的 SQL。未调用真实模型，未测试外部服务质量和模型响应时间。

本机实测仅作对照，单次运行受并行任务和缓存影响。

| 场景 | 观测 |
| --- | --- |
| 瀚高流式导出 | 36,000 行，37,284,910 字节。普通构建的 WSS 回环测试中只读事务 1,866 ms，自动提交 1,813 ms。分页验证了字节限制触发后每页 43 行的连续读。 |
| 图数据处理 | Node 24.18.0，预热 30 次后采样 100 次。输入 25、50、100 个节点和各自两倍数量的边。中位数分别为 0.444、0.785、1.974 ms，P95 分别为 0.757、1.692、4.216 ms。200 条边按上限显示 160 条。未计网络、布局绘制和交互时间。 |

在根目录复测下列命令。涉及服务器的测试先按 [Kiri 实例条件](kiri.md)配置对应 `WORK_STUDIO_DATABASE_TEST` 和驱动缓存。逐个设置目标，检查实际运行的用例，缺少条件或引擎不匹配时会跳过。普通 PostgreSQL 兼容实例无法替代厂商库验证。

```powershell
go test -count=1 ./internal/dbdrivers -run '^Test(Catalog|VendorDriverCatalog|URLProtocolAndTLS)$'
go test -count=1 ./internal/dbworker -run '^TestJDBC$/(dialect-parser|metadata-capabilities)$'
go test -count=1 -v -timeout 12m ./internal/studio -run '^TestDatabase(VendorServer|HighGoNative|ImportPrecisionServer|Metadata|RoutineDefinitions|Server)$'
go test -count=1 -v ./internal/studio -run '^TestDatabase(GraphServer|VectorServer|MySQLViewSourcesServer)$'
node --experimental-strip-types frontend/test-support/graph-benchmark.mjs
```
