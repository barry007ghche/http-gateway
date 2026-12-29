# HTTP Gateway 本地评审

本次只实现 HTTP Gateway。建议从 [进程入口](cmd/http-gateway/main.go)、[认证与请求链](internal/gateway/http.go)、[字段绑定](internal/gateway/bind.go) 和 [RPC 映射](internal/gateway/dispatch.go) 开始评审。详细设计见 [专题四](../04-HTTP-Gateway详细设计.md)。

## 目录与依赖

| 路径 | 说明 |
|---|---|
| ../gouqi-idl | [OpenAPI](../gouqi-idl/openapi/gateway.json) 和 [网关联调 PB](../gouqi-idl/proto/rpc/gateway/v1/gateway.proto) |
| ../gouqi-proto-go | Kitex v0.15.2 生成的 Go 包，无业务处理器 |
| ../go.work | 本地工作区，将占位依赖 v0.0.0 解析到相邻生成仓。发布前升级到实际私有模块标签 |
| internal/gateway | 请求链、认证、业务错误转换、强类型调用、操作策略、单元测试 |
| internal/discovery | 按前缀获取 etcd 快照，Watch 变更，按服务分别轮询实例 |
| tests/fixture | 测试专用 Kitex 进程，在不同端口模拟三个服务，独立于网关镜像 |
| deploy/local | Compose、测试策略和只复制 Linux 二进制的镜像定义 |

三个目录按未来仓库边界组织，尚未向 GitHub 发布。模块组织名 github.com/gouqi 是本地占位。Windows 本机使用 Go 1.24.11、Python 3.14、PowerShell 7、Docker Desktop Linux 引擎。首次执行需要下载依赖与 etcd 镜像。无需安装 Python 第三方依赖。

## 复测

在 gouqi-server 目录执行以下命令。完整脚本会重建本项目的测试容器，重置模拟数据，暂停测试 etcd 约 17 秒并重启测试网关，最后保留三个容器供手工验证。使用 18080、19090、19900 和临时 18443 回环端口。请勿在共用环境中执行。

```powershell
./test-local.ps1
```

单独执行以下命令可快速检查本地逻辑，或查看运行状态。

```powershell
go test -count=1 -cover ./...
go vet ./...
docker compose -f deploy/local/compose.yaml ps
docker compose -f deploy/local/compose.yaml logs --tail 20 gateway
Invoke-WebRequest http://127.0.0.1:19090/readyz
```

结束联调时执行 `docker compose -f deploy/local/compose.yaml down`。更新网关后二进制需要重新编译，仅运行 compose build 不会编译 Go。全量脚本包括路由生成、编译、单测、vet、集成测试和独立 TLS 测试。

### 手工登录与进房

当前模拟器只支持单测试账号和一个待使用的 challenge。验证码固定为 123456，不发送真实短信。下列命令不输出令牌。

```powershell
$api = 'http://127.0.0.1:18080/v1'
$challenge = Invoke-RestMethod "$api/auth/challenges" -Method Post -ContentType application/json -Body '{"phone":"13800000000","purpose":"login"}'
$body = @{challengeId=$challenge.data.challengeId;code='123456'} | ConvertTo-Json
$session = Invoke-RestMethod "$api/auth/login" -Method Post -ContentType application/json -Body $body
$headers = @{Authorization="Bearer $($session.data.accessToken)"}
Invoke-RestMethod "$api/users/me" -Headers $headers
$headers['Idempotency-Key'] = [guid]::NewGuid().ToString()
Invoke-RestMethod "$api/rooms/42/join" -Method Post -Headers $headers -ContentType application/json -Body '{}'
```

## 认证、配置和日志

- PUBLIC 仅有验证码、注册、登录。REFRESH 单独验证刷新凭据。其余七个操作必须通过 Account.ValidateSession，网关不缓存登录结果。已有会话请求只把可信身份写入 RPC 元数据。媒体票据和点歌等写请求要求 Idempotency-Key。
- 命令入口默认在 127.0.0.1:8080 启用 TLS，通过 TLS_CERT、TLS_KEY 指向 PEM 文件。LOCAL_HTTP=1 只用于隔离联调。LISTEN、ADMIN、ETCD_ENDPOINTS 可覆盖地址。管理监听器提供 /livez、/readyz、/metrics。就绪表示当前目录存在 Account 实例，并非主动 RPC 健康探测。
- POLICY_FILE 可选。启动时拒绝无效配置，每秒检查变化。版本只增不减，rules 是完整覆盖表，省略的操作恢复默认值。示例见 [limits.json](deploy/local/policy/limits.json)。运行中可用 docker compose cp 将更高版本的文件复制进 gateway:/policy/limits.json。重建后恢复镜像内的初始配置。
- HTTP 日志记录 requestId、operationId（op）、认证模式、HTTP 状态及耗时。通过响应头 X-Request-Id 查找。应用不记录原始请求、令牌、验证码或响应体。框架自身会打印连接错误。Hertz 协议解析阶段的拒绝（例如 413）可能在业务处理器之前返回，不保证有统一 JSON 错误。
- 本地 etcd 使用 /gouqi/local/instances/{service}/{instance}，值为 host:port。每 5 秒重取快照，期间用 Watch 更新。15 秒未确认后拒绝选址。仅供本地联调。正式环境还需对接服务就绪与排空元数据、私有凭据和内部 TLS。

## 对照设计验收

| 场景 | 自动化验证 |
|---|---|
| G01–G03 | 公开接口跳过已有会话校验、伪造身份被拒绝、进房只调用一次网关校验、检查真实下游计数 |
| G04–G05 | 模拟并发验证码消费、旧设备会话失效、刷新轮换与原代次保留 |
| G06–G08 | 超时和无可用目录时拒绝访问，重复认证头、歧义路径、体积上限、路由及配置负向用例 |
| G09–G10 | 动态限额、撤销并替换 Room 地址、暂停和恢复 etcd |
| G11 | 模拟写入后应答超时，原键重试及内容冲突。最终幂等性仍由真实 Room 负责 |
| G12 | 追加未知 PB 字段解码单测及响应白名单验证，尚未实施两个正式发布版本的滚动互通 |
| G13 | 写请求未完成时 SIGTERM，验证返回原定超时、重新启动、抽查敏感样本不出现在日志中 |
| HTTPS | 独立临时容器和临时自签证书，客户端校验证书及回环地址，未认证请求返回 401 |

## 评审范围

本地合约将三个服务中网关需要的方法收敛到一份 PB，采用独立的服务定义。尚未冻结真实服务包名，后续拆分包需协调 gRPC 方法路径。HTTP 操作表与请求字段白名单从 OpenAPI 生成，当前扁平请求由严格 JSON 解析器校验，业务约束及输出映射人工维护。没有实现通用 OpenAPI Schema 引擎。

已实现进程内限流和基础计数。跨实例短信预算、真实令牌管理、持久化、分布式追踪、生产密钥、负载测试和 GitHub 发布流程不在本次联调中。测试控制端口 19900 仅限本机，不能对外开放。
