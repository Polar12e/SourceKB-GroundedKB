# workers

| Worker | 入口 | 职责 |
|---|---|---|
| [parser](parser/README.md) | `workers.parser.app:app` | PDF、Markdown、文本解析及页行锚点，调用共享分块 |
| [retrieval](retrieval/README.md) | `workers.retrieval.app:app` | BM25、向量检索、融合重排、读页、索引热重载 |
| [embedding](embedding/README.md) | `workers.embedding.api:app` | 本地预训练 E5 Embedding API，模块也提供兼容客户端和离线 LSA |

共享语料格式、元数据、配置和分块属于 [core/](../core/)。运行时镜像属于 [deploy/docker/](../deploy/docker/)，评测工具属于 [eval/](../eval/)。
