# TDengine 与 Apache IoTDB

新建连接时选具体产品。本机使用桌面工具链，Agent 使用该节点的工具链、驱动缓存和目标白名单。桌面与 Agent 都需支持新增驱动，沿用 JDK 17 或更高版本。连接配置中单独填写账号和密码。两个预设的数据库链路均为明文，建议只在本机或可信内网使用，WSS 仅保护工作台到 Agent 的一段。

| 产品 | 连接示例 | 支持范围 |
| --- | --- | --- |
| TDengine 3.x | `jdbc:TAOS-WS://localhost:6041/ws_dev` | 连接 taosAdapter。提供超级表、普通表、子表及所属超级表、数据节点、函数、标签、原生 DDL 和表浏览。无需安装 TDengine 本地动态库。 |
| Apache IoTDB 2.x | `jdbc:iotdb://localhost:6667/ws_dev?sql_dialect=table` | 连接 DataNode 的 RPC 端口。支持表模型的数据库、表、标签、数值测点、数据节点、函数、原生 DDL 和表浏览。树模型地址会被拒绝。 |

可在编辑器执行普通 SQL，字段或对象写入需受账号和连接策略允许。不支持通用 JDBC 事务，时间戳未被当作跨设备的唯一主键，不开启基于主键的网格编辑。写入脚本应按数据库自身的重复时间戳处理规则核对结果。

## 查询趋势

1. 在对象浏览器选择数据库并双击表。TDengine 可选择「超级表」。
2. 点击结果工具栏的「时序趋势」。工具会另开一条独立只读连接读取字段定义，不占用编辑器的游标。连接槽位不足时可先关闭其他会话。
3. 选择一个数值字段和本机时区的起止时间，也可选择近 1 小时、6 小时、1 天或 7 天。点击「查询趋势」后才读取数据。可停止，关闭窗口会释放独立连接。
4. 查询按 UTC 表示起止，包含开始，不含结束。按时间倒序读取最多 601 行，额外一行用于识别截断。图中只展示最新 600 行内的前 8 组，按时间正序绘制。TDengine 超级表按子表区分设备，IoTDB 按全部标签的组合区分设备，标签列上限 16。超限、NULL 和无法绘制的数量有提示。可展开实际 SQL 复核。

时间戳以整数字符串返回，按所选时间范围核对毫秒、微秒或纳秒。多种精度均落入所选范围时提示缩小范围，不猜测日期。图表横轴显示到毫秒，纵轴使用浮点近似值，悬停可见原始数值。相同毫秒内多个点可能重叠。该视图没有对完整时间窗口做下采样。大范围查询请缩小时间或在编辑器自行聚合。

## 实库记录

使用 Kiri 单独启动 `tdengine/tdengine:3.3.6.13` 和 `apache/iotdb:2.0.12-standalone`，通过回环端口和测试 WSS Agent 执行 `TestDatabaseTimeSeriesServer`。TDengine JDBC 3.10.1、3.8.5 及 IoTDB JDBC 2.0.12、2.0.11 均通过建表与清理、追加写入、表及节点目录、标签、原生 DDL、分页浏览、游标、半开时间范围、设备分组 SQL、只读检查和拒绝事务。两台测试实例使用毫秒精度，微秒和纳秒换算用前端单元用例覆盖。没有验证树模型、多节点故障转移或长期高频写入。

可对照 [TDengine Java 连接器](https://docs.tdengine.com/developer-guide/connectors-reference/java/) 和 [IoTDB 表模型 JDBC](https://iotdb.apache.org/UserGuide/latest-Table/API/Programming-JDBC_apache.html)。
