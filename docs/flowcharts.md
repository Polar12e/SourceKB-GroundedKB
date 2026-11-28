# GroundedKB 架构与流程图

> 代码基线 `a276b40`（2026-11-19）。图用 Mermaid 编写，GitHub / VS Code 可直接渲染；每张图后面标了对应代码位置，方便被追问时对照。
> 想直接看图：打开 [docs/diagrams/](diagrams/)，先读 `README.md` 的三分钟路线；也可以双击 `index.html` 本地浏览。

---

## 1. 启动：`make run-local` 之后发生了什么

```mermaid
flowchart TD
  a["make run-local"] --> b["检查 .venv<br/>加载 .env · make build"]
  b --> c["启动 retrieval :8081<br/>加载 pages.jsonl + manifest<br/>建索引（启动时一次）"]
  c --> d["8081 /healthz 通过<br/>启动 agent :8083（读 LLM_ENABLED）"]
  d --> e["8083 /healthz 通过<br/>启动 model-gateway :8084<br/>未启用也起，请求 503"]
  e --> f["启动 gateway :8080<br/>8080 /healthz 通过"]
  f --> g["打印四个端口<br/>等待请求 / Ctrl-C"]
  g --> h["trap：kill 子进程并退出"]
```

**读法**：这是启动的 happy path。`retrieval` 要先把语料和索引加载完，`agent` 才能稳定调用它；`model-gateway` 即使 `LLM_ENABLED=false` 也会启动，只是请求会得到 503。脚本对每个服务轮询 `/healthz`（50 次、每次 0.2 秒），最后打印四个端口并等待 `Ctrl-C`，退出时由 `trap` 清理子进程。

**两个失败分支**：缺 `.venv` 会直接退出并提示 `make py-install`；缺 corpus 不会退出，只警告，此时 `/search` 返回空、`/ask` 直接拒答。

代码：`scripts/run_local.sh`、`Makefile:97`。

---

## 2. 运行时序：一次 `/ask` 的进程间调用

```mermaid
sequenceDiagram
  autonumber
  participant U as 客户端
  participant G as gateway :8080
  participant A as agent :8083
  participant R as retrieval :8081
  participant M as model-gateway :8084
  participant D as DeepSeek

  U->>G: POST /ask（question + filters + top_k）
  G->>A: 反代 /ask
  Note over A: 校验 question / top_k
  A->>R: POST /search
  Note over R: 过滤 · 打分 · 切窗
  R-->>A: hits[]（anchor / locator / score）
  alt 无命中
    A-->>U: 拒答（不调模型）
  else 命中但定位不合法
    A-->>U: 拒答 unverified（不调模型）
  else 有可引用证据
    alt LLM_ENABLED=false
      A-->>U: 抽取式答案 + citations
    else LLM_ENABLED=true
      A->>M: POST /v1/chat/completions（≤5 条证据）
      M->>D: HTTPS + Bearer
      D-->>M: JSON
      M-->>A: JSON
      alt 引用与数字校验通过
        A-->>U: status=ok + citations
      else 校验失败
        A-->>U: 抽取式回退 + citations
      end
    end
  end
```

**读法**：gateway 只做反代，不做决策；agent 是唯一决定“答 / 回退 / 拒答”的地方；model-gateway 只负责模型选择和 key 注入。两条拒答分支都不会把请求发到 `model-gateway`，所以“无证据不硬答”是链路结构保证的，不依赖模型自觉。

代码：`services/gateway/cmd/gateway/main.go`、`internal/agent/answer.go:107-246`、`internal/modelgateway/handler.go:66-118`。

---

## 3. 系统全景：进程与数据边界

```mermaid
flowchart LR
  client["客户端 / SDK"]

  subgraph edge["入口"]
    gw["gateway (Go) :8080<br/>/search、/ask 反代"]
  end

  subgraph gosvc["Go 服务"]
    agent["agent :8083<br/>编排 + 校验 + 三态作答"]
    mgw["model-gateway :8084<br/>模型白名单 + 注入 key"]
  end

  subgraph pysvc["Python：在线检索 + 离线任务"]
    ret["retrieval :8081<br/>FastAPI + 四通道"]
    parser["parser<br/>PyMuPDF / RapidOCR"]
    evaljob["eval<br/>检索评测 + 指纹"]
  end

  data[("data/ + config/<br/>pages.jsonl · documents.json<br/>retrieval.yaml · terms.json")]
  llm["DeepSeek API"]
  ingest["ingest :8082<br/>当前仅 /healthz"]

  client --> gw
  gw -- "/search" --> ret
  gw -- "/ask" --> agent
  agent -- "POST /search" --> ret
  agent -- "POST /v1/chat/completions" --> mgw
  mgw -- "HTTPS + Bearer" --> llm

  parser -. "写入" .-> data
  ret -. "启动时只读加载" .-> data
  evaljob -. "只读" .-> data
  ingest -. "计划：摄取编排" .-> data

  classDef planned stroke-dasharray: 5 5,fill:#f7f7f7,color:#666
  class ingest planned
```

**读法**：在线链路只有 `gateway → agent → retrieval/model-gateway`；`parser` 和 `eval` 是离线任务，产物分别是语料和报告。`ingest` 目前是占位服务（只有健康检查），语料实际由 Python parser 直接产出——图里用虚线标出，避免把规划画成现状。

代码：`services/*/cmd/*/main.go`、`internal/agent/answer.go`、`workers/retrieval/app.py`、`workers/parser/*.py`、`deploy/compose.yaml`。

---

## 4. `/ask` 主链路：三种结局从哪来

```mermaid
flowchart TD
  start["POST /ask<br/>question · filters · top_k"]
  gw["gateway :8080 → agent :8083"]
  validate{"请求合法？<br/>question 非空 · top_k 1–50"}
  badreq["400 invalid_request"]
  search["agent → retrieval<br/>POST /search"]
  hits["hits[]"]
  empty{"有命中？"}
  abstain1["拒答 A<br/>status=insufficient_evidence<br/>不调用模型"]
  verify["逐条 verifyHit<br/>anchor 非空 · score>0<br/>matched_terms 非空 · page/line 合法<br/>anchor 落在 locator 内"]
  anyok{"存在合法证据？"}
  abstain2["拒答 B<br/>status=unverified<br/>不调用模型"]
  enabled{"LLM_ENABLED？"}
  extractive["抽取式答案<br/>前缀：当前为抽取式基线"]
  prompt["取前 5 条证据拼 prompt<br/>temperature=0 · 强制 JSON"]
  model["model-gateway → DeepSeek"]
  parse{"JSON 可解析？<br/>status / answer / citations 合法？"}
  fallback["回退抽取式<br/>前缀：LLM 调用未通过校验"]
  modelabstain["拒答 C<br/>status=insufficient_evidence<br/>模型自判证据不足"]
  citeok{"citation 都是<br/>本次检索的 chunk？"}
  numok{"答案里每个数字<br/>都能在被引原文找到？<br/>单位换算 + 中文年份折叠"}
  ok["status=ok<br/>answer + citations ≤3<br/>+ trace_id"]

  start --> gw --> validate
  validate -- "否" --> badreq
  validate -- "是" --> search --> hits --> empty
  empty -- "否" --> abstain1
  empty -- "是" --> verify --> anyok
  anyok -- "否" --> abstain2
  anyok -- "是" --> enabled
  enabled -- "否" --> extractive
  enabled -- "是" --> prompt --> model --> parse
  parse -- "否" --> fallback
  parse -- "status=insufficient_evidence" --> modelabstain
  parse -- "status=ok" --> citeok
  citeok -- "否" --> fallback
  citeok -- "是" --> numok
  numok -- "否" --> fallback
  numok -- "是" --> ok
```

**读法**：三道闸门依次是“有没有证据 → 证据能不能定位 → 模型输出能不能被证据支撑”。前两道闸门在模型之前，失败直接拒答、**不发起模型调用**；第三道闸门失败则降级为抽取式，仍带 citation。

**为什么不是“答 / 不答”两态**：抽取式回退让模型不可用或输出不可信时，系统仍给出有出处的答案；同时“引用是否正确”可以和模型能力分开验证。

代码：`internal/agent/answer.go:176-246`、`internal/agent/llm.go:115-231`、`internal/agent/verifyHit`。

---

## 5. 语料生产：PDF 怎么变成可引用的证据

```mermaid
flowchart LR
  pdf["10 份 PDF<br/>美的 / 腾讯 / 中芯 / 小米"]
  quality{"文本层可用？"}
  extract["extract_pdf.py<br/>PyMuPDF get_text<br/>逐页抽取"]
  ocr["ocr_pdf.py<br/>150 dpi 渲染 → RapidOCR<br/>按页追加、可断点续跑"]
  pages[("pages.jsonl<br/>{document_id, page, text}")]
  manifest[("documents.json<br/>company · year · doc_type<br/>sha256 · page_count")]
  chunk["chunk_pages<br/>360 字符 / 80 重叠<br/>按行切分，记录 line_start/end"]
  ids["chunk_id = doc:pN:cN<br/>索引/引用/重建索引共用"]
  index["建索引<br/>BM25 / LSA / RRF"]

  pdf --> quality
  quality -- "是" --> extract
  quality -- "否（扫描件）" --> ocr
  extract --> pages
  ocr --> pages
  pdf --> manifest
  pages --> chunk --> ids --> index
  manifest -. "元数据过滤与分组" .-> index
```

**读法**：`line_start/line_end` 在切块时就固定，不是事后回推——这是 citation 能落到行的原因。`chunk_id` 是稳定键，模型引用的就是它。

代码：`workers/parser/extract_pdf.py`、`workers/parser/ocr_pdf.py`、`workers/retrieval/chunking.py`、`workers/retrieval/corpus.py`。

---

## 6. 检索服务：一次 `/search` 内部发生了什么

```mermaid
flowchart TD
  req["POST /search<br/>query · filters · top_k"]
  norm["normalize_filters<br/>document_id / company / year / doc_type<br/>未知字段 → 400"]
  route{"RETRIEVAL_CHANNEL<br/>默认 expanded"}
  filter["候选级元数据过滤<br/>document_id 直接命中<br/>company/year/doc_type 查 manifest"]
  score["通道内打分<br/>bm25 / expanded：BM25<br/>dense：余弦相似度<br/>hybrid：RRF 融合"]
  profile["expanded 专属<br/>内置派生优先<br/>coverage<0.5 才走向量表<br/>页先验 ×(1+0.3)，解释型归零"]
  hyb["hybrid 专属<br/>expanded ×1.0 + dense ×0.5<br/>k=60 · depth=60<br/>按 chunk_id 累计票数"]
  rank["排序<br/>score → document_id → page → chunk"]
  topk["取 top_k"]
  window["window_for_lines<br/>前后 2 行 / ≤900 字符<br/>anchor = 命中的 chunk"]
  resp["hits[]<br/>chunk_id · locator · anchor · anchor_text<br/>channels · score · matched_terms"]

  req --> norm --> route --> filter --> score
  profile -. "作用于 expanded" .-> score
  hyb -. "组成" .-> score
  score --> rank --> topk --> window --> resp
```

**读法**：四通道共用同一套过滤、切窗和契约，A/B 只改 `config/retrieval.yaml`，不改 Agent。`expanded` 是当前默认：内置派生（毛利率 → 营业收入 + 营业成本）优先，词表改写只在 `mode=lexicon` 或 `auto && coverage<0.5` 时触发；页先验只给“查数”加成，遇到“为什么/重述/附注”等解释型标记直接归零。

**为什么用乘性先验**：固定加分（旧项目 +18）会随语料规模和 IDF 漂移，乘性 α 与分数量纲无关。

代码：`workers/retrieval/app.py`、`index.py:188-283`、`profile.py`、`fusion.py`、`windows.py`。

---

## 7. 评测闭环：怎么知道改动真的变好了

```mermaid
flowchart LR
  cases["评测集 40 题<br/>gold / acceptable / hard_negatives<br/>29 dev · 11 holdout"]
  inputs["语料 + manifest<br/>config + terms + git rev"]
  fp["fingerprint<br/>五个 sha256<br/>同指纹 ⇒ 同结论"]
  build["按通道建索引<br/>bm25 / expanded / dense / hybrid"]
  search["逐题检索<br/>top_k=4 + filters"]
  metrics["逐题指标<br/>page Hit/Recall/MRR<br/>chunk Hit/Recall/nDCG@10<br/>hard_negative_hits"]
  agg["聚合<br/>overall · by company · by split<br/>过滤正确性"]
  report["报告 Markdown<br/>头部写指纹"]
  decision["产品决策<br/>expanded 默认 · dense 关闭<br/>hybrid 保留但不设默认"]

  cases --> build
  inputs --> fp --> report
  inputs --> build
  build --> search --> metrics --> agg --> report --> decision
```

**读法**：page 与 chunk 双口径分开算——dense 的 page 0.675 / chunk 0.575，差距暴露了“页面命中靠上下文、chunk 本身不精确”。只算 page 会把不可用的通道误判为可用。报告缓存五个指纹，避免拿过期数字讲故事。

代码：`eval/run_crossdoc.py`、`eval/run_retrieval.py`、`eval/fingerprint.py`、`eval/reports/channels_crossdoc_v1.md`。

---

## 8. 交付与验证：代码怎么变成可运行的系统

```mermaid
flowchart LR
  src["提交 / PR"]

  subgraph ci["GitHub Actions"]
    gojob["Go job<br/>make test · vet · build"]
    pyjob["Python job<br/>check_contracts.py<br/>pytest workers eval"]
    composejob["Compose job<br/>docker compose config"]
  end

  contracts["契约层<br/>OpenAPI + 13 个 JSON Schema<br/>examples"]

  subgraph localdev["本地验证（手动）"]
    runlocal["make run-local<br/>gateway · agent · retrieval<br/>model-gateway 可选"]
    e2e["14 条黑盒系统测试<br/>真实 HTTP 链路"]
    report["tests/e2e/report.md<br/>PASS / 延迟"]
  end

  src --> gojob
  src --> pyjob
  src --> composejob
  pyjob --> contracts
  src -. "本地执行" .-> runlocal
  runlocal --> e2e --> report
```

**读法**：三层验证——单测（Go 33 / Python 88）、契约（13 schema + OpenAPI）、黑盒 e2e（14 条，含 400/422/503 与拒答）。CI 把前两层与 Compose 配置校验串成三段 job；e2e 需要真实进程，留在本地 `make test-system`。

代码：`.github/workflows/ci.yml`、`scripts/check_contracts.py`、`tests/e2e/run_system.py`、`Makefile`。

---

## 9. 如果只能讲一张图

面试/简历场景，把前八张图压成这一张（导出见 `09-resume-onepager.png`；完整决策链见 图 4）：

```mermaid
flowchart LR
  q["问题"] --> gw["gateway"] --> ag["agent"]
  ag --> ret["retrieval<br/>BM25 / expanded<br/>dense / hybrid"]
  ret --> ev["chunk + anchor<br/>页码 / 行区间"]
  ev --> gate{"可引用的证据？"}
  gate -- "否" --> refuse["拒答<br/>不调模型、不给 citation"]
  gate -- "是" --> llm["DeepSeek<br/>temperature=0 · 强制 JSON"]
  llm --> verify{"引用与数字<br/>能落回原文？"}
  verify -- "否" --> fallback["抽取式（基线 / 回退）<br/>仍带 citation"]
  verify -- "是" --> answer["答案 + citation"]

  classDef good fill:#e8f5e9,stroke:#2e7d32,color:#1b5e20
  classDef warn fill:#fff8e1,stroke:#f9a825,color:#6d4c41
  classDef bad fill:#fbe9e7,stroke:#c62828,color:#b71c1c
  class answer good
  class fallback warn
  class refuse bad
```

它同时覆盖了：

1. 服务边界：gateway / agent / retrieval / model-gateway 各管什么；
2. 工程判断：闸门放在模型之前，拒绝是规则不是模型自觉；
3. 可验证性：citation 命中 chunk、数字落回原文，校验失败可降级；
4. 评测意识：三态都能被 e2e 覆盖，而不是只测 happy path。

一句话版本：

> 请求先过检索与定位两道规则闸门，不过就拒答且不调模型；过了才让模型在证据内作答，再用引用和数字校验兜底，失败降级为抽取式。整个链路每个结论都能落回 `(文档, 页码, 行区间)`。

---

## 附：导出图

[docs/diagrams/](diagrams/) 下按“启动 → 请求 → 检索 → 交付”的顺序放图，每张都有同名 `.png` 与 `.svg`：

| 文件 | 对应章节 | 建议用途 |
|---|---|---|
| `01-startup.png` | §1 启动顺序 | 告诉别人“怎么跑起来” |
| `02-runtime-sequence.png` | §2 运行时序 | 讲清进程之间谁调谁 |
| `03-system-overview.png` | §3 系统全景 | 简历 / 项目介绍首页 |
| `04-ask-three-states.png` | §4 三态决策 | 面试讲解主线 |
| `05-corpus-pipeline.png` | §5 语料生产 | 讲数据工程 |
| `06-retrieval-internals.png` | §6 检索内部 | 讲算法细节 |
| `07-eval-loop.png` | §7 评测闭环 | 讲可复现评测 |
| `08-delivery-pipeline.png` | §8 交付验证 | 讲工程化 |
| `09-resume-onepager.png` | §9 简历一页图 | 简历 / PPT 一页 |

> PNG 方便直接贴简历 / PPT，SVG 放大不失真。图片由 Mermaid 源导出，源文件就是上面的代码块；改图时改这里，再重新导出。
