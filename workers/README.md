# workers（进行中）

Python worker：

| worker | 职责 | 状态 |
|---|---|---|
| `retrieval` | BM25 / hit window / RRF / 读页 | 已落地四通路、`/search` + `/read`、双模式切分（`page_lines`/`section_clauses`）与企业治理过滤 |
| `embedding` | bge-m3 / OpenAI 兼容 embedding | LsaEmbedder + OpenAICompatibleEmbedder 已迁移 |
| `parser` | PDF/HTML/DOCX、表格、OCR | PDF 解析 + 可选 OCR 已落地（DOCX/MD 待扩） |
| `eval` | Hit@k / Recall / citation / abstention | 待建（根目录 `eval/` 已有检索 runner） |

retrieval 入口：

- 依赖：`workers/retrieval/requirements.txt`；
- 测试：`make py-test`（95 项，含 API↔契约、manifest、filters、`/read`、双模式切分、config、embedding、dense、四通路、eval metrics）；黑盒系统测试：`make test-system`（16 条）。
- 启动：`RETRIEVAL_CORPUS=... make py-run-retrieval`（:8081）；
- 契约：`contracts/schemas/search-*.schema.json`。

真实 LLM 调用不进入默认 CI。
