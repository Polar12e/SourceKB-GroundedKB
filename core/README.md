# core

解析、检索、导入和评测共用的 Python 模块。

| 模块 | 职责 |
|---|---|
| [`text.py`](text.py) | 页内行规范化、数字归一化和中文 bigram 分词 |
| [`retrieval/chunking.py`](retrieval/chunking.py) | 页行和章节条款分块、稳定 ID、字符锚点 |
| [`retrieval/corpus.py`](retrieval/corpus.py) · [`retrieval/documents.py`](retrieval/documents.py) | 页级 JSONL、文档元数据和 manifest |
| [`retrieval/config.py`](retrieval/config.py) | 加载与校验共享检索配置 |
| [`retrieval/terms.py`](retrieval/terms.py) | 通用词表加载和同义词扩展 |

领域词表在 [domains/](../domains/)，运行参数在 [config/](../config/)。HTTP 接口和各检索通路在 [workers/](../workers/)。
