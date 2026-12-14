# GroundedKB 项目介绍 · 第一部分：项目逻辑

> 代码基线 `a276b40`（2026-11-19）。本文只讲"怎么想、怎么串"，实现细节放到后续部分。

---

## 1. 一句话定位

**GroundedKB 是一个"每句话都必须有出处"的 RAG 平台**：每个答案要么能定位到 `(文档, 页码, 行区间)` 的原文证据，要么明确拒答；不接受"模型说得很像真的"。

技术形态：**Go 负责服务与契约，Python 负责解析、检索与评测**，两侧通过 OpenAPI + JSON Schema 交互。

---

## 2. 为什么做：三个可度量的问题

企业知识库的真实痛点不是"没有 RAG"，而是 RAG 的三处失真：

| 问题 | 表现 | 本项目的对应能力 |
|---|---|---|
| 答案没有依据 | 模型说得头头是道，翻原文找不到 | **Citation fidelity**：每条结论落到 page + 行区间 |
| 引用不可核对 | 只给文档名，不给你看哪一行 | **Evidence**：anchor + 窗口文本 + quote |
| 没有拒答 | 没证据也硬答，靠参数记忆编 | **Abstention fidelity**：无证据 → 显式拒答 |

这三个能力是**可测量的**，所以项目从一开始就把它们做成指标，而不是口号。

---

## 3. 一条请求的完整逻辑

这是整个项目的骨架，七步：

```
客户端 POST /ask {question, filters, top_k}
        │
        ▼
┌────────────────┐   :8080  反代：/search → retrieval，/ask → agent
│  gateway (Go)  │
└───────┬────────┘
        ▼
┌────────────────┐   POST /search {query, filters, top_k}
│   agent (Go)   │──────────────────────────────┐
└───────┬────────┘                              ▼
        │                            ┌─────────────────────┐
        │                            │  retrieval (Python) │ :8081 FastAPI
        │                            │  BM25 / expanded /  │
        │◀───────────────────────────│  dense / hybrid     │
        │      chunk 级 hits +       └─────────────────────┘
        │      anchor / locator / score / channels
        │
        │  ① 有命中吗？           没有 → status=insufficient_evidence（不调模型）
        │  ② anchor 合法吗？      全不合法 → status=unverified（不调模型）
        ▼
┌────────────────┐  POST /v1/chat/completions（≤5 条证据）
│ model-gateway  │ :8084 → https://api.deepseek.com
└───────┬────────┘
        │  ③ 强校验：citation ∈ 本次 hits？每个数字 ∈ 被引原文？
        │     通过 → 用模型答案；不通过 → 降级为抽取式
        ▼
{answer, status, citations[≤3], trace_id}
```

### 逐步对照

| 步 | 动作 | 代码 |
|---|---|---|
| 1 | gateway 挂载 `/search`、`/ask` 两条反代 | `services/gateway/cmd/gateway/main.go:32-33` |
| 2 | agent 接收 `POST /ask` | `services/agent/cmd/agent/main.go:31` |
| 3 | agent 转成检索请求并调用下游 | `internal/agent/answer.go` 构造 `searchRequest` |
| 4 | retrieval 建索引（启动时一次）+ `search()` | `workers/retrieval/app.py:105`、`pipeline.py:58` |
| 5 | 两道前闸（无命中 / 未验证） | `answer.go:181-206` |
| 6 | 拼 prompt 调模型网关 | `internal/agent/llm.go:115` |
| 7 | 返回三态答案 + citations | `answer.go:231-250` |

**关键点：闸门在模型之前。** 没命中、或证据定位不合法时，代码根本不发起模型调用（`slog.Info("llm skipped", ...)` 可查日志），所以"拒答"不是模型心情，是规则决策。

---

## 4. 数据逻辑：语料怎么变成可引用的证据

```
PDF（10 份年报/中报，2201 页）
   │  PyMuPDF 抽 text；扫描件走 OCR
   ▼
pages.jsonl         每行 = {document_id, page, text}
   │  chunk_pages(size=360, overlap=80)
   ▼
Chunk                chunk_id = {document_id}:p{page}:c{index}
                     line_start / line_end（**切块时就固定**）
   │  BM25 / LSA 建索引
   ▼
可检索、可引用的证据单元
```

三个设计决定值得记住：

1. **切块保留行号**。`chunk_page_spans()` 返回 `(text, line_start, line_end)`，所以任何命中都能反推回 PDF 的精确行区间——这是 citation 的地基，不是后补的。
2. **chunk_id 是稳定键**。`{document_id}:p{page}:c{index}` 在索引、引用、重索引之间一致，模型引用的就是这个 ID。
3. **窗口是 chunk 的扩展**。命中一个 chunk 后，`window_for_lines()` 取前后 2 行、最多 900 字符展示——这样命中"销售费用"那一行时，读者能看到紧邻的"营业成本"行，避免断章取义。

---

## 5. 检索逻辑：四通道 + 融合

| 通道 | 逻辑 | 关键参数 |
|---|---|---|
| `bm25` | 中文 bigram 分词 + 标准 BM25 | `k1=1.5`、`b=0.75` |
| `expanded` | BM25 + 词表扩展 + 页先验 | `expansion_weight=0.45`、`oov_threshold=0.5`、`statement_bonus=0.3` |
| `dense` | LSA：TF-IDF → randomized SVD → 192 维 | `dim=192` |
| `hybrid` | RRF 融合，按 `chunk_id` 计票 | `k=60`、`depth=60`、权重 expanded 1.0 / dense 0.5 |

**扩展怎么来的**（`profile.py:57`）：内置派生优先（`毛利率 → 营业收入 + 营业成本`），词表通道只在 `mode=lexicon` 或 `auto && coverage < 0.5` 时触发——即**只有"没查准"时才改写查询**，避免无谓混淆。

**页先验怎么加**（`profile.py:88`）：如果页面前 240 字符含报表标题（`合并利润表` 等），`score *= 1.3`；但查询里出现"为什么/重述/影响/附注/会计政策"等解释型标记时，先验**直接归零**。这是"查数给加成、解释不给加成"的类型分流。

**为什么用乘性 prior 而不是 +18**（`index.py:239-242`）：固定加分随语料规模与 IDF 漂移，乘性 α 与分数量纲无关。

---

## 6. 回答逻辑：三态而非二态

多数 RAG 只有"答 / 不答"两种结果，中间的全被吞掉。这里显式区分：

| 结局 | status | 触发 | 调模型 |
|---|---|---|---|
| LLM 生成 | `ok` | 模型合法 JSON + citation 命中 + 数字落地 | 是 |
| 抽取式回退 | `ok`（前缀标注原因） | LLM 未启用 / 调用失败 / 校验不过 | 否/是 |
| 拒答 | `insufficient_evidence` | 检索 0 命中 | 否 |
| 拒答 | `unverified` | 命中全未通过定位校验 | 否 |
| 拒答 | `insufficient_evidence` | 模型自判证据不足 | 是 |

**为什么保留"抽取式回退"这一态**：它让系统在模型不可用、或模型输出不可信时**仍然给出有出处的答案**，而不是直接失败。这是可用性设计，也让"引用是否正确"可以被单独验证（不掺入模型能力）。

---

## 7. 评测逻辑：怎么知道它变好了

**没有评测的 RAG 优化是玄学。** 所以评测是一等公民：

- **数据**：40 题跨文档集，29 dev / 11 holdout，覆盖 4 家公司（美的、腾讯、中芯 HK/A），每案带 `gold_evidence`、`acceptable_evidence`、`hard_negatives`
- **指标**：`page Hit@4`、`chunk Hit@4`、`Recall@4`、`MRR`、`nDCG@10`、`hard_negative_hits`
- **双口径**：page 与 chunk 分开算。这一条很关键——`dense` 的 page 0.675 / chunk 0.575，差距 0.10，暴露了"页面命中靠上下文、chunk 本身不精确"的真相；只算 page 口径就会把它误当可用。
- **可复现**：`fingerprint.py` 记录 corpus / config / terms / cases / git 五个 sha，报告头部写明，同指纹 ⇒ 同结论。

**评测直接决定了产品决策**（`eval/reports/channels_crossdoc_v1.md`）：

| 结论 | 依据 | 后果 |
|---|---|---|
| expanded 最优 | page/chunk Hit@4 均 0.875 | 设为默认通道 |
| hybrid 不上位 | 0.850 < 0.875，且腾讯 0.867→0.800 | 保留但不设默认 |
| dense 关闭 | chunk 比 page 低 0.10 | 实现保留、默认 off |

---

## 8. 工程逻辑：为什么这么切

| 边界 | 谁负责 | 理由 |
|---|---|---|
| HTTP / 契约 / 编排 | Go | 并发模型简单、部署单二进制 |
| 解析 / 检索 / 评测 | Python | NLP 生态（PyMuPDF、numpy、jsonschema） |
| 跨语言约定 | `contracts/`（OpenAPI + 13 个 JSON Schema） | 两侧独立演进，CI 用 `check_contracts.py` 拦契约漂移 |

**三层验证**：

| 层 | 内容 | 数量 |
|---|---|---|
| 单测 | Go 23 个 / Python 62 个 | 逻辑单元 |
| 契约 | 13 schema + examples + OpenAPI 结构 | 跨语言一致 |
| 黑盒 e2e | 真实 HTTP 链路 | 14 条（含 400/422/503 与拒答） |

CI 把这三层串成三段 job（`ci.yml:13/29/48`）：Go 构建、Python 单测+契约、Compose 配置校验。

---

## 9. 五条核心取舍

1. **先做确定性通路，再接模型**。抽取式版本先跑通"检索 → 定位 → 引用"，再接 LLM。好处是引用链路的正确性可与模型能力解耦验证。
2. **数字不让模型算**。模型只负责解释；数字必须能在被引原文中找到，否则降级。这条换来的是"数值幻觉"结构性消除。
3. **通道可插拔 + 统一接口**。四通道同签名，A/B 只改配置，不改 Agent。
4. **负结果必须留痕**。dense 弱就默认关闭，并在报告里写明"旧结论不能复用"——防止后来者（包括自己）拿过期数字讲故事。
5. **拒答是规则，不是能力**。无证据时拒绝由代码决策，不依赖模型自觉。

---

## 10. 当前边界（诚实版）

| 缺口 | 现状 |
|---|---|
| `ingest` 服务 | 仅 `/healthz`，无摄取路由；语料实际由 Python parser 直接产出 |
| LLM 覆盖 | 仅有 13 个 Go 单测（httptest 假模型）；e2e 全程 `LLM_ENABLED=false`，无真实 DeepSeek 用例 |
| `dense` 通道 | 是 LSA（语料自拟合），非预训练 embedding；已实测弱于 BM25，默认关闭 |
| 答案级指标 | `Answer faithfulness` 仍无量化，目前只到检索级 + 引用结构级 |
| 前端 | 无 Web UI，仅 HTTP API |
| `deploy/compose.yaml` | postgres / redis 已声明但当前链路未使用 |

---

## 11. 如果要继续做

按投入产出排序：

1. **真 embedding + reranker**（接口已留：`provider: openai` 注释在 `config/retrieval.yaml:51`）
2. **LLM 的 e2e**（配 key 跑一条真实链路，把三态都覆盖）
3. **答案级指标**（引用覆盖率、拒答准确率），把 README 里承诺的三个指标补齐
4. 收尾：`ingest` 落地或从架构图移除；compose 里的 pg/redis 要么用起来要么删掉
