# tests

Go 单测跟随各包，Python 测试在 `workers/*/tests/` 和 `eval/tests/`，契约校验入口是 `make contracts`。运行 `make test-all` 执行三者。

黑盒测试在 [e2e/](e2e/README.md)。`make test-system` 启动独立的本地进程栈，用合成 fixture 验证 HTTP 行为，将报告写入 `eval-results/system.md`。

知识库回归覆盖令牌与授权范围的映射、搜索和读页隔离、只读令牌的写入限制，以及 Agent 在二次检索和读页时的令牌传递。默认黑盒套件使用不配置令牌的合成语料，真实 E5 与 PostgreSQL 的双库验收记录见结算报告。 [Go 授权用例](../internal/platform/kbscope/access_test.go) · [Retrieval 授权用例](../workers/retrieval/tests/test_access.py) · [双库验收记录](../docs/milestone-settlement-2026-12.md#27-知识库范围隔离验收)

检索与问答质量测试见 [eval/](../eval/)。真实 LLM 路径由评测参数显式启用。
