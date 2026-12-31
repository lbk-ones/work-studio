# Neo4j 图查询

从本地数据库或 Agent 数据库新建 Neo4j 连接。工作台使用 [HTTP Query API v2](https://neo4j.com/docs/query-api/current/)，默认端口为 7474。HTTPS 请勾选 TLS 并填写实例的 HTTPS 端口。使用数据库名（默认 `neo4j`）和有读取权限的账号，密码填凭据栏。此连接不使用 Bolt 端口或 JDBC。连接需要能读取 `dbms.components()`，目录和索引读取还取决于账号权限。通过 Agent 连接时须同步升级服务端。

## 使用方式

1. 连接后先加载节点标签。切换到关系类型，或按名称查询。每页最多 50 个名称。点击名称读取样本，或选择「节点样本」「关系样本」「索引」「约束」。
2. 点击节点或关系可查看属性及方向。虚线节点表示本页只包含关系端点的标识。在画布空白处拖动平移，使用左下角控件缩放或重置。双击节点或点击「查看相邻节点」读取一跳。「原结果」直接恢复进入邻居模式前的结果。
3. 输入 Cypher，点击「运行查询」或按 Ctrl / ⌘ + Enter。表格展示每行摘要，选中一行再展开「原始类型和值」可检查原始字段。整数按带类型的字符串保留，支持超过 JavaScript 安全整数范围的 ID。
4. 每页可选择 10、25、50 或 100 条。页大小用于下一次新查询。修改查询文本后请重新运行。切换会话或离开当前面板时停止正在进行的读取，不自动重放用户查询。

以测试数据为例，下面的查询返回有方向的路径。跨页最好按稳定的字段排序。每一页都是新的读取，数据发生变化时页间可能重复或漏行。

```cypher
MATCH p = (a:WorkStudio)-[r]->(b:WorkStudio)
RETURN p, a.name AS source, b.name AS target
ORDER BY a.name, b.name, elementId(r)
LIMIT 50
```

仅返回标量时默认使用表格。

```cypher
MATCH (a:WorkStudio)-[r]->(b:WorkStudio)
RETURN type(r) AS relation, count(*) AS total
ORDER BY total DESC
```

## 只读和性能边界

- 编辑器接受单条以 `MATCH`、`OPTIONAL MATCH`、`WITH`、`UNWIND` 或 `RETURN` 开头并返回结果的查询。支持常用内置函数、固定跳数和结尾整数 `LIMIT 1…10000`。非 ASCII 标识符请用反引号。写入、外部资源、用户过程、注释、反斜线、参数占位、`UNION`、自定偏移及部分复杂语法会被拒绝。
- 使用[显式事务](https://neo4j.com/docs/query-api/current/transactions/)，请求 `READ` 模式和 7 秒执行时限，收到事务标识后在成功、出错和取消时都尝试回滚。手动取消时另留 3 秒做清理。客户端请求上限为 12 秒。集群需能让同一事务的后续请求到达原服务器。请在数据库端配置只读权限，不能仅依赖请求的访问模式或语法检查。
- 一页最多 128 列，偏移上限 10,000，语句不超过 24 KiB。服务响应上限 1.5 MiB，解码前检查 JSON 嵌套深度不超过 48 层，容器和分隔符合计不超过 120,000 个。超出限制会明确失败，保留并标记上次成功结果。图中最多展示 100 个节点、160 条关系和每个对象 120 项属性，解析深度最多 12 层、全页最多 15,000 个值。达到显示上限时可查看原始行，或缩小条件重新查询。
- 前端对单页结果一次性计算布局，不运行持续动画或定时轮询。向量和图查询都不进入 SQL 脚本库及草稿恢复。错误提示不回显服务器原始查询文本。

## 复验

在独立测试库中通过 Neo4j 管理工具准备以下数据，仅用于 `TestDatabaseGraphServer`。使用空库避免额外标签、重名对象和已存在的关系干扰断言。

```cypher
CREATE (a:WorkStudio {name:'Alpha', level:1}),
       (b:WorkStudio {name:'Beta', level:2}),
       (c:WorkStudio:Team {name:'Delta', level:3}),
       (a)-[:LINK {weight:0.8}]->(b),
       (a)-[:WORKS_WITH]->(c),
       (b)-[:WORKS_WITH]->(c)
```

将测试实例配置作为 JSON 通过 `WORK_STUDIO_DATABASE_TEST` 提供，字段为 `engine`（`neo4j`）、`host`、`port`、`database`、`user` 和 `password`。运行 `go test -count=1 -v ./internal/studio -run '^TestDatabaseGraphServer$'`。前端可从 `frontend` 运行 `node --experimental-strip-types --test test/database-graph.test.mjs` 和 `node --experimental-strip-types test-support/graph-benchmark.mjs`。实测版本和未覆盖范围见[第五阶段](phase-5.md)。
