# deploy（容器编排）

当前包含：

| 文件 | 用途 |
|---|---|
| `compose.yaml` | `postgres`（`pgvector/pgvector:pg16`）/ `parser` / `retrieval` / `ingest` / `gateway` / `agent` / `model-gateway` |
| `compose.semantic.yaml` | 在基础编排上启用本地 Embedding、HNSW 和重排 |
| `docker/go-service.Dockerfile` | Go 服务通用多阶段镜像，通过 `SERVICE` 构建参数选择服务 |
| `docker/python-workers.Dockerfile` | Parser 与 retrieval 共用的 Python 镜像 |
| `docker/embedding.Dockerfile` | 本地 E5 Embedding API 镜像 |

## 校验

```bash
make compose-config
```

## 启动

```bash
# 默认关闭 LLM；如需读取根目录 .env 中的配置与密钥，加 --env-file .env
docker compose --env-file .env -f deploy/compose.yaml up -d --build
```

端口：
- gateway `8080`（对外统一入口，反代 `/documents`、`/documents/{id}/file`、`/documents/{id}/view`、`/search`、`/ask`）
- retrieval `8081`（`/readyz`、`/reload`、`/search`、`/read`）
- ingest 内部 `8082` / 宿主机 `127.0.0.1:28082`（可通过 `INGEST_HOST_PORT` 覆盖，避免与本机桌面端口冲突）
- agent 内部 `8083` / 宿主机 `127.0.0.1:28083`（可通过 `AGENT_HOST_PORT` 覆盖）
- parser `8085`（`/healthz`、`/parse`）
- postgres `127.0.0.1:5432`（单库元数据 / 页原文 / chunks + pgvector / jobs / `agent_traces`）
- model-gateway `8084` 只在 Compose 内部网络暴露，不发布到宿主机。

## 启用在线向量检索

```bash
bash scripts/fetch_embedding_model.sh
docker compose --env-file .env -f deploy/compose.yaml -f deploy/compose.semantic.yaml up -d --build
curl -fsS http://127.0.0.1:8081/readyz
```

语义编排启动本地 `multilingual-e5-small` Embedding API，并将 `/search` 和 `/ask` 的检索切到 `pgvector-rerank`。首启会批量回填已就绪分块并创建余弦 HNSW 索引。回填逐批提交，重启或重新调用 `POST /reload` 会补齐缺失及内容有变的分块。后续上传沿用 ingest 的热重载通知。模型权重保存在 `.cache/models/multilingual-e5-small`，API 对宿主机只绑定回环地址 `127.0.0.1:18086`。

`/readyz` 返回当前通道、模型版本和索引名称。只在本地匿名模式返回全库计数。需要切换通道时，通过语义编排启动命令环境设置 `RETRIEVAL_CHANNEL=expanded`（词法）、`pgvector`（纯向量）或 `pgvector-hybrid`（融合）。

## 知识库访问范围

既有 PostgreSQL 数据卷升级时，先执行幂等迁移，再启动新服务。已有文档会归入 `default`。新数据卷会在初始化时执行同一份 SQL。

```bash
docker compose --env-file .env -f deploy/compose.yaml exec -T postgres \
  sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' \
  < internal/store/schema.sql
```

每个访问令牌绑定一个知识库。运行以下命令生成令牌和对应的 SHA-256 摘要，每个授权单独生成。把令牌发给对应调用方，仅将摘要填入服务端配置。

```bash
python3 - <<'PY'
from hashlib import sha256
from secrets import token_urlsafe

token = token_urlsafe(32)
print("token:", token)
print("sha256:", sha256(token.encode()).hexdigest())
PY
```

在根目录 `.env` 配置 `KB_ACCESS_TOKENS`，将下列摘要占位符替换为生成的 64 位小写十六进制摘要。知识库 ID 可用小写字母、数字、下划线和连字符，首位须为字母或数字，最长 63 字符。首份文档上传或离线导入后即可检索。省略 `write` 时默认为只读。

```dotenv
KB_ACCESS_TOKENS='{"<default-token-sha256>":{"knowledge_base_id":"default"},"<finance-token-sha256>":{"knowledge_base_id":"finance","write":true}}'
```

按启动命令一并重建 Gateway、Agent、Ingest、Retrieval，四个服务都读取同一份授权配置。配置为空时，本地匿名读写仅限 `default`。配置令牌后，所有知识库的业务请求都需要有效令牌，包括 `default`。缺失或无效令牌返回 `401`，请求其他知识库或只读令牌上传返回 `403`。用外库文档 ID 搜索时结果为空，读页、文档详情、预览和原文访问返回 `404`。

```bash
curl -fsS -H "Authorization: Bearer $GROUND_KB_TOKEN" http://127.0.0.1:8080/documents
curl -fsS -H "Authorization: Bearer $GROUND_KB_TOKEN" -H 'Content-Type: application/json' \
  --data '{"query":"营业收入 2025","filters":{"company":"0700.HK"}}' \
  http://127.0.0.1:8080/search
```

上传归入调用令牌所在的库。手工调用 Retrieval 的 `POST /reload` 时使用可写令牌。客户端打开引用的预览或原文地址时也需要发送 `Authorization`，令牌只放请求头。外部 `source_url` 由来源站点管理访问。运维如需迁移文档归属，应在停服期间修改并重建检索快照。

## 上传与导入语料

1. 在线上传单个 PDF / Markdown / 文本文件：

```bash
curl -X POST http://127.0.0.1:8080/documents \
  -F 'file=@path/to/policy.md' \
  -F 'title=员工差旅报销管理办法' \
  -F 'category=policy' \
  -F 'visibility=internal' \
  -F 'lifecycle_status=effective'
```

上传后可通过 `GET http://127.0.0.1:8080/documents/{document_id}` 轮询 `status`（`queued -> parsing -> indexing -> ready`），完成后 `ingest` 会自动通知 `retrieval` 调用 `POST /reload` 热切换索引。

2. 导入已解析本地语料（`pages.jsonl` + `documents.json`）：

```bash
DATABASE_URL=postgres://grounded:grounded@127.0.0.1:5432/grounded_kb?sslmode=disable \
  .venv/bin/python scripts/seed_postgres.py \
  --corpus data/private/corpus/pages.jsonl \
  --manifest data/manifests/documents.json

curl -X POST http://127.0.0.1:8081/reload
```

## 注意

- `gateway` 通过 `INGEST_URL` / `AGENT_URL` / `RETRIEVAL_URL` 转发请求，并统一透传 `X-Request-ID`；
- 未设置 `DATABASE_URL` 时，`retrieval` 仍沿用 `RETRIEVAL_CORPUS` / `RETRIEVAL_MANIFEST` 离线模式，所有离线单测与评测脚本不依赖 Postgres；
- `.env` 中的真密钥不随容器默认开启，`LLM_ENABLED` 在 Compose 中默认保持 `false`。
