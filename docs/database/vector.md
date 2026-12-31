# Qdrant 与 Milvus 向量检索

在本地数据库或 Agent 数据库中新建连接，选择 **Qdrant** 或 **Milvus**。内置 REST 客户端无需安装 JDBC 驱动。打开后进入专用向量工作区，所有操作只读。

| 配置 | Qdrant | Milvus |
| --- | --- | --- |
| 地址 | REST 默认端口 6333 | REST v2 默认端口 19530 |
| 数据库 | 留空 | 默认 `default` |
| 凭据 | 密码栏填写 API Key，匿名服务可留空 | 账号与密码同时填写，匿名服务可同时留空 |
| 检索字段 | 单个无名稠密向量或指定的命名稠密向量 | 已声明的 `FloatVector` 字段 |
| 实测版本 | 1.21.0 | 2.6.28 |

主机名和端口应由实际执行端访问。Agent 连接受目标白名单约束。建议使用最小权限的只读账号并启用 TLS，按主机名验证服务端证书。桌面与 Agent 之间的 WSS 不能替代执行端到向量服务的 TLS。未启用 TLS 时，凭据、查询条件和返回内容都通过明文 HTTP 传输。

## 查找记录

1. 在左栏搜索集合并选中。集合列表按名称排序，每页 50 个。打开集合时只读取结构。
2. 在 **结构与索引** 查看字段类型、向量维数、度量和索引。Qdrant 展示集合状态、近似点数和 HNSW 配置。payload 字段没有固定表结构，因此仅列出已建索引的字段。Milvus 显示加载状态、主键、标量与向量字段，单击索引名再查看索引类型和构建进度。
3. 在 **浏览** 按条件查看点或实体，每页 25 条。单击 ID 获取格式化元数据。Qdrant 仅请求 payload，Milvus 仅请求已声明的主键和非向量字段。列表和详情都不请求原始向量。Milvus 动态扩展字段不在当前投影中。
4. 在 **相似检索** 选择字段，输入与该字段使用相同模型生成的数值数组，设置 Top K 和可选过滤条件。检索结果只获取一次，每 25 条在本地翻页。切换集合、连接失效或点击刷新结构会清除检索输入。

用四维余弦测试集合时，可输入 `[1, 0, 0, 0]`。将 Top K 设为 3，按 `tag` 筛选到 `alpha`。

**Qdrant** 使用 [Filter 对象](https://qdrant.tech/documentation/search/filtering/)，支持 `must`、`should`、`must_not` 和 `min_should` 条件。

```json
{"must":[{"key":"tag","match":{"value":"alpha"}}]}
```

**Milvus** 使用 [实体查询的布尔表达式](https://milvus.io/api-reference/restful/v2.6.x/v2/Vector%20%28v2%29/Query.md)。

```text
tag == "alpha"
```

界面保留服务端分数和排序。余弦、点积和内积分数越大越相似，欧氏距离、L2 或曼哈顿距离越小越相似。跨模型或跨度量的分数不能直接比较。参见 [Qdrant 搜索](https://qdrant.tech/documentation/search/search/) 与 [Milvus 度量说明](https://milvus.io/docs/metric.md)。

## 读取范围与资源控制

- 只接受内部健康检查 `validate` 和 `nativeRead`。固定操作为 `collections`、`describe`、`browse`、`search`、`detail`，Milvus 另支持 `index`。向量与过滤条件单独放入本次请求参数，SQL 字段仅含操作名。专用工作区不写入 SQL 历史或恢复草稿，错误提示不回显远端响应正文。
- Qdrant 使用[集合信息](https://api.qdrant.tech/api-reference/collections/get-collection)、[点列表](https://api.qdrant.tech/api-reference/points/scroll-points)、[按 ID 取点](https://api.qdrant.tech/api-reference/points/get-points)和[点查询](https://api.qdrant.tech/api-reference/search/query-points)。翻页直接使用服务器的 `next_page_offset`，数字 ID 保留完整的 uint64 精度，也支持 UUID。
- Milvus 使用 [集合描述](https://milvus.io/api-reference/restful/v2.6.x/v2/Collection%20%28v2%29/Describe.md)、[索引描述](https://milvus.io/api-reference/restful/v2.6.x/v2/Index%20%28v2%29/Describe.md)、实体查询、[按主键取实体](https://milvus.io/api-reference/restful/v2.6.x/v2/Vector%20%28v2%29/Get.md)及[向量检索](https://milvus.io/api-reference/restful/v2.6.x/v2/Vector%20%28v2%29/Search.md)。支持 Int64 与 VarChar 主键。偏移和页长之和需小于 16,384，达到窗口上限时提示缩小范围。未加载的集合或尚未就绪的索引需要由管理员处理，工作区不会自动加载或创建。
- 查询前复核字段、维数及已知度量。支持 1 至 32,768 维的单精度数值和科学计数法。接受负零和舍入后仍非零的极小值，例如 `1e-45`。超出单精度范围的值或会被舍入为零的非零输入（如 `1e-400`）会被拒绝。余弦检索拒绝全零向量。Top K 支持 1 到 100。可查看稀疏、多向量等字段的结构，当前不提供这些字段的检索。
- 每次 REST 请求限时 10 秒，响应体最多 2 MiB，另有层级、条目和页面预算。过滤条件最多 8 KiB。单条元数据超过 8 KiB 时，列表改为提示查看详情。详情原文上限 256 KiB，格式化后上限 512 KiB。超限时明确报错。
- 列表与详情是独立读取，翻页间数据可能变化。取消会中断正在执行的请求。停用页签时取消读取，过期后重新连接不会重放上一条检索。客户端不跟随 HTTP 重定向，不提供建库、建索引、写入、删除或自定义 REST 请求入口。

## 验证记录

`go test ./internal/dbnative -run '^Test(Vector|Milvus|Qdrant)'` 覆盖 TLS 与认证、命名及无名向量、UUID、精确整数主键、索引、Milvus 末页窗口、维数与度量变化、非法操作、取消、重定向、超限和错误正文隐藏。

在 `frontend` 下运行 `node --experimental-strip-types --test test/database-vector.test.mjs` 验证集合切换、详情、过滤、Top K 本地分页、取消、断开和过期重连。

本次使用 Kiri 启动 Qdrant 1.21.0（API Key）和 Milvus 2.6.28（内嵌 etcd、默认数据库、匿名）。`TestDatabaseVectorServer` 在本机与 WSS Agent 两条路径均通过，覆盖集合和索引读取、两页浏览、过滤后的相似检索、首条分数、详情和只读拒绝。

复验前使用隔离环境预建 `ws_documents`，以四维 COSINE 配置向量。Qdrant 使用无名向量并创建 `tag` 的 keyword 索引。Milvus 使用手动 Int64 主键 `id`、`embedding` 向量、`tag` 字符串，预先完成索引构建与加载。

| ID | 向量 | tag |
| --- | --- | --- |
| 1 | `[1,0,0,0]` | alpha |
| 2 | `[0,1,0,0]` | beta |
| 3 | `[0,0,1,0]` | alpha |

分别将测试连接作为 JSON 通过环境变量 `WORK_STUDIO_DATABASE_TEST` 提供，字段包括 `Engine`、`Host`、`Port` 和可选凭据，`Probe` 可覆盖测试集合名称。运行 `go test ./internal/studio -run '^TestDatabaseVectorServer$' -count=1 -v`。测试只读取已有测试集合，不负责创建、加载或删除数据。
