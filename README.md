# GroundedKB 高保真知识库

GroundedKB 是可自部署的企业文档知识库，首批场景是财报披露与内部政策查证。上传 PDF、Markdown 或文本后，可以检索和问答，再沿引用核对原文页码、行区间与数值依据。证据不足时系统会拒答，检索、引用和拒答都纳入回归评测。

Go 负责 API、异步入库和 Agent 编排，Python 负责解析与检索，在线数据存储在 PostgreSQL。知识库管理与入库流程的设计参考见 [架构文档](docs/architecture.md#知识库产品边界)。

财报查询与跨期计算可选用[事实执行层与本地实测](docs/fact-execution.md)，通过只读索引和原文复核执行模型提交的受限计划。

年报数值核验可用 `make demo-fact` 离线演示。参见[事实执行轻量版设计与演示](docs/fact-lite.md)。

## 快速开始

需要 Go、Python 3.14 和 Make。可以先用仓库内的合成语料体验 `/search` 与 `/ask`。

```bash
make py-install
RETRIEVAL_CORPUS=eval/fixtures/enterprise_v2_pages.jsonl \
RETRIEVAL_MANIFEST=eval/fixtures/enterprise_v2_documents.json \
make run-local
```

另开终端请求本地 Gateway。

```bash
curl -fsS http://127.0.0.1:8080/healthz

curl -fsS http://127.0.0.1:8080/search \
  -H 'content-type: application/json' \
  -d '{"query":"出差住宿上限","top_k":3}'

curl -fsS http://127.0.0.1:8080/ask \
  -H 'content-type: application/json' \
  -d '{"question":"2025年营业收入是多少千元？","filters":{"company":"ENT.SZ","year":"2025"}}'
```

`make run-local` 启动 retrieval、model-gateway、agent 和 gateway，并读取已有的 `.env`。默认语料是 `data/private/corpus/pages.jsonl`。LLM 配置见 [环境变量示例](.env.example)，开发栈日志写入 `.tools/`。

上传、原文浏览和真实向量检索使用 Compose。语义编排启用本地 E5 Embedding API、pgvector HNSW、BM25 融合和规则重排。服务端按令牌绑定的知识库限制检索、问答和原文访问。 [Compose 部署说明](deploy/README.md) · [知识库访问范围](deploy/README.md#知识库访问范围)

## 项目结构

| 目录 | 职责 |
|---|---|
| [`services/`](services/README.md) | Go 可执行程序入口，负责环境配置、依赖装配与 HTTP 路由 |
| [`internal/`](docs/architecture.md#代码边界) | Go 业务逻辑和基础设施，包含入库、Agent、模型代理、PostgreSQL 和 HTTP 公共组件 |
| [`workers/`](workers/README.md) | Python parser、retrieval 与 embedding 服务 |
| [`core/`](core/README.md) | Python 共享文本、分块、语料、元数据、词表与配置 |
| [`config/`](config/README.md) · [`domains/`](domains/) | 检索参数、财务与政策词表 |
| [`contracts/`](contracts/README.md) · [`data/`](data/README.md) | API 契约、样例和语料清单 |
| [`deploy/`](deploy/README.md) · [`scripts/`](scripts/) | Compose、镜像、本地进程启动与数据导入 |
| [`tests/`](tests/README.md) · [`eval/`](eval/README.md) | 系统接口验证，以及检索与问答质量评测 |

### 按功能找代码

- **上传到证据入库**从上传接口入队，由后台 worker 调用 Python Parser，保存页和分块。Retrieval 自动发布新快照，文档返回 `ready` 且 `index_status=visible` 后即可检索。 [上传入口](internal/ingest/handler.go) · [后台处理](internal/ingest/worker.go) · [原文预览](internal/ingest/source.go)
- **召回与排序**从 [retrieval HTTP 入口](workers/retrieval/app.py) 进入。在线语义模式在 [pgvector 通路](workers/retrieval/pg_vector.py) 里回填向量、查询 HNSW 并融合词法候选。
- **作答、拒答和引用**从 [Go Agent](internal/agent/answer.go) 进入，调用 [工具循环](internal/agent/llm.go)，再执行 [数值和证据规则](internal/agent/grounding.go)。

## 开发验证

```bash
make test-all        # Go、Python 和契约校验
make test-system     # 独立进程栈，使用合成 fixture 验证接口
make test-ingest     # 临时 PostgreSQL 容器，实测崩溃恢复、索引刷新与重试
make compose-config  # 校验基础及语义编排
make eval-ask-v2     # 合成政策和财报样例的 /ask 质量评测
```

黑盒和评测生成的报告写入 `eval-results/`。跨文档 40 题、在线 pgvector 和 LLM 复现步骤见 [评测说明](eval/README.md)。

## 文档

- [当前架构](docs/architecture.md) 记录运行模式、服务职责和关键数据流。
- [结算报告](docs/milestone-settlement-2026-12.md) 记录 M0–M2、P1.1 语义检索、引用校验复测和双库隔离验收。
- [架构与流程图](docs/flowcharts.md) 与 [图表浏览页](docs/diagrams/index.html) 展示系统启动、运行时序、入库恢复、检索重排与验证全链路。
- [事实执行层说明](docs/fact-lite.md)、[跨文档审计](docs/crossdoc-architecture-audit.md) 与 [技术交接与面试指南](INTERVIEW_HANDOVER.md) 记录最新年报核验与评测口径。
