# 用 Kiri 复验数据库

本轮新增 11 种数据库和 4 种中间件，均使用 Kiri 启动临时实例。工作台本身连接已部署的服务，打开面板不触发拉镜像或启动容器。下面的命令用于开发测试。所有写入、恢复和清理用例都应指向可以整体丢弃的测试库。

## 运行一个完整示例

在装有 Kiri、Go 1.26 和前端构建产物的工作区根目录打开 PowerShell 7。以下脚本使用随机容器名和回环端口，不修改已保存的工作区连接。运行 `TestNativeDatabase` 时会对新实例写入并删除临时键。检查输出包含本机和 WSS 两个分支的 `PASS`，结束时核对 ID 与标签，仅清理这个实例。

```powershell
$name = 'ws-valkey-' + [Guid]::NewGuid().ToString('N')
$previous = $env:WORK_STUDIO_DATABASE_TEST
$id = kiri run -d --name $name --label "workstudio.fixture=$name" -p 127.0.0.1::6379 valkey/valkey:8.1-alpine
if ($LASTEXITCODE -ne 0 -or $id -notmatch '^[0-9a-f]{64}$') { throw '容器启动失败' }
try {
    $ready = $false
    for ($i = 0; $i -lt 60; $i++) {
        if ((kiri exec $id valkey-cli ping) -eq 'PONG') { $ready = $true; break }
        Start-Sleep -Milliseconds 250
    }
    if (!$ready) { throw '等待服务就绪超时' }
    $info = (kiri inspect $id | ConvertFrom-Json)[0]
    $port = $info.NetworkSettings.Ports.'6379/tcp'[0]
    if ($port.HostIp -ne '127.0.0.1') { throw '端口未绑定到本机回环地址' }
    $env:WORK_STUDIO_DATABASE_TEST = @{
        engine='valkey'; host='127.0.0.1'; port=[int]$port.HostPort; database='0'
    } | ConvertTo-Json -Compress
    go test -count=1 -timeout 5m -v -run '^TestNativeDatabase$' ./internal/studio
    if ($LASTEXITCODE) { throw 'Valkey 测试失败' }
} finally {
    $env:WORK_STUDIO_DATABASE_TEST = $previous
    $owned = (kiri inspect $id | ConvertFrom-Json)[0]
    if ($owned.Id -eq $id -and $owned.Config.Labels.'workstudio.fixture' -eq $name) {
        kiri rm -f -v $id
    }
}
```

## 更换目标

使用单独的测试网络，只有需要外部访问的服务绑定 `127.0.0.1::容器端口`。以 `kiri port 容器名` 的结果为准。内部协作的 FE / BE 或 NameServer / Broker 必须能在测试网络中互通。每套实例单独初始化、核对产品及版本，服务就绪后再测试。无认证或明文配置仅限隔离测试。

| 目标和引擎 ID | 本轮测试镜像 | 初始化条件 | 集成用例 |
| --- | --- | --- | --- |
| Valkey `valkey` | `valkey/valkey:8.1-alpine` | 6379，库 0 | `TestNativeDatabase` |
| OpenSearch `opensearch` | `opensearchproject/opensearch:2.19.3` | 单节点，9200，测试环境可建删索引 | `TestNativeDatabase`、`TestNativeCreateObject` |
| CockroachDB `cockroachdb` | `cockroachdb/cockroach:v25.4.0` | 单节点，26257，独立可写测试库 | `TestDatabaseNewSQLLocal`、`TestDatabaseServer`、`TestDatabaseInspectionSession` |
| SelectDB `selectdb` | `selectdb/selectdb.fe-ubuntu:2.1.6` 和 `selectdb/selectdb.be-ubuntu:2.1.6` | FE 查询端口 9030，BE 已加入并可用。参阅[容器限制](phase-2.md) | 同上 |
| TDengine `tdengine` | `tdengine/tdengine:3.3.6.13` | taosAdapter 6041，已创建测试库 | `TestDatabaseTimeSeriesServer` |
| Apache IoTDB `iotdb` | `apache/iotdb:2.0.12-standalone` | DataNode 6667，容器内设 `-e dn_rpc_address=0.0.0.0`，宿主机端口仅绑定回环，预建表模型测试库 | `TestDatabaseTimeSeriesServer` |
| Kafka `kafka` | `apache/kafka:3.9.1` | KRaft 单节点，3 分区空主题 `ws_mq_test` | `TestDatabaseMQServer` |
| RocketMQ `rocketmq` | `apache/rocketmq:5.3.2` | NameServer 与 Broker 各一，3 读写队列的同名空主题 | `TestDatabaseMQServer` |
| Nacos `nacos` | `nacos/nacos-server:v3.1.1` | 3.x 管理接口，`public` + `DEFAULT_GROUP` 配置、服务和一个静态实例 | `TestDatabaseHTTPMiddlewareServer` |
| RabbitMQ `rabbitmq` | `rabbitmq:4.2-management` | 管理 HTTP 接口 15672，`/` 虚拟主机、队列及交换器 | `TestDatabaseHTTPMiddlewareServer` |
| Qdrant `qdrant` | `qdrant/qdrant:v1.21.0` | REST 6333，API Key 和[测试集合](vector.md#验证记录) | `TestDatabaseVectorServer` |
| Milvus `milvus` | `milvusdb/milvus:v2.6.28` | 19530，单节点，内嵌 etcd 和本地存储。若指定 `ETCD_CONFIG_PATH` 需事先挂载相应的 etcd 配置文件。加载[测试集合](vector.md#验证记录) | `TestDatabaseVectorServer` |
| Neo4j `neo4j` | `neo4j:5.26.35-community` | HTTP 7474，Query API v2 与[三节点测试图](graph.md#复验) | `TestDatabaseGraphServer` |
| 瀚高 `highgo` | `qiuchenjun/hgdb-ee:6.0.4.2` | 5866，独立测试库和 PostgreSQL 兼容模式 | `TestDatabaseVendorServer`、`TestDatabaseHighGoNative`、`TestDatabaseMetadata` |
| 崖山 `yashandb` | `yasdb/yashandb:23.4.7.100` | 1688，单机，使用能在自己的模式建表、视图、索引和触发器的非 SYS 账号 | `TestDatabaseVendorServer`、`TestDatabaseMetadata` |

镜像标签用于记录验证环境，不代表生产发行渠道。厂商 JDBC 通过驱动清单校验，镜像和 JDBC 授权分别处理。瀚高使用第三方打包的测试镜像。本次两款厂商库均置于独立的内部网络，使用临时口令，没有导入实际业务数据。团队环境请从授权来源选择符合本单位要求的镜像。

## 测试参数

- 单实例测试通过 `WORK_STUDIO_DATABASE_TEST` 接收 JSON。必要字段为 `engine`、`host`、`port`，按需加 `database`、`user`、`password`、`ssl`、`trustedCertificate` 和 `driverId`。不要将凭据写进仓库、启动参数、文档或共享日志。在当前进程中临时设置，结束后还原。
- 需要 JDBC 时，先确认测试进程可运行 `java` 和 `javac`。离线环境可令 `WORK_STUDIO_DATABASE_TEST_CACHE` 指向按 SHA-256 命名的 JAR 目录。可选驱动和校验见[驱动说明](drivers.md)。
- 从项目根目录运行 `go test -count=1 -timeout 10m -v ./internal/studio -run '^TestDatabaseVendorServer$'`，将用例名换成表中相应项。核对目标引擎与 `PASS` 分支，缺少参数或引擎不匹配会跳过。`-race` 另需启用 CGO 和相应的 C 工具链。
- `WORK_STUDIO_DATABASE_E2E=1` 启用独立的本机和 Agent JDBC 场景。`WORK_STUDIO_DATABASE_IDLE=1` 增加约一分钟空闲回收与回滚检查。迁移、项目环境及中间件的其它参数分别见[迁移](migration.md)、[环境与发布](phase-4.md)、[消息队列](middleware-mq.md)和[HTTP 管理接口](middleware-http.md)。
