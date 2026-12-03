# deploy（容器编排）

当前包含：

| 文件 | 用途 |
|---|---|
| `compose.yaml` | `postgres`（`pgvector/pgvector:pg16`）/ `parser` / `retrieval` / `ingest` / `gateway` / `agent` / `model-gateway` |
| `docker/go-service.Dockerfile` | Go 服务通用多阶段镜像，通过 `SERVICE` 构建参数选择服务 |

## 校验

```bash
docker compose -f deploy/compose.yaml config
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
