# GroundedKB 架构设计

> 状态：设计稿 + 当前实现快照（2026-12-01）；四通路检索、`/read` 读页、双模式切分、多工具 Agent 编排与结构化 trace 已落地；持久化 `ingest`、多格式解析与真实政策/负例评测待补。
> 目标：面向企业内部的高保真知识库平台（服务**股东披露查询**、**内部政策查找**与**内部透明平台**）；Go 负责服务协调与工具编排，Python 负责解析/检索/评测。

---

## 1. 设计目标

1. **可溯源（Citation Fidelity）**：答案能回到文档、页码/章节、行区间与原文片段（`anchor_text`）；
2. **可拒答与抗冲突（Abstention & Conflict）**：无证据或定位不合法时前闸确定性拒答（不调模型）；多版本/多口径冲突显式标识 `conflicting_evidence`；
3. **透明与边界治理（Transparency & Governance）**：通过 `category`、`visibility`（股东公开 vs 内部全员）、`lifecycle_status`（现行 `active` vs 已废止 `superseded`）隔离适用范围与时效；
4. **小块定位 + 读页补全（Small Anchor + Read-Page Agent）**：报表维持小锚点页行切分、政策按章节条款切分，复杂上下文交给 Agent 主动 `read_page` 与 `calc` 工具；
5. **可评测与可观测（Eval & Trace）**：检索、引用、拒答、token/耗时都可量化回归；
6. **克制的平台演化（参考 WeKnora 收敛思路）**：Go 保留多服务协调边界并减少重复检验；存储演进优先单 PostgreSQL（业务态 + 页原文 + `pgvector`）而非重型多库集群。

---

## 2. 总体架构

```text
                ┌────────────────────┐
                │ Web / SDK / CLI     │
                └─────────┬──────────┘
                          │ HTTP / gRPC
                ┌─────────▼──────────┐
                │ API Gateway (Go)    │
                │ auth / rate limit   │
                │ request trace       │
                └─────────┬──────────┘
                          │
                ┌─────────▼──────────┐
                │ Agent Runtime (Go)  │
                │ tool registry       │
                │ policy / timeout    │
                │ step trace          │
                └───┬────────┬───────┘
                    │        │
        ┌───────────▼──┐  ┌──▼─────────────┐
        │ Retrieval    │  │ Model Gateway  │
        │ Service      │  │ (Go)           │
        │ (Python)     │  │ provider/retry │
        └───┬──────┬───┘  └──┬─────────────┘
            │      │         │
      ┌─────▼─┐  ┌─▼─────┐   │
      │ BM25  │  │ Vector│   │
      │ index │  │ DB    │   │
      └───────┘  └───────┘   │
                              │
                ┌─────────────▼──────────┐
                │ Python workers         │
                │ embedding / parser /   │
                │ eval                   │
                └────────────────────────┘

Ingest:
  upload → 幂等(sha256) → ingest worker (Go)
        → parser/OCR (Python: PDF/DOCX/MD) → chunks (page_lines / section_clauses) → index

Storage（收敛路线，参考 WeKnora）:
  单 PostgreSQL: documents / jobs / pages / eval_results / traces + pgvector + 全文检索
  Object store（按需）: 原始大文件 / 页面渲染图
```

---

## 3. 服务职责

### Gateway（Go）

- HTTP API / SDK 入口；
- 认证/租户（第一版可简化）；
- 限流、请求 ID、超时；
- 把请求路由到 Agent Runtime；
- 不直接访问向量库。

### Ingest Worker（Go）

- 接收上传事件/任务；
- 任务状态机：`queued → parsing → indexing → ready/failed`；
- 幂等键：`document_hash`；
- 失败重试/死信；
- 调用 Python parser worker；
- 写入 Postgres/对象存储。

### Retrieval Service（Python 先复用）

- 双模式切分：`page_lines`（报表/页行小锚点）与 `section_clauses`（政策/章程章节条款）；
- BM25 + dense + RRF 四通路检索（`POST /search`）；
- 原页/行区间读取（`POST /read`，供 Agent 读全表与前后条款）；
- metadata filter（`company`/`year`/`doc_type`/`document_id` 与 `category`/`visibility`/`lifecycle_status`）；
- hit window（页上下文）与 `anchor`（verbatim 引用原文）；
- 第一版为 FastAPI；后续持久化后从 Postgres 加载/增量刷新。

### Agent Runtime（Go）

- 无命中/无合法定位时前闸直接拒答，不调用模型；
- 有界多步工具编排（`AGENT_MAX_STEPS` 默认 5）：`search_knowledge_base`、`read_page`、`calc`（确定性算术）；
- 统一证据池与核验器：支持 `chunk_id` 与 `read:...` 引用、单位换算、中文年份折叠与 `calc` 舍入校验；
- 结构化 `ask trace`（结局、回退原因、步骤、工具序列、耗时、token）；
- 对外 `Answer` 契约先保持稳定，基于内部 trace 观察准确度与性能后再决定是否扩展元字段。

### Model Gateway（Go）

- OpenAI 兼容 provider 路由；
- API key 管理（secret manager）；
- 超时/重试/熔断/fallback；
- token/成本统计；
- 不允许绕过的端点策略。

### Python workers

- parser：PDF/HTML/DOCX、表格、OCR；
- embedding：bge-m3 / API embedding；
- eval：benchmark、citation、faithfulness、abstention。

---

## 4. 核心契约

### Document

```json
{
  "document_id": "midea-2024",
  "source": "upload|url",
  "title": "美的集团 2024 年年度报告",
  "company": "000333.SZ",
  "year": 2024,
  "doc_type": "annual_report",
  "sha256": "...",
  "page_count": 452,
  "status": "ready"
}
```

### Chunk

```json
{
  "chunk_id": "midea-2024:p199:c0",
  "document_id": "midea-2024",
  "text": "...",
  "locator": {
    "page": 199,
    "line_start": 1,
    "line_end": 18,
    "section": "财务报表附注"
  },
  "metadata": {
    "company": "000333.SZ",
    "year": 2024
  }
}
```

### SearchRequest / SearchHit

```json
{
  "query": "2023年营业成本为什么重述？",
  "filters": {"company": "000333.SZ", "year": 2024},
  "top_k": 5
}
```

```json
{
  "document_id": "midea-2024",
  "page": 199,
  "line_start": 1,
  "line_end": 18,
  "score": 46.575,
  "matched_terms": ["营业", "成本", "重述"],
  "text": "1: ...\n17: 营业成本  2,928,031 -"
}
```

### Answer / Citation

```json
{
  "answer": "...",
  "status": "ok|insufficient_evidence|error",
  "citations": [
    {
      "document_id": "midea-2024",
      "page": 199,
      "line_start": 16,
      "line_end": 17,
      "quote": "销售费用 (2,928,031) - / 营业成本 2,928,031 -"
    }
  ],
  "trace_id": "trace_..."
}
```

### EvalCase

```json
{
  "case_id": "finance-001",
  "question": "...",
  "type": "lookup|explain|compare|multihop|table|negative|ambiguous",
  "gold_evidence": [
    {"document_id": "midea-2024", "page": 199, "line_start": 16, "line_end": 17}
  ],
  "expected": {"value": "...", "unit": "千元"},
  "split": "dev|holdout|diagnostic"
}
```

---

## 5. 关键流程

### 5.1 文档入库

```text
POST /documents
  → 保存原文件 + hash
  → 创建 document 记录（status=queued）
  → 投递 ingest job
  → parser worker 抽取文本/表格/OCR
  → chunker 生成 chunk_id + locator
  → embedding worker 生成向量
  → index writer 写 BM25/向量
  → status=ready
```

幂等：

- 同一 `sha256` 不重复入库；
- 任务重试使用同一 `document_id`；
- 索引写入按 `document_id` 覆盖。

### 5.2 问答

```text
POST /ask
  → gateway 限流/认证
  → agent runtime 创建 trace
  → route: retrieval / structured tool / abstain
  → retrieval service 返回 top-k windows
  → agent 选择 read/tool
  → answer + citations
  → verifier 检查 citation/数字
  → 返回 answer + trace
```

### 5.3 评测

```text
eval runner
  → 加载 EvalCase
  → 调 retrieval / agent
  → 计算 Hit@k / Recall@k / MRR / citation / abstention
  → 写 Postgres/JSON
  → 生成 Markdown 报告
```

---

## 6. 可观测性

每次请求记录：

- `trace_id` / `request_id`；
- 检索耗时、top-k、filters；
- LLM provider/model、tokens、成本；
- 工具调用序列、错误码；
- 是否拒答、citation 数量；
- 总延迟。

指标：

- QPS、P50/P95/P99；
- 错误率、超时率；
- 检索召回/引用；
- 每查询 token/成本；
- ingest 队列积压/失败率。

---

## 7. 第一版边界

- 单租户/单组织足够；
- 不做复杂权限；
- 不做全类型 OCR；
- 不做自研 ANN/BM25；
- 不做 GPU serving；
- 不做完整 UI，先 API + 简单证据页。

---

## 8. 关键决策

| 决策 | 原因 |
|---|---|
| Go + Python | Go 服务边界/并发；Python 检索/模型/评测生态 |
| Python retrieval 先复用 | 避免重写已验证算法导致指标退化 |
| 契约优先 | 多服务/多语言需要稳定接口 |
| 引用优先 | “高保真”必须可验证 |
| 拒答是一等能力 | 无证据硬答比不答更糟 |
| 不自研向量库 | 第一版用 Milvus/pgvector/OpenSearch |
| C++ 暂不引入 | 没有 benchmark 证明热点前不增加复杂度 |
