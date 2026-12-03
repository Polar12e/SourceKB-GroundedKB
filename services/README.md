# services

每个 `cmd/*/main.go` 装配依赖、读取环境和注册 HTTP 路由。Go 业务实现位于 `internal/`。

| 进程入口 | 业务代码 | 职责 |
|---|---|---|
| [gateway](gateway/cmd/gateway/main.go) | [HTTP proxy](../internal/platform/proxy/) | 验证知识库令牌，转发文档、检索和问答请求，传递请求 ID |
| [ingest](ingest/cmd/ingest/main.go) | [上传接口](../internal/ingest/handler.go) · [后台处理](../internal/ingest/worker.go) · [原文预览](../internal/ingest/source.go) | 校验知识库访问权限，处理上传、入库任务、原文件和引用预览 |
| [agent](agent/cmd/agent/main.go) | [agent](../internal/agent/) | 在调用者所属库内检索和读页，执行引用校验、抽取式回退和追踪 |
| [model-gateway](model-gateway/cmd/model-gateway/main.go) | [modelgateway](../internal/modelgateway/) | 上游模型配置和聊天请求代理 |

使用 `make run-local` 联调问答链路，或通过 [Compose](../deploy/README.md) 运行入库与在线检索。

三个 Go 业务入口复用 [知识库授权中间件](../internal/platform/kbscope/access.go)。Agent 只把知识库令牌传给 Retrieval。 [令牌配置](../deploy/README.md#知识库访问范围)
