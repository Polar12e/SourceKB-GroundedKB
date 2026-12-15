# GroundedKB 程序运行流程图

> 打开这个文件夹，按 **01 → 09** 看一遍，就能知道 GroundedKB 如何启动（本地进程栈与 Compose 语义栈）、一次 `/ask` 如何在 8 个在线组件间流转、入库租约恢复与快照可见性怎么实现，以及轻量事实执行与恢复机制如何落地。
> 当前图片与说明对应 **`2026-12-14` 工作区最新实现**（含 `e829a74` 及轻量事实执行、披露恢复与逐事实评测）。每张图都有 `.png` 和 `.svg`；Mermaid 源文件在 [../flowcharts.md](../flowcharts.md)。本地浏览可直接双击 [index.html](index.html)。

---

## 三分钟路线

| 顺序 | 图 | 回答的问题 |
|---|---|---|
| 1 | [启动顺序](01-startup.png) | `make run-local` 与 Compose 基础/语义编排先起谁、何时就绪 |
| 2 | [运行时序](02-runtime-sequence.png) | 一次 `/ask` 如何在 gateway / agent / retrieval / model-gateway / Postgres 间调用 |
| 3 | [系统全景](03-system-overview.png) | 8 个在线服务（含 Web UI、租约恢复、`Publisher`、`Postgres`）与数据边界 |
| 4 | [校验与恢复](04-ask-three-states.png) | `intake` 规划、4 工具环、`fact_lite` 列绑定重算与 `recovery` 故障降级 |
| 5 | [入库与发布](05-corpus-pipeline.png) | 上传与导入怎么经清洗、原点锚、租约恢复与 `Publisher` 原子切换确认可见 |
| 6 | [检索内部](06-retrieval-internals.png) | `kbscope` 隔离下，词法双域词表 + `pgvector` HNSW 如何融合与重排 |
| 7 | [评测闭环](07-eval-loop.png) | 检索 + 跨文档 100 题 + 原严格与逐事实双口径回归与五指纹防漂移 |
| 8 | [交付验证](08-delivery-pipeline.png) | CI 三段 + `make demo-fact` + 16 条黑盒 e2e + 临时 PG 崩溃恢复验证 |
| 9 | [一页全景图](09-resume-onepager.png) | 只留一张图讲清全系统时，用这张 |

---

## 01 启动：本地进程与 Compose 在线编排

![启动顺序](01-startup.png)

左支是 `make run-local`（`scripts/local_stack.py dev`），依次启动 `retrieval`、`model-gateway`、`agent`（读取 `FACT_ENGINE_MODE`）与 `gateway`（含 `GET /` Web UI）并探活 `/healthz`；右支是 Docker Compose 在线编排，先就绪 `postgres`、`parser`、`model-gateway`（语义栈加起 `embedding`），待 `retrieval` 回填向量并由 `Publisher` 切换快照确认 `visible` 后，拉起 `ingest`、`agent` 和 `gateway`。

代码：`scripts/run_local.sh`、`scripts/local_stack.py`、`deploy/compose.yaml`、`deploy/compose.semantic.yaml`、`workers/retrieval/publication.py`。

## 02 运行时序：一次 `/ask` 的规划、多工具与事实恢复链

![运行时序](02-runtime-sequence.png)

`gateway` 校验 `kbscope` Bearer 令牌并透传 `X-Request-ID`；`serveLLM` 先拉取本库目录并做 `planIntake` 规划（402 冷却时安全跳过），再以“绝不放宽调用方过滤”执行初检与默认最多 8 步（`AGENT_MAX_STEPS=8`）的 **4 工具环**（`list_documents`、`search_knowledge_base`、`read_page`、`calc`）。草稿先过 `fact_lite` 年度比率重算再过 `grounding` 核验；一旦上游 402 触发 60 秒冷却或校验拒收，由 `recoverDisclosure` 在 2.5 秒预算内尝试从已验证证据恢复，响应附带 `X-Model-Status` 并异步写 `agent_traces`。

代码：`internal/agent/answer.go`、`internal/agent/intake.go`、`internal/agent/llm.go`、`internal/agent/tools.go`、`internal/agent/fact_lite.go`、`internal/agent/recovery.go`、`internal/agent/grounding.go`。

## 03 系统全景：8 服务在线架构、Web UI 与发布边界

![系统全景](03-system-overview.png)

全链路 **8 个容器均实线在线运行**：`gateway :8080` 提供 `GET /` Web UI 并代理 `/documents*`、`/search` 与 `/ask`；`ingest :8082` 负责幂等入队、租约恢复 worker、`/file` Range 下载与 `/view` 高亮预览；`parser :8085` 做格式清洗、原点锚与双模式切块；`retrieval :8081` 协同 `embedding :8086`（E5 384 维）、`Publisher` 与 `PostgreSQL + pgvector :5432` 完成存储、快照可见性管理与混合检索。

## 04 `/ask` 决策：规划初检、4 工具环、轻量事实验证与恢复

![校验与恢复](04-ask-three-states.png)

当 `LLM_ENABLED=false` 时走抽取式与政策比较前闸并标注 `X-Model-Status: disabled`；启用 LLM 后进入规划初检与 4 工具环。面对“数字和引用页码都在原文、但选错合并/母公司列”的错列错误，`fact_lite.go` 在 `enforce` 模式下绑定完整表头与双年双列并用 `math/big.Rat` 重算统一渲染；若遇到模型 402 故障或草稿被拒，`recovery.go` 对完整年报或目录唯一披露做受限补查恢复，保留原抽取式与规则拒答兜底。

## 05 入库与发布：格式清洗、原点锚、租约恢复与快照切换

![入库与发布](05-corpus-pipeline.png)

`POST /documents` 在同一事务持久化文档与任务，Worker 用 `FOR UPDATE OF d,j SKIP LOCKED` 领取并写 `lease_until` 后放锁调 `Parser`；写回严格校验 `(job_id, attempt, sha256)` 栅栏，避免租约过期重领后旧 Worker 覆盖新版本。`CompleteIngest` 写入 `ready` + `pending`，最终只有 `Publisher` 增量算好 E5 向量、验证待发布分块齐全并原子切换快照后才确认 `index_status=visible`。

## 06 检索内部：双域词表与 `pgvector` HNSW 重排

![检索内部](06-retrieval-internals.png)

`kbscope` 将词法检索、向量检索与 `/documents` 目录列表严格限制在令牌所属 `knowledge_base_id` 内；`expanded` 通道按 `finance` 与 `policy` 域分离词表和报表先验；在线默认 `pgvector-rerank` 将库内 BM25 与 384 维 E5 HNSW 余弦结果按 `chunk_id` 做加权 RRF 融合，再按 IDF 词覆盖率重排后切窗返回。

## 07 评测闭环：检索 + 跨文档 100 题 + 逐事实双口径回归

![评测闭环](07-eval-loop.png)

除检索 A/B（`finance_midea_v1` 10 题与 `finance_crossdoc_v1`）与 `enterprise_kb_v1`/`v2` 外，跨文档问答扩展至 **100 题**（90 正例 + 10 负例），且 `eval/run_answer.py` 的 `--require-model` 检查 `X-Model-Status=available`。`eval/compare_answers.py` 对同一份响应快照并行输出“原严格口径”与“逐事实等效口径”（在固定 100 题历史快照回放中，严格 65→73、逐事实 82→95），与五指纹校验共同避免模型能力、恢复收益与评分器差异混淆。

## 08 交付与验证：CI 三段 + 黑盒 / 崩溃恢复 / 离线演示

![交付与验证](08-delivery-pipeline.png)

CI 串行验证 Go 单测（71 项）/vet/build、Python 单测（163 passed）与契约校验（13 schema + 11 examples + 141 eval cases + OpenAPI 3.1.0）以及双 Compose 配置；本地新增 `make demo-fact`（0 依赖注错演示）与 `make test-ingest`（临时 Postgres 崩溃恢复与快照可见性实测），配合 `make test-system`（16 条 HTTP e2e）与 Compose 8 容器联调。

## 09 一页全景图

![一页全景图](09-resume-onepager.png)

一屏讲清完整闭环：入库租约恢复/清洗/原点锚/`Publisher` 确认可见 → `gateway` Web UI 与 `kbscope` 鉴权 → `intake` 规划与 4 工具环 + 混合重排 → `fact_lite` 列绑定有理数重算、`grounding` 与 `recovery`（含 402 冷却），输出可核对页行与算式的可信答案。

---

## 怎么改图

图是 Mermaid 源导出的，源文件在 [../flowcharts.md](../flowcharts.md)。改完代码块后重新导出同名 PNG/SVG 即可；不要在图片上直接改，否则源和产物会分叉。
