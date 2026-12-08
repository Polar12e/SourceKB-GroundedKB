# GroundedKB 程序运行流程图

> 打开这个文件夹，按 **01 → 09** 看一遍，就能知道 GroundedKB 如何启动（本地进程栈与 Compose 语义栈）、一次 `/ask` 如何在 8 个在线组件间流转、多工具校验与拒答从何而来。
> 当前图片与说明对应代码基线 **`234c80c`**（2026-12-03 结算版）。每张图都有 `.png` 和 `.svg`；Mermaid 源文件在 [../flowcharts.md](../flowcharts.md)。本地浏览可直接双击 [index.html](index.html)。

---

## 三分钟路线

| 顺序 | 图 | 回答的问题 |
|---|---|---|
| 1 | [启动顺序](01-startup.png) | `make run-local` 与 Compose 基础/语义编排先起谁、何时就绪 |
| 2 | [运行时序](02-runtime-sequence.png) | 一次 `/ask` 如何在 gateway / agent / retrieval / model-gateway / Postgres 间调用 |
| 3 | [系统全景](03-system-overview.png) | 8 个在线服务（含 `ingest`、`parser`、`embedding`、`Postgres`）与数据边界 |
| 4 | [四态与校验](04-ask-three-states.png) | 规则前闸、`search / read_page / calc` 工具环、`grounding` 与回退/拒答分叉 |
| 5 | [入库与语料](05-corpus-pipeline.png) | 上传与导入怎么经过清洗、原点锚、双模式切块并增量回填 E5 向量 |
| 6 | [检索内部](06-retrieval-internals.png) | `kbscope` 隔离下，词法双域词表 + `pgvector` HNSW 如何融合与重排 |
| 7 | [评测闭环](07-eval-loop.png) | 检索 + `/ask`（`enterprise_kb_v1`/`v2`）双层回归与五指纹防漂移 |
| 8 | [交付验证](08-delivery-pipeline.png) | CI 三段 + `local_stack` 16 条黑盒 e2e + Compose 实机验收 |
| 9 | [简历一页图](09-resume-onepager.png) | 只留一张图讲清全系统时，用这张 |

---

## 01 启动：本地进程与 Compose 在线编排

![启动顺序](01-startup.png)

左支是 `make run-local`（`scripts/local_stack.py dev`），依次启动 `retrieval`、`model-gateway`、`agent`、`gateway` 并探活 `/healthz`；右支是 Docker Compose 在线编排，先就绪 `postgres`、`parser`、`model-gateway`（语义栈加起 `embedding`），待 `retrieval` 回填向量并建 HNSW 后，拉起 `ingest`、`agent` 和 `gateway`。

代码：`scripts/run_local.sh`、`scripts/local_stack.py`、`deploy/compose.yaml`、`deploy/compose.semantic.yaml`。

## 02 运行时序：一次 `/ask` 的多工具与校验调用链

![运行时序](02-runtime-sequence.png)

`gateway` 校验 `kbscope` Bearer 令牌并透传 `X-Request-ID`；`agent` 先调 `retrieval /search`，无命中或定位/归属不合法直接在模型前拒答；匹配政策版本比较规则走确定性读页计算；启用 LLM 后进入最多 5 步的 `search / read_page / calc` 工具环，最后经过 `grounding` 数值与证据校验，失败降级抽取式，所有结局异步写入 `agent_traces`。

代码：`internal/agent/answer.go`、`internal/agent/llm.go`、`internal/agent/tools.go`、`internal/agent/grounding.go`。

## 03 系统全景：8 服务在线架构与存储边界

![系统全景](03-system-overview.png)

全链路 **8 个容器均实线在线运行**：`gateway :8080` 统一代理 `/documents*`、`/search` 与 `/ask`；`ingest :8082` 负责异步入库、`/file` Range 原文下载与 `/view` 高亮预览；`parser :8085` 做格式清洗、原点锚与双模式切块；`retrieval :8081` 协同 `embedding :8086`（E5 384 维）与 `PostgreSQL + pgvector :5432` 完成检索与存储。

## 04 `/ask` 决策：四态结局、工具环与 Grounding 校验

![四态决策](04-ask-three-states.png)

两道规则前闸放在模型之前保证“无证据不调模型”；模型启用后经 `search / read_page / calc` 工具环产出的 JSON，仍需经过主体/期间/指标/单位、数字（含 `calc` 结果与中文年份折叠）和政策版本比较核验；每条最终引用均由服务端确定性生成跳转 `url`。

## 05 入库与语料生产：格式清洗、原点锚与向量回填

![入库与语料](05-corpus-pipeline.png)

支持在线 `POST /documents`（按 `(knowledge_base_id, sha256)` 幂等）与离线 `seed_postgres.py` 导入；Parser 清洗零宽字符和重复页眉页脚，记录每行 `char_start..char_end` 和 PDF `bbox`，并按财报 `page_lines` / 政策 `section_clauses`（含表格与代码块原子保护）切块，写入 PostgreSQL 后触发 `POST /reload` 增量算向量并切换索引快照。

## 06 检索内部：双域词表与 `pgvector` HNSW 重排

![检索内部](06-retrieval-internals.png)

`kbscope` 将所有词法和向量检索严格限制在令牌所属的 `knowledge_base_id` 内；`expanded` 通道按 `finance` 与 `policy` 域分离词表和报表先验；在线语义模式（`pgvector-rerank`）将库内 BM25 与 384 维 E5 HNSW 余弦结果按 `chunk_id` 做加权 RRF 融合，再按稀缺词覆盖率（IDF coverage）重排后切窗返回。

## 07 评测闭环：检索 + 问答双层回归

![评测闭环](07-eval-loop.png)

除 Midea 10 题与跨文档 40 题（2,201 页）检索 A/B 外，新增 `enterprise_kb_v1`（13 题）与 `enterprise_kb_v2`（18 题，覆盖跨行表格、政策比较、`calc` 与诱饵负例拒答）端到端 `/ask` 评测，配合五指纹校验保证结论可复现。

## 08 交付与验证：CI + 本地系统测试 + Compose 实机验收

![交付与验证](08-delivery-pipeline.png)

CI 串行验证 Go 单测（46 项）/vet/build、Python 单测（109 passed）与契约校验（13 schema + 11 examples + 81 eval cases + OpenAPI 3.1.0）以及双 Compose 配置；本地 `make test-system` 通过 `local_stack.py` 在独立端口验证 16 条黑盒 e2e，Compose 实机覆盖上传回填、HNSW 与双库令牌隔离。

## 09 一页全景图

![一页全景图](09-resume-onepager.png)

一屏讲清完整闭环：入库清洗/原点锚/向量化 → `kbscope` 隔离检索与重排 → 前闸拒答 / 多工具环 → `grounding` 核验与可点击原文跳转链接。

---

## 怎么改图

图是 Mermaid 源导出的，源文件在 [../flowcharts.md](../flowcharts.md)。改完代码块后重新导出同名 PNG/SVG 即可；不要在图片上直接改，否则源和产物会分叉。
