# 高保真知识库（GroundedKB）

> **面向企业内部的高保真知识库平台**：服务**股东信息披露查询**、**企业内部政策查找**与**内部透明平台**
> 技术栈：Go（控制面、异步入库协调与多工具编排）+ Python（解析、检索与评测）+ PostgreSQL/`pgvector`
> 状态：M2 演进中（2026-12-01）
> 已落地：**Gateway → Ingest（异步队列 + SHA-256 幂等 + 单库 PostgreSQL）/ 多工具 Agent（`search`/`read_page`/`calc` + `agent_traces`）/ Parser（PDF + Markdown/文本）/ Retrieval（`/search` + `/read` + `/reload` + 双模式切分）/ Model Gateway（DeepSeek）**；DOCX 解析与 Web UI 仍在后续。

---

## 1. 项目定位与设计目标

企业内部知识库要同时服务**股东/外部披露核对**与**内部政策制度查找、透明公示**，常见有四类失真：

1. **答案没有依据**：模型说得像真的，但无法定位原文文件与条款；
2. **引用不可核对**：只给文档名，不给页码、章节、行号与原文片段，或者表格/条款被切碎断章取义；
3. **没有拒答与冲突意识**：没有证据时硬答，或拿已废止的旧制度回答现行规定；
4. **内外口径混杂**：内部管理制度与对外股东披露数据缺少可见性边界。

GroundedKB 的设计目标是把“高保真”与“内部透明”落成可度量的工程能力：

- **Citation fidelity（可核对引用）**：每个结论定位到文档、页码/章节、行区间与原文片段（`anchor_text`）；
- **Answer faithfulness（事实忠实）**：结论来自检索/读页原文或确定性计算工具（`calc`），不靠模型心算或参数记忆；
- **Abstention & Conflict fidelity（拒答与冲突识别）**：无证据或定位不合法时由前闸确定性拒答（不调模型）；多版本/多口径冲突时显式标出（`conflicting_evidence`）；
- **Governance & Transparency（透明治理）**：通过 `category`（内容域）、`visibility`（股东公开 vs 内部全员）、`lifecycle_status`（`active` vs `superseded`）区分文档适用边界与时效；
- **Retrieval quality & Dual-mode chunking（小块定位 + 读页补全）**：对报表/披露类保持小锚点页行切分，对政策/章程类按章节条款切分（不劈断规则与例外），再通过 Agent `read_page` 按需看全页/全表；
- **Agent traceability（全链路追踪）**：记录 `X-Request-ID` / `trace_id`、工具序列、耗时、token 与回退原因，用于在线审计与离线回归。

---

## 2. 非目标

第一版不做：

- 通用公有云多租户 SaaS 计费体系；
- 复杂细粒度 RBAC 权限审批流（先以 `visibility` 粗粒度隔离边界）；
- 自研向量数据库 / ANN 引擎；
- 全类型无约束 OCR 管线；
- 模型训练 / 微调；
- 生产级多活高可用与过早拆分 K8s/多引擎集群。

第一版的目标是：

> 一条**可复现、可评测、可解释、兼具股东披露查证与内部政策透明查找能力**的 RAG + 多工具 Agent 平台切片。

---

## 3. 技术栈与边界

```text
Web / SDK
   ↓
API Gateway (Go)
   ↓
Agent Runtime (Go)
   ├─ Retrieval Service (Python 先复用，后续可 Go)
   ├─ Model Gateway (Go)
   └─ Tool Services (Python/Go)

Ingest Worker (Go)
   └─ Parser / OCR / chunking (Python)

Eval Service (Python)
   └─ Benchmark / citation / abstention / cost

Storage（演进目标，借鉴 WeKnora 收敛设计）
   单 PostgreSQL（文档元数据 / 任务状态 / 页原文 / Trace + pgvector 与全文检索）为主，按需引入对象存储；暂不引入重型多引擎集群
```

原则：

- **Go 负责协调、并发、工具编排、超时与统一边缘边界（故意保留服务化分工，并避免跨跳重复冗余检验）；**
- **Python 负责文档解析、检索算法、embedding 与离线评测；**
- **小块精准定位 + 真 Agent 按需读页（`read_page`）+ 确定性算术工具（`calc`）**，不在静态切分阶段盲目切超大 chunk；
- **先观察内部 trace 准确度与性能数据，再推进外部契约字段扩展与异步基础设施。**

---

## 4. 目录规划

```text
grounded-kb/
├─ README.md
├─ HANDOVER.md
├─ Makefile                   # Go / Python / 契约入口
├─ go.mod
├─ requirements-dev.txt
├─ .env.example
├─ .gitignore
├─ .dockerignore
├─ .github/workflows/ci.yml   # CI 骨架
├─ scripts/
│  ├─ goenv.sh                # Go 缓存重定向
│  ├─ check_contracts.py      # JSON Schema / OpenAPI 校验
│  └─ run_local.sh            # retrieval + agent + gateway 一键启动
├─ config/                    # 四通路参数（retrieval.yaml）
├─ data/                      # manifest 提交；private 语料忽略
├─ docs/
│  ├─ architecture.md
│  ├─ rag-notes.md
│  ├─ task-log.md
│  └─ migration-from-annual-report.md
├─ contracts/                 # v0 草案
│  ├─ openapi.yaml
│  ├─ schemas/
│  └─ examples/
├─ services/                  # Go 服务（负责协调与服务边界）
│  ├─ gateway/                # /healthz + /documents + /search + /ask 反代 + 请求追踪
│  ├─ ingest/                 # /readyz + /documents 异步上传/队列/幂等入库（PostgreSQL）
│  ├─ agent/                  # /ask 多工具编排（search/read_page/calc）+ 校验/回退 + trace 落库
│  └─ model-gateway/          # /v1/chat/completions（DeepSeek，默认关闭）
├─ internal/                  # Go 共享包：config/health/httpserver/service/proxy/store/ingest/agent/modelgateway
├─ workers/                   # Python worker
│  ├─ retrieval/              # 四通路 + /search + /read + /reload + Postgres 加载 + 企业元数据过滤
│  ├─ embedding/              # LSA / OpenAI-compatible
│  └─ parser/                 # PDF + OCR + Markdown/文本解析（含 FastAPI /parse 服务）
├─ eval/                      # dataset / runner / reports（含检索与 /ask 答案级评测）
├─ core/                      # 共享文本/名词表/算法
├─ domains/
│  ├─ finance/                # 财务/股东披露垂直配置（terms.json + 报表先验）
│  └─ policy/                 # 企业内部制度/治理词表（terms.json）
├─ deploy/                    # Compose + Dockerfile
│  ├─ compose.yaml
│  └─ docker/go-service.Dockerfile
└─ tests/e2e/                 # 黑盒系统测试
```

当前可运行的是：Python retrieval（四通路 + `/search` / `/read` + `/reload` + Postgres/离线 JSONL 双加载 + `page_lines`/`section_clauses` 双模式切分 + 企业元数据过滤）、Python parser（`/parse` 支持 PDF/Markdown/纯文本）、Go gateway/ingest/agent/model-gateway 全链路（含 SHA-256 幂等异步入库、`search_knowledge_base`/`read_page`/`calc` 工具环与结构化 `ask trace`）、10 文档语料、Midea 10 题与跨文档 40 题评测，以及默认关闭的 DeepSeek 回答路径。DOCX 解析与 Web UI 仍在后续。

---

## 5. 当前状态

- [x] 项目命名与定位（企业内部知识库：股东披露 + 内部政策查找 + 透明平台）
- [x] 技术栈边界：Go 协调编排 + Python 解析检索评测
- [x] 架构文档与 9 张运行时/架构流程图
- [x] Go 四服务边界：gateway / ingest / agent / model-gateway + `/healthz` + 全路径 `X-Request-ID`
- [x] Python retrieval：BM25 + hit window + 简繁归一 + `POST /read` 全页/行区间读取
- [x] 双模式切分：报表/披露 `page_lines`（360/80）+ 政策/治理 `section_clauses`（按章节条款切分 + `locator.section`）
- [x] 企业元数据过滤：支持 `company` / `year` / `doc_type` / `document_id` 与 `category` / `visibility` / `lifecycle_status`
- [x] 四通路通用化：bm25 / expanded / dense / hybrid 由 `config/retrieval.yaml` 驱动
- [x] 证据级评测：chunk anchor、channels、chunk Hit/Recall/nDCG、报告指纹、放开 `negative` 负例契约
- [x] Dense provider：lsa / openai（base_url/model/dim + env key + cache identity）
- [x] RAG 资产：财务名词表（terms.json）/ LSA / OpenAI-compatible provider
- [x] 本地端到端切片：gateway → agent → retrieval（抽取式基线 + 确定性拒答兜底）
- [x] Midea 10 题 benchmark：Hit@4=1.000 / Recall@4=0.975 / MRR=1.000
- [x] 跨文档 40 题 A/B：chunk 级 + 尺度无关 prior 后 expanded 0.875 / hybrid 0.850，默认保持 expanded
- [x] 10 文档本地语料：PDF parser + manifest + 页级 JSONL（含 Xiaomi 3 份 OCR）
- [x] 契约 v0 草案：13 个 JSON Schema + OpenAPI（待评审冻结）
- [x] Compose + Dockerfile（已支持 `postgres` + `parser` + `retrieval` + `ingest` + `gateway` + `agent` + `model-gateway` 全栈实机启动与健康检查）
- [x] CI 骨架
- [x] 106 个 Python 测试 + 全量 Go `-race` 测试通过
- [x] 16 条黑盒系统测试：retrieval（`/search` + `/read`）/ agent / gateway / model-gateway + 错误契约
- [x] 端到端 `/ask` 答案级与拒答评测：`eval/run_answer.py` + `enterprise_kb_v1`（政策/治理/披露/可见性隔离/拒答/calc 计算）
- [x] 多工具 Agent + LLM 路径：DeepSeek `deepseek-chat` + `search_knowledge_base` / `read_page` / `calc` 工具环 + 校验/回退 + 结构化 `ask trace`
- [x] 拒答与冲突四态：`ok`（LLM 生成或回退抽取式）/ `insufficient_evidence` / `unverified` / `conflicting_evidence`；无证据不调模型
- [x] 引用与数值 verifier：支持 `chunk_id` 与 `read:...` 证据引用、单位换算（×100）、中文数字年份折叠（`二零二六年` ↔ `2026年`）及 `calc` 工具计算结果落地校验
- [ ] 契约 v0 评审冻结（含观察真实 Agent 准确度/性能后决定是否外露元字段）
- [x] Parser 格式清洗 + 原点锚 + 原子块保护（去重复页眉页脚与零宽噪声、记录 `char_start..char_end` 与 PDF 归一化 `bbox`、保护 Markdown 表格/代码块不被切碎）与 `policy` 域词表分离
- [x] 原文链接与轻量阅读高亮视图：`documents.source_url`、`citation.url`、`GET /documents/{id}/file`（Range 支持）与 `GET /documents/{id}/view`（页内行高亮 + 原点坐标标注）
- [x] 第一个 ingest pipeline（单 PostgreSQL / `pgvector`：`POST/GET /documents`、`queued -> parsing -> indexing -> ready/failed`、`sha256` 幂等、`POST /reload` 热加载与 `agent_traces` 落库）
- [ ] 真实全量语料 LLM 质量评测与拒答回归（`eval/run_answer.py` 框架已落地）
- [ ] 默认开启 LLM（`.env.example` 默认 `LLM_ENABLED=false`）
- [ ] Web UI（HTTP API 基础已可用）

---

## 6. 快速开始

### 6.1 本地端到端（推荐）

前置：Python 依赖 + Go 工具链，已解析的本地语料：

```bash
make py-install
source scripts/goenv.sh   # 把 Go 缓存放到 .tools/，避免 home 只读

make run-local
```

会启动：

| 服务 | 端口 | 说明 |
|---|---:|---|
| gateway | 8080 | `/healthz`、`/search`、`/ask` |
| retrieval | 8081 | FastAPI `/search`、`/read` |
| agent | 8083 | `/ask`；LLM 关闭时抽取式，开启后运行 `search`/`read_page`/`calc` 工具环并经 verifier 生成或拒答 |
| model-gateway | 8084 | DeepSeek `/v1/chat/completions`（默认关闭） |

只想先看懂运行链路：打开 [docs/diagrams/](docs/diagrams/)，按 **01 启动 → 02 运行时序 → 04 三态决策** 看一遍；本机可双击 `index.html` 浏览图片版。

另开终端验证：

```bash
curl http://127.0.0.1:8080/healthz

curl -X POST http://127.0.0.1:8080/search \
  -H 'content-type: application/json' \
  -d '{"query":"营业收入","top_k":3}'

curl -X POST http://127.0.0.1:8080/ask \
  -H 'content-type: application/json' \
  -d '{"question":"2023年营业成本为什么重述？","top_k":3}'
```

`/ask` 响应里的 `status` 区分答案结局：

| 结局 | `status` | 触发条件 | 是否调用模型 |
|---|---|---|---|
| LLM 生成 | `ok` / `conflicting_evidence` | 模型返回合法 JSON（可经多步 `read_page`/`calc` 工具调用），citation 命中本次检索或读页证据，答案中每个数字都能在被引用原文或 `calc` 输出中找到 | 是 |
| 抽取式回退 | `ok` | LLM 未启用；或调用/解析失败、超步数、citation 未知、数字无依据；答案前缀标明回退原因 | 否 / 是 |
| 拒答 | `insufficient_evidence`、`unverified` | 检索无命中、片段页码或行号不合法、或模型自判证据不足 | 前两种否 |

答案前缀会显式标明结局与回退原因：

- 抽取式基线：`【当前为抽取式基线，尚未接入 LLM 生成】`；
- 校验失败回退：`【LLM 调用未通过校验，以下为抽取式回答】`；
- 拒答：`【未检索到可引用的证据，已拒答】` / `【证据未通过定位校验，已拒答】` / `【证据不足，已拒答】`。拒答是**规则决策**而不是能力缺口，因此不会借用“尚未接入”的提示。

无证据时由确定性规则直接拒答、**不调用模型**，避免模型改用参数记忆硬答；拒答响应始终返回空 `citations`，不会伪造引用。

### 6.1.1 启用 LLM（可选）

```bash
# .env（不要提交）
LLM_ENABLED=true
LLM_MODEL=deepseek-chat
DEEPSEEK_API_KEY=<your-key>
```

`make run-local` 会自动加载 `.env`，但不打印 key。启用后 `/ask` 走：

```text
agent → model-gateway → DeepSeek → verifier
```

如果 `LLM_ENABLED=false` 或 key 缺失，仍返回抽取式回答，不影响检索和评测。

verifier 逐项核对，任一项失败即回退抽取式答案（并保留 `citations` 供人工核对）：

1. citation 必须命中本次检索返回的 `chunk_id` 或 `read_page` 拉取的 `read:...` 证据 ID，未知引用直接判失败；
2. 答案中的每个数字必须能在被引用原文或本次 `calc` 工具确定性计算结果中找到，允许单位换算（`130,115 百万元` ≈ `1,301.15 亿元`）与 `calc` 合理舍入；
3. 中文数字年份先折叠再比对（原文 `二零二六年` 可支撑答案 `2026年`），只折叠 4 位数字串，避免把 `一千三百` 之类的量级读成数字；
4. `status` 只能是 `ok` / `insufficient_evidence` / `conflicting_evidence`，`ok` 必须带非空答案和引用，否则按失败处理。

默认读取 `data/private/corpus/pages.jsonl`；如果没有 corpus，脚本会警告，`/search` 返回空、`/ask` 拒答。详细数据约定见 [data/README.md](data/README.md)。

### 6.2 单独运行服务

```bash
make test          # Go 测试
make vet
make build

make run-gateway         # :8080
make run-agent           # :8083（LLM_ENABLED=false 时抽取式）
make run-ingest          # :8082（健康检查骨架）
make run-model-gateway   # :8084（DeepSeek 路由，默认关闭）
```

注意：单独启动 gateway 时，`/search` 需要 retrieval 可达，`/ask` 需要 agent + retrieval 可达；启用 LLM 时还需要 model-gateway 可达；否则返回 502。

### 6.3 Python retrieval

```bash
make py-test
make contracts

# 合成 fixture
RETRIEVAL_CORPUS=workers/retrieval/tests/fixtures/sample_pages.jsonl \
  make py-run-retrieval

# 10 文档 + filters
RETRIEVAL_CORPUS=data/private/corpus/pages.jsonl \
RETRIEVAL_MANIFEST=data/manifests/documents.json \
  make py-run-retrieval

curl -X POST http://127.0.0.1:8081/search \
  -H 'content-type: application/json' \
  -d '{"query":"2025年营业收入","top_k":3,"filters":{"company":"688981.SH"}}'
```

### 6.4 Compose（含 PostgreSQL / pgvector + Ingest + Parser）

```bash
docker compose -f deploy/compose.yaml config
docker compose --env-file .env -f deploy/compose.yaml up -d --build
```

Compose 启动 `postgres`（`pgvector/pgvector:pg16`）、`parser`（`:8085`）、`retrieval`（`:8081`）、`ingest`（`:8082`）、`gateway`（`:8080`）、`agent`（`:8083`）与 `model-gateway`（内部 `:8084`）：

- 上传新文档（Markdown / TXT / PDF）：`POST http://127.0.0.1:8080/documents`（返回 `202` 与 `document_id`，后台异步 `queued -> parsing -> indexing -> ready` 并触发 `retrieval` 热重载）；
- 导入已有 `pages.jsonl` + `documents.json` 语料到 Postgres：

```bash
DATABASE_URL=postgres://grounded:grounded@127.0.0.1:5432/grounded_kb?sslmode=disable \
  .venv/bin/python scripts/seed_postgres.py \
  --corpus data/private/corpus/pages.jsonl \
  --manifest data/manifests/documents.json

curl -X POST http://127.0.0.1:8081/reload
```

未设置 `DATABASE_URL` 时，`retrieval` 与所有离线测试/评测脚本继续直接读取 `RETRIEVAL_CORPUS` / `RETRIEVAL_MANIFEST`，不依赖 Postgres。更多说明见 [deploy/README.md](deploy/README.md)。

### 6.5 评测

```bash
make eval          # Midea 10 题
make eval-ab       # Midea 四通路 A/B
make eval-crossdoc # 跨文档 40 题，按 company/split 分组
make eval-ask      # 端到端 /ask 企业知识库答案级与拒答评测（fixture）
make check-all     # Go + Python + contracts + compose config
make test-system   # 16 条黑盒系统测试（fixture）
```

Midea baseline：**Hit@4=1.000 / Recall@4=0.975 / MRR=1.000**。跨文档结论与失败分析见 [eval/reports/channels_crossdoc_v1.md](eval/reports/channels_crossdoc_v1.md)。

设计背景与迁移边界见：

- [docs/architecture.md](docs/architecture.md)
- [docs/migration-from-annual-report.md](docs/migration-from-annual-report.md)
- [contracts/README.md](contracts/README.md)
- [eval/README.md](eval/README.md)
- [deploy/README.md](deploy/README.md)
- [workers/retrieval/README.md](workers/retrieval/README.md)
- [HANDOVER.md](HANDOVER.md)

## 7. 文档

| 文档 | 内容 |
|---|---|
| [HANDOVER.md](HANDOVER.md) | 交接状态、决策、风险、里程碑 |
| [docs/milestone-settlement-2026-12.md](docs/milestone-settlement-2026-12.md) | M0 → M2 短期项目结算报告（含 `v1`/`v2` 评测基准、实盘验收与遗留项） |
| [docs/task-log.md](docs/task-log.md) | 任务 backlog、会话记录、偏差与决策 |
| [docs/architecture.md](docs/architecture.md) | 服务边界、契约、数据流 |
| [docs/flowcharts.md](docs/flowcharts.md) | 九张流程图：启动、运行时序、系统全景、`/ask` 三态、语料、检索、评测、交付、简历一页图；图片在 [docs/diagrams/](docs/diagrams/) |
| [docs/rag-notes.md](docs/rag-notes.md) | 旧项目 RAG 实验笔记与检索取舍 |
| [config/README.md](config/README.md) | 四通路检索参数与切换方式 |
| [contracts/README.md](contracts/README.md) | 契约 v0、字段约定、校验方式 |
| [data/README.md](data/README.md) | 语料 manifest 与私有数据约定 |
| [deploy/README.md](deploy/README.md) | Compose、Dockerfile、端口 |
| [eval/README.md](eval/README.md) | 评测集、合法答案页标准、四通路结果 |
| [services/README.md](services/README.md) | Go 服务职责与当前状态 |
| [tests/e2e/README.md](tests/e2e/README.md) | 黑盒系统测试集与运行方式 |
| [docs/migration-from-annual-report.md](docs/migration-from-annual-report.md) | 从旧年报项目迁移哪些资产 |

---

## 8. 关联旧项目

旧项目 `annual-report-qa-agent` 已冻结为 legacy baseline：

- 交接基线 commit：`c89b37c`
- 交接文档：`../annual-report-qa-agent/HANDOVER.md`
- 迁移方案：`../TRANSITION_PLAN.md`

旧项目继续作为：

- 检索算法参考；
- 评测题种子；
- 财务 domain 的 demo；
- 失败案例库。

新项目不复制旧 git history，不复制 `.env`，不复制缓存/构建产物。
