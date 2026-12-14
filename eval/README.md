# eval

检索与问答质量评测入口。问答 runner 通过 [共享启动器](../scripts/local_stack.py) 在独立端口运行服务，也可以使用 `--ask-url` 请求已经在运行的服务。生成的报告统一放在 `eval-results/`。


## 答案事实与引用核验

`make eval-ask` 和 `make eval-ask-v2` 对照原始页文本逐条检查引用。使用 `--ask-url` 时也要提供与目标库一致的 `--corpus`。行号按去掉空白行后的 1 起始序号计算。引用文字必须与所指行一致，不能覆盖标注的干扰区间。正题要求全部标准证据都被覆盖。`acceptable_evidence` 计入引用精确率。

简单题沿用 `expected.value` 与 `unit`。复合题用 `expected.facts` 逐项标注。每项有名称、期望值、单位，可指定 `subject`、`period`、表头 `column` 与从 0 开始的 `evidence_index`（默认引用第一条标准证据）。数值使用 Decimal 比较，支持千分位、全角百分号和小数尾零，单位须符合题目要求。计算题用 `calculation` 声明两个带来源的操作数，支持差值、同比百分数、求占比金额和按比例上浮。例子见 [v2 题集](datasets/enterprise_kb_v2.json) 中的 v2-q01、v2-q09 和 v2-q11。

JSON 报告中的 `facts` 分别记录 `answer_match` 和 `evidence_match`。两者均通过才计入 `fact_accuracy`。负题单独计算拒答，调用失败的正题仍计入事实总数。未标注事实的检索题不能用引用命中代替答案正确。当前规则只评价已标注的事实、字面表达和计算结果，无法判断任意改写、额外断言或模型内部计算过程。新旧评测口径有差异，比较模型时应使用相同代码和题集重跑。

## 合法答案页判定

- **canonical `gold_evidence`**：首选证据页，必须包含完整事实（主体、期间、数值/单位/结论），用于 Recall。
- **`acceptable_evidence`**：同一事实在其他页面的合法披露（摘要/正文/报表重复），用于同页/同 chunk 命中与 precision。
- **`hard_negatives`**：与 query 高相似但不含答案，或期间/主体不匹配的页面；不参与命中，但用于检查引用是否被噪声页污染。

原则：**相似度 ≠ 合法性**。术语表、董事会报告、审计报告等即使词重叠很高，也不能标为答案页。

评测同时输出：

- **page Hit/MRR**：页面级，用于与旧报告连续；
- **chunk Hit/Recall**：命中 chunk 的 anchor 行区间必须与证据行区间重叠；
- **chunk nDCG@10**：证据级排序质量；
- **hard_negative_hits**：top-k 中落入了多少 hard negative；
- **指纹**：`corpus_sha256` / `config_sha256` / `terms_sha256` / `cases_sha256` / `git_rev`。

`SearchHit` 现在带 `anchor`、`anchor_text`、`channels`；`citation.quote` 必须使用 `anchor_text`，不能用带行号的 window。

## 当前数据集

| 文件 | 内容 |
|---|---|
| `datasets/finance_midea_v1.json` | 10 条 Midea 2024 EvalCase（q01–q10），page/line Gold Evidence |
| `datasets/finance_crossdoc_v1.json` | 100 条跨文档 EvalCase（90 条检索/多跳计算 + 10 条 `negative` 拒答，覆盖美的/腾讯/中芯/小米），含 `expected.facts`、`acceptable_evidence` 与 `hard_negatives` |
| `datasets/enterprise_kb_v1.json` | 13 条企业知识库样例 EvalCase（内部政策、公司章程、财务披露、可见性隔离与 `negative` 拒答），配合 `eval/fixtures/enterprise_*` 使用 |
| `datasets/enterprise_kb_v2.json` | 18 条 M2 进阶 EvalCase（多行表格原子切分、口语政策词表、新旧版本隔离、跨文档/同比增长 `calc` 计算与诱饵负例拒答），配合 `eval/fixtures/enterprise_v2_*` 使用 |

## 运行

```bash
make py-test                 # 含 eval metrics 测试
source .venv/bin/activate
python -m eval.run_retrieval
```

默认使用 `data/private/corpus/midea-2024.jsonl`（与旧项目 baseline 同 corpus），输出：

- `eval-results/retrieval_midea_v1.md`
- `eval-results/retrieval_midea_v1.json`

这些输出在 `.gitignore` 中，不提交。

## 四通路 A/B

```bash
make eval-ab
```

默认对比 `bm25` / `expanded` / `dense` / `hybrid`，Midea 报告见 [reports/channels_midea_v1.md](reports/channels_midea_v1.md)。

## 跨文档 A/B

```bash
make eval-crossdoc
```

100 题（90 条检索与跨文档对比/计算题 + 10 条 `negative` 拒答题）、10 份文档（2201 页，覆盖美的/腾讯/中芯/小米），按 company/split 分组。启用 [语义编排](../deploy/README.md) 后，用财报库的 `DATABASE_URL` 运行以下命令。报告记录每题命中通路、查询延迟和带过滤的 HNSW 执行计划。跨文档报告的 nDCG@10 使用实际获取的前 10 条，Hit/Recall 仍按前 4 条计算（`negative` 用例仍校验过滤正确性，但不计入检索 Hit/Recall 均值）。

```bash
.venv/bin/python -m eval.run_crossdoc \
  --channels bm25,expanded,dense,hybrid,pgvector,pgvector-hybrid,pgvector-rerank \
  --out eval-results/p11_crossdoc.md --json-out eval-results/p11_crossdoc.json
```

## 端到端 `/ask` 答案级与拒答评测

```bash
make eval-ask                                  # 离线抽取式基线（13 题 v1 样例）
make eval-ask-v2                               # 离线抽取式基线（18 题 v2 进阶样例）
set -a && . ./.env && set +a && \
  .venv/bin/python -m eval.run_answer --llm \
  --cases eval/datasets/enterprise_kb_v2.json \
  --corpus eval/fixtures/enterprise_v2_pages.jsonl \
  --manifest eval/fixtures/enterprise_v2_documents.json \
  --out eval-results/answer_enterprise_v2_llm.md \
  --json-out eval-results/answer_enterprise_v2_llm.json
```

输出 `EvalResult`（`citation_precision` / `citation_recall` / `faithfulness` / `abstention` / `false_answer_rate` / `p50`/`p95` 延迟）并写入 `eval-results/answer_enterprise_v1.*`。

要复跑在线语义版 v2，将 `DATABASE_URL` 指向一份已应用 `internal/store/schema.sql` 的独立空库，然后导入合成数据并启动评测。以下示例运行抽取式模式。增加 `--llm` 并换输出路径可跑 LLM 模式。 [P1.1 基线与引用校验复测](../docs/milestone-settlement-2026-12.md#26-引用校验改进与-v2-复测)

```bash
.venv/bin/python scripts/seed_postgres.py \
  --corpus eval/fixtures/enterprise_v2_pages.jsonl \
  --manifest eval/fixtures/enterprise_v2_documents.json
.venv/bin/python -m eval.run_answer \
  --retrieval-channel pgvector-rerank \
  --cases eval/datasets/enterprise_kb_v2.json \
  --corpus eval/fixtures/enterprise_v2_pages.jsonl \
  --manifest eval/fixtures/enterprise_v2_documents.json \
  --out eval-results/grounding_v2_extractive.md --json-out eval-results/grounding_v2_extractive.json
```

## 指标

- Hit@4：top-4 是否命中任一 gold page
- Recall@4：gold pages 被 top-4 覆盖的比例
- MRR：第一个 gold page 的倒数排名
- precision@4：top-4 中 gold page 的比例

## Baseline（2026-11-19）

`finance_midea_v1` / Midea corpus：

| 指标 | 旧项目 `bm25` | 新服务（finance profile） |
|---|---:|---:|
| Hit@4 | 1.000 | **1.000** |
| Recall@4 | 0.975 | **0.975** |
| MRR | 1.000 | **1.000** |

新服务与旧 baseline 一致；输出在 `eval-results/`（不提交）。

## 后续

- 100 题扩展已完成（补齐小米 20 题、跨文档计算与 `negative` 拒答各分层）；
- 对照旧项目 baseline 记录；
- 接 citation/faithfulness/abstention。
