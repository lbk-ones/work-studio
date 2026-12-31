# 实例监控与诊断

连接 MySQL、PostgreSQL、Apache Doris、SelectDB、StarRocks 或 ClickHouse 后，在工作区右上方点击「监控」。连接管理仍用于管理 Work Studio 自己的物理连接和执行中的操作。实例监控只读，展示当前数据库账号可见的服务端活动。

## 从概览排查

1. 查看「实例概览」中的连接数、运行中数量和锁等待。部分引擎还会返回排队、累计慢查询、死锁或内存指标。趋势范围可选最近 5、15、60 分钟。鼠标靠近曲线或聚焦图表后按左右键查看样本。
2. 点击「会话」查看活动快照。可按用户、库名、状态或编号筛选，点列标题切换排序。等待时间和执行时间含义不同，请留意表头。
3. 打开「慢查询」时先看数据来源。累计统计按最大执行时间至少 1 秒筛选，再按平均耗时降序。日志类引擎读取近一小时耗时至少 1 秒的记录。统计缺失、未安装或访问受限时，优先回退到当前执行至少 1 秒的可见查询。
4. 打开「锁等待」核对等待方与阻塞方 ID，回到「会话」按 ID 筛选。PostgreSQL 同一等待进程可能有多个阻塞进程。此面板不提供终止他人会话或释放锁的操作。

各页按需要读取，打开概览不会顺带查询审计日志或加载其他会话的 SQL。没有权限或只看见部分节点时，空结果不能证明不存在阻塞或慢查询。

## 采样和连接池

- 首次打开才会请求概览。默认仅在概览可见时每 15 秒刷新，间隔可选 5、15、30、60 秒。「仅手动」停止自动采样，仍可点击「刷新」。点击「取消」只取消当前读取。
- 「后台采样」默认关闭。开启后，在其他页、切换工作区或关闭面板时仍会尝试采集当前连接的数值概览。工作区按钮显示「采样中」。切回手动模式、断开或会话失效均会结束后台采样。重连后须重新选择。
- 自动采样只借用空闲且未持有事务、游标或会话状态的连接。无可用连接时跳过，不新建 JVM、不挤占独立连接，也不延长 Agent 会话或辅助连接的空闲期限。显式读取可在连接池上限内申请辅助连接。单连接模式或池满时，可能需要先结束占用再刷新。
- 关闭「自动重连」后，若采样、并行查询或元数据读取使用的辅助连接断开，工作区会提示「恢复辅助连接」。确认前会暂停自动采样和新建辅助连接。仍可在原共享连接上处理未结束的事务。恢复仅允许后续按需连接，不重放失败的请求。若实际断开的是共享连接或独立连接，请先核对原事务与执行结果。
- 每个工作区最多保留一个在途读取。前台请求优先。连续失败会逐步延迟重试，最长间隔 60 秒。切换诊断页会取消未完成的快照，过期结果不会覆盖新页。
- 趋势仅在当前会话内存里保留最近一小时、最多 720 个数值样本。QPS 和 TPS 使用相邻计数器差值除以采样秒数，包含采样本身产生的服务端活动。首次采样、计数器下降、缺失和长间隔会显示「—」或曲线间断。
- 每次最多返回 100 行。超过范围会显示提示，部分引擎的会话概览也可能仅统计可见的前 100 条。JDBC 操作设置 5 秒执行超时，获取或关闭连接的时间另计。

## 引擎差异

| 引擎 | 概览与会话 | 慢查询来源 | 锁等待来源 |
| --- | --- | --- | --- |
| MySQL | 全局状态、Performance Schema 的进程列表，受限时尝试 `SHOW PROCESSLIST` | `events_statements_summary_by_digest`，累计慢查询卡片使用服务器自身阈值 | [InnoDB 等待视图](https://dev.mysql.com/doc/refman/8.4/en/sys-innodb-lock-waits.html)，缺少权限时按会话状态识别 |
| PostgreSQL | `pg_stat_activity` 中的客户端会话、`pg_stat_database` 的实例累计计数 | 可访问的 [public.pg_stat_statements](https://www.postgresql.org/docs/current/pgstatstatements.html)，否则显示当前慢查询 | `wait_event_type = 'Lock'` 和 [pg_blocking_pids](https://www.postgresql.org/docs/current/functions-info.html)，阻塞列表不可读时仅展示等待方 |
| Doris、SelectDB | `SHOW PROCESSLIST` 的可见会话，范围随 FE 版本与配置变化 | [__internal_schema.audit_log](https://doris.apache.org/docs/dev/admin-manual/system-tables/internal_schema/audit_log/) | 匹配会话锁等待状态，不推断阻塞方 |
| StarRocks | `SHOW PROCESSLIST`，可用时显示排队状态 | [默认 AuditLoader 审计表](https://docs.starrocks.io/docs/administration/management/audit_loader/) | [sys.fe_locks](https://docs.starrocks.io/docs/sql-reference/sys/fe_locks/) 的 FE 元数据锁，受限时按会话状态识别 |
| ClickHouse | 当前节点的 TCP、HTTP 连接和运行中查询，明细不含空闲连接 | [system.query_log](https://clickhouse.com/docs/reference/system-tables/query_log) 中已完成的初始查询，日志可能延迟 | [system.metrics](https://clickhouse.com/docs/reference/system-tables/metrics) 中等待表读锁、写锁及全局上下文锁的线程数，不提供逐会话阻塞链 |

## 权限和数据边界

本机与 Agent 连接通过 `DBMetadata.instanceMonitor` 协商能力。旧版 Agent 未声明支持时不显示该入口。客户端仅请求 `summary`、`sessions`、`slow`、`locks` 四种内置诊断，不接受用户提供的监控 SQL。不会自动安装扩展、修改日志设置、开通权限或写入业务表。

明细按需获取，隐藏或关闭时清除。语句摘要会缩短并遮盖常见字面量、注释和敏感关键词。含 `api_key`、`pwd`、`passphrase` 等凭据标记的语句会整体隐藏，未加引号的赋值也适用。其他语句仍可能含有表名、字段名或业务标识。诊断结果不写入查询历史或草稿。分享截图前请核对可见信息。数据库自身的审计和访问日志仍由服务端控制。

## 验证

- 前端在 `frontend` 运行 `node --experimental-strip-types --test test/database-instance-monitor.test.mjs test/database-redis-monitor.test.mjs`，覆盖调频、隐藏、后台开关、取消、过期回复、退避、内存上限和趋势图回归。
- 连接池运行 `go test -run '^TestPoolInstanceMonitor' ./internal/agentruntime`。安装 JDK 后可运行 `go test -run '^TestJDBC$/instance-monitor' ./internal/dbworker` 验证受限账号、摘要遮盖、截断和取消。
- `TestDatabaseInstanceMonitorServer` 通过 WSS Agent 对 `WORK_STUDIO_DATABASE_TEST` 指定的一次性实例检查四个页面、周期采样和拒绝任意 SQL。已验证 MySQL 8.4.13、PostgreSQL 17.12、Doris 4.1.3、SelectDB 2.1.6、StarRocks 4.2.1 和 ClickHouse 25.8。此次 PostgreSQL、StarRocks 使用实时慢查询回退路径。
- `TestDatabaseInstanceMonitorLocks` 仅用于已授权、可从本机和 Agent 同时连接的可写一次性 MySQL 或 PostgreSQL 实例。它创建随机命名的独立测试表，让 Agent 持有一行锁、本机等待，核对两端的等待者和阻塞者编号，释放锁后检查原事务仍可继续，并回滚和清理测试表。
