# GroundedKB 程序运行流程图

> 打开这个文件夹，按 **01 → 09** 看一遍，就能知道 GroundedKB 怎么启动、一次 `/ask` 在进程之间怎么走、什么时候会拒答。
> 每张图都有 `.png` 和 `.svg`；Mermaid 源文件在 [../flowcharts.md](../flowcharts.md)。想快速浏览，直接双击 [index.html](index.html)。

---

## 三分钟路线

| 顺序 | 图 | 回答的问题 |
|---|---|---|
| 1 | [启动顺序](01-startup.png) | `make run-local` 之后先起谁、后起谁，什么时候算就绪 |
| 2 | [运行时序](02-runtime-sequence.png) | 一次 `/ask` 在 gateway / agent / retrieval / model-gateway 之间怎么走 |
| 3 | [系统全景](03-system-overview.png) | 哪些是在线服务、哪些是离线任务，数据放在哪 |
| 4 | [三态决策](04-ask-three-states.png) | 生成 / 抽取式回退 / 拒答，各自在哪一步分叉 |
| 5 | [语料生产](05-corpus-pipeline.png) | PDF 怎么变成带页码/行号的 chunk |
| 6 | [检索内部](06-retrieval-internals.png) | 一次 `/search` 怎么过滤、打分、切窗 |
| 7 | [评测闭环](07-eval-loop.png) | 怎么证明改动真的变好了 |
| 8 | [交付验证](08-delivery-pipeline.png) | 代码怎么经过 CI 和 e2e 变成可运行系统 |
| 9 | [简历一页图](09-resume-onepager.png) | 只留一张图时，用这张 |

---

## 01 启动：`make run-local` 之后发生什么

<img src="01-startup.png" width="360" alt="启动顺序">

先检查 `.venv`、加载 `.env`、`make build`；然后 **retrieval 先起**（加载语料并建索引），`healthz` 通过后再起 agent；model-gateway 即使不启用也会启动（请求返回 503），最后起 gateway。脚本打印四个端口并等待 `Ctrl-C`，退出时清理子进程。缺 `.venv` 会直接退出；缺 corpus 不会退出，只警告，此时 `/search` 返回空、`/ask` 直接拒答。

代码：`scripts/run_local.sh`。

## 02 运行时序：一次 `/ask` 的调用链

![运行时序](02-runtime-sequence.png)

gateway 只反代；agent 校验请求并调用 retrieval；有可引用证据后才决定走 LLM 还是抽取式。**两条拒答分支都不会请求 model-gateway**——这是链路结构保证的，不靠模型自觉。

代码：`internal/agent/answer.go`、`internal/modelgateway/handler.go`。

## 03 系统全景：进程与数据边界

![系统全景](03-system-overview.png)

在线链路只有 gateway → agent → retrieval / model-gateway；parser 和 eval 是离线任务。`ingest` 目前只有 `/healthz`，图里用虚线标成规划，避免把计划画成现状。

## 04 三态决策：生成 / 回退 / 拒答

![三态决策](04-ask-three-states.png)

三道闸门：有没有证据 → 证据能不能定位 → 模型输出能不能被证据支撑。前两道在模型之前，失败直接拒答且不调模型；第三道失败降级为抽取式，仍带 citation。

## 05 语料生产：PDF → 可引用证据

![语料生产](05-corpus-pipeline.png)

`line_start/line_end` 在切块时就固定；`chunk_id = doc:pN:cN` 是索引、引用、重建索引共用的稳定键。

## 06 检索内部：过滤、打分、切窗

![检索内部](06-retrieval-internals.png)

四通道共用同一套过滤和切窗；`expanded` 是默认，词表改写只在 `coverage<0.5` 时触发，页先验遇到“为什么/重述/附注”等解释型查询直接归零。

## 07 评测闭环：怎么证明变好了

![评测闭环](07-eval-loop.png)

page 和 chunk 双口径分开算；报告头写五个指纹（corpus/config/terms/cases/git），同指纹才能复用结论。

## 08 交付验证：CI + 本地 e2e

![交付验证](08-delivery-pipeline.png)

单测（Go 33 / Python 88）→ 契约（13 schema + OpenAPI）→ 黑盒 e2e（14 条）。CI 跑前两层与 Compose 校验；e2e 需要真实进程，本地 `make test-system`。

## 09 简历一页图

![简历一页图](09-resume-onepager.png)

只留一张图时用这张：一屏放下“问题 → 检索 → 证据 → 生成/回退/拒答”。

---

## 怎么改图

图是 Mermaid 源导出的，源文件在 [../flowcharts.md](../flowcharts.md)。改完代码块后重新导出同名 PNG/SVG 即可；不要在图片上直接改，否则源和产物会分叉。
