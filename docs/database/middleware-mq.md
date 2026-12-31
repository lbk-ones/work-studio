# Kafka 与 RocketMQ 只读诊断

在 **中间件** 工作区新建连接，选择本机或可访问目标的 Agent。打开后先查看概览，再从主题列表进入分区或路由详情。列表支持关键字筛选与翻页，刷新时重新查询。连接不会启动消费者、定时轮询或自动发现其他目标。

| 项目 | Apache Kafka | Apache RocketMQ |
| --- | --- | --- |
| 目标 | 一个允许访问的 Broker，默认端口 9092 | 一个 NameServer，默认端口 9876 |
| 认证 | 匿名或 TLS 下的 SASL/PLAIN，用户名与密码需同时填写 | 匿名，可启用 TLS。暂不支持 ACL 签名 |
| 验证 | 协商 API 版本并只读查询节点 | 查询 NameServer 的集群信息 |
| 最低协议要求 | Metadata v4，使用账号时还需要 SASLHandshake v1 及 SASLAuthenticate | 支持 JSON 编码的 RemotingCommand |
| 实测版本 | 3.9.1 | 5.3.2 |

TLS 检查执行端连接的目标主机名及证书。WSS 只负责桌面端与 Agent 之间的通信。Kafka 会拒绝在未验证 TLS 的连接上发送密码。用户需要有读取相应主题、消费组或集群的权限。服务端未返回的指标保留空值。

## 可以查看哪些数据

| 视图 | 内容与范围 |
| --- | --- |
| Kafka 概览、节点 | 目标地址、集群 ID、控制器 ID、节点数、传输方式、协商的 Metadata 版本，以及各节点通告的主机、端口与机架。协议版本并非服务端软件版本 |
| Kafka 主题 | 可见主题、分区数、副本同步不足的分区数、无可用 Leader 或带错误的分区数、内部主题标记和错误码 |
| Kafka 分区 | 按分区编号显示 Leader、Leader Epoch、副本、同步副本 ISR、离线副本及错误码。旧协议可能缺少 Epoch 或离线副本 |
| Kafka 消费组 | 只列出所连 Broker 协调且当前账号可见的组。显示协议、状态和类型，旧版 ListGroups 可能缺少后两项。空列表不能证明其他 Broker 也没有消费组 |
| RocketMQ 概览、节点 | 所连 NameServer 的集群数、Broker 组数与节点数，以及节点地址、Broker ID 和可用区。地址只供查看 |
| RocketMQ 主题、路由 | 先返回主题名，选中后按 Broker 展示读写队列数、路由权限位、主题标记和 ID 为 0 的节点地址。路由权限位不能代表当前用户的授权，也不能证明节点可达 |

## 只读与资源边界

- 适配器只接受内部健康检查 `validate` 和 `nativeRead`。`SQL` 是固定操作名 `summary`、`brokers`、`topics`、`topic` 或 Kafka 的 `groups`。`Table` 只在 `topic` 时使用。拒绝普通 SQL、任意脚本和批量参数。
- Kafka 只使用 [协议定义中的元数据、列组及认证请求](https://kafka.apache.org/41/design/protocol/)。按 [MetadataRequest 定义](https://github.com/apache/kafka/blob/trunk/clients/src/main/resources/common/message/MetadataRequest.json)，概览与节点请求使用空主题数组，列表使用空指针，详情指定单个名称。所有元数据请求均显式禁用自动创建，旧协议无法禁用时直接拒绝。不会加入消费组、读取消息、提交位点或发布消息。
- RocketMQ 仅发送 [NameServer 请求码](https://github.com/apache/rocketmq/blob/rocketmq-all-5.3.2/remoting/src/main/java/org/apache/rocketmq/remoting/protocol/RequestCode.java) 中的 106 集群查询、206 主题列表和 105 主题路由。[路由请求](https://github.com/apache/rocketmq/blob/rocketmq-all-5.3.2/namesrv/src/main/java/org/apache/rocketmq/namesrv/processor/ClientRequestProcessor.java) 要求标准 JSON。集群响应可兼容旧版 FastJSON 的无引号数字键。不会向 Broker 发起请求。
- 仅复用已配置节点的连接，每次实际拨号都检查目标授权。连接超时 5 秒，单次网络操作最多 20 秒，遵循更短的上层超时。取消、超时或错误帧会关闭套接字，不自动重放请求。
- 单个元数据响应至多 4 MiB，Kafka 消费组为 1 MiB，认证和版本协商各 64 KiB。RocketMQ 响应头至多 64 KiB，正文还限制层级、字段和条目规模。超过上限会明确报错，不显示部分数据冒充完整结果。
- 这两个协议的列表需要读取本次完整元数据，再在执行端过滤、排序及切页。主题搜索只匹配名称。按偏移和页长返回，`More` 表示仍有后续匹配项，不保留结果游标。跨页期间新增或移除的对象可能影响排序。超大集群可直接通过精确主题请求读取单个路由或分区集合。

## 验证记录

`go test ./internal/dbnative -run '^Test(MQ|Kafka|RocketMQ)'` 覆盖本地模拟协议、TLS 与 SASL/PLAIN 成功和失败、敏感信息隐藏、拒绝旧版自动建主题风险、目标授权、取消、关闭、异常帧、FastJSON 兼容和分页。

`TestDatabaseMQServer` 只读取明确提供的隔离测试环境。使用 Kiri 启动 Kafka 3.9.1 和 RocketMQ 5.3.2，预建空主题 `ws_mq_test`，分别配置 3 个分区和 3 个读写队列。两者均在本机与 WSS Agent 路径通过连接验证、概览、节点、主题过滤、详情及只读拒绝检查。Kafka 还验证了分区翻页和消费组范围提示。

复验时为每个隔离实例分别设置环境变量 `WORK_STUDIO_DATABASE_TEST`，内容为包含 `Engine`、`Host`、`Port` 的 JSON 对象。`Engine` 使用 `kafka` 或 `rocketmq`，可通过 `Probe` 指定同样配置的测试主题。执行 `go test ./internal/studio -run '^TestDatabaseMQServer$' -count=1 -v`。测试不会创建或删除主题，也无需写入消息。
