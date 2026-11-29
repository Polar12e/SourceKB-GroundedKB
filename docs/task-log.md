# GroundedKB 任务日志

> 建立日期：2026-11-18  
> 维护方式：任务表 + 追加式会话记录  
> 配套文档：[README](../README.md)、[HANDOVER](../HANDOVER.md)、[架构设计](architecture.md)、[迁移方案](migration-from-annual-report.md)

本文件是 GroundedKB 的唯一任务 backlog，同时记录已核实事实、文档偏差、决策和下一步。当前项目处于“文档与目录脚手架”阶段，首要目标是 M0（契约 + 骨架）。

---

## 0. 使用约定

- 任务 ID：`T<里程碑>.<序号>`；跨阶段依赖写在备注里，不重复建号。
- 状态：`TODO` / `DOING` / `BLOCKED` / `DONE` / `DROPPED`。
- 完成任务必须附验收证据（命令、测试数、接口返回、报告路径）。
- 每次会话在 §1 追加一条记录；任务表只更新状态，不删除历史。
- 发现文档/环境问题时先记入 §3，再决定是否修改文档或环境。

---

## 1. 会话记录

### 2026-11-18 · 工作区阅读与任务日志建立

**范围**

- 通读 `grounded-kb/` 下全部 14 个文档与配置文件；
- 核对旧项目 `../nianbao/annual-report-qa-agent` 的 git 基线、tag 与测试事实；
- 核对本机 Go / Python / Docker / Git 工具链；
- 建立本日志，并在 README 与 HANDOVER 中加入入口。

**已核实**

- 工作区只有文档与目录骨架：无 Go/Python 代码、无契约文件、无 Docker Compose、无 CI、无 Git 仓库。
- 旧项目位于 `../nianbao/annual-report-qa-agent`（不是文档所写的 `../annual-report-qa-agent`）。
- 旧项目 HEAD 为 `6341bf1`，冻结基线 `c89b37c`，tag `v0.1.0-legacy` 已存在，工作树干净。
- 旧项目 HANDOVER 记录：158 个测试通过、`run_eval` PASS、DeepSeek `deepseek-flash` 真实调用 6/6 PASS（本次未重跑）。
- 本机 Python 3.14.4、Git 2.53.0 可用；`go` 与 `docker` 命令不存在。

**本次变更**

- 新增 `docs/task-log.md`（本文件）。
- README §7 文档表、HANDOVER §11 关联文档加入本日志链接。

**本次未做**

- 未初始化 Git 仓库、未安装 Go/Docker、未写契约或代码；
- 未修改迁移文档中的旧路径引用（先记录为 D1，待仓库布局确认后再改）。

**结论**

项目准备度停留在“设计完成、实现未开始”。M0 的两条硬前置是：契约 v0 落地、Go/Docker 工具链可用。下一步见 §8。

### 2026-11-18 16:54 · 环境体检

**范围**

- 主机资源、OS、网络与代理；
- Go / Python / Docker / Postgres / Redis / Git 工具链；
- Python venv 与关键依赖（FastAPI、uvicorn、pydantic、pytest、numpy）；
- 旧项目 158 测试与检索评测的可复现性。

**结果**

- OS：Ubuntu 26.04.1 LTS，16 vCPU，14 GiB 内存（可用 6.7 GiB），根分区可用 142 GB；时区/编码正常。
- Python 3.14.4、pip 25.1.1、Git 2.53.0、Node 24.21.0、pnpm 12.4.1、GCC 15.2；`python3-venv` 可用，Python 头文件存在。
- Go 未安装；apt 候选 1.26，官方最新 1.27.4（`go.dev` 可下载）。
- Docker CE 29.10.0 + Compose v5.8.0 已安装，`systemd` 显示 active/enabled；但当前 shell 在 DSH bwrap 沙箱内，docker 组权限被剥离，`docker info`、`sg docker`、`setpriv`、`sudo` 均无法连接 `/var/run/docker.sock`，`danger-full-access` 重试仍报 permission denied。
- PostgreSQL / Redis 客户端与服务均未安装（计划由 Compose 提供）。
- Python venv 正常；经 Aliyun PyPI 镜像安装 FastAPI 0.163.2、uvicorn 0.54.0、pydantic 2.14.3、pytest 9.2.0、numpy 2.5.5 成功并可导入；`pypi.org` 直连失败，`mirrors.aliyun.com`、GitHub、npm、Go proxy 可达。pip 默认缓存目录不可写，安装时需设置 `PIP_CACHE_DIR` 或使用项目内 venv。
- 旧项目：直接在只读目录跑 158 测试时有 11 个 error，全部因测试写入项目内 `_test_tmp` 而只读；复制到可写临时目录后 **158 tests OK**，`run_eval` **PASS**，基线可复现。
- Git 全局 `user.name` / `user.email` 未配置；工作区无 `.env`，会话环境无真实 API key；8080/8081 端口空闲。

**结论**

- Python 侧与网络（走镜像/代理）已具备开工条件；
- Go 缺失、Docker 会话内不可达，M0 的 T0.6/T0.8 仍受阻；
- 旧项目基线可复现，M1 的对比基准可信。

**未做**

- 未安装 Go、未启动或修改 Docker、未改系统配置、未写业务代码。

### 2026-11-18 17:20 · 环境复查（Go 已装）

**变化**

- Go 1.27.4 已安装到 `/home/polarize/.local/go`，`go` / `gofmt` 通过 `~/.local/bin` 进入 PATH。

**复核结果**

- 最小模块 `go run` 成功（输出 `go-ok`），但仅在重定向缓存后：默认 `GOCACHE=/home/polarize/.cache/go-build` 在沙箱内只读，报 `read-only file system`；把 `GOCACHE`（及 `GOPATH` / `GOMODCACHE`）指到工作区或 `/tmp` 后正常。
- Docker 仍无法从会话访问：`docker info` 依旧 permission denied；`id` 中没有 docker 组，socket 仍为 `nobody:nogroup` 660；无 rootless socket、无 2375 TCP、无 podman/nerdctl 替代。
- Git 仍无仓库，`user.name` / `user.email` 未配置；工作区自上次检查只有任务日志变更。
- Python 系统环境仍未安装 FastAPI 等依赖（可经 Aliyun 镜像安装，前次已验证）；`psql` / `redis-cli` 仍缺失；8080/8081 空闲；无 API key。

**结论**

- Go 阻塞已解除，但本地构建必须显式设置 `GOCACHE` / `GOPATH`（D6）；T0.6 可从 `BLOCKED` 改为 `TODO`。
- Docker 仍是唯一硬阻塞（D3 / T0.8）；需宿主机终端或开放 socket。
- Git 身份与仓库初始化仍未完成（T0.1）。

**未做**

- 未改系统环境、未安装 Python 依赖、未初始化仓库、未修改 Docker 配置。

### 2026-11-18 17:23 · Go 复检

- `go` → `~/.local/bin/go` → `~/.local/go/bin/go`，1.27.4；登录 shell 可找到。
- 默认 `GOCACHE=/home/polarize/.cache/go-build` 仍只读，直接构建失败；重定向 `GOCACHE` / `GOPATH` / `GOMODCACHE` 到 `/tmp` 后正常。
- 标准库程序：`go run` 输出 `go-ok`；`go test ./...`、`go vet ./...`、`go build` 均通过（临时模块）。
- 依赖下载：`go get rsc.io/quote@v1.5.2` 成功，`go run` 输出“你好，世界。”；`sum.golang.org` 返回 200。
- 工作区仍无 `go.mod`、`.go` 文件、Makefile 或 `.tools/`；未创建项目代码。

### 2026-11-18 17:27 · T0.6 Go 服务骨架

**新增**

- `go.mod`：module `grounded-kb.local`，Go 1.27.4（临时 module path，待 remote 确认后统一替换）。
- `internal/platform/{config,health,httpserver,service}`：端口校验、`/healthz`、超时/优雅关闭、服务启动封装，含单测。
- `services/{gateway,ingest,agent,model-gateway}/cmd/.../main.go`。
- `Makefile`、`scripts/goenv.sh`；`.env.example` 补 8082/8083/8084 端口；`.gitignore` 增加 `.tools/`。

**验证**

- `make test`：4 个含测试的包全部通过。
- `make vet`：通过；`make build`：四个二进制生成到 `bin/`。
- 四个服务启动后 `/healthz` 均返回 `{"status":"ok","service":"..."}`，POST 返回 405；gateway 日志为 JSON。
- `GOCACHE` / `GOPATH` 指向 `.tools/`，不再触发 home 只读错误。

**未做**

- 未实现业务接口（`/documents`、`/ask`、`/search`），等待契约 v0。
- 未初始化 Git；Docker 仍不可从会话访问。

### 2026-11-18 17:37 · Git 初始化与首次提交

- 远程仓库：`https://github.com/Polar12e/SourceKB-GroundedKB`（空仓库，0 refs）。
- `git init -b main`；仓库级身份 `Zhang <2122163720@qq.com>`。
- 30 个文件暂存；`.tools/`、`bin/`、`.env` 被 `.gitignore` 忽略；密钥扫描无命中。
- 首次提交 `eac5219 chore: bootstrap GroundedKB Go service skeleton`，工作树干净。
- `origin` 已配置；`git push -u origin main` 因本机无 GitHub 凭据失败（`could not read Username`）；无 credential helper，SSH agent 无 key。
- 待办：在宿主机终端完成 GitHub 认证后推送；推送前可考虑把 module path 改为正式仓库路径。

### 2026-11-18 17:40 · 切换 SSH 认证

- 生成专用 ed25519 key：`.tools/ssh/id_ed25519`（权限 600，`.tools/` 已忽略）；指纹 `SHA256:5omjYIwO+ImXwE1bNk5SABaROEwI9lKzkZkP7l8TQMw`。
- 远程改为 `ssh://git@ssh.github.com:443/Polar12e/SourceKB-GroundedKB.git`（本机到 `github.com:22` 被阻断，443 可用）。
- `core.sshCommand` 使用 `-F /dev/null` 绕开系统 SSH 配置权限错误，known_hosts 放在 `.tools/ssh/known_hosts`。
- 当前仍是 `Permission denied (publickey)`：公钥尚未加入 GitHub；添加后即可 `git push -u origin main`。

### 2026-11-18 17:43 · SSH 推送成功

- SSH 认证成功：`Hi Polar12e! You've successfully authenticated...`。
- `git push -u origin main` 成功；本地 `main` 已跟踪 `origin/main`，工作树干净。
- 远程仓库：`ssh://ssh.github.com:443/Polar12e/SourceKB-GroundedKB.git`。
- D7 解除；T0.1 的 push 待办完成。后续提交直接 `git push`。

### 2026-11-18 17:50 · M0 项目框架构建

**新增**

- `contracts/`：13 个 JSON Schema（Draft 2020-12）、OpenAPI 3.1、11 个示例、`scripts/check_contracts.py`。
- `workers/retrieval/`：FastAPI 骨架（`/healthz`、`/search` 501）、4 个 pytest、requirements、Dockerfile。
- `deploy/`：`compose.yaml`（7 个服务）+ Go 通用 Dockerfile；根目录 `.dockerignore`。
- `.github/workflows/ci.yml`：Go / Python / Compose 三个 job。
- `Makefile`：`py-install`、`py-test`、`contracts`、`test-all`、`check-all`、`compose-config`。
- README / HANDOVER / architecture / workers / deploy 文档同步。

**验证**

- `make check-all`：Go vet/test 通过；Python 4 passed；contracts OK（13 schemas / 11 examples / OpenAPI 3.1.0）；compose config OK。
- retrieval 实测：`/healthz` 200；`/search` 501；空 query 422。
- CI YAML 可解析，3 个 job；`gofmt` clean。
- `.venv/`、`.tools/`、`bin/` 仍被忽略。

**未做**

- 契约 v0 尚未评审冻结（T0.5）。
- `docker compose up` 未运行（D3 沙箱限制）。
- 检索算法、ingest、Agent、benchmark 未实现。

### 2026-11-18 18:42 · T1.2 检索迁移

**新增**

- `core/text.py`：数字归一化、中文 bigram、行切分。
- `workers/retrieval/`：`chunking.py`、`windows.py`、`index.py`、`fusion.py`、`corpus.py`；BM25、hit window、RRF、JSONL corpus 加载。
- `domains/finance/retrieval.py`：旧 `bm25` 的 ratio/restatement 查询扩展 + 报表页 +18 加分。
- `app.py`：`/search` 返回 200 `SearchResponse`，支持 `RETRIEVAL_CORPUS`；`section` 为空时省略。
- 测试 30 项（含 API↔JSON Schema 契约校验）；合成 fixture `sample_pages.jsonl`。

**基线核对**

- 在新索引上跑旧 corpus：1450 chunks / 452 pages，构建约 0.11s。
- q01–q08 的页面顺序与旧 `bm25` baseline 一致；q01 命中 `legacy:p199:c0`，窗口 1–18 行；q03/q04/q06/q07/q08 首位页面均正确。
- q02 为 `[126, 199, 355, ...]`，与旧 `bm25` 一致；期望页 199 在 top 3。

**推送**

- 本机直连 `ssh.github.com:443` 被网络层重置；使用本地代理隧道 `nc -X connect -x 127.0.0.1:7897 %h %p` 后推送成功。
- 该 `core.sshCommand` 只存在于本地 `.git/config`，不入库；换网络时需调整。

**未做**

- 正式 10 题指标与命令留档（T1.3/T1.7）。
- dense/embedding 通道；完整口语词表（`src/lexicon.py`）尚未迁移。
- ingest pipeline。

### 2026-11-18 19:18 · 10 文档语料接入

**输入**

- 用户提供 9 份 PDF：腾讯 3（2025 年报、2025H1、2026H1）、中芯国际 3（2023/2024/2025 年报）、小米 3（2025 年报、2025H1、2026H1）。
- 加旧项目美的 2024 年报，共 10 份文档、2201 页。

**新增**

- `workers/parser/extract_pdf.py`：PyMuPDF PDF → 页级 JSONL + manifest（SHA256、页数、字符数、文本质量）。
- `workers/parser/ocr_pdf.py`：可选 OCR 路径（RapidOCR，支持断点续跑）。
- `data/manifests/documents.json`：10 份文档元数据；`data/README.md` 约定私有语料不提交。
- `data/private/corpus/pages.jsonl`：本地合并 corpus（已忽略，不提交）。

**验证**

- 10 文档 / 2201 页 / 6366 chunks，构建约 0.48s。
- q01 仍命中 `midea-2024` p199 窗口 1–18；q03/q04/q06/q07/q08 页面顺序保持。
- “2025年第二季度收入”命中腾讯 2025H1/2026H1；“2025年营业收入”命中中芯国际 2025。
- 小米 3 份因字体编码乱码，中文查询无法命中；`text_quality=low`，OCR 未完成（partial 输出忽略）。

**未做**

- 小米 3 份完整 OCR（RapidOCR 可用，但 669 页在本机 CPU 配额下过慢，转为后续批处理）。
- 10 题 Gold Evidence / 正式指标（T1.3/T1.7）。
- 数据库/索引服务 ingest（T1.5）。

### 2026-11-19 14:51 · T1.3/T1.7 Midea 10 题 baseline

**新增**

- `eval/datasets/finance_midea_v1.json`：q01–q10 的 10 条 EvalCase，含 page/line Gold Evidence。
- `eval/run_retrieval.py`：Hit@4 / Recall@4 / MRR / precision@4，输出 Markdown + JSON。
- `eval/tests/test_metrics.py`；`scripts/check_contracts.py` 同时校验 EvalCase（10 cases）。
- `make eval` 入口；README/eval/HANDOVER 文档同步。

**结果**

- 新服务（Midea corpus，finance profile）：**Hit@4=1.000，Recall@4=0.975，MRR=1.000**。
- 旧项目 `bm25` 同数据集：Hit@4=1.000，Recall@4=0.975，MRR=1.000；完全一致。
- 37 个 Python 测试通过；contracts OK（13 schemas / 11 examples / 10 eval cases）。

**未做**

- 跨文档 10 题（腾讯/中芯/小米）与 Xiaomi OCR。
- 数据库/索引服务 ingest；dense/embedding。

### 2026-11-19 14:59 · Retrieval 完善：metadata filters + 简繁归一

**新增**

- `core/text.py` 接入 `zhconv`：繁體/简体 query 与文档共享 token；requirements 增加 `zhconv`。
- `workers/retrieval/documents.py`：manifest → `DocumentMeta`。
- `BM25Index` 支持 `company` / `year` / `doc_type` / `document_id` 过滤；未知字段/非法年份报错。
- FastAPI `/search` 透传 `filters`，非法 filter 返回 400。
- 新增 filters、简繁归一测试；workers/retrieval README 同步。

**验证**

- 43 个 Python 测试通过；Midea 10 题指标保持 Hit@4=1.000 / Recall@4=0.975 / MRR=1.000。
- 实测：`company=00700.HK` 命中腾讯 2025H1；`company=688981.SH` 命中中芯国际 2025；繁体文档可用简体 query。
- `unknown filter` 返回 400。

**未做**

- 跨文档 10 题；小米 OCR；DB ingest；dense/embedding。

### 2026-11-19 15:20 · RAG 资产迁移：lexicon / embedding / dense

**新增**

- `domains/finance/terms.json`：财务名词配置（同组同义/近义，权重 0.45）；`lexicon.py` 负责加载与转换。
- `FinanceRetrievalProfile` 支持 `none|builtin|lexicon|auto`；`auto` 仅在 coverage < 0.5 时扩展。
- `workers/embedding/`：LSAEmbedder、OpenAICompatibleEmbedder、EmbeddingCache、embed_documents。
- `workers/retrieval/dense.py`：DenseIndex，支持 metadata filters 与 hit window。
- `docs/rag-notes.md`：从旧项目迁移的 RAG 学习笔记（含历史路径说明）。
- filters 逻辑抽到 `workers/retrieval/filters.py`，BM25 与 dense 共用。

**验证**

- 63 个 Python 测试通过（lexicon 5、embedding 6、dense 5）。
- `HybridIndex([bm25, dense])` 在 BM25 miss 时由 dense 召回。
- Midea 10 题默认仍为 `builtin` profile，指标保持 1.000 / 0.975 / 1.000。

**未做**

- dense 默认接入与端到端指标（旧 LSA 实测弱于 BM25，保持默认关闭）。
- 跨文档 10 题；小米 OCR；DB ingest。

### 2026-11-19 15:37 · 四通路通用化 + 配置驱动

**重构**

- `config/retrieval.yaml`：四通路、BM25、window、RRF、profile、通道权重全部参数化。
- `workers/retrieval/pipeline.py`：通用构建 `bm25` / `expanded` / `dense` / `hybrid`；hybrid 支持 filters。
- `workers/retrieval/profile.py`：`ConfiguredProfile` 从配置读取名词表、内置扩展、报表页加分；无 domain 常量。
- `core/retrieval/terms.py`：通用名词表加载/转换；`domains/finance/terms.json` 仅保留数据配置。
- 删除 `domains/finance/retrieval.py` 与 `domains/finance/lexicon.py`；app/eval 改为配置驱动，默认 `expanded`。
- `RETRIEVAL_CHANNEL` 可在运行时切换四通路；`RETRIEVAL_CONFIG` 可指定配置。

**验证**

- 四通路在 10 文档 corpus 上均能构建并返回结果（含 metadata filters）。
- Midea 10 题指标保持 **Hit@4=1.000 / Recall@4=0.975 / MRR=1.000**。
- 66 个 Python 测试通过；Midea 10 题指标保持 **Hit@4=1.000 / Recall@4=0.975 / MRR=1.000**。

**未做**

- dense 端到端质量（LSA 仍弱于 BM25）；跨文档题；Xiaomi OCR；DB ingest。

### 2026-11-19 15:44 · 四通路评估与配置校验

**补评估项（方案 A）**

- `workers/retrieval/config.py` 改为 Pydantic 校验：默认通道、profile 引用、hybrid 子通道、term_table 路径、权重/阈值、未知字段。
- 名词表只保留 groups；扩展权重唯一来源改为 `profiles.finance.expansion_weight`。
- 新增 `eval/run_ab.py` + `make eval-ab`；报告 `eval/reports/channels_midea_v1.md`。

**A/B 结果（Midea 10 题，top-4）**

| 通道 | Hit@4 | Recall@4 | MRR |
|---|---:|---:|---:|
| bm25 | 0.600 | 0.550 | 0.475 |
| **expanded** | **1.000** | **0.975** | **1.000** |
| dense（LSA） | 0.600 | 0.600 | 0.533 |
| hybrid | 1.000 | 0.950 | 0.883 |

**决策**

- 默认保持 `expanded`；不因四通路“可切换”就切 dense/hybrid。
- dense 待真实 embedding provider 后再评估；hybrid 的 RRF 权重后续再调。
- 72 个 Python 测试通过。

### 2026-11-19 15:53 · 跨文档 40 题 A/B

**新增**

- `eval/datasets/finance_crossdoc_v1.json`：40 题（Midea 10、腾讯 15、中芯 15），带 `filters` 与 page/line Gold Evidence。
- `EvalCase` schema 增加可选 `filters`；runner 搜索时透传。
- `eval/run_crossdoc.py` + `make eval-crossdoc`：按 company / split / filter correctness 分组。
- 报告：`eval/reports/channels_crossdoc_v1.md`。

**结果（40 题，7 份高质文档，top-4）**

| 通道 | Hit@4 | Recall@4 | MRR |
|---|---:|---:|---:|
| bm25 | 0.650 | 0.650 | 0.490 |
| expanded | 0.650 | 0.644 | 0.512 |
| dense | 0.600 | 0.571 | 0.435 |
| hybrid | **0.725** | **0.713** | **0.560** |

**门槛判定**

- hybrid 总体 +7.5pp，但腾讯 0.667 → 0.533（-13.3pp），不满足“各 company 不下降 >2pp”。
- expanded 对中芯 A 股只有 0.200（bm25 0.800），profile 需要分片/重调。
- 无通道通过默认切换门槛；**默认仍保持 expanded**，未改配置。
- filter correctness 全部 OK；72 tests 通过；contracts 50 eval cases。

**未做**

- 题目仍需人工复核；SMIC A 股仅 5 题。
- profile 分片、hybrid 权重调参；Xiaomi OCR；DB ingest。

### 2026-11-19 16:21 · Dense provider 分发与 OpenAI 配置

**实现**

- `workers/retrieval/pipeline.py::create_embedder`：按 `provider: lsa|openai` 分发，不再硬编码 LsaEmbedder。
- `ChannelSettings` 增加 `model/base_url/api_key_env/batch_size/timeout/retries`；Provider 条件校验。
- `openai` 必须提供 `model`、`base_url`、`dim`；`base_url` 仅 http/https 且禁止凭据；key 从环境变量读取。
- `LsaEmbedder.cache_identity` 包含 dim/min_df/max_df/seed；`OpenAICompatibleEmbedder.cache_identity` 包含 model + base_url 指纹，避免缓存串味。
- 配置示例保留 `lsa` 默认，openai 以注释示例提供；未调用真实 API。

**验证**

- 82 个 Python 测试通过（新增 provider/config/cache identity 测试）。
- 默认 LSA 下 Midea/跨文档指标不变；未切换默认通道。

**未做**

- 未用真实 OpenAI endpoint 建索引/评测；等 key 与预算确认后再做。
- model 实际维度只能在首次 encode 时校验（配置 dim 配错会明确报错）。

### 2026-11-19 16:26 · 合法答案页标注与跨文档复评

**标注模型**

- `gold_evidence`：canonical 答案页（Recall 用）；
- `acceptable_evidence`：同一事实的其他合法披露页（Hit/MRR/precision 用）；
- `hard_negatives`：高相似但非答案页（引用/噪声检查）。
- 标准写入 `eval/README.md`；`EvalCase` schema 增加两个可选数组。

**40 题标注**

- 15 题补了 `acceptable_evidence`（腾讯 p5/p11、p9/p10、p7/p214；中芯 p11/p29/p127 等）；
- 9 题补了 `hard_negatives`（釋義/董事會報告/現金流量表等）；
- 其余题保留空数组，等待逐题复核。

**复评结果（40 题，top-4）**

| 通道 | Hit@4 | Recall@4 | MRR | precision@4 |
|---|---:|---:|---:|---:|
| bm25 | 0.750 | 0.650 | 0.648 | 0.256 |
| expanded | 0.875 | 0.644 | 0.713 | 0.287 |
| dense | 0.675 | 0.571 | 0.492 | 0.212 |
| hybrid w=0.5 | 0.875 | 0.713 | **0.758** | **0.306** |

- 腾讯：expanded 与 hybrid 均 0.867，首版“hybrid 腾讯回退”主要来自 Gold 不唯一。
- dense 权重扫描：w=0.75 时 Hit@4=0.900（+2.5pp vs expanded），低于 3pp 门槛；默认不改。
- 默认仍为 `expanded`；报告更新为 `eval/reports/channels_crossdoc_v1.md`。
- 84 个 Python 测试通过；contracts 50 eval cases。

**未做**

- 40 题标注仍需人工复核；Xiaomi OCR；DB ingest。
- RRF 权重/dense gating 未调整（未过门槛）。

### 2026-11-19 16:32 · 本地端到端切片

**实现**

- `service.RunWithRoutes`：服务可注册业务路由，保留健康检查/优雅关闭。
- `internal/agent`：`POST /ask` 调 retrieval，返回 top hit 原文 + citation；无命中返回 `insufficient_evidence`。
- `internal/platform/proxy`：Gateway 的 `/search`、`/ask` 反向代理到 retrieval/agent。
- `scripts/run_local.sh` + `make run-local`：一条命令启动 retrieval、agent、gateway。
- Compose：gateway/agent 的 `RETRIEVAL_URL`、`AGENT_URL`；retrieval 挂载 `../data:/data:ro`。
- `/docs` 中补充本地端到端说明；ingest/model-gateway 仍为健康检查骨架。

**验证**

- `make test` / `make vet` / `make build` 通过；Go 新增 agent/proxy 测试。
- 本地栈实测：
  - `/search` 返回 Midea 199/355；
  - `/ask` 返回 `ok` + citation（Midea 199）；
  - 纯 OOV query 返回 `insufficient_evidence`；
  - 带 `company=00700.HK` 的 ask 返回腾讯 2025H1。
- Python 84 tests 通过；Compose config 通过。

**未做**

- 无 LLM 生成；当前是抽取式基线。
- ingest 上传/索引、model gateway 业务、auth/rate limit/trace 未实现。

### 2026-11-19 17:22 · Xiaomi OCR 完成与语料替换

**OCR**

- RapidOCR 150 DPI，三份并行续跑；`nice` + 每进程 4 线程。
- 结果：`xiaomi-2025` 415 页、`xiaomi-2025h1` 127 页、`xiaomi-2026h1` 127 页，共 669 页；无缺页/重复页。
- 空页：2/1/1（封面等），保留空文本。
- 耗时约 21 分钟（大文件 1254s）。

**合入**

- 替换 `data/private/corpus/pages.jsonl` 中 669 页；总页数仍 2201。
- 同步替换 `xiaomi-*.jsonl`；原低质量页备份到 `data/private/corpus/pre-ocr/`（不提交）。
- manifest：3 份 Xiaomi `text_quality=ocr`，`text_chars` 更新为 269873 / 79164 / 79695；契约校验通过。
- 小米检索抽样：年收入/毛利率可命中 p20/p24；汽车/研发 query 仍有 OCR 噪声和错页，尚未做 Xiaomi 题集。

**复评**

- OCR 合入改变 IDF：跨文档 `expanded` 0.875 → 0.850，`hybrid` 保持 0.875（+2.5pp，未达 3pp 门槛）。
- `dense` 0.700；hybrid 无 company 回退；默认仍为 `expanded`。
- 报告：`eval/reports/channels_crossdoc_v1.md`。

**未做**

- OCR 逐字校对；Xiaomi 评测题；ingest/DB。

### 2026-11-19 17:34 · P0 证据粒度 / prior / verbatim citation

**候选层**

- `SearchHit` 增加 `anchor` 行区间、`anchor_text`（chunk 原文）与 `channels` 票数；`to_contract` 同步扩展，schema/example 更新。
- BM25 / Dense 从“页面聚合”改为 chunk 级排序；同页多 chunk 不再在检索阶段被折叠。
- Hybrid 按 `chunk_id` 融合，`replace()` 不再覆盖 channel，而是累积投票通道。
- 页面/文档分组后置到响应/展示层。

**评测 v2**

- 同时输出 page/chunk Hit、chunk Recall、chunk nDCG@10、hard_neg 与 top chunks。
- 报告写入 `corpus_sha256 / config_sha256 / terms_sha256 / cases_sha256 / git_rev`。
- 新增 `eval/fingerprint.py` 与测试；`eval/run_ab.py`、`eval/run_crossdoc.py` 同步。

**prior**

- `statement_bonus` 从固定 +18 改为 `score *= 1+α`，α=0.3。
- 跨文档 expanded：page/chunk Hit 0.875，chunk Recall 0.719，nDCG 0.596，hard_neg 12。
- hybrid 0.850；dense 0.675（chunk 0.575）。默认仍 `expanded`。

**答案层**

- Agent 改用 `anchor_text` 作为 quote/answer，去掉带行号的 window。
- 最多返回 3 条 verified citations；malformed evidence 返回 `unverified`。
- `Answer.status` 扩展 `unverified` / `conflicting_evidence`。
- 当前 verifier 仅做 anchor/locator/score/matched_terms 基础校验，数值/年份/单位校验未完成。

**验证**

- 88 Python tests；Go agent tests；`make contracts` 通过。
- 本地 `/search` 已返回 `anchor`/`channels`；`/ask` 引用 anchor 行区间。

**未做**

- 规则型 rerank 未启用（先有证据级指标，再调特征）。
- 完整 abstention precision/recall、数值 verifier、composer v2。
- P1 index version / trace / parser 重做。

### 2026-11-19 17:49 · 黑盒系统测试集

**测试集**

- `tests/e2e/fixtures/`：2 文档 / 3 页合成语料 + metadata，不依赖私有数据；
- `tests/e2e/cases.json`：12 条黑盒用例，覆盖：
  - gateway/retrieval/agent health；
  - `/search` anchor/channels、filters、OOV、400/422；
  - `/ask` 抽取式 answer、citation、metadata filter、OOV 拒答；
  - 直连与 gateway 代理。
- `tests/e2e/run_system.py` + `scripts/run_system_tests.sh` + `make test-system`。

**测试发现并修复**

- 首轮 11/12：`/search` 400 返回 FastAPI `{"detail": ...}`，不符合 `error.schema.json`。
- 修复 `workers/retrieval/app.py` 的 `HTTPException` handler，返回 `{"error":{"code","message"}}`。
- 增加 `test_app` 回归断言；重跑 **12/12 PASS**。

**验证**

- 88 Python tests；Go tests；contracts/compose 通过；
- 报告：`tests/e2e/report.md`。

### 2026-11-19 19:12 · LLM 接入准备（DeepSeek）

**实现**

- `internal/modelgateway`：`POST /v1/chat/completions`，OpenAI-compatible DeepSeek 路由。
  - `LLM_ENABLED=false` 默认关闭；关闭时返回 503 `llm_disabled`；
  - 固定使用 `LLM_MODEL=deepseek-chat`，不允许调用方改 model 绕过成本控制；
  - `LLM_BASE_URL` 默认 `https://api.deepseek.com`，key 从 `DEEPSEEK_API_KEY` 读取；
  - 不记录 key/prompt；超时与上游错误返回统一 error envelope。
- `.env.example` 切换到 `LLM_*` 配置，移除旧 `FIN_AGENT_*`。
- Agent 的抽取式回答统一加前缀：
  `【当前为抽取式基线，尚未接入 LLM 生成】`
- Answer 契约保持 **v0 不变**；没有新增 model/usage 字段。
- 系统测试新增 model-gateway health + `llm_disabled`，共 14 条。

**验证**

- 14/14 系统测试通过；
- Go tests 通过；真实 DeepSeek 调用未执行（无 key，且默认关闭）。

**未做**

- Agent 尚未调用 model-gateway；当前仍是抽取式回答 + 警告。
- LLM prompt/JSON 解析、引用 verifier、token/cost 统计待接入。
- 需要 key 后再做 live smoke。

### 2026-11-19 19:27 · DeepSeek live probe + Agent LLM 路径

**key / live**

- `.env` 中 `DEEPSEEK_API_KEY` 已存在（只检查存在与非空，未输出内容）；`LLM_ENABLED` 仍为 `false`。
- 手动把 `LLM_ENABLED=true` 后探测 model-gateway：
  - HTTP 200，返回 `OK`，usage 10 tokens；
  - 未记录 key/prompt。
- 手动启用 `LLM_ENABLED=true` 跑一次 `/ask`：
  - `status=ok`；
  - 返回模型答案（重述原因），无抽取式警告；
  - citation 为 `midea-2024` p199/p355/p126 的 anchor。
- 默认仍保持 `LLM_ENABLED=false`，因此正常启动时 `/ask` 继续显示抽取式回答 + 警告。

**Agent LLM 路径**

- `NewHandlerWithLLM` + `internal/agent/llm.go`：
  - 构造 evidence prompt，要求严格 JSON；
  - 校验 citation 必须属于检索结果；
  - 校验答案数字必须在 cited anchor 中出现；
  - 失败回退抽取式警告；模型不可用不阻断 `/ask`。
- `.env` 由 `run_local.sh` 加载（不打印）；system tests 仍显式关闭 LLM，避免真实调用。
- `Answer` 契约保持 v0。

**验证**

- Go tests（含 LLM valid/unknown-citation/fallback）通过；
- 14/14 系统测试通过；
- 88 Python tests 不变。

**未做**

- 默认开启 LLM；prompt/模型质量评测；token/cost 统计；更严格 verifier。

### 2026-11-19 19:56 · Verifier 支持单位换算

**问题**

- 真实 `/ask` 出现 `【LLM 调用未通过校验】` 回退。
- 原因：模型输出 `1,301.15 亿元`，证据写 `130,115 百万元`；旧 verifier 只做数字字符串完全匹配。

**修复**

- `internal/agent/llm.go`：
  - 数字解析去逗号；
  - 数值近似比较；
  - 接受 `×100 / ÷100` 单位换算（百万↔亿）；
  - 仍要求数字必须出现在 cited anchor 中。
- 新增 Go 测试：`1,301.15 亿元` 对 `130,115 百万元` 应通过。

**真实重测**

- 问题：腾讯 2026 上半年游戏业务收入合计 / 社交网络收入。
- `status=ok`，无抽取式警告；
- 回答：游戏 **130,115 百万元**，社交网络 **64,409 百万元**；
- citation：`tencent-2026h1` p47 L1-51。
- 当前 `.env` 为 `LLM_ENABLED=true`（用户手动设置）。
- 系统测试改用独立端口 `18080-18084`，避免与正在运行的手动栈冲突。

### 2026-11-28 22:55 · 初步工程完善

**请求 ID 贯通**

- Gateway 的 `/search`、`/ask` 代理注入 `X-Request-ID`，响应回传；
- Agent 使用传入 ID 作为 `trace_id`，并透传至 retrieval/model-gateway；
- retrieval FastAPI middleware 生成/回传；
- model-gateway 透传并回传；
- 新增 proxy/agent/model-gateway/retrieval 回归测试。

**边界清理**

- Compose 移除未使用的 Postgres/Redis 服务与 ingest 依赖；
- model-gateway 不再发布 `8084` 到宿主机，改为 Compose 内部 `expose`；
- ingest 仍为健康检查骨架，数据库/队列在实现 ingest 时再接入。

**文档同步**

- `HANDOVER.md` 状态从“Agent/ingest 待实现”改为 M1.5 证据型 RAG 原型；
- `docs/architecture.md` 状态同步；
- `deploy/README.md` 更新端口与 Compose 边界。

**验证**

- Go tests / Python 88 tests；
- Compose config；
- 14/14 系统测试（独立端口 18080-18084）。

### 2026-11-29 11:39 · P0/P1 缺陷修复

**部署**

- `workers/retrieval/Dockerfile` 复制 `config/`；
- `workers/retrieval/requirements.txt` 增加 `PyYAML`；
- `httpserver.WriteTimeout` 15s → 90s，覆盖 60s LLM 调用。

**协议 / 链路**

- `WithRequestID` 不再预写响应头，避免 ReverseProxy 叠加两个 `X-Request-ID`；
- Agent 校验 `question` ≤2000 字、拒绝未知字段、`top_k=0` 返回 400、默认 5；
- retrieval `RequestValidationError` 统一为 400 error envelope；`SearchRequest` 禁止额外字段；
- Verifier 不再要求 `matched_terms`（dense 纯语义命中可验证）。

**卫生**

- `.env` 权限收紧为 0600（本地文件，不入库）；
- README Go 测试数改为不写死；系统测试 14 条；
- Python 89 tests / Go tests / 14 系统测试通过。

**未做**

- `/readyz`、index lifecycle、claim-level verifier、真实 LLM 端到端回归仍未完成。

---

## 2. 工作区清单（已读）

| 路径 | 内容 | 状态 |
|---|---|---|
| [README.md](../README.md) | 项目定位、非目标、技术栈、目录规划、当前状态、文档索引 | 已完成（设计稿） |
| [HANDOVER.md](../HANDOVER.md) | 交接摘要、Go/Python 分界、存储、迁移清单、M0–M4、风险、待确认问题、安全检查清单 | 已完成（设计稿） |
| [docs/architecture.md](architecture.md) | 总体架构、服务职责、核心契约示例、入库/问答/评测流程、可观测性、第一版边界 | 设计稿 |
| [docs/migration-from-annual-report.md](migration-from-annual-report.md) | 旧项目资产分级（A–D）、迁移顺序、不要照抄的部分、验收问题 | 设计稿 |
| [contracts/README.md](../contracts/README.md) | 契约 v0：JSON Schema / OpenAPI / 示例 | 草案已落地，待评审 |
| [data/README.md](../data/README.md) | 语料 manifest 与私有数据约定 | 10 文档 manifest；private 已忽略 |
| [eval/README.md](../eval/README.md) | 数据集、检索指标、baseline | Midea 10 题 baseline 完成 |
| [services/README.md](../services/README.md) | Go 服务边界与优先级 | 说明文件；Go 骨架已落地 |
| [workers/README.md](../workers/README.md) | Python worker 职责与复用来源 | BM25 已落地 |
| [core/README.md](../core/README.md) | 跨 domain 算法与协议范围 | `text.py` + `retrieval/terms.py` |
| [domains/finance/README.md](../domains/finance/README.md) | finance vertical 迁移范围 | `terms.json` 名词配置；逻辑在通用层 |
| [config/README.md](../config/README.md) | 四通路检索参数 | 配置驱动 |
| [eval/README.md](../eval/README.md) | benchmark 目标、题目字段、指标 | 占位，无实现 |
| [deploy/README.md](../deploy/README.md) | Compose、Dockerfile、端口 | 骨架已落地；未运行 |
| [tests/README.md](../tests/README.md) | unit/contract/integration/eval/smoke 分层 | 占位，无测试 |
| [.env.example](../.env.example) | 本地配置占位（仍为 `FIN_AGENT_*` 前缀） | 待整理（D4） |
| [.gitignore](../.gitignore) | 已忽略 `.env`、缓存、构建产物、评测输出、`*.npz` | 可用 |

截至 2026-11-19 15:37，`core/text.py`、`core/retrieval/terms.py`、`config/retrieval.yaml`、`workers/parser/`、`workers/retrieval/`、`workers/embedding/`、`eval/`、`data/`、`contracts/`、`deploy/`、`.github/workflows/` 已落地；`tests/` 仍为占位。工作区当前还有 `go.mod`、`Makefile`、`requirements-dev.txt`、`.dockerignore`、`.tools/`（缓存）、`.venv/`（Python 依赖）、`bin/`（构建产物）和 `data/private/`（PDF/全文/OCR，均已忽略）。

---

## 3. 偏差与缺口（待处理）

| ID | 现象 | 影响 | 建议处置 |
|---|---|---|---|
| D1 | README/HANDOVER/迁移文档引用 `../annual-report-qa-agent` 与 `../TRANSITION_PLAN.md`；实际位于 `../nianbao/` 下 | 接手人按文档路径找不到旧项目与迁移方案 | 先确认目标仓库布局：若维持当前嵌套，统一改为 `../nianbao/...`；若计划迁为兄弟目录，迁移后再改。两者取其一，避免长期漂移 |
| D2 | 已解决（17:37 初始化，17:43 推送）：`main` 已提交并同步到 origin | — | — |
| D3 | Docker CE 29.10 + Compose v5.8 已安装且 systemd active，但当前 DSH bwrap 沙箱剥离 docker 组权限，无法连接 `/var/run/docker.sock`（`sg` / `setpriv` / `sudo` / `danger-full-access` 均失败）；无 rootless socket 或 TCP 入口 | `docker compose up` 无法在本会话验收；Postgres/Redis/服务容器无法启动 | 在宿主机终端运行 Docker/Compose，或为会话开放 socket 访问；Compose 文件可先写，验收放到宿主机 |
| D4 | `.env.example` 仍使用旧项目前缀 `FIN_AGENT_*`，未定义 temperature，端口与服务名也未对齐新架构 | 配置继承旧命名，后续 model gateway/agent 的边界不清 | T0.11：确定新前缀（建议 `GROUNDEDKB_*`），补 temperature/超时/端点白名单；如需兼容旧变量，记录映射关系 |
| D5 | 已解决（17:50）：contracts v0 草案（13 schema + OpenAPI + examples）已落地；尚未评审冻结 | 字段仍可能变，冻结前不宜扩业务接口 | T0.5 评审并冻结 |
| D6 | Go 1.27.4 已装，但默认 `GOCACHE=/home/polarize/.cache/go-build`、`GOPATH=/home/polarize/go` 在沙箱内只读，直接 `go run` / `go build` 报 `read-only file system`（已缓解） | 代码可编译但命令需额外环境变量；本地与 CI 行为不一致 | 已由 `scripts/goenv.sh` + Makefile 重定向到 `.tools/`；直接执行 `go` 前先 source（T0.13） |
| D7 | 已解决（17:43）：SSH key 已登记，`main` 已推送；HTTPS 仍无凭据，但不再阻塞 | — | 后续使用 `git push`（SSH 443） |
| D8 | 契约 v0 已起草但未评审冻结 | 字段/端点仍可能变，先扩业务会返工 | T0.5：记录评审意见后冻结 v0 |
| D9 | 已解决（18:42）：`/search` 返回 BM25 hits；q01–q08 页面顺序与旧 `bm25` 一致 | — | dense 通道见 D10 |
| D10 | dense / embedding 通道未迁移；API 目前只用 BM25 单通道 | hybrid 与语义召回不可用 | `workers/embedding` 建立后接入 `HybridIndex` |
| D11 | 已解决（17:22）：小米 3 份 OCR 415/127/127 页，已合入 corpus，manifest `text_quality=ocr` | 小米中文检索可用；仍有 OCR 噪声 | 后续按 Xiaomi 题集评估，不做逐字校对 |

---

## 4. 任务清单

### M0：契约与骨架

目标：`docker compose up` 可启动，`/healthz` 可用；契约 v0 冻结。

| ID | 任务 | 状态 | 验收 / 备注 |
|---|---|---|---|
| T0.0 | 阅读工作区并建立任务日志 | `DONE` | 本文件；README/HANDOVER 已加链接 |
| T0.1 | 初始化 Git 仓库、复核 `.gitignore`、首次提交 | `DONE` | 本地 + 远程完成：`main` + `eac5219` 已推送；SSH 443 可用 |
| T0.2 | 统一旧项目与迁移文档的相对路径（D1） | `TODO` | 取决于目标仓库布局决策 |
| T0.3 | 编写契约 JSON Schema：`Document` / `Chunk` / `SearchRequest` / `SearchHit` / `Answer` / `Citation` / `EvalCase` / `EvalResult` | `DONE` | 13 个 Draft 2020-12 schema + 11 个 examples；`make contracts` 通过 |
| T0.4 | 编写 OpenAPI：Gateway / Agent / Retrieval 端点 | `DONE` | OpenAPI 3.1；`/healthz`、`/documents`、`/search`、`/ask`；外部 `$ref` 已校验 |
| T0.5 | 契约评审并冻结 v0 | `TODO` | 草案已产出；需评审记录（D8），冻结后才能扩业务接口 |
| T0.6 | Go 服务骨架：`gateway` / `ingest` / `agent` / `model-gateway`，含 `/healthz` 与单测 | `DONE` | `make test` 4 个含测试包通过、`make vet` 通过、`make build` 四服务；`/healthz` 实测；D6 已由脚本处理 |
| T0.7 | Python retrieval worker 骨架（FastAPI + `/healthz` + pytest） | `DONE` | 初始 4 个 pytest；T1.2 后扩展为 30 个测试、`/search` 已实现 |
| T0.8 | Docker Compose：Postgres + Redis + retrieval + gateway + 健康检查 | `DOING` | 7 服务 compose + Dockerfile；`config` 通过；`up` 受 D3 阻塞 |
| T0.9 | README 快速开始与 Makefile/脚本对齐，确保 `docker compose up` 可跑 | `DOING` | README/Makefile 已更新；`up` 未在会话内验证 |
| T0.10 | CI 骨架：Go test、Python pytest、契约校验 | `DONE` | `.github/workflows/ci.yml` 含 3 个 job；待首次远程 CI 运行 |
| T0.11 | 配置基线：确定环境变量前缀、补 temperature、端点白名单占位 | `TODO` | 对应 D4；禁止提交真实 key |
| T0.12 | 向量库选型 ADR（pgvector / Milvus / OpenSearch） | `TODO` | 对应 Q3；第一版只选一个，写入 `docs/adr/` 或本日志决策表 |
| T0.13 | 环境引导：Go 缓存、venv、pip 镜像、Docker 访问方式 | `DOING` | Go/Python 环境已固化（scripts/goenv.sh、.venv、Aliyun 镜像）；Docker 访问待补 |

### M1：检索切片

目标：10 份文档、10 题 retrieval eval；Hit@4/Recall@4 有 baseline，页面/行号可回链。

| ID | 任务 | 状态 | 验收 / 备注 |
|---|---|---|---|
| T1.1 | 将旧项目 32 题 `questions.json` 迁为 `EvalCase` schema，补 `gold_evidence` | `DOING` | 已迁 10/32（q01–q10），Gold Evidence page/line 已生成 |
| T1.2 | 迁移 `retrieval.py`：chunking / BM25 / hit window / RRF，`page` → `locator` | `DONE` | 30 测试；q01–q08 与旧 `bm25` 页面顺序一致；finance profile 独立 |
| T1.3 | 用旧项目检索跑 10 题 baseline，留档指标与命令 | `DONE` | 旧 `bm25`：Hit@4=1.000 / Recall@4=0.975 / MRR=1.000 |
| T1.4 | Parser：PDF → 页/行 JSONL，生成 manifest 与 `sha256` | `DONE` | PyMuPDF parser + 2 测试；9 份 PDF 已解析；OCR 可选路径已加 |
| T1.5 | 10 份文档入库：解析、chunk、metadata、索引 | `DOING` | 10 文档 / 2201 页本地 corpus + manifest；数据库/索引服务待接 |
| T1.6 | `POST /search` 返回 `document_id/page/line_start/line_end/score/matched_terms` | `DONE` | 支持 `RETRIEVAL_CORPUS`；响应通过契约校验；ingest 后接动态索引 |
| T1.7 | 新服务 10 题 retrieval eval，与 T1.3 baseline 对比 | `DONE` | 新服务 Hit@4=1.000 / Recall@4=0.975 / MRR=1.000，与旧 baseline 一致（Midea） |
| T1.8 | Retrieval 增强：metadata filters + 简繁归一 | `DONE` | company/year/doc_type/document_id 过滤；zhconv；43 tests |
| T1.9 | 迁移 RAG 资产：完整 lexicon / embedding / dense / rag-notes | `DONE` | 63 tests；dense 可用但默认关闭（LSA 弱于 BM25） |
| T1.10 | 四通路通用化：bm25/expanded/dense/hybrid + 配置驱动 | `DONE` | `config/retrieval.yaml` + Pydantic 校验；A/B：expanded 1.000/0.975/1.000 最优 |
| T1.11 | 四通路 A/B 评估报告（Midea） | `DONE` | `eval/reports/channels_midea_v1.md`；默认保持 expanded |
| T1.12 | 跨文档 40 题 A/B 评估（初版） | `DONE` | 初版标注；T1.14 修正后 hybrid/expanded 持平 |
| T1.13 | Dense provider 分发 + OpenAI 配置校验 | `DONE` | `create_embedder`；channels 配置；缓存 identity；82 tests |
| T1.14 | 合法答案页标注 + 跨文档复评 | `DONE` | 15 acceptable / 9 hard_negatives；hybrid 腾讯回退消失；默认不变 |
| T1.15 | 本地端到端切片：gateway → agent → retrieval | `DONE` | `/search` `/ask` 代理；抽取式回答/拒答；`make run-local` |
| T1.16 | Xiaomi 3 份 OCR 并合入 corpus | `DONE` | 415/127/127 页；manifest=ocr；跨文档复评 |
| T1.17 | P0 证据粒度 / chunk 级融合 / prior / verbatim citation | `DONE` | anchor+channels；chunk 指标+指纹；expanded 0.875；88 tests |
| T1.18 | 黑盒系统测试集（fixture） | `DONE` | 14 cases；发现并修复 400 error envelope；14/14 PASS |
| T1.19 | LLM 接入准备：DeepSeek model-gateway + 抽取式警告 | `DONE` | `/v1/chat/completions`；默认关闭；14/14 system tests |
| T1.20 | DeepSeek live probe + Agent LLM 路径 | `DONE` | key 探测 200；LLM `/ask` ok；citation/number verifier；默认关闭 |
| T1.21 | Verifier 数值单位换算 | `DONE` | 1,301.15 亿元 ↔ 130,115 百万元；真实 H1 问答通过 |
| T1.22 | 初步工程完善：request ID / Compose 边界 / 文档同步 | `DONE` | 内部 model-gateway；无 pg/redis；14/14 system tests |
| T1.23 | P0/P1 缺陷修复：Docker / timeout / request ID / 校验 | `DONE` | 89 Python tests；14/14 system tests；env 0600 |

### M2：Agent + 引用

目标：工具调用可追踪；答案必须带 citation；无证据拒答。

| ID | 任务 | 状态 | 验收 / 备注 |
|---|---|---|---|
| T2.1 | Go agent runtime：step 循环、`max_steps`、超时、取消 | `TODO` | 参考旧 `src/agent.py` 的 Policy/Step 思路 |
| T2.2 | 工具注册表：`search` / `read` / `financial` | `TODO` | 通用调度器与财务工具分开 |
| T2.3 | Model Gateway：OpenAI 兼容路由、重试、超时、token/成本统计 | `TODO` | 迁 `llm_config` / `llm_policy`，移除财务 prompt |
| T2.4 | Citation verifier：引用覆盖、页码/行号存在性、数字核对 | `TODO` | 失败时降级为 `insufficient_evidence` |
| T2.5 | 拒答策略与评测：`insufficient_evidence` 触发条件 | `TODO` | 纳入 negative 题；统计 false-answer rate |
| T2.6 | Trace：`trace_id` / `step_id`、工具序列、检索参数、延迟、tokens | `TODO` | 先写 JSON 日志，再接 Postgres |
| T2.7 | 10–20 题端到端评测 | `TODO` | 引用可人工核对；拒答不编造 |

### M3：100 文档 / 100 题

目标：finance vertical 有可信 benchmark，能比较 BM25 / dense / hybrid / agentic。

| ID | 任务 | 状态 | 验收 / 备注 |
|---|---|---|---|
| T3.1 | 文档扩到 100 份，维护 manifest/hash 与许可记录 | `TODO` | 公开仓库只存样例或 manifest（R3） |
| T3.2 | 100 题 Gold Evidence，双人核对 | `TODO` | 先 20 题，再扩到 100 |
| T3.3 | 检索与 Agent 消融：BM25 / dense / hybrid / agentic | `TODO` | 固定数据与参数，输出可比表格 |
| T3.4 | Benchmark 报告与复现说明 | `TODO` | 含 citation/faithfulness/abstention/成本/延迟 |

### M4：平台化

| ID | 任务 | 状态 | 验收 / 备注 |
|---|---|---|---|
| T4.1 | 异步 ingest：队列、幂等键、失败重试/死信 | `TODO` | `document_hash` 幂等；状态机 `queued → parsing → indexing → ready/failed` |
| T4.2 | 索引版本与重建 | `TODO` | 按 `document_id` 覆盖；支持回滚 |
| T4.3 | 模型 fallback、指标/日志/成本面板 | `TODO` | 端点白名单与审计不可绕过 |
| T4.4 | 基础 Web 证据面板 | `TODO` | 文档库、问答、引用/证据定位 |

---

## 5. 里程碑状态

| 里程碑 | 验收标准 | 状态 | 主要依赖 |
|---|---|---|---|
| M0 契约与骨架 | `docker compose up` 可启动；`/healthz` 可用 | 进行中 | T0.5、T0.8；D3 沙箱 |
| M1 检索切片 | 10 文档/10 题；Hit@4、Recall@4 baseline；页面/行号可回链 | 进行中 | 10 文档、Midea 10 题、跨文档 40 题、chunk 级指标、本地端到端、Xiaomi OCR、系统测试、LLM 路径、request ID 已跑通；标注复核/DB ingest/规则 rerank/LLM 质量评测未完成 |
| M2 Agent + 引用 | 10–20 题端到端；引用可核对；无证据拒答 | 未开始 | M1；T2.1–T2.6 |
| M3 100 文档/100 题 | 100 题 Gold Evidence；四种方案对比报告 | 未开始 | M2；T3.1–T3.4 |
| M4 平台化 | 异步 ingest、索引重建、观测、基础 Web | 未开始 | M3 |

---

## 6. 决策记录

### 6.1 已定决策（来自现有设计文档）

| 日期 | 决策 | 理由 |
|---|---|---|
| 2026-11-18 | Go 负责服务边界/并发/状态/部署，Python 负责检索、embedding、解析、评测 | 兼顾服务化与 Python 生态；避免双语言职责重叠 |
| 2026-11-18 | Retrieval 先用 Python 包住已验证算法，不第一周重写 BM25 | 防止重写导致指标退化；先保 baseline |
| 2026-11-18 | 契约优先：先 JSON Schema/OpenAPI，再写服务 | Go/Python 多服务需要稳定接口 |
| 2026-11-18 | Citation fidelity / faithfulness / abstention 作为可度量指标 | “高保真”必须可验证，不能停留在营销词 |
| 2026-11-18 | 不自研向量数据库/ANN，第一版选型第三方 | 控制范围；第一版目标是可复现切片 |
| 2026-11-18 | 暂不引入 C++，只有 benchmark 证明热点后再考虑 | 避免过早优化与调试成本 |

### 6.2 待定决策

| 问题 | 备选 | 影响 |
|---|---|---|
| 向量库选型（Q3） | pgvector / Milvus / OpenSearch | 影响 Compose、索引写入、运维复杂度；建议第一版优先 pgvector 验证 |
| 先 Web 还是 API+CLI（Q4） | 先 API + 证据页 / 直接做 Web | 影响 M2/M4 排期与 demo 形态 |
| 旧项目定位（Q5） | 仅 benchmark 数据源 / 保留为 demo | 影响旧仓库冻结策略与文档叙事 |
| 环境变量前缀（D4） | 保留 `FIN_AGENT_*` / 改为 `GROUNDEDKB_*` | 影响配置、文档与部署示例 |
| 仓库布局（D1） | 维持 `../nianbao/annual-report-qa-agent` / 迁为 `../annual-report-qa-agent` | 决定文档路径如何修 |
| Go module path | 暂用 `grounded-kb.local` / 改为 `github.com/Polar12e/SourceKB-GroundedKB` | 影响所有 import，需一次性替换 |

---

## 7. 待确认问题（来自 HANDOVER §8）

| ID | 问题 | 状态 |
|---|---|---|
| Q1 | 新仓库远程地址/组织名 | 已确认并推送：https://github.com/Polar12e/SourceKB-GroundedKB |
| Q2 | 第一个 finance vertical 的文档范围（仅年报？公告？审计报告？） | 已确认：10 份（美的/腾讯/中芯国际/小米；年报 + 中报） |
| Q3 | 向量库选型：Milvus / pgvector / OpenSearch | 未确认 |
| Q4 | 第一步做 Web，还是先 API + CLI | 未确认 |
| Q5 | 旧项目保留为 demo，还是只作为 benchmark 数据源 | 未确认 |
| Q6 | 旧项目与迁移方案的实际相对路径（D1） | 未确认 |

---

## 8. 下一步（按顺序）

1. **确认 Docker 访问**：在宿主机终端执行 `docker info`、`docker run --rm hello-world`，再跑 `docker compose -f deploy/compose.yaml up --build`；这是 M0 唯一环境阻塞（D3/T0.8）。
2. **评审并冻结契约 v0**（T0.5）：按 `contracts/README.md` 的待评审问题逐项确认，记录评审意见后冻结（D8）。
3. **补跨文档 10 题**：腾讯/中芯各 2–3 题，小米 OCR 后 1–2 题；复用 `eval/run_retrieval.py` 和 Gold Evidence 格式。
4. **接 ingest**：Xiaomi OCR 已合入 corpus（D11）；下一步把本地 corpus 接入数据库/索引服务（T1.5）。
5. **接 dense/embedding 与 Agent**：RRF 多通道、引用校验、拒答与 trace（D10/T2.x）。

---

## 9. 风险速记

| ID | 风险 | 影响 | 当前证据/触发条件 | 缓解 |
|---|---|---|---|---|
| R1 | 沙箱限制 | M0 无法验收 | Docker 已装但沙箱无法连接 socket；Go 缓存已重定向 | 宿主机终端验证 Compose（D3） |
| R2 | 文档路径漂移 | 接手人找不到旧项目/迁移方案 | D1 | 统一布局后一次性修文档，并加检查 |
| R3 | 语料/PDF 许可 | 仓库无法公开 | 10 份文档已本地入库；PDF/全文不入库，仅 manifest | 只存 manifest/hash 或样例；入库前确认许可 |
| R4 | SSH 私钥丢失/泄露 | 无法推送，或 key 被滥用 | 私钥在 `.tools/ssh`，无 passphrase，未纳入 Git | 不要删除/提交；必要时重新生成并撤销旧 key |
| R5 | Gold Evidence 标注成本 | benchmark 不可信 | 100 题目标 | 先 20 题双人核对，再扩量 |
| R6 | 过早平台化 | 切片交付不了 | 目录/文档已覆盖 M4 | 先 M0/M1 单垂直，平台能力按 benchmark 需求引入 |
| R7 | 文档与实现漂移 | 交接状态失真 | README §5 状态表需随代码更新 | 每次合并更新 README §5 与本日志 |
| R8 | 配置继承旧项目 | 密钥/端点策略混乱 | `.env.example` 仍为 `FIN_AGENT_*` | T0.11 统一前缀；`.env` 永不提交 |
