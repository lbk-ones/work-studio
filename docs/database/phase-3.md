# 监控、备份、传输和时序查询

## 在哪里使用

| 入口 | 用途与边界 |
| --- | --- |
| 已连接会话 → 监控 | [实例诊断](instance-monitor.md)按能力显示概览、会话、慢查询、锁及趋势。默认关闭后台采样，按需读取明细。可见性取决于数据库权限。 |
| 工具 → 备份恢复 | [逻辑备份](backup.md)面向 MySQL 和 PostgreSQL 普通表。默认保存在工作区金库，可用独立口令导出便携包。每日计划要求桌面应用运行。 |
| 工具 → 数据传输 | [跨连接传输](migration.md)在 MySQL、PostgreSQL、SQLite、H2 已有表之间追加映射列，可选整次或逐批提交。 |
| 工具 → 执行 SQL 文件 | [脚本预检和执行](sql-files.md)为 MySQL、PostgreSQL 提供大文件预检、定位、确认和按批提交。编辑器原有打开脚本功能保留，打开文件不会自动执行。 |
| 工具 → 文件快查 | [本机临时查询](file-query.md)可读取 CSV、TSV、JSON、JSONL、NDJSON 和 Parquet。只读、单文件、独立内存库。 |
| TDengine 或 IoTDB 表数据 → 时序趋势 | [时序连接](timeseries.md)可按列和时间范围查看最近的点。表浏览和趋势分别使用独立连接。 |

**执行前请核对提交边界。** 通用数据导出、逻辑备份和跨库迁移有不同的恢复语义。备份不含整个实例及日志，恢复要求受支持的空目标。脚本或迁移采用分批提交时，首错或取消只会尝试回滚当前事务。MySQL 的 DDL 及非事务表需要单独核对。遇到断线或提交结果不确定时，先检查目标数据，工具不会自动重放。

## 2026-12-31 验证记录

测试只使用独立临时工作区和 Kiri 测试实例。数据库地址经回环端口访问，Agent 测试使用本机受信任的 WSS 测试节点。测试覆盖的路径如下。

- `TestDatabaseInstanceMonitorServer` 验证 MySQL 8.4.13、PostgreSQL 17.12、Doris 4.1.3、SelectDB 2.1.6、StarRocks 4.2.1 和 ClickHouse 25.8。`TestDatabaseInstanceMonitorLocks` 在前两种数据库中分别创建真实的阻塞与等待会话，通过本机和 Agent 对照实际进程 ID。
- `TestDatabaseBackupServer` 在 MySQL、PostgreSQL 的本机及中转连接上对 1,004 行关联数据执行备份、校验、预检、建表、恢复、序列或自增检查，拒绝覆盖和预检后写入。独立的第二个工作区拒绝口令错误和内容损坏的便携包，正确导入后无需原包即可还原并核对关联行。
- `TestDatabaseMigrationServer` 验证 MySQL 与 PostgreSQL 的两个传输方向、两种本机与 Agent 的组合。嵌入式测试覆盖 SQLite、H2、第 510 行发生精度损失时回滚整次传输等场景。
- `TestDatabaseLargeScriptServer` 使用超过 8 MiB 的 UTF-8 文件，在第 104 条故意触发唯一键冲突。两端均定位第 105 行，保留五批 100 条提交并回滚第六批，用户的另一个未提交事务仍可使用。5,000 条小 INSERT 分 20 批完整提交的单次耗时为 MySQL 1,874 ms 和 PostgreSQL 1,883 ms。手动取消和超时用真实行锁触发，均保留第一批 2 行并回滚当前批次。
- `TestDatabaseTimeSeriesServer` 对 TDengine 3.3.6.13 与 IoTDB 2.0.12 各测试两个驱动版本。`TestDatabaseQuickFile` 覆盖 DuckDB 两个内置版本、5 万行和 64 位整数，详见各专题。
- Wails WebView2 使用隔离工作区及生产前端资源，验证 PostgreSQL 概览和第二会话、工具模式切换、两条 SELECT 的脚本预检与确认限制、303 行 CSV 翻页及三组各 101 行的分组结果。TDengine 从「超级表」、IoTDB 从「表」双击打开，分别按子表及设备标签画出两点。测试程序只替换原生文件选择结果，不自动点击系统对话框。因窗口隐藏，界面测试模拟可见状态和动画帧，耗时不用作交互性能数据。
- Windows、Go 1.26、JDK 21。运行 `go test -count=1 -timeout 12m ./...`、`go vet ./...`、`npm --prefix frontend test`（本轮 551 项）、`npm --prefix frontend run build`。额外用临时 MinGW-w64 工具链和 `-race` 执行数据库专项回归。各专题中的集成用例需显式指定一次性实例或开启 E2E。
- 本轮生产构建数据库入口 JS 76.80 kB（gzip 29.74 kB），会话块 271.82 kB（gzip 93.30 kB）。工具外壳 14.31 kB，备份恢复 20.96 kB，迁移 16.20 kB，文件快查 10.81 kB，SQL 文件 11.89 kB，实例监控 10.64 kB，时序视图 9.64 kB，各自按需加载，不含共享依赖。
