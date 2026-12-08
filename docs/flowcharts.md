# GroundedKB 架构与流程图

> 当前流程图已更新至代码基线 **`234c80c`**（2026-12-03 结算版，含在线 Postgres/`pgvector` 语义检索、异步入库、`kbscope` 知识库隔离与加强版引用校验）。
> 想直接看图：打开 [docs/diagrams/](diagrams/)，先读 [diagrams/README.md](diagrams/README.md) 的三分钟路线；也可直接用浏览器打开 [diagrams/index.html](diagrams/index.html)。

---

## 1. 启动：`make run-local` 与 Compose 在线编排

```mermaid
flowchart TD
  subgraph local["分支 A：本地开发 make run-local"]
    direction TB
    l1["检查 .venv · 加载 .env<br/>校验端口 · make build"] --> l2["启动 retrieval :8081<br/>加载 pages.jsonl + manifest<br/>(expanded 通道)"]
    l2 --> l3["8081 /healthz 通过<br/>启动 model-gateway :8084<br/>(未启用返回 503)"]
    l3 --> l4["启动 agent :8083<br/>→ 启动 gateway :8080"]
    l4 --> l5["打印四端口并监听<br/>Ctrl-C 清理子进程"]
  end

  subgraph compose["分支 B：Docker Compose (基础 7 / 语义 8 容器)"]
    direction TB
    c1["启动基础依赖<br/>postgres :5432 · parser :8085<br/>model-gateway :8084<br/>(语义栈额外起 E5 embedding :8086)"] --> c2["启动 retrieval :8081<br/>加载 ready 分块 · 语义模式<br/>回填 384 维向量并建 HNSW (/readyz)"]
    c2 --> c3["并发就绪<br/>ingest :28082->8082 (worker + /file + /view)<br/>agent :28083->8083 (工具环 + grounding)"]
    c3 --> c4["启动 gateway :8080<br/>统一反代 /documents* · /search · /ask"]
  end
```

**读法**：本地无 Docker 体验用分支 A（[`scripts/local_stack.py`](../scripts/local_stack.py) 按依赖顺序启动并做 `/healthz` 探活）；生产与完整上传/语义检索用分支 B（[deploy/compose.yaml](../deploy/compose.yaml) 叠加 [deploy/compose.semantic.yaml](../deploy/compose.semantic.yaml)）。语义模式下 `retrieval` 启动时会先增量补全缺失向量的分块再进入 `readyz`。

代码：`scripts/run_local.sh`、`scripts/local_stack.py`、`deploy/compose.yaml`、`deploy/compose.semantic.yaml`、`Makefile:99-143`。

---

## 2. 运行时序：一次 `/ask` 的多工具与校验调用链

```mermaid
sequenceDiagram
  autonumber
  participant U as 客户端 (Bearer 令牌)
  participant G as gateway :8080
  participant A as agent :8083
  participant R as retrieval :8081
  participant M as model-gateway :8084
  participant D as DeepSeek LLM
  participant PG as PostgreSQL

  U->>G: POST /ask (question · filters · top_k)
  G->>A: 校验 kbscope 令牌 · 注入 X-Request-ID · 反代
  Note over A: 校验 question / top_k · 解析 knowledge_base_id
  A->>R: POST /search (透传令牌与 filters)
  R-->>A: hits[] (chunk_id · anchor · locator · source_url)

  alt 无命中 或 定位/库范围不合法
    A-->>U: 规则拒答 insufficient_evidence / unverified (不调模型)
  else 命中政策版本差值比较规则
    A->>R: POST /read 拉取新旧版本全文
    A-->>U: 确定性 calc 差值回答 + citations (含 url)
  else LLM_ENABLED=false
    A-->>U: 抽取式基线回答 + citations (含 url)
  else LLM_ENABLED=true
    loop 工具环 (最多 AGENT_MAX_STEPS=5 步)
      A->>M: POST /v1/chat/completions (初始证据 + 3 工具声明)
      M->>D: HTTPS + Bearer (服务端锁定模型与 key)
      D-->>M: tool_calls 或 JSON 答案
      M-->>A: 响应
      opt tool_calls: search_knowledge_base / read_page / calc
        A->>R: 二次 /search (继承原 filters) 或 /read
        Note over A: calc 执行确定性四则运算
      end
    end
    alt grounding + 引用/数值/期间校验通过
      A-->>U: status=ok / conflicting_evidence + citations (含 url)
    else 校验或解析失败
      A-->>U: 抽取式回退 + citations (含 url)
    end
  end
  A--)PG: 异步写入 agent_traces (outcome/steps/tools/耗时/token)
```

**读法**：所有请求先过 `kbscope` 令牌校验再进首轮检索；无合法证据直接在模型前拒答。启用 LLM 后模型最多在 5 步内调用 `search_knowledge_base`、`read_page`（防跨页/表格/例外条款截断）和 `calc`（防心算），最终仍须通过 [`grounding.go`](../internal/agent/grounding.go) 校验；失败则安全回退抽取式，每条 citation 均由服务端确定性拼出跳转 `url`。

代码：`services/gateway/cmd/gateway/main.go`、`internal/agent/answer.go`、`internal/agent/llm.go`、`internal/agent/tools.go`、`internal/agent/grounding.go`、`internal/agent/policy_comparison.go`。

---

## 3. 系统全景：8 服务在线架构与存储边界

```mermaid
flowchart LR
  client["客户端 / 浏览器<br/>Authorization: Bearer 令牌"]

  subgraph edge["边缘网关 (Go)"]
    gw["gateway :8080<br/>/documents* · /search · /ask<br/>kbscope 鉴权 · X-Request-ID"]
  end

  subgraph gosvc["Go 控制与编排服务"]
    ingest["ingest :8082 (宿主 :28082)<br/>上传入队 · sha256 按库去重<br/>/file (Range) · /view (行高亮)"]
    agent["agent :8083 (宿主 :28083)<br/>工具环 · grounding 校验<br/>确定性 citation.url · 写 trace"]
    mgw["model-gateway :8084<br/>模型白名单 · 注入 API key"]
  end

  subgraph pysvc["Python 解析 / 检索 / 向量"]
    parser["parser :8085<br/>PDF/MD/TXT 格式清洗<br/>原点锚 · 双模式切块"]
    ret["retrieval :8081<br/>expanded + pgvector HNSW<br/>IDF 重排 · /read · /reload"]
    emb["embedding :8086 (宿主 :18086)<br/>multilingual-e5-small<br/>384 维 /v1/embeddings"]
  end

  pg[("PostgreSQL + pgvector :5432<br/>documents · document_pages · chunks<br/>document_chunk_embeddings(HNSW)<br/>ingest_jobs · agent_traces")]
  files[("uploads 卷 + /data 只读语料<br/>原始 PDF · MD · JSONL")]
  llm["DeepSeek API"]
  evaljob["离线脚本 & 评测<br/>seed_postgres · eval · test-system"]

  client --> gw
  gw -- "/documents*" --> ingest
  gw -- "/search" --> ret
  gw -- "/ask" --> agent

  ingest -- "POST /parse" --> parser
  ingest -- "POST /reload" --> ret
  ingest --> pg
  ingest --> files

  agent -- "/search · /read" --> ret
  agent -- "/v1/chat/completions" --> mgw
  agent --> pg
  mgw -- "HTTPS + Bearer" --> llm

  ret -- "向量回填与查询" --> emb
  ret --> pg
  evaljob -. "批量灌库" .-> pg
  evaljob -. "读本地语料" .-> files
  evaljob -. "离线 A/B" .-> ret
```

**读法**：与早期骨架不同，现在全链路 **8 个容器均在线实线运行**：`ingest` 管理上传、状态机与原文件/页行浏览；`parser` 负责格式清洗、原点锚与切块；`retrieval` 与 `embedding` 协同完成 HNSW 向量和词法混合检索；`PostgreSQL + pgvector` 单库统一承接文档元数据、原文、向量、任务和追踪。

代码：`services/*/cmd/*/main.go`、`internal/ingest/*.go`、`internal/platform/kbscope/access.go`、`internal/store/schema.sql`、`workers/parser/app.py`、`workers/retrieval/app.py`、`workers/embedding/api.py`、`deploy/compose*.yaml`。

---

## 4. `/ask` 主链路：四态结局、工具环与 Grounding 校验

```mermaid
flowchart TD
  start["POST /ask (+ Bearer 令牌)<br/>question · filters · top_k"]
  scope{"kbscope 令牌<br/>& 参数合法？"}
  badreq["400 / 401 / 403<br/>规范 JSON 错误"]
  search1["agent → retrieval POST /search<br/>绑定 knowledge_base_id"]
  empty{"有命中？"}
  abstain1["拒答 A：insufficient_evidence<br/>不调用模型 · 记 trace"]
  verify["逐条 verifyHit<br/>页行合法 · anchor 在 locator 内<br/>校验文档归属本库"]
  anyok{"存在合法证据？"}
  abstain2["拒答 B：unverified<br/>不调用模型 · 记 trace"]
  cmp{"命中政策版本<br/>差值比较规则？"}
  cmpret["read_page + calc 差值<br/>输出比较结果 + citation.url"]
  enabled{"LLM_ENABLED？"}
  extractive["抽取式基线<br/>前缀标明未接入 LLM<br/>附 citation.url"]
  loop["多工具环 (≤5 步)<br/>search_knowledge_base · read_page · calc<br/>二次检索继承 kb_id 与原 filters"]
  parse{"JSON & status<br/>可解析？"}
  modelabstain["拒答 C：insufficient_evidence<br/>模型自判证据不足"]
  grounding{"grounding & 校验通过？<br/>citation 在证据池 · 主体/期间/指标一致<br/>数字有原文/calc 支撑 · 年份折叠"}
  fallback["抽取式回退<br/>前缀标明校验失败<br/>仍带 citation.url"]
  ok["status=ok / conflicting_evidence<br/>answer + citations≤3 (含 url) + trace_id"]

  start --> scope
  scope -- "否" --> badreq
  scope -- "是" --> search1 --> empty
  empty -- "否" --> abstain1
  empty -- "是" --> verify --> anyok
  anyok -- "否" --> abstain2
  anyok -- "是" --> cmp
  cmp -- "是" --> cmpret
  cmp -- "否" --> enabled
  enabled -- "否" --> extractive
  enabled -- "是" --> loop --> parse
  parse -- "否" --> fallback
  parse -- "insufficient_evidence" --> modelabstain
  parse -- "ok / conflicting_evidence" --> grounding
  grounding -- "否" --> fallback
  grounding -- "是" --> ok
```

**读法**：保留两道前闸（无命中与定位校验失败不调模型），同时补上了两个关键机制：**（1）多工具环**让模型能用 `read_page` 补全截断表格或附则、用 `calc` 避免心算；**（2）Grounding 核对**不仅查 citation ID 存在性，还联合校对主体、期间、指标、单位与政策版本比较依据。

代码：`internal/agent/answer.go`、`internal/agent/llm.go`、`internal/agent/tools.go`、`internal/agent/grounding.go`、`internal/agent/policy_comparison.go`。

---

## 5. 入库与语料生产：格式清洗、原点锚与向量回填

```mermaid
flowchart LR
  src1["在线上传 POST /documents<br/>PDF / MD / TXT + source_url<br/>category / visibility / lifecycle_status"]
  src2["离线导入 seed_postgres.py<br/>extract_pdf / ocr_pdf / extract_markdown"]
  dedupe["kbscope 写校验 & 按库去重<br/>(knowledge_base_id, sha256) 幂等"]
  queue["落盘 uploads/ · 创建 job<br/>状态 queued → parsing"]
  clean["Parser 格式清洗 (clean.py)<br/>去零宽控制符 · 多页去重页眉页脚<br/>记录每行 char_start..end 与 PDF bbox"]
  split{"chunking strategy=auto<br/>按元数据自动分流"}
  m1["page_lines<br/>财报/披露：360字 / 80重叠"]
  m2["section_clauses<br/>政策/治理：按章节条款切分<br/>+ 表格/代码块原子保护"]
  chunkout["生成 chunk_id = doc:pN:cN<br/>text (原文校验) + index_text (带章节路径)"]
  pgsave[("PostgreSQL indexing → ready<br/>documents · pages (source_anchors)<br/>document_chunks")]
  reload["触发 retrieval POST /reload<br/>按 embedding_key + input_hash<br/>增量算 E5 向量写 HNSW · 切换快照"]

  src1 --> dedupe --> queue --> clean --> split
  src2 -. "批量写入" .-> pgsave
  split -- "财报/年报" --> m1 --> chunkout
  split -- "policy/governance" --> m2 --> chunkout
  chunkout --> pgsave --> reload
```

**读法**：文本清洗与原点锚提取都集中在入库前的 `Parser` 阶段，确保入库的 `document_pages.text`、`char_start..char_end`、PDF `bbox` 与分块 `line_start..line_end` 使用同一坐标系。热重载时仅对新增或文本变更的分块调用 E5 API，保证重启与重复导入幂等。

代码：`internal/ingest/handler.go`、`internal/ingest/worker.go`、`workers/parser/clean.py`、`workers/parser/app.py`、`core/retrieval/chunking.py`、`workers/retrieval/pg_vector.py`、`scripts/seed_postgres.py`。

---

## 6. 检索内部：双域词表与 `pgvector` HNSW 重排

```mermaid
flowchart TD
  req["POST /search<br/>query · filters · top_k"]
  auth["kbscope 校验令牌<br/>强制注入 knowledge_base_id"]
  norm["normalize_filters<br/>document_id / company / year / doc_type<br/>category / visibility / lifecycle_status"]
  mode{"RETRIEVAL_CHANNEL"}
  both["在线默认 pgvector-rerank<br/>双路同库召回"]

  lex["词法通道 expanded (库内词频 BM25)<br/>finance 域：财务词表 + 报表页先验 α=0.3<br/>policy 域：制度词表 · 零报表偏置"]
  vec["语义通道 pgvector HNSW (384 维 E5)<br/>SQL 内按 kb_id 与元数据过滤<br/>校对 input_hash 与 min_similarity"]
  fuse["加权 RRF 融合 (按 chunk_id)<br/>expanded×1.0 + pgvector×dense_weight<br/>(仅向量命中需过 semantic_only 门槛)"]
  rerank["IDF 词覆盖率重排<br/>score × (1 + rerank_weight × coverage)"]
  win["top_k 切窗 window_for_lines<br/>前后 2 行 / ≤900 字符"]
  resp["hits[] 返回<br/>chunk_id · locator · anchor · anchor_text<br/>channels · matched_terms · source_url"]

  req --> auth --> norm --> mode
  mode -- "离线 / 基础：expanded" --> lex --> win
  mode -- "纯向量：pgvector" --> vec --> win
  mode -- "混合+重排" --> both
  both --> lex
  both --> vec
  lex --> fuse
  vec --> fuse
  fuse --> rerank --> win --> resp
```

**读法**：在线语义编排默认启用 `pgvector-rerank`：词法与向量都在同一知识库范围内检索，按 `chunk_id` 做 RRF 融合后再乘上稀缺词覆盖率（IDF coverage）重排，既解决政策口语同义泛化，又防止弱语义候选把精确指标词第一名挤掉。离线开发仍可独立运行 `expanded` 通道。

代码：`workers/retrieval/access.py`、`workers/retrieval/app.py`、`workers/retrieval/index.py`、`workers/retrieval/filters.py`、`workers/retrieval/fusion.py`、`workers/retrieval/pg_vector.py`、`config/retrieval.yaml`。

---

## 7. 评测闭环：检索 + 端到端 `/ask` 双层回归

```mermaid
flowchart LR
  d1["检索数据集<br/>finance_midea_v1 (10 题)<br/>finance_crossdoc_v1 (40 题 / 2201 页)"]
  d2["问答评测集<br/>enterprise_kb_v1 (13 题)<br/>enterprise_kb_v2 (18 题：表格/政策/calc/诱饵负例)"]
  fp["五指纹校验 (sha256)<br/>corpus · config · terms · cases · git"]
  r1["run_retrieval / run_ab / run_crossdoc<br/>expanded vs pgvector vs hybrid vs rerank"]
  r2["run_answer (抽取式 & DeepSeek LLM)<br/>支持直连在线 Compose /ask 评测"]
  m1["检索指标<br/>page/chunk Hit@4 · Recall@4<br/>MRR · nDCG@10 · hard_neg · p95 延迟"]
  m2["答案指标<br/>pass_rate · citation_prec/rec<br/>faithfulness · abstention · false_answer_rate"]
  out["报告产出<br/>eval-results/*.md/*.json<br/>结算基准：跨文档 0.875 · v2 LLM 18/18"]

  d1 --> r1 --> m1 --> out
  d2 --> r2 --> m2 --> out
  fp -. "防口径漂移" .-> out
```

**读法**：评测从原先单纯的检索 Hit@4 升级为**“检索 + 端到端问答”双层闭环**。检索口径对比 `expanded` 与 `pgvector-rerank`；问答口径用 `enterprise_kb_v2` 专门卡住表格完整性、政策跨版本对比与“带关键词诱饵的负例拒答”（当前 LLM 模式 `18/18`、抽取式 `17/18`、负例误答率 `0/5`）。

代码：`eval/run_retrieval.py`、`eval/run_crossdoc.py`、`eval/run_answer.py`、`eval/fingerprint.py`、`eval/datasets/*.json`、`docs/milestone-settlement-2026-12.md`。

---

## 8. 交付与验证：CI 三段 + 独立端口黑盒验证

```mermaid
flowchart LR
  src["代码提交 / PR"]

  subgraph ci["GitHub Actions (.github/workflows/ci.yml)"]
    gojob["Go job<br/>make test (46 个测试) · vet · build"]
    pyjob["Python job<br/>check_contracts.py<br/>pytest workers eval (109 passed)"]
    composejob["Compose job<br/>make compose-config<br/>校验基础 + 语义双编排"]
  end

  contracts["契约层<br/>OpenAPI 3.1.0 + 13 JSON Schema<br/>11 examples · 81 eval cases"]

  subgraph localdev["本地端到端验收"]
    sys["make test-system (local_stack.py)<br/>独立端口 18080–18084<br/>16 条黑盒 HTTP 用例 → eval-results/system.md"]
    live["Compose 实机验收<br/>基础 7 容器 / 语义 8 容器 up --build<br/>上传回填 · HNSW · 双库令牌隔离"]
  end

  src --> gojob
  src --> pyjob
  src --> composejob
  pyjob --> contracts
  src -. "本地运行" .-> sys
  src -. "实机验证" .-> live
```

**读法**：CI 负责 Go 单测与构建、Python 109 项测试、契约 81 条用例结构检查和双 Compose 编排校验；本地 `make test-system` 由 `local_stack.py` 在偏移端口拉起独立进程栈跑 16 条黑盒系统测试（不与在线 Compose 冲突），高阶改动再通过真实 Postgres + E5 容器完成实机联调。

代码：`.github/workflows/ci.yml`、`scripts/check_contracts.py`、`scripts/local_stack.py`、`scripts/run_system_tests.sh`、`tests/e2e/cases.json`、`Makefile`。

---

## 9. 如果只能讲一张图（M2+ 全景一页版）

```mermaid
flowchart LR
  up["PDF/MD/TXT<br/>上传或导入"] --> ing["ingest + parser<br/>洗格式 · 原点锚 · 双模式切块"] --> pg[("Postgres + E5<br/>pgvector HNSW")]

  q["问题 (+ kbscope 令牌)"] --> gw["gateway"] --> ag["agent"]
  ag --> ret["retrieval<br/>expanded + pgvector<br/>RRF + IDF 重排"]
  pg -. "热重载 / 查向量" .-> ret
  ret --> ev["chunk + anchor<br/>页码 · 行区间 · url"]
  ev --> gate{"本库合法证据？"}
  gate -- "否" --> refuse["规则拒答<br/>不调模型 · 0 citation"]
  gate -- "是" --> loop["多工具环 + DeepSeek<br/>search · read_page · calc"]
  loop --> verify{"grounding 校验<br/>数值/主体/期间/引用？"}
  verify -- "否" --> fallback["抽取式回退<br/>仍带可点击 citation"]
  verify -- "是" --> answer["答案 + citation.url<br/>可跳 /view 或 /file"]

  classDef good fill:#e8f5e9,stroke:#2e7d32,color:#1b5e20
  classDef warn fill:#fff8e1,stroke:#f9a825,color:#6d4c41
  classDef bad fill:#fbe9e7,stroke:#c62828,color:#b71c1c
  class answer good
  class fallback warn
  class refuse bad
```

一句话概括当前版本：

> 文档经 `ingest + parser` 洗净格式、提取字符/PDF 坐标原点锚与双模式分块后写入 `PostgreSQL + pgvector`；问答请求经 `kbscope` 隔离后先过规则前闸，有证据再进 `search / read_page / calc` 多工具环，最后用数值与证据边界 `grounding` 兜底（失败回退抽取式），输出每条结论都能点回 `(文档, 页码, 行区间, url)`。

---

## 附：导出图

[docs/diagrams/](diagrams/) 下保留同名 `.png` 与 `.svg`（`01`–`09`），源文件即为本文各 Mermaid 代码块。
