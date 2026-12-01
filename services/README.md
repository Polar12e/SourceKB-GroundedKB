# services（骨架）

Go 服务边界：

| 服务 | 职责 | 状态 |
|---|---|---|
| `gateway` | HTTP API、反代、request ID 追踪 | 骨架 + `/search` `/ask` 反代 + 全路径 `X-Request-ID` |
| `ingest` | 上传、任务状态、幂等、索引入库 | 骨架（`/healthz`） |
| `agent` | 多工具编排、超时、校验兜底、结构化 trace | `/ask` 抽取式 / 多工具 LLM（`search_knowledge_base` / `read_page` / `calc`）+ 拒答/冲突 |
| `model-gateway` | provider 路由、模型锁控、超时 | `/v1/chat/completions`（DeepSeek，默认关闭） |

当前为可运行切片：gateway → agent（多工具）→ retrieval（`/search` + `/read`）；model-gateway 默认关闭；ingest 仍只有健康检查，后续按单 Postgres 路线演进。

第一版优先：

1. `gateway` + `retrieval` 联调；
2. `ingest` 单文档入库；
3. `agent` 只支持 search/read 两个工具。

先保持模块化单体，不提前拆微服务。
