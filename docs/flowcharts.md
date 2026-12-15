# GroundedKB 架构与流程图

> 当前流程图已更新至 **`2026-12-14` 工作区最新实现**（覆盖 `e829a74` 与轻量事实执行、披露恢复、入库租约恢复、快照原子发布及双口径事实评测）。
> 想直接看图：打开 [docs/diagrams/](diagrams/)，先读 [diagrams/README.md](diagrams/README.md) 的三分钟路线；也可直接用浏览器打开 [diagrams/index.html](diagrams/index.html)。

---

## 1. 启动：`make run-local` 与 Compose 在线编排

```mermaid
flowchart TD
  subgraph local["分支 A：本地开发 make run-local"]
    direction TB
    l1["检查 .venv · 加载 .env<br/>校验端口 · make build"] --> l2["启动 retrieval :8081<br/>加载 pages.jsonl + manifest<br/>(expanded 通道)"]
    l2 --> l3["8081 /healthz 通过<br/>启动 model-gateway :8084<br/>(未启用返回 503)"]
    l3 --> l4["启动 agent :8083 (FACT_ENGINE_MODE)<br/>→ 启动 gateway :8080 (含 GET / UI)"]
    l4 --> l5["打印四端口并监听<br/>Ctrl-C 清理子进程"]
  end

  subgraph compose["分支 B：Docker Compose (基础 7 / 语义 8 容器)"]
    direction TB
    c1["启动基础依赖<br/>postgres :5432 · parser :8085<br/>model-gateway :8084<br/>(语义栈额外起 E5 embedding :8086)"] --> c2["启动 retrieval :8081<br/>回填 384 维 E5 向量 · Publisher 建快照<br/>确认 visible 后通过 /readyz"]
    c2 --> c3["并发就绪<br/>ingest :28082->8082 (租约恢复 · /file · /view)<br/>agent :28083->8083 (规划 · 4工具环 · fact_lite)"]
    c3 --> c4["启动 gateway :8080<br/>Web UI (GET /) · 反代 /documents* · /search · /ask"]
  end
```

**读法**：本地无 Docker 体验用分支 A（[`scripts/local_stack.py`](../scripts/local_stack.py) 按依赖顺序启动并做 `/healthz` 探活）；完整入库恢复、原文件预览与语义检索用分支 B（[deploy/compose.yaml](../deploy/compose.yaml) 叠加 [deploy/compose.semantic.yaml](../deploy/compose.semantic.yaml)）。`retrieval` 启动及热重载由 `Publisher` 校验分块完整性、回填缺失向量并原子切换快照后才确认文档 `visible`。

代码：`scripts/run_local.sh`、`scripts/local_stack.py`、`deploy/compose.yaml`、`deploy/compose.semantic.yaml`、`workers/retrieval/publication.py`、`Makefile`。

---

## 2. 运行时序：一次 `/ask` 的规划、多工具与事实恢复链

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
  Note over A: 校验参数 · LLM_ENABLED=false 走抽取式并标 disabled
  A->>R: POST /documents 拉取调用方过滤内的可用目录
  A->>M: planIntake 规划意图/改写/推断过滤 (402 冷却则跳过)
  A->>R: executeIntakeRetrieval 初检 POST /search
  R-->>A: verifyHit 核验后的初检证据池 hits[]

  loop 4 工具环 (最多 AGENT_MAX_STEPS=8 步，末步禁工具)
    A->>M: POST /v1/chat/completions (目录 · 规划 · 证据 · 4 工具)
    M->>D: HTTPS + Bearer (若 402 则触发进程内 60s 冷却)
    D-->>M: tool_calls 或 JSON 草稿
    M-->>A: 响应
    opt list_documents / search_knowledge_base / read_page / calc
      A->>R: 列目录 / 二次 /search (不放宽调用方过滤) / /read
      Note over A: calc 确定性四则计算；新证据写入请求池
    end
  end

  alt checkAnnualDraft 命中年报比率 (enforce)
    A-->>U: 绑定合并表 · math/big.Rat 重算 + citation.url
  else 算式检查 + grounding 数值/单位/主体校验通过
    A-->>U: status=ok / conflicting_evidence + citation.url
  else 模型不可用(402)/超步/校验拒收 → recoverDisclosure
    opt 预算 2.5s 内补查一次 recover_header 或 recover_search
      A->>R: /read 验锚点补表头 或 限定 document_id 二次 /search
    end
    A-->>U: fact_recovered / 政策比较 / 抽取式回退 / 规则拒答
  end
  Note over U,A: 响应头附带 X-Model-Status: available / unavailable / disabled
  A--)PG: 异步写入 agent_traces (outcome/steps/tools/耗时/token)
```

**读法**：`serveLLM` 先拉取本库可访问目录并做 `planIntake`（若模型 402 冷却则安全跳过），随后以“不放宽调用方过滤”为边界执行初检与最多 8 步的 4 工具环。模型返回草稿后先经 [`fact_lite.go`](../internal/agent/fact_lite.go) 检查年度三大比率并重算，再过 [`grounding.go`](../internal/agent/grounding.go) 核验；一旦上游 402 不可用或草稿被拒，[`recovery.go`](../internal/agent/recovery.go) 在 2.5 秒预算内尝试从已验证证据恢复，最后均附 `X-Model-Status` 与异步追踪。

代码：`services/gateway/cmd/gateway/main.go`、`internal/agent/answer.go`、`internal/agent/intake.go`、`internal/agent/llm.go`、`internal/agent/tools.go`、`internal/agent/fact_lite.go`、`internal/agent/recovery.go`、`internal/agent/grounding.go`。

---

## 3. 系统全景：8 服务在线架构、Web UI 与发布边界

```mermaid
flowchart LR
  client["客户端 / 浏览器<br/>Web UI · Bearer 令牌"]

  subgraph edge["边缘网关 (Go)"]
    gw["gateway :8080<br/>GET / (Web UI) · kbscope 鉴权<br/>/documents* · /search · /ask"]
  end

  subgraph gosvc["Go 控制与编排服务"]
    ingest["ingest :8082 (宿主 :28082)<br/>上传去重 · 租约恢复 worker<br/>/file (Range) · /view (行高亮)"]
    agent["agent :8083 (宿主 :28083)<br/>intake · 4 工具环 · fact_lite<br/>recovery · grounding · trace"]
    mgw["model-gateway :8084<br/>模型白名单 · 注入 API key"]
  end

  subgraph pysvc["Python 解析 / 检索 / 向量"]
    parser["parser :8085<br/>PDF/MD/TXT 格式清洗<br/>原点锚 · 双模式切块"]
    ret["retrieval :8081<br/>expanded + pgvector HNSW<br/>Publisher 原子快照热切换"]
    emb["embedding :8086 (宿主 :18086)<br/>multilingual-e5-small<br/>384 维 /v1/embeddings"]
  end

  pg[("PostgreSQL + pgvector :5432<br/>documents (status / index_status)<br/>ingest_jobs (lease_until)<br/>pages · chunks · embeddings · traces")]
  files[("uploads 卷 + /data 语料<br/>原始 PDF · MD · JSONL")]
  llm["DeepSeek API"]
  evaljob["离线脚本 & 验收<br/>seed_postgres · eval<br/>test-system · test-ingest"]

  client --> gw
  gw -- "/documents*" --> ingest
  gw -- "/search" --> ret
  gw -- "/ask" --> agent

  ingest -- "/parse" --> parser
  ingest -- "/reload" --> ret
  ingest --> pg
  ingest --> files

  agent -- "/documents · /search · /read" --> ret
  agent -- "/v1/chat/completions" --> mgw
  agent --> pg
  mgw -- "HTTPS + Bearer" --> llm

  ret -- "向量回填与查询" --> emb
  ret --> pg
  evaljob -. "灌库 / 崩溃恢复" .-> pg
  evaljob -. "本地语料" .-> files
  evaljob -. "检索 / 问答评测" .-> ret
```

**读法**：8 个核心容器全部实线在线协同：`gateway` 额外承担 `GET /` Web UI（[`internal/gatewayui`](../internal/gatewayui/handler.go)）；`ingest` 与 `retrieval` 通过 PostgreSQL 中的 `ingest_jobs.lease_until` 与 `documents.index_status` 解耦持久化与索引可见性；`agent` 在 4 工具环之外集成 `intake`、`fact_lite` 与 `recovery`。

代码：`services/*/cmd/*/main.go`、`internal/gatewayui/handler.go`、`internal/ingest/*.go`、`internal/agent/*.go`、`internal/store/schema.sql`、`workers/parser/app.py`、`workers/retrieval/{app.py,publication.py}`、`workers/embedding/api.py`。

---

## 4. `/ask` 决策链路：规划初检、4 工具环、轻量事实验证与恢复

```mermaid
flowchart TD
  start["POST /ask (+ Bearer 令牌)<br/>question · filters · top_k"]
  scope{"kbscope 令牌<br/>& 参数合法？"}
  badreq["400 / 401 / 403<br/>规范 JSON 错误"]
  enabled{"LLM_ENABLED？"}

  extsearch["serveExtractive<br/>/search → verifyHit"]
  extgate{"命中且定位合法？"}
  extcmp{"命中政策比较规则？"}
  extout["抽取式基线 / 政策差值<br/>或 insufficient_evidence / unverified<br/>(X-Model-Status: disabled)"]

  intake["拉取 /documents 目录 → planIntake<br/>executeIntakeRetrieval 初检<br/>(仅可放宽推断过滤，不放宽调用方过滤)"]
  loop["4 工具环 (≤8 步，末步禁工具)<br/>list_documents · search_knowledge_base<br/>read_page · calc (402 触发 60s 冷却)"]
  chatok{"模型返回有效<br/>状态与文本？"}
  modelabstain["模型拒答<br/>insufficient_evidence (citations=[])"]

  citecheck["校验 pool 引用 ID<br/>& 请求主体覆盖"]
  factlite{"checkAnnualDraft 命中年报比率？<br/>(毛利率 / 资产负债率 / 营收同比)"}
  rat["enforce：绑定完整表<br/>math/big.Rat 重算并统一渲染<br/>(batch 内冲突 → conflicting_evidence)"]
  grounding{"算式一致 & grounding 通过？<br/>数字 · 单位/量纲转换<br/>calc 支撑 · 年份折叠"}
  ok["llm_ok / fact_verified / fact_repaired<br/>answer + citations + X-Model-Status"]

  recover{"recoverDisclosure<br/>(年报完整表 / 唯一目录披露<br/>2.5s 预算补 header 或补搜)"}
  recok["fact_recovered / fact_conflict<br/>(shadow 模式仅记日志不替换)"]
  fallback["compareLodging 政策比较<br/>→ 抽取式回退或规则拒答"]

  start --> scope
  scope -- "否" --> badreq
  scope -- "是" --> enabled
  enabled -- "否" --> extsearch --> extgate
  extgate -- "否" --> extout
  extgate -- "是" --> extcmp --> extout

  enabled -- "是" --> intake --> loop --> chatok
  chatok -- "insufficient_evidence" --> modelabstain
  chatok -- "ok / conflicting" --> citecheck --> factlite
  factlite -- "是 (enforce 决策)" --> rat
  rat -- "冲突/重算" --> ok
  rat -- "无完整证明" --> grounding
  factlite -- "否 / shadow" --> grounding
  grounding -- "通过" --> ok

  chatok -- "402/超步/解析失败" --> recover
  citecheck -- "引用/主体失败" --> recover
  grounding -- "校验失败" --> recover
  recover -- "命中完整证明 (enforce)" --> recok
  recover -- "无证明 / shadow" --> fallback
```

**读法**：与此前最大的演进是三条防线分层协作：**（1）4 工具环**允许模型在初始 0 命中时先调 `list_documents` 再定向阅读；**（2）`fact_lite.go`**针对“数字在原文、页码也对，但选错母公司/合并列”的错列幻觉，用表头+双年双列绑定并用 `math/big.Rat` 重算渲染；**（3）`recovery.go`** 在 402 故障或草稿被拒时，从受限检索证据独立恢复，绝不读取被拒草稿或评测标注。

代码：`internal/agent/answer.go`、`internal/agent/intake.go`、`internal/agent/llm.go`、`internal/agent/tools.go`、`internal/agent/fact_lite.go`、`internal/agent/recovery.go`、`internal/agent/grounding.go`。

---

## 5. 入库与发布：清洗、原点锚、租约恢复与快照原子切换

```mermaid
flowchart LR
  src1["在线上传 POST /documents<br/>(knowledge_base_id, sha256) 幂等<br/>同事务写 documents + ingest_jobs"]
  src2["离线导入 seed_postgres.py<br/>extract_pdf / ocr_pdf / extract_markdown"]
  claim["Worker 领取任务 (跳过锁定)<br/>FOR UPDATE OF d,j SKIP LOCKED<br/>写 lease_until 后释放事务锁"]
  parse["Parser 格式清洗 (clean.py)<br/>去零宽/重复页眉页脚<br/>记录 char_start..end 与 PDF bbox"]
  split["chunking strategy=auto<br/>page_lines / section_clauses<br/>(表格与代码块原子保护)"]
  fence["校验 (job_id, attempt, sha256)<br/>租约过期可重领 · 旧 attempt 禁覆盖<br/>CompleteIngest 置 ready + pending"]
  pgsave[("PostgreSQL<br/>documents (ready / index_status)<br/>document_pages · document_chunks")]
  pub["Publisher (workers/retrieval/publication.py)<br/>增量算 384 维 E5 · 校验 pending 分块齐全<br/>原子 swap 快照 → 确认 index_status=visible"]

  src1 --> claim --> parse --> split --> fence --> pgsave --> pub
  src2 -. "批量写入 ready + visible" .-> pgsave
```

**读法**：入库任务和文档元数据同一事务持久化，内存信号仅用于唤醒；Worker 领取任务写 `lease_until` 后立刻放锁避免长事务阻塞队列，写回结果严格受 `attempt` 递增栅栏保护；`status=ready` 只表示解析落库完成，只有 `Publisher` 验证新快照包含待发布文档并原子切换指针后，才更新为 `index_status=visible`（构建失败保留旧快照并退避重试）。

代码：`internal/ingest/handler.go`、`internal/ingest/worker.go`、`internal/store/postgres.go`、`internal/store/schema.sql`、`workers/parser/{clean.py,app.py}`、`core/retrieval/chunking.py`、`workers/retrieval/publication.py`、`workers/retrieval/pg_vector.py`。

---

## 6. 检索内部：双域词表与 `pgvector` HNSW 重排

```mermaid
flowchart TD
  req["POST /search (+ /documents 目录)<br/>query · filters · top_k"]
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

**读法**：在线语义编排默认启用 `pgvector-rerank`：词法与向量都在同一知识库和快照视图内召回，按 `chunk_id` 做无量纲 RRF 融合后再按稀缺词覆盖率重排；同时 `/documents` 目录接口受相同 `kbscope` 与元数据过滤保护，供 `intake` 规划与 `list_documents` 使用。

代码：`workers/retrieval/access.py`、`workers/retrieval/app.py`、`workers/retrieval/index.py`、`workers/retrieval/filters.py`、`workers/retrieval/fusion.py`、`workers/retrieval/pg_vector.py`、`config/retrieval.yaml`。

---

## 7. 评测闭环：检索 + 跨文档 100 题 + 逐事实双口径回归

```mermaid
flowchart LR
  d1["检索数据集<br/>finance_midea_v1 (10 题)<br/>finance_crossdoc_v1 检索基准"]
  d2["端到端问答集 (141 eval cases)<br/>enterprise_kb_v1 (13) · v2 (18)<br/>finance_crossdoc_v1 (100：90 正 + 10 负)"]
  fp["五指纹校验 (sha256)<br/>corpus · config · terms · cases · git"]
  r1["run_retrieval / run_ab / run_crossdoc<br/>expanded vs pgvector vs hybrid vs rerank"]
  r2["run_answer (--require-model 验可用性)<br/>replay-finance · outage-finance"]
  s1["原严格口径 (eval/run_answer.py)<br/>全 gold 覆盖 + 负例零误答"]
  s2["逐事实等效 (equivalence + proofs)<br/>同义指标 · 同币种换算 · 替代页行"]
  out["双口径报告 eval-results/<br/>区分系统错 / 缺证 / 评分误判<br/>固定回放严格 65→73 · 逐事实 82→95"]

  d1 --> r1 --> out
  d2 --> r2 --> s1 --> out
  r2 --> s2 --> out
  fp -. "防口径漂移" .-> out
```

**读法**：问答评测已升级为**严格口径与逐事实等效口径并行**，并用 `--require-model` 检查 `X-Model-Status=available` 防止上游 402 降级混入正常模型成绩；`compare_answers.py` 对同一份历史快照并行输出两种口径，将模型能力、恢复逻辑收益和评分器假阴性严格拆开汇报。

代码：`eval/run_retrieval.py`、`eval/run_crossdoc.py`、`eval/run_answer.py`、`eval/facts.py`、`eval/equivalence.py`、`eval/compare_answers.py`、`eval/proofs/finance_crossdoc_v1.json`、`eval/fingerprint.py`。

---

## 8. 交付与验证：CI 三段 + 黑盒 / 崩溃恢复 / 离线演示

```mermaid
flowchart LR
  src["代码提交 / PR"]

  subgraph ci["GitHub Actions (.github/workflows/ci.yml)"]
    gojob["Go job<br/>make test (71 项) · vet · build"]
    pyjob["Python job<br/>check_contracts.py<br/>pytest workers eval (163 passed)"]
    composejob["Compose job<br/>make compose-config<br/>校验基础 + 语义双编排"]
  end

  contracts["契约层<br/>OpenAPI 3.1.0 + 13 JSON Schema<br/>11 examples · 141 eval cases"]

  subgraph localdev["专项与实机验收"]
    demo["make demo-fact<br/>0 依赖注错演示 (off/shadow/enforce)<br/>工具补证恢复 + 402 降级"]
    sys["make test-system (16 条 HTTP e2e)<br/>make test-ingest (临时 PG 崩溃恢复)"]
    live["Compose 8 容器实机<br/>FACT_ENGINE_MODE 开关 · X-Model-Status<br/>双库隔离 · 真实回放/故障对照"]
  end

  src --> gojob
  src --> pyjob
  src --> composejob
  pyjob --> contracts
  src -. "离线秒级演示" .-> demo
  src -. "端到端回归" .-> sys
  src -. "实机验证" .-> live
```

**读法**：除 CI 里的 Go（71 项测试）、Python（163 项测试）、契约（141 条评测用例）和 Compose 配置校验外，新增两条高价值本地验收路径：**`make demo-fact`**（无网络/密钥秒级演示 `fact_lite` 与 `402` 恢复）与 **`make test-ingest`**（用临时 PostgreSQL 容器实测 worker 进程中断、租约过期重领及快照可见性门控）。

代码：`.github/workflows/ci.yml`、`scripts/check_contracts.py`、`scripts/local_stack.py`、`tests/e2e/{cases.json,run_system.py,run_ingest_recovery.py}`、`internal/agent/fact_lite_test.go`、`Makefile`。

---

## 9. 如果只能讲一张图（2026-12-14 全景一页版）

```mermaid
flowchart LR
  up["PDF/MD/TXT<br/>上传或导入"] --> ing["ingest + parser<br/>租约恢复 · 洗格式 · 原点锚"] --> pg[("Postgres + E5 + Publisher<br/>ready → 快照 → visible")]

  q["问题 (+ kbscope 令牌)"] --> gw["gateway<br/>Web UI + 鉴权"] --> ag["agent<br/>intake 规划 + 4 工具环"]
  ag <--> ret["retrieval<br/>expanded + pgvector<br/>RRF + IDF 重排"]
  pg -. "快照发布 / 向量" .-> ret
  ag --> pipe{"草稿核验与恢复<br/>fact_lite + grounding<br/>+ recovery (402 冷却)"}
  pipe -- "无合法证据" --> refuse["规则拒答<br/>不伪造 · 0 citation"]
  pipe -- "校验被拒 / 故障降级" --> fallback["fact_recovered /<br/>政策比较 / 抽取回退"]
  pipe -- "年报重算或校验通过" --> answer["答案 + citation.url<br/>可核对原页行与算式"]

  classDef good fill:#e8f5e9,stroke:#2e7d32,color:#1b5e20
  classDef warn fill:#fff8e1,stroke:#f9a825,color:#6d4c41
  classDef bad fill:#fbe9e7,stroke:#c62828,color:#b71c1c
  class answer good
  class fallback warn
  class refuse bad
```

一句话概括当前版本：

> 文档经 `ingest + parser` 洗净格式、提取坐标原点锚并用持久化租约与 `Publisher` 原子快照确认可见后进入检索；问答请求经 `kbscope` 隔离与 `intake` 规划进入 4 工具环，再由 `fact_lite` 列绑定重算、`grounding` 与 `recovery`（含上游 402 冷却与受限补查）兜底，输出可点回 `(文档, 页码, 行区间, url)` 与公式操作数的可复核结果。

---

## 附：导出图

[docs/diagrams/](diagrams/) 下保留同名 `.png` 与 `.svg`（`01`–`09`），源文件即为本文各 Mermaid 代码块。
