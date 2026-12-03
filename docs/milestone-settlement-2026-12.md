# GroundedKB 短期项目结算报告（M0 → M2 上线收口）

> 结算日期为 2026-12-03，M2 结算基线为 `22cc2fa`。P1.1 上线验证和后续工作区变更记录在 §2.5–§2.7。
>
> P1.1 验收时，Compose 的 8 个容器均健康，财报库 10 份文档、2,201 页、6,269 个分块已切到在线语义重排。知识库令牌模式已在独立双库环境验收，现有 Compose 实例尚未切换。

---

## 1. 本阶段核心交付总结

本周期完成了 GroundedKB 从“单机 Python 检索脚本”向 **“Go 控制面与多工具 Agent + Python 解析检索评测 + 单库 PostgreSQL (`pgvector`) + 浏览器可点击溯源页面”** 的端到端上线闭环：

| 模块 | 本阶段落地能力 | 关键文件 |
|---|---|---|
| **单库持久化（Postgres + `pgvector`）** | `documents` / `document_pages` / `document_chunks` / `ingest_jobs` / `agent_traces` 建表与幂等列迁移；`source_url`、`source_anchors`（行级字符区间 + PDF `bbox`）落库 | [schema.sql](../internal/store/schema.sql)、[postgres.go](../internal/store/postgres.go) |
| **异步入库与原文件/高亮浏览（Go `ingest`）** | `POST /documents`（32 MiB、按库 `sha256` 去重、`queued -> parsing -> indexing -> ready/failed`）、自动通知 Retrieval 热重载。原文件接口支持 `Range` 和外部来源跳转，预览接口显示引用高亮与原点锚。 | [上传](../internal/ingest/handler.go) · [后台处理](../internal/ingest/worker.go) · [原文与预览](../internal/ingest/source.go) |
| **格式清洗与原点锚（Python `parser`）** | `/parse` 支持 `.pdf`/`.md`/`.markdown`/`.txt`；剥离零宽噪声与多页重复页眉页脚，记录 1-based 行 `char_start..char_end` 与 PyMuPDF 归一化 `bbox`；`chunking.py` 新增 Markdown 表格与代码块原子块保护 | [clean.py](../workers/parser/clean.py)、[workers/parser/app.py](../workers/parser/app.py)、[chunking.py](../core/retrieval/chunking.py) |
| **分域检索与热重载（Python `retrieval`）** | `DATABASE_URL` 在线加载 + 离线 JSONL 零依赖双兼容；`GET /readyz`、`POST /reload`（`RLock` 热切换）；新增 `domains/policy` 政策词表与 `finance`/`policy` 分域隔离 | [workers/retrieval/app.py](../workers/retrieval/app.py)、[domains/policy/terms.json](../domains/policy/terms.json)、[retrieval.yaml](../config/retrieval.yaml) |
| **多工具 Agent + 确定性链接（Go `agent`）** | `search_knowledge_base` / `read_page` / `calc` 工具环；四态响应 + 引用/数值/中文年份折叠 Verifier；为每条 `citation` 确定性拼装 `url`；异步持久化 `agent_traces` | [answer.go](../internal/agent/answer.go)、[llm.go](../internal/agent/llm.go)、[tools.go](../internal/agent/tools.go) |
| **容器编排上线（Compose）** | `postgres`、`parser`、`retrieval`、`ingest`、`agent`、`gateway`、`model-gateway` 全链路健康启动；非 root 上传目录、`../data:/data:ro` 挂载及宿主端口防冲突配置 | [compose.yaml](../deploy/compose.yaml)、[go-service.Dockerfile](../deploy/docker/go-service.Dockerfile) |

---

## 2. 本次实跑验证与评测基准汇总

### 2.1 工程测试与契约校验

下表保留 M2 结算基准。知识库隔离改动后的工程验收见 §2.7。

| 检查项 | 命令 | 结果 |
|---|---|---|
| Go 并发竞态与单测 | `go test -race -count=1 ./...` | 全部有测试包 PASS（`internal/agent`、`internal/ingest`、`internal/modelgateway`、`internal/platform/*`） |
| Python 单元测试 | `.venv/bin/python -m pytest workers eval` | **106 passed** |
| 契约与用例校验 | `make contracts` | **13 schemas, 11 examples, 81 eval cases, OpenAPI 3.1.0 OK** |
| 黑盒系统测试 | `make test-system` | **16/16 passed** |
| Compose 配置校验 | `make compose-config` | **compose config OK** |

### 2.2 检索 A/B 基准（零回退验证）
- **Midea 10 题（`make eval` / `expanded`）**：page/chunk Hit@4 **`1.000`**，Recall@4 **`0.975`**，MRR **`1.000`**，chunk nDCG@10 **`0.983`**。
- **跨文档 40 题 / 2,201 页（`make eval-crossdoc`）**：
  - `bm25`：chunk Hit@4 `0.750` / Recall@4 `0.650` / nDCG@10 `0.508`（`0.95s`）
  - `expanded`：**chunk Hit@4 `0.875` / Recall@4 `0.719` / MRR `0.754` / nDCG@10 `0.596`**（`0.97s`）
  - `dense` (LSA)：page Hit@4 `0.675` / **chunk Hit@4 `0.575`** / nDCG@10 `0.356`（`18.23s`）
  - `hybrid` (RRF)：chunk Hit@4 `0.850` / Recall@4 `0.688` / nDCG@10 `0.533`（`19.38s`）
  - **结论**：在接入真实预训练 Embedding 与重排前，继续默认 `expanded`，待接入强语义 Embedding + `pgvector` 后再重测融合。

### 2.3 端到端 `/ask` 问答与拒答评测（`v1` + 新生成 `v2`）

| 评测集 | 模式 | 通过率 | Citation Prec / Rec | Faithfulness | Abstention Acc | False Answer Rate | Latency p50 / p95 |
|---|---|---:|---:|---:|---:|---:|---:|
| `enterprise_kb_v1`（13 题） | `extractive` | 11/13 (`0.846`) | `0.487` / `0.923` | `0.846` | `0.923` | `0.250` | `2.1ms` / `3.8ms` |
| `enterprise_kb_v1`（13 题） | **`llm`** (`deepseek-chat`) | **13/13 (`1.000`)** | **`1.000` / `1.000`** | **`1.000`** | **`1.000`** | **`0.000`** | `573.1ms` / `1461.2ms` |
| **`enterprise_kb_v2`（18 题，新增）** | `extractive` | 14/18 (`0.778`) | `0.574` / `0.917` | `0.778` | `0.944` | `0.200` | `2.6ms` / `4.4ms` |
| **`enterprise_kb_v2`（18 题，新增）** | **`llm`** (`deepseek-chat`) | **17/18 (`0.944`)** | **`0.981` / `1.000`** | **`0.944`** | **`1.000`** | **`0.000`** | `593.6ms` / `2321.1ms` |

**新题集 `enterprise_kb_v2` 关键发现**：
1. 多行 Markdown 表格（`v2-q01`、`v2-q02`）、口语化政策同义（`v2-q03`）、`active` vs `superseded` 版本隔离（`v2-q05`）、跨文档计算 `600,000 * 0.5% = 3,000`（`v2-q11`）、同比计算 `25%`（`v2-q09`）、以及可见性隔离与“诱饵词负例拒答”（`v2-q13`~`v2-q17`）全部在 `llm` 模式通过；
2. 唯一未过题 `v2-q18`（2026 vs 2024 住宿标准差值 `700 - 500 = 200`）暴露出：**模型偶尔会直接心算差值而不调用 `calc`**，但同时证明了 Verifier 确实把无计算依据的 `200` 拦下并退回抽取式（`fallback`）而未放行幻觉数字。

### 2.4 在线容器实盘验真（4 家真实上市公司语料）
通过 `http://127.0.0.1:8080/ask` 实盘测试全库（2,201 页），全部记录写入 Postgres `agent_traces`：
- `midea-2024`（美的重述原因）：`llm_ok`（1 步），返回第 126 页第 16-24 行高亮 URL；
- `tencent-2025`（腾讯全年总收入）：`llm_ok`（2 步），精准命中第 9 页并验证 `751,766 百萬元` ↔ `7,518 億元` 单位换算；
- `smic-2025`（中芯国际营业总收入）：`llm_ok`（1 步），准确引用第 127 页合并利润表 `67,323,192 千元`；
- `xiaomi-2026h1`（小米 2026H1 收入变化）：RapidOCR 文本将“2,272亿元”误识为 `人民2.272元`，模型自纠写出“2,272亿元”后被 Verifier **准确判定数字与 OCR 原文不符而退回 `fallback`**，并附带第 19 页高亮链接与原 PDF Range 接口 `/documents/xiaomi-2026h1/file`。

### 2.5 P1.1 上线与复测（2026-12-03）

Compose 的 `/search` 和 `/ask` 已接入本地 `multilingual-e5-small` Embedding API、pgvector 0.8.7 余弦 HNSW、加权 RRF 和 IDF 词覆盖重排。财报库 6,269 个分块全部写入 384 维向量，带公司过滤的 `EXPLAIN ANALYZE` 命中 HNSW 索引。从 gateway 重放 40 题的前四名与评测完全一致，其中 39 题的前四名含向量通路贡献。另用独立库实测 Markdown 上传后自动解析、回填与热重载，并验证可见性过滤。模型权重和启动步骤见 [部署说明](../deploy/README.md)。

| 跨文档 40 题 | Chunk Hit@4 | Chunk Recall@4 | Page MRR | Chunk nDCG@10 | 查询 p50 / p95 |
|---|---:|---:|---:|---:|---:|
| `expanded` | 0.875 | 0.719 | 0.754 | 0.652 | 30.3 / 61.1 ms |
| `pgvector` | 0.500 | 0.438 | 0.369 | 0.399 | 20.5 / 23.1 ms |
| `pgvector-hybrid` | 0.875 | 0.719 | 0.721 | 0.649 | 62.6 / 89.2 ms |
| **`pgvector-rerank`** | **0.875** | **0.719** | **0.717** | **0.652** | **72.7 / 100.1 ms** |

本次 nDCG@10 实际取前 10 条候选。线上重排与同轮 `expanded` 的命中、召回及 nDCG 持平，Page MRR 下降 0.037，查询 p95 增加 39.0 ms。各通路的过滤校验均通过。逐题结果与 SQL 执行计划由评测生成到本地 `eval-results/p11_crossdoc.*`。 [跨文档复跑步骤](../eval/README.md#跨文档-ab)

| `enterprise_kb_v2` 18 题 | 通过 | 引用精确率 / 召回率 | 负题误答率 | 延迟 p50 / p95 |
|---|---:|---:|---:|---:|
| `deepseek-chat` | **17/18** | **0.981 / 1.000** | **0/5** | 592.1 / 2635.5 ms |
| 抽取式 | 14/18 | 0.537 / 0.917 | 1/5 | 24.8 / 41.9 ms |

两种模式都使用独立 v2 合成库的 22 个向量分块。这一轮修复了 Agent 二次搜索覆盖原请求过滤和直接读未获证据的文档的问题。LLM 在 `v2-q18` 因引用缺少答案中的年份 `2026` 触发回退，抽取式在诱饵题 `v2-q15` 误答。上述结果是引用校验改进前的基线。 [问答复跑步骤](../eval/README.md#端到端-ask-答案级与拒答评测)

### 2.6 引用校验改进与 v2 复测

Verifier 在支持的财报表格和政策比较题中，联合核对主体、期间、指标、数值、单位和计算依据。政策版本比较可用已读证据和确定性计算生成差值。 [引用校验](../internal/agent/grounding.go) · [政策版本比较](../internal/agent/policy_comparison.go) · [引用回归用例](../internal/agent/grounding_test.go)

| `enterprise_kb_v2` 18 题 | 通过 | 引用精确率 / 召回率 | 负题误答率 | 延迟 p50 / p95 |
|---|---:|---:|---:|---:|
| `deepseek-chat` | **18/18** | **1.000 / 1.000** | **0/5** | 874.9 / 3519.4 ms |
| 抽取式 | **17/18** | 0.648 / 0.944 | **0/5** | 24.2 / 40.2 ms |

复测仍用独立 v2 合成库和 `pgvector-rerank`。两个模式在 `v2-q15` 均正确拒答，在 `v2-q18` 均通过。抽取式剩余的失败是 `v2-q11`，需要跨文档取数与计算，抽取式返回证据不足。本地报告前缀为 `eval-results/grounding_v2_*`。

### 2.7 知识库范围隔离验收

服务端把 Bearer 令牌解析为单个知识库及读写权限。Gateway、Agent、Ingest 和 Retrieval 独立校验令牌。词法和向量候选、重排、Agent 的搜索与读页、文档详情、预览及原文件接口都约束到该库。上传按库去重，数据库拒绝使用其他库的文档 ID 覆盖内容。 [授权中间件](../internal/platform/kbscope/access.go) · [Retrieval 授权](../workers/retrieval/access.py) · [部署迁移](../deploy/README.md#知识库访问范围)

| 验收项 | 结果 |
|---|---|
| 双库合成数据与真实 Parser、E5、PostgreSQL | 两库上传后均完成入库、向量回填和热重载。同文件在两库有独立文档 ID。 |
| 跨库授权 | 伪造范围头不能改变令牌归属。直连服务、Agent 引用、读页、预览、原文与上传覆盖均通过范围验证。 |
| SQL 及迁移 | 向量 SQL 独立排除外库候选，`EXPLAIN` 命中 HNSW。旧行加载到 `default`，迁移可重复执行。 |
| 常规回归 | Go 测试与 `go vet`、Python 109 项、契约检查、两套 Compose 配置及 16 项黑盒系统测试全部通过。 |

现有 Compose 财报实例保持原配置。部署令牌模式时，先更新 PostgreSQL，再给四个业务服务配置同一组令牌摘要。未配置令牌时，本地匿名读写范围为 `default`。

---

## 3. 下一阶段优先级

1. **P1 · 文档解析**。治理小米等扫描 PDF 的 OCR 断字和数字误识，补充 DOCX 解析。
2. **P1 · 入库任务恢复与检索可见性**。支持进程重启后恢复已有任务，并提供文档已进入检索快照的状态。
3. **P2 · Web 管理前端与登录态**。围绕知识库、上传进度、问答和证据预览串联界面，由前端在访问引用时携带知识库凭据。后续如需控制同一库内的文档访问，再定义文档级授权。
