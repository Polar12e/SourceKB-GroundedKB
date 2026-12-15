# GroundedKB 架构

GroundedKB 的主链路从文档原页生成可定位的分块，经检索和工具调用形成答案。Go 装配服务和管理请求，Python 处理文档与检索，PostgreSQL 保存在线文档、向量、任务和追踪。

## 知识库产品边界

WeKnora 将文档、分块和检索配置组织在知识库资源下，上传与异步入库设有各自的处理边界。GroundedKB 可以沿用这一组织方式，把「选择资料范围 → 上传并查看进度 → 检索问答 → 回到原文」作为主要使用流程。财报和政策是首批资料，证据定位、计算溯源和拒答是问答验收重点。 [WeKnora 产品对象](https://github.com/Tencent/WeKnora/blob/main/website-docs/01-getting-started/01-introduction.md) · [WeKnora 入库流程](https://github.com/Tencent/WeKnora/blob/main/website-docs/02-architecture/03-document-pipeline.md)

| 设计问题 | 本项目的落点 |
|---|---|
| 文档上传和处理怎么组织 | 上传接口、后台处理和原文预览在 `internal/ingest/` 各有入口，数据库访问集中于 `internal/store/`。 |
| 资料范围怎么管理 | 文档归属一个知识库。服务端从令牌解析知识库和写权限，并统一约束检索、Agent 工具、读页和原文访问。 |
| 用户怎样确认文档可问 | 列表与详情同时返回 `status` 和 `index_status`。只有 `ready` 且 `visible` 表示当前版本已进入检索快照。 |
| 第一个用户界面放什么 | 围绕资料列表、上传进度、带引用问答和原文核对组织界面。原文件和页行预览已有独立路由。 |

## 运行模式

| 模式 | 入口 | 数据与检索 |
|---|---|---|
| 本地开发 | `make run-local` | 读取页级 JSONL 和 manifest，默认使用 `expanded` |
| 在线基础栈 | `deploy/compose.yaml` | PostgreSQL、上传、解析、检索和问答 |
| 在线语义栈 | 基础编排叠加 `deploy/compose.semantic.yaml` | 本地 E5 向量 API、pgvector HNSW、BM25 融合与规则重排 |
| 黑盒测试与问答评测 | `make test-system`、`make eval-ask-v2` | 独立端口。测试使用合成 fixture，语义评测可以显式连接与评测语料一致的数据库 |

[部署与端口](../deploy/README.md) · [评测与报告](../eval/README.md)

## 服务职责

| 组件 | 实现 | 职责 |
|---|---|---|
| Gateway | [Go 入口](../services/gateway/cmd/gateway/main.go) | 转发 `/documents`、`/search`、`/ask`，传递请求 ID |
| Ingest | [上传接口](../internal/ingest/handler.go) · [后台处理](../internal/ingest/worker.go) · [原文预览](../internal/ingest/source.go) | 上传、重复检查、任务恢复、解析、入库与原文查证 |
| Parser | [Python API](../workers/parser/app.py) | 抽取 PDF、Markdown、文本的页内容与行锚，生成页内分块 |
| Retrieval | [Python API](../workers/retrieval/app.py) | 加载语料及分块，提供 `/search`、`/read` 和 `/reload` |
| Embedding | [Python API](../workers/embedding/api.py) | 提供本地 `multilingual-e5-small` 的 `/v1/embeddings` |
| Agent | [Go handler](../internal/agent/answer.go) | 首轮检索、工具循环、证据校验和回退，记录追踪 |
| Model Gateway | [Go handler](../internal/modelgateway/handler.go) | 管理上游模型配置并转发聊天请求 |

## 代码边界

- `services/*/cmd/*/main.go` 负责进程入口、环境配置和依赖装配。业务实现按服务放在 `internal/`，HTTP 公共库在 `internal/platform/`，数据库代码和 SQL 在 `internal/store/`。
- `workers/` 放 Python 服务入口和各自实现。解析、检索、导入和评测共用 `core/retrieval/` 中的分块、语料、元数据和配置代码。
- `config/retrieval.yaml` 保存切块和排序参数。垂直领域词表属于 `domains/finance/` 和 `domains/policy/`。
- `deploy/` 放 Compose 和镜像描述。开发、黑盒测试和问答评测的本地进程由 [共同启动器](../scripts/local_stack.py) 管理，分别使用自己的环境和端口。
- `contracts/` 是对外数据形状的来源。`tests/e2e/` 验证 HTTP 行为，`eval/` 衡量检索和问答质量。

## 入库与热重载

```text
POST /documents → Gateway → Ingest → Parser
                             ↓
                 PostgreSQL 保存文档、页、分块
                             ↓
                  Retrieval 批量读取待发布版本
                             ↓
               补向量 → 更新检索快照
```

Ingest 在同一事务写入 `ingest_jobs` 和 `documents`，内存信号只用于唤醒。后台任务用 `FOR UPDATE SKIP LOCKED` 领取工作，处理期间不持有领取事务。进程重启后重新解析排队任务和租约过期的中间状态任务。写入受当前任务 ID、尝试序号、知识库和文件摘要约束，避免旧任务覆盖新版本。Parser 按文档类型选择按页行切分或按章节条款切分，并保留分块原文、页内行区间、字符位置和可用的 PDF 边界框。稳定的 `chunk_id` 连接词法候选、向量和证据锚。用于索引的 `index_text` 可以补入章节路径。

在线语义模式使用 PostgreSQL 已保存的分块。热重载期间按模型标识和内容摘要补齐缺失或变更的向量，再切换检索快照。[快照发布器](../workers/retrieval/publication.py)合并待处理版本，检查文档分块，切换成功后按任务 ID 和文档更新时间确认可见性。构建失败时保留旧快照并自动重试。 [入库完成流程](../internal/ingest/worker.go) · [向量回填](../workers/retrieval/pg_vector.py)

## 检索与问答

```text
POST /search → Gateway → Retrieval
POST /ask    → Gateway → Agent → Retrieval
                           ├── search_knowledge_base / read_page / calc
                           ├── Model Gateway → LLM
                           └── 校验 → 答案、引用与 trace_id
```

`expanded` 基于 BM25 和领域词表。在线 `pgvector-rerank` 使用同一知识库范围生成词法和向量候选。BM25 及重排使用库内词频，向量查询在 PostgreSQL 校验文档归属，再按 `chunk_id` 做加权 RRF 和词覆盖率重排。命中返回带上下文的 `text` 与可直接核对的 `anchor_text`。

Agent 先检索，缺少可定位证据时拒答。模型启用后，可以在默认五次模型调用内继续检索、读页或计算。首次检索、二次检索和读页都在请求令牌绑定的知识库内，二次检索还继承原请求的文档过滤条件。工作区的 Verifier 对已支持的数值和比较题核对期间、指标、单位与操作数，可对相关政策版本执行证明所需的差值计算。 `/ask` 记录结局、步骤、工具、耗时和回退原因，在线模式将这些信息写入 `agent_traces`。 [请求编排](../internal/agent/answer.go) · [数值校验](../internal/agent/grounding.go)

## 存储与证据契约

| 数据 | 位置 |
|---|---|
| 文档元数据、任务、页内容及分块 | `documents`、`ingest_jobs`、`document_pages`、`document_chunks` |
| 预训练向量 | `document_chunk_embeddings`，按模型标识与分块 ID 存储 |
| 问答追踪 | `agent_traces` |
| 原始上传 | Compose 的 uploads 卷；已有原文件可来源于语料挂载或文档外链 |
| 评测输入和产物 | `eval/datasets/`、`eval/fixtures/`、`eval-results/` |

引用通过文档 ID、页码、行区间和原文连接回网页预览或来源链接。Gateway、Ingest、Agent 和 Retrieval 各自验证令牌。即使直连服务或自行提交 `knowledge_base_id`，也只能访问令牌所属的库。`visibility` 和 `lifecycle_status` 继续作为库内文档过滤。 [接口契约](../contracts/openapi.yaml) · [部署与授权配置](../deploy/README.md#知识库访问范围)

系统启动、入库恢复、检索重排与问答校验流程图见 [架构与流程图](flowcharts.md) 和 [图表浏览页](diagrams/index.html)。
