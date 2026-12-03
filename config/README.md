# config（检索参数）

`retrieval.yaml` 保存分块和检索参数，由 [共享配置加载器](../core/retrieval/config.py) 校验。`workers/retrieval/` 实现检索通路，`domains/` 提供领域词表。

## 参数

| 段 | 参数 | 说明 |
|---|---|---|
| 顶层 | `default_channel` | `bm25` / `expanded` / `dense` / `hybrid` |
| `bm25` | `k1`, `b` | BM25 参数 |
| `window` | `radius`, `max_chars` | hit window 行数与截断 |
| `rrf` | `k`, `depth` | RRF 融合常数与候选深度 |
| `profiles.<name>` | `mode` | `none` / `builtin` / `lexicon` / `auto` |
| | `term_table` | 名词表 JSON 路径 |
| | `expansion_weight` | 扩展词权重（< 1） |
| | `oov_threshold` | `auto` 模式的 coverage 阈值 |
| | `builtin_expansions` | 固定 query 词到扩展词映射 |
| | `statement_titles` | 报表页标题（页面加分） |
| | `notes_markers` | 出现这些词时关闭页面加分 |
| | `statement_bonus` | 报表页乘法 prior α（`score *= 1+α`） |
| `channels.<name>` | `profile` | expanded 使用的 profile |
| | `provider`, `dim` | dense 的 provider/维度 |
| | `model`, `base_url`, `api_key_env` | openai provider 的模型/端点/密钥环境变量 |
| | `batch_size`, `timeout`, `retries` | openai 调用参数 |
| | `channels` | hybrid 的子通道及权重 |

## 切换

- 默认通道：改 `default_channel`；
- 运行时覆盖：`RETRIEVAL_CHANNEL=hybrid`；
- 配置路径覆盖：`RETRIEVAL_CONFIG=/path/to/retrieval.yaml`；
- 财务参数：直接改 `profiles.finance` 或替换 `domains/finance/terms.json`。

BM25 / expanded / dense / hybrid 四种通道的构建逻辑完全通用；`profiles.finance` 只是当前 vertical 的参数。

## 校验

`load_config()` 启动时用 Pydantic 校验：

- `default_channel` 必须存在；
- 未知通道、未知 hybrid 子通道、非法权重/阈值直接报错；
- `expanded.profile` 必须存在；
- `term_table` 路径必须存在；
- `dense.dim` 必须为正；
- 未知顶层字段拒绝。

配置错误在启动阶段失败，不会静默回退。`statement_bonus` 现在是尺度无关的乘法 prior，不是 BM25 的固定加分。

## Dense provider

- `lsa`：离线默认，只需要 `dim`；
- `openai`：需要 `model`、`base_url`、`dim`，API key 从 `api_key_env` 指定的环境变量读取，**不写入 YAML**；
- `base_url` 只允许 http/https，且不允许带用户名/密码；
- 缓存 identity 包含 endpoint/model 或 LSA 超参，避免不同 provider 复用错向量。

## PostgreSQL 语义检索

运行时设置 `RETRIEVAL_CHANNEL=pgvector-rerank` 和 `DATABASE_URL` 会启用 PostgreSQL 在线通路。Pgvector 需为 0.8 或更新版本。默认 Embedding 端点为 `http://127.0.0.1:18086/v1`，可通过 `EMBEDDING_BASE_URL` 覆盖。配置其他模型时同时更新维度、查询与分块前缀以及模型版本。只有相同模型版本才可复用同一向量空间。

- `pgvector` 按余弦相似度查询 HNSW，并在数据库过滤后返回候选。
- `pgvector-hybrid` 使用词法与 HNSW 候选进行加权 RRF。
- `pgvector-rerank` 对仅由向量命中的候选应用更高的相似度门槛，再按分块内的 IDF 加权词覆盖度重排融合结果。

部署及基准复跑见 [部署说明](../deploy/README.md) 和 [评测说明](../eval/README.md)。

