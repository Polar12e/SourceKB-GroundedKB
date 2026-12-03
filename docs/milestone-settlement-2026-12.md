# GroundedKB 短期项目结算报告（M0 → M2 上线收口）

> 结算日期：2026-12-03  
> 基线提交：`4913be3` + 本地已验收未提交工作区增量（Ingest / Postgres / Parser / 原点锚 / 引用链接 / `enterprise_kb_v2`）  
> 在线状态：**Docker Compose 7 容器全部 `healthy` 运行中**（`10` 份真实财报语料、`2,201` 页、`6,269` chunks 已入库可查）

---

## 1. 本阶段核心交付总结

本周期完成了 GroundedKB 从“单机 Python 检索脚本”向 **“Go 控制面与多工具 Agent + Python 解析检索评测 + 单库 PostgreSQL (`pgvector`) + 浏览器可点击溯源页面”** 的端到端上线闭环：

| 模块 | 本阶段落地能力 | 关键文件 |
|---|---|---|
| **单库持久化（Postgres + `pgvector`）** | `documents` / `document_pages` / `document_chunks` / `ingest_jobs` / `agent_traces` 建表与幂等列迁移；`source_url`、`source_anchors`（行级字符区间 + PDF `bbox`）落库 | [schema.sql](file:///home/polarize/grounded-kb/internal/store/schema.sql)、[postgres.go](file:///home/polarize/grounded-kb/internal/store/postgres.go) |
| **异步入库与原文件/高亮浏览（Go `ingest`）** | `POST /documents`（32 MiB、`sha256` 幂等、`queued -> parsing -> indexing -> ready/failed`）、自动通知 retrieval `POST /reload`；新增 `GET /documents/{id}/file`（路径校验 + `Range` 分片 / 外链 302）与 `GET /documents/{id}/view`（行高亮 + 原点锚展示） | [internal/ingest/handler.go](file:///home/polarize/grounded-kb/internal/ingest/handler.go)、[services/ingest/cmd/ingest/main.go](file:///home/polarize/grounded-kb/services/ingest/cmd/ingest/main.go) |
| **格式清洗与原点锚（Python `parser`）** | `/parse` 支持 `.pdf`/`.md`/`.markdown`/`.txt`；剥离零宽噪声与多页重复页眉页脚，记录 1-based 行 `char_start..char_end` 与 PyMuPDF 归一化 `bbox`；`chunking.py` 新增 Markdown 表格与代码块原子块保护 | [clean.py](file:///home/polarize/grounded-kb/workers/parser/clean.py)、[workers/parser/app.py](file:///home/polarize/grounded-kb/workers/parser/app.py)、[chunking.py](file:///home/polarize/grounded-kb/workers/retrieval/chunking.py) |
| **分域检索与热重载（Python `retrieval`）** | `DATABASE_URL` 在线加载 + 离线 JSONL 零依赖双兼容；`GET /readyz`、`POST /reload`（`RLock` 热切换）；新增 `domains/policy` 政策词表与 `finance`/`policy` 分域隔离 | [workers/retrieval/app.py](file:///home/polarize/grounded-kb/workers/retrieval/app.py)、[domains/policy/terms.json](file:///home/polarize/grounded-kb/domains/policy/terms.json)、[retrieval.yaml](file:///home/polarize/grounded-kb/config/retrieval.yaml) |
| **多工具 Agent + 确定性链接（Go `agent`）** | `search_knowledge_base` / `read_page` / `calc` 工具环；四态响应 + 引用/数值/中文年份折叠 Verifier；为每条 `citation` 确定性拼装 `url`；异步持久化 `agent_traces` | [answer.go](file:///home/polarize/grounded-kb/internal/agent/answer.go)、[llm.go](file:///home/polarize/grounded-kb/internal/agent/llm.go)、[tools.go](file:///home/polarize/grounded-kb/internal/agent/tools.go) |
| **容器编排上线（Compose）** | `postgres`、`parser`、`retrieval`、`ingest`、`agent`、`gateway`、`model-gateway` 全链路健康启动；非 root 上传目录、`../data:/data:ro` 挂载及宿主端口防冲突配置 | [compose.yaml](file:///home/polarize/grounded-kb/deploy/compose.yaml)、[go-service.Dockerfile](file:///home/polarize/grounded-kb/deploy/docker/go-service.Dockerfile) |

---

## 2. 本次实跑验证与评测基准汇总

### 2.1 工程测试与契约校验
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

---

## 3. 已知遗留短板与下一阶段优先级

1. **P1 · 接入真实预训练 Embedding + `pgvector` 在线检索 + Rerank**：
   - 用预训练双语向量模型替换离线 LSA，并把 `pgvector` HNSW/ANN 查询与规则/Cross-Encoder 重排接入检索主链路，补齐政策口语问答短板。
2. **P1 · 提升 `calc` 工具调用率与对比型提示约束**：
   - 在 system prompt / tool description 中强化“凡涉及加减乘除差值比较（如 `700-500`），必须先调 `calc` 再作答”，消除 `v2-q18` 类心算回退。
3. **P1 · Xiaomi 等扫描 PDF OCR 质量治理 + DOCX 解析**：
   - 对错字/断数字较严重的 RapidOCR 页做更稳健的局部高清重识或双列对齐，并补齐 `.docx` 文档解析器。
4. **P2 · Git 提交整理、Web 管理前端与 `visibility` 鉴权**：
   - 将当前工作区通过验收的增量分主题整理提交；基于现有 `/documents`、`/documents/{id}/view`、`/search`、`/ask` 构建统一 Web UI，并在接登录态时同步锁住 `/documents/{id}/file` 的 `visibility` 越权访问。
