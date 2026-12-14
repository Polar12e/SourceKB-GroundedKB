# 简历项目段 ↔ 代码对照

> 用途：面试前自查 / 被追问时快速定位。所有行号基于 `a276b40`（2026-11-19 20:07）。
> 约定：**⚠ = 简历表述比代码强，需准备说法**；**✓ = 代码与表述完全一致**。

---

## 0. 一句话总览

| 简历分句 | 断言 | 落到哪个文件 |
|---|---|---|
| 「检索可评测 / 答案可引用 / 无证据可拒答」 | 三条产品级承诺 | `eval/`、`internal/agent/`、`contracts/schemas/` |
| 「Go 侧四个独立服务」 | 服务化骨架 | `services/{gateway,agent,ingest,model-gateway}/cmd/*/main.go` |
| 「Python 侧解析、检索、评测」 | worker 划分 | `workers/{parser,retrieval,embedding}`、`eval/` |
| 「Gateway → Agent → Retrieval 端到端」 | 可运行链路 | `Makefile:39 run-local` + `tests/e2e/` |

---

## 1. 开头段（lead）

> 把「检索可评测、答案可引用、无证据可拒答」做成可运行服务的 RAG 链路：Go 侧四个独立服务负责网关、Agent 与摄取编排，Python 侧负责解析、检索与评测；已打通 Gateway → Agent → Retrieval 的本地端到端切片。

### 1.1 「Go 侧四个独立服务」⚠

| 服务 | 文件 | 行数 | 实际能力 |
|---|---|---:|---|
| gateway | `services/gateway/cmd/gateway/main.go` | 39 | **真**：把 `/search` 反代到 retrieval(8081)、`/ask` 反代到 agent(8083) |
| agent | `services/agent/cmd/agent/main.go` | 37 | **真**：`POST /ask` → `internal/agent.Handler` |
| model-gateway | `services/model-gateway/cmd/model-gateway/main.go` | 22 | **真**：`POST /v1/chat/completions` → `internal/modelgateway`，转 `https://api.deepseek.com` 并注入 `Authorization: Bearer <key>`（`handler.go:46`、`:107`） |
| ingest | `services/ingest/cmd/ingest/main.go` | 15 | **⚠ 骨架**：只有 `service.Run(...)`，即只有 `/healthz`，**没有任何摄取路由** |

**问题**：简历写「负责网关、Agent 与**摄取编排**」，但 ingest 是占位。

**建议改法**（三选一）：
- 保守：`Go 侧四个服务骨架（Gateway / Agent / Model-Gateway 已实现，Ingest 占位）`
- 中性：`Go 侧四个独立服务，含网关反代、Agent 编排与模型网关`
- 激进：保持原文，但准备好回答「摄取链路目前还是 Python parser 直接产语料，ingest 服务留了位置」

### 1.2 「Python 侧负责解析、检索与评测」✓

- 解析：`workers/parser/extract_pdf.py` + `ocr_pdf.py`（10 份文档中 3 份走 OCR）
- 检索：`workers/retrieval/app.py`，uvicorn 起在 8081（`Makefile:124`）
- 评测：`eval/run_crossdoc.py`、`eval/run_retrieval.py`、`eval/fingerprint.py`

### 1.3 「已打通 Gateway → Agent → Retrieval」✓

`tests/e2e/cases.json` 里 `search_expanded_hit`、`ask_extractive_answer` 走的就是 gateway → 下游服务的真实 HTTP 链路。

---

## 2. Bullet 1：LLM 生成 + 证据校验的三态作答

> 接入 DeepSeek（temperature=0、强制 JSON），`/ask` 区分生成 / 抽取式回退 / 拒答；citation 必须命中本次检索的 chunk，答案中每个数字须能在被引原文中找到（支持百万元→亿元换算与中文数字年份），任一校验失败即降级；无命中或定位不合法时不调用模型、直接拒答且不返回任何 citation。

### 2.1 「接入 DeepSeek（temperature=0、强制 JSON）」✓

`internal/agent/llm.go:115` `answerWithLLM()`：

```go
requestBody := chatRequest{
    Model:       "deepseek-chat",   // llm.go:140
    Temperature: 0,                 // llm.go:141 —— 去掉采样随机性，保证同证据同答案
    MaxTokens:   1024,
}
```

强制 JSON 靠 **system prompt**（`llm.go:131`）而不是 `response_format`：

```go
"Return ONLY a JSON object with keys: answer (string), citations (array of exact chunk ids), status (\"ok\" or \"insufficient_evidence\"). " +
"Do not include markdown fences."
```

代码还会兜底剥掉 ```json 围栏（`llm.go` 中 `TrimPrefix(raw, "```json")`）。

> 追问预备：「为什么不用 function calling / response_format？」→ 走的是 OpenAI 兼容端点，JSON 模式在网关侧不一定通；prompt + 解析失败即降级，比依赖服务端特性更稳。

### 2.2 「三态：生成 / 抽取式回退 / 拒答」✓

`internal/agent/answer.go` 的 `ServeHTTP` 是唯一分叉点：

| 结局 | 触发 | 代码位置 |
|---|---|---|
| 拒答 `insufficient_evidence` | 检索 0 命中 | `answer.go:181-187`，**不调用模型**，`Citations: []citation{}` |
| 拒答 `unverified` | 命中存在但全部 `verifyHit` 失败 | `answer.go:190-206`，同样不调模型 |
| 生成 `ok` | LLM 返回并通过全部校验 | `llm.go:230` |
| 抽取式回退 `ok` | LLM 未启用，或调用/解析/校验失败 | `answer.go:231-238`，`warning = fallbackWarning` |

三种前缀常量（`extractiveWarning` / `fallbackWarning` / 拒答文案）让**结局对调用方可见**，不是静默降级。

### 2.3 「citation 必须命中本次检索的 chunk」✓

`llm.go:195-205`：

```go
hit, ok := byID[id]        // byID 只装了本次 hits 的 chunk_id
if !ok {
    return answer{}, fmt.Errorf("model cited unknown chunk: %s", id)
}
```

模型编造 `[chunk_999]` 会直接让整次生成作废，落到抽取式回退。

### 2.4 「每个数字须在被引原文中找到」⚠（细节比字面窄）

`llm.go:209-217`：

```go
groundedText := citedText + "\n" + foldChineseYears(citedText)
for _, number := range numberPattern.FindAllString(parsed.Answer, -1) {
    if !numberSupported(number, groundedText) { ... }
}
```

`numberSupported()`（`llm.go:93`）只做三件事：

1. 子串直接命中；
2. 数值相等（`nearlyEqual`，容差 `1e-6`）；
3. **×100 / ÷100 两个方向的数量级换算**。

> **⚠ 注意**：所谓「百万元→亿元换算」本质是 ×100 这一条特例（130,115 百万元 = 1,301.15 亿元），**不是通用单位换算**。若被问「那元/万元呢？」——诚实答：只覆盖两位数量级差，其余靠字符串命中；这是刻意的保守设计，宁可误杀让模型重答，也不放过无依据数字。

`foldChineseYears()`（`llm.go:70`）用正则 `[〇零○一二三四五六七八九]{4}` 把「二零二五」折成「2025」，再与原文比对。

### 2.5 「无命中或定位不合法时不调用模型」✓

`verifyHit()`（`answer.go:248`）四项检查：

```go
quote == "" || hit.Score <= 0 || len(hit.MatchedTerms) == 0   → false
hit.Locator.Page < 1 || hit.Anchor.LineStart < 1 || ...       → false
hit.Anchor.LineStart < hit.Locator.LineStart                  → false  // anchor 必须落在上下文窗口内
hit.Anchor.LineEnd > hit.Locator.LineEnd                      → false
```

前两态都带 `slog.Info("llm skipped", ...)`，日志可证明「确实没调模型」。

---

## 3. Bullet 2：统一通道接口 + 证据级候选

> BM25（中文 bigram）/ 概念重写 / 向量召回 / RRF 由同一接口隔离，替换通道不改 Agent 与工具层；候选下沉到 chunk 级并保留 anchor 与通道票数，页面分组后置，避免「页对、chunk 错」被平均掉。

### 3.1 「中文 bigram」✓

`core/text.py:23` `tokenize()`：数字/ASCII 词整体保留，中文按**字符二元组**切（`run[i:i+2]`），因为中文无空格且项目零依赖（不想引 jieba）。

### 3.2 「四路 · 同一接口隔离」✓

`workers/retrieval/pipeline.py:58` `build_channel()` 按名字分发：

```python
if name == "bm25":     return BM25Index.from_pages(...)      # :88
if name == "expanded": return BM25Index.from_pages(..., profile=...)  # :91
if name == "dense":    return DenseIndex.from_pages(...)     # :105
if name == "hybrid":   return HybridIndex(sub_channels, k=..., depth=...)  # :116
```

四者都实现 `search()`，所以**上层 `app.py` 和 Go 侧 agent 完全不感知通道类型**——这就是"替换通道不改 Agent"的依据。

### 3.3 「chunk 级 + anchor + 票数」✓

- `workers/retrieval/index.py:42` `ChunkHit`：`chunk_id`(:49)、`anchor_start/anchor_end/anchor_text`(:58-60)，`to_dict()` 输出 `anchor: {line_start, line_end}`(:80-82)
- `workers/retrieval/fusion.py`：`votes: dict[str, set[str]]`(:59)，键是 `hit.chunk_id`(:70)，每路命中就 `votes.add(name)`(:76)，最终 `channels=tuple(sorted(...))`(:94) → 响应里每个 chunk 带"谁投的票"

### 3.4 「页面分组后置」✓

`workers/retrieval/index.py:228` 有一条明确注释：

```python
# Rank chunks, not pages. Page/document grouping happens in the
```

含义：排序阶段不做页级折叠，避免「页对了但 chunk 错了」被页级平均掩盖；分组留到展示层。

---

## 4. Bullet 3：用数据否掉两个假设

> chunk 级 + prior 修正后，Hybrid 的 page Hit@4 0.850 未超过单路概念重写（0.875，腾讯由 0.867 降至 0.800），LSA 的 chunk 口径又比 page 低 0.10 —— 两者都没进默认，默认通道仍是 expanded。

| 数字 | 出处 |
|---|---|
| Hybrid page Hit@4 = 0.850 | `eval/reports/channels_crossdoc_v1.md:23` |
| expanded = 0.875 | 同上 `:21` |
| 腾讯 bm25 0.867 → hybrid 0.800 | 同上 `:29`、`:32` |
| LSA page 0.675 / chunk 0.575（差 0.100） | 同上 `:22` |
| 默认通道 = expanded | `config/retrieval.yaml:1` |
| prior 为乘性 α=0.3 | `config/retrieval.yaml:40` + `workers/retrieval/index.py:239-242` |

代码印证：`score *= 1.0 + prior`（`index.py:242`），注释写明"config value is alpha, not a fixed bonus"——即旧的 `+18` 已被废弃。

> 追问预备：「为什么 hybrid 反而更差？」→ 融合把 dense 的低质量排名带进来；expanded 的 prior 只作用于词法层，信号更干净。

---

## 5. Bullet 4：可复现的评测体系

> 四通道 A/B、page 与 chunk 双口径、29/11 的 dev-holdout 切分与 hard negatives，并记录 corpus / config 指纹，同一份改动可复算出同一结论。

| 断言 | 代码 / 数据 |
|---|---|
| 四通道 A/B | `eval/run_crossdoc.py:42 run_channel()` 逐通道跑同一批 cases |
| page/chunk 双口径 | `:32-38` 同时聚合 `recall_at_k` 与 `chunk_recall_at_k`、`ndcg_at_10` |
| 29/11 切分 | `eval/datasets/finance_crossdoc_v1.json` 每 case 带 `split`；`:55` 按 `split:{dev|holdout}` 分组 |
| hard negatives | 同上，指标 `hard_negative_hits`（`:38`） |
| 指纹 | `eval/fingerprint.py:35 fingerprint()`，`sha256_file`(:13) + `git_rev`(:21)，覆盖 corpus / config / terms / cases / git |

报告头部的 `corpus_sha256`、`config_sha256` 就是这对指纹——**同指纹 + 同 cases ⇒ 同结论**，这是"复现"的具体含义。

---

## 6. Bullet 5：契约与工程闭环

> 两侧只通过 OpenAPI + JSON Schema 交互，跨语言改动由契约校验在 CI 拦截；CI 分三段（Go vet/test/build、Python 单测 + 契约校验、Compose），14 条黑盒测试覆盖健康检查、过滤、拒答与 400/422 错误码。

### 6.1 「OpenAPI + JSON Schema」✓

- `contracts/openapi.yaml`（139 行）
- `contracts/schemas/*.schema.json` 共 **13 个**：document / chunk / locator / evidence / citation / answer / search-request / search-response / search-hit / eval-case / eval-result / error / health

### 6.2 「契约校验在 CI 拦截」✓

`scripts/check_contracts.py:27`：`Draft202012Validator.check_schema()`(:34) 校验每个 schema 合法性，再校验 `contracts/examples/` 与 OpenAPI 结构；CI 在 `:43-44` 调用。

### 6.3 「CI 分三段」✓

`.github/workflows/ci.yml`：

| job | 行 | 内容 |
|---|---|---|
| `go` | :13-27 | `make test` / `make vet` / `make build` |
| `python` | :29-46 | 装依赖 → `check_contracts.py` → `pytest workers eval` |
| `compose` | :48- | `docker compose -f deploy/compose.yaml config` |

### 6.4 「14 条黑盒测试」✓

`tests/e2e/cases.json`（14 条，`report.md` 记 14/14 passed）：

| 类别 | 用例 |
|---|---|
| 健康检查 ×4 | `health_{gateway,retrieval,agent,model_gateway}` |
| 检索 ×5 | `search_expanded_hit`（校验 hits 带 anchor/channels）、`search_metadata_filter`、`search_oov_empty`、`search_unknown_filter_error`(**400**)、`search_empty_query_validation`(**422**) |
| 问答 ×4 | `ask_extractive_answer`、`ask_metadata_filter`、`ask_abstains_oov`（`citations_count: 0`）、`ask_empty_question`(**400**) |
| 模型网关 ×1 | `llm_disabled` → **503** `llm_disabled` |

---

## 7. 覆盖矩阵：哪些断言靠什么测

| 断言 | 单测 | e2e | 说明 |
|---|---|---|---|
| 三态分叉 | ✅ `answer_test.go`（13 个 Test） | ⚠ 仅覆盖抽取/拒答 | e2e 里 `LLM_ENABLED` 未开 |
| citation 必须命中检索 chunk | ✅ `TestLLMAnswerMustCiteKnownChunk` / `TestLLMFallsBackWhenCitationIsUnknown` | ❌ | 用 `httptest` 假模型 |
| 数字 grounding | ✅ `TestLLMRejectsNumberAbsentFromCitedEvidence`、`TestLLMAcceptsUnitConversionWhenNumberIsGrounded`、`TestLLMAcceptsYearWrittenInChineseNumerals` | ❌ | |
| 无证据不调模型 | ✅ `TestAbstainsWithoutCallingModelWhenNoHits`、`TestAbstainsWhenEvidenceIsUnverified` | ✅ `ask_abstains_oov` | |
| 通道/契约/CI | ✅ 各包单测 | ✅ 14 条 | |

> **⚠ 关键缺口**：**没有一条 e2e 跑通真实 DeepSeek**（`llm_disabled` 期望 503，`ask_extractive_answer` 期望回答含"抽取式"）。LLM 路径全靠 `httptest` 假模型验证。
> 被问「LLM 那套真跑过吗」时，正确答法：单测用假模型覆盖协议与校验规则，真实调用需配 `DEEPSEEK_API_KEY` + `LLM_ENABLED=true`；**不要含糊说"跑通了"**。

---

## 8. 被追问时的最短答法

| 问题 | 答法（锚在代码上） |
|---|---|
| 为什么要温度 0 | `llm.go:141`，同一证据下答案可复现，评测才有意义 |
| 模型编造引用怎么办 | `llm.go:195` 未知 chunk 直接报错 → `answer.go:231` 回退抽取式 |
| 数字怎么能保证没幻觉 | `llm.go:209` 每个数字回查被引原文，×100 与中文年份都折叠后比 |
| 为什么不直接信模型说"证据不足" | 模型说 `insufficient_evidence` 时仍返回空 citations（`llm.go:175`），但**入口处的无命中/未验证判断在模型之前**（`answer.go:181`/`:190`） |
| hybrid 为什么不用 | `reports:23` vs `:21`，0.850 < 0.875，且有腾讯单点退化 |
| 评测怎么保证可复现 | `fingerprint.py` 记录 corpus/config/terms/cases/git 五个 sha，报告头可核对 |
