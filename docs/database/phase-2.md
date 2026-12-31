# 对比与执行计划

## 数据库工具

在本地或 Agent 数据库页选择「工具」。两个端点可使用不同的连接路线，具体对比能力由引擎决定。选择连接后点击「连接」，每端各占用一个独立的只读数据库会话，最多使用一个物理连接，无自动重连。该工具不会接管原编辑器的事务、取消范围或游标。关闭后释放检查连接。无空闲会话时先释放不再使用的连接。

- [结构对比](schema-compare.md)支持单表或同一库、模式的可见基础表。保留差异证据与 DDL 草案，不自动执行。
- [数据对比](data-compare.md)按可靠的行标识归并两个有序结果集。默认上限 10 万行，每类最多保留 40 行预览。同步 SQL 超过 1,000 项或 1 MiB 不提供部分脚本。
- [外键关系图](relations.md)按需读取相关表，旧 Agent 缺少反向能力时不扫描数据库。

## 执行计划

编辑器中的「计划」继续执行原有的估算计划。点击「原始结果」返回原有数据网格，可以翻页和复制。识别 PostgreSQL 成本行、MySQL 表格、SQLite 节点 ID 和 CockroachDB 文本算子。普通 MySQL 结果是访问顺序表，未提供的层级和成本留空。无法识别的计划可打开原始结果。

MySQL、PostgreSQL 可以勾选「下次获取 JSON 计划」，再点击「计划」分别请求 `EXPLAIN FORMAT=JSON` 或 `EXPLAIN (FORMAT JSON)`。不会附加 ANALYZE。旧 Agent 可能忽略这个可选标记，仍返回普通计划。驱动或实例不支持时可取消勾选。权限和对象解析规则由数据库决定。

点击「设为基准」，修改 SQL 并在当前查询标签、相同会话和库、相同计划格式下再次获取计划。按操作和对象名匹配，优先对齐访问方式相同的节点。「仅变化」显示估计行、成本、索引或层级变化及新增节点。未匹配的旧节点单列。重复同名节点及优化器重排需查看原始计划确认。成本是优化器估算，不能跨引擎比较、相加或当作耗时。基准仅保留在本标签内存中，关闭后可以回收。

解析上限为 300 行、512 Ki 字符、300 个节点和 64 层。截断或分页提示出现时需查看原始结果，不能以不完整结果设基准。无后台 EXPLAIN 和计时轮询。

## 新增兼容连接

| 数据库 | 驱动与端口 | 已验证的功能 |
| --- | --- | --- |
| CockroachDB | 使用 pgJDBC，默认 26257，默认库 defaultdb | Kiri 单节点 CockroachDB CCL v25.4.0。独立产品标识、表、字段、主键、正反向外键、原生 DDL、游标、事务、导入导出、只读检查。 |
| SelectDB | 使用 MySQL Connector/J，预设 9030，填写实例实际查询端口 | Kiri 启动 SelectDB FE 和 BE 2.1.6，服务端报告 selectdb-doris-2.1.6-rc04-3052e3ae26。表、字段、原生 DDL、游标、导入导出、只读检查。沿用分析引擎的事务限制。 |

CockroachDB 的目录不完全兼容 PostgreSQL。字段与索引使用原生 SHOW 命令，并从零行查询读取 JDBC 类型。跳过内部隐藏列、隐式列和 STORING 列，无法完整定位的索引不参与行标识。分页浏览、全量导出或事务中的查询，在开启流式游标前获取列描述，避免驱动读取枚举类型等元数据时中断正在读取的结果。未声明主键的表按隐藏的 `rowid` 排序，按已读行数翻页。翻页间若有数据变更，可能出现位移。手动事务中一次只能保留一个未读完的结果集。请先读完或关闭该结果集再执行其他查询，提交或回滚仍然可用。

SelectDB 按版本注释区分产品，共用 Doris 的 MySQL 元数据路径，不声明支持该产品的 Flight SQL 或云端专用 API。

## 2026-12-31 实测

- MySQL 8.4.13 与 PostgreSQL 17.12 在本机和回环 WSS Agent 上通过 `TestDatabaseInspectionSession`、`TestDatabaseSchemaComparison`、`TestDatabaseCompareRowsServer`、`TestDatabaseServer` 的适用路径。覆盖跨页宽表、联合键、过滤、空值、冲突、取消、普通与 JSON 计划、拒绝执行嵌套 ANALYZE。各场景的环境变量和数据集见分项文档。
- CockroachDB、SelectDB 通过 `TestDatabaseNewSQLLocal`、`TestDatabaseServer`、`TestDatabaseInspectionSession`。只用一次性测试库、独立网络和回环端口，未验证集群故障切换、公网认证和生产负载。
- CockroachDB 用 [官方本地单节点方式](https://docs.cockroachlabs.com/docs/stable/cockroach-start-single-node)启动。SelectDB 使用 [FE](https://hub.docker.com/r/selectdb/selectdb.fe-ubuntu) 与 [BE](https://hub.docker.com/r/selectdb/selectdb.be-ubuntu) 同版本镜像。仅在小规模验证容器内调低 JVM 和缓存配置，限制 BE 内存与交换空间并调整启动脚本的系统资源检查，未修改主机或 Kiri 的内核参数。该配置仅适用于本次验证。
- 第二阶段集成运行了 `go test -count=1 -timeout 12m ./...`、`go vet ./...`、`npm --prefix frontend test` 和 `npm --prefix frontend run build`。数据库工具、结构和数据对比、关系图及计划树分别按需加载。首轮构建的数据库入口块 78.71 kB（gzip 30.42），计划视图 10.20 kB（gzip 4.91），工具窗口 11.13 kB（gzip 4.89），不含各自的共享依赖。
- 复测含窗口外壳和计划测试的 520 项前端用例全部通过。隔离的 Wails WebView2 与 Kiri PostgreSQL 实际交互验证了索引扫描计划、切换原始结果、JSON 计划和重用基准。两端在同一数据库中选不同表，识别一项默认值差异，行对比准确返回值不同、仅源表、仅目标表各一行。
