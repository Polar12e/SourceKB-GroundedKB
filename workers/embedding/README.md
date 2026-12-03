# workers/embedding

- [`api.py`](api.py) 提供本地 `multilingual-e5-small` 的 OpenAI-compatible HTTP 接口 `POST /v1/embeddings`，输出 384 维向量。语义模式获取模型权重与启动服务的步骤见 [部署说明](../../deploy/README.md)。
- [`embedding.py`](embedding.py) 定义 `Embedder` 协议、`OpenAICompatibleEmbedder` 客户端和离线的 `LsaEmbedder`。离线 dense 通路按输入和 provider 指纹缓存；在线 HNSW 通路将向量保存在 PostgreSQL。
- [测试](tests/) 覆盖归一化、LSA、缓存和兼容客户端。运行 `make py-test` 检查。
